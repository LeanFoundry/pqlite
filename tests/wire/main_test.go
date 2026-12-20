// Package wire tests the pqlite wire protocol over TCP and Unix sockets with
// raw pgproto3 frontends and pgx. Like every suite under tests/ it imports
// nothing from internal/: it starts a server process. Tests that need queries
// use internal/wire/wiretestd, which serves the wire package with a fake
// handler, until cmd/pqlite can run them; the others start cmd/pqlite through
// tests/harness.
package wire

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

var serverBinary string

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "wiretestd")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	serverBinary = filepath.Join(dir, "wiretestd")
	out, err := exec.Command("go", "build", "-o", serverBinary, "github.com/LeanFoundry/pqlite/internal/wire/wiretestd").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "building wiretestd: %v\n%s", err, out)
		return 1
	}
	return harness.RunMain(m)
}

type server struct {
	tcp  string // host:port
	unix string // socket path
	port string
}

// startServer runs wiretestd with args and waits for it to listen. The user
// is "postgres" and, for scram, the password is "secret".
func startServer(t *testing.T, args ...string) *server {
	t.Helper()
	sockDir := t.TempDir()
	cmd := exec.Command(serverBinary, append([]string{"-unix", sockDir}, args...)...)
	cmd.Env = append(os.Environ(), "GOMEMLIMIT=64MiB")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(stdout).ReadString('\n')
		line <- s
	}()
	var s server
	select {
	case l := <-line:
		for _, f := range strings.Fields(l) {
			if v, ok := strings.CutPrefix(f, "tcp="); ok {
				s.tcp = v
			}
			if v, ok := strings.CutPrefix(f, "unix="); ok {
				s.unix = v
			}
		}
	case <-time.After(20 * time.Second):
		t.Fatal("wiretestd did not report its addresses")
	}
	if s.tcp == "" || s.unix == "" {
		t.Fatal("wiretestd reported no address")
	}
	s.port = s.tcp[strings.LastIndexByte(s.tcp, ':')+1:]
	return &s
}
