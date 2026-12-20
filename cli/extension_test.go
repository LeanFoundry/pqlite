package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/server"
)

// callServe runs serve with ext and returns the exit code and stderr.
func callServe(t *testing.T, ext *Extension, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(append([]string{"serve"}, args...), &stdout, &stderr, ext)
	return code, stderr.String()
}

// A flag of the extension is parsed, Serve replaces the server when Active says so, and it gets
// what serve would have opened the server with and the listeners made from -h and -p.
func TestExtensionServeGetsConfigAndListeners(t *testing.T) {
	t.Setenv("PQLITE_PASSWORD", "secret")
	dir := filepath.Join(t.TempDir(), "no-database-here") // serve does not open it
	var flagValue string
	var got server.Config
	var addr string
	ext := &Extension{
		Flags:  func(fs *flag.FlagSet) { fs.StringVar(&flagValue, "ext-flag", "", "a flag of the extension") },
		Active: func() (bool, error) { return flagValue != "", nil },
		Serve: func(ctx context.Context, cfg server.Config, lns []net.Listener) error {
			got = cfg
			if len(lns) != 1 {
				t.Errorf("%d listeners, want 1", len(lns))
				return nil
			}
			addr = lns[0].Addr().String()
			if c, err := net.Dial("tcp", addr); err != nil {
				t.Errorf("dial %s: %v", addr, err)
			} else {
				c.Close()
			}
			return nil
		},
	}
	code, stderr := callServe(t, ext, "-D", dir, "-h", "127.0.0.1", "-p", "0", "-U", "alice", "--auth", "scram-sha-256", "-c", "max-connections=7", "--ext-flag", "on")
	if code != 0 {
		t.Fatalf("exit %d, want 0: %s", code, stderr)
	}
	if flagValue != "on" {
		t.Errorf("ext-flag = %q, want on", flagValue)
	}
	if got.Dir != dir || got.User != "alice" || got.Password != "secret" || got.Auth != "scram-sha-256" ||
		got.Settings["max_connections"] != "7" || got.Version != Version || got.Log == nil {
		t.Errorf("config = %+v, want the values of the flags, the version and a logger", got)
	}
	if addr == "" {
		t.Error("Serve was not called")
	}
	mustContain(t, stderr, "listening on "+addr)
	if _, err := net.Dial("tcp", addr); err == nil {
		t.Error("the listener still accepts after serve returned")
	}
}

// Without an active extension serve is the server of pqlite: Serve is not called and the database is opened.
func TestExtensionInactiveLeavesServeAlone(t *testing.T) {
	called := false
	ext := &Extension{
		Flags:  func(fs *flag.FlagSet) { fs.String("ext-flag", "", "a flag of the extension") },
		Active: func() (bool, error) { return false, nil },
		Serve: func(context.Context, server.Config, []net.Listener) error {
			called = true
			return nil
		},
	}
	dir := filepath.Join(t.TempDir(), "none")
	code, stderr := callServe(t, ext, "-D", dir, "-p", "0")
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	mustContain(t, stderr, filepath.Join(dir, "pqlite.db"), "initdb")
	if called {
		t.Error("Serve was called by an extension that is not active")
	}
}

func TestExtensionServeErrorAndUsageError(t *testing.T) {
	dir := t.TempDir()
	active := true
	var activeErr error
	ext := &Extension{
		Active: func() (bool, error) { return active, activeErr },
		Serve:  func(context.Context, server.Config, []net.Listener) error { return errors.New("boom") },
	}
	code, stderr := callServe(t, ext, "-D", dir, "-h", "127.0.0.1", "-p", "0")
	if code != 1 {
		t.Errorf("Serve error: exit %d, want 1", code)
	}
	mustContain(t, stderr, "FATAL: boom")

	activeErr = errors.New("--ext-flag is wrong")
	code, stderr = callServe(t, ext, "-D", dir, "-h", "127.0.0.1", "-p", "0")
	if code != 2 {
		t.Errorf("Active error: exit %d, want 2", code)
	}
	mustContain(t, stderr, "FATAL: --ext-flag is wrong")
}

func TestExtensionCommands(t *testing.T) {
	var gotArgs []string
	ext := &Extension{Commands: map[string]func([]string, io.Writer, io.Writer) int{
		"restore": func(args []string, stdout, stderr io.Writer) int {
			gotArgs = args
			io.WriteString(stdout, "restored\n")
			return 7
		},
	}}
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"restore", "--to", "x"}, &stdout, &stderr, ext); code != 7 {
		t.Errorf("exit %d, want 7", code)
	}
	if stdout.String() != "restored\n" || len(gotArgs) != 2 || gotArgs[0] != "--to" || gotArgs[1] != "x" {
		t.Errorf("stdout %q, args %v", stdout.String(), gotArgs)
	}

	// A name that the extension does not have, and every name without an extension, is the usage error.
	for _, e := range []*Extension{ext, nil} {
		stderr.Reset()
		if code := Main([]string{"bogus"}, &stdout, &stderr, e); code != 2 {
			t.Errorf("bogus: exit %d, want 2", code)
		}
	}
	stderr.Reset()
	Main([]string{"bogus"}, &stdout, &stderr, ext)
	mustContain(t, stderr.String(), "pqlite restore")
	stderr.Reset()
	Main([]string{"bogus"}, &stdout, &stderr, nil)
	if bytes.Contains(stderr.Bytes(), []byte("restore")) {
		t.Errorf("usage without an extension names a subcommand: %q", stderr.String())
	}
}
