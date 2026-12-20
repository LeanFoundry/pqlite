package stream

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

// firstCopyFile is the marker in the data directory of a replica that took over a Raft node's directory and has not
// copied the primary's database yet: the database is the old Raft replica's, which the first copy replaces, so
// openLog does not refuse it for its tables. It outlives a stop before the copy, when the Raft state is gone and
// retiredRaft cannot tell.
const firstCopyFile = "first-copy-pending"

// MarkFirstCopyPending writes the marker of firstCopyFile in dataDir, durably. The caller that retires a Raft
// node's state writes it before the retire, so that no stop leaves the retired state without it.
func MarkFirstCopyPending(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dataDir, firstCopyFile), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return nodeutil.SyncDir(dataDir)
}

// firstCopyPending reports whether the marker of firstCopyFile is in dataDir.
func firstCopyPending(dataDir string) bool {
	_, err := os.Lstat(filepath.Join(dataDir, firstCopyFile))
	return err == nil
}

// clearFirstCopyPending removes the marker once the database is the primary's copy.
func clearFirstCopyPending(dataDir string) error {
	if err := os.Remove(filepath.Join(dataDir, firstCopyFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nodeutil.SyncDir(dataDir)
}
