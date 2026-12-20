package rowlock

import (
	"errors"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

var try = Wait{Policy: Skip}

func code(err error) string {
	var pe *pgerr.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func mustAcquire(t *testing.T, tb *Table, o *Owner, k Key, m Mode, want bool) {
	t.Helper()
	got, err := tb.Acquire(o, k, m, try)
	if err != nil || got != want {
		t.Fatalf("Acquire(%v, %v) = %v, %v; want %v", k, m, got, err, want)
	}
}

func TestMatrix(t *testing.T) {
	// The conflict table of PostgreSQL, rows and columns in the order KEY SHARE, SHARE, NO KEY UPDATE, UPDATE.
	want := [4][4]bool{
		{false, false, false, true},
		{false, false, true, true},
		{false, true, true, true},
		{true, true, true, true},
	}
	k := Key{"t1", 1}
	for a := KeyShare; a <= Update; a++ {
		for b := KeyShare; b <= Update; b++ {
			var tb Table
			o1, o2 := &Owner{}, &Owner{}
			mustAcquire(t, &tb, o1, k, a, true)
			mustAcquire(t, &tb, o2, k, b, !want[a-1][b-1])
			if Conflict(a, b) != want[a-1][b-1] {
				t.Errorf("Conflict(%d, %d) = %v", a, b, !want[a-1][b-1])
			}
			if got := tb.Conflicts(o2, k, b); got != want[a-1][b-1] {
				t.Errorf("Conflicts(%d held, %d asked) = %v", a, b, got)
			}
		}
	}
}

func TestSelfAndUpgrade(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Key{"t1", 1}
	mustAcquire(t, &tb, a, k, Share, true)
	mustAcquire(t, &tb, a, k, NoKeyUpdate, true) // own locks never conflict, a stronger one upgrades
	mustAcquire(t, &tb, a, k, KeyShare, true)    // a weaker one takes nothing
	mustAcquire(t, &tb, b, k, Share, false)      // the upgrade is held
	mustAcquire(t, &tb, b, k, KeyShare, true)
	if tb.Conflicts(b, k, KeyShare) {
		t.Error("KEY SHARE conflicts with NO KEY UPDATE")
	}
	if got := tb.total.Load(); got != 2 {
		t.Errorf("total = %d, want 2 (one row of a, one of b)", got)
	}
	tb.ReleaseAll(a)
	tb.ReleaseAll(b)
	if len(tb.locks) != 0 || tb.total.Load() != 0 {
		t.Errorf("the table keeps %d locks and total %d", len(tb.locks), tb.total.Load())
	}
}

func TestReleaseToUndoesUpgrade(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k1, k2 := Key{"t1", 1}, Key{"t1", 2}
	mustAcquire(t, &tb, a, k1, Share, true)
	m := tb.Mark(a)
	mustAcquire(t, &tb, a, k1, Update, true)
	mustAcquire(t, &tb, a, k2, Update, true)
	mustAcquire(t, &tb, b, k1, KeyShare, false)
	tb.ReleaseTo(a, m)
	mustAcquire(t, &tb, b, k2, Update, true) // taken after the mark: released
	mustAcquire(t, &tb, b, k1, KeyShare, true)
	mustAcquire(t, &tb, b, k1, NoKeyUpdate, false) // k1 is back to SHARE: still a's
	tb.ReleaseTo(a, 0)
	mustAcquire(t, &tb, b, k1, NoKeyUpdate, true)
}

func TestOthersHold(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	if tb.OthersHold(a) {
		t.Error("an empty table has locks of others")
	}
	mustAcquire(t, &tb, a, Key{"t1", 1}, Update, true)
	if tb.OthersHold(a) || !tb.OthersHold(b) {
		t.Error("OthersHold counts the owner's own locks")
	}
	mustAcquire(t, &tb, b, Key{"t1", 2}, Update, true)
	if !tb.OthersHold(a) {
		t.Error("OthersHold of a misses the lock of b")
	}
	tb.ReleaseAll(b)
	if tb.OthersHold(a) {
		t.Error("OthersHold of a after b released")
	}
}

func TestNoWaitSkipBlock(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Key{"t1", 1}
	mustAcquire(t, &tb, a, k, Update, true)

	ok, err := tb.Acquire(b, k, Share, Wait{Policy: NoWait, Rel: "docs"})
	if ok || code(err) != pgerr.LockNotAvailable || err.Error() != `could not obtain lock on row in relation "docs"` {
		t.Errorf("NOWAIT = %v, %v", ok, err)
	}
	if ok, err = tb.Acquire(b, k, Share, Wait{Policy: Skip}); ok || err != nil {
		t.Errorf("SKIP LOCKED = %v, %v", ok, err)
	}
	start := time.Now()
	ok, err = tb.Acquire(b, k, Share, Wait{Deadline: start.Add(80 * time.Millisecond)})
	if ok || code(err) != pgerr.LockNotAvailable || err.Error() != "canceling statement due to lock timeout" || time.Since(start) < 80*time.Millisecond {
		t.Errorf("deadline = %v, %v after %v", ok, err, time.Since(start))
	}
	if tb.OthersHold(a) {
		t.Error("a failed request left a lock")
	}
}

func TestBlockUntilRelease(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Key{"t1", 1}
	mustAcquire(t, &tb, a, k, Update, true)
	res := make(chan error, 1)
	go func() {
		ok, err := tb.Acquire(b, k, Share, Wait{Deadline: time.Now().Add(5 * time.Second)})
		if err == nil && !ok {
			err = errors.New("not granted")
		}
		res <- err
	}()
	select {
	case err := <-res:
		t.Fatalf("returned before the release: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	tb.ReleaseAll(a)
	select {
	case err := <-res:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting after the release")
	}
	if !tb.Conflicts(a, k, Update) {
		t.Error("b does not hold the lock it waited for")
	}
}

func TestCancel(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Key{"t1", 1}
	mustAcquire(t, &tb, a, k, Update, true)
	stop := errors.New("stop")
	cancel := make(chan struct{})
	res := make(chan error, 1)
	go func() {
		_, err := tb.Acquire(b, k, Share, Wait{Cancel: func() error {
			select {
			case <-cancel:
				return stop
			default:
				return nil
			}
		}})
		res <- err
	}()
	time.Sleep(40 * time.Millisecond)
	close(cancel)
	select {
	case err := <-res:
		if err != stop {
			t.Errorf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not end the wait")
	}
	if tb.OthersHold(a) {
		t.Error("a cancelled wait took the lock")
	}
}

func TestWaitFree(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Key{"t1", 1}
	if err := tb.WaitFree(b, k, Update, Wait{}); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, &tb, a, k, Share, true)
	res := make(chan error, 1)
	go func() { res <- tb.WaitFree(b, k, NoKeyUpdate, Wait{Deadline: time.Now().Add(5 * time.Second)}) }()
	time.Sleep(40 * time.Millisecond)
	tb.ReleaseAll(a)
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	if tb.OthersHold(a) {
		t.Error("WaitFree took the lock")
	}
	mustAcquire(t, &tb, a, k, Share, true)
	err := tb.WaitFree(b, k, NoKeyUpdate, Wait{Deadline: time.Now().Add(50 * time.Millisecond)})
	if code(err) != pgerr.LockNotAvailable {
		t.Errorf("WaitFree deadline = %v", err)
	}
}

func TestDeadlock(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k1, k2 := Key{"t1", 1}, Key{"t1", 2}
	mustAcquire(t, &tb, a, k1, Update, true)
	mustAcquire(t, &tb, b, k2, Update, true)
	res := make(chan error, 1)
	go func() {
		_, err := tb.Acquire(a, k2, Update, Wait{Deadline: time.Now().Add(5 * time.Second)})
		res <- err
	}()
	time.Sleep(40 * time.Millisecond)
	ok, err := tb.Acquire(b, k1, Update, Wait{Deadline: time.Now().Add(5 * time.Second)})
	if ok || code(err) != pgerr.TRDeadlockDetected || err.Error() != "deadlock detected" {
		t.Fatalf("closing the cycle = %v, %v", ok, err)
	}
	tb.ReleaseAll(b) // the closer ends its transaction, a goes on
	if err := <-res; err != nil {
		t.Errorf("the other owner of the cycle: %v", err)
	}
}

func TestDeadlockThroughWriter(t *testing.T) {
	var tb Table
	a, b := &Owner{}, &Owner{}
	k := Key{"t1", 1}
	mustAcquire(t, &tb, b, k, Update, true)
	tb.SetWriter(a) // a holds the writer and waits for the row of b
	res := make(chan error, 1)
	go func() {
		_, err := tb.Acquire(a, k, Update, Wait{Deadline: time.Now().Add(5 * time.Second)})
		res <- err
	}()
	time.Sleep(40 * time.Millisecond)
	done, err := tb.WaitWriter(b) // b needs the writer for its next write
	if done != nil || code(err) != pgerr.TRDeadlockDetected {
		t.Fatalf("WaitWriter = %v", err)
	}
	// b gives up its transaction: a goes on.
	tb.ReleaseAll(b)
	if err := <-res; err != nil {
		t.Fatal(err)
	}

	// A writer that waits for a holder that does not wait is no deadlock, and done ends the wait.
	tb.SetWriter(b)
	done, err = tb.WaitWriter(a)
	if err != nil {
		t.Fatal(err)
	}
	done()
	tb.SetWriter(nil)
	tb.ReleaseAll(a)
	if got, err := tb.WaitWriter(a); err != nil {
		t.Fatalf("no writer: %v", err)
	} else {
		got()
	}
}
