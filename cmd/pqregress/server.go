package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

const (
	readyLine            = "ready to accept connections"
	externalReadyTimeout = 2 * time.Minute // of an external server binary, which may start a cluster
	stopTimeout          = 5 * time.Second
	buildTimeout         = 5 * time.Minute
)

// readyTimeout is how long a server has to print the ready line.
var readyTimeout = 20 * time.Second

// buildBinary builds cmd/pqlite with the pqlite_regress tag into bin.
func buildBinary(root, bin string) error {
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), buildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-tags", "pqlite_regress", "-o", bin, "./cmd/pqlite")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building pqlite: %v\n%s", err, out)
	}
	return nil
}

// serverEnv drops the variables that would change the Go runtime of the
// server: it enforces its own limits.
func serverEnv() []string {
	var out []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GOMEMLIMIT=") && !strings.HasPrefix(e, "GOGC=") && !strings.HasPrefix(e, "GODEBUG=") {
			out = append(out, e)
		}
	}
	return out
}

// initdb creates a data directory.
func initdb(bin, dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), readyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "initdb", "-D", dir, "-U", user)
	cmd.Env = serverEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("pqlite initdb: %v\n%s", err, out)
	}
	return nil
}

// readyWriter writes the server's stderr to the log and closes ready on the ready line.
type readyWriter struct {
	log   io.Writer
	mu    sync.Mutex
	tail  []byte
	ready chan struct{}
	done  bool
}

func (w *readyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.done {
		w.tail = append(w.tail, p...)
		if bytes.Contains(w.tail, []byte(readyLine)) {
			w.done = true
			close(w.ready)
		} else if n := len(w.tail); n > 2*len(readyLine) {
			w.tail = w.tail[n-len(readyLine):]
		}
	}
	return w.log.Write(p)
}

// server is one pqlite serve process on a data directory.
type server struct {
	port    int
	pid     int
	cmd     *exec.Cmd
	exited  chan struct{}
	wd      *harness.Watchdog
	logFile *os.File
}

// startServer starts pqlite serve on dir and waits for the ready line. The
// server's stderr is appended to logPath.
func startServer(bin, dir, logPath string) (*server, error) {
	port, err := harness.FreePort()
	if err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	rw := &readyWriter{log: logFile, ready: make(chan struct{})}
	cmd := exec.Command(bin, "serve", "-D", dir, "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", user, "--auth", "trust",
		"-c", "lock_timeout=0", "-c", "idle_in_transaction_session_timeout=0")
	cmd.Env = serverEnv()
	cmd.Stderr = rw
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, err
	}
	s := &server{port: port, pid: cmd.Process.Pid, cmd: cmd, exited: make(chan struct{}), logFile: logFile}
	go func() {
		cmd.Wait()
		close(s.exited)
	}()
	s.wd = harness.StartWatchdog(s.pid, harness.WatchdogLimit, harness.WatchdogInterval, func(int64) { cmd.Process.Kill() })
	select {
	case <-rw.ready:
		return s, nil
	case <-s.exited:
		s.close()
		return nil, fmt.Errorf("pqlite serve exited before it was ready; see %s", logPath)
	case <-time.After(readyTimeout):
		cmd.Process.Kill()
		<-s.exited
		s.close()
		return nil, fmt.Errorf("pqlite serve not ready after %v; see %s", readyTimeout, logPath)
	}
}

func (s *server) alive() bool {
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

// hwmKB returns the peak RSS of the server in KB, or 0 if it is gone.
func (s *server) hwmKB() int64 {
	b, err := harness.ReadHWM(s.pid)
	if err != nil {
		return 0
	}
	return b >> 10
}

func (s *server) close() {
	s.wd.Stop()
	s.logFile.Close()
}

// stop sends SIGTERM, kills the server after five seconds and closes its log.
func (s *server) stop() {
	if s.alive() {
		stopProcess(s.cmd.Process, syscall.SIGTERM, s.exited)
	}
	s.close()
}

// stopProcess sends sig to p and kills it if it has not exited five seconds later.
func stopProcess(p *os.Process, sig os.Signal, exited <-chan struct{}) {
	p.Signal(sig)
	select {
	case <-exited:
	case <-time.After(stopTimeout):
		p.Kill()
		<-exited
	}
}
