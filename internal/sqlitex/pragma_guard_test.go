package sqlitex

import (
	"context"
	"testing"
)

// PRAGMA ignore_check_constraints and writable_schema stay on until the transaction that turned them on ends,
// whatever way it ends: the writer is shared by every session, so a path that leaves them on turns checks off for
// all of them.
func TestCheckOffPragmasEndWithTransaction(t *testing.T) {
	for _, end := range []string{"COMMIT", "ROLLBACK"} {
		for _, pragma := range []string{"ignore_check_constraints", "writable_schema"} {
			t.Run(pragma+" "+end, func(t *testing.T) {
				f := open(t)
				w := f.db.Writer()
				exec(t, w, "BEGIN IMMEDIATE")
				exec(t, w, "PRAGMA "+pragma+" = ON")
				exec(t, w, "SELECT 1")
				if got := scalar(t, w, "PRAGMA "+pragma); got != "1" {
					t.Fatalf("%s = %s inside the transaction, want 1", pragma, got)
				}
				exec(t, w, end)
				if got := scalar(t, w, "PRAGMA "+pragma); got != "0" {
					t.Errorf("%s = %s after %s, want 0", pragma, got, end)
				}
			})
		}
	}
}

// A transaction that SQLite rolls back itself, as it does for an interrupted write, ends the same way.
func TestCheckOffPragmaEndsWithInterruptedWrite(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE cop(a INTEGER)")
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "PRAGMA ignore_check_constraints = ON")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.Exec(ctx, "INSERT INTO cop VALUES (1)"); err == nil {
		t.Fatal("the cancelled INSERT succeeded")
	}
	exec(t, w, "ROLLBACK")
	if got := scalar(t, w, "PRAGMA ignore_check_constraints"); got != "0" {
		t.Errorf("ignore_check_constraints = %s, want 0", got)
	}
}
