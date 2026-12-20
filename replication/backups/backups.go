// Package backups holds the backup code that does not need a Raft cluster: the
// Backups interface and its HTTP handler, the backup archive, StandaloneBackups
// for an application that owns a plain SQLite database, and RestoreFile. It
// does not link hashicorp/raft; package sqlraft aliases every public name here,
// and its Node implements Backups.
package backups

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

// The configuration and the job records are shared with the Raft node and
// declared in internal/backup; these aliases make them the same types.
type (
	// BackupConfig is the SQLRAFT_BACKUP_* group.
	BackupConfig = backup.Config
	// BackupPolicy is the immutable, non-secret execution policy saved with a job.
	BackupPolicy = backup.Policy
	// BackupLimits bounds every phase and the total durable job lifetime.
	BackupLimits = backup.Limits
	// BackupJob is a replicated execution record.
	BackupJob = backup.Job
	// BackupDeletion answers DeleteBackup.
	BackupDeletion = backup.Deletion
	// BackupStatus distinguishes staged bytes, remote verification and catalog completion.
	BackupStatus = backup.Status
	// ManifestFile is one immutable file in a backup inventory.
	ManifestFile = backup.ManifestFile
)

// Manifest describes one backup, dump or restore source.
type Manifest backup.Manifest

func fromBackupManifest(m backup.Manifest) Manifest { return Manifest(m) }

func toBackupManifest(m Manifest) backup.Manifest { return backup.Manifest(m) }

// Errors of the backup routes and of StandaloneBackups.
var (
	ErrBackupDisabled    = backup.ErrDisabled
	ErrBackupNotFound    = backup.ErrNotFound
	ErrBackupIdempotency = backup.ErrIdempotency
	ErrBackupQueueFull   = backup.ErrQueueFull
	ErrBackupConflict    = backup.ErrConflict
	ErrBackupPublication = backup.ErrPublication
	ErrBackupTooLarge    = backup.ErrTooLarge
	// ErrNoBackupTarget is returned by Backup and the backup admin routes when
	// neither Backup.Dir nor Backup.S3 is set.
	ErrNoBackupTarget = backup.ErrNoTarget
)

// Backups is the backup lifecycle an application serves over NewHandler.
// *sqlraft.Node implements it for a Raft cluster and *StandaloneBackups for an
// application that owns a plain SQLite database.
type Backups interface {
	// ConfigureBackup replaces the backup configuration.
	ConfigureBackup(ctx context.Context, cfg BackupConfig) error
	// BackupStatus reports the current job, the next scheduled slot and the
	// last error.
	BackupStatus() BackupStatus
	// StartBackup enqueues a manual backup; the same key returns the same job.
	StartBackup(ctx context.Context, idempotencyKey string) (BackupJob, error)
	// BackupJob reads one job.
	BackupJob(ctx context.Context, id string) (BackupJob, error)
	// BackupJobs lists every retained job, newest first, without manifests.
	BackupJobs(ctx context.Context) ([]BackupJob, error)
	// CancelBackup cancels a job that has not ended.
	CancelBackup(ctx context.Context, id string) error
	// DeleteBackup cancels an active job, or deletes an ended one with its
	// files.
	DeleteBackup(ctx context.Context, id string) (BackupDeletion, error)
	// BackupCatalog lists the completed, published backups.
	BackupCatalog(ctx context.Context) ([]Manifest, error)
}

// NormalizeBackupConfig applies backup defaults and validates the result without
// reading environment variables or opening the target. An empty target is valid;
// an empty schedule disables scheduled admission. StagingDir is node-local and
// may be omitted here; Open and ConfigureBackup derive it from Config.DataDir.
func NormalizeBackupConfig(cfg BackupConfig) (BackupConfig, error) {
	err := cfg.DefaultsAndValidate()
	return cfg, err
}
