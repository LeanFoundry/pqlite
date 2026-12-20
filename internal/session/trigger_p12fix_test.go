package session

import "testing"

// A row trigger with a user function in FROM, USING or a sub-select is 0A000, not XX000 "no such table: temp.pqlite_f1":
// the driven loop does not run the FuncScan steps that the replay reads.
func TestTriggerUserFunctionInFrom(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE fs (id int, nm text);
		INSERT INTO fs VALUES (1, 'a'), (2, 'b');
		CREATE FUNCTION fs_ids() RETURNS SETOF int LANGUAGE plpgsql AS $$ BEGIN RETURN QUERY SELECT 1; END $$;
		CREATE FUNCTION fs_trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE TRIGGER fs_t BEFORE UPDATE OR DELETE ON fs FOR EACH ROW EXECUTE FUNCTION fs_trg();
	`)
	_, err := run(s, `UPDATE fs SET nm = 'z' FROM fs_ids() f(i) WHERE fs.id = f.i`)
	wantErr(t, err, "0A000", "a row trigger on a statement that calls a user function in FROM or in a sub-select is not supported in pqlite yet")
	_, err = run(s, `DELETE FROM fs WHERE id IN (SELECT * FROM fs_ids())`)
	wantErr(t, err, "0A000", "a row trigger on a statement that calls a user function in FROM or in a sub-select is not supported in pqlite yet")
	_, err = run(s, `WITH d AS (DELETE FROM fs WHERE id IN (SELECT * FROM fs_ids()) RETURNING id) SELECT * FROM d`)
	if pe := errOf(t, err); pe.Code != "0A000" {
		t.Errorf("WITH item: %s %q, want 0A000", pe.Code, pe.Message)
	}
	assertRows(t, rowsText(t, s, `SELECT id, nm FROM fs ORDER BY id`), [][]string{{"1", "a"}, {"2", "b"}})
}
