package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rowlock"
)

// TestRowLocksEnd: the row locks of a session end with its transaction, with the savepoint that rolls back (an
// upgrade goes back to the mode it had), with an error, and with the session. A second owner in the table of the
// handler stands for another session; the locks are seeded as the register mode of a locking SELECT leaves them.
func TestRowLocksEnd(t *testing.T) {
	s := open(t, nil)
	tb := &s.handler.rowLocks
	var other rowlock.Owner
	key := func(n int64) rowlock.Key { return rowlock.Key{Table: "t1", Row: n} }
	// held says that another session cannot take row n for UPDATE.
	held := func(n int64) bool { return tb.Conflicts(&other, key(n), rowlock.Update) }
	lock := func(n int64, m rowlock.Mode) {
		t.Helper()
		if ok, err := tb.Acquire(&s.rowOwner, key(n), m, rowlock.Wait{Policy: rowlock.Skip}); !ok || err != nil {
			t.Fatalf("Acquire(%d): %v, %v", n, ok, err)
		}
	}
	for _, tc := range []struct {
		name string
		do   func()
		held map[int64]bool
	}{
		{"commit", func() { mustRun(t, s, `BEGIN`); lock(1, rowlock.Update); mustRun(t, s, `COMMIT`) }, map[int64]bool{1: false}},
		{"rollback", func() { mustRun(t, s, `BEGIN`); lock(1, rowlock.Update); mustRun(t, s, `ROLLBACK`) }, map[int64]bool{1: false}},
		{"open", func() { mustRun(t, s, `BEGIN`); lock(1, rowlock.Update) }, map[int64]bool{1: true}},
		{"savepoint rolled back", func() {
			mustRun(t, s, `SAVEPOINT a`)
			lock(2, rowlock.Update)
			mustRun(t, s, `ROLLBACK TO a`)
		}, map[int64]bool{1: true, 2: false}},
		{"savepoint released", func() {
			mustRun(t, s, `SAVEPOINT b`)
			lock(3, rowlock.Update)
			mustRun(t, s, `RELEASE b`)
		}, map[int64]bool{1: true, 2: false, 3: true}},
		{"error in a savepoint", func() {
			mustRun(t, s, `SAVEPOINT c`)
			lock(4, rowlock.Update)
			if _, err := run(s, `SELECT 1/0`); err == nil {
				t.Fatal("no error")
			}
		}, map[int64]bool{3: true, 4: false}},
		{"after the error", func() { mustRun(t, s, `ROLLBACK TO c`); mustRun(t, s, `COMMIT`) }, map[int64]bool{1: false, 3: false, 4: false}},
		{"error", func() {
			mustRun(t, s, `BEGIN`)
			lock(5, rowlock.Update)
			if _, err := run(s, `SELECT 1/0`); err == nil {
				t.Fatal("no error")
			}
		}, map[int64]bool{5: false}},
		{"close", func() { mustRun(t, s, `ROLLBACK`); lock(6, rowlock.Update); s.Close() }, map[int64]bool{6: false}},
	} {
		tc.do()
		for n, want := range tc.held {
			if got := held(n); got != want {
				t.Errorf("%s: row %d held = %v, want %v", tc.name, n, got, want)
			}
		}
	}
	if tb.OthersHold(&other) {
		t.Error("locks left after Close")
	}
}

// An upgrade inside a savepoint goes back with it.
func TestRowLockUpgradeRolledBack(t *testing.T) {
	s := open(t, nil)
	tb := &s.handler.rowLocks
	var other rowlock.Owner
	k := rowlock.Key{Table: "t1", Row: 1}
	skip := rowlock.Wait{Policy: rowlock.Skip}
	mustRun(t, s, `BEGIN`)
	tb.Acquire(&s.rowOwner, k, rowlock.KeyShare, skip)
	mustRun(t, s, `SAVEPOINT a`)
	tb.Acquire(&s.rowOwner, k, rowlock.Update, skip)
	if !tb.Conflicts(&other, k, rowlock.KeyShare) {
		t.Fatal("the upgrade does not conflict with KEY SHARE")
	}
	mustRun(t, s, `ROLLBACK TO a`)
	if tb.Conflicts(&other, k, rowlock.KeyShare) || !tb.Conflicts(&other, k, rowlock.Update) {
		t.Error("ROLLBACK TO did not put FOR KEY SHARE back")
	}
}
