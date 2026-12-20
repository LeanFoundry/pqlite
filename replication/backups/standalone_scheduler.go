package backups

import (
	"context"
	"time"
)

// maxMissedSlots bounds how many slots one scheduler pass walks. Advancing the
// cursor only as far as the walk got records the progress; the next pass
// continues.
const maxMissedSlots = 1024

// standalonePruneInterval spaces the idle retention passes. Each pass lists the
// bucket and reads every manifest; each finished backup also runs one.
const standalonePruneInterval = time.Hour

// pruneDue reports whether an idle retention pass is due, given the last one.
func pruneDue(last, now time.Time) bool {
	return last.IsZero() || now.Sub(last) >= standalonePruneInterval
}

func (b *StandaloneBackups) loop() {
	defer b.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var lastPrune time.Time
	for {
		select {
		case <-b.stop:
			return
		case <-b.wake:
		case <-ticker.C:
		}
		now := time.Now().UTC()
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return
		}
		// Deadlines need no archive, so they apply even without one.
		b.failOverduePublicationsLocked(now)
		if !b.configured {
			b.mu.Unlock()
			continue
		}
		archive, cfg := b.archive, b.cfg
		// Deletions retry per job (see deleteFiles), so a job whose files
		// cannot be deleted waits its turn instead of holding up the others.
		// Deleting files does not occupy activeID: a backup can start meanwhile.
		if j, ok := b.deletionDueLocked(now); ok {
			target := b.archiveForLocked(j)
			ctx, cancel := context.WithTimeout(context.Background(), backupDeleteWait)
			b.deleteCancel = cancel
			b.mu.Unlock()
			b.deleteFiles(ctx, j, target)
			cancel()
			b.mu.Lock()
			b.deleteCancel = nil
			b.mu.Unlock()
			continue
		}
		// A publishing record remains an admission fence until its immutable
		// outcome is resolved. No credentials are needed or stored on disk.
		var pending *BackupJob
		if b.activeID == "" {
			for _, entry := range b.st.Jobs {
				if entry.Job.State == "publishing" {
					j := entry.Job
					pending = &j
					break
				}
			}
		}
		if pending != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			b.activeID, b.cancel = pending.JobID, cancel
			b.mu.Unlock()
			b.reconcilePublication(ctx, *pending, archive)
			cancel()
			b.mu.Lock()
			b.activeID, b.cancel = "", nil
			b.mu.Unlock()
			continue
		}
		if cfg.Schedule != "" {
			b.admitScheduledLocked(cfg.Schedule, now)
		}
		prune := b.activeID == "" && pruneDue(lastPrune, now)
		if prune {
			for _, entry := range b.st.Jobs {
				if !terminalBackup(entry.Job.State) {
					prune = false
					break
				}
			}
		}
		b.mu.Unlock()
		if prune {
			b.prune(archive, cfg)
			lastPrune = now
		}
	}
}

// admitScheduledLocked admits the latest slot that has passed since the
// cursor. The earlier ones are skipped and counted, so an outage is not
// followed by a burst of backups. While a job is active every passed slot is
// skipped.
func (b *StandaloneBackups) admitScheduledLocked(schedule string, now time.Time) {
	latest, count, more, err := missedSlots(schedule, b.st.Policy.Cursor, now)
	if err != nil {
		b.lastError = "backup schedule cannot be evaluated"
		return
	}
	if count == 0 {
		return
	}
	busy := b.activeID != ""
	for _, entry := range b.st.Jobs {
		if !terminalBackup(entry.Job.State) {
			busy = true
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !busy && !more {
		// Admission and cursor advancement are one save.
		if _, err := b.enqueueLocked(ctx, "", "scheduled", latest, count-1, now); err != nil {
			b.lastError = "scheduled backup admission pending"
		}
		return
	}
	next := b.st
	next.Policy.Cursor = latest
	next.Policy.SkippedSlots += count
	if err := b.saveLocked(ctx, next); err != nil {
		b.lastError = "backup schedule cursor could not be persisted"
	}
}

// missedSlots walks the slots of schedule after cursor that are not after now:
// latest is the last one and count how many there are. more is set when the
// walk stopped at maxMissedSlots with slots left.
func missedSlots(schedule string, cursor, now time.Time) (latest time.Time, count uint64, more bool, err error) {
	slot, err := NextBackupSlot(schedule, cursor)
	for ; err == nil && !slot.IsZero() && !slot.After(now); slot, err = NextBackupSlot(schedule, slot) {
		if count == maxMissedSlots {
			return latest, count, true, nil
		}
		latest, count = slot, count+1
	}
	return latest, count, false, err
}

// failOverduePublicationsLocked ends publishing jobs past their deadline. The
// other states run under a context with the job deadline and fail on restart,
// so with this bound no job stays active indefinitely.
func (b *StandaloneBackups) failOverduePublicationsLocked(now time.Time) {
	for i, entry := range b.st.Jobs {
		if entry.Job.State != "publishing" {
			continue
		}
		deadline := backupPublicationDeadline(entry.Job)
		if now.Before(deadline) {
			continue
		}
		next := b.st
		next.Jobs = append([]standaloneJob(nil), b.st.Jobs...)
		msg := "publication did not complete by " + deadline.UTC().Format(time.RFC3339) + "; its files are deleted"
		if b.lastError != "" {
			msg += "; last error: " + b.lastError
		}
		next.Jobs[i].Job = endPublication(entry.Job, "failed", "publication_deadline", msg, now)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := b.saveLocked(ctx, next)
		cancel()
		if err != nil {
			b.lastError = "backup job state could not be persisted"
			return
		}
		if b.activeID == entry.Job.JobID && b.cancel != nil {
			b.cancel()
		}
	}
}
