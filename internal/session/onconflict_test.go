package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestOnConflictRows: the tags and RETURNING rows of INSERT ... ON CONFLICT. The tag counts the rows inserted
// and those updated, and RETURNING reports those and not the ones DO NOTHING skipped.
func TestOnConflictRows(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE oc_r (a integer PRIMARY KEY, b text)")
	mustRun(t, s, "INSERT INTO oc_r VALUES (1, 'one'), (2, 'two')")
	for _, c := range []struct{ sql, rows, tag string }{
		{"INSERT INTO oc_r VALUES (1, 'x'), (3, 'three') ON CONFLICT DO NOTHING", "", "INSERT 0 1"},
		{"INSERT INTO oc_r VALUES (1, 'x'), (4, 'four') ON CONFLICT (a) DO UPDATE SET b = excluded.b || '!'", "", "INSERT 0 2"},
		{"INSERT INTO oc_r AS t VALUES (2, 'y'), (5, 'five') ON CONFLICT (a) DO UPDATE SET b = t.b || excluded.b WHERE t.a > 1 RETURNING a, b", "[[2 twoy] [5 five]]", "INSERT 0 2"},
		{"INSERT INTO oc_r VALUES (1, 'q'), (6, 'six') ON CONFLICT (a) DO UPDATE SET b = 'no' WHERE false RETURNING a, b", "[[6 six]]", "INSERT 0 1"},
		{"INSERT INTO oc_r VALUES (1, 'q'), (7, 'seven') ON CONFLICT DO NOTHING RETURNING a", "[[7]]", "INSERT 0 1"},
		{"INSERT INTO oc_r SELECT a, b || '?' FROM oc_r WHERE a < 3 ON CONFLICT (a) DO UPDATE SET b = excluded.b RETURNING a, b", "[[1 x!?] [2 twoy?]]", "INSERT 0 2"},
	} {
		if c.rows == "" {
			if got := mustRun(t, s, c.sql); len(got.sets) != 0 || fmt.Sprint(got.tags) != "["+c.tag+"]" {
				t.Errorf("%s: %d result sets, tags %v, want none and [%s]", c.sql, len(got.sets), got.tags, c.tag)
			}
			continue
		}
		if rows, tag := returned(t, s, c.sql); rows != c.rows || tag != c.tag {
			t.Errorf("%s:\n got %s, %s\nwant %s, %s", c.sql, rows, tag, c.rows, c.tag)
		}
	}
	got := fmt.Sprint(mustRun(t, s, "SELECT a, b FROM oc_r ORDER BY a").sets[0].rows)
	if want := "[[1 x!?] [2 twoy?] [3 three] [4 four] [5 five] [6 six] [7 seven]]"; got != want {
		t.Errorf("rows after the statements: %s, want %s", got, want)
	}
}

// TestOnConflictSecondHit: a row that the statement itself inserted or updated is not updated again (P11,
// ExecOnConflictUpdate, nodeModifyTable.c:2740): 21000, before the WHERE of DO UPDATE is evaluated, and the statement
// leaves no row behind.
func TestOnConflictSecondHit(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE oc_s (a integer PRIMARY KEY, b text)")
	mustRun(t, s, "INSERT INTO oc_s VALUES (1, 'one')")
	const msg = "ON CONFLICT DO UPDATE command cannot affect row a second time"
	const hint = "Ensure that no rows proposed for insertion within the same command have duplicate constrained values."
	for _, sql := range []string{
		"INSERT INTO oc_s VALUES (8, 'a'), (8, 'b') ON CONFLICT (a) DO UPDATE SET b = excluded.b",
		"INSERT INTO oc_s VALUES (1, 'x'), (1, 'y') ON CONFLICT (a) DO UPDATE SET b = excluded.b",
		"INSERT INTO oc_s VALUES (8, 'a'), (8, 'b') ON CONFLICT (a) DO UPDATE SET b = excluded.b WHERE false",
		"INSERT INTO oc_s SELECT 9, 'a' UNION ALL SELECT 9, 'b' ON CONFLICT (a) DO UPDATE SET b = excluded.b",
	} {
		_, err := run(s, sql)
		if pe := wantErr(t, err, pgerr.CardinalityViolation, msg); pe.Hint != hint {
			t.Errorf("%s: hint %q, want %q", sql, pe.Hint, hint)
		}
		if got := fmt.Sprint(mustRun(t, s, "SELECT a, b FROM oc_s ORDER BY a").sets[0].rows); got != "[[1 one]]" {
			t.Errorf("%s: rows %s after the failure, want [[1 one]]", sql, got)
		}
	}
	// An existing row that WHERE keeps from changing is not updated, so it can be hit again; and a DO NOTHING
	// statement can propose a key twice.
	for _, c := range []struct{ sql, tag string }{
		{"INSERT INTO oc_s VALUES (1, 'x'), (1, 'y') ON CONFLICT (a) DO UPDATE SET b = excluded.b WHERE false", "INSERT 0 0"},
		{"INSERT INTO oc_s VALUES (8, 'a'), (8, 'b') ON CONFLICT (a) DO NOTHING", "INSERT 0 1"},
		{"INSERT INTO oc_s VALUES (1, 'z') ON CONFLICT (a) DO UPDATE SET b = excluded.b", "INSERT 0 1"},
		{"INSERT INTO oc_s VALUES (1, 'w') ON CONFLICT (a) DO UPDATE SET b = excluded.b", "INSERT 0 1"},
	} {
		if got := mustRun(t, s, c.sql); fmt.Sprint(got.tags) != "["+c.tag+"]" {
			t.Errorf("%s: tags %v, want %s", c.sql, got.tags, c.tag)
		}
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b FROM oc_s ORDER BY a").sets[0].rows); got != "[[1 w] [8 a]]" {
		t.Errorf("rows %s, want [[1 w] [8 a]]", got)
	}
}

// TestOnConflictMem: the set of the rows that DO UPDATE has changed is accounted to the statement (D5), 24 bytes a
// row, and one that outgrows pqlite.statement_mem fails with 53200.
func TestOnConflictMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE oc_m (a integer PRIMARY KEY, b text)")
	mustRun(t, s, "INSERT INTO oc_m VALUES (1, 'x')")
	for range 13 {
		mustRun(t, s, "INSERT INTO oc_m SELECT a + (SELECT count(*) FROM oc_m), b FROM oc_m")
	}
	const upsert = "INSERT INTO oc_m SELECT a, b FROM oc_m ON CONFLICT (a) DO UPDATE SET b = excluded.b || 'y'"
	mustRun(t, s, "SET pqlite.statement_mem = '64kB'")
	_, err := run(s, upsert)
	wantErr(t, err, pgerr.OutOfMemory, "out of memory")
	if got := mustRun(t, s, "SELECT count(*) FROM oc_m WHERE b = 'x'").sets[0].rows[0][0]; got != "8192" {
		t.Errorf("rows unchanged after the failure: %s, want 8192", got)
	}
	mustRun(t, s, "RESET pqlite.statement_mem")
	if got := mustRun(t, s, upsert); fmt.Sprint(got.tags) != "[INSERT 0 8192]" {
		t.Errorf("tags %v with the default limit, want [INSERT 0 8192]", got.tags)
	}
}

// TestOnConflictConstraints: a row that breaks a constraint that ON CONFLICT does not handle is the error of
// PostgreSQL, from the replay of the statement; the arbiters are left out of the diagnosis (R9), so a key that
// DO NOTHING skips is no error and a NOT NULL violation of the proposed row comes before any conflict.
func TestOnConflictConstraints(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE oc_u (a integer PRIMARY KEY, d integer UNIQUE, n integer NOT NULL DEFAULT 0)")
	mustRun(t, s, "INSERT INTO oc_u VALUES (1, 10, 1)")
	for _, c := range []struct{ sql, code, msg string }{
		{"INSERT INTO oc_u VALUES (4, 10) ON CONFLICT (a) DO NOTHING", pgerr.UniqueViolation, `duplicate key value violates unique constraint "oc_u_d_key"`},
		{"INSERT INTO oc_u VALUES (4, 10) ON CONFLICT (a) DO UPDATE SET n = 5", pgerr.UniqueViolation, `duplicate key value violates unique constraint "oc_u_d_key"`},
		{"INSERT INTO oc_u VALUES (1, 11, NULL) ON CONFLICT (a) DO NOTHING", pgerr.NotNullViolation, `null value in column "n" of relation "oc_u" violates not-null constraint`},
		{"INSERT INTO oc_u VALUES (1, 11, NULL) ON CONFLICT DO NOTHING", pgerr.NotNullViolation, `null value in column "n" of relation "oc_u" violates not-null constraint`},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if c.code == pgerr.UniqueViolation && !strings.Contains(pe.Detail, "Key (d)=(10) already exists.") {
			t.Errorf("%s: detail %q", c.sql, pe.Detail)
		}
	}
	if got := mustRun(t, s, "INSERT INTO oc_u VALUES (4, 10) ON CONFLICT DO NOTHING"); fmt.Sprint(got.tags) != "[INSERT 0 0]" {
		t.Errorf("DO NOTHING of a key that exists: tags %v, want [INSERT 0 0]", got.tags)
	}
	if got := mustRun(t, s, "INSERT INTO oc_u VALUES (2, 10) ON CONFLICT (d) DO UPDATE SET n = excluded.a"); fmt.Sprint(got.tags) != "[INSERT 0 1]" {
		t.Errorf("DO UPDATE through d: tags %v, want [INSERT 0 1]", got.tags)
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, d, n FROM oc_u ORDER BY a").sets[0].rows); got != "[[1 10 2]]" {
		t.Errorf("rows %s, want [[1 10 2]]", got)
	}
}

// TestOnConflictIndexes: the arbiter that SQLite matches with the clause's target is the index of PostgreSQL's
// inference, for an expression, a partial and a NULLS NOT DISTINCT index; DEFAULT and a sub-select over another table
// are valid in the SET list.
func TestOnConflictIndexes(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE oc_x (a integer, b text)")
	mustRun(t, s, "CREATE UNIQUE INDEX oc_x_lower ON oc_x (lower(b))")
	mustRun(t, s, "CREATE TABLE oc_pp (a integer, b text)")
	mustRun(t, s, "CREATE UNIQUE INDEX oc_pp_a ON oc_pp (a) WHERE b IS NOT NULL")
	mustRun(t, s, "CREATE TABLE oc_nn (a integer, b integer, UNIQUE NULLS NOT DISTINCT (a))")
	mustRun(t, s, "CREATE TABLE oc_df (a integer PRIMARY KEY, c integer DEFAULT 7, d integer)")
	mustRun(t, s, "CREATE TABLE oc_src (x integer)")
	mustRun(t, s, "INSERT INTO oc_x VALUES (1, 'X')")
	mustRun(t, s, "INSERT INTO oc_pp VALUES (1, 'x')")
	mustRun(t, s, "INSERT INTO oc_nn VALUES (NULL, 1)")
	mustRun(t, s, "INSERT INTO oc_df VALUES (1, 1, 1)")
	mustRun(t, s, "INSERT INTO oc_src VALUES (5), (9)")
	for _, c := range []struct{ sql, tag string }{
		{"INSERT INTO oc_x VALUES (2, 'x') ON CONFLICT (lower(b)) DO UPDATE SET a = excluded.a", "INSERT 0 1"},
		{"INSERT INTO oc_pp VALUES (1, 'y') ON CONFLICT (a) WHERE b IS NOT NULL DO NOTHING", "INSERT 0 0"},
		{"INSERT INTO oc_pp VALUES (1, NULL) ON CONFLICT (a) WHERE b IS NOT NULL DO NOTHING", "INSERT 0 1"},
		{"INSERT INTO oc_nn VALUES (NULL, 2) ON CONFLICT (a) DO UPDATE SET b = excluded.b", "INSERT 0 1"},
		{"INSERT INTO oc_nn VALUES (NULL, 3) ON CONFLICT DO NOTHING", "INSERT 0 0"},
		{"INSERT INTO oc_df VALUES (1, 2, 3) ON CONFLICT (a) DO UPDATE SET c = DEFAULT, d = (SELECT max(x) FROM oc_src)", "INSERT 0 1"},
	} {
		if got := mustRun(t, s, c.sql); fmt.Sprint(got.tags) != "["+c.tag+"]" {
			t.Errorf("%s: tags %v, want %s", c.sql, got.tags, c.tag)
		}
	}
	for _, c := range []struct{ sql, want string }{
		{"SELECT a, b FROM oc_x", "[[2 X]]"},
		{"SELECT a, b FROM oc_pp ORDER BY b NULLS LAST", "[[1 x] [1 ]]"},
		{"SELECT a, b FROM oc_nn", "[[ 2]]"},
		{"SELECT a, c, d FROM oc_df", "[[1 7 9]]"},
	} {
		if got := fmt.Sprint(mustRun(t, s, c.sql).sets[0].rows); got != c.want {
			t.Errorf("%s: %s, want %s", c.sql, got, c.want)
		}
	}
	for _, sql := range []string{
		"INSERT INTO oc_pp VALUES (1, 'y') ON CONFLICT (a) DO NOTHING",
		"INSERT INTO oc_x VALUES (1, 'y') ON CONFLICT (b) DO NOTHING",
	} {
		_, err := run(s, sql)
		wantErr(t, err, pgerr.InvalidColumnReference, "there is no unique or exclusion constraint matching the ON CONFLICT specification")
	}
}

// TestOnConflictUpdatedRow: a DO UPDATE that breaks a constraint is reported for the row it makes, the existing row
// after SET with excluded the proposed one, and not for the proposed row (ExecOnConflictUpdate, nodeModifyTable.c:2740, then
// ExecUpdate): NOT NULL, CHECK (also a NOT VALID one, which PostgreSQL rechecks, R10), the unique indexes, the arbiter
// among them, and the foreign keys at the end of the statement, as an UPDATE does (child side only if its columns changed).
func TestOnConflictUpdatedRow(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{
		"CREATE TABLE ocu_p5 (a integer PRIMARY KEY, b integer, c integer)",
		"INSERT INTO ocu_p5 VALUES (1, -1, 0)",
		"ALTER TABLE ocu_p5 ADD CONSTRAINT ocu_p5_ck CHECK (b > 0) NOT VALID",
		"CREATE TABLE ocu_r1 (id integer PRIMARY KEY, email text UNIQUE, bal integer CHECK (bal >= 0))",
		"INSERT INTO ocu_r1 VALUES (1, 'a@x', 3)",
		"CREATE TABLE ocu_p3 (a integer PRIMARY KEY, d integer UNIQUE)",
		"INSERT INTO ocu_p3 VALUES (1, 1), (2, 2)",
		"CREATE TABLE ocu_nn (a integer PRIMARY KEY, n integer NOT NULL)",
		"INSERT INTO ocu_nn VALUES (1, 1)",
		"CREATE TABLE ocu_p11 (id integer PRIMARY KEY, v integer)",
		"CREATE TABLE ocu_p11c (pid integer REFERENCES ocu_p11)",
		"INSERT INTO ocu_p11 VALUES (1, 0)",
		"INSERT INTO ocu_p11c VALUES (1)",
		"CREATE TABLE ocu_r3p (id integer PRIMARY KEY)",
		"CREATE TABLE ocu_r3 (id integer PRIMARY KEY, pid integer REFERENCES ocu_r3p (id))",
		"INSERT INTO ocu_r3p VALUES (1)",
		"INSERT INTO ocu_r3 VALUES (1, 1), (2, 1), (3, 1)",
	} {
		mustRun(t, s, sql)
	}
	for _, c := range []struct{ sql, code, msg, detail string }{
		{"INSERT INTO ocu_p5 VALUES (1, 5, 0) ON CONFLICT (a) DO UPDATE SET c = 2",
			pgerr.CheckViolation, `new row for relation "ocu_p5" violates check constraint "ocu_p5_ck"`, "Failing row contains (1, -1, 2)."},
		{"INSERT INTO ocu_r1 VALUES (1, 'a@x', 5) ON CONFLICT (id) DO UPDATE SET bal = ocu_r1.bal - excluded.bal",
			pgerr.CheckViolation, `new row for relation "ocu_r1" violates check constraint "ocu_r1_bal_check"`, "Failing row contains (1, a@x, -2)."},
		{"INSERT INTO ocu_p3 VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET d = 2",
			pgerr.UniqueViolation, `duplicate key value violates unique constraint "ocu_p3_d_key"`, "Key (d)=(2) already exists."},
		// The updated row may break the arbiter itself, as an UPDATE can.
		{"INSERT INTO ocu_p3 VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET a = 2",
			pgerr.UniqueViolation, `duplicate key value violates unique constraint "ocu_p3_pkey"`, "Key (a)=(2) already exists."},
		{"INSERT INTO ocu_nn VALUES (1, 2) ON CONFLICT (a) DO UPDATE SET n = NULL",
			pgerr.NotNullViolation, `null value in column "n" of relation "ocu_nn" violates not-null constraint`, "Failing row contains (1, null)."},
		{"INSERT INTO ocu_p11 VALUES (1, 5) ON CONFLICT (id) DO UPDATE SET id = 6",
			pgerr.ForeignKeyViolation, `update or delete on table "ocu_p11" violates foreign key constraint "ocu_p11c_pid_fkey" on table "ocu_p11c"`,
			`Key (id)=(1) is still referenced from table "ocu_p11c".`},
		// Row 1 updates a row to a missing parent, and comes before row 2, which inserts one (P10).
		{"INSERT INTO ocu_r3 VALUES (3, 1), (4, 98) ON CONFLICT (id) DO UPDATE SET pid = 99",
			pgerr.ForeignKeyViolation, `insert or update on table "ocu_r3" violates foreign key constraint "ocu_r3_pid_fkey"`,
			"Key (pid)=(99) is not present in table \"ocu_r3p\"."},
		// The inserted row 4 is the first to break the key: the update of row 3 leaves its key as it is.
		{"INSERT INTO ocu_r3 VALUES (3, 1), (4, 98) ON CONFLICT (id) DO UPDATE SET pid = ocu_r3.pid",
			pgerr.ForeignKeyViolation, `insert or update on table "ocu_r3" violates foreign key constraint "ocu_r3_pid_fkey"`,
			"Key (pid)=(98) is not present in table \"ocu_r3p\"."},
	} {
		_, err := run(s, c.sql)
		if pe := wantErr(t, err, c.code, c.msg); pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, c.detail)
		}
	}
	for _, c := range []struct{ sql, want string }{
		{"SELECT a, b, c FROM ocu_p5", "[[1 -1 0]]"},
		{"SELECT id, bal FROM ocu_r1", "[[1 3]]"},
		{"SELECT a, d FROM ocu_p3 ORDER BY a", "[[1 1] [2 2]]"},
		{"SELECT id FROM ocu_p11", "[[1]]"},
		{"SELECT id, pid FROM ocu_r3 ORDER BY id", "[[1 1] [2 1] [3 1]]"},
	} {
		if got := fmt.Sprint(mustRun(t, s, c.sql).sets[0].rows); got != c.want {
			t.Errorf("%s after the failures: %s, want %s", c.sql, got, c.want)
		}
	}
}

// TestOnConflictConstraintName: ON CONSTRAINT names a constraint that has an index (get_constraint_index, lsyscache.c);
// a foreign key has none (42809), and the 42704 for an unknown name names the table and not its alias.
func TestOnConflictConstraintName(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ocn_p (a integer PRIMARY KEY, p integer REFERENCES ocn_p (a))")
	_, err := run(s, "INSERT INTO ocn_p VALUES (1, NULL) ON CONFLICT ON CONSTRAINT ocn_p_p_fkey DO NOTHING")
	wantErr(t, err, pgerr.WrongObjectType, "constraint in ON CONFLICT clause has no associated index")
	_, err = run(s, "INSERT INTO ocn_p AS x VALUES (1, NULL) ON CONFLICT ON CONSTRAINT nosuch DO NOTHING")
	wantErr(t, err, pgerr.UndefinedObject, `constraint "nosuch" for table "ocn_p" does not exist`)
}

// TestOnConflictInferenceAfterExpansion: PostgreSQL infers the index from the expressions after the planner has
// expanded named and default arguments, so a call written with argument names matches one written by position.
func TestOnConflictInferenceAfterExpansion(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE dn (d int)")
	mustRun(t, s, "CREATE UNIQUE INDEX dn_i ON dn ((make_interval(days => d)))")
	mustRun(t, s, "CREATE UNIQUE INDEX dn_p ON dn (d) WHERE make_interval(days => d) > interval '0'")
	mustRun(t, s, "INSERT INTO dn VALUES (1)")
	for _, sql := range []string{
		"INSERT INTO dn (d) VALUES (1) ON CONFLICT ((make_interval(0, 0, 0, d))) DO NOTHING",
		"INSERT INTO dn (d) VALUES (1) ON CONFLICT (d) WHERE make_interval(0, 0, 0, d) > interval '0' DO NOTHING",
	} {
		if c, err := run(s, sql); err != nil || c.tags[0] != "INSERT 0 0" {
			t.Errorf("%s: %v, %v, want INSERT 0 0", sql, c.tags, err)
		}
	}
}
