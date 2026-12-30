package backups

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
)

func TestFileBackupState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := FileBackupState(filepath.Join(dir, "state.json"))
	if _, err := st.Load(ctx); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load of a missing file = %v, want fs.ErrNotExist", err)
	}
	for _, want := range []string{`{"version":1}`, `{"version":1,"jobs":[]}`} {
		if err := st.Save(ctx, []byte(want)); err != nil {
			t.Fatal(err)
		}
		if got, err := st.Load(ctx); err != nil || string(got) != want {
			t.Fatalf("Load = %q, %v, want %q", got, err, want)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("directory holds %v, %v, want only state.json", entries, err)
	}
	if info, err := entries[0].Info(); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v, %v, want 0600", info.Mode(), err)
	}
}

func TestSQLiteCapture(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "src.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t(v TEXT); INSERT INTO t VALUES ('kept')`); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy.db")
	capture := SQLiteCapture(db)
	if err := capture(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if err := verifyRestoreSQLite(ctx, dst); err != nil {
		t.Fatal(err)
	}
	cp, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	var v string
	if err := cp.QueryRow(`SELECT v FROM t`).Scan(&v); err != nil || v != "kept" {
		t.Fatalf("copied row = %q, %v", v, err)
	}
	if err := capture(ctx, dst); err == nil {
		t.Fatal("capture over an existing file succeeded")
	}
}

// An index can call a function that only pqlite's own connections have, as one
// on lower(x) does. The capture copies it.
func TestSQLiteCaptureIndexOnFunction(t *testing.T) {
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "src.db")
	cn, err := sqlite.NewConnector(src, sqlite.WithFunction("own", 1, func(args []driver.Value) (driver.Value, error) {
		return args[0], nil
	}, sqlite.Deterministic))
	if err != nil {
		t.Fatal(err)
	}
	owner := sql.OpenDB(cn)
	defer owner.Close()
	if _, err := owner.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE t(v TEXT); CREATE INDEX i ON t(own(v)); INSERT INTO t VALUES ('kept')`); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := SQLiteCapture(db)(ctx, dst); err != nil {
		t.Fatal(err)
	}
	if err := verifyRestoreSQLite(ctx, dst); err != nil {
		t.Fatal(err)
	}
	cp, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer cp.Close()
	var n int
	if err := cp.QueryRow(`SELECT count(*) FROM t, sqlite_schema WHERE v = 'kept' AND name = 'i'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the copy has %d rows of t with its index, %v, want 1", n, err)
	}
}
