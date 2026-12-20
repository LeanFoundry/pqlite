package backups

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

// publishedArchive publishes archiveSQLite's database as backup "bk-restore-file"
// to a directory archive.
func publishedArchive(t *testing.T) (a *BackupArchive, dir, id string) {
	t.Helper()
	dir, id = t.TempDir(), "bk-restore-file"
	a = &BackupArchive{target: backup.Dir(dir)}
	if _, err := a.PublishSQLite(context.Background(), archiveSQLite(t), archiveManifest(id, time.Now().UTC()), nil); err != nil {
		t.Fatal(err)
	}
	return a, dir, id
}

// twoDatabaseBackup builds a backup directory of two database files, which
// RestoreFile refuses.
func twoDatabaseBackup(t *testing.T) string {
	t.Helper()
	dir, ctx := t.TempDir(), context.Background()
	w, err := backup.Dir(dir).Create(ctx, "bk-20261016T060000Z")
	if err != nil {
		t.Fatal(err)
	}
	m := backup.Manifest{BackupID: "bk-20261016T060000Z", ClusterID: "c-old", CreatedAt: time.Date(2026, 10, 16, 6, 0, 0, 0, time.UTC)}
	for _, db := range []string{"escrow", "main"} {
		sum, err := w.Put(ctx, db+".db", strings.NewReader(db+" bytes"))
		if err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, backup.ManifestFile{Database: db, Engine: "sqlite", Name: db + ".db", SHA256: sum})
	}
	if err := w.Commit(ctx, m); err != nil {
		t.Fatal(err)
	}
	return dir
}

func restoredSetting(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v string
	if err := db.QueryRow(`SELECT value FROM settings WHERE name = 'saved'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRestoreFile(t *testing.T) {
	ctx := context.Background()
	archive, from, id := publishedArchive(t)

	t.Run("restores the database", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "restored.db")
		var seen Manifest
		if err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, func(m Manifest) error { seen = m; return nil }); err != nil {
			t.Fatal(err)
		}
		if seen.BackupID != id {
			t.Fatalf("check saw backup %q, want %q", seen.BackupID, id)
		}
		if got := restoredSetting(t, path); got != "configuration" {
			t.Fatalf("restored row = %q", got)
		}
		if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
			t.Fatalf("directory holds %v, %v, want only the restored file", entries, err)
		}
	})
	t.Run("a failing check leaves no file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "restored.db")
		if err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, func(Manifest) error { return errors.New("wrong cluster") }); err == nil || !strings.Contains(err.Error(), "wrong cluster") {
			t.Fatalf("RestoreFile = %v, want the check's error", err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("directory holds %v, %v, want it empty", entries, err)
		}
	})
	t.Run("refuses a file with data", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "live.db")
		if err := os.WriteFile(path, []byte("live data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, nil); err == nil {
			t.Fatal("RestoreFile replaced a file with data")
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "live data" {
			t.Fatalf("file = %q, %v, want it unchanged", b, err)
		}
	})
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run("refuses an existing "+suffix, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "live.db")
			if err := os.WriteFile(path+suffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, nil); err == nil {
				t.Fatalf("RestoreFile ignored an existing %s file", suffix)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("database file exists after a refusal: %v", err)
			}
		})
	}
	// The fetch can take minutes, so the target is checked again before the
	// file is placed. The check callback runs just before that.
	t.Run("refuses a write-ahead log that appears during the restore", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "live.db")
		err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, func(Manifest) error { return os.WriteFile(path+"-wal", []byte("wal"), 0o600) })
		if err == nil {
			t.Fatal("RestoreFile placed a database next to a -wal file that appeared meanwhile")
		}
		entries, rerr := os.ReadDir(dir)
		if rerr != nil || len(entries) != 1 || entries[0].Name() != "live.db-wal" {
			t.Fatalf("directory holds %v, %v, want only the -wal file", entries, rerr)
		}
	})
	t.Run("does not replace a file that appears during the restore", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "live.db")
		err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, func(Manifest) error { return os.WriteFile(path, []byte("live data"), 0o600) })
		if err == nil {
			t.Fatal("RestoreFile replaced a file that appeared meanwhile")
		}
		if b, rerr := os.ReadFile(path); rerr != nil || string(b) != "live data" {
			t.Fatalf("file = %q, %v, want it unchanged", b, rerr)
		}
	})
	t.Run("refuses a backup of several databases", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "restored.db")
		if err := RestoreFile(ctx, twoDatabaseBackup(t), "SQLRAFT_BACKUP_S3_", path, nil); err == nil || !strings.Contains(err.Error(), "more than one database") {
			t.Fatalf("RestoreFile = %v, want a refusal of several databases", err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("directory holds %v, %v, want it empty", entries, err)
		}
	})
	t.Run("replaces an empty file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "restored.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RestoreFile(ctx, from, "SQLRAFT_BACKUP_S3_", path, nil); err != nil {
			t.Fatal(err)
		}
		if got := restoredSetting(t, path); got != "configuration" {
			t.Fatalf("restored row = %q", got)
		}
	})
	t.Run("archive method", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "restored.db")
		var seen Manifest
		if err := archive.RestoreFile(ctx, id, path, func(m Manifest) error { seen = m; return nil }); err != nil {
			t.Fatal(err)
		}
		if seen.BackupID != id || restoredSetting(t, path) != "configuration" {
			t.Fatalf("archive restore saw %q", seen.BackupID)
		}
		if err := archive.RestoreFile(ctx, "bk-unknown", filepath.Join(t.TempDir(), "x.db"), nil); err == nil {
			t.Fatal("RestoreFile of an unknown backup succeeded")
		}
	})
}
