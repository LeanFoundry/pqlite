package advlock

import (
	"errors"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

var try = Wait{}

func mustAcquire(t *testing.T, tb *Table, o *Owner, k Key, m Mode, lv Level, want bool) {
	t.Helper()
	got, err := tb.Acquire(o, k, m, lv, try)
	if err != nil || got != want {
		t.Fatalf("Acquire(%v, %v) = %v, %v; want %v", k, m, got, err, want)
	}
}

func TestKeys(t *testing.T) {
	// A bigint and a pair of integers with the same bits are different locks.
	if Int8Key("d", 8589934594) == Int4Key("d", 2, 2) || Int8Key("d", 8589934594) == Int8Key("e", 8589934594) {
		t.Error("keys of different forms or databases are equal")
	}
	if k := Int8Key("d", -1); k.A != 0xffffffff || k.B != 0xffffffff {
		t.Errorf("Int8Key(-1) = %+v", k)
	}
}

func TestConflicts(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Int8Key("d", 1)
	mustAcquire(t, &tb, a, k, Exclusive, Session, true)
	mustAcquire(t, &tb, a, k, Exclusive, Session, true) // re-entrant
	mustAcquire(t, &tb, a, k, Share, Xact, true)        // an owner does not conflict with itself
	mustAcquire(t, &tb, b, k, Share, Session, false)
	mustAcquire(t, &tb, b, k, Exclusive, Session, false)
	if !tb.Release(a, k, Exclusive, Session) || !tb.Release(a, k, Exclusive, Session) || tb.Release(a, k, Exclusive, Session) {
		t.Error("an exclusive lock taken twice was not released exactly twice")
	}
	mustAcquire(t, &tb, b, k, Share, Session, true) // a holds only a share now
	mustAcquire(t, &tb, b, k, Exclusive, Session, false)
	if tb.Release(a, k, Share, Session) {
		t.Error("a session release took the transaction level lock")
	}
	if !tb.Release(a, k, Share, Xact) {
		t.Error("the transaction level lock was not there")
	}
	mustAcquire(t, &tb, b, k, Exclusive, Session, true)
	tb.ReleaseAll(b, Session)
	if len(tb.locks) != 0 {
		t.Errorf("the table keeps %d locks nobody holds", len(tb.locks))
	}
}

func TestWait(t *testing.T) {
	var tb Table
	a, b, c := &Owner{}, &Owner{}, &Owner{}
	k := Int4Key("d", 1, 2)
	mustAcquire(t, &tb, a, k, Share, Session, true)
	done := make(chan error, 1)
	go func() {
		_, err := tb.Acquire(b, k, Exclusive, Session, Wait{Block: true})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	// A share does not pass the exclusive request that waits.
	mustAcquire(t, &tb, c, k, Share, Session, false)
	select {
	case err := <-done:
		t.Fatalf("the exclusive request did not wait: %v", err)
	default:
	}
	tb.ReleaseAll(a, Session)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, &tb, c, k, Share, Session, false)
}

func TestCancelAndDeadline(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Int8Key("d", 1)
	mustAcquire(t, &tb, a, k, Exclusive, Session, true)
	stop := errors.New("cancelled")
	if got, err := tb.Acquire(b, k, Share, Session, Wait{Block: true, Cancel: func() error { return stop }}); got || err != stop {
		t.Errorf("cancel: %v, %v", got, err)
	}
	got, err := tb.Acquire(b, k, Share, Session, Wait{Block: true, Deadline: time.Now().Add(30 * time.Millisecond)})
	if got || err == nil || err.Error() != "canceling statement due to lock timeout" {
		t.Errorf("deadline: %v, %v", got, err)
	}
	if len(tb.locks[k].queue) != 0 {
		t.Error("a request that gave up stays in the queue")
	}
	tb.ReleaseAll(a, Session)
	mustAcquire(t, &tb, b, k, Exclusive, Session, true)
}

// queued starts a blocking request and returns when it is in the queue of k; the channel gets its result.
func queued(t *testing.T, tb *Table, o *Owner, k Key, m Mode) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := tb.Acquire(o, k, m, Session, Wait{Block: true})
		done <- err
	}()
	for range 200 {
		tb.mu.Lock()
		n := len(tb.locks[k].queue)
		tb.mu.Unlock()
		if n > 0 {
			return done
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the request did not queue")
	return nil
}

// A request of an owner that holds a lock goes before the waiters that wait for that lock (JoinWaitQueue).
func TestOwnerGoesBeforeItsWaiters(t *testing.T) {
	var tb Table
	a, b, c := &Owner{}, &Owner{}, &Owner{}
	k := Int8Key("d", 5)

	// A holds a share, B waits for an exclusive lock: A's exclusive request is granted at once, in PostgreSQL.
	mustAcquire(t, &tb, a, k, Share, Session, true)
	bDone := queued(t, &tb, b, k, Exclusive)
	mustAcquire(t, &tb, a, k, Exclusive, Session, true)
	tb.ReleaseAll(a, Session)
	if err := <-bDone; err != nil {
		t.Fatal(err)
	}
	tb.ReleaseAll(b, Session)

	// A holds an exclusive lock, B waits for a share: A's share request is granted at once.
	mustAcquire(t, &tb, a, k, Exclusive, Session, true)
	bDone = queued(t, &tb, b, k, Share)
	mustAcquire(t, &tb, a, k, Share, Session, true)
	tb.ReleaseAll(a, Session)
	if err := <-bDone; err != nil {
		t.Fatal(err)
	}
	tb.ReleaseAll(b, Session)

	// With another share held, A's exclusive request cannot be granted, but it waits before B and has the lock first.
	mustAcquire(t, &tb, a, k, Share, Session, true)
	mustAcquire(t, &tb, c, k, Share, Session, true)
	bDone = queued(t, &tb, b, k, Exclusive)
	aDone := make(chan error, 1)
	go func() {
		_, err := tb.Acquire(a, k, Exclusive, Session, Wait{Block: true})
		aDone <- err
	}()
	for range 200 {
		tb.mu.Lock()
		n := len(tb.locks[k].queue)
		tb.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	tb.mu.Lock()
	q := tb.locks[k].queue
	inOrder := len(q) == 2 && q[0].o == a && q[1].o == b
	tb.mu.Unlock()
	if !inOrder {
		t.Fatal("the queue is not A, B")
	}
	tb.ReleaseAll(c, Session)
	if err := <-aDone; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-bDone:
		t.Fatalf("B has the lock while A holds it: %v", err)
	default:
	}
	tb.ReleaseAll(a, Session)
	if err := <-bDone; err != nil {
		t.Fatal(err)
	}
}

// Two owners that hold a share and want the exclusive lock wait for each other: the second is a deadlock.
func TestDeadlockOfTwo(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Int8Key("d", 5)
	mustAcquire(t, &tb, a, k, Share, Session, true)
	mustAcquire(t, &tb, b, k, Share, Session, true)
	aDone := queued(t, &tb, a, k, Exclusive)
	mustAcquire(t, &tb, b, k, Exclusive, Session, false) // pg_try_advisory_lock: false, no error
	got, err := tb.Acquire(b, k, Exclusive, Session, Wait{Block: true})
	if pe, ok := err.(*pgerr.Error); got || !ok || pe.Code != pgerr.TRDeadlockDetected {
		t.Fatalf("Acquire = %v, %v; want 40P01", got, err)
	}
	tb.ReleaseAll(b, Session)
	if err := <-aDone; err != nil {
		t.Fatal(err)
	}
}
