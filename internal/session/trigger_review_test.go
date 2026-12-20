package session

import "testing"

// TestTriggerUnsupportedForms: a statement that would fire a trigger in a way that the driven loop does not run is 0A000,
// where it used to run without the trigger.
func TestTriggerUnsupportedForms(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tr_c (id int);
		CREATE FUNCTION tr_c_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE NOTICE 'fired'; RETURN NULL; END $$;
		CREATE TRIGGER tr_c_ai AFTER INSERT ON tr_c FOR EACH ROW EXECUTE FUNCTION tr_c_fn();
		CREATE TABLE tr_n (id int);
	`)
	t.Run("cte", func(t *testing.T) {
		// The main statement fires the triggers, which the WITH item has no part in.
		_, err := run(s, `WITH x AS (INSERT INTO tr_n VALUES (1) RETURNING id) INSERT INTO tr_c SELECT id FROM x`)
		wantErr(t, err, "0A000", "a trigger on a table that a statement with a WITH item changes is not supported in pqlite yet")
		_, err = run(s, `WITH x AS (INSERT INTO tr_c VALUES (1) RETURNING id), y AS (INSERT INTO tr_c VALUES (2) RETURNING id) SELECT * FROM x, y`)
		wantErr(t, err, "0A000", "triggers on the tables of more than one WITH item are not supported in pqlite yet")
		assertRows(t, rowsText(t, s, `SELECT count(*) FROM tr_c`), [][]string{{"0"}})
		assertRows(t, rowsText(t, s, `SELECT count(*) FROM tr_n`), [][]string{{"0"}})
		// A statement of a function runs the item, with its trigger (merge_cte_test.go has the notices).
		c := mustRun(t, s, `DO $$ DECLARE n int; BEGIN WITH x AS (INSERT INTO tr_c VALUES (1) RETURNING id) SELECT id INTO n FROM x; END $$`)
		if len(c.notices) != 1 || c.notices[0].Message != "fired" {
			t.Errorf("notices %+v, want one 'fired'", c.notices)
		}
		mustRun(t, s, `DELETE FROM tr_c`)
		// A table without triggers keeps its plan.
		mustRun(t, s, `WITH x AS (INSERT INTO tr_n VALUES (1) RETURNING *) SELECT * FROM x`)
	})
}

// TestTriggerNotices: a NOTICE of an AFTER TRUNCATE trigger, which runs in a utility statement, reaches the client, and
// TG_ARGV of a trigger without arguments is NULL.
func TestTriggerNotices(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tn_t (id int);
		CREATE FUNCTION tn_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE NOTICE 'truncated % %', TG_TABLE_NAME, TG_ARGV IS NULL; RETURN NULL; END $$;
		CREATE TRIGGER tn_at AFTER TRUNCATE ON tn_t FOR EACH STATEMENT EXECUTE FUNCTION tn_fn();
	`)
	c := mustRun(t, s, `TRUNCATE tn_t`)
	if len(c.notices) != 1 || c.notices[0].Message != "truncated tn_t t" {
		t.Errorf("notices %+v, want one 'truncated tn_t t'", c.notices)
	}
}

// TestTriggerReturningMem:the RETURNING rows of a statement with triggers, which are held until the AFTER triggers
// have run, count against pqlite.statement_mem, whether a row trigger or a statement trigger fires.
func TestTriggerReturningMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tmem_r (id int, s text);
		CREATE TABLE tmem_s (id int, s text);
		CREATE FUNCTION tmem_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER tmem_r_ai AFTER INSERT ON tmem_r FOR EACH ROW EXECUTE FUNCTION tmem_fn();
		CREATE TRIGGER tmem_s_ai AFTER INSERT ON tmem_s FOR EACH STATEMENT EXECUTE FUNCTION tmem_fn();
		CREATE TABLE tmem_src (id int, s text);
		INSERT INTO tmem_src VALUES (1, repeat('x', 1000));
	`)
	for range 8 {
		mustRun(t, s, `INSERT INTO tmem_src SELECT id, s FROM tmem_src`)
	}
	mustRun(t, s, `SET pqlite.statement_mem = '64kB'`)
	for _, tbl := range []string{"tmem_r", "tmem_s"} {
		_, err := run(s, `INSERT INTO `+tbl+` SELECT id, s FROM tmem_src RETURNING *`)
		wantErr(t, err, "53200", "out of memory")
		assertRows(t, rowsText(t, s, `SELECT count(*) FROM `+tbl), [][]string{{"0"}})
		c := mustRun(t, s, `INSERT INTO `+tbl+` SELECT id, s FROM tmem_src LIMIT 20 RETURNING id`)
		if len(c.sets) != 1 || len(c.sets[0].rows) != 20 {
			t.Errorf("%s: a small RETURNING sent %+v", tbl, c.sets)
		}
	}
}

// TestTriggerModifiedRow:a row that a BEFORE trigger changed or deleted, which the statement then updates or deletes, is
// 27000 (GetTupleForTrigger, trigger.c:3412), and a RETURNING row that is not there does not take the one before.
func TestTriggerModifiedRow(t *testing.T) {
	s := open(t, nil)
	const msg = "tuple to be updated was already modified by an operation triggered by the current command"
	const hint = "Consider using an AFTER trigger instead of a BEFORE trigger to propagate changes to other rows."
	mustRun(t, s, `
		CREATE TABLE tm_t (id int, v int);
		CREATE FUNCTION tm_t_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.id = 1 THEN DELETE FROM tm_t WHERE id = 2; UPDATE tm_t SET v = 100 WHERE id = 3; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER tm_t_bu BEFORE UPDATE ON tm_t FOR EACH ROW EXECUTE FUNCTION tm_t_fn();
		INSERT INTO tm_t VALUES (1, 0), (2, 0), (3, 0);

		CREATE TABLE tm_d (id int, v int);
		CREATE FUNCTION tm_d_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.id = 1 THEN DELETE FROM tm_d WHERE id = 2; END IF;
			RETURN OLD;
		END $$;
		CREATE TRIGGER tm_d_bd BEFORE DELETE ON tm_d FOR EACH ROW EXECUTE FUNCTION tm_d_fn();
		INSERT INTO tm_d VALUES (1, 0), (2, 0);

		CREATE TABLE tm_e (id int, v int);
		CREATE FUNCTION tm_e_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN DELETE FROM tm_e WHERE id = OLD.id; RETURN NEW; END $$;
		CREATE TRIGGER tm_e_bu BEFORE UPDATE ON tm_e FOR EACH ROW EXECUTE FUNCTION tm_e_fn();
		INSERT INTO tm_e VALUES (1, 0), (2, 0);

		CREATE TABLE tm_s (id int, v int);
		CREATE FUNCTION tm_s_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN UPDATE tm_s SET v = 50 WHERE id = NEW.id; RETURN NEW; END $$;
		CREATE TRIGGER tm_s_bu BEFORE UPDATE ON tm_s FOR EACH ROW WHEN (NEW.v = 1) EXECUTE FUNCTION tm_s_fn();
		INSERT INTO tm_s VALUES (1, 0);
	`)
	for _, sql := range []string{
		`UPDATE tm_t SET v = v + 1 RETURNING *`,
		`DELETE FROM tm_d RETURNING *`,
		`UPDATE tm_e SET v = 1 RETURNING *`,
		`UPDATE tm_s SET v = v + 1`,
	} {
		_, err := run(s, sql)
		if pe := wantErr(t, err, "27000", msg); pe.Hint != hint {
			t.Errorf("%s: HINT %q, want %q", sql, pe.Hint, hint)
		}
	}
	// The statements are undone.
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tm_t ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}, {"3", "0"}})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tm_d ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tm_e ORDER BY id`), [][]string{{"1", "0"}, {"2", "0"}})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tm_s`), [][]string{{"1", "0"}})
	// A trigger that changes other rows than those of the statement is fine.
	assertRows(t, rowsText(t, s, `UPDATE tm_t SET v = 7 WHERE id = 3 RETURNING id, v`), [][]string{{"3", "7"}})
}

// TestTriggerForeignKeyDeferral:the rows of a statement with BEFORE ROW triggers are checked at its end, but the
// statements that a trigger runs are checked at theirs, and a nested triggered statement does not end the deferral of the
// outer one.
func TestTriggerForeignKeyDeferral(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE fd_xp (id int PRIMARY KEY);
		CREATE TABLE fd_x (id int, pid int REFERENCES fd_xp);
		CREATE FUNCTION fd_x_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER fd_x_ai AFTER INSERT ON fd_x FOR EACH ROW EXECUTE FUNCTION fd_x_fn();
		CREATE TABLE fd_s (id int PRIMARY KEY, parent int REFERENCES fd_s);
		CREATE FUNCTION fd_s_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO fd_x VALUES (NEW.id, NULL); RETURN NEW; END $$;
		CREATE TRIGGER fd_s_bi BEFORE INSERT ON fd_s FOR EACH ROW EXECUTE FUNCTION fd_s_fn();

		CREATE TABLE fd_bp (id int PRIMARY KEY);
		CREATE TABLE fd_bc (id int, pid int REFERENCES fd_bp);
		CREATE TABLE fd_b (id int, pid int REFERENCES fd_bp);
		CREATE FUNCTION fd_b_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			BEGIN INSERT INTO fd_bc VALUES (NEW.id, 99);
			EXCEPTION WHEN foreign_key_violation THEN RAISE NOTICE 'caught'; END;
			RETURN NEW;
		END $$;
		CREATE TRIGGER fd_b_bi BEFORE INSERT ON fd_b FOR EACH ROW EXECUTE FUNCTION fd_b_fn();
	`)
	// The first row refers to the second, which a nested triggered statement runs after.
	mustRun(t, s, `INSERT INTO fd_s VALUES (5, 6), (6, NULL)`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM fd_s`), [][]string{{"2"}})
	// A key that the end of the statement still finds broken is the statement's error.
	_, err := run(s, `INSERT INTO fd_s VALUES (7, 8)`)
	wantErr(t, err, "23503", `insert or update on table "fd_s" violates foreign key constraint "fd_s_parent_fkey"`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM fd_s`), [][]string{{"2"}})
	// The statement of the trigger is checked at its own end, where its EXCEPTION block catches the error.
	c := mustRun(t, s, `INSERT INTO fd_b VALUES (1, NULL), (2, NULL)`)
	if len(c.notices) != 2 || c.notices[0].Message != "caught" {
		t.Errorf("notices %+v, want two of 'caught'", c.notices)
	}
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM fd_b`), [][]string{{"2"}})
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM fd_bc`), [][]string{{"0"}})
}
