package sqlitex

import (
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// pqlite_rowlock(table, rowid, strength, wait) asks the connection's RowLock callback and keeps the row when it says
// true; a row it says false for is skipped, an error ends the statement as the error of any callback does.
func TestRowLockFunction(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t (id INTEGER PRIMARY KEY, v INT)")
	exec(t, w, "INSERT INTO t VALUES (1, 10), (2, 20), (3, 30)")

	// No callback: every row is kept.
	if got, err := queryAll(w, "SELECT id FROM t WHERE pqlite_rowlock('t', rowid, 4, 0)"); err != nil || fmt.Sprint(got) != "[1 2 3]" {
		t.Fatalf("no callback: %v, %v", got, err)
	}

	var calls []string
	w.RowLock = func(table string, row int64, strength, wait int64) (bool, error) {
		calls = append(calls, fmt.Sprintf("%s/%d/%d/%d", table, row, strength, wait))
		if row == 2 && wait == 1 {
			return false, nil
		}
		if row == 3 && wait == 2 {
			return false, pgerr.New(pgerr.LockNotAvailable, "could not obtain lock on row")
		}
		return true, nil
	}
	got, err := queryAll(w, "SELECT id FROM t WHERE pqlite_rowlock('t', rowid, 4, 1) ORDER BY id")
	if err != nil || fmt.Sprint(got) != "[1 3]" {
		t.Errorf("skip: %v, %v", got, err)
	}
	if fmt.Sprint(calls) != "[t/1/4/1 t/2/4/1 t/3/4/1]" {
		t.Errorf("calls %v", calls)
	}
	_, err = queryAll(w, "SELECT id FROM t WHERE pqlite_rowlock('t', rowid, 3, 2) ORDER BY id")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.LockNotAvailable || pe.Message != "could not obtain lock on row" {
		t.Errorf("error: %v", err)
	}
	// A reader has the function too, with its own callback.
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := queryAll(r, "SELECT id FROM t WHERE pqlite_rowlock('t', rowid, 4, 0)"); err != nil || fmt.Sprint(got) != "[1 2 3]" {
		t.Errorf("reader: %v, %v", got, err)
	}
}
