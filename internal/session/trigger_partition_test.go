package session

import (
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// partLog is the rows that the trigger function of TestTriggerPartitionFromParent logged, and clears the log.
func partLog(t *testing.T, s *Session) [][]string {
	t.Helper()
	rows := rowsText(t, s, `SELECT tbl, w, op, o, nw FROM tpl_log ORDER BY n`)
	mustRun(t, s, `DELETE FROM tpl_log`)
	return rows
}

// TestTriggerPartitionFromParent: the row triggers of a partition fire for the rows that INSERT, COPY, UPDATE, DELETE and
// ON CONFLICT DO UPDATE on the partitioned table put in it or find in it, BEFORE and AFTER, with the partition as TG_TABLE_NAME;
// the statement triggers of a partition do not fire for them.
func TestTriggerPartitionFromParent(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tpl (id int, v text) PARTITION BY LIST (id);
		CREATE TABLE tpl1 PARTITION OF tpl FOR VALUES IN (1, 2, 3);
		CREATE TABLE tpl2 PARTITION OF tpl FOR VALUES IN (15, 16);
		CREATE TABLE tpld PARTITION OF tpl DEFAULT;
		CREATE TABLE tpl_log (n serial, tbl text, w text, op text, o text, nw text);
		CREATE FUNCTION tpl_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO tpl_log (tbl, w, op, o, nw) VALUES (TG_TABLE_NAME, TG_WHEN || ' ' || TG_NAME, TG_OP, OLD::text, NEW::text);
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			IF TG_WHEN = 'BEFORE' THEN NEW.v := NEW.v || '!'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER tpl1_b BEFORE INSERT OR UPDATE OR DELETE ON tpl1 FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpl1_a AFTER INSERT OR UPDATE OR DELETE ON tpl1 FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpld_a2 AFTER INSERT OR UPDATE ON tpld FOR EACH ROW WHEN (NEW.id <> 98) EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpld_a3 AFTER DELETE ON tpld FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpl2_s AFTER INSERT ON tpl2 FOR EACH STATEMENT EXECUTE FUNCTION tpl_fn();
	`)
	assertRows(t, rowsText(t, s, `INSERT INTO tpl VALUES (1, 'a'), (15, 'b'), (99, 'd'), (98, 'e') RETURNING id, v`),
		[][]string{{"1", "a!"}, {"15", "b"}, {"99", "d"}, {"98", "e"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "INSERT", "<NULL>", "(1,a)"},
		{"tpl1", "AFTER tpl1_a", "INSERT", "<NULL>", "(1,a!)"},
		{"tpld", "AFTER tpld_a2", "INSERT", "<NULL>", "(99,d)"},
	})
	mustFrom(t, s, "COPY tpl FROM STDIN", "COPY 2", "2\tc\n16\tx\n")
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "INSERT", "<NULL>", "(2,c)"},
		{"tpl1", "AFTER tpl1_a", "INSERT", "<NULL>", "(2,c!)"},
	})
	// The rows of a statement go in the order of the table, where PostgreSQL goes partition by partition: a statement for
	// one partition at a time has the same order in both.
	assertRows(t, rowsText(t, s, `UPDATE tpl SET v = v || 'u' WHERE id IN (1, 2) RETURNING id, v`), [][]string{{"1", "a!u!"}, {"2", "c!u!"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "UPDATE", "(1,a!)", "(1,a!u)"},
		{"tpl1", "BEFORE tpl1_b", "UPDATE", "(2,c!)", "(2,c!u)"},
		{"tpl1", "AFTER tpl1_a", "UPDATE", "(1,a!)", "(1,a!u!)"},
		{"tpl1", "AFTER tpl1_a", "UPDATE", "(2,c!)", "(2,c!u!)"},
	})
	assertRows(t, rowsText(t, s, `UPDATE tpl SET v = v || 'u' WHERE id = 99 RETURNING id, v`), [][]string{{"99", "du"}})
	assertRows(t, partLog(t, s), [][]string{{"tpld", "AFTER tpld_a2", "UPDATE", "(99,d)", "(99,du)"}})
	// SET of the key to its own value does not move the row.
	mustRun(t, s, `UPDATE tpl SET id = id WHERE id = 99`)
	assertRows(t, partLog(t, s), [][]string{{"tpld", "AFTER tpld_a2", "UPDATE", "(99,du)", "(99,du)"}})
	assertRows(t, rowsText(t, s, `DELETE FROM tpl WHERE id = 2 RETURNING id, v`), [][]string{{"2", "c!u!"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "DELETE", "(2,c!u!)", "<NULL>"},
		{"tpl1", "AFTER tpl1_a", "DELETE", "(2,c!u!)", "<NULL>"},
	})
	assertRows(t, rowsText(t, s, `DELETE FROM tpl WHERE id IN (15, 99) RETURNING id, v`), [][]string{{"15", "b"}, {"99", "du"}})
	assertRows(t, partLog(t, s), [][]string{{"tpld", "AFTER tpld_a3", "DELETE", "(99,du)", "<NULL>"}})
	mustRun(t, s, `CREATE UNIQUE INDEX tpl_ui ON tpl (id)`)
	assertRows(t, rowsText(t, s, `INSERT INTO tpl VALUES (1, 'q'), (5, 's'), (77, 't') ON CONFLICT (id) DO UPDATE SET v = excluded.v || 'U' RETURNING id, v`),
		[][]string{{"1", "q!U!"}, {"5", "s"}, {"77", "t"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "INSERT", "<NULL>", "(1,q)"},
		{"tpl1", "BEFORE tpl1_b", "UPDATE", "(1,a!u!)", "(1,q!U)"},
		{"tpl1", "AFTER tpl1_a", "UPDATE", "(1,a!u!)", "(1,q!U!)"},
		{"tpld", "AFTER tpld_a2", "INSERT", "<NULL>", "(5,s)"},
		{"tpld", "AFTER tpld_a2", "INSERT", "<NULL>", "(77,t)"},
	})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tpl ORDER BY id`), [][]string{{"1", "q!U!"}, {"5", "s"}, {"16", "x"}, {"77", "t"}, {"98", "e"}})
	// The partition itself fires its triggers as before.
	assertRows(t, rowsText(t, s, `UPDATE tpl1 SET v = v || 'p' RETURNING v`), [][]string{{"q!U!p!"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "UPDATE", "(1,q!U!)", "(1,q!U!p)"},
		{"tpl1", "AFTER tpl1_a", "UPDATE", "(1,q!U!)", "(1,q!U!p!)"},
	})
}

// TestTriggerPartitionKeyChange: a BEFORE INSERT trigger that gives the row the key of another partition is 23514, as in
// PostgreSQL, which checks the partition constraint after the triggers; so is the row that an UPDATE moves to a partition
// whose BEFORE INSERT trigger does that.
func TestTriggerPartitionKeyChange(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tpk (id int, v text) PARTITION BY LIST (id);
		CREATE TABLE tpk1 PARTITION OF tpk FOR VALUES IN (1, 2, 3);
		CREATE TABLE tpk2 PARTITION OF tpk FOR VALUES IN (15, 16);
		CREATE TABLE tpk3 PARTITION OF tpk FOR VALUES IN (30);
		CREATE FUNCTION tpk_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.id := 15; RETURN NEW; END $$;
		CREATE FUNCTION tpk_ok() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE FUNCTION tpk_mv() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.id := 1; RETURN NEW; END $$;
		CREATE TRIGGER tpk1_bi BEFORE INSERT ON tpk1 FOR EACH ROW EXECUTE FUNCTION tpk_fn();
		CREATE TRIGGER tpk3_ad AFTER DELETE ON tpk3 FOR EACH ROW EXECUTE FUNCTION tpk_ok();
	`)
	_, err := run(s, `INSERT INTO tpk VALUES (3, 'z')`)
	pe := wantErr(t, err, "23514", `new row for relation "tpk1" violates partition constraint`)
	if pe.Detail != "Failing row contains (15, z)." {
		t.Errorf("detail %q", pe.Detail)
	}
	mustRun(t, s, `INSERT INTO tpk VALUES (15, 'a'), (30, 'b')`)
	mustRun(t, s, `UPDATE tpk SET id = 16 WHERE id = 30`)
	mustRun(t, s, `UPDATE tpk SET id = 16 WHERE id = 15`)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tpk ORDER BY id, v`), [][]string{{"16", "a"}, {"16", "b"}})
	mustRun(t, s, `CREATE TRIGGER tpk2_bu BEFORE UPDATE ON tpk2 FOR EACH ROW EXECUTE FUNCTION tpk_mv()`)
	_, err = run(s, `UPDATE tpk SET v = 'c' WHERE v = 'a'`)
	wantErr(t, err, "23514", `new row for relation "tpk1" violates partition constraint`)
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tpk ORDER BY id, v`), [][]string{{"16", "a"}, {"16", "b"}})
}

// TestTriggerPartitionMove: an UPDATE that moves a row to another partition fires the BEFORE UPDATE and BEFORE DELETE
// triggers of the old one and the BEFORE INSERT triggers of the new one, then the AFTER DELETE triggers of the old one and
// the AFTER INSERT triggers of the new one, and no AFTER UPDATE trigger (ExecCrossPartitionUpdate). A BEFORE DELETE trigger
// that returns NULL leaves the row alone. ON CONFLICT DO UPDATE that moves the row is PostgreSQL's 0A000.
func TestTriggerPartitionMove(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tpl (id int, v text) PARTITION BY LIST (id);
		CREATE TABLE tpl1 PARTITION OF tpl FOR VALUES IN (1, 2, 3);
		CREATE TABLE tpl2 PARTITION OF tpl FOR VALUES IN (15, 16);
		CREATE TABLE tpl3 PARTITION OF tpl FOR VALUES IN (30);
		CREATE TABLE tpl_log (n serial, tbl text, w text, op text, o text, nw text);
		CREATE FUNCTION tpl_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO tpl_log (tbl, w, op, o, nw) VALUES (TG_TABLE_NAME, TG_WHEN || ' ' || TG_NAME, TG_OP, OLD::text, NEW::text);
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			IF TG_WHEN = 'BEFORE' THEN NEW.v := NEW.v || '!'; END IF;
			RETURN NEW;
		END $$;
		CREATE FUNCTION tpl_nul() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO tpl_log (tbl, w, op, o, nw) VALUES (TG_TABLE_NAME, TG_WHEN || ' ' || TG_NAME, TG_OP, OLD::text, NEW::text);
			RETURN NULL;
		END $$;
		CREATE TRIGGER tpl1_b BEFORE INSERT OR UPDATE OR DELETE ON tpl1 FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpl1_a AFTER INSERT OR UPDATE OR DELETE ON tpl1 FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpl2_b BEFORE INSERT OR UPDATE OR DELETE ON tpl2 FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		CREATE TRIGGER tpl2_a AFTER INSERT OR UPDATE OR DELETE ON tpl2 FOR EACH ROW EXECUTE FUNCTION tpl_fn();
		INSERT INTO tpl VALUES (1, 'a'), (2, 'b'), (30, 'c');
	`)
	partLog(t, s)
	assertRows(t, rowsText(t, s, `UPDATE tpl SET id = 15 WHERE id = 1 RETURNING id, v`), [][]string{{"15", "a!!!"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl1", "BEFORE tpl1_b", "UPDATE", "(1,a!)", "(15,a!)"},
		{"tpl1", "BEFORE tpl1_b", "DELETE", "(1,a!)", "<NULL>"},
		{"tpl2", "BEFORE tpl2_b", "INSERT", "<NULL>", "(15,a!!)"},
		{"tpl1", "AFTER tpl1_a", "DELETE", "(1,a!)", "<NULL>"},
		{"tpl2", "AFTER tpl2_a", "INSERT", "<NULL>", "(15,a!!!)"},
	})
	// To a partition without triggers, and from one.
	assertRows(t, rowsText(t, s, `UPDATE tpl SET id = 30 WHERE id = 15 RETURNING id, v`), [][]string{{"30", "a!!!!"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl2", "BEFORE tpl2_b", "UPDATE", "(15,a!!!)", "(30,a!!!)"},
		{"tpl2", "BEFORE tpl2_b", "DELETE", "(15,a!!!)", "<NULL>"},
		{"tpl2", "AFTER tpl2_a", "DELETE", "(15,a!!!)", "<NULL>"},
	})
	assertRows(t, rowsText(t, s, `UPDATE tpl SET id = 16, v = v || 's' WHERE id = 30 AND v = 'c' RETURNING id, v`), [][]string{{"16", "cs!"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpl2", "BEFORE tpl2_b", "INSERT", "<NULL>", "(16,cs)"},
		{"tpl2", "AFTER tpl2_a", "INSERT", "<NULL>", "(16,cs!)"},
	})
	// A BEFORE DELETE trigger that returns NULL leaves the row where it is.
	mustRun(t, s, `CREATE TRIGGER tpl2_bn BEFORE DELETE ON tpl2 FOR EACH ROW EXECUTE FUNCTION tpl_nul()`)
	mustRun(t, s, `UPDATE tpl SET id = 2 WHERE id = 16`)
	assertRows(t, partLog(t, s), [][]string{
		{"tpl2", "BEFORE tpl2_b", "UPDATE", "(16,cs!)", "(2,cs!)"},
		{"tpl2", "BEFORE tpl2_b", "DELETE", "(16,cs!)", "<NULL>"},
		{"tpl2", "BEFORE tpl2_bn", "DELETE", "(16,cs!)", "<NULL>"},
	})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tpl ORDER BY id`), [][]string{{"2", "b!"}, {"16", "cs!"}, {"30", "a!!!!"}})
	mustRun(t, s, `DROP TRIGGER tpl2_bn ON tpl2`)
	// A BEFORE INSERT trigger that skips the row that is moved leaves it deleted: no AFTER INSERT, and it is not counted.
	mustRun(t, s, `CREATE TRIGGER tpl1_bn BEFORE INSERT ON tpl1 FOR EACH ROW EXECUTE FUNCTION tpl_nul()`)
	c := mustRun(t, s, `UPDATE tpl SET id = 2 WHERE id = 16`)
	if !slices.Equal(c.tags, []string{"UPDATE 0"}) {
		t.Errorf("tags %q", c.tags)
	}
	assertRows(t, partLog(t, s), [][]string{
		{"tpl2", "BEFORE tpl2_b", "UPDATE", "(16,cs!)", "(2,cs!)"},
		{"tpl2", "BEFORE tpl2_b", "DELETE", "(16,cs!)", "<NULL>"},
		{"tpl1", "BEFORE tpl1_b", "INSERT", "<NULL>", "(2,cs!!)"},
		{"tpl1", "BEFORE tpl1_bn", "INSERT", "<NULL>", "(2,cs!!!)"},
		{"tpl2", "AFTER tpl2_a", "DELETE", "(16,cs!)", "<NULL>"},
	})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tpl ORDER BY id`), [][]string{{"2", "b!"}, {"30", "a!!!!"}})
	assertRows(t, rowsText(t, s, `UPDATE tpl SET id = 2, v = 'z' WHERE id = 30 RETURNING id`), [][]string{})
	mustRun(t, s, `DROP TRIGGER tpl1_bn ON tpl1`)
	partLog(t, s)
	mustRun(t, s, `INSERT INTO tpl VALUES (16, 'cs!'), (30, 'a!!!!')`)
	partLog(t, s)
	// ON CONFLICT DO UPDATE does not move a row.
	mustRun(t, s, `CREATE UNIQUE INDEX tpl_ui ON tpl (id)`)
	partLog(t, s)
	_, err := run(s, `INSERT INTO tpl VALUES (2, 'q') ON CONFLICT (id) DO UPDATE SET id = 15`)
	pe := wantErr(t, err, "0A000", "invalid ON UPDATE specification")
	if pe.Detail != "The result tuple would appear in a different partition than the original tuple." {
		t.Errorf("detail %q", pe.Detail)
	}
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tpl ORDER BY id`), [][]string{{"2", "b!"}, {"16", "cs!!"}, {"30", "a!!!!"}})
}

// TestTriggerPartitionRange: the row triggers of a RANGE partition fire for the rows that the partitioned table's statements
// find in it, and an UPDATE that sets the second column of a two-column key moves the row, with the triggers of both partitions.
func TestTriggerPartitionRange(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tpr (a int, b int, v text) PARTITION BY RANGE (a, b);
		CREATE TABLE tpr1 PARTITION OF tpr FOR VALUES FROM (MINVALUE, MINVALUE) TO (1, 10);
		CREATE TABLE tpr2 PARTITION OF tpr FOR VALUES FROM (1, 10) TO (1, MAXVALUE);
		CREATE TABLE tpl_log (n serial, tbl text, w text, op text, o text, nw text);
		CREATE FUNCTION tpr_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO tpl_log (tbl, w, op, o, nw) VALUES (TG_TABLE_NAME, TG_WHEN || ' ' || TG_NAME, TG_OP, OLD::text, NEW::text);
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER tpr1_a AFTER INSERT OR UPDATE OR DELETE ON tpr1 FOR EACH ROW EXECUTE FUNCTION tpr_fn();
		CREATE TRIGGER tpr2_a AFTER INSERT OR UPDATE OR DELETE ON tpr2 FOR EACH ROW EXECUTE FUNCTION tpr_fn();
	`)
	mustRun(t, s, `INSERT INTO tpr VALUES (0, 50, 'x'), (1, 9, 'y'), (1, 10, 'z')`)
	assertRows(t, partLog(t, s), [][]string{
		{"tpr1", "AFTER tpr1_a", "INSERT", "<NULL>", "(0,50,x)"},
		{"tpr1", "AFTER tpr1_a", "INSERT", "<NULL>", "(1,9,y)"},
		{"tpr2", "AFTER tpr2_a", "INSERT", "<NULL>", "(1,10,z)"},
	})
	assertRows(t, rowsText(t, s, `UPDATE tpr SET b = 11 WHERE v = 'y' RETURNING a, b, v`), [][]string{{"1", "11", "y"}})
	assertRows(t, partLog(t, s), [][]string{
		{"tpr1", "AFTER tpr1_a", "DELETE", "(1,9,y)", "<NULL>"},
		{"tpr2", "AFTER tpr2_a", "INSERT", "<NULL>", "(1,11,y)"},
	})
	assertRows(t, rowsText(t, s, `DELETE FROM tpr WHERE b = 10 RETURNING v`), [][]string{{"z"}})
	assertRows(t, partLog(t, s), [][]string{{"tpr2", "AFTER tpr2_a", "DELETE", "(1,10,z)", "<NULL>"}})
	// On the partition itself, a key that the partition takes is updated in place with its trigger, and another is refused.
	assertRows(t, rowsText(t, s, `UPDATE tpr2 SET b = 12 WHERE b = 11 RETURNING a, b, v`), [][]string{{"1", "12", "y"}})
	assertRows(t, partLog(t, s), [][]string{{"tpr2", "AFTER tpr2_a", "UPDATE", "(1,11,y)", "(1,12,y)"}})
	_, err := run(s, `UPDATE tpr2 SET b = 5 WHERE b = 12`)
	pe := wantErr(t, err, pgerr.CheckViolation, `new row for relation "tpr2" violates partition constraint`)
	if pe.Detail != "Failing row contains (1, 5, y)." {
		t.Errorf("detail %q", pe.Detail)
	}
	assertRows(t, partLog(t, s), nil)
}
