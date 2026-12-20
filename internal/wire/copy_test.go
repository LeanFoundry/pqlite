package wire

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// copyFake serves sessions that run COPY through Copier. "in" reads CopyData
// until CopyDone, "timeout" does the same under a 300 ms statement timeout,
// "inpay" adds the payloads read so far to the error it reports, "innotice"
// sends a NOTICE after each payload, "out" sends two rows, "bad" fails and
// "ping" completes. Each COPY IN reports "rows <payloads joined by |>" or
// "error <code> <message>" on ev; the payloads are kept until the end to show
// that Next copies them. If conn is not nil, COPY IN sends it the connection.
type copyFake struct {
	ev   chan string
	conn chan *conn
}

func (f copyFake) Open(context.Context, Startup) (Session, error) { return &copySession{f: f}, nil }

type copySession struct {
	f    copyFake
	stmt string // the statement of the last Parse
}

func (*copySession) Params() []Param { return nil }
func (*copySession) TxStatus() byte  { return 'I' }
func (*copySession) Close()          {}

func (s *copySession) Simple(ctx context.Context, sql string, w Results) error {
	switch sql {
	case "bad":
		return pgerr.New("42601", "bad")
	case "out":
		w.(Copier).CopyOut(2)
		w.(Copier).CopyData([]byte("1\ta\n"))
		w.(Copier).CopyData([]byte("2\tb\n"))
		w.(Copier).CopyDone()
		w.Complete("COPY 2")
	case "in", "timeout", "inpay", "innotice":
		if sql == "timeout" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
		}
		r, err := w.(Copier).CopyIn(2)
		if err != nil {
			return err
		}
		select {
		case s.f.conn <- connOf(w):
		default:
		}
		var kept [][]byte
		rows := func() string {
			var rows []string
			for _, p := range kept {
				rows = append(rows, string(p))
			}
			return strings.Join(rows, "|")
		}
		for {
			p, err := r.Next(ctx)
			if err == io.EOF {
				s.f.ev <- "rows " + rows()
				w.Complete(fmt.Sprintf("COPY %d", len(kept)))
				return nil
			}
			if err != nil {
				var pe *pgerr.Error
				if errors.Is(err, context.DeadlineExceeded) {
					err = pgerr.New("57014", "canceling statement due to statement timeout")
				}
				msg := err.Error()
				if errors.As(err, &pe) {
					msg = pe.Code + " " + pe.Message
				}
				if sql == "inpay" {
					msg += " after " + rows()
				}
				s.f.ev <- "error " + msg
				return err
			}
			kept = append(kept, p)
			if sql == "innotice" {
				e := pgerr.New("00000", "got %d bytes", len(p))
				e.Severity = "NOTICE"
				w.Notice(e)
			}
		}
	default:
		w.Complete("SELECT 0")
	}
	return nil
}

// Extended runs the statement of the last Parse as Simple does.
func (s *copySession) Parse(_ context.Context, _, sql string, _ []uint32) error {
	s.stmt = sql
	return nil
}
func (*copySession) Bind(context.Context, string, string, []int16, [][]byte, []int16) error {
	return nil
}
func (*copySession) DescribeStatement(context.Context, string) ([]uint32, []Column, bool, error) {
	return []uint32{}, nil, false, nil
}
func (*copySession) DescribePortal(context.Context, string) ([]Column, bool, error) {
	return nil, false, nil
}
func (s *copySession) Execute(ctx context.Context, _ string, _ int, w Results) (bool, error) {
	return false, s.Simple(ctx, s.stmt, w)
}
func (*copySession) CloseStatement(string) error { return nil }
func (*copySession) ClosePortal(string) error    { return nil }
func (*copySession) Sync(context.Context) error  { return nil }

func connOf(w Results) *conn {
	if x, ok := w.(execResults); ok {
		return x.c
	}
	return w.(*results).c
}

// copyClient connects to a server with cfg (its Handler and User are set here).
func copyClient(t *testing.T, cfg Config) (*testClient, copyFake, string, *Server) {
	t.Helper()
	f := copyFake{ev: make(chan string, 16), conn: make(chan *conn, 1)}
	cfg.Handler, cfg.User = f, "postgres"
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
	addr := ln.Addr().String()
	return connectClient(t, addr), f, addr, s
}

func (f copyFake) event(t *testing.T) string {
	t.Helper()
	select {
	case e := <-f.ev:
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("the session reported nothing")
		return ""
	}
}

// expectCopyIn reads the CopyInResponse of a two-column text COPY.
func (c *testClient) expectCopyIn(t *testing.T) {
	t.Helper()
	m, ok := c.receive(t).(*pgproto3.CopyInResponse)
	if !ok || m.OverallFormat != 0 || fmt.Sprint(m.ColumnFormatCodes) != "[0 0]" {
		t.Fatalf("got %+v, want CopyInResponse with text format and 2 columns", m)
	}
}

// expectError reads an ErrorResponse and the ReadyForQuery after it.
func (c *testClient) expectError(t *testing.T, code, msg string) {
	t.Helper()
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Code != code || e.Message != msg {
		t.Fatalf("got %+v, want %s %q", e, code, msg)
	}
	if _, ok := c.receive(t).(*pgproto3.ReadyForQuery); !ok {
		t.Fatal("no ReadyForQuery after the error")
	}
}

// expectComplete reads a CommandComplete and the ReadyForQuery after it.
func (c *testClient) expectComplete(t *testing.T, tag string) {
	t.Helper()
	m, ok := c.receive(t).(*pgproto3.CommandComplete)
	if !ok || string(m.CommandTag) != tag {
		t.Fatalf("got %+v, want CommandComplete %s", m, tag)
	}
	if _, ok := c.receive(t).(*pgproto3.ReadyForQuery); !ok {
		t.Fatal("no ReadyForQuery after the CommandComplete")
	}
}

// ping shows that the connection is in step again.
func (c *testClient) ping(t *testing.T) {
	t.Helper()
	c.query(t, "ping")
	c.expectComplete(t, "SELECT 0")
}

func TestCopyIn(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.query(t, "in")
	c.expectCopyIn(t)
	// A payload may end anywhere in a line and may be empty; equal sizes make
	// pgproto3's reused buffer overwrite a payload that was not copied.
	c.send(t, &pgproto3.CopyData{Data: []byte("1\tab")}, &pgproto3.CopyData{Data: []byte("\n2\tx")},
		&pgproto3.CopyData{}, &pgproto3.CopyData{Data: []byte("yz\n3")}, &pgproto3.CopyDone{})
	c.expectComplete(t, "COPY 4")
	if got := f.event(t); got != "rows 1\tab|\n2\tx||yz\n3" {
		t.Fatalf("got %q", got)
	}
	c.ping(t)
}

// Messages over 64 KB reserve inbound budget and make endMessage reset pgproto3:
// the payloads are copied, the budget is back after the last one, and a NOTICE
// the session sent between two Next calls is not lost with the reset.
func TestCopyInLargeMessages(t *testing.T) {
	c, f, _, s := copyClient(t, Config{})
	c.query(t, "innotice")
	c.expectCopyIn(t)
	const size = 100 << 10
	a, b := strings.Repeat("a", size), strings.Repeat("b", size)
	c.send(t, &pgproto3.CopyData{Data: []byte(a)}, &pgproto3.CopyData{Data: []byte(b)}, &pgproto3.CopyDone{})
	for i := 0; i < 2; i++ {
		n, ok := c.receive(t).(*pgproto3.NoticeResponse)
		if !ok || n.Message != fmt.Sprintf("got %d bytes", size) {
			t.Fatalf("notice %d: got %+v, want NOTICE got %d bytes", i, n, size)
		}
	}
	c.expectComplete(t, "COPY 2")
	if got := f.event(t); got != "rows "+a+"|"+b {
		t.Fatalf("payloads differ (%d bytes)", len(got))
	}
	s.budget.mu.Lock()
	free := s.budget.free
	s.budget.mu.Unlock()
	if free != 16<<20 {
		t.Fatalf("inbound budget is %d after the COPY, want %d", free, 16<<20)
	}
}

func TestCopyInIgnoresFlushAndSync(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.query(t, "in")
	c.expectCopyIn(t)
	c.send(t, &pgproto3.Flush{}, &pgproto3.CopyData{Data: []byte("a")}, &pgproto3.Sync{}, &pgproto3.Sync{},
		&pgproto3.CopyData{Data: []byte("b")}, &pgproto3.Flush{}, &pgproto3.CopyDone{})
	c.expectComplete(t, "COPY 2") // one ReadyForQuery only, none for a Sync
	if got := f.event(t); got != "rows a|b" {
		t.Fatalf("got %q", got)
	}
	c.ping(t)
}

// copyExecute starts the COPY IN statement of the extended protocol. Execute
// runs under the Sync of the pipeline, which COPY IN ignores, so a second Sync
// ends the query.
func (c *testClient) copyExecute(t *testing.T, sql string) {
	t.Helper()
	c.send(t, &pgproto3.Parse{Query: sql}, &pgproto3.Bind{}, &pgproto3.Execute{}, &pgproto3.Sync{})
	if _, ok := c.receive(t).(*pgproto3.ParseComplete); !ok {
		t.Fatal("no ParseComplete")
	}
	if _, ok := c.receive(t).(*pgproto3.BindComplete); !ok {
		t.Fatal("no BindComplete")
	}
	c.expectCopyIn(t)
}

func TestCopyInExtendedProtocol(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.copyExecute(t, "in")
	c.send(t, &pgproto3.CopyData{Data: []byte("x\n")}, &pgproto3.CopyDone{}, &pgproto3.Sync{})
	c.expectComplete(t, "COPY 1")
	if got := f.event(t); got != "rows x\n" {
		t.Fatalf("got %q", got)
	}
}

func TestCopyInFail(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.query(t, "in")
	c.expectCopyIn(t)
	c.send(t, &pgproto3.CopyData{Data: []byte("a")}, &pgproto3.CopyFail{Message: "boom"})
	c.expectError(t, "57014", "COPY from stdin failed: boom")
	if got := f.event(t); got != "error 57014 COPY from stdin failed: boom" {
		t.Fatalf("got %q", got)
	}
	// The client may still have data in flight: it is dropped, not a protocol error.
	c.send(t, &pgproto3.CopyData{Data: []byte("b")}, &pgproto3.CopyDone{}, &pgproto3.CopyFail{Message: "again"})
	c.ping(t)
}

// After the error the extended protocol discards messages until Sync, and one
// Sync gives exactly one ReadyForQuery.
func TestCopyInFailInTheExtendedProtocol(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.copyExecute(t, "in")
	c.send(t, &pgproto3.CopyFail{Message: "boom"}, &pgproto3.CopyData{Data: []byte("b")}, &pgproto3.CopyDone{},
		&pgproto3.Describe{ObjectType: 'S'}, &pgproto3.Sync{})
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Code != "57014" || e.Message != "COPY from stdin failed: boom" {
		t.Fatalf("got %+v, want 57014 COPY from stdin failed: boom", e)
	}
	if _, ok := c.receive(t).(*pgproto3.ReadyForQuery); !ok {
		t.Fatal("no ReadyForQuery after the Sync")
	}
	c.ping(t) // a second ReadyForQuery would show here
	if got := f.event(t); got != "error 57014 COPY from stdin failed: boom" {
		t.Fatalf("got %q", got)
	}
}

// expectLost reads what PostgreSQL sends for a message that may not arrive
// during COPY IN: the ERROR, then FATAL 08P01 and the end of the connection.
func (c *testClient) expectLost(t *testing.T, msg string) {
	t.Helper()
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "ERROR" || e.Code != "08P01" || e.Message != msg {
		t.Fatalf("got %+v, want ERROR 08P01 %q", e, msg)
	}
	c.expectFatalClose(t, "after the stray message", "08P01")
}

func TestCopyInStrayMessage(t *testing.T) {
	raw := func(typ byte, n uint32) func(*testing.T, *testClient) {
		return func(t *testing.T, c *testClient) {
			frame := binary.BigEndian.AppendUint32([]byte{typ}, n)
			if _, err := c.cli.Write(frame); err != nil {
				t.Fatal(err)
			}
		}
	}
	msg := func(m pgproto3.FrontendMessage) func(*testing.T, *testClient) {
		return func(t *testing.T, c *testClient) { c.send(t, m) }
	}
	for _, tc := range []struct {
		name string
		send func(*testing.T, *testClient)
		typ  string
	}{
		{"Query", msg(&pgproto3.Query{String: "select 1"}), "0x51"},
		{"Terminate", msg(&pgproto3.Terminate{}), "0x58"},
		{"Describe", msg(&pgproto3.Describe{ObjectType: 'S'}), "0x44"},
		{"unknown type", raw('Z', 5), "0x5A"},
		{"huge Query", raw('Q', 1<<30), "0x51"}, // the type is refused before the size
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f, _, _ := copyClient(t, Config{})
			c.query(t, "in")
			c.expectCopyIn(t)
			c.send(t, &pgproto3.CopyData{Data: []byte("a")})
			tc.send(t, c)
			want := "unexpected message type " + tc.typ + " during COPY from stdin"
			c.expectLost(t, want)
			if got := f.event(t); got != "error 08P01 "+want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestCopyInStrayMessageInTheExtendedProtocol(t *testing.T) {
	c, _, _, _ := copyClient(t, Config{})
	c.copyExecute(t, "in")
	c.send(t, &pgproto3.Query{String: "select 1"})
	c.expectLost(t, "unexpected message type 0x51 during COPY from stdin")
}

// A message over max_message_size is refused before its body is read, in COPY
// as elsewhere.
func TestCopyInOversizedCopyData(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{MaxMessageSize: 100 << 10})
	c.query(t, "in")
	c.expectCopyIn(t)
	if _, err := c.cli.Write(binary.BigEndian.AppendUint32([]byte{'d'}, 4+200<<10)); err != nil {
		t.Fatal(err)
	}
	c.expectFatalClose(t, "CopyData over max_message_size", "54000")
	if got := f.event(t); !strings.HasPrefix(got, "error 54000 ") {
		t.Fatalf("got %q", got)
	}
}

// A client that stops in the middle of a message loses the connection without
// a reply: the stream has no known place left.
func TestCopyInReceiveTimeoutInsideCopyData(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{RecvTimeout: 300 * time.Millisecond})
	c.query(t, "in")
	c.expectCopyIn(t)
	frame, err := (&pgproto3.CopyData{Data: []byte("0123456789")}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := c.cli.Write(frame[:9]); err != nil {
		t.Fatal(err)
	}
	f.event(t) // the session got the error
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("got %T, want the connection closed without a reply", m)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Errorf("closed after %v, want about 300 ms", d)
	}
}

func TestCopyInConnectionClosed(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.query(t, "in")
	c.expectCopyIn(t)
	c.send(t, &pgproto3.CopyData{Data: []byte("a")})
	c.cli.Close()
	want := "error 08006 unexpected EOF on client connection with an open transaction"
	if got := f.event(t); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCopyOut(t *testing.T) {
	c, _, _, _ := copyClient(t, Config{})
	c.query(t, "out")
	m, ok := c.receive(t).(*pgproto3.CopyOutResponse)
	if !ok || m.OverallFormat != 0 || fmt.Sprint(m.ColumnFormatCodes) != "[0 0]" {
		t.Fatalf("got %+v, want CopyOutResponse with text format and 2 columns", m)
	}
	for _, want := range []string{"1\ta\n", "2\tb\n"} {
		d, ok := c.receive(t).(*pgproto3.CopyData)
		if !ok || string(d.Data) != want {
			t.Fatalf("got %+v, want CopyData %q", d, want)
		}
	}
	if _, ok := c.receive(t).(*pgproto3.CopyDone); !ok {
		t.Fatal("no CopyDone")
	}
	c.expectComplete(t, "COPY 2")
}

// A COPY that fails before CopyInResponse leaves the client sending its data.
func TestCopyDataAfterAFailedStatementIsDropped(t *testing.T) {
	c, _, _, _ := copyClient(t, Config{})
	c.query(t, "bad")
	c.expectError(t, "42601", "bad")
	c.send(t, &pgproto3.CopyData{Data: []byte("a\n")}, &pgproto3.CopyDone{}, &pgproto3.CopyFail{Message: "x"})
	c.ping(t)
}

// cancel sends a cancel request for c on a second connection.
func (c *testClient) cancel(t *testing.T, addr string) {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	fe := pgproto3.NewFrontend(nc, nc)
	fe.Send(&pgproto3.CancelRequest{ProcessID: c.pid, SecretKey: c.key})
	if err := fe.Flush(); err != nil {
		t.Fatal(err)
	}
	nc.SetReadDeadline(time.Now().Add(5 * time.Second))
	io.Copy(io.Discard, nc) // the server closes it once it has handled the request
}

func TestCopyInCancelInterruptsTheWait(t *testing.T) {
	c, f, addr, _ := copyClient(t, Config{})
	c.query(t, "in")
	c.expectCopyIn(t)
	c.send(t, &pgproto3.CopyData{Data: []byte("a")})
	start := time.Now()
	c.cancel(t, addr)
	c.expectError(t, "57014", "canceling statement due to user request")
	if got := f.event(t); got != "error context canceled" {
		t.Fatalf("got %q", got)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("cancel took %v", d)
	}
	c.send(t, &pgproto3.CopyData{Data: []byte("late")}, &pgproto3.CopyDone{})
	c.ping(t)
}

func TestCopyInCancelInTheExtendedProtocol(t *testing.T) {
	c, f, addr, _ := copyClient(t, Config{})
	c.copyExecute(t, "in")
	c.cancel(t, addr)
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Code != "57014" || e.Message != "canceling statement due to user request" {
		t.Fatalf("got %+v, want 57014 canceling statement due to user request", e)
	}
	if got := f.event(t); got != "error context canceled" {
		t.Fatalf("got %q", got)
	}
	c.send(t, &pgproto3.CopyData{Data: []byte("late")}, &pgproto3.CopyDone{}, &pgproto3.Sync{})
	if _, ok := c.receive(t).(*pgproto3.ReadyForQuery); !ok {
		t.Fatal("no ReadyForQuery after the Sync")
	}
	c.ping(t)
}

func TestCopyInTimeoutInterruptsTheWait(t *testing.T) {
	c, f, _, _ := copyClient(t, Config{})
	c.query(t, "timeout")
	c.expectCopyIn(t)
	start := time.Now()
	c.expectError(t, "57014", "canceling statement due to statement timeout")
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Errorf("error after %v, want about 300 ms", d)
	}
	if got := f.event(t); got != "error 57014 canceling statement due to statement timeout" {
		t.Fatalf("got %q", got)
	}
	c.send(t, &pgproto3.CopyDone{})
	c.ping(t)
}

func TestCopyInShutdownEndsTheWait(t *testing.T) {
	c, _, _, s := copyClient(t, Config{})
	c.query(t, "in")
	c.expectCopyIn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	c.expectAdminShutdown(t, "COPY IN wait")
}

// An interrupt does not cut a message that has begun: the message is read in
// full, the interrupt shows at the next boundary and the stream stays in step.
// The message is over 64 KB so that its reservation of inbound budget shows
// that the server is inside it.
func TestCopyInInterruptWaitsForTheMessageToEnd(t *testing.T) {
	c, f, addr, s := copyClient(t, Config{})
	c.query(t, "inpay")
	c.expectCopyIn(t)
	conn := <-f.conn
	payload := strings.Repeat("0123456789", 10<<10)
	frame, err := (&pgproto3.CopyData{Data: []byte(payload)}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.cli.Write(frame[:1000]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the server inside the message", func() bool {
		s.budget.mu.Lock()
		defer s.budget.mu.Unlock()
		return s.budget.free < 16<<20
	})
	c.cancel(t, addr)
	waitFor(t, "the interrupt", conn.intr.Load)
	if _, err := c.cli.Write(frame[1000:]); err != nil {
		t.Fatal(err)
	}
	c.expectError(t, "57014", "canceling statement due to user request")
	if got := f.event(t); got != "error context canceled after "+payload {
		t.Fatalf("got an event of %d bytes, want the interrupt after the whole payload", len(got))
	}
	c.send(t, &pgproto3.CopyDone{})
	c.ping(t)
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
