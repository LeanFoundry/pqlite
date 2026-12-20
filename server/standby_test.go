package server

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// pg_is_in_recovery() is false unless Config.InRecovery says the server is a standby, and follows the hook as it
// changes.
func TestInRecovery(t *testing.T) {
	_, c := serve(t, Config{})
	if got := query(t, c, "SELECT pg_is_in_recovery()"); got != "f" {
		t.Fatalf("pg_is_in_recovery() without a hook = %s, want f", got)
	}
	var mu sync.Mutex
	standby := true
	_, c = serve(t, Config{InRecovery: func() bool {
		mu.Lock()
		defer mu.Unlock()
		return standby
	}})
	if got := query(t, c, "SELECT pg_is_in_recovery()"); got != "t" {
		t.Fatalf("pg_is_in_recovery() with the hook true = %s, want t", got)
	}
	mu.Lock()
	standby = false
	mu.Unlock()
	if got := query(t, c, "SELECT pg_is_in_recovery()"); got != "f" {
		t.Fatalf("pg_is_in_recovery() with the hook false = %s, want f", got)
	}
}

// pg_promote runs Config.Promote with wait and wait_seconds (true and 60 by default) and returns its answer; it
// fails with 55000 where there is no recovery or no hook, and with 22023 for a wait_seconds that is not positive.
func TestPromote(t *testing.T) {
	var mu sync.Mutex
	var calls [][2]any
	_, c := serve(t, Config{
		InRecovery: func() bool { return true },
		Promote: func(_ context.Context, wait bool, secs int) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, [2]any{wait, secs})
			return wait, nil
		},
	})
	if got := query(t, c, "SELECT pg_promote()"); got != "t" {
		t.Fatalf("pg_promote() = %s, want t", got)
	}
	if got := query(t, c, "SELECT pg_promote(false)"); got != "f" {
		t.Fatalf("pg_promote(false) = %s, want the hook's f", got)
	}
	if got := query(t, c, "SELECT pg_promote(true, 5)"); got != "t" {
		t.Fatalf("pg_promote(true, 5) = %s, want t", got)
	}
	mu.Lock()
	want := [][2]any{{true, 60}, {false, 60}, {true, 5}}
	if len(calls) != len(want) || calls[0] != want[0] || calls[1] != want[1] || calls[2] != want[2] {
		t.Fatalf("the hook got %v, want %v", calls, want)
	}
	mu.Unlock()

	err := c.Exec(context.Background(), "SELECT pg_promote(true, 0)").Close()
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "22023" || pe.Message != `"wait_seconds" must not be negative or zero` {
		t.Fatalf("pg_promote(true, 0): %v, want 22023", err)
	}

	// Not in recovery, or no hook: 55000 with the hint of PostgreSQL.
	for name, cfg := range map[string]Config{
		"no hooks":        {},
		"not in recovery": {Promote: func(context.Context, bool, int) (bool, error) { return true, nil }},
		"no Promote":      {InRecovery: func() bool { return true }},
	} {
		_, c := serve(t, cfg)
		err := c.Exec(context.Background(), "SELECT pg_promote()").Close()
		pe, ok := err.(*pgconn.PgError)
		if !ok || pe.Code != "55000" || pe.Message != "recovery is not in progress" || pe.Hint != "Recovery control functions can only be executed during recovery." {
			t.Errorf("%s: pg_promote() = %v, want 55000 recovery is not in progress", name, err)
		}
	}
}
