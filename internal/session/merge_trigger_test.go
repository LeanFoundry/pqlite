package session

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// mtSetup makes a target table mt_t(id, v) with a log table, and a trigger function that logs what it is called for.
func mtSetup(t *testing.T) *Session {
	t.Helper()
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mt_t (id integer PRIMARY KEY, v integer);
		CREATE TABLE mt_s (id integer, v integer);
		CREATE TABLE mt_log (n serial, what text);
		INSERT INTO mt_t VALUES (1, 10), (2, 20), (3, 30);
		CREATE FUNCTION mt_f() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO mt_log (what) VALUES (TG_WHEN || ' ' || TG_LEVEL || ' ' || TG_OP || coalesce(' ' || NEW.id::text, '') || coalesce(' old ' || OLD.id::text, ''));
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			RETURN NEW;
		END $$`)
	return s
}

// sentRows is the rows that a statement sent, as cells shows them.
func sentRows(c *capture) string {
	if len(c.sets) == 0 {
		return ""
	}
	var rows []string
	for i, r := range c.sets[0].rows {
		f := make([]string, len(r))
		for j, v := range r {
			f[j] = v
			if c.sets[0].nils[i][j] {
				f[j] = "~"
			}
		}
		rows = append(rows, strings.Join(f, "|"))
	}
	return strings.Join(rows, ";")
}

func mtTriggers(t *testing.T, s *Session, level string, events ...string) {
	t.Helper()
	for _, when := range []string{"BEFORE", "AFTER"} {
		for _, ev := range events {
			name := "mt_" + strings.ToLower(when) + "_" + strings.ToLower(level) + "_" + strings.ToLower(ev)
			mustRun(t, s, "CREATE TRIGGER "+name+" "+when+" "+ev+" ON mt_t FOR EACH "+level+" EXECUTE FUNCTION mt_f()")
		}
	}
}

// The statement triggers of each kind of action that the MERGE has fire, also with no row and none for a DO NOTHING clause:
// BEFORE in the order INSERT, UPDATE, DELETE and AFTER in the order DELETE, UPDATE, INSERT (nodeModifyTable.c:4042-4112).
func TestMergeStatementTriggers(t *testing.T) {
	s := mtSetup(t)
	mtTriggers(t, s, "STATEMENT", "INSERT", "UPDATE", "DELETE")
	got, err := run(s, `MERGE INTO mt_t t USING mt_s s ON t.id = s.id
		WHEN MATCHED AND s.v = 1 THEN DELETE WHEN MATCHED AND s.v = 2 THEN DO NOTHING WHEN MATCHED THEN UPDATE SET v = s.v
		WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)`)
	if err != nil || got.tags[0] != "MERGE 0" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	want := "1|BEFORE STATEMENT INSERT;2|BEFORE STATEMENT UPDATE;3|BEFORE STATEMENT DELETE;4|AFTER STATEMENT DELETE;5|AFTER STATEMENT UPDATE;6|AFTER STATEMENT INSERT"
	if rows := cells(t, s, "SELECT n, what FROM mt_log ORDER BY n"); rows != want {
		t.Errorf("log %s, want %s", rows, want)
	}
	mustRun(t, s, "DELETE FROM mt_log")
	mustRun(t, s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN DO NOTHING")
	if rows := cells(t, s, "SELECT n, what FROM mt_log ORDER BY n"); rows != "" {
		t.Errorf("DO NOTHING fired %s", rows)
	}
}

// The row triggers of the three kinds fire for their rows, the BEFORE one before the write and the AFTER ones in the order of the
// rows, with the notices that they raise in that order.
func TestMergeRowTriggers(t *testing.T) {
	s := mtSetup(t)
	mtTriggers(t, s, "ROW", "INSERT", "UPDATE", "DELETE")
	mustRun(t, s, "INSERT INTO mt_s VALUES (2, 5), (3, 0), (4, 40)")
	mustRun(t, s, "DELETE FROM mt_log")
	got, err := run(s, `MERGE INTO mt_t t USING mt_s s ON t.id = s.id
		WHEN MATCHED AND s.v = 0 THEN DELETE WHEN MATCHED THEN UPDATE SET v = t.v + s.v
		WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)`)
	if err != nil || got.tags[0] != "MERGE 3" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	want := "BEFORE ROW UPDATE 2 old 2;BEFORE ROW DELETE old 3;BEFORE ROW INSERT 4;AFTER ROW UPDATE 2 old 2;AFTER ROW DELETE old 3;AFTER ROW INSERT 4"
	if rows := cells(t, s, "SELECT what FROM mt_log ORDER BY n"); rows != want {
		t.Errorf("log %s, want %s", rows, want)
	}
	if rows := cells(t, s, "SELECT id, v FROM mt_t ORDER BY id"); rows != "1|10;2|25;4|40" {
		t.Errorf("rows %s", rows)
	}
}

// A BEFORE ROW trigger that returns NULL skips the row: it is not counted, not returned, and queues no AFTER trigger. The
// ROW_COUNT and FOUND of a DO block see the rows that were written only.
func TestMergeBeforeRowSkips(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, `CREATE FUNCTION mt_skip() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.id = 2 THEN RETURN NULL; END IF; RETURN NEW; END $$`)
	mustRun(t, s, "CREATE TRIGGER mt_skip BEFORE UPDATE ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_skip()")
	mustRun(t, s, "CREATE TRIGGER mt_after AFTER UPDATE ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_f()")
	mustRun(t, s, "INSERT INTO mt_s VALUES (2, 1)")
	got, err := run(s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v RETURNING t.id, t.v")
	if err != nil || got.tags[0] != "MERGE 0" || sentRows(got) != "" {
		t.Fatalf("tags %v rows %s, %v", got.tags, sentRows(got), err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mt_t WHERE id = 2"); rows != "2|20" {
		t.Errorf("row %s", rows)
	}
	if rows := cells(t, s, "SELECT what FROM mt_log"); rows != "" {
		t.Errorf("AFTER trigger fired for a skipped row: %s", rows)
	}
	mustRun(t, s, "CREATE TABLE mt_out (f boolean)")
	mustRun(t, s, `DO $$ BEGIN
		MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v;
		INSERT INTO mt_out VALUES (FOUND); END $$`)
	if rows := cells(t, s, "SELECT f FROM mt_out"); rows != "f" {
		t.Errorf("FOUND %s", rows)
	}
}

// A skipped target row that a second source row matches is changed by it: only a row that was written counts as affected.
func TestMergeSkippedRowMatchedAgain(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, `CREATE FUNCTION mt_odd() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.v = 1 THEN RETURN NULL; END IF; RETURN NEW; END $$`)
	mustRun(t, s, "CREATE TRIGGER mt_odd BEFORE UPDATE ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_odd()")
	mustRun(t, s, "INSERT INTO mt_s VALUES (2, 1), (2, 7)")
	got, err := run(s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v")
	if err != nil || got.tags[0] != "MERGE 1" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT v FROM mt_t WHERE id = 2"); rows != "7" {
		t.Errorf("row %s", rows)
	}
	// A third match of the row that was written is an error.
	mustRun(t, s, "INSERT INTO mt_s VALUES (2, 8)")
	_, err = run(s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v")
	wantErr(t, err, pgerr.CardinalityViolation, "MERGE command cannot affect row a second time")
}

// RETURNING shows the rows as the BEFORE triggers made them.
func TestMergeReturningWithTriggers(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, `CREATE FUNCTION mt_x10() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.v := NEW.v * 10; RETURN NEW; END $$`)
	mustRun(t, s, "CREATE TRIGGER mt_x10i BEFORE INSERT ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_x10()")
	mustRun(t, s, "CREATE TRIGGER mt_x10u BEFORE UPDATE ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_x10()")
	mustRun(t, s, "INSERT INTO mt_s VALUES (2, 5), (4, 4)")
	got, err := run(s, `MERGE INTO mt_t t USING mt_s s ON t.id = s.id
		WHEN MATCHED THEN UPDATE SET v = s.v WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)
		RETURNING merge_action(), old.v, new.v, t.v`)
	if err != nil || got.tags[0] != "MERGE 2" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := sentRows(got); rows != "UPDATE|20|50|50;INSERT|~|40|40" {
		t.Errorf("rows %s", rows)
	}
	if rows := cells(t, s, "SELECT id, v FROM mt_t ORDER BY id"); rows != "1|10;2|50;3|30;4|40" {
		t.Errorf("table %s", rows)
	}
}

// UPDATE OF triggers fire for the union of the columns that the UPDATE actions assign.
func TestMergeUpdateOfUnion(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, "ALTER TABLE mt_t ADD COLUMN w integer")
	mustRun(t, s, "CREATE TRIGGER mt_uw BEFORE UPDATE OF w ON mt_t FOR EACH STATEMENT EXECUTE FUNCTION mt_f()")
	mustRun(t, s, "INSERT INTO mt_s VALUES (1, 1)")
	mustRun(t, s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED AND s.v = 9 THEN UPDATE SET w = 1 WHEN MATCHED THEN UPDATE SET v = s.v")
	if rows := cells(t, s, "SELECT what FROM mt_log"); rows != "BEFORE STATEMENT UPDATE" {
		t.Errorf("UPDATE OF w: %s", rows)
	}
	mustRun(t, s, "DELETE FROM mt_log")
	mustRun(t, s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v")
	if rows := cells(t, s, "SELECT what FROM mt_log"); rows != "" {
		t.Errorf("UPDATE OF w fired for v: %s", rows)
	}
}

// A BEFORE trigger that changes a target row that a later row of the MERGE reaches: 27000, with the text of the BEFORE trigger of
// the event if it has one and that of the action if not.
func TestMergeModifiedByTrigger(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, `CREATE FUNCTION mt_next() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE mt_t SET v = v + 1 WHERE id = 3; RETURN NEW; END $$`)
	mustRun(t, s, "CREATE TRIGGER mt_next BEFORE INSERT ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_next()")
	mustRun(t, s, "INSERT INTO mt_s VALUES (4, 1), (3, 1)")
	const sql = "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)"
	_, err := run(s, sql)
	wantErr(t, err, pgerr.TriggeredDataChangeViolation, "tuple to be updated or deleted was already modified by an operation triggered by the current command")
	mustRun(t, s, "CREATE FUNCTION mt_plain() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$")
	mustRun(t, s, "CREATE TRIGGER mt_plain BEFORE UPDATE ON mt_t FOR EACH ROW EXECUTE FUNCTION mt_plain()")
	_, err = run(s, sql)
	wantErr(t, err, pgerr.TriggeredDataChangeViolation, "tuple to be updated was already modified by an operation triggered by the current command")
	if rows := cells(t, s, "SELECT id, v FROM mt_t ORDER BY id"); rows != "1|10;2|20;3|30" {
		t.Errorf("the statement was not rolled back: %s", rows)
	}
}

// Foreign keys with AFTER ROW triggers on the target: the triggers of rows of the three kinds fire in the order of the rows, and
// a key that a row breaks is 23503 after those that come before the test of its keys.
func TestMergeKeysWithRowTriggers(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, "CREATE TABLE mt_p (a integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO mt_p VALUES (1), (2), (3), (4)")
	mustRun(t, s, "CREATE TABLE mt_c (id integer PRIMARY KEY, a integer REFERENCES mt_p)")
	mustRun(t, s, "INSERT INTO mt_c VALUES (1, 1), (2, 2), (3, 3)")
	mustRun(t, s, `CREATE FUNCTION mt_cf() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO mt_log (what) VALUES (TG_OP || ' ' || coalesce(NEW.id, OLD.id)); RETURN NULL; END $$`)
	mustRun(t, s, "CREATE TRIGGER mt_c_ar AFTER INSERT OR UPDATE OR DELETE ON mt_c FOR EACH ROW EXECUTE FUNCTION mt_cf()")
	mustRun(t, s, "TRUNCATE mt_s")
	mustRun(t, s, "INSERT INTO mt_s VALUES (1, 4), (2, 0), (5, 4)")
	got, err := run(s, `MERGE INTO mt_c t USING mt_s s ON t.id = s.id
		WHEN MATCHED AND s.v = 0 THEN DELETE WHEN MATCHED THEN UPDATE SET a = s.v
		WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)`)
	if err != nil || got.tags[0] != "MERGE 3" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT what FROM mt_log ORDER BY n"); rows != "UPDATE 1;DELETE 2;INSERT 5" {
		t.Errorf("log %s", rows)
	}
	mustRun(t, s, "DELETE FROM mt_log")
	mustRun(t, s, "DELETE FROM mt_s")
	mustRun(t, s, "INSERT INTO mt_s VALUES (3, 9)")
	_, err = run(s, "MERGE INTO mt_c t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET a = s.v")
	wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mt_c" violates foreign key constraint "mt_c_a_fkey"`)
	if rows := cells(t, s, "SELECT what FROM mt_log ORDER BY n"); rows != "" {
		t.Errorf("the log of the failed statement stays: %s", rows)
	}
}

// A MERGE that fails, or that is done, leaves no temporary table or trigger of its own in the connection.
func TestMergeTriggersCleanUp(t *testing.T) {
	s := mtSetup(t)
	mtTriggers(t, s, "ROW", "INSERT", "UPDATE", "DELETE")
	mustRun(t, s, "INSERT INTO mt_s VALUES (1, 1), (1, 2)")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "UPDATE mt_t SET v = v WHERE false") // the transaction takes the writer, whose temp tables are read
	conn := s.write.Conn
	mustRun(t, s, "SAVEPOINT x")
	_, err := run(s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v")
	wantErr(t, err, pgerr.CardinalityViolation, "MERGE command cannot affect row a second time")
	left := func() int64 {
		rows, err := conn.Query(context.Background(), `SELECT count(*) FROM sqlite_temp_master WHERE name LIKE 'pqlite_%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			t.Fatal(err)
		}
		return dest[0].(int64)
	}
	if n := left(); n != 0 {
		t.Errorf("%d temporary objects after the error", n)
	}
	mustRun(t, s, "ROLLBACK TO x")
	mustRun(t, s, "DELETE FROM mt_s")
	mustRun(t, s, "MERGE INTO mt_t t USING mt_s s ON t.id = s.id WHEN MATCHED THEN DELETE")
	if n := left(); n != 0 {
		t.Errorf("%d temporary objects after the statement", n)
	}
	mustRun(t, s, "ROLLBACK")
}

// The RETURNING rows of a MERGE with triggers, which are held until the AFTER triggers have run, count against
// pqlite.statement_mem as those of an INSERT, UPDATE or DELETE with triggers do (TestTriggerReturningMem), whether a row trigger or
// a statement trigger fires; the memory is given back, so that the same statement passes with the limit lifted.
func TestMergeTriggersReturningMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mtm_t (id int, s text);
		CREATE TABLE mtm_src (id int, s text);
		CREATE FUNCTION mtm_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		INSERT INTO mtm_src VALUES (1, repeat('x', 1000))`)
	for range 8 {
		mustRun(t, s, `INSERT INTO mtm_src SELECT id, s FROM mtm_src`)
	}
	for _, level := range []string{"ROW", "STATEMENT"} {
		mustRun(t, s, `CREATE TRIGGER mtm_ai AFTER INSERT ON mtm_t FOR EACH `+level+` EXECUTE FUNCTION mtm_fn()`)
		mustRun(t, s, `SET pqlite.statement_mem = '64kB'`)
		_, err := run(s, `MERGE INTO mtm_t t USING mtm_src s ON t.id = s.id + 1000 WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.s) RETURNING t.*`)
		wantErr(t, err, "53200", "out of memory")
		assertRows(t, rowsText(t, s, `SELECT count(*) FROM mtm_t`), [][]string{{"0"}})
		mustRun(t, s, `RESET pqlite.statement_mem`)
		got := mustRun(t, s, `MERGE INTO mtm_t t USING mtm_src s ON t.id = s.id + 1000 WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.s) RETURNING t.*`)
		if n := len(got.sets[0].rows); n != 256 || got.tags[0] != "MERGE 256" {
			t.Errorf("%s: %d rows, tags %v", level, n, got.tags)
		}
		mustRun(t, s, `DROP TRIGGER mtm_ai ON mtm_t`)
		mustRun(t, s, `DELETE FROM mtm_t`)
	}
}

// A BEFORE ROW trigger on a table with foreign keys: the keys are put off for each write and tested after the last row, with the
// error of the side that the statement changed.
func TestMergeKeysWithBeforeTriggers(t *testing.T) {
	s := mtSetup(t)
	mustRun(t, s, "CREATE TABLE mtk_p (a integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO mtk_p VALUES (1), (2), (3)")
	mustRun(t, s, "CREATE TABLE mtk_c (id integer PRIMARY KEY, a integer REFERENCES mtk_p)")
	mustRun(t, s, "INSERT INTO mtk_c VALUES (1, 1), (2, 2)")
	mustRun(t, s, "CREATE FUNCTION mtk_f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF TG_OP = 'DELETE' THEN RETURN OLD; END IF; RETURN NEW; END $$")
	mustRun(t, s, "CREATE TRIGGER mtk_bi BEFORE INSERT OR UPDATE OR DELETE ON mtk_p FOR EACH ROW EXECUTE FUNCTION mtk_f()")
	mustRun(t, s, "CREATE TRIGGER mtk_ci BEFORE INSERT OR UPDATE ON mtk_c FOR EACH ROW EXECUTE FUNCTION mtk_f()")
	// A row that breaks a key and one that mends it, in one statement: only the end matters.
	_, err := run(s, `MERGE INTO mtk_c t USING (VALUES (3, 5), (5, 5)) AS s (id, a) ON t.id = s.id
		WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.a)`)
	wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mtk_c" violates foreign key constraint "mtk_c_a_fkey"`)
	_, err = run(s, `MERGE INTO mtk_p t USING (VALUES (1), (7)) AS s (a) ON t.a = s.a WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.a)`)
	wantErr(t, err, pgerr.ForeignKeyViolation, `update or delete on table "mtk_p" violates foreign key constraint "mtk_c_a_fkey" on table "mtk_c"`)
	got, err := run(s, `MERGE INTO mtk_p t USING (VALUES (1), (7)) AS s (a) ON t.a = s.a WHEN MATCHED THEN UPDATE SET a = t.a WHEN NOT MATCHED THEN INSERT VALUES (s.a)`)
	if err != nil || got.tags[0] != "MERGE 2" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT a FROM mtk_p ORDER BY a"); rows != "1;2;3;7" {
		t.Errorf("parents %s", rows)
	}
}

// A sub-select in the SET list, the INSERT values or the RETURNING list of a MERGE sees the tables as the statement found them
// (the statement's snapshot), not what the BEFORE ROW triggers of earlier rows wrote.
func TestMergeSubselectsSeeStatementStart(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ms_t (k integer PRIMARY KEY, v text);
		CREATE TABLE ms_lg (n integer);
		CREATE TABLE ms_side (k integer PRIMARY KEY, x integer);
		INSERT INTO ms_t SELECT g, 'a' FROM generate_series(1, 5) g;
		INSERT INTO ms_side SELECT g, 0 FROM generate_series(1, 200) g;
		CREATE FUNCTION ms_f() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO ms_lg VALUES (NEW.k);
			UPDATE ms_side SET x = x + 1 WHERE k = NEW.k + 1;
			RETURN NEW;
		END $$;
		CREATE TRIGGER ms_bw BEFORE INSERT OR UPDATE ON ms_t FOR EACH ROW EXECUTE FUNCTION ms_f()`)
	got, err := run(s, `MERGE INTO ms_t t USING (SELECT g AS sk FROM generate_series(1, 5) g) s ON t.k = s.sk
		WHEN MATCHED THEN UPDATE SET v = (SELECT count(*) FROM ms_lg)::text || '/' || (SELECT x FROM ms_side WHERE ms_side.k = t.k)::text
		RETURNING k, v, (SELECT count(*) FROM ms_lg), (SELECT x FROM ms_side WHERE ms_side.k = t.k)`)
	if err != nil {
		t.Fatal(err)
	}
	if rows, want := sentRows(got), "1|0/0|0|0;2|0/0|0|0;3|0/0|0|0;4|0/0|0|0;5|0/0|0|0"; rows != want {
		t.Errorf("update rows %s, want %s", rows, want)
	}
	mustRun(t, s, "DELETE FROM ms_lg; UPDATE ms_side SET x = 0")
	got, err = run(s, `MERGE INTO ms_t t USING (SELECT g AS sk FROM generate_series(6, 9) g) s ON t.k = s.sk
		WHEN NOT MATCHED THEN INSERT VALUES (s.sk, (SELECT count(*) FROM ms_lg)::text || '/' || (SELECT x FROM ms_side WHERE ms_side.k = s.sk)::text)
		RETURNING k, v`)
	if err != nil {
		t.Fatal(err)
	}
	if rows, want := sentRows(got), "6|0/0;7|0/0;8|0/0;9|0/0"; rows != want {
		t.Errorf("insert rows %s, want %s", rows, want)
	}
}
