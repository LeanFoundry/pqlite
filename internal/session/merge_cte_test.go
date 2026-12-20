package session

import (
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A SQL function may hold a MERGE, as it holds an INSERT, UPDATE or DELETE: as a statement, as the last statement of a
// function that returns its RETURNING list, and as the rows of a set-returning function.
func TestMergeInSQLFunction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mc_t (id integer PRIMARY KEY, v integer)")
	mustRun(t, s, "INSERT INTO mc_t VALUES (1, 10), (2, 20), (3, 30)")
	mustRun(t, s, `CREATE FUNCTION mc_void(k integer) RETURNS void LANGUAGE sql AS
		$$ MERGE INTO mc_t t USING (SELECT k AS id) s ON t.id = s.id WHEN MATCHED THEN DELETE $$`)
	mustRun(t, s, "SELECT mc_void(3)")
	if got := cells(t, s, "SELECT id FROM mc_t ORDER BY id"); got != "1;2" {
		t.Errorf("after mc_void: %s", got)
	}
	mustRun(t, s, `CREATE FUNCTION mc_one(integer, integer) RETURNS text LANGUAGE sql AS
		$$ MERGE INTO mc_t t USING (VALUES ($1, $2)) AS s(id, d) ON t.id = s.id
		   WHEN MATCHED THEN UPDATE SET v = t.v + s.d
		   WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.d)
		   RETURNING merge_action() || ' ' || t.v $$`)
	if got := cells(t, s, "SELECT mc_one(1, 5), mc_one(9, 7)"); got != "UPDATE 15|INSERT 7" {
		t.Errorf("mc_one: %s", got)
	}
	mustRun(t, s, `CREATE FUNCTION mc_all() RETURNS SETOF text LANGUAGE sql AS
		$$ MERGE INTO mc_t t USING (VALUES (1), (2), (4)) AS s(id) ON t.id = s.id
		   WHEN MATCHED AND t.id = 1 THEN DELETE
		   WHEN MATCHED THEN UPDATE SET v = 0
		   WHEN NOT MATCHED THEN INSERT VALUES (s.id, -1)
		   RETURNING merge_action() || ' ' || t.id $$`)
	if got := cells(t, s, "SELECT * FROM mc_all() ORDER BY 1"); got != "DELETE 1;INSERT 4;UPDATE 2" {
		t.Errorf("mc_all: %s", got)
	}
	// A statement before the last one runs for its effect.
	mustRun(t, s, `CREATE FUNCTION mc_two() RETURNS bigint LANGUAGE sql AS
		$$ MERGE INTO mc_t t USING (VALUES (2)) AS s(id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = 99;
		   SELECT count(*) FROM mc_t WHERE v = 99 $$`)
	if got := cells(t, s, "SELECT mc_two()"); got != "1" {
		t.Errorf("mc_two: %s", got)
	}
	// A function that is not VOLATILE may not change a table.
	mustRun(t, s, `CREATE FUNCTION mc_stable() RETURNS void LANGUAGE sql STABLE AS
		$$ MERGE INTO mc_t t USING (VALUES (2)) AS s(id) ON t.id = s.id WHEN MATCHED THEN DELETE $$`)
	_, err := run(s, "SELECT mc_stable()")
	wantErr(t, err, pgerr.FeatureNotSupported, "MERGE is not allowed in a non-volatile function")
}

// A MERGE that is the last statement of a SQL function with a result type but no RETURNING gives PostgreSQL's DETAIL, which
// names MERGE.
func TestMergeFunctionFinalStatementDetail(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mc_d (id integer)")
	for _, body := range []string{"", "MERGE INTO mc_d t USING mc_d s ON t.id = s.id WHEN MATCHED THEN DELETE"} {
		_, err := run(s, "CREATE FUNCTION mc_bad() RETURNS integer LANGUAGE sql AS $$"+body+"$$")
		pe := wantErr(t, err, pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return integer")
		if want := "Function's final statement must be SELECT or INSERT/UPDATE/DELETE/MERGE RETURNING."; pe.Detail != want {
			t.Errorf("body %q: detail %q, want %q", body, pe.Detail, want)
		}
	}
	mustRun(t, s, "SET check_function_bodies = off")
	mustRun(t, s, "CREATE FUNCTION mc_bad() RETURNS integer LANGUAGE sql AS ''")
	_, err := run(s, "SELECT mc_bad()")
	pe := wantErr(t, err, pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return integer")
	if want := "Function's final statement must be SELECT or INSERT/UPDATE/DELETE/MERGE RETURNING."; pe.Detail != want {
		t.Errorf("empty body at run time: detail %q, want %q", pe.Detail, want)
	}
}

// A PL/pgSQL MERGE sets FOUND (ROW_COUNT is GET DIAGNOSTICS, which pqlite refuses), takes parameters of the function, and with RETURNING ... INTO (STRICT) stores
// the row of its one action (merge.sql: "plpgsql parameters and results", "PL/pgSQL function with MERGE ... RETURNING ... INTO").
func TestMergeInPLpgSQL(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mp_t (id integer PRIMARY KEY, v integer)")
	mustRun(t, s, "INSERT INTO mp_t VALUES (1, 10), (2, 20), (3, 30)")
	mustRun(t, s, `CREATE FUNCTION mp_count(p_id integer, p_bal integer) RETURNS integer LANGUAGE plpgsql AS $$
		BEGIN
			MERGE INTO mp_t t USING (SELECT p_id AS sid) AS s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET v = t.v - p_bal;
			RETURN CASE WHEN FOUND THEN 1 ELSE 0 END;
		END $$`)
	if got := cells(t, s, "SELECT mp_count(3, 4), mp_count(9, 1)"); got != "1|0" {
		t.Errorf("mp_count: %s", got)
	}
	mustRun(t, s, `CREATE FUNCTION mp_into(sid int, delta int, OUT r_action text, OUT r_id int, OUT r_v int) LANGUAGE plpgsql AS $$
		BEGIN
			MERGE INTO mp_t t USING (VALUES ($1, $2)) AS s(sid, delta) ON t.id = s.sid
			WHEN MATCHED THEN UPDATE SET v = t.v + s.delta
			WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
			RETURNING merge_action(), t.* INTO STRICT r_action, r_id, r_v;
		END $$`)
	if got := cells(t, s, "SELECT * FROM mp_into(3, 5)"); got != "UPDATE|3|31" {
		t.Errorf("mp_into(3, 5): %s", got)
	}
	if got := cells(t, s, "SELECT * FROM mp_into(7, 5)"); got != "INSERT|7|5" {
		t.Errorf("mp_into(7, 5): %s", got)
	}
}

// mcSetup makes the tables of the tests of MERGE in a WITH item: tgt holds 1, 2 and 3, src 1, 3 and 4.
func mcSetup(t *testing.T, s *Session) {
	t.Helper()
	mustRun(t, s, `
		CREATE TABLE tgt (tid integer PRIMARY KEY, balance integer);
		CREATE TABLE src (sid integer, delta integer);
		CREATE TABLE tgt_log (tid integer NOT NULL, last_change text);
		INSERT INTO tgt VALUES (1, 10), (2, 20), (3, 30);
		INSERT INTO src VALUES (1, 1), (3, 3), (4, 4);
		INSERT INTO tgt_log VALUES (1, 'Original value');
	`)
}

const mcAll = `MERGE INTO tgt t USING src s ON t.tid = s.sid
	WHEN MATCHED AND t.tid >= 2 THEN UPDATE SET balance = t.balance + s.delta
	WHEN NOT MATCHED THEN INSERT (tid, balance) VALUES (s.sid, s.delta)
	WHEN MATCHED AND t.tid < 2 THEN DELETE`

// A MERGE in a WITH item gives its RETURNING list to the main statement, which reads the table as the statement found it.
// The expected rows are what PostgreSQL 18.7 prints (golden dml/merge_cte).
func TestMergeCTE(t *testing.T) {
	s := open(t, nil)
	mcSetup(t, s)
	assertRows(t, rowsText(t, s, `WITH m AS (`+mcAll+` RETURNING merge_action() AS action, old.balance AS old_balance, new.balance AS new_balance, t.*) SELECT * FROM m ORDER BY tid`),
		[][]string{{"DELETE", "10", "<NULL>", "1", "10"}, {"UPDATE", "30", "33", "3", "33"}, {"INSERT", "<NULL>", "4", "4", "4"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt ORDER BY tid`), [][]string{{"2", "20"}, {"3", "33"}, {"4", "4"}})

	mcReset := func() {
		mustRun(t, s, `DELETE FROM tgt; INSERT INTO tgt VALUES (1, 10), (2, 20), (3, 30); DELETE FROM tgt_log; INSERT INTO tgt_log VALUES (1, 'Original value')`)
	}
	mcReset()
	assertRows(t, rowsText(t, s, `WITH m AS (MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta) RETURNING merge_action() AS action, t.tid)
		SELECT m.action, m.tid, (SELECT count(*) FROM tgt) AS rows_seen FROM m ORDER BY m.tid`),
		[][]string{{"DELETE", "1", "3"}, {"DELETE", "3", "3"}, {"INSERT", "4", "3"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt ORDER BY tid`), [][]string{{"2", "20"}, {"4", "4"}})

	// An item that the main statement does not read runs all the same.
	mcReset()
	assertRows(t, rowsText(t, s, `WITH m AS (MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN UPDATE SET balance = 0) SELECT count(*) FROM tgt WHERE balance = 0`), [][]string{{"0"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt ORDER BY tid`), [][]string{{"1", "0"}, {"2", "20"}, {"3", "0"}})

	// An item that reads the RETURNING list of another.
	mcReset()
	assertRows(t, rowsText(t, s, `WITH m AS (`+mcAll+` RETURNING merge_action() AS action, t.tid, new.balance AS new_balance,
			CASE merge_action() WHEN 'INSERT' THEN 'Inserted ' || t.tid WHEN 'UPDATE' THEN 'Added ' || s.delta || ' to balance' WHEN 'DELETE' THEN 'Removed ' || t.tid END AS description),
		m2 AS (MERGE INTO tgt_log l USING m ON l.tid = m.tid WHEN MATCHED THEN UPDATE SET last_change = m.description WHEN NOT MATCHED THEN INSERT VALUES (m.tid, m.description)
			RETURNING m.action, m.new_balance, merge_action() AS log_action, old.last_change AS old_log, new.last_change AS new_log, l.*)
		SELECT * FROM m2 ORDER BY tid`),
		[][]string{
			{"DELETE", "<NULL>", "UPDATE", "Original value", "Removed 1", "1", "Removed 1"},
			{"UPDATE", "33", "INSERT", "<NULL>", "Added 3 to balance", "3", "Added 3 to balance"},
			{"INSERT", "4", "INSERT", "<NULL>", "Inserted 4", "4", "Inserted 4"},
		})

	// The main statement is an INSERT or a DELETE that reads the item.
	mcReset()
	mustRun(t, s, `CREATE TABLE changed (tid integer, what text)`)
	mustRun(t, s, `WITH m AS (MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta) RETURNING merge_action() AS action, t.tid)
		INSERT INTO changed SELECT tid, action FROM m`)
	assertRows(t, rowsText(t, s, `SELECT * FROM changed ORDER BY tid`), [][]string{{"1", "UPDATE"}, {"3", "UPDATE"}, {"4", "INSERT"}})
	mustRun(t, s, `WITH m AS (MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN DELETE RETURNING t.tid) DELETE FROM changed WHERE tid IN (SELECT tid FROM m)`)
	assertRows(t, rowsText(t, s, `SELECT * FROM changed ORDER BY tid`), [][]string{})

	// An item with another data-modifying item, and one whose source is another WITH item.
	mcReset()
	assertRows(t, rowsText(t, s, `WITH ins AS (INSERT INTO tgt VALUES (9, 90) RETURNING tid),
		m AS (MERGE INTO tgt_log l USING (SELECT tid FROM ins) i ON l.tid = i.tid WHEN NOT MATCHED THEN INSERT VALUES (i.tid, 'from ins') RETURNING l.*),
		del AS (DELETE FROM src WHERE sid = 4 RETURNING sid)
		SELECT (SELECT count(*) FROM m) AS merged, (SELECT count(*) FROM del) AS deleted`), [][]string{{"1", "1"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt_log ORDER BY tid`), [][]string{{"1", "Original value"}, {"9", "from ins"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM src ORDER BY sid`), [][]string{{"1", "1"}, {"3", "3"}})
	assertRows(t, rowsText(t, s, `WITH ds AS (SELECT sid, delta * 100 AS big FROM src),
		m AS (MERGE INTO tgt t USING ds ON t.tid = ds.sid WHEN MATCHED THEN UPDATE SET balance = ds.big RETURNING t.*) SELECT * FROM m ORDER BY tid`),
		[][]string{{"1", "100"}, {"3", "300"}})
}

// A statement that fails in the item or after it is undone as a whole: the other items, the main statement and the item.
func TestMergeCTEErrors(t *testing.T) {
	s := open(t, nil)
	mcSetup(t, s)
	_, err := run(s, `WITH ins AS (INSERT INTO tgt_log VALUES (7, 'seven') RETURNING tid),
		m AS (MERGE INTO tgt t USING (VALUES (1, 5), (1, 6)) AS s(sid, delta) ON t.tid = s.sid WHEN MATCHED THEN UPDATE SET balance = s.delta RETURNING t.tid)
		SELECT * FROM m`)
	pe := wantErr(t, err, pgerr.CardinalityViolation, "MERGE command cannot affect row a second time")
	if pe.Hint != "Ensure that not more than one source row matches any one target row." {
		t.Errorf("hint %q", pe.Hint)
	}
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt_log ORDER BY tid`), [][]string{{"1", "Original value"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt ORDER BY tid`), [][]string{{"1", "10"}, {"2", "20"}, {"3", "30"}})

	_, err = run(s, `WITH m AS (MERGE INTO tgt t USING (VALUES (2, 5)) AS s(sid, delta) ON t.tid = s.sid + 1 WHEN MATCHED THEN UPDATE SET tid = 1 RETURNING t.tid) SELECT * FROM m`)
	pe = wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "tgt_pkey"`)
	if pe.Detail != "Key (tid)=(1) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, `WITH m AS (MERGE INTO tgt t USING (VALUES (7, 1)) AS s(sid, delta) ON t.tid = s.sid WHEN NOT MATCHED THEN INSERT VALUES (NULL, s.delta) RETURNING t.tid) SELECT * FROM m`)
	pe = wantErr(t, err, pgerr.NotNullViolation, `null value in column "tid" of relation "tgt" violates not-null constraint`)
	if pe.Detail != "Failing row contains (null, 1)." {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, `WITH m AS (MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN DELETE) SELECT * FROM m`)
	wantErr(t, err, pgerr.FeatureNotSupported, `WITH query "m" does not have a RETURNING clause`)
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt ORDER BY tid`), [][]string{{"1", "10"}, {"2", "20"}, {"3", "30"}})
}

// A MERGE in a WITH item in the body of a SQL function and of a PL/pgSQL function.
func TestMergeCTEInFunction(t *testing.T) {
	s := open(t, nil)
	mcSetup(t, s)
	mustRun(t, s, `CREATE FUNCTION merge_cte_func(integer, integer) RETURNS text LANGUAGE sql AS
		$$ WITH m AS (MERGE INTO tgt t USING (VALUES ($1, $2)) AS s(sid, delta) ON t.tid = s.sid
			WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
			RETURNING merge_action() AS action, t.balance)
		SELECT action || ' ' || balance FROM m $$`)
	assertRows(t, rowsText(t, s, `SELECT merge_cte_func(1, 5), merge_cte_func(8, 80)`), [][]string{{"UPDATE 15", "INSERT 80"}})
	mustRun(t, s, `CREATE FUNCTION merge_cte_pl(k integer, d integer) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r text;
		BEGIN
			WITH m AS (MERGE INTO tgt t USING (VALUES (k, d)) AS s(sid, delta) ON t.tid = s.sid
				WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
				RETURNING merge_action() AS action, t.balance)
			SELECT action || ' ' || balance INTO r FROM m;
			RETURN r;
		END $$`)
	assertRows(t, rowsText(t, s, `SELECT merge_cte_pl(2, 5), merge_cte_pl(9, 90)`), [][]string{{"UPDATE 25", "INSERT 90"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM tgt ORDER BY tid`), [][]string{{"1", "15"}, {"2", "25"}, {"3", "30"}, {"8", "80"}, {"9", "90"}})
}

// What a MERGE in a WITH item cannot do is 0A000: a target that an earlier item changed (it would find the rows of the table as the
// statement found them in PostgreSQL), a second item with triggers, and an item in a statement whose parts change related tables.
func TestMergeCTERefusals(t *testing.T) {
	s := open(t, nil)
	mcSetup(t, s)
	mustRun(t, s, `CREATE TABLE mc_child (id integer PRIMARY KEY, tid integer REFERENCES tgt)`)
	for _, c := range []struct{ sql, msg string }{
		{`WITH ins AS (INSERT INTO tgt_log VALUES (9, 'x') RETURNING tid), m AS (MERGE INTO tgt_log t USING src s ON t.tid = s.sid WHEN MATCHED THEN DELETE RETURNING t.tid) SELECT * FROM ins`,
			"a MERGE of a table that an earlier part of a WITH statement changed"},
		{`WITH m AS (MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN UPDATE SET balance = t.balance + 1 RETURNING t.tid), ins AS (INSERT INTO mc_child SELECT tid, tid FROM m RETURNING id) SELECT * FROM ins`,
			"a MERGE in a WITH item in a statement whose parts change related tables"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, c.msg+" is not supported in pqlite yet")
	}
}

// A MERGE in a WITH item on a table with triggers fires the BEFORE triggers with the item and the AFTER triggers when the whole
// statement is done, as an INSERT, UPDATE or DELETE item does (golden trigger/merge_cte, recorded on PostgreSQL 18.7).
func TestMergeCTETriggers(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tc_target (tid integer PRIMARY KEY, balance integer);
		CREATE TABLE tc_source (sid integer, delta integer);
		CREATE TABLE tc_other (id integer);
		INSERT INTO tc_target VALUES (1, 10), (2, 20), (3, 30);
		INSERT INTO tc_source VALUES (2, 5), (3, 20), (4, 40);
		CREATE FUNCTION tc_log() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE line text;
		BEGIN
			line := TG_WHEN || ' ' || TG_OP || ' ' || TG_LEVEL || ' trigger';
			IF TG_LEVEL = 'ROW' THEN
				IF TG_OP = 'INSERT' THEN line := line || format(' row: (%s,%s)', NEW.tid, NEW.balance);
				ELSIF TG_OP = 'UPDATE' THEN line := line || format(' row: (%s,%s) -> (%s,%s)', OLD.tid, OLD.balance, NEW.tid, NEW.balance);
				ELSE line := line || format(' row: (%s,%s)', OLD.tid, OLD.balance);
				END IF;
			END IF;
			RAISE NOTICE '%', line;
			IF TG_WHEN = 'BEFORE' AND TG_LEVEL = 'ROW' THEN
				IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
				IF TG_OP = 'INSERT' AND NEW.tid = 5 THEN RETURN NULL; END IF;
				NEW.balance := NEW.balance + 1;
				RETURN NEW;
			END IF;
			RETURN NULL;
		END $$;
		CREATE TRIGGER mc_bsi BEFORE INSERT ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_bsu BEFORE UPDATE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_bsd BEFORE DELETE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_asi AFTER INSERT ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_asu AFTER UPDATE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_asd AFTER DELETE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_bri BEFORE INSERT ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_bru BEFORE UPDATE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_brd BEFORE DELETE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_ari AFTER INSERT ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_aru AFTER UPDATE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
		CREATE TRIGGER mc_ard AFTER DELETE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
	`)
	check := func(name, sql string, want []string, rows [][]string) {
		t.Helper()
		mustRun(t, s, "BEGIN")
		defer mustRun(t, s, "ROLLBACK")
		c, err := run(s, sql)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := noticeMsgs(c); !slices.Equal(got, want) {
			t.Errorf("%s: notices\n got %q\nwant %q", name, got, want)
		}
		if rows != nil {
			assertRows(t, c.sets[0].rows, rows)
		}
	}
	check("all kinds", `WITH m AS (MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid
			WHEN MATCHED AND s.sid = 3 THEN DELETE WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
			RETURNING merge_action() AS action, t.tid, t.balance)
		SELECT * FROM m ORDER BY tid`, []string{
		"BEFORE INSERT STATEMENT trigger", "BEFORE UPDATE STATEMENT trigger", "BEFORE DELETE STATEMENT trigger",
		"BEFORE UPDATE ROW trigger row: (2,20) -> (2,25)", "BEFORE DELETE ROW trigger row: (3,30)", "BEFORE INSERT ROW trigger row: (4,40)",
		"AFTER UPDATE ROW trigger row: (2,20) -> (2,26)", "AFTER DELETE ROW trigger row: (3,30)", "AFTER INSERT ROW trigger row: (4,41)",
		"AFTER DELETE STATEMENT trigger", "AFTER UPDATE STATEMENT trigger", "AFTER INSERT STATEMENT trigger",
	}, [][]string{{"UPDATE", "2", "26"}, {"DELETE", "3", "30"}, {"INSERT", "4", "41"}})
	check("skipped row", `WITH m AS (MERGE INTO tc_target t USING (VALUES (4, 40), (5, 50)) AS s(sid, delta) ON t.tid = s.sid
			WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta) RETURNING t.tid)
		SELECT * FROM m ORDER BY tid`, []string{
		"BEFORE INSERT STATEMENT trigger", "BEFORE INSERT ROW trigger row: (4,40)", "BEFORE INSERT ROW trigger row: (5,50)",
		"AFTER INSERT ROW trigger row: (4,41)", "AFTER INSERT STATEMENT trigger",
	}, [][]string{{"4"}})
	check("insert", `WITH m AS (MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta RETURNING t.tid)
		INSERT INTO tc_other SELECT tid FROM m`, []string{
		"BEFORE UPDATE STATEMENT trigger", "BEFORE UPDATE ROW trigger row: (2,20) -> (2,25)", "BEFORE UPDATE ROW trigger row: (3,30) -> (3,50)",
		"AFTER UPDATE ROW trigger row: (2,20) -> (2,26)", "AFTER UPDATE ROW trigger row: (3,30) -> (3,51)", "AFTER UPDATE STATEMENT trigger",
	}, nil)
	check("not read", `WITH m AS (MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid WHEN MATCHED AND s.sid = 2 THEN DELETE) SELECT count(*) FROM tc_target`, []string{
		"BEFORE DELETE STATEMENT trigger", "BEFORE DELETE ROW trigger row: (2,20)", "AFTER DELETE ROW trigger row: (2,20)", "AFTER DELETE STATEMENT trigger",
	}, [][]string{{"3"}})
	check("snapshot", `WITH m AS (MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta) RETURNING t.tid)
		SELECT (SELECT count(*) FROM tc_target) AS before_count, count(*) AS merged FROM m`, []string{
		"BEFORE INSERT STATEMENT trigger", "BEFORE INSERT ROW trigger row: (4,40)", "AFTER INSERT ROW trigger row: (4,41)", "AFTER INSERT STATEMENT trigger",
	}, [][]string{{"3", "1"}})

	// A failing row stops the statement: the BEFORE triggers that ran have run, the AFTER triggers do not.
	mustRun(t, s, "BEGIN")
	c, err := run(s, `WITH m AS (MERGE INTO tc_target t USING (VALUES (1, 5), (1, 6)) AS s(sid, delta) ON t.tid = s.sid WHEN MATCHED THEN UPDATE SET balance = s.delta RETURNING t.tid) SELECT * FROM m`)
	wantErr(t, err, pgerr.CardinalityViolation, "MERGE command cannot affect row a second time")
	if got, want := noticeMsgs(c), []string{"BEFORE UPDATE STATEMENT trigger", "BEFORE UPDATE ROW trigger row: (1,10) -> (1,5)"}; !slices.Equal(got, want) {
		t.Errorf("failed: notices\n got %q\nwant %q", got, want)
	}
	mustRun(t, s, "ROLLBACK")
}

// The foreign keys of the target of a MERGE in a WITH item are tested at the end of the item, with PostgreSQL's errors.
func TestMergeCTEForeignKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE fk_parent (id integer PRIMARY KEY);
		CREATE TABLE fk_child (id integer PRIMARY KEY, pid integer REFERENCES fk_parent);
		INSERT INTO fk_parent VALUES (1), (2);
		INSERT INTO fk_child VALUES (10, 1);`)
	_, err := run(s, `WITH m AS (MERGE INTO fk_child c USING (VALUES (11, 5)) AS v(id, pid) ON c.id = v.id WHEN NOT MATCHED THEN INSERT VALUES (v.id, v.pid) RETURNING c.id) SELECT * FROM m`)
	pe := wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "fk_child" violates foreign key constraint "fk_child_pid_fkey"`)
	if pe.Detail != `Key (pid)=(5) is not present in table "fk_parent".` {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, `WITH m AS (MERGE INTO fk_parent p USING (VALUES (1)) AS v(id) ON p.id = v.id WHEN MATCHED THEN DELETE RETURNING p.id) SELECT * FROM m`)
	pe = wantErr(t, err, pgerr.ForeignKeyViolation, `update or delete on table "fk_parent" violates foreign key constraint "fk_child_pid_fkey" on table "fk_child"`)
	if pe.Detail != `Key (id)=(1) is still referenced from table "fk_child".` {
		t.Errorf("detail %q", pe.Detail)
	}
	assertRows(t, rowsText(t, s, `WITH m AS (MERGE INTO fk_parent p USING (VALUES (2)) AS v(id) ON p.id = v.id WHEN MATCHED THEN DELETE RETURNING p.id) SELECT * FROM m`), [][]string{{"2"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM fk_parent ORDER BY id`), [][]string{{"1"}})
}

// A MERGE in a WITH item takes the parameters of the statement, as PREPARE and EXECUTE give them, and the main statement may be
// the one that reads them as well.
func TestMergeCTEParams(t *testing.T) {
	s := open(t, nil)
	mcSetup(t, s)
	mustRun(t, s, `PREPARE mc_p (integer, integer) AS WITH m AS (MERGE INTO tgt t USING (SELECT $1 AS sid) s ON t.tid = s.sid
		WHEN MATCHED THEN UPDATE SET balance = t.balance + $2 WHEN NOT MATCHED THEN INSERT VALUES (s.sid, $2) RETURNING merge_action() AS action, t.tid, t.balance)
		SELECT * FROM m WHERE tid = $1`)
	assertRows(t, rowsText(t, s, `EXECUTE mc_p (1, 5)`), [][]string{{"UPDATE", "1", "15"}})
	assertRows(t, rowsText(t, s, `EXECUTE mc_p (7, 70)`), [][]string{{"INSERT", "7", "70"}})
	assertRows(t, rowsText(t, s, `EXECUTE mc_p (7, 1)`), [][]string{{"UPDATE", "7", "71"}})
}

// A WITH item that changes a table with triggers, in the body of a function, runs as it does in a statement of a client.
func TestTriggerCTEInFunction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_t (id int PRIMARY KEY, v text);
		CREATE FUNCTION tf_log() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE '% % % %', TG_WHEN, TG_OP, TG_LEVEL, NEW.id; RETURN NEW; END $$;
		CREATE TRIGGER tf_bi BEFORE INSERT ON tf_t FOR EACH ROW EXECUTE FUNCTION tf_log();
		CREATE TRIGGER tf_ai AFTER INSERT ON tf_t FOR EACH ROW EXECUTE FUNCTION tf_log();
		CREATE FUNCTION tf_ins(k integer) RETURNS integer LANGUAGE sql AS
			$$ WITH i AS (INSERT INTO tf_t VALUES (k, 'x') RETURNING id) SELECT id FROM i $$;
		CREATE FUNCTION tf_mrg(k integer) RETURNS text LANGUAGE sql AS
			$$ WITH m AS (MERGE INTO tf_t t USING (VALUES (k)) AS s(id) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, 'm') RETURNING merge_action() AS a, t.id)
			   SELECT a || t FROM (SELECT a, id::text AS t FROM m) q $$;`)
	c := mustRun(t, s, `SELECT tf_ins(1)`)
	if got, want := noticeMsgs(c), []string{"BEFORE INSERT ROW 1", "AFTER INSERT ROW 1"}; !slices.Equal(got, want) {
		t.Errorf("tf_ins: notices %q, want %q", got, want)
	}
	c = mustRun(t, s, `SELECT tf_mrg(2)`)
	if got, want := noticeMsgs(c), []string{"BEFORE INSERT ROW 2", "AFTER INSERT ROW 2"}; !slices.Equal(got, want) {
		t.Errorf("tf_mrg: notices %q, want %q", got, want)
	}
	assertRows(t, c.sets[0].rows, [][]string{{"INSERT2"}})
}

// A function that runs a MERGE, called for each row of a statement that is still reading, runs each time: the scratch tables of
// the MERGE of one call are gone before the next call makes them again.
func TestMergeInFunctionCalledForEachRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mf_t (k int PRIMARY KEY, v int);
		INSERT INTO mf_t VALUES (1, 10), (2, 20);
		CREATE FUNCTION mf_sql(int) RETURNS int VOLATILE LANGUAGE sql AS
			$$ MERGE INTO mf_t t USING (VALUES ($1)) s(k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET v = v + 1 WHEN NOT MATCHED THEN INSERT VALUES (s.k, 0) RETURNING t.v $$;
		CREATE FUNCTION mf_pl(int) RETURNS int LANGUAGE plpgsql AS
			$$ DECLARE r int; BEGIN MERGE INTO mf_t t USING (VALUES ($1)) s(k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET v = v + 1 RETURNING t.v INTO r; RETURN r; END $$;`)
	assertRows(t, rowsText(t, s, `SELECT mf_sql(1) FROM generate_series(1, 2)`), [][]string{{"11"}, {"12"}})
	assertRows(t, rowsText(t, s, `SELECT mf_sql(k) FROM mf_t ORDER BY k`), [][]string{{"13"}, {"21"}})
	assertRows(t, rowsText(t, s, `SELECT mf_pl(2) FROM generate_series(1, 2)`), [][]string{{"22"}, {"23"}})
	assertRows(t, rowsText(t, s, `SELECT mf_pl(k) FROM mf_t ORDER BY k`), [][]string{{"14"}, {"24"}})
}

// With triggers on the target, the function runs for each row of the statement that is still reading as it does without: the
// scratch tables of the triggers that SQLite cannot drop are renamed, and dropped when the statement is over.
func TestMergeInFunctionCalledForEachRowTriggers(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mg_p (k int PRIMARY KEY);
		INSERT INTO mg_p VALUES (1), (2);
		CREATE TABLE mg_t (k int PRIMARY KEY, v int);
		CREATE TABLE mg_c (k int REFERENCES mg_p, v int);
		INSERT INTO mg_t VALUES (1, 10), (2, 20);
		INSERT INTO mg_c VALUES (1, 10), (2, 20);
		CREATE FUNCTION mg_tf() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE TRIGGER mg_bu BEFORE UPDATE ON mg_t FOR EACH ROW EXECUTE FUNCTION mg_tf();
		CREATE TRIGGER mg_cu AFTER UPDATE ON mg_c FOR EACH ROW EXECUTE FUNCTION mg_tf();
		CREATE FUNCTION mg_f1(int) RETURNS int LANGUAGE sql AS
			$$ MERGE INTO mg_t t USING (VALUES ($1)) s(k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET v = v + 1 RETURNING t.v $$;
		CREATE FUNCTION mg_f2(int) RETURNS int LANGUAGE sql AS
			$$ MERGE INTO mg_c t USING (VALUES ($1)) s(k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET v = v + 1 RETURNING t.v $$;`)
	assertRows(t, rowsText(t, s, `SELECT mg_f1(1) FROM generate_series(1, 2)`), [][]string{{"11"}, {"12"}})
	assertRows(t, rowsText(t, s, `SELECT mg_f1(2)`), [][]string{{"21"}})
	assertRows(t, rowsText(t, s, `SELECT mg_f2(1) FROM generate_series(1, 2)`), [][]string{{"11"}, {"12"}})
	assertRows(t, rowsText(t, s, `SELECT mg_f2(2)`), [][]string{{"21"}})
}

// A second MERGE that needs other scratch tables than the first, in a statement that is still reading, is 0A000, also on the same
// target: the tables of the first cannot be dropped, and the same names are taken. In a statement of its own it runs.
func TestMergeInFunctionOtherScratchTables(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mo_t (k int PRIMARY KEY, v int);
		INSERT INTO mo_t VALUES (1, 10), (2, 20);
		CREATE FUNCTION mo_f1(int) RETURNS int LANGUAGE sql AS
			$$ MERGE INTO mo_t t USING (VALUES ($1)) s(k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET v = v + 1 RETURNING t.v $$;
		CREATE FUNCTION mo_f2(int) RETURNS text LANGUAGE sql AS
			$$ MERGE INTO mo_t t USING (VALUES ($1, 'x')) s(k, c) ON t.k = s.k WHEN MATCHED THEN DELETE RETURNING merge_action() || s.c $$;`)
	_, err := run(s, `SELECT mo_f1(1), mo_f2(3) FROM generate_series(1, 2)`)
	wantErr(t, err, pgerr.FeatureNotSupported, "a MERGE that needs other scratch tables than an earlier MERGE of the statement, which is still reading, is not supported in pqlite yet")
	assertRows(t, rowsText(t, s, `SELECT mo_f1(1)`), [][]string{{"11"}})
	assertRows(t, rowsText(t, s, `SELECT mo_f2(2)`), [][]string{{"DELETEx"}})
}
