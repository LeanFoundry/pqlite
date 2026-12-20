package session

import "testing"

// TestTriggerLaterRowModified: a BEFORE ROW trigger whose code changes a target row that the statement reaches later is
// 27000, as in PostgreSQL, where the scan of the statement finds the row changed by a later command (ExecUpdate and
// ExecDelete: TM_SelfModified), and the change is not lost.
func TestTriggerLaterRowModified(t *testing.T) {
	s := open(t, nil)
	const msg = "tuple to be updated was already modified by an operation triggered by the current command"
	mustRun(t, s, `
		CREATE TABLE tl_u (id int PRIMARY KEY, v int);
		CREATE FUNCTION tl_u_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 1 THEN UPDATE tl_u SET v = v + 100 WHERE id = 2; END IF; RETURN NEW; END $$;
		CREATE TRIGGER tl_u_bu BEFORE UPDATE ON tl_u FOR EACH ROW EXECUTE FUNCTION tl_u_fn();
		INSERT INTO tl_u VALUES (1, 0), (2, 0);

		CREATE TABLE tl_d (id int PRIMARY KEY, v int);
		CREATE FUNCTION tl_d_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF OLD.id = 1 THEN UPDATE tl_d SET v = v + 100 WHERE id = 2; END IF; RETURN OLD; END $$;
		CREATE TRIGGER tl_d_bd BEFORE DELETE ON tl_d FOR EACH ROW EXECUTE FUNCTION tl_d_fn();
		INSERT INTO tl_d VALUES (1, 0), (2, 0);

		CREATE TABLE tl_k (id int PRIMARY KEY, parent int REFERENCES tl_k ON UPDATE CASCADE, v int);
		CREATE FUNCTION tl_k_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE TRIGGER tl_k_bu BEFORE UPDATE ON tl_k FOR EACH ROW EXECUTE FUNCTION tl_k_fn();
		INSERT INTO tl_k VALUES (1, NULL, 0), (2, 1, 0);
	`)
	_, err := run(s, `UPDATE tl_u SET v = v + 1`)
	wantErr(t, err, "27000", msg)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tl_u ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}})
	_, err = run(s, `DELETE FROM tl_d`)
	wantErr(t, err, "27000", msg)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tl_d ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}})
	// A trigger that changes a row outside the statement's targets is fine.
	assertRows(t, rowsText(t, s, `UPDATE tl_u SET v = v + 1 WHERE id = 1 RETURNING id, v`), [][]string{{"1", "1"}})
	// The cascade of a key of the table to itself changes a later target row inside the statement: not an error.
	mustRun(t, s, `UPDATE tl_k SET id = id + 10, v = 1`)
	assertRows(t, rowsText(t, s, `SELECT id, parent, v FROM tl_k ORDER BY id`), [][]string{{"11", "<NULL>", "1"}, {"12", "11", "1"}})
}

// TestTriggerReturningSubSelect: a sub-select of RETURNING over another table is evaluated on the table as the statement
// found it, not after the code of the row triggers has written to it.
func TestTriggerReturningSubSelect(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE trs_t (id int PRIMARY KEY, v text);
		CREATE TABLE trs_log (op text, id int);
		INSERT INTO trs_log VALUES ('x', 0), ('y', 0);
		CREATE FUNCTION trs_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF TG_OP = 'DELETE' THEN INSERT INTO trs_log VALUES (TG_OP, OLD.id); RETURN OLD; END IF;
			INSERT INTO trs_log VALUES (TG_OP, NEW.id); NEW.v := NEW.v || '!'; RETURN NEW;
		END $$;
		CREATE TRIGGER trs_b BEFORE INSERT OR UPDATE OR DELETE ON trs_t FOR EACH ROW EXECUTE FUNCTION trs_fn();
	`)
	assertRows(t, rowsText(t, s, `INSERT INTO trs_t VALUES (1, 'a'), (2, 'b') RETURNING id, (SELECT count(*) FROM trs_log)`),
		[][]string{{"1", "2"}, {"2", "2"}})
	assertRows(t, rowsText(t, s, `UPDATE trs_t SET v = v || '+' WHERE id = 1
		RETURNING id, v, (SELECT count(*) FROM trs_log), EXISTS (SELECT 1 FROM trs_log WHERE op = 'UPDATE'), id IN (SELECT id FROM trs_log WHERE op = 'UPDATE')`),
		[][]string{{"1", "a!+!", "4", "f", "f"}})
	assertRows(t, rowsText(t, s, `DELETE FROM trs_t WHERE id = 2 RETURNING id, (SELECT max(id) FROM trs_log WHERE op = 'DELETE')`),
		[][]string{{"2", "<NULL>"}})
}

// TestTriggerSelfKeyUpdateGone: a target row of an UPDATE that the code of a BEFORE trigger deleted is 27000 also when
// the table has a key to itself with ON DELETE CASCADE: the action does not run for an UPDATE, so the row cannot have
// been taken by it.
func TestTriggerSelfKeyUpdateGone(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tsg_t (id int PRIMARY KEY, parent int REFERENCES tsg_t ON DELETE CASCADE, v int);
		INSERT INTO tsg_t VALUES (1, NULL, 0), (2, NULL, 0), (3, NULL, 0);
		CREATE FUNCTION tsg_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.id = 1 THEN DELETE FROM tsg_t WHERE id = 2; END IF; RETURN NEW; END $$;
		CREATE TRIGGER tsg_bu BEFORE UPDATE ON tsg_t FOR EACH ROW EXECUTE FUNCTION tsg_fn();
	`)
	_, err := run(s, `UPDATE tsg_t SET v = 1`)
	wantErr(t, err, "27000", "tuple to be updated was already modified by an operation triggered by the current command")
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tsg_t ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}, {"3", "0"}})
}

// TestTriggerBeforeKeyCheck: an AFTER ROW trigger whose name sorts before the foreign key's own (RI_ConstraintTrigger_...,
// so "A_fix" but not "a_fix") runs before the key of its row is tested, and can supply the row that the key needs.
func TestTriggerBeforeKeyCheck(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tbk_p (a int PRIMARY KEY);
		CREATE TABLE tbk_t (id int PRIMARY KEY, a int REFERENCES tbk_p);
		CREATE FUNCTION tbk_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tbk_p VALUES (NEW.a) ON CONFLICT DO NOTHING; RETURN NULL; END $$;
		CREATE TRIGGER "A_fix" AFTER INSERT ON tbk_t FOR EACH ROW EXECUTE FUNCTION tbk_fn();
	`)
	mustRun(t, s, `INSERT INTO tbk_t VALUES (1, 10), (2, 20)`)
	assertRows(t, rowsText(t, s, `SELECT a FROM tbk_p ORDER BY a`), [][]string{{"10"}, {"20"}})
	mustRun(t, s, `DROP TRIGGER "A_fix" ON tbk_t; CREATE TRIGGER a_fix AFTER INSERT ON tbk_t FOR EACH ROW EXECUTE FUNCTION tbk_fn()`)
	_, err := run(s, `INSERT INTO tbk_t VALUES (3, 30)`)
	wantErr(t, err, "23503", `insert or update on table "tbk_t" violates foreign key constraint "tbk_t_a_fkey"`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM tbk_t`), [][]string{{"2"}})
}
