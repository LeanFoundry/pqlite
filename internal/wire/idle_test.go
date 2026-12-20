package wire

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// idleHandler serves sessions that are in a transaction after "begin", say so
// in IdleTimeout (as the transaction timeout if txTimeout), send a WARNING for
// "warn" and fail "fatal" with a FATAL error. closed gets a value when a
// session's Close runs. "notices" sends many notices, then waits for release.
type idleHandler struct {
	timeout   time.Duration
	txTimeout bool
	closed    chan struct{}
	release   chan struct{}
}

func (h idleHandler) Open(context.Context, Startup) (Session, error) {
	return &idleSession{h: h}, nil
}

type idleSession struct {
	h  idleHandler
	tx bool
}

func (*idleSession) Params() []Param { return nil }
func (s *idleSession) TxStatus() byte {
	if s.tx {
		return 'T'
	}
	return 'I'
}
func (s *idleSession) Close() { s.h.closed <- struct{}{} }

func (s *idleSession) IdleTimeout() (time.Duration, bool) {
	if s.tx {
		return s.h.timeout, s.h.txTimeout
	}
	return 0, false
}

func (s *idleSession) Simple(_ context.Context, sql string, w Results) error {
	switch sql {
	case "begin":
		s.tx = true
		w.Complete("BEGIN")
	case "fatal":
		e := pgerr.New(pgerr.TransactionTimeout, "terminating connection due to transaction timeout")
		e.Severity = "FATAL"
		return e
	case "warn":
		e := pgerr.New("25P01", "there is no transaction in progress")
		e.Severity = "WARNING"
		w.Notice(e)
		w.Complete("COMMIT")
	case "notices":
		e := pgerr.New("00000", "progress")
		e.Severity = "NOTICE"
		for i := 0; i < 1000; i++ {
			w.Notice(e)
		}
		<-s.h.release
		w.Complete("DO")
	}
	return nil
}

func idleServer(t *testing.T, h Handler) string {
	t.Helper()
	s, err := NewServer(Config{Handler: h, User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
	return ln.Addr().String()
}

func TestNoticeIsSentBeforeCommandComplete(t *testing.T) {
	addr := idleServer(t, idleHandler{closed: make(chan struct{}, 1)})
	c := connectClient(t, addr)
	c.query(t, "warn")
	n, ok := c.receive(t).(*pgproto3.NoticeResponse)
	if !ok || n.Severity != "WARNING" || n.Code != "25P01" || n.Message != "there is no transaction in progress" {
		t.Fatalf("got %+v, want WARNING 25P01 there is no transaction in progress", n)
	}
	if _, ok := c.receive(t).(*pgproto3.CommandComplete); !ok {
		t.Fatal("no CommandComplete after the notice")
	}
}

// Notices are flushed as they accumulate, so a statement that raises many of
// them does not hold them all in memory until it ends.
func TestNoticesAreFlushedWhileTheStatementRuns(t *testing.T) {
	h := idleHandler{closed: make(chan struct{}, 1), release: make(chan struct{})}
	addr := idleServer(t, h)
	c := connectClient(t, addr)
	defer close(h.release)
	c.query(t, "notices")
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	m, err := c.fe.Receive()
	if err != nil {
		t.Fatalf("no notice arrived while the statement was running: %v", err)
	}
	if _, ok := m.(*pgproto3.NoticeResponse); !ok {
		t.Fatalf("got %T, want a NoticeResponse", m)
	}
}

func TestIdleTimeoutEndsTheSession(t *testing.T) {
	h := idleHandler{timeout: 300 * time.Millisecond, closed: make(chan struct{}, 1)}
	addr := idleServer(t, h)
	c := connectClient(t, addr)

	// Outside a transaction the session asks for no timeout.
	time.Sleep(500 * time.Millisecond)
	c.query(t, "warn")
	c.readUntilReady(t)

	c.query(t, "begin")
	c.readUntilReady(t)
	begin := time.Now()
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "25P03" || e.Message != "terminating connection due to idle-in-transaction timeout" {
		t.Fatalf("got %+v, want FATAL 25P03 terminating connection due to idle-in-transaction timeout", e)
	}
	if d := time.Since(begin); d < 250*time.Millisecond || d > 3*time.Second {
		t.Errorf("FATAL after %v, want about 300 ms", d)
	}
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("got %T after the FATAL, want the connection closed", m)
	}
	select {
	case <-h.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Session.Close did not run after the idle timeout")
	}
}

// The idle wait ends with the error of the timeout that IdleTimeout says it is.
func TestIdleTimeoutOfTheTransaction(t *testing.T) {
	h := idleHandler{timeout: 300 * time.Millisecond, txTimeout: true, closed: make(chan struct{}, 1)}
	addr := idleServer(t, h)
	c := connectClient(t, addr)
	c.query(t, "begin")
	c.readUntilReady(t)
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "25P04" || e.Message != "terminating connection due to transaction timeout" {
		t.Fatalf("got %+v, want FATAL 25P04 terminating connection due to transaction timeout", e)
	}
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("got %T after the FATAL, want the connection closed", m)
	}
	select {
	case <-h.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Session.Close did not run after the transaction timeout")
	}
}

// expectFatalClose fails unless the next message is FATAL with code and the connection closes after it, with no
// ReadyForQuery.
func (c *testClient) expectFatalClose(t *testing.T, what, code string) {
	t.Helper()
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != code {
		t.Fatalf("%s: got %+v, want FATAL %s", what, e, code)
	}
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("%s: got %T after the FATAL, want the connection closed without ReadyForQuery", what, m)
	}
}

// An error with severity FATAL is sent and ends the connection, with no ReadyForQuery (F18); Session.Close runs.
func TestFatalErrorClosesTheConnection(t *testing.T) {
	h := idleHandler{closed: make(chan struct{}, 1)}
	addr := idleServer(t, h)
	c := connectClient(t, addr)
	c.query(t, "fatal")
	c.expectFatalClose(t, "Query", "25P04")
	select {
	case <-h.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Session.Close did not run after the FATAL")
	}
}

func TestFatalErrorInTheExtendedProtocol(t *testing.T) {
	fatalErr := &pgerr.Error{Severity: "FATAL", Code: pgerr.TransactionTimeout, Message: "terminating connection due to transaction timeout"}
	for _, kind := range []string{"Parse", "Execute", "Sync"} {
		t.Run(kind, func(t *testing.T) {
			f := &extFake{errs: map[string]error{kind: fatalErr}}
			c, _ := connectExt(t, f)
			c.send(t, &pgproto3.Parse{Query: "select 1"}, &pgproto3.Bind{}, &pgproto3.Execute{}, &pgproto3.Sync{})
			for {
				m := c.receive(t)
				if e, ok := m.(*pgproto3.ErrorResponse); ok {
					if e.Severity != "FATAL" || e.Code != "25P04" {
						t.Fatalf("got %+v, want FATAL 25P04", e)
					}
					break
				}
				if _, ok := m.(*pgproto3.ReadyForQuery); ok {
					t.Fatalf("ReadyForQuery before the FATAL")
				}
			}
			c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
			if m, err := c.fe.Receive(); err == nil {
				t.Fatalf("got %T after the FATAL, want the connection closed without ReadyForQuery", m)
			}
		})
	}
}
