package session

import "testing"

// TestTriggerKeyCheckPerRow: the foreign key test of a row is an AFTER trigger of its own (RI_ConstraintTrigger_...) that
// PostgreSQL fires with the row's other AFTER triggers, row by row in the order of their names, so the first error is that
// of the first event in that order and not that of the first key of all the rows.
func TestTriggerKeyCheckPerRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tkr_p (a int PRIMARY KEY);
		CREATE TABLE tkr_t (id int PRIMARY KEY, a int REFERENCES tkr_p);
		INSERT INTO tkr_p VALUES (1);
		CREATE FUNCTION tkr_f() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 2 THEN RAISE EXCEPTION 'trigger row 2'; END IF; RETURN NULL; END $$;
		CREATE FUNCTION tkr_g() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 1 THEN RAISE EXCEPTION 'trigger row 1'; END IF; RETURN NULL; END $$;
		CREATE TRIGGER "A_t" AFTER INSERT ON tkr_t FOR EACH ROW EXECUTE FUNCTION tkr_f();
	`)
	// Row 1: A_t, then its key (fails); row 2 is never reached.
	_, err := run(s, `INSERT INTO tkr_t VALUES (1, 10), (2, 1)`)
	wantErr(t, err, "23503", `insert or update on table "tkr_t" violates foreign key constraint "tkr_t_a_fkey"`)
	mustRun(t, s, `DROP TRIGGER "A_t" ON tkr_t; CREATE TRIGGER z_t AFTER INSERT ON tkr_t FOR EACH ROW EXECUTE FUNCTION tkr_g()`)
	// Row 1: its key, then z_t (raises); the key of row 2 (fails) is never reached.
	_, err = run(s, `INSERT INTO tkr_t VALUES (1, 1), (2, 20)`)
	wantErr(t, err, "P0001", "trigger row 1")
	// Both: row 1 runs all of its events, z_t raises, before A_t of row 2.
	mustRun(t, s, `DROP TRIGGER z_t ON tkr_t; CREATE TRIGGER "A_t" AFTER INSERT ON tkr_t FOR EACH ROW EXECUTE FUNCTION tkr_f();
		CREATE TRIGGER z_t AFTER INSERT ON tkr_t FOR EACH ROW EXECUTE FUNCTION tkr_g()`)
	_, err = run(s, `INSERT INTO tkr_t VALUES (1, 1), (2, 1)`)
	wantErr(t, err, "P0001", "trigger row 1")
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM tkr_t`), [][]string{{"0"}})
}
