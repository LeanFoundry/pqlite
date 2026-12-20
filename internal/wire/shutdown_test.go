package wire

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

// blockHandler serves sessions whose "block" query waits for its context.
type blockHandler struct{ started chan struct{} }

func (h blockHandler) Open(context.Context, Startup) (Session, error) {
	return blockSession{h.started}, nil
}

type blockSession struct{ started chan struct{} }

func (blockSession) Params() []Param { return nil }
func (blockSession) TxStatus() byte  { return 'I' }
func (blockSession) Close()          {}

func (s blockSession) Simple(ctx context.Context, sql string, w Results) error {
	if sql == "block" {
		s.started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	w.Complete("SELECT 0")
	return nil
}

type testClient struct {
	cli net.Conn
	fe  *pgproto3.Frontend
	pid uint32 // from BackendKeyData
	key []byte
}

func connectClient(t *testing.T, addr string) *testClient {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	c := &testClient{cli: nc, fe: pgproto3.NewFrontend(nc, nc)}
	c.fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres"}})
	if err := c.fe.Flush(); err != nil {
		t.Fatal(err)
	}
	c.readUntilReady(t)
	return c
}

func (c *testClient) receive(t *testing.T) pgproto3.BackendMessage {
	t.Helper()
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	m, err := c.fe.Receive()
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	return m
}

func (c *testClient) readUntilReady(t *testing.T) {
	t.Helper()
	for {
		switch m := c.receive(t).(type) {
		case *pgproto3.BackendKeyData:
			c.pid, c.key = m.ProcessID, append([]byte(nil), m.SecretKey...)
		case *pgproto3.ReadyForQuery:
			return
		}
	}
}

func (c *testClient) query(t *testing.T, sql string) {
	t.Helper()
	c.fe.Send(&pgproto3.Query{String: sql})
	if err := c.fe.Flush(); err != nil {
		t.Fatal(err)
	}
}

// expectAdminShutdown fails unless the next message is FATAL 57P01 and the
// connection closes after it.
func (c *testClient) expectAdminShutdown(t *testing.T, what string) {
	t.Helper()
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "57P01" || e.Message != "terminating connection due to administrator command" {
		t.Fatalf("%s: got %+v, want FATAL 57P01 terminating connection due to administrator command", what, e)
	}
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("%s: got %T after the FATAL, want the connection closed", what, m)
	}
}

func TestShutdownSendsAdminShutdownToEverySession(t *testing.T) {
	h := blockHandler{started: make(chan struct{}, 1)}
	s, err := NewServer(Config{Handler: h, User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(ln) }()

	idle := connectClient(t, ln.Addr().String())
	running := connectClient(t, ln.Addr().String())
	running.query(t, "block")
	<-h.started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v after %v", err, time.Since(start))
	}
	idle.expectAdminShutdown(t, "idle session")
	running.expectAdminShutdown(t, "session running a statement")
	if err := <-served; err != ErrServerClosed {
		t.Fatalf("Serve after Shutdown = %v, want ErrServerClosed", err)
	}
	if nc, err := net.Dial("tcp", ln.Addr().String()); err == nil {
		nc.Close()
		t.Fatal("the listener still accepts after Shutdown")
	}
}

// A connection still in startup is dropped without a message, as PostgreSQL
// does.
func TestShutdownDropsStartingConnectionsSilently(t *testing.T) {
	s, err := NewServer(Config{Handler: stubHandler{}, User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	// Let the server accept it and block in the startup read.
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := pgproto3.NewFrontend(nc, nc).Receive(); m != nil || !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Receive = %v, %v; want EOF and no message", m, err)
	}
}

// A session that ignores its context must not hold Shutdown past the caller's
// deadline: the connection is closed and the deadline error returned.
func TestShutdownGivesUpAtTheDeadline(t *testing.T) {
	release, started := make(chan struct{}), make(chan struct{})
	defer close(release)
	s, err := NewServer(Config{Handler: stuckHandler{release, started}, User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	c := connectClient(t, ln.Addr().String())
	c.query(t, "stuck")
	<-started // Shutdown before the query starts would end the idle session instead

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.Shutdown(ctx); err != context.DeadlineExceeded {
		t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Shutdown took %v with a 300 ms deadline", d)
	}
}

type stuckHandler struct{ release, started chan struct{} }

func (h stuckHandler) Open(context.Context, Startup) (Session, error) {
	return stuckSession{h.release, h.started}, nil
}

type stuckSession struct{ release, started chan struct{} }

func (stuckSession) Params() []Param { return nil }
func (stuckSession) TxStatus() byte  { return 'I' }
func (stuckSession) Close()          {}

func (s stuckSession) Simple(context.Context, string, Results) error {
	close(s.started)
	<-s.release
	return nil
}

// A session that waits for inbound budget is told to shut down at once, not
// when its recv_timeout ends.
func TestShutdownWakesASessionWaitingForBudget(t *testing.T) {
	release, started := make(chan struct{}), make(chan struct{})
	s, err := NewServer(Config{Handler: stuckHandler{release, started}, User: "postgres", InboundBudget: 200 << 10})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	holder := connectClient(t, ln.Addr().String())
	waiter := connectClient(t, ln.Addr().String())
	holder.query(t, strings.Repeat("x", 150<<10)) // holds 150 KB of the budget while its statement runs
	<-started
	waiter.query(t, strings.Repeat("y", 150<<10)) // waits for them
	time.Sleep(100 * time.Millisecond)            // until the connection has read the header and waits

	shutdown := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		shutdown <- s.Shutdown(ctx)
	}()
	waiter.expectAdminShutdown(t, "session waiting for budget")
	close(release)
	if err := <-shutdown; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
