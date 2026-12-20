package session

import "testing"

// TestTriggerWriteWithSameValues: a write of the code of a BEFORE ROW trigger to a target row of the statement is 27000
// whether or not it changes the row's values, as in PostgreSQL, which sees a new version of the tuple; and also for a
// table with a key to itself whose action runs inside the statement.
func TestTriggerWriteWithSameValues(t *testing.T) {
	s := open(t, nil)
	const msg = "tuple to be updated was already modified by an operation triggered by the current command"
	mustRun(t, s, `
		CREATE TABLE tw_t (id int PRIMARY KEY, v int);
		INSERT INTO tw_t VALUES (1, 0), (2, 0);
		CREATE FUNCTION tw_u_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 1 THEN UPDATE tw_t SET v = v WHERE id = 2; END IF; RETURN NEW; END $$;
		CREATE TRIGGER tw_bu BEFORE UPDATE ON tw_t FOR EACH ROW EXECUTE FUNCTION tw_u_fn();
		CREATE FUNCTION tw_d_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF OLD.id = 1 THEN UPDATE tw_t SET v = v WHERE id = 2; END IF; RETURN OLD; END $$;
		CREATE TRIGGER tw_bd BEFORE DELETE ON tw_t FOR EACH ROW EXECUTE FUNCTION tw_d_fn();

		CREATE TABLE tw_k (id int PRIMARY KEY, parent int REFERENCES tw_k ON UPDATE CASCADE ON DELETE CASCADE, v int);
		INSERT INTO tw_k VALUES (1, NULL, 0), (2, 1, 0), (3, NULL, 0);
		CREATE FUNCTION tw_k_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 1 THEN UPDATE tw_k SET v = v WHERE id = 3; END IF; RETURN NEW; END $$;
		CREATE TRIGGER tw_k_bu BEFORE UPDATE ON tw_k FOR EACH ROW EXECUTE FUNCTION tw_k_fn();

		CREATE TEMP TABLE tw_m (id int PRIMARY KEY, v int);
		INSERT INTO tw_m VALUES (1, 0), (2, 0);
		CREATE FUNCTION tw_m_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 1 THEN UPDATE tw_m SET v = v WHERE id = 2; END IF; RETURN NEW; END $$;
		CREATE TRIGGER tw_m_bu BEFORE UPDATE ON tw_m FOR EACH ROW EXECUTE FUNCTION tw_m_fn();

		CREATE TABLE tw_o (id int PRIMARY KEY, v int);
		CREATE TABLE tw_g (x int);
		INSERT INTO tw_o VALUES (1, 0);
		CREATE FUNCTION tw_o_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NOT EXISTS (SELECT 1 FROM tw_g) THEN INSERT INTO tw_g VALUES (1); UPDATE tw_o SET v = v WHERE id = NEW.id; END IF; RETURN NEW; END $$;
		CREATE TRIGGER tw_o_bu BEFORE UPDATE ON tw_o FOR EACH ROW EXECUTE FUNCTION tw_o_fn();
	`)
	_, err := run(s, `UPDATE tw_t SET v = v + 1`)
	wantErr(t, err, "27000", msg)
	_, err = run(s, `DELETE FROM tw_t`)
	wantErr(t, err, "27000", msg)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tw_t ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}})
	// The same table with a key to itself: its action does not run for an update that leaves the key alone.
	_, err = run(s, `UPDATE tw_k SET v = v + 1`)
	wantErr(t, err, "27000", msg)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tw_k ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}, {"3", "0"}})
	// The row that the statement is on is one too.
	_, err = run(s, `UPDATE tw_o SET v = v + 1`)
	wantErr(t, err, "27000", msg)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tw_o`), [][]string{{"1", "0"}})
	// A temporary table is the same.
	_, err = run(s, `UPDATE tw_m SET v = v + 1`)
	wantErr(t, err, "27000", msg)
	// A row that the trigger leaves alone, and a key action inside the statement, are no error.
	mustRun(t, s, `UPDATE tw_t SET v = v + 1 WHERE id = 2`)
	mustRun(t, s, `UPDATE tw_k SET id = id + 10, v = 1`)
	assertRows(t, rowsText(t, s, `SELECT id, parent, v FROM tw_k ORDER BY id`), [][]string{{"11", "<NULL>", "1"}, {"12", "11", "1"}, {"13", "<NULL>", "1"}})
}
