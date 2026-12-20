package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

// standaloneTest is a StandaloneBackups over a database whose Capture can be
// held, a file state and an archive on a directory target; nothing dials.
type standaloneTest struct {
	*StandaloneBackups
	state   BackupStateStore
	staging string
	// entered receives once per Capture that started; gate releases them.
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (s *standaloneTest) release() { s.once.Do(func() { close(s.gate) }) }

// openStandaloneTest opens the backups with state and staging that the caller
// may keep for a second open. A blocking capture waits for release.
func openStandaloneTest(t *testing.T, target backup.Target, state BackupStateStore, staging string, block bool) *standaloneTest {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE settings(name TEXT PRIMARY KEY, value TEXT); INSERT INTO settings VALUES ('saved', 'configuration')`); err != nil {
		t.Fatal(err)
	}
	s := &standaloneTest{state: state, staging: staging, entered: make(chan struct{}, 16), gate: make(chan struct{})}
	real := SQLiteCapture(db)
	capture := func(ctx context.Context, dst string) error {
		if block {
			s.entered <- struct{}{}
			select {
			case <-s.gate:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return real(ctx, dst)
	}
	b, err := OpenStandaloneBackups(context.Background(), StandaloneBackupConfig{Capture: capture, State: state, StagingDir: staging,
		OpenArchive: func(BackupConfig) (*BackupArchive, error) { return &BackupArchive{target: target}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	s.StandaloneBackups = b
	t.Cleanup(func() { s.release(); b.Close() })
	return s
}

func newStandaloneTest(t *testing.T, target backup.Target, block bool) *standaloneTest {
	t.Helper()
	return openStandaloneTest(t, target, FileBackupState(filepath.Join(t.TempDir(), "state.json")), t.TempDir(), block)
}

func standaloneWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (s *standaloneTest) waitJob(t *testing.T, id string, cond func(BackupJob) bool) BackupJob {
	t.Helper()
	var j BackupJob
	standaloneWait(t, "job "+id, func() bool {
		var err error
		j, err = s.BackupJob(context.Background(), id)
		return err == nil && cond(j)
	})
	return j
}

func (s *standaloneTest) waitIdle(t *testing.T) {
	t.Helper()
	standaloneWait(t, "no active job", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.activeID == ""
	})
}

func (s *standaloneTest) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-s.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("capture never started")
	}
}

func isState(state string) func(BackupJob) bool {
	return func(j BackupJob) bool { return j.State == state }
}

// addJob puts a job into the state as an earlier process left it.
func (s *standaloneTest) addJob(t *testing.T, j BackupJob) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.st
	next.Jobs = append(append([]standaloneJob(nil), s.st.Jobs...), standaloneJob{Job: j})
	if err := s.saveLocked(context.Background(), next); err != nil {
		t.Fatal(err)
	}
}

// publishingJob is a job that a process lost while it was publishing.
func publishingJob(t *testing.T, id string, enqueued time.Time) BackupJob {
	t.Helper()
	cfg, err := NormalizeBackupConfig(runtimeBackupConfig())
	if err != nil {
		t.Fatal(err)
	}
	p := standalonePolicy(cfg)
	return BackupJob{JobID: id, ClusterID: "embedded-test", PolicyID: p.PolicyID, Kind: "manual", State: "publishing", Generation: 1, WorkerNodeID: "embedded", EnqueuedAt: enqueued, Deadline: enqueued.Add(time.Hour), Policy: p, Manifest: json.RawMessage(`{}`), ManifestDigest: digestBytes([]byte(`{}`))}
}

func TestStandaloneBackupsLoadsVersion1State(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("testdata/standalone_state_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		ClusterID string `json:"cluster_id"`
		Jobs      []struct {
			Job json.RawMessage `json:"job"`
			Key string          `json:"idempotency_key"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	const doneID, copyingID = "bk-00000000000000000000000000000001", "bk-00000000000000000000000000000002"
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staging, copyingID), 0o700); err != nil {
		t.Fatal(err)
	}
	s := openStandaloneTest(t, backup.Dir(t.TempDir()), FileBackupState(statePath), staging, false)

	done, err := s.BackupJob(ctx, doneID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(done)
	if err != nil {
		t.Fatal(err)
	}
	var want, gotDoc any
	if err := json.Unmarshal(fixture.Jobs[0].Job, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &gotDoc); err != nil {
		t.Fatal(err)
	}
	wantRaw, _ := json.Marshal(want)
	gotRaw, _ := json.Marshal(gotDoc)
	if string(wantRaw) != string(gotRaw) {
		t.Fatalf("complete job changed:\n got %s\nwant %s", gotRaw, wantRaw)
	}
	cut, err := s.BackupJob(ctx, copyingID)
	if err != nil || cut.State != "failed" || cut.ErrorClass != "process_restarted" {
		t.Fatalf("interrupted job = %q/%q, %v, want failed/process_restarted", cut.State, cut.ErrorClass, err)
	}
	if _, err := os.Stat(filepath.Join(staging, copyingID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace of the interrupted job remains: %v", err)
	}
	again, err := s.StartBackup(ctx, fixture.Jobs[0].Key)
	if err != nil || again.JobID != doneID {
		t.Fatalf("StartBackup with the fixture key = %q, %v, want %s", again.JobID, err, doneID)
	}
	saved, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version   int    `json:"version"`
		ClusterID string `json:"cluster_id"`
	}
	if err := json.Unmarshal(saved, &doc); err != nil || doc.Version != 1 || doc.ClusterID != fixture.ClusterID {
		t.Fatalf("saved state = %+v, %v, want version 1 and cluster %s", doc, err, fixture.ClusterID)
	}

	v2 := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(v2, []byte(`{"version":2,"cluster_id":"embedded-x","jobs":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := OpenStandaloneBackups(ctx, StandaloneBackupConfig{Capture: func(context.Context, string) error { return nil }, State: FileBackupState(v2), StagingDir: t.TempDir()}); err == nil {
		b.Close()
		t.Fatal("a version 2 state opened")
	}
}

func TestStandaloneBackupCompletes(t *testing.T) {
	ctx := context.Background()
	s := newStandaloneTest(t, backup.Dir(t.TempDir()), true)
	if _, err := s.StartBackup(ctx, "no-target"); !errors.Is(err, ErrBackupDisabled) {
		t.Fatalf("StartBackup without a target = %v, want ErrBackupDisabled", err)
	}
	if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
		t.Fatal(err)
	}
	j, err := s.StartBackup(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	s.waitEntered(t)
	if _, err := s.StartBackup(ctx, "second"); !errors.Is(err, ErrBackupQueueFull) {
		t.Fatalf("StartBackup during a running job = %v, want ErrBackupQueueFull", err)
	}
	s.release()
	got := s.waitJob(t, j.JobID, isState("complete"))
	if got.Error != "" || got.ErrorClass != "" {
		t.Fatalf("complete job carries an error: %+v", got)
	}
	catalog, err := s.BackupCatalog(ctx)
	if err != nil || len(catalog) != 1 || catalog[0].BackupID != j.JobID {
		t.Fatalf("catalog = %+v, %v, want the one backup", catalog, err)
	}
	standaloneWait(t, "workspace removal", func() bool {
		_, err := os.Stat(filepath.Join(s.staging, j.JobID))
		return errors.Is(err, os.ErrNotExist)
	})
}

func TestStandaloneBackupCancelAndRestart(t *testing.T) {
	ctx := context.Background()
	s := newStandaloneTest(t, backup.Dir(t.TempDir()), true)
	if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
		t.Fatal(err)
	}
	j, err := s.StartBackup(ctx, "to-cancel")
	if err != nil {
		t.Fatal(err)
	}
	s.waitEntered(t)
	other := runtimeBackupConfig()
	other.S3 = "s3://private/other"
	if err := s.ConfigureBackup(ctx, other); !errors.Is(err, ErrBackupConflict) {
		t.Fatalf("ConfigureBackup to another target during a job = %v, want ErrBackupConflict", err)
	}
	if err := s.CancelBackup(ctx, j.JobID); err != nil {
		t.Fatal(err)
	}
	got := s.waitJob(t, j.JobID, isState("cancelled"))
	if got.ErrorClass != "cancelled" {
		t.Fatalf("cancelled job class = %q", got.ErrorClass)
	}
	s.waitIdle(t)
	if catalog, err := s.BackupCatalog(ctx); err != nil || len(catalog) != 0 {
		t.Fatalf("catalog after cancellation = %+v, %v, want empty", catalog, err)
	}
}

// listGate fails List until it is opened, as an archive that cannot be reached.
type listGate struct {
	backup.Target
	open atomic.Bool
}

func (g *listGate) List(ctx context.Context) ([]backup.Manifest, error) {
	if !g.open.Load() {
		return nil, errors.New("archive unreachable")
	}
	return g.Target.List(ctx)
}

func TestStandaloneBackupReconcilesLostPublish(t *testing.T) {
	ctx := context.Background()
	t.Run("lost commit response", func(t *testing.T) {
		gate := &listGate{Target: backup.Dir(t.TempDir())}
		s := newStandaloneTest(t, lostCommitTarget{gate}, false)
		if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
			t.Fatal(err)
		}
		j, err := s.StartBackup(ctx, "lost")
		if err != nil {
			t.Fatal(err)
		}
		s.waitJob(t, j.JobID, isState("publishing"))
		s.waitIdle(t)
		time.Sleep(1500 * time.Millisecond) // more than one scheduler tick
		if got, _ := s.BackupJob(ctx, j.JobID); got.State != "publishing" {
			t.Fatalf("job = %q while the archive is unreachable, want publishing", got.State)
		}
		gate.open.Store(true)
		s.waitJob(t, j.JobID, isState("complete"))
		if catalog, err := s.BackupCatalog(ctx); err != nil || len(catalog) != 1 || catalog[0].BackupID != j.JobID {
			t.Fatalf("catalog = %+v, %v", catalog, err)
		}
	})
	t.Run("no manifest", func(t *testing.T) {
		s := newStandaloneTest(t, backup.Dir(t.TempDir()), false)
		s.addJob(t, publishingJob(t, "bk-nomanifest", time.Now().UTC()))
		if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
			t.Fatal(err)
		}
		got := s.waitJob(t, "bk-nomanifest", isState("failed"))
		if got.ErrorClass != "publication_not_found" {
			t.Fatalf("class = %q, want publication_not_found", got.ErrorClass)
		}
	})
	t.Run("past the publication deadline", func(t *testing.T) {
		s := newStandaloneTest(t, backup.Dir(t.TempDir()), false)
		s.addJob(t, publishingJob(t, "bk-overdue", time.Now().UTC().Add(-3*time.Hour)))
		if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
			t.Fatal(err)
		}
		got := s.waitJob(t, "bk-overdue", isState("failed"))
		if got.ErrorClass != "publication_deadline" || !got.PublicationResolved || (got.Deletion != "deleting" && got.Deletion != "deleted") {
			t.Fatalf("overdue publication: class %q resolved %v deletion %q", got.ErrorClass, got.PublicationResolved, got.Deletion)
		}
	})
}

// seedCursor moves the schedule cursor back, as a process that was down for
// three slots would find it.
func (s *standaloneTest) seedCursor(t *testing.T, cursor time.Time, skipped uint64) {
	t.Helper()
	s.mu.Lock()
	next := s.st
	next.Policy.Cursor, next.Policy.SkippedSlots = cursor, skipped
	err := s.saveLocked(context.Background(), next)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.signal()
}

func (s *standaloneTest) policy() BackupPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Policy
}

func (s *standaloneTest) scheduledJobs() []BackupJob {
	jobs, _ := s.BackupJobs(context.Background())
	var out []BackupJob
	for _, j := range jobs {
		if j.Kind == "scheduled" {
			out = append(out, j)
		}
	}
	return out
}

func TestStandaloneBackupScheduleCoalesces(t *testing.T) {
	ctx := context.Background()
	cfg := runtimeBackupConfig()
	cfg.Schedule = "0 * * * *"
	// The cursor sits just before three passed slots: two hours ago, one hour
	// ago and the current hour.
	first := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	cursor := first.Add(-time.Nanosecond)
	latest := first.Add(2 * time.Hour)

	t.Run("idle", func(t *testing.T) {
		s := newStandaloneTest(t, backup.Dir(t.TempDir()), true)
		if err := s.ConfigureBackup(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		// Four slots were already skipped before this outage; the job carries
		// them and the two it skips now, and the policy counter starts over.
		s.seedCursor(t, cursor, 4)
		s.waitEntered(t)
		jobs := s.scheduledJobs()
		if len(jobs) != 1 || !jobs[0].Slot.Equal(latest) || jobs[0].SkippedSlots != 6 || !s.policy().Cursor.Equal(latest) || s.policy().SkippedSlots != 0 {
			t.Fatalf("scheduled jobs %+v, policy %+v, want one job on the latest slot %s carrying 6 skipped and a reset counter", jobs, s.policy(), latest)
		}
		s.release()
		s.waitJob(t, jobs[0].JobID, isState("complete"))
		time.Sleep(2500 * time.Millisecond) // more than two scheduler ticks
		if n := len(s.scheduledJobs()); n != 1 {
			t.Fatalf("%d scheduled jobs after the release, want 1", n)
		}
	})
	t.Run("busy", func(t *testing.T) {
		s := newStandaloneTest(t, backup.Dir(t.TempDir()), true)
		if err := s.ConfigureBackup(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		manual, err := s.StartBackup(ctx, "manual")
		if err != nil {
			t.Fatal(err)
		}
		s.waitEntered(t)
		s.seedCursor(t, cursor, 1)
		standaloneWait(t, "the skipped slots", func() bool { return s.policy().SkippedSlots == 4 })
		if !s.policy().Cursor.Equal(latest) || len(s.scheduledJobs()) != 0 {
			t.Fatalf("cursor %s, scheduled %+v, want the cursor at %s and no scheduled job", s.policy().Cursor, s.scheduledJobs(), latest)
		}
		s.release()
		s.waitJob(t, manual.JobID, isState("complete"))
		time.Sleep(2500 * time.Millisecond)
		if n := len(s.scheduledJobs()); n != 0 {
			t.Fatalf("%d scheduled jobs after the release, want none", n)
		}
	})
}

// TestStandaloneBackupRoundTrip takes a backup over HTTP and restores it.
func TestStandaloneBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	archiveDir := t.TempDir()
	s := newStandaloneTest(t, backup.Dir(archiveDir), false)
	if err := s.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(s, nil, nil)
	serve := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if method == http.MethodPost {
			req.Header.Set("Idempotency-Key", "round-trip")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := serve(http.MethodPost, "/backups")
	var job BackupJob
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &job) != nil {
		t.Fatalf("POST /backups = %d %s", rec.Code, rec.Body.String())
	}
	standaloneWait(t, "the backup to complete", func() bool {
		var got BackupJob
		rec := serve(http.MethodGet, "/backups/"+job.JobID)
		return rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &got) == nil && got.State == "complete"
	})
	var catalog []Manifest
	if rec := serve(http.MethodGet, "/backups"); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &catalog) != nil || len(catalog) != 1 {
		t.Fatalf("GET /backups = %d %s, want one backup", rec.Code, rec.Body.String())
	}
	path := filepath.Join(t.TempDir(), "restored.db")
	if err := RestoreFile(ctx, archiveDir, "SQLRAFT_BACKUP_S3_", path, nil); err != nil {
		t.Fatal(err)
	}
	if got := restoredSetting(t, path); got != "configuration" {
		t.Fatalf("restored row = %q, want the captured one", got)
	}
}

func TestStandalonePruneHourlyWhenIdle(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		last time.Time
		want bool
	}{
		{time.Time{}, true},
		{now.Add(-time.Minute), false},
		{now.Add(-59 * time.Minute), false},
		{now.Add(-time.Hour), true},
	} {
		if got := pruneDue(c.last, now); got != c.want {
			t.Errorf("pruneDue(%v ago) = %v, want %v", now.Sub(c.last), got, c.want)
		}
	}
}

// The database in a standalone backup is backup.db, or <Name>.db when the
// application names itself; RestoreFile restores either.
func TestStandaloneBackupFileName(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ name, file string }{{"", "backup.db"}, {"notes", "notes.db"}} {
		db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "live.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`CREATE TABLE settings(name TEXT PRIMARY KEY, value TEXT); INSERT INTO settings VALUES ('saved', 'configuration')`); err != nil {
			t.Fatal(err)
		}
		archive := t.TempDir()
		b, err := OpenStandaloneBackups(ctx, StandaloneBackupConfig{Name: c.name, Capture: SQLiteCapture(db),
			State: FileBackupState(filepath.Join(t.TempDir(), "state.json")), StagingDir: t.TempDir(),
			OpenArchive: func(BackupConfig) (*BackupArchive, error) { return NewDirArchive(archive), nil }})
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		s := &standaloneTest{StandaloneBackups: b}
		if err := b.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
			t.Fatal(err)
		}
		j, err := b.StartBackup(ctx, "named")
		if err != nil {
			t.Fatal(err)
		}
		s.waitJob(t, j.JobID, isState("complete"))
		catalog, err := b.BackupCatalog(ctx)
		if err != nil || len(catalog) != 1 || len(catalog[0].Files) != 1 {
			t.Fatalf("catalog = %+v, %v", catalog, err)
		}
		if f := catalog[0].Files[0]; f.Name != c.file || f.Database != strings.TrimSuffix(c.file, ".db") {
			t.Fatalf("Name %q: file %q of database %q, want %s", c.name, f.Name, f.Database, c.file)
		}
		path := filepath.Join(t.TempDir(), "restored.db")
		if err := RestoreFile(ctx, archive, "SQLRAFT_BACKUP_S3_", path, nil); err != nil {
			t.Fatal(err)
		}
		if got := restoredSetting(t, path); got != "configuration" {
			t.Fatalf("restored row = %q", got)
		}
	}
	if _, err := OpenStandaloneBackups(ctx, StandaloneBackupConfig{Name: "../x", Capture: func(context.Context, string) error { return nil },
		State: FileBackupState(filepath.Join(t.TempDir(), "state.json")), StagingDir: t.TempDir()}); err == nil {
		t.Fatal("Name ../x accepted")
	}
}

// A backup records the index that CapturedIndex reads from the copy as its manifest's AppliedIndex; a backup with no
// CapturedIndex records 0, and one whose CapturedIndex fails is a failed capture that publishes nothing.
func TestStandaloneBackupRecordsIndex(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		read    func(context.Context, string) (uint64, error)
		want    uint64
		failure string
	}{
		"index":   {func(_ context.Context, path string) (uint64, error) { return uint64(len(path)) + 41, nil }, 0, ""},
		"none":    {nil, 0, ""},
		"failing": {func(context.Context, string) (uint64, error) { return 0, errors.New("no index") }, 0, "capture_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "live.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE settings(name TEXT)`); err != nil {
				t.Fatal(err)
			}
			var copied string // the path CapturedIndex was given
			var read func(context.Context, string) (uint64, error)
			if tc.read != nil {
				read = func(ctx context.Context, path string) (uint64, error) {
					copied = path
					if _, err := os.Stat(path); err != nil {
						t.Errorf("the copy is not at %s when its index is read: %v", path, err)
					}
					return tc.read(ctx, path)
				}
			}
			target := backup.Dir(t.TempDir())
			b, err := OpenStandaloneBackups(ctx, StandaloneBackupConfig{Capture: SQLiteCapture(db), CapturedIndex: read,
				State: FileBackupState(filepath.Join(t.TempDir(), "state.json")), StagingDir: t.TempDir(),
				OpenArchive: func(BackupConfig) (*BackupArchive, error) { return &BackupArchive{target: target}, nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if err := b.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
				t.Fatal(err)
			}
			j, err := b.StartBackup(ctx, "k")
			if err != nil {
				t.Fatal(err)
			}
			state := "complete"
			if tc.failure != "" {
				state = "failed"
			}
			done := (&standaloneTest{StandaloneBackups: b}).waitJob(t, j.JobID, isState(state))
			catalog, err := b.BackupCatalog(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.failure != "" {
				if done.ErrorClass != tc.failure || len(catalog) != 0 {
					t.Fatalf("job %q, %d backups published; want %s and none", done.ErrorClass, len(catalog), tc.failure)
				}
				return
			}
			want := tc.want
			if tc.read != nil {
				want = uint64(len(copied)) + 41
			}
			if len(catalog) != 1 || catalog[0].AppliedIndex != want {
				t.Fatalf("catalog %+v, want one backup at index %d", catalog, want)
			}
		})
	}
}

// publishTestBase publishes a base into archive that claims to be captured at created and to hold index.
func publishTestBase(t *testing.T, archive *BackupArchive, source string, id string, created time.Time, index uint64) {
	t.Helper()
	publishHistoryBase(t, archive, source, id, created, index, "h")
}

// publishHistoryBase publishes a base that belongs to the change log history.
func publishHistoryBase(t *testing.T, archive *BackupArchive, source string, id string, created time.Time, index uint64, history string) {
	t.Helper()
	m := Manifest{BackupID: id, JobID: id, AppliedIndex: index, History: history, CreatedAt: created, CapturedAt: created, Files: []ManifestFile{{Name: "pg.db", Database: "pg"}}}
	if _, err := archive.PublishSQLite(context.Background(), source, m, nil); err != nil {
		t.Fatal(err)
	}
}

func catalogIDs(t *testing.T, archive *BackupArchive) []string {
	t.Helper()
	catalog, err := archive.Catalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range catalog {
		ids = append(ids, m.BackupID)
	}
	return ids
}

func sqliteSource(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (a)`); err != nil {
		t.Fatal(err)
	}
	return path
}

// A backup records the history that CapturedHistory reads from the copy as its manifest's History, and one whose
// CapturedHistory fails is a failed capture that publishes nothing.
func TestStandaloneBackupRecordsHistory(t *testing.T) {
	ctx := context.Background()
	for name, fail := range map[string]bool{"history": false, "failing": true} {
		t.Run(name, func(t *testing.T) {
			target := backup.Dir(t.TempDir())
			b, err := OpenStandaloneBackups(ctx, StandaloneBackupConfig{Capture: func(_ context.Context, dst string) error { return copyFile(sqliteSource(t), dst) },
				CapturedHistory: func(context.Context, string) (string, error) {
					if fail {
						return "", errors.New("no history")
					}
					return "abc123", nil
				},
				State: FileBackupState(filepath.Join(t.TempDir(), "state.json")), StagingDir: t.TempDir(),
				OpenArchive: func(BackupConfig) (*BackupArchive, error) { return &BackupArchive{target: target}, nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			if err := b.ConfigureBackup(ctx, runtimeBackupConfig()); err != nil {
				t.Fatal(err)
			}
			j, err := b.StartBackup(ctx, "k")
			if err != nil {
				t.Fatal(err)
			}
			state := "complete"
			if fail {
				state = "failed"
			}
			(&standaloneTest{StandaloneBackups: b}).waitJob(t, j.JobID, isState(state))
			catalog, err := b.BackupCatalog(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if fail && len(catalog) != 0 || !fail && (len(catalog) != 1 || catalog[0].History != "abc123") {
				t.Fatalf("catalog %+v, want %s", catalog, map[bool]string{false: "one backup of the history abc123", true: "no backup"}[fail])
			}
		})
	}
}

// With the S3 stream on, retention keeps every base of the last days, the newest base before them, and one base per
// month for the last months; it does not count bases, and it returns, for each change log history of the bases that a
// restore of a point in the window starts from, the index that its segments need from: a history that only a monthly
// base belongs to is not in it. The months are simulated with a clock past a year.
func TestStandaloneStreamRetention(t *testing.T) {
	ctx := context.Background()
	archive := NewDirArchive(t.TempDir())
	source := sqliteSource(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var index uint64
	publish := func(id string, created time.Time) {
		index += 10
		publishTestBase(t, archive, source, id, created, index)
	}
	for m := time.Date(2025, 11, 10, 3, 0, 0, 0, time.UTC); !m.After(now); m = m.AddDate(0, 1, 0) {
		publish("m-"+m.Format("2006-01"), m) // 14 bases, one on the 10th of each month
	}
	publishHistoryBase(t, archive, source, "m-other", time.Date(2025, 12, 11, 3, 0, 0, 0, time.UTC), 5, "other") // a monthly base of another history
	for _, day := range []int{18, 19, 20} {
		publish(fmt.Sprintf("d-%d", day), time.Date(2026, 12, day, 3, 0, 0, 0, time.UTC))
	}
	idx := map[string]uint64{}
	catalog, err := archive.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range catalog {
		idx[m.BackupID] = m.AppliedIndex
	}

	start, err := archive.pruneStream(ctx, 3, 12, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, id := range catalogIDs(t, archive) {
		got[id] = true
	}
	want := []string{"d-18", "d-19", "d-20", "m-2026-12", "m-2026-11", "m-2026-10", "m-2026-09", "m-2026-08", "m-2026-07", "m-2026-06", "m-2026-05", "m-2026-04", "m-2026-03", "m-2026-02", "m-2026-01"}
	if len(got) != len(want) {
		t.Fatalf("kept %d bases %v, want %d", len(got), catalogIDs(t, archive), len(want))
	}
	for _, id := range want {
		if !got[id] {
			t.Errorf("base %s was deleted", id)
		}
	}
	if len(start) != 1 || start["h"] != idx["m-2026-12"] {
		t.Fatalf("segments are needed from %v, want only history h from index %d: the base of 10 December starts the window", start, idx["m-2026-12"])
	}

	// With every base inside the window the oldest of them starts it; with none there is nothing to start from.
	inWindow := NewDirArchive(t.TempDir())
	publishTestBase(t, inWindow, source, "a", now.Add(-48*time.Hour), 7)
	publishTestBase(t, inWindow, source, "b", now.Add(-time.Hour), 9)
	publishHistoryBase(t, inWindow, source, "c", now.Add(-time.Hour), 3, "x")
	if start, err := inWindow.pruneStream(ctx, 3, 0, now); err != nil || len(start) != 2 || start["h"] != 7 || start["x"] != 3 || len(catalogIDs(t, inWindow)) != 3 {
		t.Fatalf("bases in the window: start %v, %v, bases %v; want h from 7, x from 3 and all kept", start, err, catalogIDs(t, inWindow))
	}
	if start, err := NewDirArchive(t.TempDir()).pruneStream(ctx, 3, 12, now); err != nil || len(start) != 0 {
		t.Fatalf("no base: start %v, %v; want none", start, err)
	}
	if _, err := archive.pruneStream(ctx, 0, 0, now); err == nil {
		t.Fatal("a window of 0 days is accepted")
	}
}

// The prune pass after a backup calls PruneSegments with the index each history's window starts from, and keeps the bases by
// days even where Retain would drop them; without PruneSegments Retain applies.
func TestStandalonePrunePassWithStream(t *testing.T) {
	ctx := context.Background()
	for name, withStream := range map[string]bool{"stream": true, "count": false} {
		t.Run(name, func(t *testing.T) {
			archive := NewDirArchive(t.TempDir())
			source := sqliteSource(t)
			publishTestBase(t, archive, source, "old", time.Now().Add(-30*24*time.Hour), 5)
			publishTestBase(t, archive, source, "recent", time.Now().Add(-24*time.Hour), 8)
			upto := make(chan map[string]uint64, 4)
			cfg := StandaloneBackupConfig{Capture: func(ctx context.Context, dst string) error { return copyFile(source, dst) },
				CapturedIndex:   func(context.Context, string) (uint64, error) { return 77, nil },
				CapturedHistory: func(context.Context, string) (string, error) { return "h", nil },
				State:           FileBackupState(filepath.Join(t.TempDir(), "state.json")), StagingDir: t.TempDir(),
				OpenArchive: func(BackupConfig) (*BackupArchive, error) { return archive, nil }}
			if withStream {
				cfg.PruneSegments = func(_ context.Context, keep map[string]uint64) error { upto <- keep; return nil }
			}
			b, err := OpenStandaloneBackups(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			bc := runtimeBackupConfig()
			bc.Retain, bc.MaxDays, bc.Months = 1, 7, -1
			if err := b.ConfigureBackup(ctx, bc); err != nil {
				t.Fatal(err)
			}
			j, err := b.StartBackup(ctx, "k")
			if err != nil {
				t.Fatal(err)
			}
			(&standaloneTest{StandaloneBackups: b}).waitJob(t, j.JobID, isState("complete"))
			if !withStream {
				standaloneWait(t, "the count prune", func() bool { return len(catalogIDs(t, archive)) == 1 })
				return
			}
			select {
			case keep := <-upto:
				if len(keep) != 1 || keep["h"] != 5 {
					t.Fatalf("segments kept from %v, want history h from 5: the base before the window", keep)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("PruneSegments was not called")
			}
			if ids := catalogIDs(t, archive); len(ids) != 3 {
				t.Fatalf("bases %v, want the one before the window and the two inside it", ids)
			}
		})
	}
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o600)
}
