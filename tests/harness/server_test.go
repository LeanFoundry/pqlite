package harness

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	os.Exit(RunMain(m))
}

func TestLogBufferReadyAcrossWrites(t *testing.T) {
	l := &logBuffer{ready: make(chan struct{})}
	l.Write([]byte("starting\nready to acc"))
	select {
	case <-l.ready:
		t.Fatal("ready before the full line")
	default:
	}
	l.Write([]byte("ept connections\n"))
	select {
	case <-l.ready:
	default:
		t.Fatal("not ready after the full line")
	}
	l.Write([]byte("ready to accept connections\n")) // a second line must not panic
}

func TestLogBufferKeepsTail(t *testing.T) {
	l := &logBuffer{ready: make(chan struct{})}
	chunk := make([]byte, logCap/2)
	for i := 0; i < 5; i++ {
		l.Write(chunk)
	}
	l.Write([]byte("end"))
	got := l.String()
	if len(got) > logCap || got[len(got)-3:] != "end" {
		t.Fatalf("log length %d, tail %q", len(got), got[len(got)-3:])
	}
}

func TestRepoRoot(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs("../..") // pqlite's own root, also inside sqlraft, whose go.mod is further up
	if err != nil {
		t.Fatal(err)
	}
	if root != want {
		t.Fatalf("repoRoot %s, want %s", root, want)
	}
}

func TestServerEnv(t *testing.T) {
	got := serverEnv([]string{"A=1", "GOMEMLIMIT=64MiB", "GOGC=10", "GODEBUG=x=1", "GOMEMLIMITX=2"})
	if len(got) != 2 || got[0] != "A=1" || got[1] != "GOMEMLIMITX=2" {
		t.Fatalf("got %q", got)
	}
}

// fakePqlite stands in for the pqlite binary: initdb succeeds, serve prints
// the ready line and waits for SIGTERM. Both append their arguments and the
// GOMEMLIMIT they see to $FAKE_OUT.
const fakePqlite = `#!/bin/sh
echo "$1 $* GOMEMLIMIT=${GOMEMLIMIT-unset} GOGC=${GOGC-unset} GODEBUG=${GODEBUG-unset} PQLITE_PASSWORD=${PQLITE_PASSWORD-unset}" >> "$FAKE_OUT"
[ "$1" = serve ] || exit 0
echo "ready to accept connections" >&2
trap 'exit 0' TERM
while true; do sleep 0.05; done
`

func TestStartAndStopWithFakeBinary(t *testing.T) {
	script := filepath.Join(t.TempDir(), "pqlite")
	if err := os.WriteFile(script, []byte(fakePqlite), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	t.Setenv("FAKE_OUT", out)
	t.Setenv("GOMEMLIMIT", "64MiB")
	t.Setenv("GOGC", "10")
	t.Setenv("GODEBUG", "madvdontneed=1")
	old := build
	build = &buildState{path: script}
	build.once.Do(func() {})
	t.Cleanup(func() { build = old })

	srv := StartWith(t, Options{Auth: "scram-sha-256", Password: "secret", Settings: []string{"lock_timeout=1s", "pqlite.send_timeout=2s"}})
	if rss, err := srv.RSS(); err != nil || rss <= 0 {
		t.Errorf("RSS of the server: %d, %v", rss, err)
	}
	begin := time.Now()
	if err := srv.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if d := time.Since(begin); d > 3*time.Second {
		t.Errorf("Stop took %v", d)
	}
	if err := srv.Stop(); err != nil {
		t.Errorf("second Stop: %v", err)
	}

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if len(lines) != 2 {
		t.Fatalf("fake binary ran %d times, want 2 (initdb, serve):\n%s", len(lines), got)
	}
	if !strings.HasPrefix(lines[0], "initdb initdb -D ") || !strings.Contains(lines[0], " -U postgres GOMEMLIMIT=unset GOGC=unset GODEBUG=unset PQLITE_PASSWORD=unset") {
		t.Errorf("initdb line %q", lines[0])
	}
	wantTail := " -h 127.0.0.1 -p " + strconv.Itoa(srv.Port) + " -U postgres --auth scram-sha-256 -c lock_timeout=1s -c pqlite.send_timeout=2s GOMEMLIMIT=unset GOGC=unset GODEBUG=unset PQLITE_PASSWORD=secret"
	if !strings.HasPrefix(lines[1], "serve serve -D ") || !strings.HasSuffix(lines[1], wantTail) {
		t.Errorf("serve line %q, want suffix %q", lines[1], wantTail)
	}
}

func TestDSNIncludesPassword(t *testing.T) {
	s := &Server{Host: "127.0.0.1", Port: 5, password: "pw"}
	if got, want := s.DSN(), "host=127.0.0.1 port=5 user=postgres dbname=postgres sslmode=disable password=pw"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
