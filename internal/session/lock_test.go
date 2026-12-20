package session

import "testing"

// TestLockTable: LOCK TABLE runs in a transaction block only, checks its relations as PostgreSQL 18.7 does (the messages
// below were recorded on it), and takes the writer for the modes that conflict with ROW EXCLUSIVE.
func TestLockTable(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE SCHEMA ls", `CREATE SCHEMA "x y"`, "CREATE TABLE lk (a int)", "CREATE TABLE ls.t (a int)", `CREATE TABLE "x y"."T" (a int)`,
		"CREATE VIEW lv AS SELECT * FROM lk", "CREATE SEQUENCE lq", "CREATE INDEX lki ON lk (a)", "CREATE TEMP TABLE ltmp (a int)")

	wantSQLErr(t, s, "LOCK TABLE lk", "25P01", "LOCK TABLE can only be used in transaction blocks")
	wantSQLErr(t, s, "LOCK lk IN SHARE MODE", "25P01", "LOCK TABLE can only be used in transaction blocks")
	wantSQLErr(t, s, "LOCK TABLE nosuch", "25P01", "LOCK TABLE can only be used in transaction blocks")
	if s.write != nil {
		t.Fatal("a refused LOCK took the writer")
	}
	// A query string of several statements is a block, as in PostgreSQL.
	if c := mustRun(t, s, "LOCK TABLE lk IN SHARE MODE; SELECT 1"); len(c.tags) != 2 || c.tags[0] != "LOCK TABLE" {
		t.Errorf("LOCK TABLE then SELECT: tags %v", c.tags)
	}
	mustRun(t, s, "ROLLBACK")
	if s.write != nil {
		t.Fatal("the writer outlived its transaction")
	}

	// The modes weaker than SHARE only check the relations; SHARE and stronger take the writer.
	for _, c := range []struct {
		sql    string
		writer bool
	}{
		{"LOCK TABLE lk", true}, // ACCESS EXCLUSIVE
		{"LOCK TABLE lk IN ACCESS SHARE MODE", false},
		{"LOCK TABLE lk IN ROW SHARE MODE", false},
		{"LOCK TABLE lk IN ROW EXCLUSIVE MODE NOWAIT", false},
		{"LOCK TABLE lk IN SHARE UPDATE EXCLUSIVE MODE", false},
		{"LOCK TABLE lk IN SHARE MODE", true},
		{"LOCK TABLE lk IN SHARE ROW EXCLUSIVE MODE", true},
		{"LOCK TABLE lk IN EXCLUSIVE MODE", true},
		{"LOCK TABLE lk IN ACCESS EXCLUSIVE MODE NOWAIT", true},
		{"LOCK lk, ls.t IN SHARE MODE", true},
		{"LOCK TABLE ONLY lk IN SHARE MODE", true},
		{"LOCK TABLE lk * IN SHARE MODE", true},
		{`LOCK TABLE "x y"."T" IN SHARE MODE`, true},
		{"LOCK TABLE lv IN SHARE MODE", true},
		{"LOCK TABLE pg_class IN ROW SHARE MODE", false},
		{"LOCK TABLE ltmp IN ACCESS EXCLUSIVE MODE", false},
	} {
		mustRun(t, s, "BEGIN")
		c1 := mustRun(t, s, c.sql)
		if len(c1.tags) != 1 || c1.tags[0] != "LOCK TABLE" {
			t.Errorf("%s: tags %v", c.sql, c1.tags)
		}
		if (s.write != nil) != c.writer {
			t.Errorf("%s: writer held is %v, want %v", c.sql, s.write != nil, c.writer)
		}
		mustRun(t, s, "ROLLBACK")
	}

	// The checks of the relations come first in a block, and a failure fails the block.
	for _, c := range []struct{ sql, code, msg string }{
		{"LOCK TABLE nosuch", "42P01", `relation "nosuch" does not exist`},
		{"LOCK TABLE ls.nosuch", "42P01", `relation "ls.nosuch" does not exist`},
		{"LOCK TABLE nosuch.t", "3F000", `schema "nosuch" does not exist`},
		{"LOCK TABLE lk, ls.nosuch", "42P01", `relation "ls.nosuch" does not exist`},
		{"LOCK TABLE lq", "42809", `cannot lock relation "lq"`},
		{"LOCK TABLE lki", "42809", `cannot lock relation "lki"`},
		{"LOCK TABLE lk, lq IN SHARE MODE", "42809", `cannot lock relation "lq"`},
	} {
		mustRun(t, s, "BEGIN")
		wantSQLErr(t, s, c.sql, c.code, c.msg)
		if s.write != nil {
			t.Errorf("%s: a failed LOCK took the writer", c.sql)
		}
		wantSQLErr(t, s, "SELECT 1", "25P02", "current transaction is aborted, commands ignored until end of transaction block")
		mustRun(t, s, "ROLLBACK")
	}
	_, err := run(s, "BEGIN; LOCK TABLE lq")
	if pe := errOf(t, err); pe.Detail != "This operation is not supported for sequences." {
		t.Errorf("LOCK TABLE on a sequence: detail %q", pe.Detail)
	}
	mustRun(t, s, "ROLLBACK")

	// A read-only transaction takes no writer for any mode.
	mustRun(t, s, "BEGIN READ ONLY")
	mustRun(t, s, "LOCK TABLE lk IN SHARE MODE")
	if s.write != nil {
		t.Error("LOCK in a read-only transaction took the writer")
	}
	mustRun(t, s, "ROLLBACK")

	// The writer that LOCK took serves the statements after it, and a savepoint rolled back does not give it up.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	mustRun(t, s, "LOCK TABLE lk IN SHARE MODE")
	mustRun(t, s, "ROLLBACK TO a")
	if s.write == nil {
		t.Error("ROLLBACK TO a savepoint gave up the writer")
	}
	mustRun(t, s, "INSERT INTO lk VALUES (1)")
	mustRun(t, s, "COMMIT")
	wantOne(t, s, "SELECT count(*) FROM lk", "1")

	// The extended protocol runs it in a block and refuses it outside one.
	mustParse(t, s, "", "LOCK TABLE lk IN SHARE MODE")
	mustBind(t, s, "", "")
	if _, err := execPortal(s, ""); err == nil {
		t.Error("LOCK TABLE outside a block ran through the extended protocol")
	}
	mustSync(t, s)
	mustRun(t, s, "BEGIN")
	mustParse(t, s, "", "LOCK TABLE lk IN SHARE MODE")
	mustBind(t, s, "", "")
	if c := mustExec(t, s, ""); len(c.tags) != 1 || c.tags[0] != "LOCK TABLE" {
		t.Errorf("extended LOCK TABLE: tags %v", c.tags)
	}
	mustSync(t, s)
	if s.write == nil {
		t.Error("extended LOCK TABLE IN SHARE MODE took no writer")
	}
	mustRun(t, s, "ROLLBACK")
}
