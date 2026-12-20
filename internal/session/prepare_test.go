package session

import "testing"

func TestPrepareDeallocate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "PREPARE p1 AS SELECT 1")
	mustRun(t, s, "PREPARE p2 (int, text) AS SELECT $1, $2")
	wantSQLErr(t, s, "PREPARE p1 AS SELECT 2", "42P05", `prepared statement "p1" already exists`)
	wantSQLErr(t, s, "PREPARE p3 (nosuch) AS SELECT 1", "42704", `type "nosuch" does not exist`)
	if got := s.stmts["p2"].types; len(got) != 2 || got[0] != 23 || got[1] != 25 {
		t.Errorf("the types of p2 are %v, want int4 and text", got)
	}
	c := mustRun(t, s, "DEALLOCATE p1")
	if c.tags[0] != "DEALLOCATE" {
		t.Errorf("tag %q", c.tags[0])
	}
	wantSQLErr(t, s, "DEALLOCATE p1", "26000", `prepared statement "p1" does not exist`)
	mustRun(t, s, "DEALLOCATE PREPARE p2")
	mustRun(t, s, "PREPARE p3 AS SELECT 3")
	if c := mustRun(t, s, "DEALLOCATE ALL"); c.tags[0] != "DEALLOCATE ALL" || len(s.stmts) != 0 {
		t.Errorf("DEALLOCATE ALL: tag %q, %d statements left", c.tags[0], len(s.stmts))
	}
	wantSQLErr(t, s, "EXECUTE p3", "26000", `prepared statement "p3" does not exist`)
	mustRun(t, s, "PREPARE p4 AS SELECT 4")
	if c := mustRun(t, s, "EXECUTE p4"); c.tags[0] != "SELECT 1" {
		t.Errorf("EXECUTE p4: tag %q", c.tags[0])
	}
}

func TestDiscard(t *testing.T) {
	s := open(t, map[string]string{"application_name": "pg_regress"})
	runAll(t, s, "SET application_name = 'discard_test'", "CREATE TEMP TABLE dt (x int)", "PREPARE p4 AS SELECT 4",
		"CREATE SEQUENCE ds", "SELECT nextval('ds')")
	wantSQLErr(t, s, "BEGIN; DISCARD ALL", "25001", "DISCARD ALL cannot run inside a transaction block")
	mustRun(t, s, "ROLLBACK")
	if c := mustRun(t, s, "DISCARD ALL"); c.tags[0] != "DISCARD ALL" {
		t.Errorf("tag %q", c.tags[0])
	}
	if got := show(t, s, "application_name"); got != "pg_regress" {
		t.Errorf("application_name %q after DISCARD ALL, want pg_regress", got)
	}
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'dt'", "0")
	wantSQLErr(t, s, "EXECUTE p4", "26000", `prepared statement "p4" does not exist`)
	wantSQLErr(t, s, "SELECT currval('ds')", "55000", `currval of sequence "ds" is not yet defined in this session`)
	// The temp schema comes back with the next temp table.
	mustRun(t, s, "CREATE TEMP TABLE dt2 (x int)")
	mustRun(t, s, "DISCARD TEMP")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'dt2'", "0")
	mustRun(t, s, "CREATE TEMP TABLE dt3 (x int)")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'dt3'", "1")
	// DISCARD TEMP may run in a block, and a rollback brings the tables back.
	runAll(t, s, "BEGIN", "DISCARD TEMP")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'dt3'", "0")
	mustRun(t, s, "ROLLBACK")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'dt3'", "1")
	// PLANS changes nothing; SEQUENCES forgets currval and lastval.
	mustRun(t, s, "SELECT nextval('ds')")
	mustRun(t, s, "DISCARD PLANS")
	wantOne(t, s, "SELECT currval('ds')", "2")
	if c := mustRun(t, s, "DISCARD SEQUENCES"); c.tags[0] != "DISCARD SEQUENCES" {
		t.Errorf("tag %q", c.tags[0])
	}
	wantSQLErr(t, s, "SELECT currval('ds')", "55000", `currval of sequence "ds" is not yet defined in this session`)
	wantSQLErr(t, s, "SELECT lastval()", "55000", "lastval is not yet defined in this session")
	// A session without temp tables takes no writer, and DISCARD is allowed in a read-only transaction.
	s2 := open(t, nil)
	runAll(t, s2, "BEGIN READ ONLY", "DISCARD TEMP", "COMMIT")
}

// A prepared statement of the extended protocol is one of SQL, and DEALLOCATE closes it.
func TestDeallocateExtendedStatement(t *testing.T) {
	s := open(t, nil)
	if err := s.Parse(t.Context(), "ext", "SELECT 1", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantSQLErr(t, s, "PREPARE ext AS SELECT 2", "42P05", `prepared statement "ext" already exists`)
	mustRun(t, s, "DEALLOCATE ext")
	if s.stmts["ext"] != nil {
		t.Error("DEALLOCATE left the statement")
	}
}
