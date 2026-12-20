package server

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/wire"
	"github.com/jackc/pgx/v5/pgconn"
)

// routedPairWith gives a follower connection whose Route makes its Backend with backend, and a connection to the
// leader, whose Commit hook waits for commitDelay before it commits.
func routedPairWith(t *testing.T, commitDelay time.Duration, backend func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error)) (follower, leader *pgconn.PgConn) {
	var fs, ls *Server
	apply := applyTo(&fs)
	ls, lc := serve(t, Config{Commit: func(ctx context.Context, segs []Segment, w *Writer) error {
		time.Sleep(commitDelay)
		return apply(ctx, segs, w)
	}})
	fs, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) { return backend(ctx, ls, info) }})
	return fc, lc
}

// cancelAfter cancels the statement of c that runs after 300 ms.
func cancelAfter(c *pgconn.PgConn) {
	go func() {
		time.Sleep(300 * time.Millisecond)
		c.CancelRequest(context.Background())
	}()
}

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// A cancel of a COMMIT that the leader is still committing cannot be reported as a cancel: the connection to the leader
// ends, and what the leader does with the commit is not known. The client gets 08007 and no block, as for any
// connection that breaks during a commit.
func TestRouteCancelDuringCommitIsUnknown(t *testing.T) {
	fc, lc := routedPairWith(t, time.Second, dialLeaderFunc)
	ctx := context.Background()
	query(t, fc, "CREATE TABLE t (a int)")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (1)")
	cancelAfter(fc)
	err := fc.Exec(ctx, "COMMIT").Close()
	if pgCode(err) != "08007" {
		t.Fatalf("a cancel during COMMIT: %v, want 08007", err)
	}
	if fc.TxStatus() != 'I' {
		t.Fatalf("status %c after it, want I", fc.TxStatus())
	}
	time.Sleep(1200 * time.Millisecond)
	if got := query(t, lc, "SELECT count(*) FROM t"); got != "1" {
		t.Fatalf("the leader has %s rows: it committed what the client was not told", got)
	}
}

// The same for a statement that is its own transaction: the leader may commit it, so the outcome is unknown.
func TestRouteCancelImplicitWriteIsUnknown(t *testing.T) {
	fc, _ := routedPairWith(t, 0, dialLeaderFunc)
	query(t, fc, "CREATE TABLE t (a int)")
	cancelAfter(fc)
	err := fc.Exec(context.Background(), "INSERT INTO t SELECT 1 FROM pg_sleep(2)").Close()
	if pgCode(err) != "08007" {
		t.Fatalf("a cancel of a write that commits by itself: %v, want 08007", err)
	}
}

func dialLeaderFunc(ctx context.Context, leader *Server, info RouteInfo) (Backend, error) {
	return dialLeader(ctx, leader, info, func(context.Context) error { return nil })
}

// dialLeaderCancelable is dialLeaderFunc with a Backend that cancels on the leader.
func dialLeaderCancelable(ctx context.Context, leader *Server, info RouteInfo) (Backend, error) {
	return DialBackendCancelable(ctx, func(context.Context) (net.Conn, error) {
		near, far := net.Pipe()
		go leader.ServeBackend(far)
		return near, nil
	}, info, nil)
}

// With a Backend that can cancel on the leader, a cancel inside a moved block is the leader's own: 57014, a failed
// block, and ROLLBACK TO a savepoint revives it with the earlier work, as in PostgreSQL.
func TestRouteCancelableBackendKeepsBlock(t *testing.T) {
	fc, lc := routedPairWith(t, 0, dialLeaderCancelable)
	ctx := context.Background()
	query(t, fc, "CREATE TABLE t (a int)")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (1); SAVEPOINT s")
	cancelAfter(fc)
	if err := fc.Exec(ctx, "SELECT pg_sleep(3)").Close(); pgCode(err) != "57014" {
		t.Fatalf("the canceled statement: %v, want 57014", err)
	}
	if fc.TxStatus() != 'E' {
		t.Fatalf("status %c after the cancel, want E", fc.TxStatus())
	}
	query(t, fc, "ROLLBACK TO s")
	query(t, fc, "INSERT INTO t VALUES (2)")
	query(t, fc, "COMMIT")
	if got := query(t, lc, "SELECT string_agg(a::text, ',' ORDER BY a) FROM t"); got != "1,2" {
		t.Fatalf("the leader has %q, want 1,2", got)
	}
}

// A statement that is its own transaction is canceled on the leader, which rolls it back: the client is told so, and
// the connection to the leader stays for the next statement.
func TestRouteCancelableBackendImplicitWrite(t *testing.T) {
	fc, lc := routedPairWith(t, 0, dialLeaderCancelable)
	query(t, fc, "CREATE TABLE t (a int)")
	cancelAfter(fc)
	if err := fc.Exec(context.Background(), "INSERT INTO t SELECT 1 FROM pg_sleep(2)").Close(); pgCode(err) != "57014" {
		t.Fatalf("a cancel of a write that commits by itself: %v, want 57014", err)
	}
	if got := query(t, lc, "SELECT count(*) FROM t"); got != "0" {
		t.Fatalf("the leader has %s rows of the canceled statement, want 0", got)
	}
	query(t, fc, "INSERT INTO t VALUES (5)")
	if got := query(t, lc, "SELECT count(*) FROM t"); got != "1" {
		t.Fatalf("the leader has %s rows, want 1", got)
	}
}

// A cancel during a COMMIT that the leader cannot interrupt is answered by the commit: the client learns what happened.
func TestRouteCancelableBackendCommitWins(t *testing.T) {
	fc, lc := routedPairWith(t, time.Second, dialLeaderCancelable)
	query(t, fc, "CREATE TABLE t (a int)")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (1)")
	cancelAfter(fc)
	rs, err := fc.Exec(context.Background(), "COMMIT").ReadAll()
	if err != nil || len(rs) != 1 || rs[0].CommandTag.String() != "COMMIT" {
		t.Fatalf("COMMIT canceled while the leader commits: %v %v, want COMMIT", rs, err)
	}
	if got := query(t, lc, "SELECT count(*) FROM t"); got != "1" {
		t.Fatalf("the leader has %s rows, want 1", got)
	}
}

// A session that keeps its Backend (a temp table) survives a cancel when the Backend can cancel on the leader; with
// DialBackend the connection ends with the cancel, the state there is lost, and so is the client connection.
func TestRouteCancelOfStickySession(t *testing.T) {
	fc, _ := routedPairWith(t, 0, dialLeaderCancelable)
	query(t, fc, "CREATE TEMP TABLE tt (a int); INSERT INTO tt VALUES (1)")
	cancelAfter(fc)
	if err := fc.Exec(context.Background(), "SELECT pg_sleep(2)").Close(); pgCode(err) != "57014" {
		t.Fatalf("the canceled statement: %v, want 57014", err)
	}
	if got := query(t, fc, "SELECT count(*) FROM tt"); got != "1" {
		t.Fatalf("the temp table has %s rows after the cancel, want 1", got)
	}

	fc, _ = routedPairWith(t, 0, dialLeaderFunc)
	query(t, fc, "CREATE TEMP TABLE tt (a int)")
	cancelAfter(fc)
	err := fc.Exec(context.Background(), "SELECT pg_sleep(2)").Close()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "08007" || pe.Severity != "FATAL" {
		t.Fatalf("a cancel with DialBackend: %v, want FATAL 08007", err)
	}
}

// stallConn is a connection whose reads block while stalled is set: the peer's answers never arrive.
type stallConn struct {
	net.Conn
	stalled chan struct{}
	expired chan struct{} // closed by the first deadline that has passed
	once    sync.Once
}

func (c *stallConn) Read(p []byte) (int, error) {
	select {
	case <-c.stalled:
	case <-c.expired:
		return 0, os.ErrDeadlineExceeded
	}
	return c.Conn.Read(p)
}

func (c *stallConn) SetDeadline(t time.Time) error {
	if !t.IsZero() && !t.After(time.Now()) {
		c.once.Do(func() { close(c.expired) })
	}
	return c.Conn.SetDeadline(t)
}

// Fail does not wait for a leader that does not answer: it gives up after failTimeout and the Backend is broken.
func TestRemoteFailIsBounded(t *testing.T) {
	old := failTimeout
	failTimeout = 300 * time.Millisecond
	defer func() { failTimeout = old }()
	leader, _ := serve(t, Config{})
	near, far := net.Pipe()
	stalled := make(chan struct{})
	close(stalled)
	go leader.ServeBackend(far)
	b, err := DialBackend(context.Background(), &stallConn{Conn: near, stalled: stalled, expired: make(chan struct{})}, RouteInfo{User: "postgres", Database: "postgres"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Simple(context.Background(), "BEGIN", discardResults{}); err != nil {
		t.Fatal(err)
	}
	stalled = make(chan struct{})
	sc := b.(*remote).nc.(*stallConn)
	sc.stalled = stalled
	done := make(chan struct{})
	go func() {
		b.Fail(errors.New("a local error"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Fail still waits for a leader that does not answer")
	}
	if b.Broken() == nil {
		t.Fatal("the Backend is not broken after a Fail that timed out")
	}
	close(stalled)
}

// With a Backend that can cancel, Fail still cuts the link at once when failTimeout has passed: it does not ask the
// leader to cancel and wait for its answer, which would hold the client for the cancel's 10 s and cancelGrace.
func TestRemoteFailCutsAtOnceWhenCancelable(t *testing.T) {
	old := failTimeout
	failTimeout = 300 * time.Millisecond
	defer func() { failTimeout = old }()
	leader, _ := serve(t, Config{})
	stalled := make(chan struct{})
	close(stalled)
	var sc *stallConn
	dials := 0
	b, err := DialBackendCancelable(context.Background(), func(context.Context) (net.Conn, error) {
		near, far := net.Pipe()
		go leader.ServeBackend(far)
		dials++
		if dials > 1 {
			return near, nil
		}
		sc = &stallConn{Conn: near, stalled: stalled, expired: make(chan struct{})}
		return sc, nil
	}, RouteInfo{User: "postgres", Database: "postgres"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Simple(context.Background(), "BEGIN", discardResults{}); err != nil {
		t.Fatal(err)
	}
	stalled = make(chan struct{})
	sc.stalled = stalled
	done := make(chan struct{})
	go func() {
		b.Fail(errors.New("a local error"))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Fail asks a cancelable Backend to cancel and waits for the answer after failTimeout")
	}
	if b.Broken() == nil {
		t.Fatal("the Backend is not broken after a Fail that timed out")
	}
	if dials != 1 {
		t.Fatalf("Fail dialed %d times, want 1: it must not send a cancel", dials)
	}
	close(stalled)
}

type discardResults struct{}

func (discardResults) RowDescription([]wire.Column) {}
func (discardResults) DataRow([][]byte) error       { return nil }
func (discardResults) Complete(string)              {}
func (discardResults) Empty()                       {}
func (discardResults) Notice(*pgerr.Error)          {}
