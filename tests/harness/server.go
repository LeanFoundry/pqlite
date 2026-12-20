package harness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// User is the superuser that initdb creates and the tests connect as.
	User = "postgres"
	// Database is the database name the tests connect to.
	Database = "postgres"

	readyLine    = "ready to accept connections"
	readyTimeout = 20 * time.Second
	stopTimeout  = 5 * time.Second
	logCap       = 64 << 10
)

type buildState struct {
	once sync.Once
	path string
	err  error
}

var build = &buildState{}

var run struct {
	once sync.Once
	dir  string
	err  error
}

// runDir returns the directory of this test binary's run under
// tests/results/harness: the built pqlite and the data directories live there.
func runDir() (string, error) {
	run.once.Do(func() {
		root, err := repoRoot()
		if err != nil {
			run.err = err
			return
		}
		base := filepath.Join(root, "tests", "results", "harness")
		if run.err = os.MkdirAll(base, 0o755); run.err != nil {
			return
		}
		run.dir, run.err = os.MkdirTemp(base, "run-")
	})
	return run.dir, run.err
}

// Binary builds cmd/pqlite with the pqlite_regress tag once per test binary
// and returns its path. Call RunMain from TestMain to remove the build.
func Binary(t testing.TB) string {
	t.Helper()
	b := build
	b.once.Do(func() {
		root, err := repoRoot()
		if err != nil {
			b.err = err
			return
		}
		dir, err := runDir()
		if err != nil {
			b.err = err
			return
		}
		b.path = filepath.Join(dir, "pqlite")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-tags", "pqlite_regress", "-o", b.path, "./cmd/pqlite")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("building pqlite: %v\n%s", err, out)
		}
	})
	if b.err != nil {
		t.Fatal(b.err)
	}
	return b.path
}

// RunMain runs the tests of a package. It removes tests/results/harness/run-*
// (the build and the data directories) if they passed and keeps it, naming it
// on stderr, if they failed.
func RunMain(m *testing.M) int {
	code := m.Run()
	if run.dir != "" {
		if code == 0 {
			os.RemoveAll(run.dir)
		} else {
			fmt.Fprintf(os.Stderr, "harness: kept %s for inspection\n", run.dir)
		}
	}
	return code
}

// repoRoot returns pqlite's root: the nearest directory above the working directory that holds cmd/pqregress. Inside
// sqlraft, go.mod is further up.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "cmd", "pqregress")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("cmd/pqregress not found above the working directory")
		}
		dir = parent
	}
}

// logBuffer keeps the tail of the server's stderr and reports the ready line.
type logBuffer struct {
	mu    sync.Mutex
	buf   []byte
	ready chan struct{}
	seen  bool
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	if !l.seen && bytes.Contains(l.buf, []byte(readyLine)) {
		l.seen = true
		close(l.ready)
	}
	if len(l.buf) > logCap {
		l.buf = l.buf[len(l.buf)-logCap:]
	}
	return len(p), nil
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.buf)
}

// Server is a running pqlite process started by Start.
type Server struct {
	PID  int
	Host string
	Port int
	Dir  string // the data directory

	password string
	t        testing.TB
	cmd      *exec.Cmd
	exited   chan struct{}
	waitErr  error
	wd       *Watchdog
	log      *logBuffer
	stopOnce sync.Once
	stopErr  error
}

// Options configures StartWith.
type Options struct {
	Auth     string           // "trust" (the default) or "scram-sha-256"
	Password string           // PQLITE_PASSWORD of the server, and the DSN password
	Settings []string         // name=value, each passed as -c
	Prepare  func(dir string) // runs on the data directory after initdb and before the server starts
}

// Start is StartWith for a trust server with the given settings.
func Start(t testing.TB, settings ...string) *Server {
	t.Helper()
	return StartWith(t, Options{Settings: settings})
}

// StartWith runs initdb in a new data directory under tests/results/harness,
// starts pqlite serve there on a free port, and waits for the ready line. The
// server is stopped when the test ends, and the data directory is removed
// unless the test failed. A watchdog kills the server above WatchdogLimit and
// fails the test.
func StartWith(t testing.TB, o Options) *Server {
	t.Helper()
	bin := Binary(t)
	rd, err := runDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(rd, "data-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("data directory kept: %s", dir)
		} else {
			os.RemoveAll(dir)
		}
	})
	env := serverEnv(os.Environ())

	initdb := exec.Command(bin, "initdb", "-D", dir, "-U", User)
	initdb.Env = env
	initdb.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if out, err := runWithTimeout(initdb, readyTimeout); err != nil {
		t.Fatalf("pqlite initdb: %v\n%s", err, out)
	}
	if o.Prepare != nil {
		o.Prepare(dir)
	}

	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	auth := o.Auth
	if auth == "" {
		auth = "trust"
	}
	args := []string{"serve", "-D", dir, "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", User, "--auth", auth}
	for _, s := range o.Settings {
		args = append(args, "-c", s)
	}
	s := &Server{
		Host:     "127.0.0.1",
		Port:     port,
		Dir:      dir,
		password: o.Password,
		t:        t,
		cmd:      exec.Command(bin, args...),
		exited:   make(chan struct{}),
		log:      &logBuffer{ready: make(chan struct{})},
	}
	s.cmd.Env = env
	if o.Password != "" {
		s.cmd.Env = append(s.cmd.Env, "PQLITE_PASSWORD="+o.Password)
	}
	s.cmd.Stderr = s.log
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.PID = s.cmd.Process.Pid
	go func() {
		s.waitErr = s.cmd.Wait()
		close(s.exited)
	}()
	s.wd = StartWatchdog(s.PID, WatchdogLimit, WatchdogInterval, func(rss int64) {
		s.cmd.Process.Kill()
		t.Errorf("pqlite pid %d: RSS %d MB above the %d MB watchdog limit; killed", s.PID, rss>>20, int64(WatchdogLimit)>>20)
	})
	t.Cleanup(func() {
		if hwm, err := ReadHWM(s.PID); err == nil {
			t.Logf("pqlite pid %d: VmHWM %.1f MB", s.PID, float64(hwm)/(1<<20))
		}
		if err := s.Stop(); err != nil {
			t.Error(err)
		}
		t.Logf("pqlite pid %d: peak sampled RSS %.1f MB", s.PID, float64(s.wd.Peak())/(1<<20))
		if t.Failed() {
			t.Logf("pqlite stderr:\n%s", s.log)
		}
	})

	select {
	case <-s.log.ready:
	case <-s.exited:
		t.Fatalf("pqlite serve exited before it was ready: %v\n%s", s.waitErr, s.log)
	case <-time.After(readyTimeout):
		t.Fatalf("pqlite serve not ready after %v\n%s", readyTimeout, s.log)
	}
	return s
}

// serverEnv drops the variables that would change the Go runtime of the
// server: it enforces its own limits.
func serverEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, "GOMEMLIMIT=") && !strings.HasPrefix(e, "GOGC=") && !strings.HasPrefix(e, "GODEBUG=") {
			out = append(out, e)
		}
	}
	return out
}

func runWithTimeout(cmd *exec.Cmd, d time.Duration) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	timer := time.AfterFunc(d, func() { cmd.Process.Kill() })
	defer timer.Stop()
	err := cmd.Wait()
	return out.Bytes(), err
}

// Addr returns the TCP address the server listens on.
func (s *Server) Addr() string { return fmt.Sprintf("%s:%d", s.Host, s.Port) }

// DSN returns a connection string for pgx and pgconn.
func (s *Server) DSN() string {
	dsn := fmt.Sprintf("host=%s port=%d user=%s dbname=%s sslmode=disable", s.Host, s.Port, User, Database)
	if s.password != "" {
		dsn += " password=" + s.password
	}
	return dsn
}

// RSS returns the current resident set size of the server in bytes.
func (s *Server) RSS() (int64, error) { return ReadRSS(s.PID) }

// Anon returns the anonymous resident memory of the server in bytes.
func (s *Server) Anon() (int64, error) { return ReadAnon(s.PID) }

// HWM returns the peak resident set size of the server in bytes.
func (s *Server) HWM() (int64, error) { return ReadHWM(s.PID) }

// WatchdogFired reports whether the watchdog killed the server.
func (s *Server) WatchdogFired() bool { return s.wd.Exceeded() != 0 }

// Log returns the tail of the server's stderr.
func (s *Server) Log() string { return s.log.String() }

// Stop is Terminate, once: it returns the error of the first call, which is
// non-nil if the kill was needed or the exit status was not 0. It is safe to
// call more than once.
func (s *Server) Stop() error {
	s.stopOnce.Do(func() {
		_, s.stopErr = s.Terminate()
		s.wd.Stop()
	})
	return s.stopErr
}

// Terminate sends SIGTERM and returns how long the server took to
// exit and its exit error: nil for status 0. It kills the server and returns
// an error if it is still running after five seconds.
func (s *Server) Terminate() (time.Duration, error) {
	start := time.Now()
	s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
		return time.Since(start), s.waitErr
	case <-time.After(stopTimeout):
		s.cmd.Process.Kill()
		<-s.exited
		return time.Since(start), fmt.Errorf("pqlite pid %d did not exit within %v of SIGTERM; killed", s.PID, stopTimeout)
	}
}

// Connect opens one session over TCP.
func (s *Server) Connect(ctx context.Context) (*pgconn.PgConn, error) {
	return pgconn.Connect(ctx, s.DSN())
}

// ConnectN opens n sessions, a few at a time, and closes them when the test
// ends. It fails the test if any connection fails.
func (s *Server) ConnectN(t testing.TB, n int) []*pgconn.PgConn {
	t.Helper()
	conns := make([]*pgconn.PgConn, n)
	errs := make([]error, n)
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i := range conns {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			conns[i], errs[i] = s.Connect(ctx)
		}()
	}
	wg.Wait()
	t.Cleanup(func() {
		for _, c := range conns {
			if c != nil {
				c.Close(context.Background())
			}
		}
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("session %d of %d: %v", i+1, n, err)
		}
	}
	return conns
}

// Exec runs sql over the simple protocol and discards the results.
func Exec(ctx context.Context, c *pgconn.PgConn, sql string) error {
	_, err := c.Exec(ctx, sql).ReadAll()
	return err
}

// SQLState returns the SQLSTATE code of a server error, or "" if err is not one.
func SQLState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// DialTCP connects to addr. A rcvbuf or sndbuf above 0 sets SO_RCVBUF or
// SO_SNDBUF before the connection, which limits what the kernel buffers for a
// client that does not read or a server that does not read.
func DialTCP(addr string, rcvbuf, sndbuf int) (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	d.Control = func(_, _ string, rc syscall.RawConn) error {
		var serr error
		if err := rc.Control(func(fd uintptr) {
			if rcvbuf > 0 {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, rcvbuf)
			}
			if sndbuf > 0 && serr == nil {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, sndbuf)
			}
		}); err != nil {
			return err
		}
		return serr
	}
	return d.Dial("tcp", addr)
}
