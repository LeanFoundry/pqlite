package session

import "testing"

// An INSERT into a partition writes the row to the table of its tree when the row meets the partition constraint, with the
// defaults of the partition's own columns; a volatile default is drawn once for each row, and a row that the partition does not
// take is 23514 with the row as the table has it.
func TestPartitionInsert(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SEQUENCE pi_seq;
		CREATE TABLE pi (a int, b text DEFAULT 'root', n bigint) PARTITION BY RANGE (a);
		CREATE TABLE pi1 PARTITION OF pi FOR VALUES FROM (0) TO (10);
		CREATE TABLE pi2 PARTITION OF pi FOR VALUES FROM (10) TO (20);
		ALTER TABLE pi1 ALTER COLUMN b SET DEFAULT 'one';
		ALTER TABLE pi1 ALTER COLUMN n SET DEFAULT nextval('pi_seq')`)
	assertRows(t, rowsText(t, s, `INSERT INTO pi1 (a) VALUES (1), (2) RETURNING tableoid::regclass, a, b, n`),
		[][]string{{"pi1", "1", "one", "1"}, {"pi1", "2", "one", "2"}})
	assertRows(t, rowsText(t, s, `INSERT INTO pi1 (a) SELECT g FROM generate_series(3, 4) g RETURNING a, b, n`), [][]string{{"3", "one", "3"}, {"4", "one", "4"}})
	assertRows(t, rowsText(t, s, `INSERT INTO pi (a) VALUES (5) RETURNING tableoid::regclass, a, b`), [][]string{{"pi1", "5", "root"}})
	wantDetail(t, s, `INSERT INTO pi1 (a) VALUES (6), (10)`, "23514", `new row for relation "pi1" violates partition constraint`, "Failing row contains (10, one, 6).")
	wantDetail(t, s, `INSERT INTO pi1 (a) VALUES (NULL)`, "23514", `new row for relation "pi1" violates partition constraint`, "Failing row contains (null, one, 7).")
	wantOne(t, s, `SELECT count(*) FROM pi`, "5")
	mustRun(t, s, `INSERT INTO pi2 VALUES (10, 'x', 0)`)
	wantOne(t, s, `SELECT count(*) FROM pi2`, "1")
}

// ON CONFLICT DO NOTHING on a partition uses the unique indexes of its tree; DO UPDATE is 0A000.
func TestPartitionInsertOnConflict(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE pc1 (id int PRIMARY KEY, v text) PARTITION BY RANGE (id);
		CREATE TABLE pc1a PARTITION OF pc1 FOR VALUES FROM (0) TO (10);
		INSERT INTO pc1a VALUES (1, 'a')`)
	assertRows(t, rowsText(t, s, `INSERT INTO pc1a VALUES (1, 'dup'), (2, 'b') ON CONFLICT (id) DO NOTHING RETURNING id, v`), [][]string{{"2", "b"}})
	mustRun(t, s, `INSERT INTO pc1a VALUES (1, 'dup') ON CONFLICT DO NOTHING`)
	wantSQLErr(t, s, `INSERT INTO pc1a VALUES (1, 'dup') ON CONFLICT (id) DO UPDATE SET v = excluded.v`, "0A000", "INSERT ... ON CONFLICT DO UPDATE into a partition is not supported in pqlite yet")
	wantDetail(t, s, `INSERT INTO pc1a VALUES (11, 'out') ON CONFLICT DO NOTHING`, "23514", `new row for relation "pc1a" violates partition constraint`, "Failing row contains (11, out).")
	// The index is that of the table of the tree, where PostgreSQL names the partition's own.
	wantDetail(t, s, `INSERT INTO pc1a VALUES (1, 'dup')`, "23505", `duplicate key value violates unique constraint "pc1_pkey"`, "Key (id)=(1) already exists.")
	wantOne(t, s, `SELECT count(*) FROM pc1`, "2")
}

// A BEFORE INSERT trigger of a partition may change the key of the row within its bound; outside it the row fails the
// partition constraint with the row that the trigger made.
func TestPartitionInsertTrigger(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE pt (a int, b text) PARTITION BY RANGE (a);
		CREATE TABLE pt1 PARTITION OF pt FOR VALUES FROM (0) TO (10);
		CREATE TABLE pt_log (line text);
		CREATE FUNCTION pt_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO pt_log VALUES (TG_TABLE_NAME || ' ' || TG_WHEN || ' ' || TG_LEVEL);
			IF NEW.b = 'move' THEN NEW.a := NEW.a + 1; END IF;
			IF NEW.b = 'leave' THEN NEW.a := 50; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER pt_b BEFORE INSERT ON pt1 FOR EACH ROW EXECUTE FUNCTION pt_fn();
		CREATE TRIGGER pt_a AFTER INSERT ON pt1 FOR EACH STATEMENT EXECUTE FUNCTION pt_fn()`)
	assertRows(t, rowsText(t, s, `INSERT INTO pt1 VALUES (1, 'move') RETURNING a, b`), [][]string{{"2", "move"}})
	assertRows(t, rowsText(t, s, `SELECT line FROM pt_log ORDER BY line`), [][]string{{"pt1 AFTER STATEMENT"}, {"pt1 BEFORE ROW"}})
	wantDetail(t, s, `INSERT INTO pt1 VALUES (1, 'leave')`, "23514", `new row for relation "pt1" violates partition constraint`, "Failing row contains (50, leave).")
	wantOne(t, s, `SELECT count(*) FROM pt`, "1")
}

// An UPDATE of a key of a partition with a FROM that finds a target row twice writes one of the join rows, as PostgreSQL does, and
// the partition constraint is tested for that row only: the statement either succeeds with a row that meets the constraint or fails
// with the error that names the partition, whichever of the two rows it takes, never with a failure of the row that it drops.
func TestPartitionUpdateFromDuplicate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE q5 (a int, n int, v text) PARTITION BY RANGE (a);
		CREATE TABLE q5a PARTITION OF q5 FOR VALUES FROM (0) TO (10);
		CREATE TABLE q5b PARTITION OF q5 FOR VALUES FROM (10) TO (20);
		CREATE TABLE q5src (k int, nk int)`)
	for _, order := range []string{"(3, 4), (3, 50)", "(3, 50), (3, 4)", "(3, 50), (3, 51)", "(3, 4), (3, 5)"} {
		mustRun(t, s, `DELETE FROM q5; DELETE FROM q5src; INSERT INTO q5 VALUES (3, 12, 'r'); INSERT INTO q5src VALUES `+order)
		_, err := run(s, `UPDATE q5a t SET a = s.nk FROM q5src s WHERE t.a = s.k`)
		if err == nil {
			wantOne(t, s, `SELECT count(*) FROM q5a WHERE a < 10`, "1")
			continue
		}
		pe := wantErr(t, err, "23514", `new row for relation "q5a" violates partition constraint`)
		if pe.Detail != "Failing row contains (50, 12, r)." && pe.Detail != "Failing row contains (51, 12, r)." {
			t.Errorf("%s: detail %q", order, pe.Detail)
		}
		wantOne(t, s, `SELECT a FROM q5`, "3")
	}
}

// A volatile default of the key column is drawn once for each row that an INSERT into a partition writes, not once for the test of
// the partition constraint and again for the row (the source is computed once, MATERIALIZED).
func TestPartitionInsertVolatileKey(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SEQUENCE p9s;
		CREATE TABLE p9 (a int DEFAULT nextval('p9s'), v text) PARTITION BY RANGE (a);
		CREATE TABLE p9a PARTITION OF p9 FOR VALUES FROM (1) TO (100)`)
	assertRows(t, rowsText(t, s, `INSERT INTO p9a (v) SELECT 'z' FROM generate_series(1, 2) RETURNING a, v`), [][]string{{"1", "z"}, {"2", "z"}})
	assertRows(t, rowsText(t, s, `INSERT INTO p9a (v) VALUES ('y') RETURNING a, v`), [][]string{{"3", "y"}})
	assertRows(t, rowsText(t, s, `INSERT INTO p9a (v) VALUES ('x'), ('w') RETURNING a, v`), [][]string{{"4", "x"}, {"5", "w"}})
	wantOne(t, s, `SELECT count(*) FROM p9 WHERE a BETWEEN 1 AND 5`, "5")
}

// The replay of an INSERT into a partition whose source reads the table of its tree reads the rows as the statement found them,
// not those that the replay has written: the first failing row is the one of the statement.
func TestPartitionInsertReadsTree(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ph (a int PRIMARY KEY, v text) PARTITION BY RANGE (a);
		CREATE TABLE ph1 PARTITION OF ph FOR VALUES FROM (0) TO (10);
		CREATE TABLE ph2 PARTITION OF ph FOR VALUES FROM (10) TO (20);
		INSERT INTO ph VALUES (1, 'a'), (2, 'b'), (3, 'c'), (9, 'd'), (15, 'e')`)
	for _, c := range []struct{ src, row string }{{"ph", "(13, d)"}, {"ph1", "(13, d)"}, {"ph2", "(19, e)"}} {
		wantDetail(t, s, `INSERT INTO ph1 SELECT a + 4, v FROM `+c.src+` WHERE a >= 1`, "23514", `new row for relation "ph1" violates partition constraint`, "Failing row contains "+c.row+".")
	}
}
