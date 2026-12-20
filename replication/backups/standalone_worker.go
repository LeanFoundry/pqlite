package backups

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (b *StandaloneBackups) cleanupWorkspace(id string) {
	if !strings.HasPrefix(id, standaloneJobPrefix) || len(id) == len(standaloneJobPrefix) || filepath.Base(id) != id {
		return
	}
	_ = os.RemoveAll(filepath.Join(b.stagingDir, id))
}

func (b *StandaloneBackups) startLocked(j BackupJob, cfg BackupConfig, archive *BackupArchive) {
	ctx, cancel := context.WithDeadline(context.Background(), j.Deadline)
	b.activeID, b.cancel = j.JobID, cancel
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer cancel()
		b.execute(ctx, j, cfg, archive)
		b.mu.Lock()
		b.activeID, b.cancel = "", nil
		b.mu.Unlock()
		b.signal()
	}()
}

// changeJob commits a copy. No in-memory state can get ahead of the saved one
// on a failed write; cancellation and the publishing fence use this same lock.
func (b *StandaloneBackups) changeJob(ctx context.Context, id string, change func(*BackupJob) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, entry := range b.st.Jobs {
		if entry.Job.JobID != id {
			continue
		}
		next := b.st
		next.Jobs = append([]standaloneJob(nil), b.st.Jobs...)
		if err := change(&next.Jobs[i].Job); err != nil {
			return err
		}
		return b.saveLocked(ctx, next)
	}
	return ErrBackupNotFound
}

func (b *StandaloneBackups) execute(ctx context.Context, j BackupJob, cfg BackupConfig, archive *BackupArchive) {
	workspace := filepath.Join(cfg.StagingDir, j.JobID)
	defer func() { _ = os.RemoveAll(workspace) }()
	if err := b.changeJob(ctx, j.JobID, func(job *BackupJob) error {
		if job.State == "cancelled" {
			return context.Canceled
		}
		job.State = "copying"
		return nil
	}); err != nil {
		b.finishExecution(j.JobID, "capture_failed")
		return
	}
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		b.finishExecution(j.JobID, "staging_failed")
		return
	}
	path := filepath.Join(workspace, b.file)
	// The capture runs outside the state lock and any state save.
	if err := b.capture(ctx, path); err != nil {
		b.finishExecution(j.JobID, "capture_failed")
		return
	}
	var applied uint64
	if b.capturedIndex != nil {
		var err error
		if applied, err = b.capturedIndex(ctx, path); err != nil {
			b.finishExecution(j.JobID, "capture_failed")
			return
		}
	}
	var history string
	if b.capturedHistory != nil {
		var err error
		if history, err = b.capturedHistory(ctx, path); err != nil {
			b.finishExecution(j.JobID, "capture_failed")
			return
		}
	}
	now := time.Now().UTC()
	m := Manifest{BackupID: j.JobID, JobID: j.JobID, ClusterID: j.ClusterID, AppliedIndex: applied, History: history, Generation: j.Generation, WorkerNodeID: standaloneWorkerNodeID, CreatedAt: now, CapturedAt: now, ExpiresAt: backupExpiry(now, j.Policy.MaxDays, j.Policy.Months), PolicyHash: j.Policy.Hash,
		Files: []ManifestFile{{Name: b.file, Database: strings.TrimSuffix(b.file, ".db")}}}
	published, err := archive.PublishSQLite(ctx, path, m, func(phase string, manifest Manifest) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return b.changeJob(ctx, j.JobID, func(job *BackupJob) error {
			if job.State == "cancelled" {
				return context.Canceled
			}
			if terminalBackup(job.State) {
				return ErrBackupConflict
			}
			if !time.Now().UTC().Before(manifest.ExpiresAt) {
				return errors.New("backup expired before publication")
			}
			job.CapturedAt, job.ExpiresAt = manifest.CapturedAt, manifest.ExpiresAt
			switch phase {
			case "locally_verified":
				job.State, job.LocalVerifiedAt = "staged", time.Now().UTC()
			case "uploading":
				job.State = "uploading"
			case "remotely_verified":
				job.State, job.RemoteVerifiedAt = "remote_verified", time.Now().UTC()
			case "publishing":
				if job.State != "remote_verified" {
					return ErrBackupConflict
				}
				raw, err := json.Marshal(manifest)
				if err != nil {
					return err
				}
				if len(raw) > 1<<20 {
					return ErrBackupTooLarge
				}
				job.State, job.Manifest, job.ManifestDigest = "publishing", raw, digestBytes(raw)
			default:
				return ErrBackupConflict
			}
			if len(manifest.Files) > 0 {
				job.StagedBytes = manifest.Files[0].Size
			}
			if phase == "remotely_verified" {
				job.ReadbackBytes = job.StagedBytes
			}
			return nil
		})
	})
	if err != nil {
		// Never turn a potentially published backup into a simple failed upload,
		// and never remove remote objects after the publishing fence.
		b.finishExecution(j.JobID, "archive_failed")
		return
	}
	ctxSave, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.complete(ctxSave, j.JobID, published); err != nil {
		b.setLastError("backup publication requires reconciliation")
		return
	}
	b.prune(archive, cfg)
}

func (b *StandaloneBackups) finishExecution(id, class string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := b.changeJob(ctx, id, func(j *BackupJob) error {
		j.CaptureReleased = true
		if j.State == "publishing" || terminalBackup(j.State) {
			return nil
		}
		j.State, j.ErrorClass, j.Error = "failed", class, "backup execution stopped before publication"
		j.CompletedAt = time.Now().UTC()
		return nil
	})
	if err != nil {
		b.setLastError("backup job state could not be persisted")
	}
}

func (b *StandaloneBackups) complete(ctx context.Context, id string, m Manifest) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return b.changeJob(ctx, id, func(j *BackupJob) error {
		if j.State != "publishing" || digestBytes(raw) != j.ManifestDigest {
			return ErrBackupConflict
		}
		j.State, j.CompletedAt, j.CaptureReleased, j.PublicationResolved = "complete", time.Now().UTC(), true, true
		j.Error, j.ErrorClass = "", ""
		return nil
	})
}

func (b *StandaloneBackups) setLastError(message string) {
	b.mu.Lock()
	b.lastError = message
	b.mu.Unlock()
}

func (b *StandaloneBackups) prune(archive *BackupArchive, cfg BackupConfig) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var err error
	if b.pruneSegments != nil {
		var keep map[string]uint64
		if keep, err = archive.pruneStream(ctx, cfg.MaxDays, cfg.MonthsKept(), time.Now().UTC()); err == nil {
			err = b.pruneSegments(ctx, keep)
		}
	} else {
		err = archive.Prune(ctx, cfg.Retain, cfg.MaxDays, cfg.MonthsKept())
	}
	if err != nil {
		b.setLastError("backup retention cleanup pending")
	} else {
		b.setLastError("")
	}
}

// reconcilePublication is read-only remotely. A successful catalog listing can
// resolve a lost Commit response; it never retries publication or capture.
func (b *StandaloneBackups) reconcilePublication(ctx context.Context, j BackupJob, archive *BackupArchive) {
	catalog, err := archive.Catalog(ctx)
	if err != nil {
		b.setLastError("backup publication reconciliation pending: " + err.Error())
		return
	}
	for _, manifest := range catalog {
		if manifest.BackupID != j.JobID {
			continue
		}
		if err := b.complete(ctx, j.JobID, manifest); err != nil {
			b.setLastError("backup publication manifest conflicts with durable approval")
			return
		}
		b.setLastError("")
		return
	}
	if err := b.changeJob(ctx, j.JobID, func(job *BackupJob) error {
		if job.State != "publishing" {
			return ErrBackupConflict
		}
		job.State, job.ErrorClass, job.Error = "failed", "publication_not_found", "publication interrupted; no approved manifest found in archive"
		job.CompletedAt, job.CaptureReleased, job.PublicationResolved = time.Now().UTC(), true, true
		return nil
	}); err != nil {
		b.setLastError("backup publication state could not be persisted")
	}
}
