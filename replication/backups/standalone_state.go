package backups

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

// BackupStateStore keeps the state of StandaloneBackups across restarts.
type BackupStateStore interface {
	// Load returns the saved state, or an error matching fs.ErrNotExist when
	// nothing was saved yet.
	Load(ctx context.Context) ([]byte, error)
	// Save replaces the state. It is durable when it returns.
	Save(ctx context.Context, state []byte) error
}

type fileBackupState struct{ path string }

// FileBackupState keeps the state in the file at path. A save writes a
// temporary file next to it, syncs it, renames it over the file and syncs the
// directory, so a crash leaves the old or the new state. The file has mode
// 0600.
func FileBackupState(path string) BackupStateStore { return fileBackupState{path} }

func (f fileBackupState) Load(context.Context) ([]byte, error) { return os.ReadFile(f.path) }

func (f fileBackupState) Save(_ context.Context, state []byte) error {
	dir := filepath.Dir(f.path)
	tmp, err := os.CreateTemp(dir, filepath.Base(f.path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(state)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o600)
	}
	if err == nil {
		err = os.Rename(name, f.path)
	}
	if err != nil {
		os.Remove(name)
		return err
	}
	return syncDir(dir)
}

// SQLiteCapture returns a Capture function for StandaloneBackupConfig that
// copies the file of db with nodeutil.CopySQLite. The destination must not exist.
func SQLiteCapture(db *sql.DB) func(ctx context.Context, dst string) error {
	return func(ctx context.Context, dst string) error {
		if _, err := os.Lstat(dst); err == nil {
			return fmt.Errorf("pqlite: capture: %s already exists", dst)
		}
		if err := nodeutil.CopySQLite(ctx, db, dst); err != nil {
			return fmt.Errorf("pqlite: capture: %w", err)
		}
		return os.Chmod(dst, 0o600)
	}
}
