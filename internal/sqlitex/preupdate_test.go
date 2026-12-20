package sqlitex

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// The pre-update hook is how the session sees the rows that a statement changes, to wait for a row that another
// session has locked. It must see UPDATE and DELETE (also DELETE without WHERE, which SQLite would otherwise do
// as a truncate), name the table, and cost nothing once it is set to nil.
func TestPreUpdateHook(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t (id INTEGER PRIMARY KEY, v INT)")
	exec(t, w, "INSERT INTO t VALUES (1, 10), (2, 20), (3, 30)")

	var got []string
	w.SetPreUpdateHook(func(op int32, db, table string, oldRow int64) {
		got = append(got, fmt.Sprintf("%d %s.%s %d", op, db, table, oldRow))
	})
	exec(t, w, "UPDATE t SET v = v + 1 WHERE id = 2")
	exec(t, w, "INSERT INTO t VALUES (4, 40)")
	exec(t, w, "DELETE FROM t WHERE id = 1")
	exec(t, w, "DELETE FROM t") // no WHERE: the truncate optimisation must not skip the hook
	want := []string{
		"23 main.t 2", // SQLITE_UPDATE
		"18 main.t 4", // SQLITE_INSERT
		"9 main.t 1",  // SQLITE_DELETE
		"9 main.t 2",
		"9 main.t 3",
		"9 main.t 4",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hook saw %v, want %v", got, want)
	}

	exec(t, w, "INSERT INTO t VALUES (5, 50)")
	w.SetPreUpdateHook(nil)
	got = nil
	exec(t, w, "UPDATE t SET v = 0")
	exec(t, w, "DELETE FROM t")
	if len(got) != 0 {
		t.Errorf("hook saw %v after it was set to nil", got)
	}
	if w.PreUpdateHookSet() {
		t.Error("PreUpdateHookSet after nil")
	}

	// A reopened connection has no hook.
	w.SetPreUpdateHook(func(int32, string, string, int64) { got = append(got, "again") })
	if !w.PreUpdateHookSet() {
		t.Error("PreUpdateHookSet false after set")
	}
	if err := w.Reopen(); err != nil {
		t.Fatal(err)
	}
	if w.PreUpdateHookSet() {
		t.Error("PreUpdateHookSet after Reopen")
	}
	exec(t, w, "INSERT INTO t VALUES (6, 60)")
	exec(t, w, "DELETE FROM t")
	if len(got) != 0 {
		t.Errorf("hook of the old connection fired: %v", got)
	}
}

// FailStatement from the hook ends the statement with the caller's error, and SQLite rolls the transaction back, as it does
// for any interrupted write.
func TestFailStatementFromHook(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t (id INTEGER PRIMARY KEY, v INT)")
	exec(t, w, "INSERT INTO t VALUES (1, 10), (2, 20)")
	exec(t, w, "BEGIN IMMEDIATE")
	boom := errors.New("boom")
	w.SetPreUpdateHook(func(op int32, db, table string, oldRow int64) {
		if oldRow == 2 {
			w.FailStatement(boom)
		}
	})
	if _, err := w.Exec(context.Background(), "UPDATE t SET v = 0"); !errors.Is(err, boom) {
		t.Fatalf("error %v, want boom", err)
	}
	if w.InTransaction() {
		t.Error("the transaction is still open")
	}
	w.SetPreUpdateHook(nil)
	if got := scalar(t, w, "SELECT sum(v) FROM t"); got != "30" {
		t.Errorf("sum %v, want the rows as they were", got)
	}
}

// A DELETE without WHERE that was prepared before the hook was set is a truncate, which never calls it: setting the hook
// drops the statements that the connection has cached.
func TestPreUpdateHookAfterCachedDelete(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t (id INTEGER PRIMARY KEY, v INT)")
	exec(t, w, "INSERT INTO t VALUES (1, 10), (2, 20)")
	exec(t, w, "DELETE FROM t") // cached as a truncate
	exec(t, w, "INSERT INTO t VALUES (1, 10), (2, 20)")
	n := 0
	w.SetPreUpdateHook(func(int32, string, string, int64) { n++ })
	exec(t, w, "DELETE FROM t")
	if n != 2 {
		t.Errorf("the hook saw %d rows of the DELETE, want 2", n)
	}
	w.SetPreUpdateHook(nil)
	exec(t, w, "INSERT INTO t VALUES (1, 10)")
	exec(t, w, "DELETE FROM t")
	if n != 2 {
		t.Errorf("the hook saw a row after it was removed: %d", n)
	}
}

// Removing the hook keeps the cached statements: one that was prepared with the hook set is right without it, and a session
// that takes the writer for each transaction would otherwise prepare its statements again at each commit.
func TestPreUpdateHookOffKeepsStatements(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t (id INTEGER PRIMARY KEY, v INT)")
	w.SetPreUpdateHook(func(int32, string, string, int64) {})
	exec(t, w, "INSERT INTO t VALUES (1, 10)")
	if len(w.stmts) == 0 {
		t.Fatal("the statement was not cached")
	}
	w.SetPreUpdateHook(nil)
	if len(w.stmts) == 0 {
		t.Error("removing the hook dropped the cached statements")
	}
}
