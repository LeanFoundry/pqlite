package wire

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

type stubHandler struct{}

func (stubHandler) Open(context.Context, Startup) (Session, error) { return stubSession{}, nil }

type stubSession struct{}

func (stubSession) Params() []Param                               { return nil }
func (stubSession) TxStatus() byte                                { return 'I' }
func (stubSession) Simple(context.Context, string, Results) error { return nil }
func (stubSession) Close()                                        {}

type tempError struct{}

func (tempError) Error() string   { return "accept: too many open files" }
func (tempError) Timeout() bool   { return false }
func (tempError) Temporary() bool { return true }

// flakyListener fails its first Accept calls with a temporary error, then
// hands out the connections sent on conns.
type flakyListener struct {
	failures atomic.Int32
	conns    chan net.Conn
	done     chan struct{}
	once     sync.Once
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if l.failures.Add(-1) >= 0 {
		return nil, tempError{}
	}
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *flakyListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *flakyListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestServeRetriesTemporaryAcceptErrors(t *testing.T) {
	s, err := NewServer(Config{Handler: stubHandler{}})
	if err != nil {
		t.Fatal(err)
	}
	ln := &flakyListener{conns: make(chan net.Conn, 1), done: make(chan struct{})}
	ln.failures.Store(3)
	served := make(chan error, 1)
	start := time.Now()
	go func() { served <- s.Serve(ln) }()

	cli, srv := net.Pipe()
	defer cli.Close()
	ln.conns <- srv
	fe := pgproto3.NewFrontend(cli, cli)
	fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": ""}})
	cli.SetDeadline(time.Now().Add(5 * time.Second))
	go fe.Flush()
	received := make(chan any, 1)
	go func() {
		m, err := fe.Receive()
		if err != nil {
			received <- err
			return
		}
		received <- m
	}()
	select {
	case err := <-served:
		t.Fatalf("Serve returned %v after a temporary Accept error", err)
	case m := <-received:
		if _, ok := m.(*pgproto3.ErrorResponse); !ok {
			t.Fatalf("got %v, want the server's ErrorResponse for the missing user", m)
		}
	}
	if d := time.Since(start); d < 35*time.Millisecond {
		t.Fatalf("three retries took %v, want at least 5+10+20 ms of backoff", d)
	}
	s.Close()
	if err := <-served; err != ErrServerClosed {
		t.Fatalf("Serve after Close = %v", err)
	}
}

func TestNewServerRejectsNonASCIIPassword(t *testing.T) {
	for _, pw := range []string{"pässword", "tab\there", "nul\x00", "del\x7f", "日本語"} {
		_, err := NewServer(Config{Auth: AuthSCRAM, Password: pw})
		if err == nil || !strings.Contains(err.Error(), "non-ASCII passwords are not supported in pqlite yet") {
			t.Errorf("password %q: error %v, want non-ASCII passwords are not supported in pqlite yet", pw, err)
		}
	}
	if _, err := NewServer(Config{Auth: AuthSCRAM, Password: ` !"~ azAZ09`}); err != nil {
		t.Fatalf("printable ASCII password refused: %v", err)
	}
	if _, err := NewServer(Config{Auth: AuthTrust, Password: "pässword"}); err != nil {
		t.Fatalf("trust auth ignores the password: %v", err)
	}
}

// A message of up to pqlite.max_message_size can be admitted, whatever that is.
func TestInboundBudgetFitsTheLargestMessage(t *testing.T) {
	for _, c := range []struct{ max, want int64 }{
		{0, 16 << 20}, // the default 8 MB
		{8 << 20, 16 << 20},
		{32 << 20, 64 << 20},
		{1 << 30, 2 << 30},
	} {
		s, err := NewServer(Config{MaxMessageSize: int(c.max)})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.cfg.InboundBudget; got != c.want {
			t.Errorf("max_message_size %d: inbound budget %d, want %d", c.max, got, c.want)
		}
	}
}
