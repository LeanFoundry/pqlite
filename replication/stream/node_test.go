package stream

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// streamConnect serves PostgreSQL clients from s on a free port and connects one.
func streamConnect(t *testing.T, s *StreamNode) *pgx.Conn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.ServePG(ln)
	c, err := pgx.Connect(context.Background(), "postgres://postgres@"+ln.Addr().String()+"/postgres?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

// With Config.Auth "scram-sha-256" a primary refuses a wrong password and accepts the right one, for the user
// of Config.User, and its server reports Config.Version. The test runs in a process of its own.
func TestStreamPrimaryScramAuth(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := Open(ctx, Config{DataDir: t.TempDir(), Database: "pg", User: "alice", Password: "s3cret", Auth: "scram-sha-256", Version: "9.9.9-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.ServePG(ln)
	url := func(user, password string) string {
		return "postgres://" + user + ":" + password + "@" + ln.Addr().String() + "/postgres?sslmode=disable"
	}
	if c, err := pgx.Connect(ctx, url("alice", "wrong")); err == nil {
		c.Close(ctx)
		t.Fatal("a wrong password connected")
	} else if !strings.Contains(err.Error(), "28P01") {
		t.Fatalf("wrong password: %v, want 28P01", err)
	}
	if c, err := pgx.Connect(ctx, url("bob", "s3cret")); err == nil {
		c.Close(ctx)
		t.Fatal("another user connected")
	}
	c, err := pgx.Connect(ctx, url("alice", "s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var v string
	if err := c.QueryRow(ctx, `SHOW server_version`).Scan(&v); err != nil || !strings.Contains(v, "9.9.9-test") {
		t.Fatalf("server_version = %q, %v; want the Config.Version in it", v, err)
	}
}

func streamAdminGet(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code, rec.Body.String()
}

// A one-node server without Raft is plain pqlite: writes work with no hook, the
// file has none of the stream tables, the state is "primary" and
// pg_is_in_recovery() is false. The test runs in a process of its own, as
// TestPQLiteMode does.
func TestStreamPrimaryPlain(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg := Config{DataDir: t.TempDir(), Database: "pg"}
	s, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Ready(); err != nil {
		t.Fatalf("Ready: %v", err)
	}
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'kept')`)
	var v string
	if err := c.QueryRow(ctx, `SELECT v FROM t WHERE id = 1`).Scan(&v); err != nil || v != "kept" {
		t.Fatalf("row: %q, %v", v, err)
	}
	var rec bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec); err != nil || rec {
		t.Fatalf("pg_is_in_recovery() = %v, %v; want false", rec, err)
	}
	if pc := streamPQConfig(s.cfg, s.NodeID()); pc.Commit != nil || pc.ReadOnly != nil || pc.Route != nil || pc.InRecovery != nil || pc.RelaxedSync {
		t.Fatalf("the pqlite config of a primary has hooks: %+v", pc)
	}
	var tables int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name LIKE '\_pqlite\_%' ESCAPE '\'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("%d _pqlite_ tables in the file, want none: %v", tables, err)
	}
	if st := s.Status(); st.State != "primary" || st.NodeID != s.NodeID() || st.AppliedIndex != 0 {
		t.Fatalf("status %+v", st)
	}

	code, body := streamAdminGet(t, s.AdminHandler(), "/status")
	var st StreamStatus
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.State != "primary" {
		t.Fatalf("GET /status: %d %s", code, body)
	}
	for path, want := range map[string]string{"/healthz": "ok", "/readyz": "ready"} {
		if code, body := streamAdminGet(t, s.HealthHandler(), path); code != 200 || !strings.HasPrefix(body, want) {
			t.Fatalf("GET %s: %d %q", path, code, body)
		}
	}
	if code, body := streamAdminGet(t, s.HealthHandler(), "/metrics"); code != 200 || !strings.Contains(body, "pqlite_applied_index") || !strings.Contains(body, "go_goroutines") {
		t.Fatalf("GET /metrics: %d, want pqlite_applied_index and the Go runtime series", code)
	}
	s.Close()
	if err := s.Ready(); err == nil {
		t.Fatal("Ready after Close is nil")
	}
	if code, _ := streamAdminGet(t, s.HealthHandler(), "/healthz"); code != 503 {
		t.Fatalf("GET /healthz after Close: %d, want 503", code)
	}
}

// A replica needs the cluster key, and Open refuses it before it touches the directory.
func TestOpenReplicaNeedsKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	_, err := Open(context.Background(), Config{DataDir: dir, Database: "pg", Primary: "primary:8301"})
	if err == nil || !strings.Contains(err.Error(), "cluster key") {
		t.Fatalf("Open of a replica without a key: %v, want a refusal naming the cluster key", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Open made %s before it refused: %v", dir, err)
	}
}

// A zero ReplicationMaxLog takes the default, and a nil Logger and a nil Metrics are fine. The test runs in a
// process of its own.
func TestOpenDefaults(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	s := streamKeyed(t, t.TempDir())
	if lg := s.Status().Log; lg == nil || lg.MaxBytes != DefaultReplicationMaxLog {
		t.Fatalf("log status %+v, want MaxBytes %d", lg, DefaultReplicationMaxLog)
	}
}

// The failure to open the backups of a promoted node is in /status as backups_error and in /metrics as
// pqlite_backup_open_failed 1, until SetBackupsError(nil) clears both. The test runs in a process of its own.
func TestStreamBackupsError(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	s, err := Open(context.Background(), Config{DataDir: t.TempDir(), Database: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	metric := func() string {
		_, body := streamAdminGet(t, s.HealthHandler(), "/metrics")
		for _, line := range strings.Split(body, "\n") {
			if v, ok := strings.CutPrefix(line, "pqlite_backup_open_failed "); ok {
				return v
			}
		}
		t.Fatalf("/metrics has no pqlite_backup_open_failed:\n%s", body)
		return ""
	}
	status := func() string {
		_, body := streamAdminGet(t, s.AdminHandler(), "/status")
		var st map[string]any
		if err := json.Unmarshal([]byte(body), &st); err != nil {
			t.Fatal(err)
		}
		e, _ := st["backups_error"].(string)
		return e
	}
	if e, m := status(), metric(); e != "" || m != "0" {
		t.Fatalf("at start: backups_error %q, metric %q; want none and 0", e, m)
	}
	s.SetBackupsError(errors.New("disk full"))
	if e, m := status(), metric(); e != "disk full" || m != "1" {
		t.Fatalf("after a failure: backups_error %q, metric %q; want disk full and 1", e, m)
	}
	s.SetBackupsError(nil)
	if e, m := status(), metric(); e != "" || m != "0" {
		t.Fatalf("after success: backups_error %q, metric %q; want none and 0", e, m)
	}
	if _, body := streamAdminGet(t, s.AdminHandler(), "/status"); strings.Contains(body, "backups_error") {
		t.Fatalf("/status has backups_error without a failure: %s", body)
	}
}
