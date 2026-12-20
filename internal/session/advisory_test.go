package session

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// ordered records the order in which a statement sends notices, rows and its tag.
type ordered struct {
	capture
	events []string
}

func (o *ordered) RowDescription(cols []wire.Column) {
	o.capture.RowDescription(cols)
	o.events = append(o.events, "description")
}

func (o *ordered) DataRow(values [][]byte) error {
	o.events = append(o.events, "row")
	return o.capture.DataRow(values)
}

func (o *ordered) Complete(tag string) {
	o.events = append(o.events, "complete")
	o.capture.Complete(tag)
}

func (o *ordered) Notice(e *pgerr.Error) {
	o.events = append(o.events, "notice")
	o.capture.Notice(e)
}

// TestFunctionNotices: a warning that a function raises while the statement runs goes to the client before the rows
// and the tag, whether the function is a lock function with its own warning or pg_input_is_valid, whose type name
// is parsed when it runs.
func TestFunctionNotices(t *testing.T) {
	s := open(t, nil)
	for _, tc := range []struct{ sql, want string }{
		{`SELECT pg_advisory_unlock(7)`, "you don't own a lock of type ExclusiveLock"},
		{`SELECT pg_advisory_unlock_shared(1, 2)`, "you don't own a lock of type ShareLock"},
		{`SELECT pg_input_is_valid('12:00', 'time(7)')`, "TIME(7) precision reduced to maximum allowed, 6"},
	} {
		o := &ordered{}
		if err := s.Simple(context.Background(), tc.sql, o); err != nil {
			t.Fatalf("%s: %v", tc.sql, err)
		}
		if len(o.notices) != 1 || o.notices[0].Severity != "WARNING" || o.notices[0].Message != tc.want {
			t.Errorf("%s: notices %v, want the WARNING %q", tc.sql, o.notices, tc.want)
		}
		var rows, notice = -1, -1
		for i, e := range o.events {
			switch e {
			case "notice":
				notice = i
			case "row":
				rows = i
			}
		}
		if notice < 0 || rows < 0 || notice > rows || o.events[len(o.events)-1] != "complete" {
			t.Errorf("%s: events %v, want the notice before the row and the tag", tc.sql, o.events)
		}
	}
	// client_min_messages keeps its say.
	mustRun(t, s, `SET client_min_messages = error`)
	if c := mustRun(t, s, `SELECT pg_advisory_unlock(7)`); len(c.notices) != 0 {
		t.Errorf("a warning reached a client that asked for errors only: %v", c.notices)
	}
}

// TestAdvisoryXactLocksEnd: the transaction level locks end with the transaction, with the savepoint that rolls
// back, and with an error; the session level locks last. A second owner in the table of the handler stands for
// another session.
func TestAdvisoryXactLocksEnd(t *testing.T) {
	s := open(t, nil)
	var other advlock.Owner
	free := func(n int64) bool {
		t.Helper()
		got, err := s.handler.locks.Acquire(&other, advlock.Int8Key("postgres", n), advlock.Exclusive, advlock.Session, advlock.Wait{})
		if err != nil {
			t.Fatal(err)
		}
		if got {
			s.handler.locks.ReleaseAll(&other, advlock.Session)
		}
		return got
	}
	for _, tc := range []struct {
		name string
		sql  []string
		free map[int64]bool
	}{
		{"commit", []string{`BEGIN`, `SELECT pg_advisory_xact_lock(1)`, `COMMIT`}, map[int64]bool{1: true}},
		{"rollback", []string{`BEGIN`, `SELECT pg_advisory_xact_lock(1)`, `ROLLBACK`}, map[int64]bool{1: true}},
		{"open", []string{`BEGIN`, `SELECT pg_advisory_xact_lock(1)`}, map[int64]bool{1: false}},
		{"savepoint rolled back", []string{`ROLLBACK`, `BEGIN`, `SELECT pg_advisory_xact_lock(1)`, `SAVEPOINT a`, `SELECT pg_advisory_xact_lock(2)`, `ROLLBACK TO a`},
			map[int64]bool{1: false, 2: true}},
		{"savepoint released", []string{`SAVEPOINT b`, `SELECT pg_advisory_xact_lock(3)`, `RELEASE b`}, map[int64]bool{1: false, 2: true, 3: false}},
		{"error in a savepoint", []string{`SAVEPOINT c`, `SELECT pg_advisory_xact_lock(4)`, `SELECT 1/0`}, map[int64]bool{3: false, 4: true}},
		{"after the error", []string{`ROLLBACK TO c`, `COMMIT`}, map[int64]bool{1: true, 3: true, 4: true}},
		{"error", []string{`BEGIN`, `SELECT pg_advisory_xact_lock(5)`, `SELECT 1/0`}, map[int64]bool{5: true}},
		{"session", []string{`ROLLBACK`, `SELECT pg_advisory_lock(6)`, `SELECT pg_advisory_xact_lock(7)`}, map[int64]bool{6: false, 7: true}},
		{"unlock all", []string{`SELECT pg_advisory_unlock_all()`}, map[int64]bool{6: true}},
	} {
		for _, sql := range tc.sql {
			if _, err := run(s, sql); err != nil && sql != `SELECT 1/0` {
				t.Fatalf("%s: %s: %v", tc.name, sql, err)
			}
		}
		for n, want := range tc.free {
			if got := free(n); got != want {
				t.Errorf("%s: lock %d is free for another session = %v, want %v", tc.name, n, got, want)
			}
		}
	}
}
