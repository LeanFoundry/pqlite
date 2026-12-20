package server

import (
	"context"
	"sync"
	"testing"
)

// BeforeRead runs before a statement reads from a snapshot of its own, with the session's settings, placeholders
// included; its error is the statement's. A REPEATABLE READ transaction calls it once, for the snapshot that it keeps.
func TestBeforeRead(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	_, c := serve(t, Config{BeforeRead: func(_ context.Context, setting func(string) string) error {
		v := setting("sqlraft.read_consistency")
		mu.Lock()
		seen = append(seen, v)
		mu.Unlock()
		if v == "fail" {
			return Errorf("40001", "too stale")
		}
		return nil
	}})
	calls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := seen
		seen = nil
		return got
	}
	query(t, c, "CREATE TABLE t (a int); INSERT INTO t VALUES (1)")
	calls()

	query(t, c, "SET sqlraft.read_consistency = 'x'")
	calls()
	if got := query(t, c, "SELECT a FROM t"); got != "1" {
		t.Fatalf("SELECT: %s", got)
	}
	if got := calls(); len(got) != 1 || got[0] != "x" {
		t.Fatalf("calls of a SELECT: %q, want [x]", got)
	}

	query(t, c, "SET sqlraft.read_consistency = 'fail'")
	if err := c.Exec(context.Background(), "SELECT a FROM t").Close(); !isCode(err, "40001") {
		t.Fatalf("SELECT when the hook fails: %v, want 40001", err)
	}
	query(t, c, "RESET sqlraft.read_consistency")
	calls()

	query(t, c, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	query(t, c, "SELECT a FROM t")
	query(t, c, "SELECT count(*) FROM t")
	query(t, c, "COMMIT")
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls of a REPEATABLE READ transaction with two reads: %q, want one", got)
	}
}
