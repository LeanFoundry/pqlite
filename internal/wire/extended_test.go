package wire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// extFake serves sessions that implement Extended. It records every call as one
// line, fails the calls named in errs, and answers Execute from rows and
// suspend. A portal named "block" waits for its context; one named "empty"
// is an empty statement.
type extFake struct {
	mu      sync.Mutex
	calls   []string
	errs    map[string]error
	rows    int
	suspend bool
	failEnd error // returned by Execute after its rows
	started chan struct{}
}

func (f *extFake) Open(context.Context, Startup) (Session, error) { return &extSession{f}, nil }

func (f *extFake) log(format string, args ...any) {
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	f.mu.Unlock()
}

func (f *extFake) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// call records one call and returns the error scripted for its kind.
func (f *extFake) call(kind, format string, args ...any) error {
	f.log(kind+" "+format, args...)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.errs[kind]
}

type extSession struct{ f *extFake }

func (*extSession) Params() []Param { return nil }
func (*extSession) TxStatus() byte  { return 'I' }
func (*extSession) Close()          {}

func (s *extSession) Simple(_ context.Context, sql string, w Results) error {
	s.f.log("Simple %s", sql)
	w.Complete("SELECT 0")
	return nil
}

func (s *extSession) Parse(_ context.Context, name, sql string, types []uint32) error {
	return s.f.call("Parse", "%q %q %v", name, sql, types)
}

func (s *extSession) Bind(_ context.Context, portal, stmt string, pf []int16, params [][]byte, rf []int16) error {
	return s.f.call("Bind", "%q %q %v %s %v", portal, stmt, pf, fmtParams(params), rf)
}

func (s *extSession) DescribeStatement(_ context.Context, name string) ([]uint32, []Column, bool, error) {
	if err := s.f.call("DescribeStatement", "%q", name); err != nil {
		if name == "stale" { // found, but revalidation failed
			return []uint32{23}, nil, false, err
		}
		return nil, nil, false, err
	}
	if name == "nodata" {
		return nil, nil, false, nil
	}
	return []uint32{23, 25}, []Column{{Name: []byte("a"), DataTypeOID: 23}}, true, nil
}

func (s *extSession) DescribePortal(_ context.Context, name string) ([]Column, bool, error) {
	if err := s.f.call("DescribePortal", "%q", name); err != nil {
		return nil, false, err
	}
	if name == "nodata" {
		return nil, false, nil
	}
	return []Column{{Name: []byte("a"), DataTypeOID: 23}}, true, nil
}

func (s *extSession) Execute(ctx context.Context, portal string, maxRows int, w Results) (bool, error) {
	if err := s.f.call("Execute", "%q %d", portal, maxRows); err != nil {
		return false, err
	}
	switch portal {
	case "block":
		s.f.started <- struct{}{}
		<-ctx.Done()
		return false, ctx.Err()
	case "empty":
		w.Empty()
		return false, nil
	}
	w.RowDescription([]Column{{Name: []byte("a"), DataTypeOID: 23}})
	for i := 0; i < s.f.rows; i++ {
		if err := w.DataRow([][]byte{[]byte(fmt.Sprint(i))}); err != nil {
			return false, err
		}
	}
	if s.f.failEnd != nil {
		return false, s.f.failEnd
	}
	if s.f.suspend {
		return true, nil
	}
	w.Complete(fmt.Sprintf("SELECT %d", s.f.rows))
	return false, nil
}

func (s *extSession) CloseStatement(name string) error { return s.f.call("CloseStatement", "%q", name) }
func (s *extSession) ClosePortal(name string) error    { return s.f.call("ClosePortal", "%q", name) }
func (s *extSession) Sync(context.Context) error       { return s.f.call("Sync", "") }

// fmtParams shows NULL and the empty string differently.
func fmtParams(params [][]byte) string {
	var parts []string
	for _, p := range params {
		if p == nil {
			parts = append(parts, "NULL")
		} else {
			parts = append(parts, fmt.Sprintf("%q", p))
		}
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func connectExt(t *testing.T, f *extFake) (*testClient, string) {
	t.Helper()
	addr := idleServer(t, f)
	return connectClient(t, addr), addr
}

func (c *testClient) send(t *testing.T, msgs ...pgproto3.FrontendMessage) {
	t.Helper()
	for _, m := range msgs {
		c.fe.Send(m)
	}
	if err := c.fe.Flush(); err != nil {
		t.Fatal(err)
	}
}

func kind(m pgproto3.BackendMessage) string {
	return strings.TrimPrefix(fmt.Sprintf("%T", m), "*pgproto3.")
}

// readKinds reads messages up to and including the next ReadyForQuery and
// returns their type names.
func (c *testClient) readKinds(t *testing.T) []string {
	t.Helper()
	var ks []string
	for {
		m := c.receive(t)
		ks = append(ks, kind(m))
		if _, ok := m.(*pgproto3.ReadyForQuery); ok {
			return ks
		}
	}
}

func wantKinds(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages\n got  %v\n want %v", got, want)
	}
}

func wantCalls(t *testing.T, f *extFake, want ...string) {
	t.Helper()
	if got := f.logged(); !reflect.DeepEqual(got, want) {
		t.Fatalf("session calls\n got  %q\n want %q", got, want)
	}
}

func TestExtendedReplies(t *testing.T) {
	f := &extFake{rows: 2}
	c, _ := connectExt(t, f)
	c.send(t,
		&pgproto3.Parse{Name: "s", Query: "select $1, $2", ParameterOIDs: []uint32{23, 0}},
		&pgproto3.Bind{DestinationPortal: "p", PreparedStatement: "s", ParameterFormatCodes: []int16{0, 1},
			Parameters: [][]byte{[]byte("7"), nil, {}}, ResultFormatCodes: []int16{1}},
		&pgproto3.Describe{ObjectType: 'S', Name: "s"},
		&pgproto3.Describe{ObjectType: 'P', Name: "p"},
		&pgproto3.Describe{ObjectType: 'S', Name: "nodata"},
		&pgproto3.Describe{ObjectType: 'P', Name: "nodata"},
		&pgproto3.Execute{Portal: "p"},
		&pgproto3.Close{ObjectType: 'S', Name: "s"},
		&pgproto3.Close{ObjectType: 'P', Name: "p"},
		&pgproto3.Sync{})
	wantKinds(t, c.readKinds(t),
		"ParseComplete", "BindComplete",
		"ParameterDescription", "RowDescription",
		"RowDescription",
		"ParameterDescription", "NoData",
		"NoData",
		"DataRow", "DataRow", "CommandComplete",
		"CloseComplete", "CloseComplete", "ReadyForQuery")
	wantCalls(t, f,
		`Parse "s" "select $1, $2" [23 0]`,
		`Bind "p" "s" [0 1] ["7" NULL ""] [1]`,
		`DescribeStatement "s"`, `DescribePortal "p"`, `DescribeStatement "nodata"`, `DescribePortal "nodata"`,
		`Execute "p" 0`,
		`CloseStatement "s"`, `ClosePortal "p"`,
		`Sync `)
}

func TestExecuteMaxRows(t *testing.T) {
	f := &extFake{rows: 1}
	c, _ := connectExt(t, f)
	c.send(t,
		&pgproto3.Execute{Portal: "a", MaxRows: 5},
		&pgproto3.Execute{Portal: "b", MaxRows: 1<<32 - 1},
		&pgproto3.Execute{Portal: "c", MaxRows: 1 << 31},
		&pgproto3.Sync{})
	c.readKinds(t)
	wantCalls(t, f, `Execute "a" 5`, `Execute "b" -1`, `Execute "c" -2147483648`, `Sync `)
}

func TestSkipToSync(t *testing.T) {
	f := &extFake{rows: 1, errs: map[string]error{"Bind": pgerr.New("26000", `prepared statement "x" does not exist`)}}
	c, _ := connectExt(t, f)
	c.send(t,
		&pgproto3.Parse{Name: "", Query: "select 1"},
		&pgproto3.Bind{PreparedStatement: "x"},
		&pgproto3.Execute{},
		&pgproto3.Query{String: "select 2"},
		&pgproto3.Describe{ObjectType: 'S'},
		&pgproto3.Flush{})
	if k := kind(c.receive(t)); k != "ParseComplete" {
		t.Fatalf("first message %s, want ParseComplete", k)
	}
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Code != "26000" || e.Severity != "ERROR" {
		t.Fatalf("got %+v, want ERROR 26000 straight after the failed Bind", e)
	}
	c.send(t, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ReadyForQuery")
	wantCalls(t, f, `Parse "" "select 1" []`, `Bind "" "x" [] [] []`, `Sync `)

	// Sync cleared the skip: the next messages run again.
	c.send(t, &pgproto3.Query{String: "select 3"})
	wantKinds(t, c.readKinds(t), "CommandComplete", "ReadyForQuery")
	c.send(t, &pgproto3.Parse{Query: "select 4"}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ParseComplete", "ReadyForQuery")
}

func TestSkipEndsWithTerminate(t *testing.T) {
	f := &extFake{errs: map[string]error{"Parse": pgerr.New("42601", "syntax error")}}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Parse{Query: "x"}, &pgproto3.Terminate{})
	if _, ok := c.receive(t).(*pgproto3.ErrorResponse); !ok {
		t.Fatal("no ErrorResponse for the failed Parse")
	}
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("got %T after Terminate, want the connection closed", m)
	}
}

func TestFlushMessage(t *testing.T) {
	f := &extFake{}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Parse{Query: "select 1"}, &pgproto3.Bind{})
	c.cli.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("got %T before Flush, want nothing", m)
	} else if !isTimeout(err) {
		t.Fatalf("receive: %v", err)
	}
	c.send(t, &pgproto3.Flush{})
	if k := kind(c.receive(t)); k != "ParseComplete" {
		t.Fatalf("after Flush got %s, want ParseComplete", k)
	}
	if k := kind(c.receive(t)); k != "BindComplete" {
		t.Fatalf("after Flush got %s, want BindComplete", k)
	}
	wantCalls(t, f, `Parse "" "select 1" []`, `Bind "" "" [] [] []`)
}

func TestExecuteSuspended(t *testing.T) {
	f := &extFake{rows: 3, suspend: true}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Execute{Portal: "p", MaxRows: 3}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "DataRow", "DataRow", "DataRow", "PortalSuspended", "ReadyForQuery")
}

// Execute never sends a RowDescription: Describe does (postgres.c exec_execute_message).
func TestExecuteNoRowDescription(t *testing.T) {
	f := &extFake{rows: 1}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Execute{Portal: "p"}, &pgproto3.Execute{Portal: "empty"}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "DataRow", "CommandComplete", "EmptyQueryResponse", "ReadyForQuery")
}

func TestBadSubtype(t *testing.T) {
	f := &extFake{}
	c, _ := connectExt(t, f)
	for _, tc := range []struct {
		msg  pgproto3.FrontendMessage
		text string
	}{
		{&pgproto3.Describe{ObjectType: 'X', Name: "a"}, "invalid DESCRIBE message subtype 88"},
		{&pgproto3.Close{ObjectType: 'X', Name: "a"}, "invalid CLOSE message subtype 88"},
	} {
		c.send(t, tc.msg, &pgproto3.Parse{Query: "skipped"}, &pgproto3.Sync{})
		e, ok := c.receive(t).(*pgproto3.ErrorResponse)
		if !ok || e.Code != "08P01" || e.Severity != "ERROR" || e.Message != tc.text {
			t.Fatalf("%T: got %+v, want ERROR 08P01 %s", tc.msg, e, tc.text)
		}
		wantKinds(t, c.readKinds(t), "ReadyForQuery")
	}
	wantCalls(t, f, `Sync `, `Sync `)
}

func TestExtendedCancel(t *testing.T) {
	f := &extFake{started: make(chan struct{}, 1)}
	c, addr := connectExt(t, f)
	c.send(t, &pgproto3.Execute{Portal: "block"}, &pgproto3.Sync{})
	<-f.started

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

	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Code != "57014" || e.Message != "canceling statement due to user request" {
		t.Fatalf("got %+v, want 57014 canceling statement due to user request", e)
	}
	wantKinds(t, c.readKinds(t), "ReadyForQuery")
}

func TestNoExtendedSession(t *testing.T) {
	addr := idleServer(t, stubHandler{})
	c := connectClient(t, addr)
	c.fe.Send(&pgproto3.Parse{Query: "select 1"})
	if err := c.fe.Flush(); err != nil {
		t.Fatal(err)
	}
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "08P01" || e.Message != "invalid frontend message type 80" {
		t.Fatalf("got %+v, want FATAL 08P01 invalid frontend message type 80", e)
	}
	c.cli.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil || !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v, %v; want the connection closed", m, err)
	}
}

// 2,000 ParseCompletes are 10,000 bytes: the server must write some of them
// before the client sends Sync, or a long pipeline grows the buffer without
// bound.
func TestPipelineBufferFlushes(t *testing.T) {
	f := &extFake{}
	c, _ := connectExt(t, f)
	const n = 2000
	for i := 0; i < n; i++ {
		c.fe.Send(&pgproto3.Parse{Query: "select 1"})
	}
	if err := c.fe.Flush(); err != nil {
		t.Fatal(err)
	}
	if k := kind(c.receive(t)); k != "ParseComplete" {
		t.Fatalf("got %s before Sync, want a ParseComplete the server flushed at its threshold", k)
	}
	c.send(t, &pgproto3.Sync{})
	ks := c.readKinds(t)
	if len(ks) != n-1+1 || ks[len(ks)-1] != "ReadyForQuery" {
		t.Fatalf("got %d more messages ending in %s, want %d ParseCompletes and ReadyForQuery", len(ks), ks[len(ks)-1], n-1)
	}
}

// A message over smallMessage makes the connection drop pgproto3's buffer; the
// replies buffered before it must reach the client first.
func TestLargeBindKeepsBufferedReplies(t *testing.T) {
	f := &extFake{rows: 1}
	c, _ := connectExt(t, f)
	big := bytes.Repeat([]byte("x"), smallMessage+100)
	c.send(t,
		&pgproto3.Parse{Name: "s", Query: "select $1"},
		&pgproto3.Bind{DestinationPortal: "p", PreparedStatement: "s", Parameters: [][]byte{big}},
		&pgproto3.Execute{Portal: "p"},
		&pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ParseComplete", "BindComplete", "DataRow", "CommandComplete", "ReadyForQuery")
}

func TestLargeParseKeepsBufferedReplies(t *testing.T) {
	f := &extFake{}
	c, _ := connectExt(t, f)
	q := "select '" + string(bytes.Repeat([]byte("x"), smallMessage+100)) + "'"
	c.send(t, &pgproto3.Parse{Query: q}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ParseComplete", "ReadyForQuery")
}

// A statement that is found but fails revalidation still gets its
// ParameterDescription (postgres.c exec_describe_statement_message); one that
// is not found does not.
func TestDescribeStatementError(t *testing.T) {
	f := &extFake{errs: map[string]error{"DescribeStatement": pgerr.New("0A000", "cached plan must not change result type")}}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Describe{ObjectType: 'S', Name: "stale"}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ParameterDescription", "ErrorResponse", "ReadyForQuery")
	c.send(t, &pgproto3.Describe{ObjectType: 'S', Name: "gone"}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ErrorResponse", "ReadyForQuery")
}

// A Sync that fails (commit error) sends the error, then ReadyForQuery, and
// leaves the connection ready for the next message.
func TestSyncError(t *testing.T) {
	f := &extFake{errs: map[string]error{"Sync": pgerr.New("40001", "could not serialize access")}}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "ErrorResponse", "ReadyForQuery")
	c.send(t, &pgproto3.Parse{Query: "select 1"}, &pgproto3.Flush{})
	if k := kind(c.receive(t)); k != "ParseComplete" {
		t.Fatalf("after a failed Sync got %s, want ParseComplete: skip must not be set", k)
	}
}

// An error after some rows follows them; the rest of the group is skipped.
func TestExecuteErrorAfterRows(t *testing.T) {
	f := &extFake{rows: 2, failEnd: pgerr.New("22012", "division by zero")}
	c, _ := connectExt(t, f)
	c.send(t, &pgproto3.Execute{Portal: "p"}, &pgproto3.Parse{Query: "skipped"}, &pgproto3.Sync{})
	wantKinds(t, c.readKinds(t), "DataRow", "DataRow", "ErrorResponse", "ReadyForQuery")
	wantCalls(t, f, `Execute "p" 0`, `Sync `)
}

// textSession keeps the text of its statements and portals, as a Session that
// implements Texter does. Execute always fails.
type textSession struct {
	*extSession
	stmts, portals map[string]string
}

type textHandler struct{ f *extFake }

func (h textHandler) Open(context.Context, Startup) (Session, error) {
	return &textSession{&extSession{h.f}, map[string]string{}, map[string]string{}}, nil
}

func (s *textSession) Parse(_ context.Context, name, sql string, _ []uint32) error {
	if _, ok := s.stmts[name]; ok {
		return pgerr.New("42P05", "prepared statement \"%s\" already exists", name)
	}
	s.stmts[name] = sql
	return nil
}

func (s *textSession) Bind(_ context.Context, portal, stmt string, _ []int16, _ [][]byte, _ []int16) error {
	sql, ok := s.stmts[stmt]
	if !ok {
		return pgerr.New("26000", "prepared statement \"%s\" does not exist", stmt)
	}
	s.portals[portal] = sql
	return nil
}

func (s *textSession) Execute(context.Context, string, int, Results) (bool, error) {
	return false, pgerr.New("XX000", "boom")
}

func (s *textSession) StatementText(name string) string { return s.stmts[name] }
func (s *textSession) PortalText(name string) string    { return s.portals[name] }

// The statement text of an error log line comes from the session, so a Parse
// that fails leaves no text behind and does not replace that of the statement
// with the same name.
func TestErrorLogNamesTheStatementOfTheSession(t *testing.T) {
	var mu sync.Mutex
	var logged []string
	s, err := NewServer(Config{Handler: textHandler{&extFake{}}, User: "postgres", Log: func(format string, args ...any) {
		mu.Lock()
		logged = append(logged, fmt.Sprintf(format, args...))
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
	c := connectClient(t, ln.Addr().String())
	c.send(t,
		&pgproto3.Parse{Name: "s", Query: "select 1"},
		&pgproto3.Parse{Name: "s", Query: "select 2"},
		&pgproto3.Sync{})
	c.readKinds(t)
	c.send(t,
		&pgproto3.Bind{DestinationPortal: "p", PreparedStatement: "s"},
		&pgproto3.Execute{Portal: "p"},
		&pgproto3.Sync{})
	c.readKinds(t)
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"ERROR:  prepared statement \"s\" already exists (SQLSTATE 42P05)\nSTATEMENT:  select 2",
		"ERROR:  boom (SQLSTATE XX000)\nSTATEMENT:  select 1",
	}
	if !reflect.DeepEqual(logged, want) {
		t.Fatalf("log\n got  %q\n want %q", logged, want)
	}
}
