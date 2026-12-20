package cli

import (
	"bytes"
	"context"
	"database/sql/driver"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/server"
)

func TestVersion(t *testing.T) {
	want := "pqlite " + Version + " (PostgreSQL 18.7 compatible)\n"
	for _, arg := range []string{"version", "--version"} {
		var stdout, stderr bytes.Buffer
		if code := Main([]string{arg}, &stdout, &stderr, nil); code != 0 {
			t.Errorf("%s: exit code %d, want 0", arg, code)
		}
		if got := stdout.String(); got != want {
			t.Errorf("%s: stdout %q, want %q", arg, got, want)
		}
	}
}

func TestUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"bogus"}, &stdout, &stderr, nil); code == 0 {
		t.Error("exit code 0, want non-zero")
	}
	if stderr.Len() == 0 {
		t.Error("stderr empty, want usage")
	}
}

// runCmd runs the command and returns its exit code and stderr.
func runCmd(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr, nil)
	return code, stderr.String()
}

func mustContain(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(got, p) {
			t.Errorf("stderr %q does not contain %q", got, p)
		}
	}
}

func TestInitdbCreatesDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if code, stderr := runCmd(t, "initdb", "-D", dir, "-U", "alice"); code != 0 {
		t.Fatalf("initdb exit %d: %s", code, stderr)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("data directory: %v, %v; want mode 0700", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "pqlite.db")); err != nil || fi.Size() == 0 {
		t.Fatalf("pqlite.db: %v, %v", fi, err)
	}
	code, stderr := runCmd(t, "initdb", "-D", dir)
	if code != 1 {
		t.Errorf("second initdb exit %d, want 1", code)
	}
	mustContain(t, stderr, filepath.Join(dir, "pqlite.db"), "already exists")
}

// writeDB runs sql on the writer of the database in dir, after initdb.
func writeDB(t *testing.T, dir, sql string) {
	t.Helper()
	db, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(dir, "pqlite.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Writer().Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func TestInitdbStoresSuperuser(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if code, stderr := runCmd(t, "initdb", "-D", dir, "-U", "alice"); code != 0 {
		t.Fatalf("initdb exit %d: %s", code, stderr)
	}
	db, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(dir, "pqlite.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, err := db.Writer().Query(context.Background(), `SELECT rolname FROM pg_authid WHERE oid = 10`)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil || dest[0] != "alice" {
		t.Errorf("pg_authid 10 rolname = %v (%v), want alice", dest[0], err)
	}
}

func TestServeRefusesOtherFormatVersion(t *testing.T) {
	dir := t.TempDir()
	if code, stderr := runCmd(t, "initdb", "-D", dir); code != 0 {
		t.Fatalf("initdb exit %d: %s", code, stderr)
	}
	writeDB(t, dir, `UPDATE pqlite_meta SET value = 2 WHERE key = 'format_version'`)
	code, stderr := runCmd(t, "serve", "-D", dir, "-p", "0")
	if code != 1 {
		t.Errorf("serve exit %d, want 1", code)
	}
	mustContain(t, stderr, "format_version")
}

func TestInitdbUsesPQLITEDATA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	t.Setenv("PQLITE_DATA", dir)
	if code, stderr := runCmd(t, "initdb"); code != 0 {
		t.Fatalf("initdb exit %d: %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "pqlite.db")); err != nil {
		t.Fatal(err)
	}
}

func TestInitdbNeedsDataDirectory(t *testing.T) {
	t.Setenv("PQLITE_DATA", "")
	code, stderr := runCmd(t, "initdb")
	if code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	mustContain(t, stderr, "-D", "PQLITE_DATA")
}

func TestServeRefusesLockedDatabase(t *testing.T) {
	dir := t.TempDir()
	if code, stderr := runCmd(t, "initdb", "-D", dir); code != 0 {
		t.Fatalf("initdb exit %d: %s", code, stderr)
	}
	l, err := server.Lock(filepath.Join(dir, "pqlite.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	code, stderr := runCmd(t, "serve", "-D", dir, "-p", "0")
	if code != 1 {
		t.Errorf("serve exit %d, want 1", code)
	}
	mustContain(t, stderr, filepath.Join(dir, "pqlite.db.lock"))
	if code, stderr := runCmd(t, "initdb", "-D", dir); code != 1 {
		t.Errorf("initdb exit %d, want 1: %s", code, stderr)
	} else {
		mustContain(t, stderr, filepath.Join(dir, "pqlite.db.lock"))
	}
}

func TestServeArgumentErrors(t *testing.T) {
	dir := t.TempDir()
	if code, stderr := runCmd(t, "initdb", "-D", dir); code != 0 {
		t.Fatalf("initdb exit %d: %s", code, stderr)
	}
	t.Setenv("PQLITE_PASSWORD", "")
	for _, tc := range []struct {
		name string
		args []string
		code int
		want []string
	}{
		{"no data directory", []string{"serve"}, 2, []string{"-D", "PQLITE_DATA"}},
		{"unknown flag", []string{"serve", "-D", dir, "--bogus"}, 2, []string{"bogus"}},
		{"stray argument", []string{"serve", "-D", dir, "extra"}, 2, []string{"extra"}},
		{"bad auth", []string{"serve", "-D", dir, "--auth", "md5"}, 2, []string{"--auth", "md5"}},
		{"scram without password", []string{"serve", "-D", dir, "--auth", "scram-sha-256"}, 2, []string{"PQLITE_PASSWORD"}},
		{"bad port", []string{"serve", "-D", dir, "-p", "70000"}, 2, []string{"port", "70000"}},
		{"-c without value", []string{"serve", "-D", dir, "-c", "max_connections"}, 2, []string{"name=value", "max_connections"}},
		{"unknown setting", []string{"serve", "-D", dir, "-c", "no_such_setting=1"}, 1, []string{`unrecognized configuration parameter "no_such_setting"`}},
		{"bad value", []string{"serve", "-D", dir, "-c", "pqlite.pool_size=0"}, 1, []string{"0 is outside the valid range", "pqlite.pool_size"}},
		{"unparsable value", []string{"serve", "-D", dir, "-c", "pqlite.memory_limit=lots"}, 1, []string{`invalid value for parameter "pqlite.memory_limit"`}},
		{"no database", []string{"serve", "-D", filepath.Join(dir, "none")}, 1, []string{filepath.Join(dir, "none", "pqlite.db"), "initdb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stderr := runCmd(t, tc.args...)
			if code != tc.code {
				t.Errorf("exit %d, want %d (stderr %q)", code, tc.code, stderr)
			}
			mustContain(t, stderr, tc.want...)
		})
	}
}

func TestListenUnixReplacesStaleSocket(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".s.PGSQL.5999")

	// A socket file nobody listens on is removed.
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stale socket not left behind: %v", err)
	}
	ln, err := listenUnix(dir, 5999)
	if err != nil {
		t.Fatalf("listenUnix over a stale socket: %v", err)
	}
	defer ln.Close()

	// A socket somebody answers on is not.
	if _, err := listenUnix(dir, 5999); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("listenUnix over a live socket: %v, want an error naming %s", err, path)
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("the live listener lost its socket: %v", err)
	}
	c.Close()
}

func TestSettingsFlagNormalisesNames(t *testing.T) {
	s := settings{}
	for _, v := range []string{"max-connections=10", "Max_Connections=1", "max_connections=2", "pqlite.Pool-Size=3", "search_path=a=b"} {
		if err := s.Set(v); err != nil {
			t.Fatalf("Set(%q): %v", v, err)
		}
	}
	if s["max_connections"] != "2" || s["pqlite.pool_size"] != "3" || s["search_path"] != "a=b" || len(s) != 3 {
		t.Errorf("settings = %v, want max_connections=2 (the last one), pqlite.pool_size=3, search_path=a=b", s)
	}
	for _, v := range []string{"max_connections", "=1"} {
		if err := s.Set(v); err == nil {
			t.Errorf("Set(%q) succeeded, want an error", v)
		}
	}
}

func TestListenTCPListensOnEveryAddress(t *testing.T) {
	lg := log.New(io.Discard, "", 0)
	ips := func(lns []net.Listener) (set map[string]bool, port int) {
		set = map[string]bool{}
		for _, ln := range lns {
			a := ln.Addr().(*net.TCPAddr)
			set[a.IP.String()] = true
			if port != 0 && a.Port != port {
				t.Errorf("listeners on different ports: %v", lns)
			}
			port = a.Port
		}
		return set, port
	}

	lns, err := listenTCP("localhost", 0, lg)
	if err != nil {
		t.Fatal(err)
	}
	set, _ := ips(lns)
	for _, ln := range lns {
		ln.Close()
	}
	if !set["127.0.0.1"] {
		t.Errorf("localhost: listening on %v, want 127.0.0.1", set)
	}
	resolved, _ := net.LookupIP("localhost")
	if probe, err := net.Listen("tcp", "[::1]:0"); err == nil {
		probe.Close()
		for _, ip := range resolved {
			if ip.String() == "::1" && !set["::1"] {
				t.Errorf("localhost resolves to ::1 and the machine has it, but listening on %v", set)
			}
		}
	}

	lns, err = listenTCP("127.0.0.1", 0, lg)
	if err != nil {
		t.Fatal(err)
	}
	if len(lns) != 1 {
		t.Errorf("127.0.0.1: %d listeners, want 1", len(lns))
	}
	for _, ln := range lns {
		ln.Close()
	}

	if _, err := listenTCP("no-such-host.invalid", 0, lg); err == nil {
		t.Error("an unresolvable host succeeded")
	}
}

// As PostgreSQL's listen_addresses does, -h takes a comma-separated list and "*" for every address.
func TestListenTCPListAndStar(t *testing.T) {
	lg := log.New(io.Discard, "", 0)
	addrs := func(lns []net.Listener) (set map[string]bool, port int) {
		set = map[string]bool{}
		for _, ln := range lns {
			a := ln.Addr().(*net.TCPAddr)
			set[a.IP.String()] = true
			port = a.Port
			ln.Close()
		}
		return set, port
	}

	lns, err := listenTCP("*", 0, lg)
	if err != nil {
		t.Fatalf("*: %v", err)
	}
	if set, _ := addrs(lns); !set["0.0.0.0"] {
		t.Errorf("*: listening on %v, want 0.0.0.0", set)
	}

	lns, err = listenTCP("127.0.0.1, 127.0.0.2,127.0.0.1", 0, lg)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if set, _ := addrs(lns); len(lns) != 2 || !set["127.0.0.1"] || !set["127.0.0.2"] {
		t.Errorf("list: %d listeners on %v, want 127.0.0.1 and 127.0.0.2", len(lns), set)
	}
}
