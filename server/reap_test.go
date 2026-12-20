package server

import (
	"os"
	"path/filepath"
	"testing"
)

var sink []byte

// A reap returns memory to the system only after activity: closed
// connections, or more than 1 MiB allocated since the previous reap.
func TestFreeAfterActivity(t *testing.T) {
	freed := 0
	reap := freeAfterActivity(func() { freed++ }, func() {})
	reap(0)
	freed = 0 // the first reap counts what the process did before it
	reap(0)
	if freed != 0 {
		t.Fatalf("idle reap freed %d times, want 0", freed)
	}
	sink = make([]byte, 2<<20)
	reap(0)
	if freed != 1 {
		t.Fatalf("reap after 2 MiB of allocation freed %d times, want 1", freed)
	}
	reap(0)
	if freed != 1 {
		t.Fatalf("idle reap freed again: %d", freed)
	}
	reap(1)
	if freed != 2 {
		t.Fatalf("reap that closed a connection freed %d times in all, want 2", freed)
	}
}

// A reap trims the caches only when it is quiet: nothing allocated above 1 MiB since the previous
// reap. A busy reap leaves them, so a server under load keeps its plans.
func TestTrimOnQuietReap(t *testing.T) {
	trimmed := 0
	reap := freeAfterActivity(func() {}, func() { trimmed++ })
	reap(0) // the first reap counts what the process did before it
	trimmed = 0
	reap(0)
	if trimmed != 1 {
		t.Fatalf("quiet reap trimmed %d times, want 1", trimmed)
	}
	sink = make([]byte, 2<<20)
	reap(0)
	if trimmed != 1 {
		t.Fatalf("reap after 2 MiB of allocation trimmed: %d times in all, want 1", trimmed)
	}
	reap(0)
	if trimmed != 2 {
		t.Fatalf("quiet reap after a busy one trimmed %d times in all, want 2", trimmed)
	}
}

func TestWALDue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	due := walDue(path)
	if due() {
		t.Error("due with no WAL file")
	}
	if err := os.WriteFile(path+"-wal", make([]byte, walLimit), 0o644); err != nil {
		t.Fatal(err)
	}
	if due() {
		t.Error("due at the limit")
	}
	if err := os.WriteFile(path+"-wal", make([]byte, walLimit+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if !due() {
		t.Error("not due above the limit")
	}
}
