package session

import "testing"

// TestRowLockingClauses: each strength of FOR UPDATE, with OF, NOWAIT and SKIP LOCKED, reads the rows; a clause at the top of a
// READ COMMITTED statement over tables gives the writer back, and one in a view or a subquery keeps it. A read-only transaction refuses a table that is not temporary with the tag of the
// first clause, as PostgreSQL 18.7 does ("cannot execute SELECT FOR SHARE in a read-only transaction").
func TestRowLockingClauses(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rl (a int PRIMARY KEY, b int)", "INSERT INTO rl VALUES (1, 10), (2, 20)", "CREATE TEMP TABLE rlt (a int)",
		"CREATE VIEW rlv AS SELECT * FROM rl")
	mustRun(t, s, "BEGIN")
	if s.write != nil {
		t.Fatal("BEGIN took the writer")
	}
	mustRun(t, s, "SELECT * FROM rl")
	if s.write != nil {
		t.Fatal("a SELECT without a locking clause took the writer")
	}
	for _, c := range []struct {
		sql, want string
		keeps     bool // the writer stays with the transaction
	}{
		{"SELECT b FROM rl WHERE a = 1 FOR NO KEY UPDATE", "10", false},
		{"SELECT b FROM rl WHERE a = 2 FOR UPDATE", "20", false},
		{"SELECT b FROM rl WHERE a = 2 FOR SHARE", "20", false},
		{"SELECT b FROM rl WHERE a = 1 FOR KEY SHARE", "10", false},
		{"SELECT b FROM rl WHERE a = 1 FOR NO KEY UPDATE NOWAIT", "10", false},
		{"SELECT b FROM rl WHERE a = 1 FOR SHARE SKIP LOCKED", "10", false},
		{"SELECT x.b FROM rl x, rl y WHERE x.a = 1 AND y.a = 2 FOR KEY SHARE OF y", "10", false},
		{"SELECT b FROM rlv WHERE a = 1 FOR UPDATE", "10", true},
		{"SELECT b FROM (SELECT * FROM rl FOR UPDATE) q WHERE a = 2", "20", true},
		{"SELECT b FROM rl WHERE a IN (SELECT a FROM rl FOR SHARE) AND a = 1 FOR UPDATE", "10", true},
	} {
		mustRun(t, s, "ROLLBACK")
		mustRun(t, s, "BEGIN")
		wantOne(t, s, c.sql, c.want)
		if (s.write != nil) != c.keeps {
			t.Errorf("%s: writer held = %v, want %v", c.sql, s.write != nil, c.keeps)
		}
	}
	mustRun(t, s, "ROLLBACK")

	for _, c := range []struct{ sql, msg string }{
		{"SELECT * FROM rl FOR UPDATE", "SELECT FOR UPDATE"},
		{"SELECT * FROM rl FOR NO KEY UPDATE", "SELECT FOR NO KEY UPDATE"},
		{"SELECT * FROM rl FOR SHARE", "SELECT FOR SHARE"},
		{"SELECT * FROM rlv FOR KEY SHARE", "SELECT FOR KEY SHARE"},
		{"SELECT * FROM rlt, rl FOR SHARE OF rl", "SELECT FOR SHARE"},
	} {
		mustRun(t, s, "BEGIN READ ONLY")
		wantSQLErr(t, s, c.sql, "25006", "cannot execute "+c.msg+" in a read-only transaction")
		mustRun(t, s, "ROLLBACK")
	}
	// A temporary table is not refused, and a query without a table has nothing to lock.
	mustRun(t, s, "BEGIN READ ONLY")
	mustRun(t, s, "SELECT * FROM rlt FOR UPDATE")
	mustRun(t, s, "SELECT 1 FOR UPDATE")
	mustRun(t, s, "ROLLBACK")

	// The first clause names the refusal even when its relation is temporary.
	for _, c := range []struct{ sql, msg string }{
		{"SELECT * FROM rlt, rl FOR SHARE OF rlt FOR UPDATE OF rl", "SELECT FOR SHARE"},
		{"SELECT * FROM rl, rlt FOR SHARE OF rlt FOR UPDATE OF rl", "SELECT FOR SHARE"},
		{"SELECT * FROM rl, rlt FOR UPDATE OF rl FOR SHARE OF rlt", "SELECT FOR UPDATE"},
	} {
		mustRun(t, s, "BEGIN READ ONLY")
		wantSQLErr(t, s, c.sql, "25006", "cannot execute "+c.msg+" in a read-only transaction")
		mustRun(t, s, "ROLLBACK")
	}

	// A relation on the nullable side of an outer join cannot be locked; the planner says so before a read-only transaction
	// refuses the clause.
	runAll(t, s, "CREATE TABLE rl2 (a int)")
	for _, c := range []struct{ sql, msg string }{
		{"SELECT * FROM rl LEFT JOIN rl2 l2 USING (a) FOR UPDATE", "FOR UPDATE"},
		{"SELECT * FROM rl LEFT JOIN rl2 l2 USING (a) FOR UPDATE OF l2", "FOR UPDATE"},
		{"SELECT * FROM rl RIGHT JOIN rl2 l2 USING (a) FOR SHARE", "FOR SHARE"},
		{"SELECT * FROM rl FULL JOIN rl2 l2 USING (a) FOR NO KEY UPDATE OF rl", "FOR NO KEY UPDATE"},
		{"SELECT * FROM rl JOIN rl2 l2 USING (a) LEFT JOIN rlt ON rlt.a = rl.a FOR KEY SHARE OF rlt", "FOR KEY SHARE"},
		{"SELECT * FROM rl LEFT JOIN (rl2 l2 JOIN rlt ON true) ON true FOR UPDATE OF l2", "FOR UPDATE"},
	} {
		wantSQLErr(t, s, c.sql, "0A000", c.msg+" cannot be applied to the nullable side of an outer join")
	}
	mustRun(t, s, "BEGIN READ ONLY")
	wantSQLErr(t, s, "SELECT * FROM rl LEFT JOIN rl2 l2 USING (a) FOR UPDATE", "0A000", "FOR UPDATE cannot be applied to the nullable side of an outer join")
	mustRun(t, s, "ROLLBACK")
	// The other side, and a mark on a relation that is not under the join, are fine.
	for _, sql := range []string{
		"SELECT * FROM rl LEFT JOIN rl2 l2 USING (a) FOR UPDATE OF rl",
		"SELECT * FROM rl RIGHT JOIN rl2 l2 USING (a) FOR SHARE OF l2",
		"SELECT * FROM rl JOIN rl2 l2 USING (a) LEFT JOIN rlt ON rlt.a = rl.a FOR KEY SHARE OF rl",
		"SELECT * FROM rl LEFT JOIN (rl2 l2 JOIN rlt ON true) ON true FOR UPDATE OF rl",
	} {
		mustRun(t, s, sql)
	}

	// The checks of the analysis are those of FOR UPDATE.
	wantSQLErr(t, s, "SELECT * FROM rl FOR UPDATE OF nosuch", "42P01", `relation "nosuch" in FOR UPDATE clause not found in FROM clause`)
	wantSQLErr(t, s, "SELECT count(*) FROM rl FOR KEY SHARE", "0A000", "FOR KEY SHARE is not allowed with aggregate functions")
}

// TestRowLockingExtended: the statement of Zitadel's projection handler, with its values as parameters.
func TestRowLockingExtended(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rl_cs (instance_id text, projection_name text, position numeric)", "INSERT INTO rl_cs VALUES ('i', 'p', 1)")
	mustRun(t, s, "BEGIN")
	if err := parse(s, "", "SELECT position FROM rl_cs WHERE instance_id = $1 AND projection_name = $2 FOR NO KEY UPDATE"); err != nil {
		t.Fatal(err)
	}
	mustBind(t, s, "", "", "i", "p")
	if got := mustExec(t, s, "").sets[0].rows; len(got) != 1 || got[0][0] != "1" {
		t.Errorf("rows %v, want 1", got)
	}
	mustSync(t, s)
	if s.write != nil {
		t.Error("the writer is kept")
	}
	mustRun(t, s, "COMMIT")
}
