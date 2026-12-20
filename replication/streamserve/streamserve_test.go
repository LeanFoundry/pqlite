package streamserve

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pqserver "github.com/LeanFoundry/pqlite/server"
	"github.com/jackc/pgx/v5"

	"github.com/LeanFoundry/pqlite/replication/backups"
	"github.com/LeanFoundry/pqlite/replication/stream"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func httpStatus(t *testing.T, method, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The standalone backups of a one-node server read the index that a copy holds, so that a restore knows which
// segments of the S3 stream to apply after the base.
func TestStandaloneConfigReadsCopiedIndex(t *testing.T) {
	if err := pqserver.InitProcess(""); err != nil { // pqlite's SQLite setup must come before any other SQLite open
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "copy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE _pqlite_applied (k INTEGER PRIMARY KEY CHECK (k = 0), applied INTEGER NOT NULL); INSERT INTO _pqlite_applied VALUES (0, 41)`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	cfg := standaloneConfig(nil, t.TempDir(), nil)
	if cfg.CapturedIndex == nil || cfg.CapturedHistory == nil {
		t.Fatal("the standalone backups do not read the index and the history of a copy")
	}
	if idx, err := cfg.CapturedIndex(context.Background(), path); err != nil || idx != 41 {
		t.Fatalf("index of the copy %d, %v; want 41", idx, err)
	}
}

type fakeWire struct {
	need func(string, string, uint64)
	base func(context.Context, string) (uint64, bool, error)
}

func (f *fakeWire) OnNeedBase(g func(string, string, uint64)) { f.need = g }
func (f *fakeWire) SetBaseIndex(g func(context.Context, string) (uint64, bool, error)) {
	f.base = g
}

type fakeBases struct {
	keys    []string
	catalog []backups.Manifest
	err     error
	state   map[string]string // the state of the job that a key already has
}

func (f *fakeBases) StartBackup(_ context.Context, key string) (backups.BackupJob, error) {
	f.keys = append(f.keys, key)
	return backups.BackupJob{State: f.state[key]}, f.err
}
func (f *fakeBases) BackupCatalog(context.Context) ([]backups.Manifest, error) { return f.catalog, nil }

// A start that finds a failed or cancelled job under its key starts the base again under a key with an attempt number,
// so that a request that the stream keeps making is not stuck on the failure; a job that is queued, running or
// complete under the key is left alone.
func TestFeedBasesRetriesFailedJob(t *testing.T) {
	var w fakeWire
	b := &fakeBases{state: map[string]string{
		"s3-stream-gap-aaaaaaaa-40":   "failed",
		"s3-stream-gap-aaaaaaaa-40-1": "cancelled",
		"s3-stream-gap-aaaaaaaa-40-2": "running",
		"s3-stream-start-aaaaaaaa-0":  "complete",
	}}
	feedBases(context.Background(), &w, b)
	w.need("gap", "aaaaaaaa11", 40)
	w.need("start", "aaaaaaaa11", 0)
	if want := []string{"s3-stream-gap-aaaaaaaa-40", "s3-stream-gap-aaaaaaaa-40-1", "s3-stream-gap-aaaaaaaa-40-2", "s3-stream-start-aaaaaaaa-0"}; strings.Join(b.keys, " ") != strings.Join(want, " ") {
		t.Fatalf("started with keys %v, want %v", b.keys, want)
	}
}

// The S3 stream starts a base with a key that names the need and the history, and reads the newest base index of a
// history from the catalog: another history's bases do not count.
func TestFeedBases(t *testing.T) {
	var w fakeWire
	b := &fakeBases{catalog: []backups.Manifest{{AppliedIndex: 5, History: "aaaaaaaa11"}, {AppliedIndex: 12, History: "aaaaaaaa11"}, {AppliedIndex: 9, History: "aaaaaaaa11"}, {AppliedIndex: 30, History: "bbbbbbbb22"}, {AppliedIndex: 3}}}
	feedBases(context.Background(), &w, b)
	if got, ok, err := w.base(context.Background(), "aaaaaaaa11"); err != nil || !ok || got != 12 {
		t.Fatalf("newest base index %d (%v), %v; want 12", got, ok, err)
	}
	if _, ok, _ := w.base(context.Background(), "cccccccc33"); ok {
		t.Fatal("a base of a history with none in the catalog")
	}
	b.catalog = nil
	if got, ok, _ := w.base(context.Background(), "aaaaaaaa11"); got != 0 || ok {
		t.Fatalf("newest base index %d (%v) with no base; want 0, false", got, ok)
	}
	w.need("size", "aaaaaaaa11", 12)
	w.need("size", "aaaaaaaa11", 12)
	w.need("gap", "aaaaaaaa11", 40)
	w.need("start", "bbbbbbbb22", 0)
	if want := []string{"s3-stream-size-aaaaaaaa-12", "s3-stream-size-aaaaaaaa-12", "s3-stream-gap-aaaaaaaa-40", "s3-stream-start-bbbbbbbb-0"}; strings.Join(b.keys, " ") != strings.Join(want, " ") {
		t.Fatalf("started with keys %v, want %v", b.keys, want)
	}
	b.err = backups.ErrBackupQueueFull // a backup is running: nothing to log or fail
	w.need("size", "aaaaaaaa11", 12)
}

// Retention by days and months, and the deletion of segments, are on exactly when the S3 stream is.
func TestSegmentPruner(t *testing.T) {
	var s *stream.StreamNode // never called: the pruner is only made
	for _, tc := range []struct {
		cfg backups.BackupConfig
		on  bool
	}{
		{backups.BackupConfig{S3: "s3://b/p", StreamInterval: time.Minute}, true},
		{backups.BackupConfig{S3: "s3://b/p"}, false},
		{backups.BackupConfig{StreamInterval: time.Minute}, false},
	} {
		if got := segmentPruner(tc.cfg, s) != nil; got != tc.on {
			t.Errorf("%+v: pruner %v, want %v", tc.cfg, got, tc.on)
		}
	}
	prune := func(context.Context, map[string]uint64) error { return nil }
	if standaloneConfig(nil, t.TempDir(), prune).PruneSegments == nil {
		t.Error("the standalone backups do not get the pruner")
	}
}

// A promoted node whose backups do not open keeps trying: the failure is in /status as backups_error and in /metrics as
// pqlite_backup_open_failed 1 until an attempt succeeds, which clears both; a stop ends the attempts.
func TestOpenBackupsRetries(t *testing.T) {
	n, err := stream.Open(context.Background(), stream.Config{DataDir: t.TempDir(), Database: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	admin := http.StripPrefix("/admin/v1", n.AdminHandler())
	seen := func() (string, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		admin.ServeHTTP(rec, httptest.NewRequest("GET", "/admin/v1/status", nil))
		var st struct {
			BackupsError string `json:"backups_error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		rec = httptest.NewRecorder()
		n.HealthHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if v, ok := strings.CutPrefix(line, "pqlite_backup_open_failed "); ok {
				return st.BackupsError, v
			}
		}
		t.Fatalf("/metrics has no pqlite_backup_open_failed:\n%s", rec.Body.String())
		return "", ""
	}

	attempts, failing := 0, 2
	var sawErr, sawMetric []string
	open := func() error {
		attempts++
		e, m := seen() // what the status says before this attempt
		sawErr, sawMetric = append(sawErr, e), append(sawMetric, m)
		if attempts <= failing {
			return errors.New("disk full")
		}
		return nil
	}
	if e, m := seen(); e != "" || m != "0" {
		t.Fatalf("before the first attempt: backups_error %q, metric %q; want none and 0", e, m)
	}
	openBackups(make(chan struct{}), n, open, time.Millisecond, 4*time.Millisecond)
	if attempts != 3 {
		t.Fatalf("%d attempts, want 3", attempts)
	}
	if got, want := strings.Join(sawErr, "|"), "|disk full|disk full"; got != want {
		t.Fatalf("backups_error before each attempt %q, want %q", got, want)
	}
	if got, want := strings.Join(sawMetric, "|"), "0|1|1"; got != want {
		t.Fatalf("metric before each attempt %q, want %q", got, want)
	}
	if e, m := seen(); e != "" || m != "0" {
		t.Fatalf("after success: backups_error %q, metric %q; want none and 0", e, m)
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		openBackups(stop, n, func() error { return errors.New("still full") }, time.Millisecond, 4*time.Millisecond)
		close(done)
	}()
	for dl := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if e, m := seen(); e == "still full" && m == "1" {
			break
		} else if time.Now().After(dl) {
			t.Fatalf("backups_error %q, metric %q; want still full and 1", e, m)
		}
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("openBackups did not return after the stop")
	}
}

// A primary at start whose backups do not open still serves, and keeps trying as a promoted replica does: the error is
// in the status until an attempt succeeds.
func TestRunPrimaryRetriesBackupsOpen(t *testing.T) {
	dataDir := t.TempDir()
	blocker := filepath.Join(dataDir, "backup-standalone")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil { // the backups cannot make their directory
		t.Fatal(err)
	}
	bc, err := backups.NormalizeBackupConfig(backups.BackupConfig{S3: "s3://bucket/prefix", Endpoint: "http://127.0.0.1:1", Region: "us-east-1",
		AccessKey: "key", SecretKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Stream: stream.Config{DataDir: dataDir, Database: "pg", PQLiteSettings: map[string]string{"pqlite.memory_limit": "64MB"}},
		Backup: bc,
	}
	pg, admin := listen(t), listen(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, pg, admin) }()

	adminURL := "http://" + admin.Addr().String() + "/admin/v1/"
	waitFor := func(what string, ok func(code int, body string) bool, url string) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			select {
			case err := <-done:
				t.Fatalf("Run returned while waiting for %s: %v", what, err)
			default:
			}
			if code, body := httpStatus(t, "GET", url); ok(code, body) {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("%s: %d %s", what, code, body)
			}
		}
	}
	waitFor("backups_error in the status", func(code int, body string) bool {
		return code == 200 && strings.Contains(body, `"backups_error"`)
	}, adminURL+"status")
	conn, err := pgx.Connect(ctx, "postgres://postgres@"+pg.Addr().String()+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatalf("the primary does not serve while its backups fail: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE t (id int)`); err != nil {
		t.Fatalf("a write while the backups fail: %v", err)
	}
	conn.Close(ctx)

	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	waitFor("the backups after the cause is gone", func(code int, _ string) bool { return code == 200 }, adminURL+"backups/status")
	waitFor("no backups_error after the open", func(code int, body string) bool {
		return code == 200 && !strings.Contains(body, `"backups_error"`)
	}, adminURL+"status")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after cancel: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
