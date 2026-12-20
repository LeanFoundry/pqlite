package session

import "testing"

// TestTriggerAbsentRowIsNull: OLD of an INSERT trigger, NEW of a DELETE trigger and both of a statement trigger are NULL
// as a whole (to_jsonb, a cast to text, IS DISTINCT FROM), not a row of NULLs.
func TestTriggerAbsentRowIsNull(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ta_t (a int, b text);
		CREATE TABLE ta_audit (id serial, op text, o jsonb, n jsonb, ot text, od bool);
		CREATE FUNCTION ta_f() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  INSERT INTO ta_audit (op, o, n, ot, od) VALUES (TG_OP, to_jsonb(OLD), to_jsonb(NEW), OLD::text, OLD IS DISTINCT FROM NULL);
		  RETURN NULL;
		END $$;
		CREATE TRIGGER ta_ai AFTER INSERT OR DELETE ON ta_t FOR EACH ROW EXECUTE FUNCTION ta_f();
		CREATE TRIGGER ta_as AFTER INSERT ON ta_t FOR EACH STATEMENT EXECUTE FUNCTION ta_f();
		INSERT INTO ta_t VALUES (1, 'abc');
		DELETE FROM ta_t;
	`)
	assertRows(t, rowsText(t, s, `SELECT op, o::text, n::text, ot, od FROM ta_audit ORDER BY id`), [][]string{
		{"INSERT", "<NULL>", `{"a": 1, "b": "abc"}`, "<NULL>", "f"},
		{"INSERT", "<NULL>", "<NULL>", "<NULL>", "f"},
		{"DELETE", `{"a": 1, "b": "abc"}`, "<NULL>", `(1,abc)`, "t"},
	})
}

// TestTriggerFieldSetMakesRow: a field set on the NEW of a DELETE trigger makes it a row, and RETURN NEW lets the DELETE go on.
func TestTriggerFieldSetMakesRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ta_u (a int, upd int);
		CREATE FUNCTION ta_touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.upd := 1; RETURN NEW; END $$;
		CREATE TRIGGER ta_bt BEFORE INSERT OR UPDATE OR DELETE ON ta_u FOR EACH ROW EXECUTE FUNCTION ta_touch();
		INSERT INTO ta_u VALUES (1, 0), (2, 0);
	`)
	c := mustRun(t, s, `DELETE FROM ta_u WHERE a = 1`)
	if len(c.tags) != 1 || c.tags[0] != "DELETE 1" {
		t.Errorf("tags %q, want DELETE 1", c.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT a FROM ta_u`), [][]string{{"2"}})
}

// TestTriggerReturnedRowShape: SELECT INTO NEW gives the record the shape of the query, and the row that RETURN NEW then
// hands back must have the structure of the table, 42804 as in PostgreSQL otherwise.
func TestTriggerReturnedRowShape(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ts_t (a int, b text, c int);
		CREATE FUNCTION ts_bad() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN SELECT 1.5::numeric, 'y'::text, 'zz'::text INTO NEW; RETURN NEW; END $$;
		CREATE FUNCTION ts_short() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN SELECT 1 AS a INTO NEW; RETURN NEW; END $$;
		CREATE FUNCTION ts_ok() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN SELECT 7, 'y'::text, 9 INTO NEW; RETURN NEW; END $$;
	`)
	mustRun(t, s, `CREATE TRIGGER ts_b BEFORE INSERT ON ts_t FOR EACH ROW EXECUTE FUNCTION ts_bad()`)
	_, err := run(s, `INSERT INTO ts_t VALUES (1, 'x', 2)`)
	pe := wantErr(t, err, "42804", "returned row structure does not match the structure of the triggering table")
	if pe.Detail != `Returned type numeric does not match expected type integer in column "a" (position 1).` {
		t.Errorf("detail %q", pe.Detail)
	}
	mustRun(t, s, `DROP TRIGGER ts_b ON ts_t; CREATE TRIGGER ts_b BEFORE INSERT ON ts_t FOR EACH ROW EXECUTE FUNCTION ts_short()`)
	_, err = run(s, `INSERT INTO ts_t VALUES (1, 'x', 2)`)
	pe = wantErr(t, err, "42804", "returned row structure does not match the structure of the triggering table")
	if pe.Detail != "Number of returned columns (1) does not match expected column count (3)." {
		t.Errorf("detail %q", pe.Detail)
	}
	mustRun(t, s, `DROP TRIGGER ts_b ON ts_t; CREATE TRIGGER ts_b BEFORE INSERT ON ts_t FOR EACH ROW EXECUTE FUNCTION ts_ok()`)
	mustRun(t, s, `INSERT INTO ts_t VALUES (1, 'x', 2)`)
	assertRows(t, rowsText(t, s, `SELECT a, b, c FROM ts_t`), [][]string{{"7", "y", "9"}})
}

// TestTriggerReturnedRowTypmod: a query over a table of the same columns gives a row that fits, one whose numeric lacks
// the table's typmod does not (attmap.c compares typmods that the table sets).
func TestTriggerReturnedRowTypmod(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tm_t (a varchar(5), c numeric(5,1));
		CREATE TABLE tm_src (a varchar(5), c numeric(5,1));
		INSERT INTO tm_src VALUES ('q', 2.5);
		CREATE FUNCTION tm_ok() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN SELECT * INTO NEW FROM tm_src; RETURN NEW; END $$;
		CREATE FUNCTION tm_bad() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN SELECT 'r'::varchar(5), 1.25::numeric INTO NEW; RETURN NEW; END $$;
		CREATE TRIGGER tm_b BEFORE INSERT ON tm_t FOR EACH ROW EXECUTE FUNCTION tm_ok();
	`)
	mustRun(t, s, `INSERT INTO tm_t VALUES ('x', 1)`)
	assertRows(t, rowsText(t, s, `SELECT a, c FROM tm_t`), [][]string{{"q", "2.5"}})
	mustRun(t, s, `DROP TRIGGER tm_b ON tm_t; CREATE TRIGGER tm_b BEFORE INSERT ON tm_t FOR EACH ROW EXECUTE FUNCTION tm_bad()`)
	_, err := run(s, `INSERT INTO tm_t VALUES ('x', 1)`)
	pe := wantErr(t, err, "42804", "returned row structure does not match the structure of the triggering table")
	if pe.Detail != `Returned type numeric does not match expected type numeric(5,1) in column "c" (position 2).` {
		t.Errorf("detail %q", pe.Detail)
	}
}
