package session

import "testing"

// A BEFORE INSERT trigger that deletes the row with the highest rowid lets SQLite give the new row a rowid that is not above
// the mark of the statement; a second proposed row for the same key is still 21000, as in PostgreSQL.
func TestTriggerUpsertRowidReuse(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mk (id int PRIMARY KEY, v int);
		INSERT INTO mk VALUES (1, 1), (2, 2), (3, 3);
		CREATE FUNCTION mk_bi() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.v = 0 THEN DELETE FROM mk WHERE id = 3; END IF; RETURN NEW; END $$;
		CREATE TRIGGER mk_t BEFORE INSERT ON mk FOR EACH ROW EXECUTE FUNCTION mk_bi();
	`)
	_, err := run(s, `INSERT INTO mk VALUES (10, 0), (10, 1) ON CONFLICT (id) DO UPDATE SET v = excluded.v`)
	wantErr(t, err, "21000", "ON CONFLICT DO UPDATE command cannot affect row a second time")
	assertRows(t, rowsText(t, s, `SELECT id, v FROM mk ORDER BY id`), [][]string{{"1", "1"}, {"2", "2"}, {"3", "3"}})
}
