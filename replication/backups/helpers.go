package backups

import (
	"context"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

var errClosed = nodeutil.ErrClosed

// restoreReserved are the file names of a Raft data directory, which a backup
// may not carry: node-id, raft.db and raft-wal, as package sqlraft names them.
var restoreReserved = []string{"node-id", "raft.db", "raft-wal"}

func terminalBackup(s string) bool { return backup.Terminal(s) }

func endPublication(j BackupJob, state, class, msg string, now time.Time) BackupJob {
	return backup.EndPublication(j, state, class, msg, now)
}

func validRelName(name string) error { return backup.ValidRelName(name) }

func validateRestoreInventory(m Manifest, stage string) (string, []restoreEntry, error) {
	return backup.ValidateRestoreInventory(toBackupManifest(m), stage, restoreReserved)
}

type restoreEntry = backup.RestoreEntry

func verifyRestoreSQLite(ctx context.Context, p string) error {
	return backup.VerifyRestoreSQLite(ctx, p)
}

var (
	syncDir  = nodeutil.SyncDir
	randHex  = nodeutil.RandHex
	sleepCtx = nodeutil.SleepCtx
)

const (
	backupCleanupRetry    = backup.CleanupRetry
	backupCleanupRetryMax = backup.CleanupRetryMax
	backupCleanupGiveUp   = backup.CleanupGiveUp
	backupDeleteWait      = backup.DeleteWait
)

func digestBytes(b []byte) string { return backup.DigestBytes(b) }

func backupExpiry(captured time.Time, maxDays, months int) time.Time {
	return backup.Expiry(captured, maxDays, months)
}

func backupStoreName(endpoint, target, region string) string {
	return backup.StoreName(endpoint, target, region)
}

func backupPublicationDeadline(j BackupJob) time.Time { return backup.PublicationDeadline(j) }
