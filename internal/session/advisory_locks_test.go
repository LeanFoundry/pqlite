package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestAdvisoryLocksEndWithTheSession: a session that closes inside a transaction gives up the locks of the transaction
// as well as its own.
func TestAdvisoryLocksEndWithTheSession(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `SELECT pg_advisory_lock(1)`)
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `SELECT pg_advisory_xact_lock(2)`)
	var other advlock.Owner
	for _, n := range []int64{1, 2} {
		got, _ := s.handler.locks.Acquire(&other, advlock.Int8Key("postgres", n), advlock.Exclusive, advlock.Session, advlock.Wait{})
		if got {
			t.Fatalf("lock %d is free before the session closed", n)
		}
	}
	s.Close()
	for _, n := range []int64{1, 2} {
		got, _ := s.handler.locks.Acquire(&other, advlock.Int8Key("postgres", n), advlock.Exclusive, advlock.Session, advlock.Wait{})
		if !got {
			t.Errorf("lock %d is held after the session closed", n)
		}
	}
}

// TestDiscardAllReleasesAdvisoryLocks: DISCARD ALL gives up the session level locks, which count once per call.
func TestDiscardAllReleasesAdvisoryLocks(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `SELECT pg_advisory_lock(1), pg_advisory_lock(1), pg_advisory_lock_shared(2)`)
	var other advlock.Owner
	if got, _ := s.handler.locks.Acquire(&other, advlock.Int8Key("postgres", 1), advlock.Exclusive, advlock.Session, advlock.Wait{}); got {
		t.Fatal("lock 1 is free before DISCARD ALL")
	}
	mustRun(t, s, `DISCARD ALL`)
	for _, n := range []int64{1, 2} {
		got, _ := s.handler.locks.Acquire(&other, advlock.Int8Key("postgres", n), advlock.Exclusive, advlock.Session, advlock.Wait{})
		if !got {
			t.Errorf("lock %d is held after DISCARD ALL", n)
		}
	}
}

// TestAdvisoryXactLockCounts: a transaction level lock taken again right after itself is one entry with a count, and
// a savepoint that rolls back gives up only the calls after it.
func TestAdvisoryXactLockCounts(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `SELECT pg_advisory_xact_lock(1), pg_advisory_xact_lock(1)`)
	mustRun(t, s, `SELECT pg_advisory_xact_lock(1)`)
	if len(s.xactLocks) != 1 || s.xactLocks[0].N != 3 {
		t.Fatalf("the entries are %+v, want one with N = 3", s.xactLocks)
	}
	mustRun(t, s, `SAVEPOINT a`)
	mustRun(t, s, `SELECT pg_advisory_xact_lock(1)`)
	mustRun(t, s, `ROLLBACK TO a`)
	if len(s.xactLocks) != 1 || s.xactLocks[0].N != 3 {
		t.Fatalf("after ROLLBACK TO the entries are %+v, want one with N = 3", s.xactLocks)
	}
	var other advlock.Owner
	k := advlock.Int8Key("postgres", 1)
	if got, _ := s.handler.locks.Acquire(&other, k, advlock.Exclusive, advlock.Session, advlock.Wait{}); got {
		t.Fatal("the lock is free while the transaction holds it three times")
	}
	mustRun(t, s, `COMMIT`)
	if got, _ := s.handler.locks.Acquire(&other, k, advlock.Exclusive, advlock.Session, advlock.Wait{}); !got {
		t.Fatal("the lock is held after COMMIT")
	}
}

// TestFailedInsertTakesItsLocksOnce: the replay that finds the error of an INSERT does not take the session level locks
// of its rows a second time, nor repeat their warnings.
func TestFailedInsertTakesItsLocksOnce(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE rp (id int PRIMARY KEY, ok bool)`)
	mustRun(t, s, `INSERT INTO rp VALUES (1, true)`)
	if _, err := run(s, `INSERT INTO rp VALUES (2, pg_try_advisory_lock(140)), (1, pg_try_advisory_lock(140))`); err == nil {
		t.Fatal("the insert of a duplicate key succeeded")
	}
	c := mustRun(t, s, `SELECT pg_advisory_unlock(140), pg_advisory_unlock(140), pg_advisory_unlock(140)`)
	if got := c.sets[0].rows[0]; got[0] != "t" || got[1] != "t" || got[2] != "f" {
		t.Errorf("unlocks %v, want t t f: the lock was taken twice, as PostgreSQL does", got)
	}
	c, err := run(s, `INSERT INTO rp VALUES (3, pg_advisory_unlock(141)), (1, pg_advisory_unlock(141))`)
	if err == nil || len(c.notices) != 2 {
		t.Errorf("a failed insert gave %d warnings and %v, want 2 and a duplicate key", len(c.notices), err)
	}
}

// TestDeferredRerunTakesItsLocksOnce: a statement that SQLite refuses for a foreign key that SET CONSTRAINTS defers
// runs again with the keys deferred. Its advisory locks count once, and its warnings reach the client once.
func TestDeferredRerunTakesItsLocksOnce(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE rr_p (id int PRIMARY KEY)`)
	mustRun(t, s, `CREATE TABLE rr_c (pid int CONSTRAINT rr_c_fk REFERENCES rr_p DEFERRABLE INITIALLY IMMEDIATE, ok bool DEFAULT pg_try_advisory_lock(9), w bool DEFAULT pg_advisory_unlock(10))`)
	runAll(t, s, `BEGIN`, `SET CONSTRAINTS rr_c_fk DEFERRED`)
	c := mustRun(t, s, `INSERT INTO rr_c (pid) VALUES (1), (2)`) // the rows wait for COMMIT: SQLite refused them, and this is the second run
	if len(c.notices) != 2 {
		t.Errorf("the insert gave %d warnings, want 2: one for each row", len(c.notices))
	}
	runAll(t, s, `INSERT INTO rr_p VALUES (1), (2)`, `COMMIT`)
	c = mustRun(t, s, `SELECT pg_advisory_unlock(9), pg_advisory_unlock(9), pg_advisory_unlock(9)`)
	if got := c.sets[0].rows[0]; got[0] != "t" || got[1] != "t" || got[2] != "f" {
		t.Errorf("unlocks %v, want t t f: each row took the lock once", got)
	}
}

// TestFunctionNoticesOfUtilityAndCopy: the warning of a function that a default calls reaches the client in ALTER TABLE
// and COPY FROM, which do not run a plan.
func TestFunctionNoticesOfUtilityAndCopy(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE ad (x int)`)
	mustRun(t, s, `INSERT INTO ad VALUES (1), (2)`)
	if c := mustRun(t, s, `ALTER TABLE ad ADD COLUMN y bool DEFAULT pg_advisory_unlock(55)`); len(c.notices) != 2 {
		t.Errorf("ALTER TABLE over 2 rows gave %d warnings, want 2", len(c.notices))
	}
	file := filepath.Join(t.TempDir(), "ad.txt")
	if err := os.WriteFile(file, []byte("3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := mustRun(t, s, `COPY ad (x) FROM '`+file+`'`); len(c.notices) != 1 {
		t.Errorf("COPY FROM of one row gave %d warnings, want 1", len(c.notices))
	}
}

// TestReplayLeavesWaitersWaiting: the replay of a failed INSERT runs the unlock of its row again, which must not give
// the lock to a session that waits for it: the session still holds it once, and the waiter ends with lock_timeout.
func TestReplayLeavesWaitersWaiting(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE rq (id int PRIMARY KEY)`)
	mustRun(t, s, `INSERT INTO rq VALUES (1)`)
	mustRun(t, s, `SELECT pg_advisory_lock(60), pg_advisory_lock(60)`)
	type result struct {
		got bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		var other advlock.Owner
		w := advlock.Wait{Block: true, Deadline: time.Now().Add(time.Second)}
		got, err := s.handler.locks.Acquire(&other, advlock.Int8Key("postgres", 60), advlock.Exclusive, advlock.Session, w)
		done <- result{got, err}
	}()
	time.Sleep(100 * time.Millisecond) // the waiter is queued
	if _, err := run(s, `INSERT INTO rq SELECT 1 WHERE pg_advisory_unlock(60)`); err == nil {
		t.Fatal("the insert of a duplicate key succeeded")
	}
	if r := <-done; r.got || r.err == nil {
		t.Errorf("the waiter got the lock (%v, %v), want lock_timeout: the session still holds it once", r.got, r.err)
	}
	c := mustRun(t, s, `SELECT pg_advisory_unlock(60), pg_advisory_unlock(60)`)
	if got := c.sets[0].rows[0]; got[0] != "t" || got[1] != "f" {
		t.Errorf("unlocks %v, want t f", got)
	}
}

// TestReplaySeesTheLocksOfItsRow: the replay of a failed statement answers each lock function as the first run did for
// that row, from the locks that the session held when the statement began, not from what the first run left.
func TestReplaySeesTheLocksOfItsRow(t *testing.T) {
	s := open(t, nil)
	// Row 5 is the first to fail its CHECK in a run that has the lock, but the duplicate of row 1 is found first when
	// the unlock of row 5 returns true.
	mustRun(t, s, `CREATE TABLE ck2 (id int PRIMARY KEY, w bool DEFAULT pg_advisory_unlock(7), CHECK (w OR id <> 5))`)
	mustRun(t, s, `INSERT INTO ck2 VALUES (1, true)`)
	mustRun(t, s, `SELECT pg_advisory_lock(7)`)
	_, err := run(s, `INSERT INTO ck2 (id) VALUES (5), (1)`)
	if pe := errOf(t, err); pe.Code != pgerr.UniqueViolation || pe.Detail != "Key (id)=(1) already exists." {
		t.Errorf("error %s %q %q, want a duplicate of key (id)=(1)", pe.Code, pe.Message, pe.Detail)
	}
	// The unlock of row 1 returns true and that of row 2 false.
	mustRun(t, s, `CREATE TABLE ck (id int, w bool DEFAULT pg_advisory_unlock(6) CHECK (w))`)
	mustRun(t, s, `SELECT pg_advisory_lock(6)`)
	_, err = run(s, `INSERT INTO ck (id) VALUES (1), (2)`)
	if pe := errOf(t, err); pe.Code != pgerr.CheckViolation || pe.Detail != "Failing row contains (2, f)." {
		t.Errorf("error %s %q %q, want the check to fail on row (2, f)", pe.Code, pe.Message, pe.Detail)
	}
	// The unlock in the WHERE returns true for the one row, and the replay must find the duplicate key.
	mustRun(t, s, `CREATE TABLE rq5 (id int PRIMARY KEY)`)
	mustRun(t, s, `INSERT INTO rq5 VALUES (1)`)
	mustRun(t, s, `SELECT pg_advisory_lock(5)`)
	_, err = run(s, `INSERT INTO rq5 SELECT 1 WHERE pg_advisory_unlock(5)`)
	if pe := errOf(t, err); pe.Code != pgerr.UniqueViolation || pe.Message != `duplicate key value violates unique constraint "rq5_pkey"` || pe.Detail != "Key (id)=(1) already exists." {
		t.Errorf("error %s %q %q, want the duplicate key of rq5_pkey", pe.Code, pe.Message, pe.Detail)
	}
}

// TestFailedCopyTakesItsLocksOnce: the row by row run that finds the error of a COPY FROM batch does not take the
// session level locks of the rows a second time, nor repeat their warnings.
func TestFailedCopyTakesItsLocksOnce(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cpl (id int PRIMARY KEY, ok bool DEFAULT pg_try_advisory_lock(150), w bool DEFAULT pg_advisory_unlock(151))`)
	mustRun(t, s, `INSERT INTO cpl (id) VALUES (1)`)
	mustRun(t, s, `SELECT pg_advisory_unlock(150)`) // the insert took 150 once
	file := filepath.Join(t.TempDir(), "cpl.txt")
	if err := os.WriteFile(file, []byte("2\n3\n1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := run(s, `COPY cpl (id) FROM '`+file+`'`)
	if err == nil {
		t.Fatal("the copy of a duplicate key succeeded")
	}
	if len(c.notices) != 3 {
		t.Errorf("a failed copy of 3 rows gave %d warnings, want 3", len(c.notices))
	}
	c = mustRun(t, s, `SELECT pg_advisory_unlock(150), pg_advisory_unlock(150), pg_advisory_unlock(150), pg_advisory_unlock(150)`)
	if got := c.sets[0].rows[0]; got[0] != "t" || got[1] != "t" || got[2] != "t" || got[3] != "f" {
		t.Errorf("unlocks %v, want t t t f: each row took the lock once", got)
	}
	// A duplicate in the first row: PostgreSQL stops there, and the warnings of the later rows are never sent.
	if err := os.WriteFile(file, []byte("1\n2\n3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = run(s, `COPY cpl (id) FROM '`+file+`'`)
	if err == nil {
		t.Fatal("the copy of a duplicate key in the first row succeeded")
	}
	if len(c.notices) != 1 {
		t.Errorf("a copy that fails at its first row gave %d warnings, want 1", len(c.notices))
	}
}
