package backups

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

func archiveSQLite(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "snapshot.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE settings (name TEXT PRIMARY KEY, value TEXT); INSERT INTO settings VALUES ('saved', 'configuration')"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func archiveManifest(id string, created time.Time) Manifest {
	return Manifest{BackupID: id, JobID: id, CreatedAt: created, CapturedAt: created, Generation: 1}
}

func TestBackupArchivePublication(t *testing.T) {
	ctx := context.Background()
	a := &BackupArchive{target: backup.Dir(t.TempDir())}
	m, err := a.PublishSQLite(ctx, archiveSQLite(t), archiveManifest("bk-archive-published", time.Now().UTC()), func(phase string, m Manifest) error {
		if phase == "publishing" {
			visible, err := a.Catalog(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(visible) != 0 {
				t.Fatal("backup visible before publication")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := a.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog) != 1 || catalog[0].JobID != m.JobID {
		t.Fatalf("published inventory = %+v", catalog)
	}
	r, err := a.target.Open(ctx, m.BackupID, "backup.db")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if m.Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("published checksum does not describe stored bytes")
	}
	p := filepath.Join(t.TempDir(), "recovered.db")
	if err := os.WriteFile(p, body, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err := db.QueryRow("SELECT value FROM settings WHERE name='saved'").Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "configuration" {
		t.Fatalf("recovered value = %q", value)
	}
}

func TestBackupArchiveCancellationBeforePublication(t *testing.T) {
	ctx := context.Background()
	a := &BackupArchive{target: backup.Dir(t.TempDir())}
	_, err := a.PublishSQLite(ctx, archiveSQLite(t), archiveManifest("bk-archive-cancelled", time.Now().UTC()), func(phase string, _ Manifest) error {
		if phase == "publishing" {
			return context.Canceled
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("publication cancellation = %v", err)
	}
	ms, err := a.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 0 {
		t.Fatal("cancelled backup was published")
	}
}

type corruptReadbackTarget struct{ backup.Target }

func (t corruptReadbackTarget) Open(ctx context.Context, id, name string) (io.ReadCloser, error) {
	r, err := t.Target.Open(ctx, id, name)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		return nil, err
	}
	b[0] ^= 1
	return io.NopCloser(bytes.NewReader(b)), nil
}

func TestBackupArchiveRejectsCorruptReadback(t *testing.T) {
	ctx := context.Background()
	a := &BackupArchive{target: corruptReadbackTarget{backup.Dir(t.TempDir())}}
	_, err := a.PublishSQLite(ctx, archiveSQLite(t), archiveManifest("bk-archive-corrupt", time.Now().UTC()), nil)
	if !errors.Is(err, backup.ErrChecksum) {
		t.Fatalf("corrupt readback = %v", err)
	}
	ms, err := a.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 0 {
		t.Fatal("corrupt backup was published")
	}
}

type lostCommitTarget struct{ backup.Target }
type lostCommitWriter struct{ backup.Writer }

func (t lostCommitTarget) Create(ctx context.Context, id string) (backup.Writer, error) {
	w, err := t.Target.Create(ctx, id)
	if err != nil {
		return nil, err
	}
	return lostCommitWriter{w}, nil
}
func (w lostCommitWriter) Commit(ctx context.Context, m backup.Manifest) error {
	if err := w.Writer.Commit(ctx, m); err != nil {
		return err
	}
	return errors.New("lost publication response")
}

func TestBackupArchivePreservesUncertainPublication(t *testing.T) {
	ctx := context.Background()
	a := &BackupArchive{target: lostCommitTarget{backup.Dir(t.TempDir())}}
	_, err := a.PublishSQLite(ctx, archiveSQLite(t), archiveManifest("bk-archive-uncertain", time.Now().UTC()), nil)
	if err == nil {
		t.Fatal("lost response must report uncertain publication")
	}
	ms, err := a.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].BackupID != "bk-archive-uncertain" {
		t.Fatalf("published backup was destroyed: %+v", ms)
	}
}

func TestBackupArchiveRetention(t *testing.T) {
	for _, tc := range []struct {
		name            string
		retain, maxDays int
		oldest          time.Duration
	}{
		{"count", 2, 30, 2 * time.Hour}, {"age", 28, 1, 48 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &BackupArchive{target: backup.Dir(t.TempDir())}
			source := archiveSQLite(t)
			now := time.Now().UTC()
			for i, d := range []time.Duration{tc.oldest, time.Hour, 0} {
				id := []string{"bk-oldest", "bk-middle", "bk-newest"}[i]
				if _, err := a.PublishSQLite(ctx, source, archiveManifest(id, now.Add(-d)), nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.Prune(ctx, tc.retain, tc.maxDays, 0); err != nil {
				t.Fatal(err)
			}
			ms, err := a.Catalog(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(ms) != 2 || ms[0].BackupID != "bk-newest" || ms[1].BackupID != "bk-middle" {
				t.Fatalf("retained inventory = %+v", ms)
			}
		})
	}
}

func TestBackupArchiveDeleteRemovesPublishedAndMissingBackups(t *testing.T) {
	ctx := context.Background()
	a := &BackupArchive{target: backup.Dir(t.TempDir())}
	m, err := a.PublishSQLite(ctx, archiveSQLite(t), archiveManifest("bk-archive-deleted", time.Now().UTC()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(ctx, m.BackupID); err != nil {
		t.Fatal(err)
	}
	catalog, err := a.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog) != 0 {
		t.Fatalf("catalog after delete = %+v", catalog)
	}
	if _, err := a.target.Open(ctx, m.BackupID, "backup.db"); err == nil {
		t.Fatal("backup file remains after delete")
	}
	if err := a.Delete(ctx, "bk-archive-never-written"); err != nil {
		t.Fatalf("deleting a missing backup: %v", err)
	}
}
