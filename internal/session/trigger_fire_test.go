package session

import "testing"

// TestTriggerBeforeRow: a BEFORE ROW trigger changes the row that is written and the one that RETURNING shows, skips
// a row with NULL, and the AFTER ROW triggers see the rows that were written, in the order of the rows.
func TestTriggerBeforeRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_t (id serial PRIMARY KEY, name text, up text);
		CREATE TABLE tf_log (n serial, msg text);
		CREATE FUNCTION tf_bi() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.name = 'skip' THEN RETURN NULL; END IF;
			NEW.up := upper(NEW.name);
			RETURN NEW;
		END $$;
		CREATE FUNCTION tf_ai() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO tf_log (msg) VALUES (TG_WHEN || ' ' || TG_LEVEL || ' ' || TG_OP || ' ' || coalesce(NEW.name, OLD.name) || ' ' || TG_ARGV[0]);
			RETURN NULL;
		END $$;
		CREATE TRIGGER tf_a_bi BEFORE INSERT ON tf_t FOR EACH ROW EXECUTE FUNCTION tf_bi();
		CREATE TRIGGER tf_b_ai AFTER INSERT OR DELETE ON tf_t FOR EACH ROW EXECUTE FUNCTION tf_ai('x');
	`)
	assertRows(t, rowsText(t, s, `INSERT INTO tf_t (name) VALUES ('a'), ('skip'), ('b') RETURNING id, name, up`),
		[][]string{{"1", "a", "A"}, {"3", "b", "B"}})
	mustRun(t, s, `DELETE FROM tf_t WHERE id = 1`)
	assertRows(t, rowsText(t, s, `SELECT msg FROM tf_log ORDER BY n`),
		[][]string{{"AFTER ROW INSERT a x"}, {"AFTER ROW INSERT b x"}, {"AFTER ROW DELETE a x"}})
}

// TestTriggerErrorRollsBack: an error of a trigger undoes the rows of the statement that were written before it.
func TestTriggerErrorRollsBack(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_e (id int);
		CREATE FUNCTION tf_e_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.id = 2 THEN RAISE EXCEPTION 'bad %', NEW.id; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER tf_e_bi BEFORE INSERT ON tf_e FOR EACH ROW EXECUTE FUNCTION tf_e_fn();
	`)
	_, err := run(s, `INSERT INTO tf_e VALUES (1), (2)`)
	wantErr(t, err, "P0001", "bad 2")
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM tf_e`), [][]string{{"0"}})
}

// TestTriggerWhenAndOf: a WHEN condition keeps a trigger from firing, and so does the UPDATE OF list that the SET list
// does not touch.
func TestTriggerWhenAndOf(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_w (id int, a int, b int);
		CREATE TABLE tf_wlog (msg text);
		CREATE FUNCTION tf_w_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tf_wlog VALUES (TG_NAME || ' ' || OLD.a || '>' || NEW.a); RETURN NULL; END $$;
		CREATE TRIGGER tf_w_when AFTER UPDATE ON tf_w FOR EACH ROW WHEN (NEW.a > OLD.a) EXECUTE FUNCTION tf_w_fn();
		CREATE TRIGGER tf_w_of AFTER UPDATE OF b ON tf_w FOR EACH ROW EXECUTE FUNCTION tf_w_fn();
		INSERT INTO tf_w VALUES (1, 10, 0), (2, 20, 0);
		UPDATE tf_w SET a = a + id;
		UPDATE tf_w SET b = 1 WHERE id = 1;
	`)
	assertRows(t, rowsText(t, s, `SELECT msg FROM tf_wlog ORDER BY msg`),
		[][]string{{"tf_w_of 11>11"}, {"tf_w_when 10>11"}, {"tf_w_when 20>22"}})
}

// TestTriggerStatement: statement triggers fire once, with no row, around the rows, and in a nested statement of a PL/pgSQL
// function as well.
func TestTriggerStatement(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_s (id int);
		CREATE TABLE tf_slog (n serial, msg text);
		CREATE FUNCTION tf_s_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tf_slog (msg) VALUES (TG_WHEN || ' ' || TG_LEVEL || ' ' || TG_OP); RETURN NULL; END $$;
		CREATE TRIGGER tf_s_b BEFORE INSERT OR UPDATE ON tf_s FOR EACH STATEMENT EXECUTE FUNCTION tf_s_fn();
		CREATE TRIGGER tf_s_a AFTER INSERT OR UPDATE ON tf_s FOR EACH STATEMENT EXECUTE FUNCTION tf_s_fn();
		CREATE FUNCTION tf_s_ins(x int) RETURNS int LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tf_s VALUES (x), (x + 1); RETURN x; END $$;
	`)
	mustRun(t, s, `INSERT INTO tf_s VALUES (1), (2)`)
	mustRun(t, s, `UPDATE tf_s SET id = id WHERE id = 999`)
	mustRun(t, s, `SELECT tf_s_ins(10)`)
	assertRows(t, rowsText(t, s, `SELECT msg FROM tf_slog ORDER BY n`), [][]string{
		{"BEFORE STATEMENT INSERT"}, {"AFTER STATEMENT INSERT"},
		{"BEFORE STATEMENT UPDATE"}, {"AFTER STATEMENT UPDATE"},
		{"BEFORE STATEMENT INSERT"}, {"AFTER STATEMENT INSERT"},
	})
}

// TestTriggerNested: a row trigger of a statement that a PL/pgSQL function runs, which fires another trigger.
func TestTriggerNested(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_p (id int);
		CREATE TABLE tf_c (id int, tag text);
		CREATE FUNCTION tf_c_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.tag := 'c' || NEW.id; RETURN NEW; END $$;
		CREATE TRIGGER tf_c_bi BEFORE INSERT ON tf_c FOR EACH ROW EXECUTE FUNCTION tf_c_fn();
		CREATE FUNCTION tf_p_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tf_c VALUES (NEW.id * 10); RETURN NULL; END $$;
		CREATE TRIGGER tf_p_ai AFTER INSERT ON tf_p FOR EACH ROW EXECUTE FUNCTION tf_p_fn();
		CREATE FUNCTION tf_p_ins() RETURNS void LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tf_p VALUES (1), (2); END $$;
	`)
	mustRun(t, s, `SELECT tf_p_ins()`)
	assertRows(t, rowsText(t, s, `SELECT id, tag FROM tf_c ORDER BY id`), [][]string{{"10", "c10"}, {"20", "c20"}})
}

// TestTriggerCheckAfterChange: the row that a BEFORE trigger made is the one that a CHECK is tested on, and the error shows it.
func TestTriggerCheckAfterChange(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_k (id int, score int CHECK (score >= 0));
		CREATE FUNCTION tf_k_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.score := -1; RETURN NEW; END $$;
		INSERT INTO tf_k VALUES (1, 5);
		CREATE TRIGGER tf_k_bu BEFORE UPDATE ON tf_k FOR EACH ROW EXECUTE FUNCTION tf_k_fn();
	`)
	_, err := run(s, `UPDATE tf_k SET id = 2`)
	e := wantErr(t, err, "23514", `new row for relation "tf_k" violates check constraint "tf_k_score_check"`)
	if e.Detail != "Failing row contains (2, -1)." {
		t.Errorf("detail %q", e.Detail)
	}
	assertRows(t, rowsText(t, s, `SELECT id, score FROM tf_k`), [][]string{{"1", "5"}})
}

// TestTriggerAfterTruncate: AFTER TRUNCATE statement triggers fire once per emptied table with TG_OP TRUNCATE and no
// rows, the tables that CASCADE adds included, and a trigger that fails undoes the TRUNCATE.
func TestTriggerAfterTruncate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tf_tp (id int PRIMARY KEY);
		CREATE TABLE tf_tc (id int REFERENCES tf_tp);
		CREATE TABLE tf_tlog (n serial, msg text);
		CREATE FUNCTION tf_t_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF TG_ARGV[0] = 'fail' THEN RAISE EXCEPTION 'no truncate'; END IF;
			INSERT INTO tf_tlog (msg) VALUES (TG_TABLE_NAME || ' ' || TG_WHEN || ' ' || TG_LEVEL || ' ' || TG_OP || ' ' || (NEW.id IS NULL) || ' ' || (OLD.id IS NULL));
			RETURN NULL;
		END $$;
		CREATE TRIGGER tf_t_p AFTER TRUNCATE ON tf_tp FOR EACH STATEMENT EXECUTE FUNCTION tf_t_fn('ok');
		CREATE TRIGGER tf_t_c AFTER TRUNCATE ON tf_tc FOR EACH STATEMENT EXECUTE FUNCTION tf_t_fn('ok');
		INSERT INTO tf_tp VALUES (1), (2);
		INSERT INTO tf_tc VALUES (1);
	`)
	mustRun(t, s, `TRUNCATE tf_tc`)
	mustRun(t, s, `TRUNCATE tf_tp CASCADE`)
	assertRows(t, rowsText(t, s, `SELECT msg FROM tf_tlog ORDER BY n`), [][]string{
		{"tf_tc AFTER STATEMENT TRUNCATE true true"},
		{"tf_tp AFTER STATEMENT TRUNCATE true true"}, {"tf_tc AFTER STATEMENT TRUNCATE true true"},
	})

	mustRun(t, s, `
		INSERT INTO tf_tp VALUES (1), (2);
		DROP TRIGGER tf_t_p ON tf_tp;
		CREATE TRIGGER tf_t_p AFTER TRUNCATE ON tf_tp FOR EACH STATEMENT EXECUTE FUNCTION tf_t_fn('fail');
	`)
	_, err := run(s, `TRUNCATE tf_tp, tf_tc`)
	wantErr(t, err, "P0001", "no truncate")
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM tf_tp`), [][]string{{"2"}})
}
