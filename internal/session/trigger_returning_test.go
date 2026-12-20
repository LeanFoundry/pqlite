package session

import "testing"

// TestTriggerReturningCorrelated: a sub-select of RETURNING that uses the row, over another table, reads the table as the
// statement found it, as in PostgreSQL where the snapshot of the statement does not show what the code of its triggers wrote.
func TestTriggerReturningCorrelated(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE trc_t (id int PRIMARY KEY, v text);
		CREATE TABLE trc_log (id int);
		INSERT INTO trc_log VALUES (1);
		CREATE FUNCTION trc_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF TG_OP = 'DELETE' THEN INSERT INTO trc_log VALUES (OLD.id); RETURN OLD; END IF;
			INSERT INTO trc_log VALUES (NEW.id); RETURN NEW;
		END $$;
		CREATE TRIGGER trc_b BEFORE INSERT OR UPDATE OR DELETE ON trc_t FOR EACH ROW EXECUTE FUNCTION trc_fn();
	`)
	assertRows(t, rowsText(t, s, `INSERT INTO trc_t VALUES (1, 'a'), (2, 'b') RETURNING id, (SELECT count(*) FROM trc_log WHERE trc_log.id <= trc_t.id)`),
		[][]string{{"1", "1"}, {"2", "1"}})
	assertRows(t, rowsText(t, s, `UPDATE trc_t SET v = v || '+' WHERE id = 2
		RETURNING id, (SELECT count(*) FROM trc_log WHERE trc_log.id = trc_t.id), EXISTS (SELECT 1 FROM trc_log l WHERE l.id = trc_t.id + 0)`),
		[][]string{{"2", "1", "t"}})
	assertRows(t, rowsText(t, s, `DELETE FROM trc_t WHERE id = 2 RETURNING id, (SELECT count(*) FROM trc_log WHERE trc_log.id = trc_t.id)`),
		[][]string{{"2", "2"}})
}
