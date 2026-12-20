package session

import (
	"testing"
)

// TestRowLockTriggerHandlerKeepsOuterError: the error of a wait for a locked row belongs to the statement that met the row. A
// statement of a trigger function, with a handler that catches every error, does not take it, and the UPDATE that
// met the row fails.
func TestRowLockTriggerHandlerKeepsOuterError(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "CREATE FUNCTION rl_swallow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN BEGIN INSERT INTO rlf VALUES (100 + NEW.a, 1); EXCEPTION WHEN OTHERS THEN RAISE NOTICE 'swallowed lock timeout'; END; RETURN NEW; END $$",
		"CREATE TRIGGER rl_t BEFORE UPDATE ON rlr FOR EACH ROW EXECUTE FUNCTION rl_swallow()")
	runAll(t, a, "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	runAll(t, b, "SET lock_timeout = '100ms'", "BEGIN", "INSERT INTO rlf VALUES (1, 1)")
	wantSQLErr(t, b, "UPDATE rlr SET b = b + 1 WHERE a IN (1, 2)", "55P03", "canceling statement due to lock timeout")
	runAll(t, b, "ROLLBACK")
	mustRun(t, a, "COMMIT")
	wantOne(t, a, "SELECT b FROM rlr WHERE a = 1", "10")
}

// TestRowLockErrorDoesNotOutlastStatement: a statement that failed leaves nothing of the wait behind, so the writes after a
// ROLLBACK TO are checked as before, and a lock error wins over the constraint error of a later row of its statement.
func TestRowLockErrorDoesNotOutlastStatement(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "ALTER TABLE rlr ADD CONSTRAINT rl_small CHECK (b < 100)", "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	runAll(t, b, "SET lock_timeout = '100ms'", "BEGIN", "INSERT INTO rlf VALUES (1, 1)", "SAVEPOINT x")
	wantSQLErr(t, b, "UPDATE rlr SET b = CASE a WHEN 1 THEN 5 ELSE 1000 END WHERE a IN (1, 2)", "55P03", "canceling statement due to lock timeout")
	runAll(t, b, "ROLLBACK TO x", "UPDATE rlr SET b = 7 WHERE a = 3", "COMMIT")
	mustRun(t, a, "COMMIT")
	wantOne(t, a, "SELECT b FROM rlr WHERE a = 3", "7")
}

// TestRowLockHandlerCatchesWait: a handler that catches the failed wait sees the row as it was, and the next write to the row
// still waits.
func TestRowLockHandlerCatchesWait(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "CREATE FUNCTION rl_catch() RETURNS int LANGUAGE plpgsql AS $$ BEGIN BEGIN UPDATE rlr SET b = 0 WHERE a = 1; EXCEPTION WHEN lock_not_available THEN RAISE NOTICE 'caught'; END; PERFORM 1 FROM rlr WHERE a = 1 AND b = 10; IF NOT FOUND THEN RETURN -1; END IF; UPDATE rlr SET b = 77 WHERE a = 1; RETURN 1; END $$")
	runAll(t, a, "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	runAll(t, b, "SET lock_timeout = '100ms'", "BEGIN", "INSERT INTO rlf VALUES (1, 1)")
	wantSQLErr(t, b, "SELECT rl_catch()", "55P03", "canceling statement due to lock timeout")
	runAll(t, b, "ROLLBACK")
	mustRun(t, a, "COMMIT")
	wantOne(t, a, "SELECT b FROM rlr WHERE a = 1", "10")
}

// TestRowLockDDLFails: TRUNCATE and ALTER COLUMN TYPE change the rows of the table, and a row that another session holds
// makes them fail, as PostgreSQL does for the lock that they cannot get (55P03 at the end of lock_timeout).
func TestRowLockDDLFails(t *testing.T) {
	for _, q := range []string{"TRUNCATE rlr", "ALTER TABLE rlr ALTER COLUMN b TYPE bigint USING b + 1"} {
		a, b := rowLockPair(t)
		runAll(t, a, "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
		runAll(t, b, "SET lock_timeout = '100ms'")
		wantSQLErr(t, b, q, "55P03", "canceling statement due to lock timeout")
		mustRun(t, a, "COMMIT")
		wantOne(t, a, "SELECT b FROM rlr WHERE a = 1", "10")
	}
}

// TestRowLockFailedReadGivesWriterBack: a locking SELECT that fails after it took the writer, inside a savepoint, gives the writer
// back with the statement, as it does when it succeeds: the transaction has written nothing, and the other sessions
// write while it goes on.
func TestRowLockFailedReadGivesWriterBack(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, b, "BEGIN", "SAVEPOINT s")
	wantSQLErr(t, b, "SELECT b / (a - a) FROM rlr WHERE a = 1 FOR UPDATE", "22012", "division by zero")
	if b.write != nil {
		t.Error("the failed statement kept the writer")
	}
	runAll(t, b, "ROLLBACK TO s")
	done := make(chan error, 1)
	go func() {
		_, err := run(a, "UPDATE rlr SET b = 0 WHERE a = 2")
		done <- err
	}()
	ends(t, done)
	runAll(t, b, "SELECT * FROM rlr WHERE a = 3 FOR UPDATE", "COMMIT")
}

// TestRowLockWriterNotedOnlyWhileHeld: a session whose writer() fails after the writer lock was taken (here the 40001 of a
// stale snapshot) is not noted as the holder of the writer, or a wait for the writer would find a cycle through it.
func TestRowLockWriterNotedOnlyWhileHeld(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ", "SELECT count(*) FROM rlf")
	mustRun(t, b, "INSERT INTO rlf VALUES (9, 9)")
	wantSQLErr(t, a, "INSERT INTO rlf VALUES (8, 8)", "40001", "could not serialize access due to concurrent update")
	if a.handler.rowLocks.IsWriter(&a.rowOwner) {
		t.Error("the session that failed to take the writer is noted as holding it")
	}
	mustRun(t, a, "ROLLBACK")
}

// TestRowLockSequence: a sequence has no rows to lock (the message is that of PostgreSQL 18.7).
func TestRowLockSequence(t *testing.T) {
	a, _ := rowLockPair(t)
	mustRun(t, a, "CREATE SEQUENCE rl_seq")
	for _, q := range []string{"SELECT * FROM rl_seq FOR UPDATE", "SELECT last_value FROM rl_seq FOR SHARE", "SELECT * FROM rlr, rl_seq FOR NO KEY UPDATE OF rl_seq"} {
		wantSQLErr(t, a, q, "42809", `cannot lock rows in sequence "rl_seq"`)
	}
}
