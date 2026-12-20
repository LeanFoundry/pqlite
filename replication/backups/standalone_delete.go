package backups

import (
	"context"
	"errors"
	"strings"
	"time"
)

var errNoBackupStore = errors.New("no backup store is configured")

var errStandaloneJobMoved = errors.New("backup job deletion state changed")

// deletionDueLocked returns the job whose files are due for deletion and have
// waited longest for it. The job still being executed is never due: a
// cancelled job may be publishing, and its Commit must not find the files gone.
func (b *StandaloneBackups) deletionDueLocked(now time.Time) (BackupJob, bool) {
	var due BackupJob
	found := false
	for _, entry := range b.st.Jobs {
		j := entry.Job
		if j.Deletion != "deleting" || j.JobID == b.activeID || now.Before(j.DeleteAfter) || now.Before(j.CleanupRetryAt) {
			continue
		}
		if !found || j.CleanupRetryAt.Before(due.CleanupRetryAt) {
			due, found = j, true
		}
	}
	return due, found
}

// archiveForLocked returns an archive for the store j's files were written
// to: the configured one, or one built from j's recorded target with the
// configured credentials when the settings have changed since.
func (b *StandaloneBackups) archiveForLocked(j BackupJob) *BackupArchive {
	if b.archive == nil || standaloneSameTarget(j.Policy, b.st.Policy) {
		return b.archive
	}
	cfg := b.cfg
	cfg.S3, cfg.Endpoint, cfg.Region = j.Policy.Target, j.Policy.Endpoint, j.Policy.Region
	cfg.Encryption, cfg.KMSKeyID = j.Policy.Encryption, j.Policy.KMSKeyID
	archive, err := b.openArchive(cfg)
	if err != nil {
		return nil
	}
	return archive
}

func standaloneStoreName(j BackupJob) string {
	return backupStoreName(j.Policy.Endpoint, j.Policy.Target, j.Policy.Region)
}

func standaloneFilesPrefix(j BackupJob) string {
	return strings.TrimRight(j.Policy.Target, "/") + "/" + j.JobID + "/"
}

func deleteArchive(ctx context.Context, archive *BackupArchive, id string) error {
	if archive == nil {
		return errNoBackupStore
	}
	return archive.Delete(ctx, id)
}

// deleteFiles deletes the files of a job due for deletion. A failure is
// recorded on the job and retried later, after backupCleanupRetry doubling up
// to backupCleanupRetryMax, and given up after backupCleanupGiveUp, as the
// clustered backend does. Other jobs are not held up.
func (b *StandaloneBackups) deleteFiles(ctx context.Context, j BackupJob, archive *BackupArchive) {
	cause := deleteArchive(ctx, archive, j.JobID)
	now := time.Now().UTC()
	var gaveUp, changed bool
	var failures uint64
	err := b.changeJob(context.WithoutCancel(ctx), j.JobID, func(job *BackupJob) error {
		if job.Deletion != "deleting" {
			return errStandaloneJobMoved
		}
		if cause == nil {
			failures = job.CleanupFailures
			job.Deletion, job.DeletedAt = "deleted", now
			job.CleanupFailures, job.CleanupError = 0, ""
			job.CleanupFailingSince, job.CleanupRetryAt = time.Time{}, time.Time{}
			return nil
		}
		changed = job.CleanupError != cause.Error()
		job.CleanupFailures++
		failures = job.CleanupFailures
		job.CleanupError = cause.Error()
		if job.CleanupFailingSince.IsZero() {
			job.CleanupFailingSince = now
		}
		if now.Sub(job.CleanupFailingSince) >= backupCleanupGiveUp {
			job.Deletion, job.CleanupRetryAt, gaveUp = "failed", time.Time{}, true
			return nil
		}
		delay := backupCleanupRetryMax
		if job.CleanupFailures <= 6 {
			delay = min(backupCleanupRetry<<(job.CleanupFailures-1), backupCleanupRetryMax)
		}
		job.CleanupRetryAt = now.Add(delay)
		return nil
	})
	switch {
	case errors.Is(err, ErrBackupNotFound), errors.Is(err, errStandaloneJobMoved):
		// Deleted by hand meanwhile.
	case err != nil:
		b.log.Error("backup job state could not be persisted", "job_id", j.JobID, "err", err)
	case cause == nil && failures > 0:
		b.log.Info("backup retention cleanup recovered", "job_id", j.JobID, "failed_attempts", failures)
	case gaveUp:
		b.log.Warn("backup retention cleanup gave up", "job_id", j.JobID, "store", standaloneStoreName(j), "prefix", standaloneFilesPrefix(j), "failed_attempts", failures, "err", cause)
	case cause != nil && changed:
		b.log.Warn("backup retention cleanup failed", "job_id", j.JobID, "store", standaloneStoreName(j), "failed_attempts", failures, "err", cause)
	}
}

// DeleteBackup cancels a job that has not ended. Otherwise it deletes the
// job's files and then its record. When the files cannot be deleted, the
// record is removed anyway and the answer names the error and where the files
// may remain.
func (b *StandaloneBackups) DeleteBackup(ctx context.Context, id string) (BackupDeletion, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return BackupDeletion{}, errClosed
	}
	var j BackupJob
	found := false
	for _, entry := range b.st.Jobs {
		if entry.Job.JobID == id {
			j, found = entry.Job, true
			break
		}
	}
	var archive *BackupArchive
	if found {
		archive = b.archiveForLocked(j)
	}
	b.mu.Unlock()
	if !found {
		return BackupDeletion{}, ErrBackupNotFound
	}
	if !terminalBackup(j.State) {
		if err := b.CancelBackup(ctx, id); err != nil {
			return BackupDeletion{}, err
		}
		return BackupDeletion{JobID: id, Cancelled: true}, nil
	}
	out := BackupDeletion{JobID: id, Removed: true, FilesDeleted: true}
	if j.Deletion != "deleted" {
		dctx, cancel := context.WithTimeout(ctx, backupDeleteWait)
		err := deleteArchive(dctx, archive, id)
		cancel()
		if err != nil {
			out.FilesDeleted, out.Error, out.Store = false, err.Error(), standaloneStoreName(j)+" prefix "+standaloneFilesPrefix(j)
		}
	}
	b.mu.Lock()
	next := b.st
	next.Jobs = make([]standaloneJob, 0, len(b.st.Jobs))
	for _, entry := range b.st.Jobs {
		if entry.Job.JobID != id {
			next.Jobs = append(next.Jobs, entry)
		}
	}
	var err error
	if len(next.Jobs) != len(b.st.Jobs) {
		err = b.saveLocked(context.WithoutCancel(ctx), next)
	}
	b.mu.Unlock()
	if err != nil {
		return BackupDeletion{}, err
	}
	b.cleanupWorkspace(id)
	if out.FilesDeleted {
		b.log.Info("backup deleted", "job_id", id)
	} else {
		b.log.Warn("backup record removed without deleting its files", "job_id", id, "store", standaloneStoreName(j), "prefix", standaloneFilesPrefix(j), "err", out.Error)
	}
	return out, nil
}
