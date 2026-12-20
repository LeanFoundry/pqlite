package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

// BackupArchive stores application-owned SQLite snapshots using the same S3
// inventory, checksums and manifest-last publication as node backups. It does
// not open a Raft node or read environment variables.
type BackupArchive struct {
	target backup.Target
}

// NewBackupArchive opens an S3 destination using only the supplied settings.
func NewBackupArchive(c BackupConfig) (*BackupArchive, error) {
	t, err := backup.S3(backup.Options{
		URL: c.S3, Endpoint: c.Endpoint, Region: c.Region,
		AccessKey: c.AccessKey, SecretKey: c.SecretKey, SessionToken: c.SessionToken,
		CAFile: c.CAFile, Encryption: c.Encryption, KMSKeyID: c.KMSKeyID,
	})
	if err != nil {
		return nil, err
	}
	return &BackupArchive{target: t}, nil
}

// NewDirArchive opens an archive in the local directory dir, with the layout
// of a Backup.Dir target: for tests and for applications that keep backups on
// a mounted volume.
func NewDirArchive(dir string) *BackupArchive {
	return &BackupArchive{target: backup.Dir(dir)}
}

// PublishSQLite publishes a private, immutable SQLite snapshot. The stage hook
// runs after local verification, before upload, after full remote read-back, and
// immediately before publishing. Its publishing call is the caller's durable
// cancellation fence. A failed publication is never followed by a destructive
// abort: its manifest might already be visible despite a lost response. The
// file in the backup is m.Files[0].Name of database m.Files[0].Database when
// m names one file, as StandaloneBackups does, else backup.db of database
// backup.
func (a *BackupArchive) PublishSQLite(ctx context.Context, source string, m Manifest, stage func(string, Manifest) error) (Manifest, error) {
	if m.BackupID == "" || m.JobID == "" {
		return Manifest{}, errors.New("backup archive requires backup and job identifiers")
	}
	info, err := os.Lstat(source)
	if err != nil {
		return Manifest{}, err
	}
	if !info.Mode().IsRegular() {
		return Manifest{}, errors.New("backup source must be a regular SQLite snapshot")
	}
	if err := verifyRestoreSQLite(ctx, source); err != nil {
		return Manifest{}, fmt.Errorf("verify SQLite snapshot: %w", err)
	}
	m.Version = 1
	m.InternalDatabase = ""
	m.Databases = nil
	name, database := "backup.db", "backup"
	if len(m.Files) == 1 && m.Files[0].Name != "" {
		name, database = m.Files[0].Name, m.Files[0].Database
	}
	m.Files = []ManifestFile{{Name: name, Database: database, Engine: "sqlite", Role: "database", Size: info.Size()}}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	if m.CapturedAt.IsZero() {
		m.CapturedAt = m.CreatedAt
	}
	if len(m.App) == 0 {
		m.App = json.RawMessage("{}")
	}
	notify := func(phase string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if stage != nil {
			return stage(phase, m)
		}
		return nil
	}
	if err := notify("locally_verified"); err != nil {
		return Manifest{}, err
	}
	w, err := a.target.Create(ctx, m.BackupID)
	if err != nil {
		return Manifest{}, err
	}
	publishing := false
	defer func() {
		if !publishing {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = w.Abort(cleanup)
		}
	}()
	if err := notify("uploading"); err != nil {
		return Manifest{}, err
	}
	f, err := os.Open(source)
	if err != nil {
		return Manifest{}, err
	}
	sum, putErr := w.Put(ctx, m.Files[0].Name, f)
	closeErr := f.Close()
	if putErr != nil {
		return Manifest{}, putErr
	}
	if closeErr != nil {
		return Manifest{}, closeErr
	}
	m.Files[0].SHA256 = sum
	if err := backup.Verify(ctx, a.target, toBackupManifest(m)); err != nil {
		return Manifest{}, err
	}
	if err := notify("remotely_verified"); err != nil {
		return Manifest{}, err
	}
	if err := notify("publishing"); err != nil {
		return Manifest{}, err
	}
	publishing = true
	if err := w.Commit(ctx, toBackupManifest(m)); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Catalog lists only manifest-published backups, newest first.
func (a *BackupArchive) Catalog(ctx context.Context) ([]Manifest, error) {
	ms, err := a.target.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Manifest, len(ms))
	for i := range ms {
		out[i] = fromBackupManifest(ms[i])
	}
	return out, nil
}

// Prune applies the count and age limits to published backups, and keeps the
// newest backup of each of the last months UTC calendar months (0 keeps none)
// whatever the limits say. An expired manifest is removed before its files, so
// interrupted cleanup cannot advertise a backup whose files were already
// deleted.
func (a *BackupArchive) Prune(ctx context.Context, retain, maxDays, months int) error {
	if retain < 1 || maxDays < 1 || months < 0 {
		return errors.New("backup retention count and maximum days must be positive and months not negative")
	}
	ms, err := a.target.List(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(maxDays) * 24 * time.Hour)
	monthly := backup.NewMonthlyKeeper(now, months)
	for i, m := range ms {
		expired := !m.ExpiresAt.IsZero() && !m.ExpiresAt.After(now)
		if !expired && (months > 0 && monthly.Keep(m.CreatedAt) || i < retain && !m.CreatedAt.Before(cutoff)) {
			continue
		}
		if err := a.target.Delete(ctx, m.BackupID); err != nil {
			return err
		}
	}
	return nil
}

// pruneStream is Prune for a database whose change log is in S3 as segments, which a restore applies after a base. It
// keeps every base inside the last maxDays days, the newest base before them, which the restore of the oldest point in
// the window starts from, and the newest base of each of the last months UTC calendar months (0 keeps none), which
// restore to their own state only. It ignores the count limit and the expiry of a manifest. It returns, for each
// change log history (Manifest.History) of the bases in the window and the newest one before it, the lowest index among
// them: the segments of that history that end at or before it are not needed, and those of a history that is not in the
// map are not needed at all. A base with no history is in no entry.
func (a *BackupArchive) pruneStream(ctx context.Context, maxDays, months int, now time.Time) (map[string]uint64, error) {
	if maxDays < 1 || months < 0 {
		return nil, errors.New("backup retention maximum days must be positive and months not negative")
	}
	ms, err := a.target.List(ctx) // newest first
	if err != nil {
		return nil, err
	}
	cutoff := now.Add(-time.Duration(maxDays) * 24 * time.Hour)
	monthly := backup.NewMonthlyKeeper(now, months)
	start := map[string]uint64{}
	needed := func(m backup.Manifest) { // a restore of a point in the window starts from this base
		if at, ok := start[m.History]; m.History != "" && (!ok || m.AppliedIndex < at) {
			start[m.History] = m.AppliedIndex
		}
	}
	beforeWindow := false
	for _, m := range ms {
		inWindow := !m.CreatedAt.Before(cutoff)
		keep := monthly.Keep(m.CreatedAt) || inWindow
		if inWindow {
			needed(m)
		} else if !beforeWindow { // the newest base before the window
			beforeWindow = true
			needed(m)
			keep = true
		}
		if keep {
			continue
		}
		if err := a.target.Delete(ctx, m.BackupID); err != nil {
			return nil, err
		}
	}
	return start, nil
}

// Delete removes every object of one backup, its manifest first, whether or
// not the backup was published. Deleting a missing backup succeeds.
func (a *BackupArchive) Delete(ctx context.Context, backupID string) error {
	return a.target.Delete(ctx, backupID)
}

// NextBackupSlot resolves a five-field UTC cron expression without environment
// configuration. An empty schedule disables admission and returns a zero time.
func NextBackupSlot(expression string, after time.Time) (time.Time, error) {
	if strings.TrimSpace(expression) == "" {
		return time.Time{}, nil
	}
	s, err := backup.ParseSchedule(expression)
	if err != nil {
		return time.Time{}, err
	}
	return s.Next(after.UTC()), nil
}
