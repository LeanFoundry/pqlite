package wire

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
	"github.com/jackc/pgx/v5/pgproto3"
)

func TestSIGTERMEndsSessionsWith57P01(t *testing.T) {
	s := harness.Start(t)
	var clients []*client
	for i := 0; i < 2; i++ {
		c := dial(t, "tcp", s.Addr())
		trustStartup(c)
		clients = append(clients, c)
	}
	d, err := s.Terminate()
	if err != nil {
		t.Fatalf("server after SIGTERM: %v (took %v)\n%s", err, d, s.Log())
	}
	if d >= 5*time.Second {
		t.Fatalf("server took %v to exit, want under 5 s", d)
	}
	for i, c := range clients {
		e, ok := c.recv().(*pgproto3.ErrorResponse)
		if !ok || e.Severity != "FATAL" || e.Code != "57P01" || e.Message != "terminating connection due to administrator command" {
			t.Fatalf("session %d got %+v, want FATAL 57P01 terminating connection due to administrator command", i, e)
		}
		c.expectClosed(5 * time.Second)
	}
	// The final close checkpointed and removed the WAL.
	for _, name := range []string{"pqlite.db-wal", "pqlite.db-shm"} {
		if _, err := os.Stat(filepath.Join(s.Dir, name)); err == nil {
			t.Errorf("%s left behind after shutdown", name)
		}
	}
}

// runBinary runs pqlite with args and returns its exit code and stderr.
func runBinary(t *testing.T, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, harness.Binary(t), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("pqlite %v still running after 20 s: not a start failure\n%s", args, stderr.String())
	}
	if err == nil {
		return 0, stderr.String()
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal(err)
	}
	return ee.ExitCode(), stderr.String()
}

func TestSecondServerOnTheSameFileFails(t *testing.T) {
	s := harness.Start(t)
	port, err := harness.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	code, stderr := runBinary(t, "serve", "-D", s.Dir, "-h", "127.0.0.1", "-p", strconv.Itoa(port))
	if code == 0 {
		t.Fatalf("second server exited 0; stderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, s.Dir+"/pqlite.db.lock") {
		t.Errorf("stderr does not name the lock file %s/pqlite.db.lock:\n%s", s.Dir, stderr)
	}
	t.Logf("second server: exit %d after %v: %s", code, time.Since(start), stderr)

	// The first server is untouched.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := s.Connect(ctx)
	if err != nil {
		t.Fatalf("first server after the failed second start: %v", err)
	}
	defer c.Close(ctx)
	if err := harness.Exec(ctx, c, "SHOW server_version"); err != nil {
		t.Fatal(err)
	}
}
