package conc

import (
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// A session that disconnects inside a transaction gives up the transaction's advisory locks.
func TestAdvisoryXactLockEndsWithDisconnect(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "BEGIN")
	exec(t, a, "SELECT pg_advisory_xact_lock(9)")
	wantTry(t, b, "SELECT pg_try_advisory_lock(9)", "f")
	if err := a.Close(ctxFor(t, 15*time.Second)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for queryStr(t, b, "SELECT pg_try_advisory_lock(9)") != "t" {
		if time.Now().After(deadline) {
			t.Fatal("the transaction lock of a session that disconnected is held 10 s later")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// More sessions wait for a lock than there are read slots (pqlite.pool_size is 4): the holder can still unlock, and
// another session can still read.
func TestAdvisoryWaitersLeaveReadSlots(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 8)
	holder, reader, waiters := conns[0], conns[1], conns[2:]
	exec(t, holder, "SELECT pg_advisory_lock(8)")
	done := make([]<-chan error, len(waiters))
	for i, c := range waiters {
		done[i] = blocked(t, c, "SELECT pg_advisory_lock(8)")
	}
	time.Sleep(500 * time.Millisecond)
	for i := range done {
		select {
		case err := <-done[i]:
			t.Fatalf("waiter %d did not wait: %v", i, err)
		default:
		}
	}
	begin := time.Now()
	wantTry(t, reader, "SELECT 1 = 1", "t")
	wantTry(t, holder, "SELECT pg_advisory_unlock(8)", "t")
	if d := time.Since(begin); d > 3*time.Second {
		t.Errorf("a read and the unlock took %v while %d sessions waited", d, len(waiters))
	}
	// The waiters have the lock one after the other; each lets it go in its turn.
	for finished := 0; finished < len(done); {
		for i := range done {
			if done[i] == nil {
				continue
			}
			select {
			case err := <-done[i]:
				if err != nil {
					t.Fatalf("waiter %d: %v", i, err)
				}
				wantTry(t, waiters[i], "SELECT pg_advisory_unlock(8)", "t")
				done[i] = nil
				finished++
			default:
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Every session but the holder can wait (the park limit is max_connections minus pqlite.pool_size): with 38 waiters
// the holder can still unlock and another session can still read.
func TestAdvisoryManyWaitersLeaveReadSlots(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 40)
	holder, reader, waiters := conns[0], conns[1], conns[2:]
	exec(t, holder, "SELECT pg_advisory_lock(12)")
	for _, c := range waiters {
		blocked(t, c, "SELECT pg_advisory_lock(12)")
	}
	time.Sleep(time.Second)
	begin := time.Now()
	wantTry(t, reader, "SELECT 1 = 1", "t")
	wantTry(t, holder, "SELECT pg_advisory_unlock(12)", "t")
	if d := time.Since(begin); d > 3*time.Second {
		t.Errorf("a read and the unlock took %v while %d sessions waited", d, len(waiters))
	}
}

// lock_timeout counts from the start of the wait, not of the statement.
func TestAdvisoryLockTimeoutCountsFromTheWait(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 2)
	a, b := conns[0], conns[1]
	exec(t, a, "SELECT pg_advisory_lock(10)")
	exec(t, b, "SET lock_timeout = '500ms'")
	begin := time.Now()
	err := harness.Exec(ctxFor(t, 15*time.Second), b, "SELECT pg_sleep(0.6), pg_advisory_lock(10)")
	wantError(t, err, "55P03", "lock timeout")
	if d := time.Since(begin); d < 1050*time.Millisecond {
		t.Errorf("55P03 after %v, want about 1.1 s: 0.6 s of sleep, then 0.5 s of wait", d)
	}
}

// A wait for a lock that statement_timeout ends, in a REPEATABLE READ transaction, leaves the snapshot's read slot taken
// again: the later statements of the transaction count against pqlite.pool_size (4) as before.
func TestAdvisoryWaitCancelledInRepeatableRead(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 6)
	holder, a, others := conns[0], conns[1], conns[2:]
	exec(t, holder, "SELECT pg_advisory_lock(11)")
	exec(t, a, "SET statement_timeout = '300ms'")
	exec(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	exec(t, a, "SAVEPOINT x")
	exec(t, a, "SELECT 1")
	wantError(t, harness.Exec(ctxFor(t, 15*time.Second), a, "SELECT pg_advisory_lock(11)"), "57014", "statement timeout")
	exec(t, a, "ROLLBACK TO x")
	exec(t, a, "SET statement_timeout = 0")
	// a holds one of the 4 slots, so 3 of the 4 others run at once: 2 rounds of 0.8 s. With a's slot lost, all 5 run at once.
	begin := time.Now()
	done := []<-chan error{blocked(t, a, "SELECT pg_sleep(0.8)")}
	for _, c := range others {
		done = append(done, blocked(t, c, "SELECT pg_sleep(0.8)"))
	}
	for i, d := range done {
		if err := waitEnd(t, d, "a sleep"); err != nil {
			t.Fatalf("sleep %d: %v", i, err)
		}
	}
	if d := time.Since(begin); d < 1500*time.Millisecond {
		t.Errorf("5 sleeps of 0.8 s took %v with a pool of 4, want two rounds (the slot of a lost?)", d)
	}
}
