package backups

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

// RestoreFile restores the one SQLite database of a backup to the file at
// path, for an application that keeps a plain SQLite database. from is a
// source as Restore takes it, including an s3:// URL whose endpoint and keys
// come from the environment variables named envPrefix + ENDPOINT, REGION,
// ACCESS_KEY_ID and SECRET_KEY (sqlraft passes "SQLRAFT_BACKUP_S3_").
//
// RestoreFile verifies the hash of every file, runs quick_check and
// foreign_key_check on the database and calls check with the manifest (nil
// check accepts every backup) before it moves the file into place. A backup
// with more than one database is refused. The file is the database as it was
// captured, so any _pqlite_* tables of a node backup stay in it. It refuses a
// path that holds data and a path-wal, path-shm or path-journal that exists,
// and checks again just before it places the file, in case the application
// opened the database meanwhile; an empty file at path is replaced. A failure
// leaves path as it was. The directory of path must exist.
func RestoreFile(ctx context.Context, from, envPrefix, path string, check func(Manifest) error) error {
	if from == "" {
		return errors.New("pqlite: restore file needs a source")
	}
	return restoreFile(ctx, path, check, func(stage string) (backup.Manifest, error) {
		return backup.Fetch(ctx, from, stage, backup.RestoreFetchOptions(from, envPrefix)...)
	})
}

// RestoreFile restores the backup backupID of the archive to the file at
// path, as the package function RestoreFile does for a source. It reads from
// the archive's own target with the archive's own credentials.
func (a *BackupArchive) RestoreFile(ctx context.Context, backupID, path string, check func(Manifest) error) error {
	return restoreFile(ctx, path, check, func(stage string) (backup.Manifest, error) {
		return backup.FetchBackup(ctx, a.target, backupID, stage)
	})
}

// restoreFile stages the backup that fetch materializes next to path, so the
// final rename stays on one volume.
func restoreFile(ctx context.Context, path string, check func(Manifest) error, fetch func(stage string) (backup.Manifest, error)) error {
	if path == "" {
		return errors.New("pqlite: restore file needs a path")
	}
	if _, err := restoreTarget(path); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	stage, err := os.MkdirTemp(dir, ".restore-"+filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	bm, err := fetch(stage)
	if err != nil {
		return fmt.Errorf("pqlite: restore file: %w", err)
	}
	m := fromBackupManifest(bm)
	_, entries, err := validateRestoreInventory(m, stage)
	if err != nil {
		return err
	}
	var database *restoreEntry
	for i := range entries {
		if entries[i].Extra {
			continue
		}
		if database != nil {
			return errors.New("pqlite: restore file: the backup holds more than one database")
		}
		database = &entries[i]
	}
	if database == nil {
		return errors.New("pqlite: restore file: the backup holds no database")
	}
	if err := verifyRestoreSQLite(ctx, database.Source); err != nil {
		return fmt.Errorf("pqlite: restore file validation %s: %w", database.File.Name, err)
	}
	if check != nil {
		if err := check(m); err != nil {
			return fmt.Errorf("pqlite: restore file check: %w", err)
		}
	}
	f, err := os.Open(database.Source)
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
	// The fetch can take long, so the target is checked again. A path that is
	// absent gets a hard link, which fails if a file appeared since; an empty
	// file is replaced by the rename.
	exists, err := restoreTarget(path)
	if err != nil {
		return err
	}
	if exists {
		err = os.Rename(database.Source, path)
	} else if err = os.Link(database.Source, path); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("pqlite: restore file: %s already holds data", path)
	}
	if err != nil {
		return err
	}
	return syncDir(dir)
}

// restoreTarget checks that path may be written: it is absent or an empty
// regular file, and has no -wal, -shm or -journal file next to it. It reports
// whether the empty file exists.
func restoreTarget(path string) (exists bool, err error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() || info.Size() != 0 {
			return false, fmt.Errorf("pqlite: restore file: %s already holds data", path)
		}
		exists = true
	case !errors.Is(err, fs.ErrNotExist):
		return false, err
	}
	for _, p := range []string{path + "-wal", path + "-shm", path + "-journal"} {
		if _, err := os.Lstat(p); err == nil {
			return false, fmt.Errorf("pqlite: restore file: %s already exists", p)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return exists, nil
}
