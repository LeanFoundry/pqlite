package nodeutil

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A lag episode belongs to the commit index seen at its start: it ends when
// that entry is applied, whatever happened between two readings.
func TestLagTracker(t *testing.T) {
	var l LagTracker
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	steps := []struct {
		commit, applied uint64
		ms              int
		lag             uint64
		age             int64
	}{
		{10, 10, 0, 0, 0},       // current
		{11, 10, 5, 1, 0},       // one-entry transient starts an episode at 5 ms
		{11, 11, 6, 0, 0},       // applied: the episode ends
		{20, 15, 100, 5, 0},     // a new episode for index 20
		{30, 19, 900, 11, 800},  // 20 still unapplied: the episode goes on
		{30, 20, 1200, 10, 0},   // 20 applied: the old episode ends, a new one for 30 starts
		{30, 25, 2300, 5, 1100}, // 30 waits more than a second
		{30, 30, 2400, 0, 0},
	}
	for i, s := range steps {
		lag, age := l.Observe(s.commit, s.applied, at(s.ms))
		if lag != s.lag || age != s.age {
			t.Fatalf("step %d (commit %d, applied %d at %d ms): lag %d, age %d ms; want %d, %d", i, s.commit, s.applied, s.ms, lag, age, s.lag, s.age)
		}
	}
}

// A data directory keeps its node ID across opens, and a damaged file is an error, not a new ID.
func TestLoadNodeIDStable(t *testing.T) {
	dir := t.TempDir()
	id, err := LoadNodeID(dir)
	if err != nil || len(id) != 32 {
		t.Fatalf("first load: %q, %v", id, err)
	}
	for range 3 {
		if again, err := LoadNodeID(dir); err != nil || again != id {
			t.Fatalf("reload: %q, %v; want %q", again, err, id)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "node-id")); err != nil || strings.TrimSpace(string(b)) != id {
		t.Fatalf("node-id file: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node-id.tmp")); err == nil {
		t.Error("the temporary node-id file is left behind")
	}
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, "node-id"), []byte("short\n"), 0o600)
	if _, err := LoadNodeID(bad); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("a damaged node-id file: %v, want corrupt", err)
	}
}

func TestShortIDAndSQLiteDSN(t *testing.T) {
	if got := ShortID("0123456789"); got != "01234567" {
		t.Errorf("ShortID = %q", got)
	}
	if got := ShortID("abc"); got != "abc" {
		t.Errorf("ShortID of a short ID = %q", got)
	}
	if got := SQLiteDSN("/a b/c#d.db", "mode=ro", "_pragma=busy_timeout(5000)"); got != "file:/a%20b/c%23d.db?mode=ro&_pragma=busy_timeout(5000)" {
		t.Errorf("SQLiteDSN = %q", got)
	}
	if a, b := RandHex(8), RandHex(8); len(a) != 16 || a == b {
		t.Errorf("RandHex: %q, %q", a, b)
	}
}

// A database without a file cannot be copied: the copy would be empty.
func TestCopySQLiteInMemory(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := CopySQLite(context.Background(), db, dst); err == nil {
		t.Fatal("copying a database without a file succeeded")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("the failed copy left %s: %v", dst, err)
	}
}
