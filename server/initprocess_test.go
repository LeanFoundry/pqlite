package server

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const initProcessChild = "PQLITE_TEST_INITPROCESS"

// TestInitProcess: in a fresh process, a database opens after another SQLite use only if InitProcess ran first.
func TestInitProcess(t *testing.T) {
	if mode := os.Getenv(initProcessChild); mode != "" {
		if mode == "init" {
			if err := InitProcess(""); err != nil {
				t.Fatal(err)
			}
		}
		db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "other.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE t (x)"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if _, _, err := Init(filepath.Join(t.TempDir(), "data"), "postgres"); err != nil {
			t.Fatalf("PQLITE_INIT_ERROR %v", err)
		}
		return
	}
	for _, mode := range []string{"init", "none"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestInitProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), initProcessChild+"="+mode)
		out, err := cmd.CombinedOutput()
		switch {
		case mode == "init" && err != nil:
			t.Fatalf("with InitProcess: %v\n%s", err, out)
		case mode == "none" && !strings.Contains(string(out), "SQLite has started"):
			t.Fatalf("without InitProcess: want the open refused, got %v\n%s", err, out)
		}
	}
}
