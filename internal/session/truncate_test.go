package session

import (
	"strings"
	"testing"
)

// The statements of tests/golden/dml/truncate.sql that a table, a sequence or the transaction decide, with
// the results of PostgreSQL 18.7; the golden uses an identity column where this uses serial.
func TestTruncate(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE tr_t1 (id serial PRIMARY KEY, v text)"},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('a'), ('b')"},
		{sql: "TRUNCATE tr_t1"},
		{sql: "SELECT count(*) FROM tr_t1", rows: []string{"0"}},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('c') RETURNING id", rows: []string{"3"}},
		{sql: "TRUNCATE TABLE tr_t1 RESTART IDENTITY"},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('d') RETURNING id", rows: []string{"1"}},
		{sql: "TRUNCATE tr_t1 CONTINUE IDENTITY"},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('e') RETURNING id", rows: []string{"2"}},
		{sql: "TRUNCATE ONLY tr_t1"},
		{sql: "TRUNCATE tr_t1 *"},
		{sql: "TRUNCATE public.tr_t1, tr_t1"},
		{sql: "SELECT count(*) FROM tr_t1", rows: []string{"0"}},

		// RESTART IDENTITY is undone by the rollback of the transaction and of the savepoint, and kept by COMMIT.
		{sql: "INSERT INTO tr_t1 (v) VALUES ('f')"},
		{sql: "BEGIN"},
		{sql: "TRUNCATE tr_t1 RESTART IDENTITY"},
		{sql: "SELECT count(*) FROM tr_t1", rows: []string{"0"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT id, v FROM tr_t1", rows: []string{"3|f"}},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('g') RETURNING id", rows: []string{"4"}},
		{sql: "BEGIN"},
		{sql: "SAVEPOINT s"},
		{sql: "TRUNCATE tr_t1 RESTART IDENTITY"},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('h') RETURNING id", rows: []string{"1"}},
		{sql: "ROLLBACK TO s"},
		{sql: "SELECT v FROM tr_t1 ORDER BY id", rows: []string{"f", "g"}},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('i') RETURNING id", rows: []string{"5"}},
		{sql: "COMMIT"},
		{sql: "BEGIN"},
		{sql: "TRUNCATE tr_t1 RESTART IDENTITY"},
		{sql: "COMMIT"},
		{sql: "INSERT INTO tr_t1 (v) VALUES ('j') RETURNING id", rows: []string{"1"}},

		// A sequence that a column of another table owns is reset with that table only.
		{sql: "CREATE TABLE tr_o1 (id serial)"},
		{sql: "CREATE TABLE tr_o2 (id int DEFAULT nextval('tr_o1_id_seq'))"},
		{sql: "INSERT INTO tr_o1 DEFAULT VALUES"},
		{sql: "INSERT INTO tr_o2 DEFAULT VALUES"},
		{sql: "TRUNCATE tr_o2 RESTART IDENTITY"},
		{sql: "INSERT INTO tr_o2 DEFAULT VALUES RETURNING id", rows: []string{"3"}},
		{sql: "TRUNCATE tr_o1 RESTART IDENTITY"},
		{sql: "INSERT INTO tr_o2 DEFAULT VALUES RETURNING id", rows: []string{"1"}},

		// Temp tables come first on the search path.
		{sql: "CREATE TEMP TABLE tr_t1 (x int)"},
		{sql: "INSERT INTO tr_t1 VALUES (5)"},
		{sql: "TRUNCATE tr_t1"},
		{sql: "SELECT count(*) FROM tr_t1, public.tr_t1 p", rows: []string{"0"}},
		{sql: "SELECT count(*) FROM public.tr_t1", rows: []string{"1"}},
		{sql: "DROP TABLE tr_t1"},

		// The errors of the lookup and of the checks of truncate_check_rel.
		{sql: "TRUNCATE tr_nosuch", code: "42P01", msg: `relation "tr_nosuch" does not exist`},
		{sql: "TRUNCATE tr_t1, tr_nosuch", code: "42P01", msg: `relation "tr_nosuch" does not exist`},
		{sql: "CREATE VIEW tr_v1 AS SELECT * FROM tr_t1"},
		{sql: "TRUNCATE tr_v1", code: "42809", msg: `"tr_v1" is not a table`},
		{sql: "CREATE SEQUENCE tr_sq"},
		{sql: "TRUNCATE tr_sq", code: "42809", msg: `"tr_sq" is not a table`},
		{sql: "TRUNCATE pg_catalog.pg_class", code: "42501", msg: `permission denied: "pg_class" is a system catalog`},
		{sql: "SELECT count(*) FROM tr_t1", rows: []string{"1"}},
	})
	c := mustRun(t, s, "TRUNCATE tr_o1, tr_o2")
	if strings.Join(c.tags, ",") != "TRUNCATE TABLE" {
		t.Errorf("tags %v, want TRUNCATE TABLE", c.tags)
	}
	runSteps(t, s, []seqStep{
		{sql: "BEGIN READ ONLY"},
		{sql: "TRUNCATE tr_o1", code: "25006", msg: "cannot execute TRUNCATE TABLE in a read-only transaction"},
		{sql: "ROLLBACK"},
	})
}

// A foreign key from a table outside the list fails TRUNCATE; CASCADE adds the referencing tables, the
// ones that reference the first ones in turn after them, each with a notice.
func TestTruncateForeignKeys(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE trf_p (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE trf_c (id int PRIMARY KEY, pid int REFERENCES trf_p)"},
		{sql: "CREATE TABLE trf_gc (cid int PRIMARY KEY REFERENCES trf_c, ppid int REFERENCES trf_p)"},
		{sql: "INSERT INTO trf_p VALUES (1), (2)"},
		{sql: "INSERT INTO trf_c VALUES (1, 1)"},
		{sql: "INSERT INTO trf_gc VALUES (1, 1)"},
	})
	for _, tc := range []struct{ sql, child, parent string }{
		{"TRUNCATE trf_p", "trf_c", "trf_p"},
		{"TRUNCATE trf_p RESTRICT", "trf_c", "trf_p"},
		{"TRUNCATE trf_p, trf_c", "trf_gc", "trf_p"},
	} {
		_, err := run(s, tc.sql)
		pe := wantErr(t, err, "0A000", "cannot truncate a table referenced in a foreign key constraint")
		detail := `Table "` + tc.child + `" references "` + tc.parent + `".`
		hint := `Truncate table "` + tc.child + `" at the same time, or use TRUNCATE ... CASCADE.`
		if pe.Detail != detail || pe.Hint != hint {
			t.Errorf("%s: detail %q hint %q, want %q %q", tc.sql, pe.Detail, pe.Hint, detail, hint)
		}
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT count(*) FROM trf_p", rows: []string{"2"}},
		// The referencing tables alone, and a table with the tables it references.
		{sql: "TRUNCATE trf_gc"},
		{sql: "TRUNCATE trf_c", code: "0A000", msg: "cannot truncate a table referenced in a foreign key constraint", detail: `Table "trf_gc" references "trf_c".`},
		{sql: "INSERT INTO trf_gc VALUES (1, 1)"},
		{sql: "TRUNCATE trf_c, trf_gc"},
		{sql: "SELECT count(*) FROM trf_p", rows: []string{"2"}},
		{sql: "INSERT INTO trf_c VALUES (1, 1)"},
		{sql: "INSERT INTO trf_gc VALUES (1, 1)"},
		{sql: "CREATE TABLE trf_ggc (gid int REFERENCES trf_gc)"},
	})

	// The tables that reference trf_p in OID order, then those that reference them.
	c := mustRun(t, s, "TRUNCATE trf_p CASCADE")
	var got []string
	for _, n := range c.notices {
		got = append(got, n.Severity+" "+n.Message)
	}
	if want := `NOTICE truncate cascades to table "trf_c",NOTICE truncate cascades to table "trf_gc",NOTICE truncate cascades to table "trf_ggc"`; strings.Join(got, ",") != want {
		t.Errorf("notices %q, want %s", got, want)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT (SELECT count(*) FROM trf_p), (SELECT count(*) FROM trf_c), (SELECT count(*) FROM trf_gc)", rows: []string{"0|0|0"}},
		// A new key is enforced as before after the pragma of the deferred keys is off.
		{sql: "INSERT INTO trf_c VALUES (1, 7)", code: "23503", msg: `insert or update on table "trf_c" violates foreign key constraint "trf_c_pid_fkey"`, detail: `Key (pid)=(7) is not present in table "trf_p".`},
		{sql: "BEGIN"},
		{sql: "TRUNCATE trf_p CASCADE"},
		{sql: "INSERT INTO trf_c VALUES (1, 7)", code: "23503", msg: `insert or update on table "trf_c" violates foreign key constraint "trf_c_pid_fkey"`, detail: `Key (pid)=(7) is not present in table "trf_p".`},
		{sql: "ROLLBACK"},

		// A key from the table to itself is no obstacle.
		{sql: "CREATE TABLE trf_self (id int PRIMARY KEY, up int REFERENCES trf_self)"},
		{sql: "INSERT INTO trf_self VALUES (1, NULL), (2, 1)"},
		{sql: "TRUNCATE trf_self"},
		{sql: "SELECT count(*) FROM trf_self", rows: []string{"0"}},
	})
}

// The foreign key actions of SQLite find no row of a child that goes with its parent, and the keys that
// are NOT ENFORCED count for CASCADE and for the check of a table that has triggers.
func TestTruncateKeyActions(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE tra_p (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE tra_c (a int NOT NULL REFERENCES tra_p ON DELETE SET NULL)"},
		{sql: "INSERT INTO tra_p VALUES (1)"},
		{sql: "INSERT INTO tra_c VALUES (1)"},
	})
	c := mustRun(t, s, "TRUNCATE tra_p CASCADE")
	if len(c.notices) != 1 || c.notices[0].Message != `truncate cascades to table "tra_c"` {
		t.Errorf("notices %v", c.notices)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT (SELECT count(*) FROM tra_p), (SELECT count(*) FROM tra_c)", rows: []string{"0|0"}},
		{sql: "INSERT INTO tra_p VALUES (1)"},
		{sql: "INSERT INTO tra_c VALUES (1)"},
		{sql: "TRUNCATE tra_p, tra_c"},
		{sql: "SELECT (SELECT count(*) FROM tra_p), (SELECT count(*) FROM tra_c)", rows: []string{"0|0"}},
		{sql: "INSERT INTO tra_p VALUES (1)"},
		{sql: "INSERT INTO tra_c VALUES (1)"},
		{sql: "TRUNCATE tra_c, tra_p"},
		{sql: "SELECT (SELECT count(*) FROM tra_p), (SELECT count(*) FROM tra_c)", rows: []string{"0|0"}},

		// ON COMMIT DELETE ROWS takes the same way.
		{sql: "CREATE TEMP TABLE tra_tp (id int PRIMARY KEY) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE tra_tc (a int NOT NULL REFERENCES tra_tp ON DELETE SET NULL) ON COMMIT DELETE ROWS"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO tra_tp VALUES (1)"},
		{sql: "INSERT INTO tra_tc VALUES (1)"},
		{sql: "COMMIT"},
		{sql: "SELECT (SELECT count(*) FROM tra_tp), (SELECT count(*) FROM tra_tc)", rows: []string{"0|0"}},

		// A table that only NOT ENFORCED keys reference has no triggers and truncates alone; CASCADE follows the keys.
		{sql: "CREATE TABLE tra_np (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE tra_nc (a int REFERENCES tra_np NOT ENFORCED)"},
		{sql: "INSERT INTO tra_np VALUES (1)"},
		{sql: "INSERT INTO tra_nc VALUES (1)"},
		{sql: "TRUNCATE tra_np"},
		{sql: "SELECT (SELECT count(*) FROM tra_np), (SELECT count(*) FROM tra_nc)", rows: []string{"0|1"}},
		{sql: "INSERT INTO tra_np VALUES (1)"},
	})
	c = mustRun(t, s, "TRUNCATE tra_np CASCADE")
	if len(c.notices) != 1 || c.notices[0].Message != `truncate cascades to table "tra_nc"` {
		t.Errorf("notices %v", c.notices)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT (SELECT count(*) FROM tra_np), (SELECT count(*) FROM tra_nc)", rows: []string{"0|0"}},

		// A table with an enforced key too has triggers: the lowest OID of the tables that reference it is named.
		{sql: "CREATE TABLE tra_q (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE tra_qn (a int REFERENCES tra_q NOT ENFORCED)"},
		{sql: "CREATE TABLE tra_qe (a int REFERENCES tra_q)"},
		{sql: "TRUNCATE tra_q", code: "0A000", msg: "cannot truncate a table referenced in a foreign key constraint", detail: `Table "tra_qn" references "tra_q".`},
	})
}
