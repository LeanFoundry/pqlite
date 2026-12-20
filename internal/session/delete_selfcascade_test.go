package session

import "testing"

// TestDeleteSelfCascadeCount: a DELETE on a table with a key to itself with ON DELETE CASCADE counts, returns and (with
// row triggers) fires its triggers for every target row, also for one that the cascade of an earlier target row removed:
// in PostgreSQL the cascade runs when the statement is done and finds those rows deleted already.
func TestDeleteSelfCascadeCount(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE dsc_t (id int PRIMARY KEY, parent int REFERENCES dsc_t ON DELETE CASCADE, v text);
		CREATE TABLE dsc_log (op text, id int);
		CREATE FUNCTION dsc_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO dsc_log VALUES (TG_WHEN || TG_OP, OLD.id); RETURN OLD; END $$;
	`)
	fill := `INSERT INTO dsc_t VALUES (1, NULL, 'a'), (2, 1, 'b'), (3, 2, 'c'), (4, NULL, 'd'), (5, 4, 'e')`
	mustRun(t, s, fill)
	// No trigger: the plain statement.
	c := mustRun(t, s, `DELETE FROM dsc_t WHERE id IN (1, 2, 3) RETURNING id, v`)
	assertRows(t, c.sets[0].rows, [][]string{{"1", "a"}, {"2", "b"}, {"3", "c"}})
	if len(c.tags) != 1 || c.tags[0] != "DELETE 3" {
		t.Errorf("tags %v, want DELETE 3", c.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT id FROM dsc_t ORDER BY id`), [][]string{{"4"}, {"5"}})
	// Rows that only the cascade removes are not the statement's.
	if c := mustRun(t, s, `DELETE FROM dsc_t WHERE id = 4`); c.tags[0] != "DELETE 1" {
		t.Errorf("tags %v, want DELETE 1", c.tags)
	}
	mustRun(t, s, fill)
	if c := mustRun(t, s, `DELETE FROM dsc_t`); c.tags[0] != "DELETE 5" {
		t.Errorf("tags %v, want DELETE 5", c.tags)
	}
	// Row triggers: the BEFORE and AFTER triggers fire for each of the three rows, and RETURNING has them.
	mustRun(t, s, fill+`;
		CREATE TRIGGER dsc_b BEFORE DELETE ON dsc_t FOR EACH ROW EXECUTE FUNCTION dsc_fn();
		CREATE TRIGGER dsc_a AFTER DELETE ON dsc_t FOR EACH ROW EXECUTE FUNCTION dsc_fn();`)
	c = mustRun(t, s, `DELETE FROM dsc_t WHERE id IN (1, 2, 3) RETURNING id, v, (SELECT count(*) FROM dsc_log)`)
	assertRows(t, c.sets[0].rows, [][]string{{"1", "a", "0"}, {"2", "b", "0"}, {"3", "c", "0"}})
	if len(c.tags) != 1 || c.tags[0] != "DELETE 3" {
		t.Errorf("tags %v, want DELETE 3", c.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT op, id FROM dsc_log ORDER BY op, id`),
		[][]string{{"AFTERDELETE", "1"}, {"AFTERDELETE", "2"}, {"AFTERDELETE", "3"}, {"BEFOREDELETE", "1"}, {"BEFOREDELETE", "2"}, {"BEFOREDELETE", "3"}})
	assertRows(t, rowsText(t, s, `SELECT id FROM dsc_t ORDER BY id`), [][]string{{"4"}, {"5"}})
}

// TestDeleteSelfCascadeUsing: the same for DELETE ... USING, with and without RETURNING; a target row that the join finds
// twice is counted once.
func TestDeleteSelfCascadeUsing(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE dsu_t (id int PRIMARY KEY, parent int REFERENCES dsu_t ON DELETE CASCADE, v text);
		CREATE TABLE dsu_u (k int, w text);
		INSERT INTO dsu_u VALUES (1, 'x'), (1, 'y'), (3, 'z');
	`)
	fill := `INSERT INTO dsu_t VALUES (1, NULL, 'a'), (2, 1, 'b'), (3, 2, 'c'), (4, NULL, 'd')`
	mustRun(t, s, fill)
	c := mustRun(t, s, `DELETE FROM dsu_t t USING dsu_u u WHERE t.id = u.k RETURNING t.id, u.w`)
	assertRows(t, c.sets[0].rows, [][]string{{"1", "x"}, {"3", "z"}})
	if len(c.tags) != 1 || c.tags[0] != "DELETE 2" {
		t.Errorf("tags %v, want DELETE 2", c.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT id FROM dsu_t ORDER BY id`), [][]string{{"4"}})
	mustRun(t, s, `DELETE FROM dsu_t; `+fill)
	if c := mustRun(t, s, `DELETE FROM dsu_t t USING dsu_u u WHERE t.id = u.k OR t.id = 2`); len(c.tags) != 1 || c.tags[0] != "DELETE 3" {
		t.Errorf("tags %v, want DELETE 3", c.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT id FROM dsu_t ORDER BY id`), [][]string{{"4"}})
}
