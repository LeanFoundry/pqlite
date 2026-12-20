package conc

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func exec(t *testing.T, c *pgconn.PgConn, sql string) {
	t.Helper()
	if err := harness.Exec(ctxFor(t, 15*time.Second), c, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// twoSessions starts a server with the tables of setup and two sessions.
func twoSessions(t *testing.T, settings ...string) (a, b *pgconn.PgConn) {
	t.Helper()
	srv := harness.Start(t, settings...)
	conns := srv.ConnectN(t, 2)
	setup(t, conns[0])
	return conns[0], conns[1]
}

func TestRepeatableReadSnapshot(t *testing.T) {
	for _, tc := range []struct {
		level string
		want  int // what the second SELECT of the transaction sees
	}{
		{"REPEATABLE READ", 0},
		{"READ COMMITTED", 7},
	} {
		t.Run(tc.level, func(t *testing.T) {
			a, b := twoSessions(t)
			exec(t, a, "BEGIN ISOLATION LEVEL "+tc.level)
			if n := queryInt(t, a, "SELECT n FROM counter"); n != 0 {
				t.Fatalf("first SELECT = %d, want 0", n)
			}
			exec(t, b, "UPDATE counter SET n = 7")
			if n := queryInt(t, a, "SELECT n FROM counter"); n != tc.want {
				t.Errorf("SELECT after the commit of another session = %d, want %d", n, tc.want)
			}
			exec(t, a, "COMMIT")
			if n := queryInt(t, a, "SELECT n FROM counter"); n != 7 {
				t.Errorf("SELECT after COMMIT = %d, want 7", n)
			}
		})
	}
}

func TestStaleUpgrade40001(t *testing.T) {
	a, b := twoSessions(t)
	exec(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	queryInt(t, a, "SELECT n FROM counter")
	exec(t, b, "UPDATE counter SET n = 7")

	// The commit came after the first read of a: its write is stale.
	err := harness.Exec(ctxFor(t, 15*time.Second), a, "UPDATE counter SET n = n + 1")
	wantError(t, err, "40001", "could not serialize access")
	err = harness.Exec(ctxFor(t, 15*time.Second), a, "SELECT 1")
	wantError(t, err, "25P02", "current transaction is aborted")

	// The failed block holds no writer: b writes at once.
	exec(t, b, "UPDATE counter SET n = n + 1")
	exec(t, a, "ROLLBACK")
	if n := queryInt(t, a, "SELECT n FROM counter"); n != 8 {
		t.Errorf("counter = %d, want 8: the stale write ran", n)
	}
	exec(t, a, "UPDATE counter SET n = n + 1")
}

// crossInsert inserts rows of a cross join of four 1,024-row copies of seed,
// about 10^12, far more than a cancel after half a second leaves to run.
const crossInsert = "INSERT INTO log SELECT a.v FROM seed a, seed b, seed c, seed d"

// cancelSetup makes the table seed of 1,024 rows. The server stops any
// statement after 15 s, so a missing cancel cannot run away.
func cancelSetup(t *testing.T) (a, b *pgconn.PgConn) {
	t.Helper()
	a, b = twoSessions(t, "statement_timeout=15s")
	exec(t, a, "CREATE TABLE seed (v integer)")
	exec(t, a, "INSERT INTO seed VALUES (1)")
	for range 10 {
		exec(t, a, "INSERT INTO seed SELECT v FROM seed")
	}
	if n := queryInt(t, a, "SELECT count(*) FROM seed"); n != 1024 {
		t.Fatalf("seed has %d rows, want 1024", n)
	}
	return a, b
}

func TestCancelInsertInTransaction(t *testing.T) {
	t.Run("transaction", func(t *testing.T) {
		a, b := cancelSetup(t)
		exec(t, a, "BEGIN")
		took, err := cancelAfterDelay(t, a, crossInsert)
		wantError(t, err, "57014", "user request")
		t.Logf("the INSERT ran at least 500 ms; the cancel took %v to end it", took)
		if took > 2*time.Second {
			t.Errorf("cancel took %v to end the statement", took)
		}
		err = harness.Exec(ctxFor(t, 15*time.Second), a, "SELECT 1")
		wantError(t, err, "25P02", "current transaction is aborted")
		exec(t, a, "ROLLBACK")

		// The writer is free, and no row of the cancelled INSERT is left.
		if err := harness.Exec(ctxFor(t, 5*time.Second), b, "INSERT INTO log VALUES (1)"); err != nil {
			t.Errorf("write on another session after the cancel: %v", err)
		}
		if n := queryInt(t, a, "SELECT count(*) FROM log"); n != 1 {
			t.Errorf("log has %d rows, want 1: the cancelled INSERT left rows", n)
		}
		exec(t, a, "INSERT INTO log VALUES (2)")
	})

	// SQLite ends the transaction when it interrupts a write (decision D4), so
	// the savepoint is gone too.
	t.Run("savepoint", func(t *testing.T) {
		a, b := cancelSetup(t)
		exec(t, a, "BEGIN")
		exec(t, a, "SAVEPOINT a")
		_, err := cancelAfterDelay(t, a, crossInsert)
		wantError(t, err, "57014", "user request")
		err = harness.Exec(ctxFor(t, 15*time.Second), a, "ROLLBACK TO a")
		wantError(t, err, "25P02", "current transaction is aborted")
		exec(t, a, "ROLLBACK")

		if err := harness.Exec(ctxFor(t, 5*time.Second), b, "INSERT INTO log VALUES (1)"); err != nil {
			t.Errorf("write on another session after the cancel: %v", err)
		}
		if n := queryInt(t, a, "SELECT count(*) FROM log"); n != 1 {
			t.Errorf("log has %d rows, want 1: the cancelled INSERT left rows", n)
		}
	})
}

func TestTransactionTimeout(t *testing.T) {
	const limit = time.Second
	for _, tc := range []struct{ name, stmt string }{
		{"idle", ""},
		{"running statement", "SELECT pqlite_test_read(30000)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := harness.Start(t)
			other := srv.ConnectN(t, 1)[0]
			setup(t, other)
			c := dialRaw(t, srv.Addr(), 0)
			c.startup()
			c.query("SET transaction_timeout = 1000")
			c.query("BEGIN")
			since := time.Now()
			c.query("UPDATE counter SET n = n + 1")
			if tc.stmt != "" {
				c.send(&pgproto3.Query{String: tc.stmt})
			}
			c.expectFatal("25P04", "transaction timeout", since, limit*9/10, limit+2*time.Second)
			t.Logf("FATAL 25P04 after %v", time.Since(since))

			// The transaction was rolled back and the writer lock released.
			if err := harness.Exec(ctxFor(t, 5*time.Second), other, "UPDATE counter SET n = n + 10"); err != nil {
				t.Fatalf("write after the transaction timed out: %v", err)
			}
			if n := queryInt(t, other, "SELECT n FROM counter"); n != 10 {
				t.Errorf("counter = %d, want 10: the timed-out transaction's write must be rolled back", n)
			}
		})
	}
}
