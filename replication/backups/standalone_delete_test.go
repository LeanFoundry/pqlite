package backups

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

// deleteHook controls Delete of a target: it fails while fail is set, and it
// holds each call until release is closed when release is not nil.
type deleteHook struct {
	backup.Target
	fail    atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (h *deleteHook) Delete(ctx context.Context, id string) error {
	if h.entered != nil {
		select {
		case h.entered <- struct{}{}:
		default:
		}
	}
	if h.release != nil {
		select {
		case <-h.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if h.fail.Load() {
		return errors.New("store refuses deletes")
	}
	return h.Target.Delete(ctx, id)
}

// deletingJob is a failed job whose files are due for deletion.
func deletingJob(t *testing.T, id string) BackupJob {
	t.Helper()
	j := publishingJob(t, id, time.Now().UTC().Add(-time.Hour))
	j.State, j.ErrorClass, j.CaptureReleased, j.PublicationResolved = "failed", "publication_deadline", true, true
	j.CompletedAt, j.Deletion, j.DeleteAfter = time.Now().UTC().Add(-time.Minute), "deleting", time.Now().UTC().Add(-time.Minute)
	return j
}

// completedBackup runs one backup to the end.
func completedBackup(t *testing.T, s *standaloneTest, key string) BackupJob {
	t.Helper()
	if err := s.ConfigureBackup(context.Background(), runtimeBackupConfig()); err != nil {
		t.Fatal(err)
	}
	j, err := s.StartBackup(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	got := s.waitJob(t, j.JobID, isState("complete"))
	s.waitIdle(t)
	return got
}

func TestStandaloneDeleteBackup(t *testing.T) {
	ctx := context.Background()
	t.Run("complete job", func(t *testing.T) {
		s := newStandaloneTest(t, backup.Dir(t.TempDir()), false)
		j := completedBackup(t, s, "k")
		out, err := s.DeleteBackup(ctx, j.JobID)
		if err != nil || !out.Removed || !out.FilesDeleted || out.Cancelled || out.Pending {
			t.Fatalf("DeleteBackup = %+v, %v, want removed with its files", out, err)
		}
		if catalog, err := s.BackupCatalog(ctx); err != nil || len(catalog) != 0 {
			t.Fatalf("catalog = %+v, %v, want empty", catalog, err)
		}
		if _, err := s.BackupJob(ctx, j.JobID); !errors.Is(err, ErrBackupNotFound) {
			t.Fatalf("BackupJob after delete = %v, want ErrBackupNotFound", err)
		}
	})
	t.Run("store refuses", func(t *testing.T) {
		hook := &deleteHook{Target: backup.Dir(t.TempDir())}
		s := newStandaloneTest(t, hook, false)
		j := completedBackup(t, s, "k")
		hook.fail.Store(true)
		out, err := s.DeleteBackup(ctx, j.JobID)
		if err != nil || !out.Removed || out.FilesDeleted || out.Store == "" || out.Error == "" {
			t.Fatalf("DeleteBackup = %+v, %v, want the record removed, the files kept, and the store and error named", out, err)
		}
		if _, err := s.BackupJob(ctx, j.JobID); !errors.Is(err, ErrBackupNotFound) {
			t.Fatalf("BackupJob after delete = %v, want ErrBackupNotFound", err)
		}
	})
	t.Run("active job", func(t *testing.T) {
		s := newStandaloneTest(t, backup.Dir(t.TempDir()), true)
		if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
			t.Fatal(err)
		}
		j, err := s.StartBackup(ctx, "k")
		if err != nil {
			t.Fatal(err)
		}
		s.waitEntered(t)
		out, err := s.DeleteBackup(ctx, j.JobID)
		if err != nil || !out.Cancelled || out.Removed {
			t.Fatalf("DeleteBackup of an active job = %+v, %v, want cancelled", out, err)
		}
		s.waitJob(t, j.JobID, isState("cancelled"))
	})
}

func TestStandaloneCleanupBackoff(t *testing.T) {
	ctx := context.Background()
	hook := &deleteHook{Target: backup.Dir(t.TempDir())}
	hook.fail.Store(true)
	archive := &BackupArchive{target: hook}
	// The backups stay unconfigured, so the scheduler leaves the jobs alone and
	// the test drives each attempt.
	s := newStandaloneTest(t, hook, false)
	for _, id := range []string{"bk-backoff", "bk-recovers"} {
		s.addJob(t, deletingJob(t, id))
	}
	attempt := func(id string) BackupJob {
		t.Helper()
		j, err := s.BackupJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		s.deleteFiles(ctx, j, archive)
		j, err = s.BackupJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	within := func(got time.Time, want time.Duration) bool {
		d := time.Until(got)
		return d > want-10*time.Second && d <= want
	}

	j := attempt("bk-backoff")
	if j.CleanupFailures != 1 || j.CleanupError == "" || j.Deletion != "deleting" || !within(j.CleanupRetryAt, time.Minute) {
		t.Fatalf("after one failure: failures %d, error %q, deletion %q, retry in %v", j.CleanupFailures, j.CleanupError, j.Deletion, time.Until(j.CleanupRetryAt))
	}
	for range 6 {
		j = attempt("bk-backoff")
	}
	if j.CleanupFailures != 7 || !within(j.CleanupRetryAt, time.Hour) {
		t.Fatalf("after seven failures: failures %d, retry in %v, want 1h", j.CleanupFailures, time.Until(j.CleanupRetryAt))
	}
	if err := s.changeJob(ctx, "bk-backoff", func(j *BackupJob) error {
		j.CleanupFailingSince = time.Now().UTC().Add(-25 * time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	j = attempt("bk-backoff")
	if j.Deletion != "failed" || !j.CleanupRetryAt.IsZero() {
		t.Fatalf("after a day of failures: deletion %q, retry %v, want failed and no retry", j.Deletion, j.CleanupRetryAt)
	}
	if got := s.BackupStatus().CleanupFailed; got != 1 {
		t.Fatalf("BackupStatus().CleanupFailed = %d, want 1", got)
	}

	if j = attempt("bk-recovers"); j.CleanupFailures != 1 {
		t.Fatalf("failures = %d, want 1", j.CleanupFailures)
	}
	hook.fail.Store(false)
	j = attempt("bk-recovers")
	if j.Deletion != "deleted" || j.CleanupFailures != 0 || j.CleanupError != "" || !j.CleanupFailingSince.IsZero() || !j.CleanupRetryAt.IsZero() {
		t.Fatalf("after a success: %+v, want the counters cleared", j)
	}
}

// TestStandaloneDeletionKeepsBackupsStartable checks that deleting files does
// not occupy the slot of the one running backup.
func TestStandaloneDeletionKeepsBackupsStartable(t *testing.T) {
	ctx := context.Background()
	hook := &deleteHook{Target: backup.Dir(t.TempDir()), entered: make(chan struct{}, 1), release: make(chan struct{})}
	s := newStandaloneTest(t, hook, false)
	s.addJob(t, deletingJob(t, "bk-slow-delete"))
	if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hook.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler never started the deletion")
	}
	j, err := s.StartBackup(ctx, "during-deletion")
	if err != nil {
		t.Fatalf("StartBackup during a deletion = %v, want it accepted", err)
	}
	s.waitJob(t, j.JobID, isState("complete"))
	close(hook.release)
	s.waitJob(t, "bk-slow-delete", func(j BackupJob) bool { return j.Deletion == "deleted" })
}

// commitHold holds every Commit until release is closed, then completes it
// whether or not the context was cancelled meanwhile, as a network call that
// was already in flight does, and counts the Delete calls.
type commitHold struct {
	backup.Target
	entered chan struct{}
	release chan struct{}
	deletes atomic.Int32
}

type commitHoldWriter struct {
	backup.Writer
	hold *commitHold
}

func (h *commitHold) Create(ctx context.Context, id string) (backup.Writer, error) {
	w, err := h.Target.Create(ctx, id)
	if err != nil {
		return nil, err
	}
	return commitHoldWriter{w, h}, nil
}

func (h *commitHold) Delete(ctx context.Context, id string) error {
	h.deletes.Add(1)
	return h.Target.Delete(ctx, id)
}

func (w commitHoldWriter) Commit(ctx context.Context, m backup.Manifest) error {
	select {
	case w.hold.entered <- struct{}{}:
	default:
	}
	<-w.hold.release
	return w.Writer.Commit(context.WithoutCancel(ctx), m)
}

// TestStandaloneDeletionWaitsForTheCancelledExecution checks that the files of
// a job cancelled while it publishes are deleted only after its execution has
// returned: a Commit still in flight could otherwise write the manifest of a
// backup whose files are gone.
func TestStandaloneDeletionWaitsForTheCancelledExecution(t *testing.T) {
	ctx := context.Background()
	hook := &commitHold{Target: backup.Dir(t.TempDir()), entered: make(chan struct{}, 1), release: make(chan struct{})}
	s := newStandaloneTest(t, hook, false)
	var once sync.Once
	releaseCommit := func() { once.Do(func() { close(hook.release) }) }
	t.Cleanup(releaseCommit)
	if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
		t.Fatal(err)
	}
	j, err := s.StartBackup(ctx, "cancel-while-publishing")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-hook.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the job never reached Commit")
	}
	if err := s.CancelBackup(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.BackupJob(ctx, j.JobID); got.State != "cancelled" || got.Deletion != "deleting" {
		t.Fatalf("job = %q/%q, want cancelled and deleting", got.State, got.Deletion)
	}
	time.Sleep(2500 * time.Millisecond) // more than two scheduler ticks
	if n := hook.deletes.Load(); n != 0 {
		t.Fatalf("%d Delete calls reached the target while Commit was in flight, want none", n)
	}
	releaseCommit()
	s.waitJob(t, j.JobID, func(j BackupJob) bool { return j.Deletion == "deleted" })
	if hook.deletes.Load() == 0 {
		t.Fatal("the files were never deleted")
	}
}
