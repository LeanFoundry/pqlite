package conc

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// rowLockSessions starts a server with two sessions and the tables rl_cs (the row that a projection handler locks, with
// its key and its position) and rl_f (what the handler's second connection writes).
func rowLockSessions(t *testing.T, settings ...string) (a, b *pgconn.PgConn) {
	t.Helper()
	srv := harness.Start(t, settings...)
	conns := srv.ConnectN(t, 2)
	a, b = conns[0], conns[1]
	exec(t, a, "CREATE TABLE rl_cs (k int PRIMARY KEY, position int)")
	exec(t, a, "INSERT INTO rl_cs VALUES (1, 10), (2, 20), (3, 30)")
	exec(t, a, "CREATE TABLE rl_f (id int PRIMARY KEY, v int)")
	return a, b
}

// TestRowLockLetsOtherTablesWrite is the sequence of Zitadel's projection handler (pg.log): one connection locks its row of
// current_states and goes on, a second connection writes other tables in a transaction and commits, and the first
// connection writes its row and commits. The second connection waited for the writer until lock_timeout before.
func TestRowLockLetsOtherTablesWrite(t *testing.T) {
	a, b := rowLockSessions(t)
	exec(t, a, "BEGIN")
	wantTry(t, a, "SELECT position FROM rl_cs WHERE k = 1 FOR NO KEY UPDATE", "10")
	exec(t, b, "SET lock_timeout = '2s'")
	begin := time.Now()
	exec(t, b, "BEGIN ISOLATION LEVEL READ COMMITTED")
	exec(t, b, "INSERT INTO rl_f VALUES (1, 1) ON CONFLICT (id) DO UPDATE SET v = 1")
	exec(t, b, "COMMIT")
	if d := time.Since(begin); d > 500*time.Millisecond {
		t.Errorf("the second connection wrote in %v while the first held a row lock", d)
	}
	exec(t, a, "INSERT INTO rl_cs VALUES (1, 11) ON CONFLICT (k) DO UPDATE SET position = excluded.position")
	exec(t, a, "COMMIT")
	wantTry(t, b, "SELECT position FROM rl_cs WHERE k = 1", "11")
}

// TestRowLockNowaitAndSkip: NOWAIT names the relation and the other rows are free; SKIP LOCKED gives each session another row.
func TestRowLockNowaitAndSkip(t *testing.T) {
	a, b := rowLockSessions(t)
	exec(t, a, "BEGIN")
	exec(t, a, "SELECT * FROM rl_cs WHERE k = 1 FOR UPDATE")
	err := harness.Exec(ctxFor(t, 15*time.Second), b, "SELECT * FROM rl_cs WHERE k = 1 FOR UPDATE NOWAIT")
	wantError(t, err, "55P03", `could not obtain lock on row in relation "rl_cs"`)
	wantTry(t, b, "SELECT position FROM rl_cs WHERE k = 2 FOR UPDATE NOWAIT", "20")
	wantTry(t, b, "SELECT k FROM rl_cs ORDER BY k LIMIT 1 FOR UPDATE SKIP LOCKED", "2")
	exec(t, a, "COMMIT")
	wantTry(t, b, "SELECT k FROM rl_cs ORDER BY k LIMIT 1 FOR UPDATE SKIP LOCKED", "1")
}

// TestRowLockMatrix: the conflicts of the strengths across two connections: FOR KEY SHARE does not stop FOR NO KEY UPDATE, FOR
// SHARE does, and two FOR SHARE share the row.
func TestRowLockMatrix(t *testing.T) {
	a, b := rowLockSessions(t)
	nowait := func(c *pgconn.PgConn, strength string) error {
		return harness.Exec(ctxFor(t, 15*time.Second), c, "SELECT * FROM rl_cs WHERE k = 1 FOR "+strength+" NOWAIT")
	}
	for _, c := range []struct {
		held, asked string
		conflict    bool
	}{
		{"KEY SHARE", "NO KEY UPDATE", false},
		{"KEY SHARE", "UPDATE", true},
		{"SHARE", "SHARE", false},
		{"SHARE", "NO KEY UPDATE", true},
		{"NO KEY UPDATE", "KEY SHARE", false},
		{"NO KEY UPDATE", "SHARE", true},
		{"UPDATE", "KEY SHARE", true},
	} {
		exec(t, a, "BEGIN")
		exec(t, a, "SELECT * FROM rl_cs WHERE k = 1 FOR "+c.held)
		exec(t, b, "BEGIN")
		err := nowait(b, c.asked)
		if c.conflict {
			wantError(t, err, "55P03", "could not obtain lock")
		} else if err != nil {
			t.Errorf("FOR %s held, FOR %s: %v", c.held, c.asked, err)
		}
		exec(t, b, "ROLLBACK")
		exec(t, a, "ROLLBACK")
	}
}

// TestRowLockWaitAndRelease: a lock read of a locked row waits for the holder's COMMIT, and a savepoint that rolls back gives
// up its locks; an UPDATE of a locked row waits too.
func TestRowLockWaitAndRelease(t *testing.T) {
	a, b := rowLockSessions(t)
	exec(t, a, "BEGIN")
	exec(t, a, "SELECT * FROM rl_cs WHERE k = 1 FOR UPDATE")
	exec(t, b, "BEGIN")
	done := blocked(t, b, "SELECT position FROM rl_cs WHERE k = 1 FOR SHARE")
	stillWaiting(t, done, "the lock read")
	exec(t, a, "COMMIT")
	if err := waitEnd(t, done, "the lock read"); err != nil {
		t.Fatal(err)
	}
	exec(t, b, "COMMIT")

	exec(t, a, "BEGIN")
	exec(t, a, "SAVEPOINT s")
	exec(t, a, "SELECT * FROM rl_cs WHERE k = 2 FOR UPDATE")
	exec(t, b, "BEGIN")
	done = blocked(t, b, "UPDATE rl_cs SET position = 21 WHERE k = 2")
	stillWaiting(t, done, "the UPDATE")
	exec(t, a, "ROLLBACK TO s")
	if err := waitEnd(t, done, "the UPDATE"); err != nil {
		t.Fatal(err)
	}
	exec(t, b, "COMMIT")
	exec(t, a, "COMMIT")
	wantTry(t, a, "SELECT position FROM rl_cs WHERE k = 2", "21")
}

// TestRowLockTimeout: a wait for a row ends with lock_timeout, 55P03, after about that long.
func TestRowLockTimeout(t *testing.T) {
	a, b := rowLockSessions(t, "lock_timeout=1s")
	exec(t, a, "BEGIN")
	exec(t, a, "SELECT * FROM rl_cs WHERE k = 1 FOR UPDATE")
	begin := time.Now()
	err := harness.Exec(ctxFor(t, 15*time.Second), b, "SELECT * FROM rl_cs WHERE k = 1 FOR UPDATE")
	wantError(t, err, "55P03", "lock timeout")
	if d := time.Since(begin); d < 900*time.Millisecond || d > 2*time.Second {
		t.Errorf("55P03 after %v, want about 1s", d)
	}
	exec(t, a, "COMMIT")
}

// TestRowLockDeadlock: a writer that waits for a row of the holder, and the holder that then needs the writer, are a deadlock: the
// holder is told, 40P01, and the waiter goes on.
func TestRowLockDeadlock(t *testing.T) {
	a, b := rowLockSessions(t)
	exec(t, a, "BEGIN")
	exec(t, a, "SELECT * FROM rl_cs WHERE k = 1 FOR UPDATE")
	exec(t, b, "BEGIN")
	exec(t, b, "INSERT INTO rl_f VALUES (1, 1)")
	done := blocked(t, b, "UPDATE rl_cs SET position = 0 WHERE k = 1")
	stillWaiting(t, done, "the UPDATE")
	err := harness.Exec(ctxFor(t, 15*time.Second), a, "INSERT INTO rl_f VALUES (2, 2)")
	wantError(t, err, "40P01", "deadlock detected")
	if err := waitEnd(t, done, "the UPDATE"); err != nil {
		t.Fatal(err)
	}
	exec(t, b, "COMMIT")
	exec(t, a, "ROLLBACK")
	wantTry(t, a, "SELECT position FROM rl_cs WHERE k = 1", "0")
}
