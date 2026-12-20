package conc

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// queryStr runs a query that returns one text value.
func queryStr(t *testing.T, c *pgconn.PgConn, sql string) string {
	t.Helper()
	results, err := c.Exec(ctxFor(t, 15*time.Second), sql).ReadAll()
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("%s: want one value", sql)
	}
	return string(results[0].Rows[0][0])
}

// wantTry fails unless the advisory lock function sql, one that returns a boolean, returns want.
func wantTry(t *testing.T, c *pgconn.PgConn, sql, want string) {
	t.Helper()
	if got := queryStr(t, c, sql); got != want {
		t.Errorf("%s = %s, want %s", sql, got, want)
	}
}

// blocked runs sql on c in the background and reports when it ends, with its error.
func blocked(t *testing.T, c *pgconn.PgConn, sql string) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- harness.Exec(ctxFor(t, 30*time.Second), c, sql) }()
	return done
}

// stillWaiting fails if a blocked statement has ended after 300 ms.
func stillWaiting(t *testing.T, done <-chan error, what string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("%s did not wait: %v", what, err)
	case <-time.After(300 * time.Millisecond):
	}
}

func waitEnd(t *testing.T, done <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s still waiting after 10 s", what)
		return nil
	}
}

func TestAdvisoryLockBlocks(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "SELECT pg_advisory_lock(1)")
	wantTry(t, b, "SELECT pg_try_advisory_lock(1)", "f")
	done := blocked(t, b, "SELECT pg_advisory_lock(1)")
	stillWaiting(t, done, "pg_advisory_lock")
	// A session's own lock never blocks it, and counts: the lock is held until it is released twice.
	exec(t, a, "SELECT pg_advisory_lock(1)")
	wantTry(t, a, "SELECT pg_advisory_unlock(1)", "t")
	stillWaiting(t, done, "pg_advisory_lock after one of two unlocks")
	wantTry(t, a, "SELECT pg_advisory_unlock(1)", "t")
	if err := waitEnd(t, done, "pg_advisory_lock"); err != nil {
		t.Fatal(err)
	}
	wantTry(t, a, "SELECT pg_try_advisory_lock(1)", "f")
	wantTry(t, a, "SELECT pg_advisory_unlock(1)", "f") // not a lock of a
	wantTry(t, b, "SELECT pg_advisory_unlock(1)", "t")
	wantTry(t, a, "SELECT pg_try_advisory_lock(1)", "t")
}

func TestAdvisoryLockShared(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "SELECT pg_advisory_lock_shared(2)")
	wantTry(t, b, "SELECT pg_try_advisory_lock_shared(2)", "t")
	wantTry(t, b, "SELECT pg_try_advisory_lock(2)", "f")
	wantTry(t, a, "SELECT pg_advisory_unlock_shared(2)", "t")
	wantTry(t, a, "SELECT pg_try_advisory_lock(2)", "f") // b still shares it
	done := blocked(t, a, "SELECT pg_advisory_lock(2)")
	stillWaiting(t, done, "pg_advisory_lock against a shared lock")
	wantTry(t, b, "SELECT pg_advisory_unlock_shared(2)", "t")
	if err := waitEnd(t, done, "pg_advisory_lock"); err != nil {
		t.Fatal(err)
	}
	wantTry(t, b, "SELECT pg_try_advisory_lock_shared(2)", "f")
}

func TestAdvisoryLockForms(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "SELECT pg_advisory_lock(1, 2)")
	wantTry(t, b, "SELECT pg_try_advisory_lock(1, 2)", "f")
	// The bigint with the same bits is another lock, and so is the same key in another form of the number.
	wantTry(t, b, "SELECT pg_try_advisory_lock(8589934594)", "t")
	wantTry(t, b, "SELECT pg_try_advisory_lock(2)", "t")
	wantTry(t, a, "SELECT pg_advisory_unlock_all()", "")
	wantTry(t, b, "SELECT pg_try_advisory_lock(1, 2)", "t")
}

func TestAdvisoryXactLock(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	for _, end := range []string{"COMMIT", "ROLLBACK"} {
		exec(t, a, "BEGIN")
		exec(t, a, "SELECT pg_advisory_xact_lock(3)")
		wantTry(t, a, "SELECT pg_try_advisory_xact_lock_shared(4)", "t")
		wantTry(t, b, "SELECT pg_try_advisory_lock(3)", "f")
		wantTry(t, b, "SELECT pg_try_advisory_lock_shared(4)", "t")
		wantTry(t, b, "SELECT pg_try_advisory_lock(4)", "f")
		wantTry(t, b, "SELECT pg_advisory_unlock_shared(4)", "t")
		done := blocked(t, b, "SELECT pg_advisory_lock(3)")
		stillWaiting(t, done, "pg_advisory_lock against a transaction lock")
		exec(t, a, end)
		if err := waitEnd(t, done, "pg_advisory_lock"); err != nil {
			t.Fatal(err)
		}
		wantTry(t, b, "SELECT pg_advisory_unlock(3)", "t")
	}
	// A failed transaction gives its locks up at the error.
	exec(t, a, "BEGIN")
	exec(t, a, "SELECT pg_advisory_xact_lock(5)")
	wantError(t, harness.Exec(ctxFor(t, 15*time.Second), a, "SELECT 1/0"), "22012", "division by zero")
	wantTry(t, b, "SELECT pg_try_advisory_lock(5)", "t")
	exec(t, a, "ROLLBACK")
}

func TestAdvisoryLockEndsWithSession(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "SELECT pg_advisory_lock(6)")
	wantTry(t, b, "SELECT pg_try_advisory_lock(6)", "f")
	if err := a.Close(ctxFor(t, 15*time.Second)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for queryStr(t, b, "SELECT pg_try_advisory_lock(6)") != "t" {
		if time.Now().After(deadline) {
			t.Fatal("the lock of a session that disconnected is held 10 s later")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAdvisoryLockWaitEnds(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "SELECT pg_advisory_lock(7)")

	exec(t, b, "SET lock_timeout = '500ms'")
	begin := time.Now()
	err := harness.Exec(ctxFor(t, 15*time.Second), b, "SELECT pg_advisory_lock(7)")
	wantError(t, err, "55P03", "lock timeout")
	if d := time.Since(begin); d < 450*time.Millisecond || d > 3*time.Second {
		t.Errorf("55P03 after %v, want about 500 ms", d)
	}
	exec(t, b, "SET lock_timeout = 0")

	exec(t, b, "SET statement_timeout = '500ms'")
	err = harness.Exec(ctxFor(t, 15*time.Second), b, "SELECT pg_advisory_lock(7)")
	wantError(t, err, "57014", "statement timeout")
	exec(t, b, "SET statement_timeout = 0")

	took, err := cancelAfterDelay(t, b, "SELECT pg_advisory_lock(7)")
	wantError(t, err, "57014", "user request")
	if took > 2*time.Second {
		t.Errorf("cancel took %v to end the wait", took)
	}
	// The waits that ended left nothing behind: a is still the holder, and b can take the lock once it lets go.
	wantTry(t, b, "SELECT pg_try_advisory_lock(7)", "f")
	wantTry(t, a, "SELECT pg_advisory_unlock(7)", "t")
	wantTry(t, b, "SELECT pg_try_advisory_lock(7)", "t")
}
