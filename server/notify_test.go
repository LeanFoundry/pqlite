package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// listener is a client of a server that has sent LISTEN, and the notifications that it has been sent.
type listener struct {
	c  *pgconn.PgConn
	ch chan *pgconn.Notification
}

func listen(t *testing.T, s *Server, channels ...string) *listener {
	t.Helper()
	port, ok := ports.Load(s)
	if !ok {
		t.Fatal("the server has no port")
	}
	cfg, err := pgconn.ParseConfig(fmt.Sprintf("host=127.0.0.1 user=postgres dbname=postgres sslmode=disable port=%d", port))
	if err != nil {
		t.Fatal(err)
	}
	l := &listener{ch: make(chan *pgconn.Notification, 100)}
	cfg.OnNotification = func(_ *pgconn.PgConn, n *pgconn.Notification) { l.ch <- n }
	l.c, err = pgconn.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.c.Close(context.Background()) })
	for _, ch := range channels {
		query(t, l.c, "LISTEN "+ch)
	}
	return l
}

// nextNote waits for the next notification of c, whose OnNotification puts them in ch.
func nextNote(t *testing.T, c *pgconn.PgConn, ch chan *pgconn.Notification) *pgconn.Notification {
	t.Helper()
	select {
	case n := <-ch:
		return n
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.WaitForNotification(ctx); err != nil {
		t.Fatalf("waiting for a notification: %v", err)
	}
	select {
	case n := <-ch:
		return n
	default:
		t.Fatal("woken with no notification")
		return nil
	}
}

// next waits for the next notification and returns it as "channel:payload".
func (l *listener) next(t *testing.T) string {
	t.Helper()
	n := nextNote(t, l.c, l.ch)
	return n.Channel + ":" + n.Payload
}

// none says that nothing is waiting for l: the notification that a later NOTIFY sends comes first.
func (l *listener) none(t *testing.T, sender *pgconn.PgConn, what string) {
	t.Helper()
	query(t, sender, "NOTIFY sentinel, 'end'")
	if got := l.next(t); got != "sentinel:end" {
		t.Fatalf("%s: the listener got %q before the sentinel", what, got)
	}
}

// noteHook is a Commit hook that records what it gets, commits, and then, if deliver is set, delivers the
// notifications on every server in srvs, as a node that applies the change does.
type noteHook struct {
	mu      sync.Mutex
	calls   []string // "changed segments:notifications" of each call, the notifications as channel/payload
	srvs    []*Server
	deliver bool
	fail    error
}

func (h *noteHook) hook(ctx context.Context, segs []Segment, w *Writer) error {
	h.mu.Lock()
	fail, deliver, srvs := h.fail, h.deliver, h.srvs
	h.mu.Unlock()
	h.record(segs, w)
	if fail != nil {
		return fail
	}
	if err := w.Commit(); err != nil {
		return err
	}
	if deliver {
		for _, s := range srvs {
			s.Deliver(w.Notifications())
		}
	}
	return nil
}

// record notes a call of the hook in calls.
func (h *noteHook) record(segs []Segment, w *Writer) {
	var notes []string
	for _, n := range w.Notifications() {
		notes = append(notes, n.Channel+"/"+n.Payload)
	}
	h.mu.Lock()
	changes := 0 // the segments that hold a change: a transaction that wrote nothing still has one, empty
	for _, sg := range segs {
		if len(sg.Changeset) > 0 || len(sg.Temp) > 0 || sg.DDL != "" {
			changes++
		}
	}
	h.calls = append(h.calls, fmt.Sprintf("%d:%s", changes, strings.Join(notes, ",")))
	h.mu.Unlock()
}

func (h *noteHook) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.calls
	h.calls = nil
	return c
}

// With ReplicateNotify the Commit hook gets the notifications of a transaction in the order they were sent, each
// channel and payload once, and nothing reaches a listener until the hook calls Deliver: not from COMMIT itself.
func TestNotifyHook(t *testing.T) {
	h := &noteHook{}
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: h.hook})
	h.srvs = []*Server{s}
	l := listen(t, s, "ch", "sentinel")

	query(t, sc, "CREATE TABLE t (a int)")
	h.take()

	// No Deliver: the hook has seen them and the listener has none.
	query(t, sc, "BEGIN; NOTIFY ch, 'x'; COMMIT")
	if got := h.take(); len(got) != 1 || got[0] != "0:ch/x" {
		t.Fatalf("the hook got %q for a transaction that only notifies, want one call with no change and ch/x", got)
	}
	h.deliver = true
	l.none(t, sc, "no Deliver")
	h.take()

	// Order and duplicates; a write and notifications go to the hook together.
	query(t, sc, "BEGIN; NOTIFY ch, 'a'; INSERT INTO t VALUES (1); NOTIFY ch, 'b'; SELECT pg_notify('ch', 'a'); NOTIFY ch, 'c'; COMMIT")
	if got := h.take(); len(got) != 1 || !strings.HasSuffix(got[0], ":ch/a,ch/b,ch/c") || strings.HasPrefix(got[0], "0:") {
		t.Fatalf("the hook got %q, want one call with a change and ch/a,ch/b,ch/c", got)
	}
	for _, want := range []string{"ch:a", "ch:b", "ch:c"} {
		if got := l.next(t); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	query(t, sc, "NOTIFY ch, 'pid'")
	if n := nextNote(t, l.c, l.ch); n.PID != sc.PID() {
		t.Fatalf("the notification has the PID %d, the sender's is %d", n.PID, sc.PID())
	}

	// What does not commit delivers nothing and does not reach the hook with notes.
	h.take()
	query(t, sc, "BEGIN; NOTIFY ch, 'rolled'; ROLLBACK")
	if err := sc.Exec(context.Background(), "BEGIN; NOTIFY ch, 'failed'; SELECT 1/0").Close(); pgCode(err) != "22012" {
		t.Fatalf("SELECT 1/0: %v", err)
	}
	query(t, sc, "COMMIT")
	query(t, sc, "BEGIN; NOTIFY ch, 'kept'; SAVEPOINT s; NOTIFY ch, 'undone'; ROLLBACK TO s; COMMIT")
	if got := h.take(); len(got) != 1 || got[0] != "0:ch/kept" {
		t.Fatalf("the hook got %q, want only the call of the transaction that committed", got)
	}
	if got := l.next(t); got != "ch:kept" {
		t.Fatalf("got %q after the rollbacks, want ch:kept", got)
	}
	h.fail = Errorf("08006", "the hook refuses")
	if err := sc.Exec(context.Background(), "NOTIFY ch, 'refused'").Close(); pgCode(err) != "08006" {
		t.Fatalf("a hook that fails: %v, want 08006", err)
	}
	h.fail = nil
	h.take()
	l.none(t, sc, "a hook error")

}

// LISTEN takes effect before the hook runs, so that a session hears the notification of its own transaction; a hook that
// fails undoes the LISTEN of its transaction.
func TestNotifyHookListenInTransaction(t *testing.T) {
	h := &noteHook{deliver: true}
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: h.hook})
	h.srvs = []*Server{s}
	own := listen(t, s, "sentinel")
	query(t, own.c, "BEGIN; LISTEN own; NOTIFY own, 'me'; COMMIT")
	if got := own.next(t); got != "own:me" {
		t.Fatalf("a session that listens and notifies in one transaction got %q, want own:me", got)
	}
	query(t, own.c, "CREATE TABLE t (a int)")
	query(t, own.c, "BEGIN; LISTEN own2; INSERT INTO t VALUES (1); NOTIFY own2, 'me'; COMMIT")
	if got := own.next(t); got != "own2:me" {
		t.Fatalf("a session that listens, writes and notifies in one transaction got %q, want own2:me", got)
	}
	h.fail = Errorf("08006", "the hook refuses")
	if err := own.c.Exec(context.Background(), "BEGIN; LISTEN undone; NOTIFY undone, 'x'; COMMIT").Close(); pgCode(err) != "08006" {
		t.Fatalf("a hook that fails: %v, want 08006", err)
	}
	h.fail = nil
	query(t, sc, "NOTIFY undone, 'y'; NOTIFY own, 'z'")
	if got := own.next(t); got != "own:z" {
		t.Fatalf("got %q, want own:z: the LISTEN of the failed transaction stands", got)
	}
}

// A listener in a transaction block is told after the block, not in it.
func TestNotifyHookListenerInBlock(t *testing.T) {
	h := &noteHook{deliver: true}
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: h.hook})
	h.srvs = []*Server{s}
	l := listen(t, s, "ch")
	query(t, l.c, "BEGIN")
	query(t, sc, "NOTIFY ch, 'late'")
	select {
	case n := <-l.ch:
		t.Fatalf("a session in a transaction block got %v", n)
	default:
	}
	query(t, l.c, "COMMIT")
	if got := l.next(t); got != "ch:late" {
		t.Fatalf("got %q after the block, want ch:late", got)
	}
}

// A transaction that only notifies waits for the writer like any other that commits, and a cancel ends the wait: the
// COMMIT fails with 57014 and the transaction is gone.
func TestNotifyOnlyCommitIsCancelable(t *testing.T) {
	h := &noteHook{deliver: true}
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: h.hook})
	h.srvs = []*Server{s}
	query(t, sc, "CREATE TABLE t (a int)")
	holder := listen(t, s)
	query(t, holder.c, "BEGIN; INSERT INTO t VALUES (1)") // holds the writer
	query(t, sc, "BEGIN; NOTIFY ch, 'x'")
	cancelAfter(sc)
	if err := sc.Exec(context.Background(), "COMMIT").Close(); pgCode(err) != "57014" {
		t.Fatalf("a COMMIT that waits for the writer and is canceled: %v, want 57014", err)
	}
	if sc.TxStatus() != 'I' {
		t.Fatalf("status %c after it, want I", sc.TxStatus())
	}
	query(t, sc, "SET lock_timeout = '100ms'; BEGIN; NOTIFY ch, 'x'")
	if err := sc.Exec(context.Background(), "COMMIT").Close(); pgCode(err) != "55P03" {
		t.Fatalf("a COMMIT that waits for the writer past lock_timeout: %v, want 55P03", err)
	}
	query(t, holder.c, "COMMIT")
	query(t, sc, "NOTIFY ch, 'y'")
}

// A REPEATABLE READ transaction that has read, and only notifies, commits: it has no write that its snapshot could
// make fail with 40001.
func TestNotifyOnlyRepeatableReadCommits(t *testing.T) {
	h := &noteHook{deliver: true}
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: h.hook})
	h.srvs = []*Server{s}
	l := listen(t, s, "ch")
	other := listen(t, s)
	query(t, sc, "CREATE TABLE t (a int)")
	query(t, sc, "BEGIN ISOLATION LEVEL REPEATABLE READ; SELECT count(*) FROM t")
	query(t, other.c, "INSERT INTO t VALUES (1)")
	query(t, sc, "NOTIFY ch, 'rr'; COMMIT")
	if got := l.next(t); got != "ch:rr" {
		t.Fatalf("got %q, want ch:rr", got)
	}
}

// With ReplicateNotify a node that only reads sends the notifications of its transaction to the node that writes at COMMIT, where
// Route is asked once more, whatever it said at NOTIFY: the leader's hook replicates them and every node delivers them.
func TestNotifyRouteAtCommit(t *testing.T) {
	for _, open := range []bool{false, true} {
		var fs, ls *Server
		h := &noteHook{deliver: true}
		ls, _ = serve(t, Config{ReplicateNotify: true, Commit: func(ctx context.Context, segs []Segment, w *Writer) error {
			// the leader applies on the follower, then both deliver
			return applyAndDeliver(ctx, segs, w, &fs, h)
		}})
		routes := 0
		backendAtNotify := false
		fs, fc := serve(t, Config{ReplicateNotify: true, Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
			routes++
			if !backendAtNotify {
				return nil, nil // the leader that this node knew has changed since
			}
			if open {
				return ls.OpenBackend(ctx, info)
			}
			return dialLeader(ctx, ls, info, func(context.Context) error { return nil })
		}})
		h.srvs = []*Server{ls, fs}
		fl := listen(t, fs, "ch")
		ll := listen(t, ls, "ch")
		routes = 0
		query(t, fc, "BEGIN; NOTIFY ch, 'x'")
		if routes != 1 {
			t.Fatalf("open=%v: Route was asked %d times at NOTIFY, want 1", open, routes)
		}
		backendAtNotify = true
		query(t, fc, "COMMIT")
		if routes != 2 {
			t.Fatalf("open=%v: Route was asked %d times in all, want 2: once more at COMMIT", open, routes)
		}
		for _, l := range []*listener{fl, ll} {
			if got := l.next(t); got != "ch:x" {
				t.Fatalf("open=%v: got %q, want ch:x", open, got)
			}
		}
	}
}

// applyAndDeliver is the hook of a leader whose follower is *follower: it applies the segments there, commits, and delivers
// the notifications on both.
func applyAndDeliver(ctx context.Context, segs []Segment, w *Writer, follower **Server, h *noteHook) error {
	h.record(segs, w)
	h.mu.Lock()
	fail := h.fail
	h.mu.Unlock()
	if fail != nil {
		return fail
	}
	fw, err := (*follower).BeginWrite(ctx)
	if err != nil {
		return err
	}
	if err := fw.ApplySegments(ctx, segs); err != nil {
		fw.Rollback()
		return err
	}
	if err := fw.Commit(); err != nil {
		return err
	}
	if err := w.Commit(); err != nil {
		return err
	}
	for _, s := range h.srvs {
		s.Deliver(w.Notifications())
	}
	return nil
}

// A COMMIT whose notifications cannot be sent to the node that writes fails: the client is never told that it
// succeeded while the notifications are lost.
func TestNotifyCommitFailsWhenRouteFails(t *testing.T) {
	h := &noteHook{deliver: true}
	fail := false
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: h.hook, Route: func(context.Context, RouteInfo) (Backend, error) {
		if fail {
			return nil, Errorf("08006", "no leader")
		}
		return nil, nil
	}})
	h.srvs = []*Server{s}
	query(t, sc, "BEGIN; NOTIFY ch, 'x'")
	fail = true
	if err := sc.Exec(context.Background(), "COMMIT").Close(); pgCode(err) != "08006" {
		t.Fatalf("COMMIT with no node to send the notifications to: %v, want 08006", err)
	}
	if sc.TxStatus() != 'I' {
		t.Fatalf("status %c after it, want I", sc.TxStatus())
	}
}

// The sessions of two servers with different NodeIDs have process IDs that differ in their high bits, so that a
// notification that a session sent on one node is never taken for one of a session on the other.
func TestNodeIDGivesPIDsOfTheNode(t *testing.T) {
	_, a := serve(t, Config{NodeID: "node-a"})
	_, b := serve(t, Config{NodeID: "node-b"})
	for _, c := range []*pgconn.PgConn{a, b} {
		if p := c.PID(); p == 0 || p >= 1<<31 {
			t.Fatalf("PID %d is not positive and below 2^31", p)
		}
	}
	if a.PID()>>23 == b.PID()>>23 {
		t.Fatalf("PIDs %#x and %#x of two nodes share their high bits", a.PID(), b.PID())
	}
}
