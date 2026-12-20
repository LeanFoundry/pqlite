package session

import (
	"fmt"
	"testing"
)

// wantDetail runs sql, which must fail with the code, message and DETAIL.
func wantDetail(t *testing.T, s *Session, sql, code, msg, detail string) {
	t.Helper()
	_, err := run(s, sql)
	if err == nil {
		t.Fatalf("%s: no error, want %s %q", sql, code, msg)
	}
	pe := errOf(t, err)
	if pe.Code != code || pe.Message != msg || pe.Detail != detail {
		t.Errorf("%s: error %s %q DETAIL %q, want %s %q DETAIL %q", sql, pe.Code, pe.Message, pe.Detail, code, msg, detail)
	}
}

// TestGeneratedColumns is tests/golden/ddl/data_generated.sql at the level of the session: a stored generated
// column is computed by SQLite from the other columns of the row, and only DEFAULT can be put in it.
func TestGeneratedColumns(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE gc (id int PRIMARY KEY, a int, b text, g int GENERATED ALWAYS AS (a * 2) STORED, h text GENERATED ALWAYS AS (upper(b) || a::text) STORED)`)

	// INSERT computes it, with and without DEFAULT, from one row or many.
	if got := rowsJoined(t, s, `INSERT INTO gc (id, a, b) VALUES (1, 10, 'x') RETURNING g, h`); got != "20|X10" {
		t.Errorf("INSERT RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `INSERT INTO gc VALUES (2, 20, 'y', DEFAULT, DEFAULT), (3, 30, 'z', DEFAULT, DEFAULT) RETURNING id, g, h`); got != "2|40|Y20;3|60|Z30" {
		t.Errorf("INSERT of many rows RETURNING %s", got)
	}
	// Only DEFAULT goes in, in every row of a VALUES list, whatever OVERRIDING says.
	const nonDefault = `cannot insert a non-DEFAULT value into column "g"`
	const isGenerated = `Column "g" is a generated column.`
	wantDetail(t, s, `INSERT INTO gc (id, a, b, g) VALUES (4, 1, 'v', 1)`, "428C9", nonDefault, isGenerated)
	wantDetail(t, s, `INSERT INTO gc (id, a, b, g) VALUES (4, 1, 'v', DEFAULT), (5, 1, 'v', 1)`, "428C9", nonDefault, isGenerated)
	wantDetail(t, s, `INSERT INTO gc (id, a, b, g) OVERRIDING SYSTEM VALUE VALUES (4, 1, 'v', 1)`, "428C9", nonDefault, isGenerated)
	wantDetail(t, s, `INSERT INTO gc (id, a, b, g) SELECT 4, 1, 'v', 1`, "428C9", nonDefault, isGenerated)
	wantOne(t, s, `SELECT count(*) FROM gc`, "3")

	// UPDATE computes it again, and takes DEFAULT, which leaves the rows as they are.
	if got := rowsJoined(t, s, `UPDATE gc SET a = a + 1 WHERE id = 1 RETURNING g, h`); got != "22|X11" {
		t.Errorf("UPDATE RETURNING %s", got)
	}
	wantDetail(t, s, `UPDATE gc SET g = 5`, "428C9", `column "g" can only be updated to DEFAULT`, isGenerated)
	if c := mustRun(t, s, `UPDATE gc SET g = DEFAULT`); c.tags[0] != "UPDATE 3" {
		t.Errorf("UPDATE SET g = DEFAULT: tags %v", c.tags)
	}
	if got := rowsJoined(t, s, `UPDATE gc SET g = DEFAULT, a = 100 WHERE id = 2 RETURNING g`); got != "200" {
		t.Errorf("UPDATE SET g = DEFAULT, a = 100 RETURNING %s", got)
	}

	// ON CONFLICT: excluded.g is the value that the proposed row would have.
	if got := rowsJoined(t, s, `INSERT INTO gc (id, a, b) VALUES (1, 4, 'e') ON CONFLICT (id) DO UPDATE SET b = excluded.h RETURNING g, h`); got != "22|E411" {
		t.Errorf("ON CONFLICT SET b = excluded.h RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `INSERT INTO gc (id, a, b) VALUES (1, 4, 'f') ON CONFLICT (id) DO UPDATE SET a = excluded.g RETURNING g, h`); got != "16|E48" {
		t.Errorf("ON CONFLICT SET a = excluded.g RETURNING %s", got)
	}
	wantDetail(t, s, `INSERT INTO gc (id, a, b) VALUES (1, 4, 'f') ON CONFLICT (id) DO UPDATE SET g = 3`, "428C9", `column "g" can only be updated to DEFAULT`, isGenerated)

	// A CHECK on it, and NOT NULL, see the computed value, which is in the row that the error shows.
	mustRun(t, s, `CREATE TABLE gk (id int, a int, g int GENERATED ALWAYS AS (a * 2) STORED CHECK (g < 100), n text GENERATED ALWAYS AS (nullif(a::text, '7')) STORED NOT NULL)`)
	mustRun(t, s, `INSERT INTO gk (id, a) VALUES (1, 10)`)
	for _, c := range []struct{ sql, code, msg, detail string }{
		{`INSERT INTO gk (id, a) VALUES (2, 60)`, "23514", `new row for relation "gk" violates check constraint "gk_g_check"`, `Failing row contains (2, 60, 120, 60).`},
		{`INSERT INTO gk (id, a) VALUES (3, 7)`, "23502", `null value in column "n" of relation "gk" violates not-null constraint`, `Failing row contains (3, 7, 14, null).`},
		{`UPDATE gk SET a = 70`, "23514", `new row for relation "gk" violates check constraint "gk_g_check"`, `Failing row contains (1, 70, 140, 70).`},
		{`UPDATE gk SET a = 7`, "23502", `null value in column "n" of relation "gk" violates not-null constraint`, `Failing row contains (1, 7, 14, null).`},
		{`INSERT INTO gk (id, a) VALUES (4, 1), (5, 70)`, "23514", `new row for relation "gk" violates check constraint "gk_g_check"`, `Failing row contains (5, 70, 140, 70).`},
		{`INSERT INTO gk (id, a) SELECT 6, 80`, "23514", `new row for relation "gk" violates check constraint "gk_g_check"`, `Failing row contains (6, 80, 160, 80).`},
	} {
		wantDetail(t, s, c.sql, c.code, c.msg, c.detail)
	}
	wantOne(t, s, `SELECT count(*) FROM gk`, "1")

	// COPY FROM leaves it out of the columns that it takes by default and refuses it in a list; COPY TO leaves it out.
	mustFrom(t, s, `COPY gc (id, a, b) FROM STDIN`, "COPY 1", "20\t1\tx\n")
	mustFrom(t, s, `COPY gc FROM STDIN`, "COPY 1", "21\t2\ty\n")
	wantSQLErr(t, s, `COPY gc (id, a, b, g) FROM STDIN`, "42P10", `column "g" is a generated column`)
	if got := rowsJoined(t, s, `SELECT id, g, h FROM gc WHERE id >= 20 ORDER BY id`); got != "20|2|X1;21|4|Y2" {
		t.Errorf("rows after COPY %s", got)
	}
	if got := copyOut(t, s, `COPY (SELECT id FROM gc WHERE id = 20) TO STDOUT`, "COPY 1"); got != "20\n" {
		t.Errorf("COPY TO %q", got)
	}
	mustRun(t, s, `CREATE TABLE gc3 (id int, a int, g int GENERATED ALWAYS AS (a * 2) STORED)`)
	mustRun(t, s, `INSERT INTO gc3 (id, a) VALUES (1, 4)`)
	if got := copyOut(t, s, `COPY gc3 TO STDOUT`, "COPY 1"); got != "1\t4\n" {
		t.Errorf("COPY gc3 TO %q", got)
	}
	wantSQLErr(t, s, `COPY gc3 (id, g) TO STDOUT`, "42P10", `column "g" is a generated column`)
}

// TestSetLogged is tests/golden/ddl/persistence.sql: SET LOGGED and SET UNLOGGED change relpersistence of the table, of
// its indexes and of the sequences that its columns own (ATPrepChangePersistence, tablecmds.c:19571).
func TestSetLogged(t *testing.T) {
	s := open(t, nil)
	persistence := func(like string) string {
		return rowsJoined(t, s, `SELECT string_agg(relpersistence::text, '' ORDER BY relname) FROM pg_class WHERE relname LIKE '`+like+`'`)
	}
	mustRun(t, s, `CREATE UNLOGGED TABLE sl_t (id serial PRIMARY KEY, a int UNIQUE, b int GENERATED ALWAYS AS IDENTITY, c text)`)
	mustRun(t, s, `CREATE INDEX sl_t_c ON sl_t (c)`)
	if got := persistence(`sl\_t%`); got != "uuuuuu" {
		t.Errorf("relpersistence of the table, its 3 indexes and 2 sequences: %s", got)
	}
	mustRun(t, s, `ALTER TABLE sl_t SET LOGGED`)
	if got := persistence(`sl\_t%`); got != "pppppp" {
		t.Errorf("after SET LOGGED: %s", got)
	}
	mustRun(t, s, `ALTER TABLE sl_t SET LOGGED`)
	mustRun(t, s, `ALTER TABLE sl_t SET UNLOGGED`)
	if got := persistence(`sl\_t%`); got != "uuuuuu" {
		t.Errorf("after SET UNLOGGED: %s", got)
	}
	// Only a subcommand that changes something counts for "twice", and the statement is atomic.
	mustRun(t, s, `ALTER TABLE sl_t SET UNLOGGED, SET LOGGED`)
	wantSQLErr(t, s, `ALTER TABLE sl_t SET UNLOGGED, SET LOGGED`, "0A000", "cannot change persistence setting twice")
	wantSQLErr(t, s, `ALTER TABLE sl_t SET UNLOGGED, SET UNLOGGED`, "0A000", "cannot change persistence setting twice")
	if got := persistence(`sl\_t`); got != "p" {
		t.Errorf("relpersistence after the errors: %s", got)
	}

	// Temporary tables, and the relations that SET LOGGED does not take.
	mustRun(t, s, `CREATE TEMP TABLE sl_tmp (a int)`)
	wantSQLErr(t, s, `ALTER TABLE sl_tmp SET LOGGED`, "42P16", `cannot change logged status of table "sl_tmp" because it is temporary`)
	wantSQLErr(t, s, `ALTER TABLE sl_tmp SET UNLOGGED`, "42P16", `cannot change logged status of table "sl_tmp" because it is temporary`)
	mustRun(t, s, `CREATE VIEW sl_v AS SELECT * FROM sl_t`)
	wantDetail(t, s, `ALTER TABLE sl_v SET LOGGED`, "42809", `ALTER action SET LOGGED cannot be performed on relation "sl_v"`, "This operation is not supported for views.")
	wantDetail(t, s, `ALTER TABLE sl_t_c SET LOGGED`, "42809", `ALTER action SET LOGGED cannot be performed on relation "sl_t_c"`, "This operation is not supported for indexes.")
	mustRun(t, s, `CREATE SEQUENCE sl_s`)
	mustRun(t, s, `ALTER SEQUENCE sl_s SET UNLOGGED`)
	if got := persistence(`sl\_s`); got != "u" {
		t.Errorf("relpersistence of the sequence after SET UNLOGGED: %s", got)
	}

	// A permanent table references only permanent tables, and an unlogged one needs no permanent table to reference it.
	runAll(t, s, `CREATE TABLE sl_p (id int PRIMARY KEY)`, `CREATE UNLOGGED TABLE sl_u (id int PRIMARY KEY)`, `CREATE TABLE sl_c1 (pid int REFERENCES sl_p)`,
		`CREATE UNLOGGED TABLE sl_c2 (pid int REFERENCES sl_u)`, `CREATE UNLOGGED TABLE sl_c3 (pid int REFERENCES sl_p)`)
	wantSQLErr(t, s, `ALTER TABLE sl_c2 SET LOGGED`, "42P16", `could not change table "sl_c2" to logged because it references unlogged table "sl_u"`)
	wantSQLErr(t, s, `ALTER TABLE sl_p SET UNLOGGED`, "42P16", `could not change table "sl_p" to unlogged because it references logged table "sl_c1"`)
	mustRun(t, s, `ALTER TABLE sl_c1 SET UNLOGGED`)
	mustRun(t, s, `ALTER TABLE sl_p SET UNLOGGED`)
	wantSQLErr(t, s, `ALTER TABLE sl_c3 SET LOGGED`, "42P16", `could not change table "sl_c3" to logged because it references unlogged table "sl_p"`)
	mustRun(t, s, `ALTER TABLE sl_u SET LOGGED`)
	mustRun(t, s, `CREATE TABLE sl_self (id int PRIMARY KEY, up int REFERENCES sl_self)`)
	mustRun(t, s, `ALTER TABLE sl_self SET UNLOGGED`)
	if got := persistence(`sl\_self`); got != "u" {
		t.Errorf("relpersistence of the table with a key to itself: %s", got)
	}

	// The rows stay, and the sequences go on.
	mustRun(t, s, `ALTER TABLE sl_t SET UNLOGGED`)
	mustRun(t, s, `INSERT INTO sl_t (a, c) VALUES (1, 'x')`)
	mustRun(t, s, `ALTER TABLE sl_t SET LOGGED`)
	mustRun(t, s, `INSERT INTO sl_t (a, c) VALUES (2, 'y')`)
	if got := rowsJoined(t, s, `SELECT id, a, b, c FROM sl_t ORDER BY id`); got != "1|1|1|x;2|2|2|y" {
		t.Errorf("rows %s", got)
	}
}

// TestPartitionedTables is tests/golden/ddl/data_partitioned.sql at the level of the session: the rows of a tree of
// partitions are the rows of one SQLite table, a partition shows those that its bound takes, and a row that none
// takes is 23514.
func TestPartitionedTables(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE pd (k text NOT NULL, id int NOT NULL, v int CHECK (v >= 0), PRIMARY KEY (k, id)) PARTITION BY LIST (k)`)
	mustRun(t, s, `CREATE TABLE pda PARTITION OF pd FOR VALUES IN ('a')`)
	mustRun(t, s, `CREATE TABLE pdb PARTITION OF pd FOR VALUES IN ('b', 'c')`)
	mustRun(t, s, `INSERT INTO pd VALUES ('a', 1, 10), ('b', 2, 20), ('c', 3, 30)`)

	// A row that no partition takes names its key, a row that a partition takes fails there.
	const noPart = `no partition of relation "pd" found for row`
	wantDetail(t, s, `INSERT INTO pd VALUES ('z', 4, 40)`, "23514", noPart, "Partition key of the failing row contains (k) = (z).")
	wantDetail(t, s, `INSERT INTO pd VALUES ('a', 5, 50), ('q', 6, 60)`, "23514", noPart, "Partition key of the failing row contains (k) = (q).")
	wantOne(t, s, `SELECT count(*) FROM pd`, "3")
	wantDetail(t, s, `INSERT INTO pd VALUES ('a', 1, 99)`, "23505", `duplicate key value violates unique constraint "pd_pkey"`, "Key (k, id)=(a, 1) already exists.")
	wantDetail(t, s, `INSERT INTO pd VALUES ('b', 8, -1)`, "23514", `new row for relation "pdb" violates check constraint "pd_v_check"`, "Failing row contains (b, 8, -1).")
	wantDetail(t, s, `INSERT INTO pd VALUES (NULL, 8, 1)`, "23514", noPart, "Partition key of the failing row contains (k) = (null).")

	// SELECT: the root has every row, ONLY the root none, and a partition its own.
	for _, c := range []struct{ sql, want string }{
		{`SELECT id FROM pd ORDER BY id`, "1;2;3"},
		{`SELECT id FROM ONLY pd`, ""},
		{`SELECT id FROM pda`, "1"},
		{`SELECT id FROM pdb ORDER BY id`, "2;3"},
		{`SELECT pdb.id, pd.id FROM pdb JOIN pd ON pd.id = pdb.id ORDER BY 1`, "2|2;3|3"},
		{`SELECT count(*) FROM pd WHERE k = 'a'`, "1"},
		{`SELECT x.id FROM pd x WHERE x.id IN (SELECT id FROM pdb) ORDER BY 1`, "2;3"},
	} {
		if got := rowsJoined(t, s, c.sql); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}

	// UPDATE and DELETE on a partition touch only its rows; on the root they can move a row to another partition.
	if got := rowsJoined(t, s, `UPDATE pdb SET v = v + 1 RETURNING k, id, v`); got != "b|2|21;c|3|31" {
		t.Errorf("UPDATE of a partition RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `UPDATE pdb SET v = 0 WHERE id = 1 RETURNING id`); got != "" {
		t.Errorf("UPDATE of a row of another partition RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `UPDATE pd SET k = 'b' WHERE id = 1 RETURNING k, id, v`); got != "b|1|10" {
		t.Errorf("UPDATE that moves a row RETURNING %s", got)
	}
	wantOne(t, s, `SELECT count(*) FROM pda`, "0")
	wantOne(t, s, `SELECT count(*) FROM pdb`, "3")
	wantDetail(t, s, `UPDATE pd SET k = 'zz' WHERE id = 1`, "23514", noPart, "Partition key of the failing row contains (k) = (zz).")
	wantDetail(t, s, `UPDATE pdb SET v = -5 WHERE id = 3`, "23514", `new row for relation "pdb" violates check constraint "pd_v_check"`, "Failing row contains (c, 3, -5).")
	if got := rowsJoined(t, s, `DELETE FROM pda RETURNING id`); got != "" {
		t.Errorf("DELETE of an empty partition RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `DELETE FROM pdb WHERE id = 3 RETURNING k, id, v`); got != "c|3|31" {
		t.Errorf("DELETE of a partition RETURNING %s", got)
	}
	wantOne(t, s, `SELECT count(*) FROM pd`, "2")

	// A default partition takes the rest, and a row can move into it and out of it.
	mustRun(t, s, `CREATE TABLE pdd PARTITION OF pd DEFAULT`)
	if got := rowsJoined(t, s, `INSERT INTO pd VALUES ('zz', 9, 1) RETURNING k, id`); got != "zz|9" {
		t.Errorf("INSERT into the default partition RETURNING %s", got)
	}
	wantOne(t, s, `SELECT count(*) FROM pdd`, "1")
	mustRun(t, s, `UPDATE pd SET k = 'a' WHERE k = 'zz'`)
	wantOne(t, s, `SELECT count(*) FROM pdd`, "0")
	wantOne(t, s, `SELECT count(*) FROM pda`, "1")
	wantDetail(t, s, `INSERT INTO pd VALUES ('zz', 9, -1)`, "23514", `new row for relation "pdd" violates check constraint "pd_v_check"`, "Failing row contains (zz, 9, -1).")

	// ON CONFLICT on the root.
	if got := rowsJoined(t, s, `INSERT INTO pd VALUES ('a', 9, 5) ON CONFLICT (k, id) DO UPDATE SET v = excluded.v + 100 RETURNING id, v`); got != "9|105" {
		t.Errorf("ON CONFLICT DO UPDATE RETURNING %s", got)
	}
	mustRun(t, s, `INSERT INTO pd VALUES ('b', 2, 77) ON CONFLICT DO NOTHING`)
	wantOne(t, s, `SELECT v FROM pd WHERE id = 2`, "21")
	wantSQLErr(t, s, `INSERT INTO pd VALUES ('a', 3, 1), ('a', 3, 2) ON CONFLICT (k, id) DO UPDATE SET v = excluded.v`, "21000", "ON CONFLICT DO UPDATE command cannot affect row a second time")

	// A partition takes the rows of its bound, and a key of it is updated while the row stays in it.
	mustRun(t, s, `INSERT INTO pda VALUES ('a', 10, 1)`)
	wantOne(t, s, `SELECT count(*) FROM pda WHERE id = 10`, "1")
	wantDetail(t, s, `INSERT INTO pda VALUES ('b', 11, 1)`, "23514", `new row for relation "pda" violates partition constraint`, "Failing row contains (b, 11, 1).")
	wantDetail(t, s, `UPDATE pda SET k = 'b' WHERE id = 10`, "23514", `new row for relation "pda" violates partition constraint`, "Failing row contains (b, 10, 1).")
	mustRun(t, s, `UPDATE pda SET k = 'a' WHERE id = 10`)
	mustRun(t, s, `DELETE FROM pda WHERE id = 10`)
	if got := rowsJoined(t, s, `WITH u AS (UPDATE pda SET v = 1 RETURNING id) SELECT * FROM u`); got != "9" {
		t.Errorf("WITH of an UPDATE of a partition %s", got)
	}

	// A foreign key between roots cascades, in either partition.
	mustRun(t, s, `CREATE TABLE pdc (k text NOT NULL, id int NOT NULL, pid int, PRIMARY KEY (k, id), FOREIGN KEY (k, pid) REFERENCES pd (k, id) ON DELETE CASCADE) PARTITION BY LIST (k)`)
	mustRun(t, s, `CREATE TABLE pdca PARTITION OF pdc FOR VALUES IN ('a')`)
	mustRun(t, s, `CREATE TABLE pdcb PARTITION OF pdc FOR VALUES IN ('b')`)
	mustRun(t, s, `INSERT INTO pdc VALUES ('a', 1, 9), ('b', 2, 2)`)
	wantSQLErr(t, s, `INSERT INTO pdc VALUES ('a', 2, 7)`, "23503", `insert or update on table "pdc" violates foreign key constraint "pdc_k_pid_fkey"`)
	mustRun(t, s, `DELETE FROM pdb WHERE id = 2`)
	wantOne(t, s, `SELECT count(*) FROM pdc`, "1")
	mustRun(t, s, `DELETE FROM pda WHERE id = 9`)
	wantOne(t, s, `SELECT count(*) FROM pdc`, "0")
}

// TestPartitionedSub is tests/golden/ddl/partitioned_sub.sql at the level of the session, with what the golden file cannot
// show: a partitioned partition is read, changed and truncated as the partitions below it, a row trigger of a partition at
// the third level fires for the rows that a statement on the root changes, and the key of any level is one that a partition
// takes no UPDATE of.
func TestPartitionedSub(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ps (a int NOT NULL, b int NOT NULL, c int NOT NULL, v text, PRIMARY KEY (a, b, c)) PARTITION BY LIST (a);
		CREATE TABLE ps1 PARTITION OF ps FOR VALUES IN (1, 2) PARTITION BY LIST (b);
		CREATE TABLE ps11 PARTITION OF ps1 FOR VALUES IN (10) PARTITION BY RANGE (c);
		CREATE TABLE ps111 PARTITION OF ps11 FOR VALUES FROM (0) TO (100);
		CREATE TABLE ps112 PARTITION OF ps11 FOR VALUES FROM (100) TO (200);
		CREATE TABLE ps12 PARTITION OF ps1 FOR VALUES IN (20);
		CREATE TABLE ps2 PARTITION OF ps FOR VALUES IN (3);
		CREATE TABLE ps_log (n serial, tbl text, w text, op text, o text, nw text);
		CREATE FUNCTION ps_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO ps_log (tbl, w, op, o, nw) VALUES (TG_TABLE_NAME, TG_WHEN || ' ' || TG_NAME, TG_OP, OLD::text, NEW::text);
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER ps112_t AFTER INSERT OR UPDATE OR DELETE ON ps112 FOR EACH ROW EXECUTE FUNCTION ps_fn();
		CREATE TRIGGER ps12_t AFTER INSERT OR UPDATE OR DELETE ON ps12 FOR EACH ROW EXECUTE FUNCTION ps_fn();
	`)
	log := func() [][]string {
		t.Helper()
		rows := rowsText(t, s, `SELECT tbl, op, o, nw FROM ps_log ORDER BY n`)
		mustRun(t, s, `DELETE FROM ps_log`)
		return rows
	}
	assertRows(t, rowsText(t, s, `INSERT INTO ps VALUES (1, 10, 5, 'x'), (1, 10, 150, 'y'), (2, 10, 99, 'z'), (1, 20, 1, 'w'), (3, 1, 1, 'u') RETURNING a, b, c`),
		[][]string{{"1", "10", "5"}, {"1", "10", "150"}, {"2", "10", "99"}, {"1", "20", "1"}, {"3", "1", "1"}})
	assertRows(t, log(), [][]string{{"ps112", "INSERT", "<NULL>", "(1,10,150,y)"}, {"ps12", "INSERT", "<NULL>", "(1,20,1,w)"}})
	for _, c := range []struct{ sql, want string }{
		{`SELECT c FROM ps ORDER BY c, a`, "1;1;5;99;150"},
		{`SELECT c FROM ps1 ORDER BY c, a`, "1;5;99;150"},
		{`SELECT c FROM ps11 ORDER BY c`, "5;99;150"},
		{`SELECT c FROM ps111 ORDER BY c`, "5;99"},
		{`SELECT c FROM ps112`, "150"},
		{`SELECT c FROM ps12`, "1"},
		{`SELECT c FROM ONLY ps11`, ""},
		{`SELECT c FROM ps2`, "1"},
	} {
		if got := rowsJoined(t, s, c.sql); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}
	wantDetail(t, s, `INSERT INTO ps VALUES (1, 10, 200, 'q')`, "23514", `no partition of relation "ps11" found for row`, "Partition key of the failing row contains (c) = (200).")
	wantDetail(t, s, `INSERT INTO ps VALUES (2, 11, 1, 'q')`, "23514", `no partition of relation "ps1" found for row`, "Partition key of the failing row contains (b) = (11).")
	wantDetail(t, s, `INSERT INTO ps VALUES (4, 10, 1, 'q')`, "23514", `no partition of relation "ps" found for row`, "Partition key of the failing row contains (a) = (4).")

	// An UPDATE on the root that changes the key of any level moves the row, with the triggers of both partitions.
	assertRows(t, rowsText(t, s, `UPDATE ps SET b = 20 WHERE c = 150 RETURNING a, b, c`), [][]string{{"1", "20", "150"}})
	assertRows(t, log(), [][]string{{"ps112", "DELETE", "(1,10,150,y)", "<NULL>"}, {"ps12", "INSERT", "<NULL>", "(1,20,150,y)"}})
	assertRows(t, rowsText(t, s, `UPDATE ps SET c = 120 WHERE c = 1 AND b = 20 RETURNING a, b, c`), [][]string{{"1", "20", "120"}})
	assertRows(t, log(), [][]string{{"ps12", "UPDATE", "(1,20,1,w)", "(1,20,120,w)"}})
	wantDetail(t, s, `UPDATE ps SET c = 500 WHERE c = 99`, "23514", `no partition of relation "ps11" found for row`, "Partition key of the failing row contains (c) = (500).")

	// An UPDATE of a partition that sets a key above it keeps the row in it, or fails; a key below it moves the row within it.
	assertRows(t, rowsText(t, s, `UPDATE ps111 SET c = c, a = 1 + a - a WHERE c = 5 RETURNING a, c`), [][]string{{"1", "5"}})
	wantDetail(t, s, `UPDATE ps111 SET c = 100 WHERE c = 5`, "23514", `new row for relation "ps111" violates partition constraint`, "Failing row contains (1, 10, 100, x).")
	wantDetail(t, s, `UPDATE ps111 SET a = 3 WHERE c = 5`, "23514", `new row for relation "ps111" violates partition constraint`, "Failing row contains (3, 10, 5, x).")
	wantDetail(t, s, `UPDATE ps11 SET b = 11 WHERE c = 5`, "23514", `new row for relation "ps11" violates partition constraint`, "Failing row contains (1, 11, 5, x).")
	wantDetail(t, s, `UPDATE ps11 SET c = 200 WHERE c = 5`, "23514", `no partition of relation "ps11" found for row`, "Partition key of the failing row contains (c) = (200).")
	assertRows(t, rowsText(t, s, `UPDATE ps11 SET v = v || '!' RETURNING c`), [][]string{{"5"}, {"99"}})
	assertRows(t, rowsText(t, s, `DELETE FROM ps1 WHERE a = 2 RETURNING c`), [][]string{{"99"}})
	assertRows(t, rowsText(t, s, `DELETE FROM ps112 RETURNING c`), [][]string(nil))
	assertRows(t, log(), nil)

	// DELETE on the root fires the triggers of the partitions that have the rows.
	mustRun(t, s, `DELETE FROM ps WHERE c = 120`)
	assertRows(t, log(), [][]string{{"ps12", "DELETE", "(1,20,120,w)", "<NULL>"}})
	mustRun(t, s, `DELETE FROM ps WHERE c = 150`)
	assertRows(t, log(), [][]string{{"ps12", "DELETE", "(1,20,150,y)", "<NULL>"}})

	// TRUNCATE of a partitioned partition takes the partitions below it and nothing else; TRUNCATE of the root takes all.
	mustRun(t, s, `INSERT INTO ps VALUES (1, 10, 7, 'a'), (1, 20, 8, 'b'), (3, 5, 9, 'c')`)
	mustRun(t, s, `TRUNCATE ps11`)
	wantOne(t, s, `SELECT count(*) FROM ps`, "3")
	mustRun(t, s, `TRUNCATE ps1`)
	assertRows(t, rowsText(t, s, `SELECT a, b, c FROM ps ORDER BY c`), [][]string{{"3", "1", "1"}, {"3", "5", "9"}})
	mustRun(t, s, `TRUNCATE ps`)
	wantOne(t, s, `SELECT count(*) FROM ps`, "0")
	wantSQLErr(t, s, `TRUNCATE ONLY ps1`, "42809", `cannot truncate only a partitioned table`)

	// COPY into the root goes down the levels.
	in := &copyCapture{in: []string{"1\t10\t5\tx\n2\t20\t6\ty\n"}}
	if err := s.Simple(t.Context(), `COPY ps FROM STDIN`, in); err != nil || len(in.tags) != 1 || in.tags[0] != "COPY 2" {
		t.Fatalf("COPY FROM into the root: tags %v, error %v", in.tags, err)
	}
	wantOne(t, s, `SELECT count(*) FROM ps111`, "1")
	wantOne(t, s, `SELECT count(*) FROM ps12`, "1")

	// DROP of a partitioned partition takes the partitions below it and their rows.
	mustRun(t, s, `DROP TABLE ps1`)
	wantOne(t, s, `SELECT count(*) FROM ps`, "0")
	wantSQLErr(t, s, `SELECT * FROM ps111`, "42P01", `relation "ps111" does not exist`)
	wantDetail(t, s, `INSERT INTO ps VALUES (1, 10, 5, 'x')`, "23514", `no partition of relation "ps" found for row`, "Partition key of the failing row contains (a) = (1).")
}

// TestPartitionedTableoid: tableoid is the OID of the table, or of the partition that holds the row, at any depth and
// for a partitioned table with and without a DEFAULT partition; the other system columns stay 0A000.
func TestPartitionedTableoid(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE to_plain (n int);
		INSERT INTO to_plain VALUES (1);
		CREATE TABLE to_r (a int, b int) PARTITION BY RANGE (a, b);
		CREATE TABLE to_r1 PARTITION OF to_r FOR VALUES FROM (MINVALUE, MINVALUE) TO (10, 5);
		CREATE TABLE to_r2 PARTITION OF to_r FOR VALUES FROM (10, 5) TO (MAXVALUE, MAXVALUE);
		INSERT INTO to_r VALUES (1, 1), (10, 4), (10, 5), (11, 0);
		CREATE TABLE to_s (a int, b int) PARTITION BY LIST (a);
		CREATE TABLE to_s1 PARTITION OF to_s FOR VALUES IN (1) PARTITION BY LIST (b);
		CREATE TABLE to_s11 PARTITION OF to_s1 FOR VALUES IN (1);
		CREATE TABLE to_s1d PARTITION OF to_s1 DEFAULT;
		CREATE TABLE to_s2 PARTITION OF to_s FOR VALUES IN (2);
		INSERT INTO to_s VALUES (1, 1), (1, 2), (2, 1);`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT tableoid::regclass FROM to_plain`, "to_plain"},
		{`SELECT tableoid::regclass FROM to_r ORDER BY a, b`, "to_r1;to_r1;to_r2;to_r2"},
		{`SELECT tableoid::regclass FROM to_r2 ORDER BY a, b`, "to_r2;to_r2"},
		{`SELECT tableoid::regclass FROM ONLY to_r`, ""},
		{`SELECT tableoid::regclass, a, b FROM to_s ORDER BY a, b`, "to_s11|1|1;to_s1d|1|2;to_s2|2|1"},
		{`SELECT tableoid::regclass FROM to_s1 ORDER BY b`, "to_s11;to_s1d"},
		{`SELECT count(*) FROM to_s WHERE tableoid = 'to_s1d'::regclass`, "1"},
		{`SELECT tableoid::regclass, count(*) FROM to_s GROUP BY tableoid ORDER BY 1`, "to_s11|1;to_s1d|1;to_s2|1"},
		{`SELECT x.tableoid::regclass, y.tableoid::regclass FROM to_s x JOIN to_s2 y ON x.a = y.a`, "to_s2|to_s2"},
		{`UPDATE to_s SET b = 2 WHERE a = 2 RETURNING tableoid::regclass, b`, "to_s2|2"},
		{`UPDATE to_s SET a = 2 WHERE b = 2 AND a = 1 RETURNING tableoid::regclass, a`, "to_s2|2"},
		{`DELETE FROM to_s WHERE b = 1 RETURNING tableoid::regclass`, "to_s11"},
	} {
		if got := rowsJoined(t, s, c.sql); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}
	// A catalog table has its own OID, which is what the query of psql's \dL joins on.
	wantOne(t, s, `SELECT DISTINCT tableoid::regclass FROM pg_catalog.pg_language`, "pg_language")
	if _, err := run(s, psqlQueries[`\dL`]); err != nil {
		t.Errorf(`psql \dL: %v`, err)
	}
	if got := rowsJoined(t, s, psqlQueries[`\dL`]); got != "plpgsql|postgres|t|PL/pgSQL procedural language" {
		t.Errorf(`psql \dL lists %q, want plpgsql`, got)
	}
	wantSQLErr(t, s, `SELECT xmin FROM to_r`, "0A000", "system columns are not supported in pqlite yet")
	wantSQLErr(t, s, `SELECT xmin FROM to_plain`, "0A000", "system columns are not supported in pqlite yet")
}

// TestPartitionedUpsertMove: ON CONFLICT DO UPDATE changes a row in place, and one that would leave its partition is
// 0A000 as in PostgreSQL (ExecCrossPartitionUpdate, nodeModifyTable.c:1971), at any depth and for any key column.
func TestPartitionedUpsertMove(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE uk (a int, b int, v int, PRIMARY KEY (a, b)) PARTITION BY RANGE (a);
		CREATE TABLE uk1 PARTITION OF uk FOR VALUES FROM (0) TO (10);
		CREATE TABLE uk2 PARTITION OF uk FOR VALUES FROM (10) TO (20) PARTITION BY LIST (b);
		CREATE TABLE uk21 PARTITION OF uk2 FOR VALUES IN (1);
		CREATE TABLE uk22 PARTITION OF uk2 FOR VALUES IN (2);
		INSERT INTO uk VALUES (1, 1, 0), (11, 1, 0);`)
	const msg, detail = "invalid ON UPDATE specification", "The result tuple would appear in a different partition than the original tuple."
	wantDetail(t, s, `INSERT INTO uk VALUES (1, 1, 5) ON CONFLICT (a, b) DO UPDATE SET a = 12`, "0A000", msg, detail)
	wantDetail(t, s, `INSERT INTO uk VALUES (11, 1, 5) ON CONFLICT (a, b) DO UPDATE SET b = 2`, "0A000", msg, detail)
	wantDetail(t, s, `INSERT INTO uk VALUES (11, 1, 5) ON CONFLICT (a, b) DO UPDATE SET a = 5, b = excluded.b`, "0A000", msg, detail)
	wantDetail(t, s, `INSERT INTO uk VALUES (1, 1, 5) ON CONFLICT (a, b) DO UPDATE SET a = 99`, "0A000", msg, detail)
	wantOne(t, s, `SELECT count(*) FROM uk1 WHERE a = 1 AND b = 1 AND v = 0`, "1")
	wantOne(t, s, `SELECT count(*) FROM uk21 WHERE a = 11 AND b = 1 AND v = 0`, "1")
	// Not a move: the key stays in its partition, or is set to what it is.
	if got := rowsJoined(t, s, `INSERT INTO uk VALUES (1, 1, 5) ON CONFLICT (a, b) DO UPDATE SET a = excluded.a, v = excluded.v RETURNING tableoid::regclass, a, b, v`); got != "uk1|1|1|5" {
		t.Errorf("DO UPDATE with the key as it is RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `INSERT INTO uk VALUES (1, 1, 6) ON CONFLICT (a, b) DO UPDATE SET a = 2, v = excluded.v RETURNING tableoid::regclass, a, b, v`); got != "uk1|2|1|6" {
		t.Errorf("DO UPDATE with a key inside the partition RETURNING %s", got)
	}
	// A condition that fails leaves the row, and the move with it.
	mustRun(t, s, `INSERT INTO uk VALUES (2, 1, 6) ON CONFLICT (a, b) DO UPDATE SET a = 12 WHERE false`)
	wantOne(t, s, `SELECT count(*) FROM uk1`, "1")

	// With a row trigger on the partition the update goes through the trigger path, and the check holds there too.
	mustRun(t, s, `
		CREATE TABLE uk_log (o text, n text);
		CREATE FUNCTION uk_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO uk_log VALUES (OLD::text, NEW::text); RETURN NEW; END $$;
		CREATE TRIGGER uk_t AFTER UPDATE ON uk1 FOR EACH ROW EXECUTE FUNCTION uk_fn()`)
	wantDetail(t, s, `INSERT INTO uk VALUES (2, 1, 7) ON CONFLICT (a, b) DO UPDATE SET a = 13`, "0A000", msg, detail)
	wantOne(t, s, `SELECT count(*) FROM uk_log`, "0")
	mustRun(t, s, `INSERT INTO uk VALUES (2, 1, 7) ON CONFLICT (a, b) DO UPDATE SET a = 3, v = excluded.v`)
	wantOne(t, s, `SELECT o || ' ' || n FROM uk_log`, "(2,1,6) (3,1,7)")
}

// TestPartitionRangeKeyWithoutComparison: a RANGE key of a type that pqlite cannot compare bounds of (a composite) is 0A000 where the table is made, not an internal error when a partition is.
func TestPartitionRangeKeyWithoutComparison(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE rk_pair AS (a int, b text)`)
	wantSQLErr(t, s, `CREATE TABLE rk_cp (x rk_pair) PARTITION BY RANGE (x)`, "0A000", "a RANGE partition key of type rk_pair is not supported in pqlite yet")
	wantSQLErr(t, s, `CREATE TABLE rk_cp (a int, x rk_pair) PARTITION BY RANGE (a, x)`, "0A000", "a RANGE partition key of type rk_pair is not supported in pqlite yet")
	mustRun(t, s, `CREATE TABLE rk_ok (a int, x rk_pair) PARTITION BY LIST (a)`)
}

// TestPartitionedCopy is COPY of partitioned tables: TO from a partition, FROM into the root.
func TestPartitionedCopy(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE pc (k text NOT NULL, id int) PARTITION BY LIST (k)`)
	mustRun(t, s, `CREATE TABLE pca PARTITION OF pc FOR VALUES IN ('a')`)
	mustRun(t, s, `CREATE TABLE pcb PARTITION OF pc FOR VALUES IN ('b')`)
	in := &copyCapture{in: []string{"a\t1\nb\t2\na\t3\n"}}
	if err := s.Simple(t.Context(), `COPY pc FROM STDIN`, in); err != nil || len(in.tags) != 1 || in.tags[0] != "COPY 3" {
		t.Fatalf("COPY FROM into the root: tags %v, error %v", in.tags, err)
	}
	if got := copyOut(t, s, `COPY pca TO STDOUT`, "COPY 2"); got != "a\t1\na\t3\n" {
		t.Errorf("COPY of a partition %q", got)
	}
	_, err := run(s, `COPY pc TO STDOUT`)
	if err == nil {
		t.Fatalf("COPY of the root did not fail")
	}
	e := errOf(t, err)
	if e.Code != "42809" || e.Message != `cannot copy from partitioned table "pc"` || e.Hint != "Try the COPY (SELECT ...) TO variant." {
		t.Errorf("COPY of the root: %s %q HINT %q", e.Code, e.Message, e.Hint)
	}
	in = &copyCapture{in: []string{"z\t1\n"}}
	err = s.Simple(t.Context(), `COPY pc FROM STDIN`, in)
	if err == nil {
		t.Fatalf("COPY of a row that no partition takes did not fail")
	}
	if pe := errOf(t, err); pe.Code != "23514" || pe.Message != `no partition of relation "pc" found for row` {
		t.Errorf("COPY of a row that no partition takes: %s %q", pe.Code, pe.Message)
	}
	in = &copyCapture{in: []string{"a\t4\n"}}
	if err := s.Simple(t.Context(), `COPY pca FROM STDIN`, in); err != nil || len(in.tags) != 1 || in.tags[0] != "COPY 1" {
		t.Errorf("COPY FROM into a partition: tags %v, error %v", in.tags, err)
	}
	in = &copyCapture{in: []string{"b\t5\n"}}
	err = s.Simple(t.Context(), `COPY pca FROM STDIN`, in)
	if pe := errOf(t, err); pe.Code != "23514" || pe.Message != `new row for relation "pca" violates partition constraint` {
		t.Errorf("COPY into a partition of a row that it does not take: %v", err)
	}
	wantOne(t, s, `SELECT count(*) FROM pc`, "4")
}

// TestZitadelTableShapes runs the statements of Zitadel's cache connector against a tree of partitioned tables
// shaped like its 34_cache_schema.sql: a primary key and a foreign key between partitioned tables, an index on a
// partitioned table, and unlogged partitions with a DEFAULT one.
func TestZitadelTableShapes(t *testing.T) {
	s := open(t, nil)
	for _, q := range []string{
		`CREATE SCHEMA zc`,
		`CREATE TABLE zc.objects (cache_name varchar NOT NULL, id uuid NOT NULL DEFAULT gen_random_uuid(), created_at timestamptz NOT NULL DEFAULT now(),
			last_used_at timestamptz NOT NULL DEFAULT now(), payload jsonb, PRIMARY KEY (cache_name, id)) PARTITION BY LIST (cache_name)`,
		`CREATE TABLE zc.string_keys (cache_name varchar NOT NULL, index_id smallint NOT NULL, index_key text NOT NULL, object_id uuid NOT NULL,
			PRIMARY KEY (cache_name, index_id, index_key), FOREIGN KEY (cache_name, object_id) REFERENCES zc.objects (cache_name, id) ON DELETE CASCADE) PARTITION BY LIST (cache_name)`,
		`CREATE INDEX IF NOT EXISTS string_keys_object_id_idx ON zc.string_keys (cache_name, object_id)`,
		`CREATE UNLOGGED TABLE zc.objects_default PARTITION OF zc.objects DEFAULT`,
		`CREATE UNLOGGED TABLE zc.string_keys_default PARTITION OF zc.string_keys DEFAULT`,
		`CREATE UNLOGGED TABLE zc.objects_instance PARTITION OF zc.objects FOR VALUES IN ('instance')`,
		`CREATE UNLOGGED TABLE zc.string_keys_instance PARTITION OF zc.string_keys FOR VALUES IN ('instance')`,
	} {
		mustRun(t, s, q)
	}
	upsert := func(name string) string {
		return fmt.Sprintf(`WITH obj AS (INSERT INTO zc.objects (cache_name, payload) VALUES ('%[1]s', '{"n": 1}'::jsonb) RETURNING id)
			INSERT INTO zc.string_keys (cache_name, index_id, index_key, object_id) SELECT '%[1]s', k.i, k.key, obj.id FROM obj, (VALUES (1::smallint, 'a'), (2::smallint, 'b')) AS k (i, key)
			ON CONFLICT (cache_name, index_id, index_key) DO UPDATE SET object_id = EXCLUDED.object_id`, name)
	}
	for _, name := range []string{"instance", "other", "instance"} {
		mustRun(t, s, upsert(name))
	}
	wantOne(t, s, `SELECT count(*) FROM zc.objects`, "3")
	wantOne(t, s, `SELECT count(*) FROM zc.objects_instance`, "2")
	wantOne(t, s, `SELECT count(*) FROM zc.objects_default`, "1")
	// The second upsert of the instance took over its two keys, which leaves the first object without any.
	wantOne(t, s, `SELECT count(*) FROM zc.string_keys`, "4")
	wantOne(t, s, `SELECT count(*) FROM zc.string_keys_instance`, "2")
	if got := rowsJoined(t, s, `UPDATE zc.objects SET last_used_at = now() WHERE cache_name = 'instance' RETURNING cache_name`); got != "instance;instance" {
		t.Errorf("UPDATE RETURNING %s", got)
	}
	if got := rowsJoined(t, s, `DELETE FROM zc.objects o WHERE o.cache_name = 'instance' AND NOT EXISTS (SELECT 1 FROM zc.string_keys k WHERE k.cache_name = o.cache_name AND k.object_id = o.id) RETURNING o.cache_name`); got != "instance" {
		t.Errorf("DELETE of the object without keys RETURNING %s", got)
	}
	wantOne(t, s, `SELECT count(*) FROM zc.string_keys_instance`, "2")
	// A DELETE of the objects of one partition cascades to the keys of that partition only.
	mustRun(t, s, `DELETE FROM zc.objects_instance`)
	wantOne(t, s, `SELECT count(*) FROM zc.string_keys`, "2")
	wantOne(t, s, `SELECT count(*) FROM zc.string_keys_default`, "2")
	mustRun(t, s, `DELETE FROM zc.objects WHERE cache_name = 'other'`)
	wantOne(t, s, `SELECT count(*) FROM zc.string_keys`, "0")
}

// TestPartitionedWith: a part of a WITH statement that changes a partitioned table, and a part that reads a partition or
// ONLY the table, finds the rows as the statement found them.
func TestPartitionedWith(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE wr (k text, v int) PARTITION BY LIST (k)`)
	mustRun(t, s, `CREATE TABLE wr_a PARTITION OF wr FOR VALUES IN ('a')`)
	mustRun(t, s, `CREATE TABLE wr_d PARTITION OF wr DEFAULT`)
	mustRun(t, s, `INSERT INTO wr VALUES ('a', 1), ('a', 3), ('b', 2)`)
	for _, c := range []struct{ sql, want string }{
		{`WITH d AS (DELETE FROM wr WHERE v = 3 RETURNING *) SELECT (SELECT count(*) FROM d), a.* FROM wr_a a ORDER BY v`, "1|a|1;1|a|3"},
		{`WITH d AS (UPDATE wr SET k = 'a' WHERE k = 'b' RETURNING *) SELECT * FROM wr_d, d`, "b|2|a|2"},
		{`WITH d AS (UPDATE wr SET v = v * 10 RETURNING *) SELECT x.*, (SELECT count(*) FROM d) FROM ONLY wr x`, ""},
		{`WITH d AS (UPDATE wr SET v = v * 10 RETURNING *) SELECT x.*, (SELECT count(*) FROM d) FROM wr_a x ORDER BY 2`, "a|10|2;a|20|2"},
		{`WITH d AS (INSERT INTO wr VALUES ('a', 7) RETURNING *) SELECT x.*, (SELECT count(*) FROM d) FROM wr_a x ORDER BY 2`, "a|100|1;a|200|1"},
	} {
		if got := rowsJoined(t, s, c.sql); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}
}

// TestPlpgsqlCatalogRows: the three functions that initdb gives plpgsql read like any pg_proc row, whose procost and
// prorows are real numbers, and PostgreSQL refuses to drop them (and the language), because extension plpgsql has them.
func TestPlpgsqlCatalogRows(t *testing.T) {
	s := open(t, nil)
	wantOne(t, s, `SELECT procost || ' ' || prorows FROM pg_proc WHERE proname = 'plpgsql_validator'`, "1 0")
	wantOne(t, s, `SELECT sum(procost) > 0 AND sum(prorows) >= 0 FROM pg_proc`, "t")
	wantOne(t, s, `SELECT count(*) FROM pg_proc WHERE procost >= 1 AND prorows >= 0`, oneInt(t, s, `SELECT count(*) FROM pg_proc`))
	wantOne(t, s, `SELECT count(*) FROM pg_depend WHERE deptype = 'e' AND refclassid = 'pg_extension'::regclass AND
		refobjid = (SELECT oid FROM pg_extension WHERE extname = 'plpgsql')`, "4")
	wantOne(t, s, `SELECT count(*) FROM pg_depend WHERE deptype = 'n' AND classid = 'pg_language'::regclass AND refclassid = 'pg_proc'::regclass AND
		objid = (SELECT oid FROM pg_language WHERE lanname = 'plpgsql')`, "3")
	for sql, want := range map[string]string{
		`DROP FUNCTION pg_catalog.plpgsql_inline_handler(internal)`: "cannot drop function plpgsql_inline_handler(internal) because extension plpgsql requires it",
		`DROP FUNCTION pg_catalog.plpgsql_call_handler()`:           "cannot drop function plpgsql_call_handler() because extension plpgsql requires it",
	} {
		_, err := run(s, sql)
		pe := wantErr(t, err, "2BP01", want)
		if pe.Hint != "You can drop extension plpgsql instead." {
			t.Errorf("%s: hint %q", sql, pe.Hint)
		}
	}
}
