package server

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLockIsExclusive(t *testing.T) {
	db := filepath.Join(t.TempDir(), "pqlite.db")
	l, err := Lock(db)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Lock(db)
	if err == nil || !strings.Contains(err.Error(), db+".lock") || !strings.Contains(err.Error(), db) {
		t.Fatalf("second lock: %v, want an error naming the database and the lock file", err)
	}
	l.Close()
	l2, err := Lock(db)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	l2.Close()
}

func TestMemoryShares(t *testing.T) {
	goLimit, hard, soft := MemoryShares(128 << 20)
	if goLimit != 56<<20 || hard != 48<<20 || soft != 40<<20 {
		t.Errorf("shares of 128 MB = %d, %d, %d; want 56, 48 and 40 MB", goLimit, hard, soft)
	}
	goLimit, hard, soft = MemoryShares(256 << 20)
	if goLimit != 112<<20 || hard != 96<<20 || soft != 80<<20 {
		t.Errorf("shares of 256 MB = %d, %d, %d; want 112, 96 and 80 MB", goLimit, hard, soft)
	}
}
