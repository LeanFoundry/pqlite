package main

import (
	"bytes"
	"context"
	"flag"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/cli"
	pqserver "github.com/LeanFoundry/pqlite/server"
)

// run runs the pqlite command with the extension and returns its exit code and stderr.
func run(args ...string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := cli.Main(args, &stdout, &stderr, newExtension())
	return code, stderr.String()
}

func writeKey(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cluster.key")
	if err := os.WriteFile(p, []byte(strings.Repeat("k", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// freeAddr is an address on the loopback that nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// Every flag of the extension is checked before the server starts: a mistake is a usage error (exit 2) that names
// the flag, and nothing is opened.
func TestServeFlagErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	short := filepath.Join(t.TempDir(), "short.key")
	if err := os.WriteFile(short, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := writeKey(t)
	t.Setenv("PQLITE_S3_ACCESS_KEY_ID", "")
	t.Setenv("PQLITE_S3_SECRET_KEY", "")
	t.Setenv("PQLITE_S3_ENDPOINT", "")
	t.Setenv("PQLITE_S3_REGION", "")
	const s3 = "s3://bucket/prefix"
	for _, tc := range []struct {
		name string
		args []string
		want []string
		env  map[string]string
	}{
		{"primary without key", []string{"--primary", "127.0.0.1:8301"}, []string{"--primary needs --cluster-key-file"}, nil},
		{"primary as non-voter", []string{"--primary", "127.0.0.1:8301#nonvoter", "--cluster-key-file", key}, []string{"--primary", "#nonvoter"}, nil},
		{"primary that is no address", []string{"--primary", "http://x", "--cluster-key-file", key}, []string{"--primary"}, nil},
		{"missing key file", []string{"--cluster-key-file", filepath.Join(dir, "none.key")}, []string{"--cluster-key-file", "none.key"}, nil},
		{"short key", []string{"--cluster-key-file", short}, []string{"--cluster-key-file", "key is 5 bytes, want at least 32"}, nil},
		{"listen without a key", []string{"--listen", ":9301", "--s3", s3}, []string{"--listen needs --cluster-key-file"}, nil},
		{"admin alone", []string{"--admin", "127.0.0.1:1"}, []string{"--admin needs"}, nil},
		{"s3 flag without s3", []string{"--cluster-key-file", key, "--backup-retain", "3"}, []string{"--backup-retain needs --s3"}, nil},
		{"stream interval without s3", []string{"--stream-interval", "5s"}, []string{"--stream-interval needs --s3"}, nil},
		{"s3 target that is no s3 url", []string{"--s3", "bucket/prefix", "--s3-endpoint", "http://127.0.0.1:1"}, []string{"--s3", "s3://bucket/prefix", `"bucket/prefix"`}, nil},
		{"s3 without endpoint", []string{"--s3", s3}, []string{"--s3-endpoint", "required"}, nil},
		{"s3 without keys", []string{"--s3", s3, "--s3-endpoint", "http://127.0.0.1:1"}, []string{"requires credentials", "PQLITE_S3_ACCESS_KEY_ID", "PQLITE_S3_SECRET_KEY"}, nil},
		{"endpoint that is no url", []string{"--s3", s3, "--s3-endpoint", "nowhere"}, []string{"invalid backup endpoint"}, map[string]string{"PQLITE_S3_ACCESS_KEY_ID": "k", "PQLITE_S3_SECRET_KEY": "s"}},
		{"retain 0", []string{"--s3", s3, "--s3-endpoint", "http://127.0.0.1:1", "--backup-retain", "0"}, []string{"--backup-retain", "positive"}, nil},
		{"negative months", []string{"--s3", s3, "--s3-endpoint", "http://127.0.0.1:1", "--backup-months", "-1"}, []string{"--backup-months", "non-negative"}, nil},
		{"negative interval", []string{"--s3", s3, "--s3-endpoint", "http://127.0.0.1:1", "--stream-interval", "-1s"}, []string{"--stream-interval"}, nil},
		{"bad schedule", []string{"--s3", s3, "--s3-endpoint", "http://127.0.0.1:1", "--backup-schedule", "every day"}, []string{"backup schedule"}, map[string]string{"PQLITE_S3_ACCESS_KEY_ID": "k", "PQLITE_S3_SECRET_KEY": "s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			code, stderr := run(append([]string{"serve", "-D", dir, "-h", "127.0.0.1", "-p", "0"}, tc.args...)...)
			if code != 2 {
				t.Errorf("exit %d, want 2 (stderr %q)", code, stderr)
			}
			for _, w := range tc.want {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr %q does not contain %q", stderr, w)
				}
			}
			if _, err := os.Stat(dir); err == nil {
				t.Error("a rejected command made the data directory")
			}
		})
	}
}

// Without --primary, --cluster-key-file or --s3 serve is the pqlite server, and the extension adds a command.
func TestInactiveExtensionAndCommands(t *testing.T) {
	code, stderr := run("serve", "-D", filepath.Join(t.TempDir(), "none"), "-p", "0")
	if code != 1 || !strings.Contains(stderr, "initdb") { // pqlite serve refuses a directory that initdb has not made
		t.Errorf("serve without extension flags: exit %d, %q; want pqlite's refusal of a missing database", code, stderr)
	}
	if code, stderr := run("bogus"); code != 2 || !strings.Contains(stderr, "pqlite restore") {
		t.Errorf("unknown command: exit %d, %q; want the usage with restore", code, stderr)
	}
}

// The flags turn into the backup configuration with the defaults and the checks of SQLRAFT_BACKUP_S3: a daily
// schedule, 28 backups, 12 months, a stream every minute, and the region of the service.
func TestBackupConfigFromFlags(t *testing.T) {
	t.Setenv("PQLITE_S3_ACCESS_KEY_ID", "ak")
	t.Setenv("PQLITE_S3_SECRET_KEY", "sk")
	t.Setenv("PQLITE_S3_ENDPOINT", "")
	t.Setenv("PQLITE_S3_REGION", "")
	parse := func(args ...string) *options {
		t.Helper()
		o := &options{}
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		o.addFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		on, err := o.active()
		if err != nil || !on {
			t.Fatalf("%v: active %v, %v", args, on, err)
		}
		return o
	}
	b := parse("--s3", "s3://b/p", "--s3-endpoint", "http://127.0.0.1:9000").backup
	if b.S3 != "s3://b/p" || b.Endpoint != "http://127.0.0.1:9000" || b.AccessKey != "ak" || b.SecretKey != "sk" ||
		b.Schedule != "0 0 * * *" || b.Retain != 28 || b.Months != 12 || b.StreamInterval != time.Minute || b.Region == "" {
		t.Errorf("defaults: %+v", b)
	}
	b = parse("--s3", "s3://b/p", "--s3-endpoint", "http://127.0.0.1:9000", "--s3-region", "eu-1", "--stream-interval", "0",
		"--backup-schedule", "", "--backup-retain", "3", "--backup-months", "0").backup
	if b.Region != "eu-1" || b.StreamInterval != 0 || b.Schedule != "" || b.Retain != 3 || b.Months >= 0 {
		t.Errorf("set flags: %+v; want region eu-1, no stream, no schedule, 3 backups and no months", b)
	}
	t.Setenv("PQLITE_S3_ENDPOINT", "http://env.example")
	t.Setenv("PQLITE_S3_REGION", "env-1")
	b = parse("--s3", "s3://b/p").backup
	if b.Endpoint != "http://env.example" || b.Region != "env-1" {
		t.Errorf("endpoint and region from the environment: %+v", b)
	}
}

// The listeners of serve (TCP addresses and a Unix socket) are one listener for the node.
func TestMergeListeners(t *testing.T) {
	a, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	m := mergeListeners([]net.Listener{a, b})
	if m.Addr().String() != a.Addr().String() {
		t.Errorf("Addr %v, want %v", m.Addr(), a.Addr())
	}
	for _, c := range []struct{ network, addr string }{{"unix", b.Addr().String()}, {"tcp", a.Addr().String()}} {
		go func() {
			if conn, err := net.Dial(c.network, c.addr); err == nil {
				conn.Close()
			}
		}()
		conn, err := m.Accept()
		if err != nil {
			t.Fatalf("Accept for %s: %v", c.network, err)
		}
		if got := conn.LocalAddr().Network(); got != c.network {
			t.Errorf("accepted a %s connection, want %s", got, c.network)
		}
		conn.Close()
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Accept(); err == nil {
		t.Error("Accept after Close succeeded")
	}
	if _, err := net.Dial("tcp", a.Addr().String()); err == nil {
		t.Error("a listener is still open after Close")
	}
	if one := mergeListeners([]net.Listener{a}); one != a {
		t.Error("one listener is not wrapped")
	}
}

// serveExt runs what pqlite serve runs for the flags in args, with the configuration that serve would build, until the
// test ends. It returns the PostgreSQL address.
func serveExt(t *testing.T, cfg pqserver.Config, args ...string) string {
	t.Helper()
	ext := newExtension()
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ext.Flags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if on, err := ext.Active(); err != nil || !on {
		t.Fatalf("active %v, %v", on, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Log = log.New(io.Discard, "", 0)
	cfg.Version = "7.7.7-test"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ext.Serve(ctx, cfg, []net.Listener{ln}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve after cancel: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("serve did not return after cancel")
		}
	})
	return ln.Addr().String()
}

// A primary and a replica run as the binary runs them: with the user, the scram-sha-256 password and the version of
// serve, a write on the primary is read on the replica, and the replica refuses writes with 25006.
func TestPrimaryAndReplica(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	key := writeKey(t)
	repl := freeAddr(t)
	auth := func(dir string) pqserver.Config {
		return pqserver.Config{Dir: dir, User: "alice", Password: "s3cret", Auth: "scram-sha-256"}
	}
	url := func(addr, password string) string {
		return "postgres://alice:" + password + "@" + addr + "/postgres?sslmode=disable"
	}

	primaryDir := t.TempDir()
	primary := serveExt(t, auth(primaryDir), "--cluster-key-file", key, "--listen", repl, "--admin", freeAddr(t))
	if c, err := pgx.Connect(ctx, url(primary, "wrong")); err == nil {
		c.Close(ctx)
		t.Fatal("a wrong password connected to the primary")
	} else if !strings.Contains(err.Error(), "28P01") {
		t.Fatalf("wrong password: %v, want 28P01", err)
	}
	pc, err := pgx.Connect(ctx, url(primary, "s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close(ctx)
	var version string
	if err := pc.QueryRow(ctx, `SHOW server_version`).Scan(&version); err != nil || !strings.Contains(version, "7.7.7-test") {
		t.Fatalf("server_version %q, %v; want the version of serve in it", version, err)
	}
	if _, err := pc.Exec(ctx, `CREATE TABLE notes (id int PRIMARY KEY, body text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pc.Exec(ctx, `INSERT INTO notes VALUES (1, 'first')`); err != nil {
		t.Fatal(err)
	}

	replica := serveExt(t, auth(t.TempDir()), "--primary", repl, "--cluster-key-file", key, "--listen", freeAddr(t), "--admin", freeAddr(t))
	var rc *pgx.Conn
	var body string
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if rc == nil {
			rc, _ = pgx.Connect(ctx, url(replica, "s3cret"))
		}
		if rc != nil && rc.QueryRow(ctx, `SELECT body FROM notes WHERE id = 1`).Scan(&body) == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replica has not got the row of the primary after 30 s")
		}
	}
	defer rc.Close(ctx)
	if body != "first" {
		t.Fatalf("replica row %q, want first", body)
	}
	_, err = rc.Exec(ctx, `INSERT INTO notes VALUES (2, 'second')`)
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "25006" {
		t.Fatalf("a write on the replica: %v, want 25006", err)
	}
	// A later write on the primary reaches the replica too.
	if _, err := pc.Exec(ctx, `INSERT INTO notes VALUES (2, 'second')`); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var n int
		if rc.QueryRow(ctx, `SELECT count(*) FROM notes`).Scan(&n) == nil && n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replica has not got the second row after 30 s")
		}
	}
}

func TestRestoreArgs(t *testing.T) {
	t.Setenv("PQLITE_S3_ENDPOINT", "http://env.example")
	t.Setenv("PQLITE_S3_REGION", "env-1")
	a, err := parseRestoreArgs([]string{"--s3", "s3://b/p", "--to", "/x/data", "--index", "7"}, io.Discard)
	if err != nil || a.S3 != "s3://b/p" || a.To != "/x/data" || a.Index != 7 || a.Endpoint != "http://env.example" || a.Region != "env-1" || !a.Time.IsZero() {
		t.Errorf("index: %+v, %v", a, err)
	}
	a, err = parseRestoreArgs([]string{"--s3", "s3://b/p", "--s3-endpoint", "http://e", "--s3-region", "r", "--to", "d", "--time", "2026-05-01T12:00:00Z"}, io.Discard)
	if err != nil || a.Endpoint != "http://e" || a.Region != "r" || !a.Time.Equal(time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)) || a.Index != 0 {
		t.Errorf("time: %+v, %v", a, err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--to", "d"}, "--s3"},
		{[]string{"--s3", "s3://b/p"}, "--to"},
		{[]string{"--s3", "s3://b/p", "--to", "d", "--index", "3", "--time", "2026-05-01T12:00:00Z"}, "exclusive"},
		{[]string{"--s3", "s3://b/p", "--to", "d", "--time", "yesterday"}, "--time"},
		{[]string{"--s3", "s3://b/p", "--to", "d", "extra"}, `"extra"`},
	} {
		if _, err := parseRestoreArgs(tc.args, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want an error with %q", tc.args, err, tc.want)
		}
	}
}

// restore is a command of the extension: usage errors exit with 2, and a target without keys exits with 1 and names
// the variables, before it connects to anything or makes the directory.
func TestRestoreCommandErrors(t *testing.T) {
	t.Setenv("PQLITE_S3_ACCESS_KEY_ID", "")
	t.Setenv("PQLITE_S3_SECRET_KEY", "")
	to := filepath.Join(t.TempDir(), "restored")
	if code, stderr := run("restore", "--to", to); code != 2 || !strings.Contains(stderr, "--s3") {
		t.Errorf("no target: exit %d, %q; want 2 naming --s3", code, stderr)
	}
	code, stderr := run("restore", "--s3", "s3://b/p", "--s3-endpoint", "http://127.0.0.1:1", "--to", to)
	if code != 1 || !strings.Contains(stderr, "requires credentials") || !strings.Contains(stderr, "PQLITE_S3_SECRET_KEY") {
		t.Errorf("no keys: exit %d, %q; want 1 naming the variables", code, stderr)
	}
	if _, err := os.Stat(to); err == nil {
		t.Error("the failed restore made the directory")
	}
}
