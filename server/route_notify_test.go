package server

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// notifyPair is a leader and a follower that both set ReplicateNotify: the leader's hook applies the change on the
// follower and delivers the notifications on both, as a cluster does. The follower's Route gives a Backend on the
// leader through OpenBackend (open) or a connection (not open), and counts its calls in *routes.
// h records the calls of the leader's hook.
func notifyPair(t *testing.T, open bool) (fs, ls *Server, fc, lc *pgconn.PgConn, routes *int, h *noteHook) {
	h = &noteHook{}
	ls, lc = serve(t, Config{ReplicateNotify: true, Commit: func(ctx context.Context, segs []Segment, w *Writer) error {
		return applyAndDeliver(ctx, segs, w, &fs, h)
	}})
	var mu sync.Mutex
	routes = new(int)
	fs, fc = serve(t, Config{ReplicateNotify: true, Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		mu.Lock()
		*routes++
		mu.Unlock()
		if open {
			return ls.OpenBackend(ctx, info)
		}
		return dialLeader(ctx, ls, info, func(context.Context) error { return nil })
	}})
	h.srvs = []*Server{ls, fs}
	return
}

// stableNotifier is a STABLE function that calls pg_notify: a statement that calls it runs on the follower, which
// notes the notification until the transaction commits or moves to the leader. (A VOLATILE function, a DO block and
// a top-level pg_notify take the writer, so they move at once.)
const stableNotifier = `CREATE FUNCTION nf(text) RETURNS int STABLE LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_notify('ch', $1); RETURN 1; END $$`

// A follower's session listens on the follower, and the notifications of the leader's commits reach it there; the
// notifications of the follower's own transactions go through the leader's hook, carrying the PID of the follower's
// client, and reach the listeners of both.
func TestRouteNotify(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			fs, ls, fc, lc, routes, _ := notifyPair(t, open)
			fl := listen(t, fs, "ch", "sentinel")
			ll := listen(t, ls, "ch", "sentinel")

			*routes = 0
			query(t, fl.c, "LISTEN other")
			if *routes != 0 {
				t.Fatalf("LISTEN on the follower asked Route %d times, want 0: it stays on this node", *routes)
			}

			// The leader's NOTIFY reaches the follower's listener.
			query(t, lc, "NOTIFY ch, 'from leader'")
			for _, l := range []*listener{fl, ll} {
				if got := l.next(t); got != "ch:from leader" {
					t.Fatalf("got %q, want ch:from leader", got)
				}
			}

			// The follower's top-level NOTIFY, a DO block and pg_notify take the writer and reach both, as the follower's client's.
			query(t, fc, "NOTIFY ch, 'top'")
			query(t, fc, "DO $$ BEGIN PERFORM pg_notify('ch', 'do'); END $$")
			query(t, fc, "SELECT pg_notify('ch', 'fn')")
			for _, l := range []*listener{fl, ll} {
				for _, want := range []string{"top", "do", "fn"} {
					n := nextNote(t, l.c, l.ch)
					if n.Payload != want || n.PID != fc.PID() {
						t.Fatalf("got %q from PID %d, want %q from the follower client's %d", n.Payload, n.PID, want, fc.PID())
					}
				}
			}
		})
	}
}

// LISTEN in a block that has moved to the leader still listens on the follower, once the block commits, and a
// notification that the same block sends reaches the session itself: the follower applies the LISTEN before the
// COMMIT that the leader runs, which is when the leader's hook delivers. DISCARD ALL on a Backend that the session keeps
// (it holds a temp table) is an UNLISTEN * here.
func TestRouteNotifyListenInMovedBlock(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			fs, _, fc, lc, _, _ := notifyPair(t, open)
			query(t, fc, "CREATE TABLE t (a int)")
			me := listen(t, fs, "sentinel")

			// In one query string, and across two.
			query(t, me.c, "BEGIN; INSERT INTO t VALUES (1); LISTEN c1; NOTIFY c1, 'one'; COMMIT")
			query(t, me.c, "BEGIN; INSERT INTO t VALUES (2); LISTEN c2; NOTIFY c2, 'two'")
			query(t, me.c, "NOTIFY c2, 'two b'; COMMIT")
			for _, want := range []string{"c1:one", "c2:two", "c2:two b"} {
				if got := me.next(t); got != want {
					t.Fatalf("got %q, want %s", got, want)
				}
			}

			// A pipeline is one implicit transaction, which Sync commits on the leader.
			pipeline(t, me.c, "INSERT INTO t VALUES (7)", "LISTEN c7", "NOTIFY c7, 'p'")
			if got := me.next(t); got != "c7:p" {
				t.Fatalf("got %q, want c7:p", got)
			}

			// It listens on the follower after the block.
			query(t, lc, "NOTIFY c1, 'later'")
			if got := me.next(t); got != "c1:later" {
				t.Fatalf("got %q, want c1:later", got)
			}

			// A LISTEN of a block that rolls back is undone, an UNLISTEN of one that commits is kept.
			query(t, me.c, "BEGIN; INSERT INTO t VALUES (3); LISTEN c3; ROLLBACK")
			query(t, lc, "NOTIFY c3, 'no'")
			me.none(t, lc, "a LISTEN that rolled back")
			query(t, me.c, "BEGIN; INSERT INTO t VALUES (4); LISTEN c4; UNLISTEN c1; COMMIT")
			query(t, lc, "NOTIFY c1, 'gone'; NOTIFY c4, 'new'")
			if got := me.next(t); got != "c4:new" {
				t.Fatalf("got %q, want c4:new: c1 was unlistened", got)
			}

			query(t, me.c, "CREATE TEMP TABLE keep (a int)")
			query(t, me.c, "DISCARD ALL")
			query(t, me.c, "LISTEN sentinel")
			query(t, lc, "NOTIFY c4, 'discarded'")
			me.none(t, lc, "DISCARD ALL")
		})
	}
}

// pipeline sends the statements in one pipeline, with one Sync after them.
func pipeline(t *testing.T, c *pgconn.PgConn, sqls ...string) {
	t.Helper()
	p := c.StartPipeline(context.Background())
	for _, sql := range sqls {
		p.SendQueryParams(sql, nil, nil, nil, nil)
	}
	if err := p.Sync(); err != nil {
		t.Fatal(err)
	}
	for done := false; !done; {
		r, err := p.GetResults()
		if err != nil {
			t.Fatal(err)
		}
		switch r := r.(type) {
		case *pgconn.ResultReader:
			if _, err := r.Close(); err != nil {
				t.Fatal(err)
			}
		case *pgconn.PipelineSync:
			done = true
		}
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

// notifyListeners are the listeners of both nodes to check a notification at, and the hook that the leader's calls are
// recorded in.
type notifyListeners struct {
	ls     []*listener
	sender *pgconn.PgConn
	h      *noteHook
}

// got says that the leader's hook has been called once, as call says ("changed segments:channel/payload,..."), or not at
// all if call is empty, and that each listener gets the notifications of channel ch with the payloads, in that
// order, and nothing else.
func (n notifyListeners) got(t *testing.T, what, call string, payloads ...string) {
	t.Helper()
	var want []string
	if call != "" {
		want = []string{call}
	}
	if got := n.h.take(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: the hook was called %q, want %q", what, got, want)
	}
	for _, l := range n.ls {
		for _, p := range payloads {
			if got := l.next(t); got != "ch:"+p {
				t.Fatalf("%s: got %q, want ch:%s", what, got, p)
			}
		}
	}
	query(t, n.sender, "NOTIFY sentinel, 'end'")
	n.h.take()
	for _, l := range n.ls {
		if got := l.next(t); got != "sentinel:end" {
			t.Fatalf("%s: got %q, want only %v", what, got, payloads)
		}
	}
}

// A notification that a STABLE function sends on the follower is carried to the leader when the transaction moves
// there, at the savepoint level it was sent at, when a block that only read commits, and in the implicit
// transaction of one query string or one pipeline.
func TestRouteNotifyFromFunction(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			fs, ls, fc, lc, _, h := notifyPair(t, open)
			query(t, fc, "CREATE TABLE t (a int)")
			query(t, fc, stableNotifier)
			nl := notifyListeners{[]*listener{listen(t, fs, "ch", "sentinel"), listen(t, ls, "ch", "sentinel")}, lc, h}
			h.take()

			query(t, fc, "BEGIN; SELECT nf('a'); INSERT INTO t VALUES (1); COMMIT")
			nl.got(t, "a block that moves after the function", "1:ch/a", "a")

			query(t, fc, "BEGIN")
			query(t, fc, "SELECT nf('b')")
			query(t, fc, "SAVEPOINT s")
			query(t, fc, "SELECT nf('c')")
			query(t, fc, "INSERT INTO t VALUES (2)")
			query(t, fc, "ROLLBACK TO s")
			query(t, fc, "SELECT nf('d')")
			query(t, fc, "COMMIT")
			nl.got(t, "ROLLBACK TO after the move", "0:ch/b,ch/d", "b", "d")

			query(t, fc, "BEGIN; SAVEPOINT s; SELECT nf('e'); ROLLBACK TO s; SELECT nf('f'); INSERT INTO t VALUES (3); COMMIT")
			nl.got(t, "ROLLBACK TO before the move", "1:ch/f", "f")

			query(t, fc, "BEGIN; SELECT nf('g'); SAVEPOINT s; SELECT nf('h'); INSERT INTO t VALUES (4); RELEASE s; COMMIT")
			nl.got(t, "RELEASE after the move", "1:ch/g,ch/h", "g", "h")

			query(t, fc, "BEGIN; SELECT nf('i'); COMMIT")
			nl.got(t, "a block that only read", "0:ch/i", "i")
			query(t, fc, "BEGIN; SELECT nf('j'); ROLLBACK")
			nl.got(t, "a block that only read and rolled back", "")

			query(t, fc, "SELECT nf('k'); INSERT INTO t VALUES (5)")
			nl.got(t, "an implicit transaction", "1:ch/k", "k")
			if err := fc.Exec(context.Background(), "SELECT nf('l'); INSERT INTO t VALUES (1/0)").Close(); pgCode(err) != "22012" {
				t.Fatalf("an implicit transaction that fails: %v, want 22012", err)
			}
			nl.got(t, "an implicit transaction that fails", "")

			pipeline(t, fc, "SELECT nf('m')", "INSERT INTO t VALUES (6)")
			nl.got(t, "a pipeline", "1:ch/m", "m")

			if got := query(t, lc, "SELECT count(*) FROM t"); got != "5" {
				t.Fatalf("the leader has %s rows, want 5", got)
			}
		})
	}
}

// A COMMIT that fails on the leader undoes the LISTEN of its block on the follower, but one whose outcome is not known
// (08007) keeps it: the leader may have committed, and delivers the notifications of the block then.
func TestRouteNotifyListenWhenCommitFails(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			fs, _, fc, lc, _, h := notifyPair(t, open)
			query(t, fc, "CREATE TABLE t (a int)")
			me := listen(t, fs, "sentinel")
			for _, c := range []struct{ code, ch string }{{"40001", "c1"}, {"08007", "c2"}} {
				h.fail = Errorf(c.code, "the commit fails")
				query(t, me.c, "BEGIN; INSERT INTO t VALUES (1); LISTEN "+c.ch)
				if err := me.c.Exec(context.Background(), "COMMIT").Close(); pgCode(err) != c.code {
					t.Fatalf("COMMIT: %v, want %s", err, c.code)
				}
				h.fail = nil
				query(t, lc, "NOTIFY "+c.ch+", 'x'")
				if c.code == "08007" {
					if got := me.next(t); got != c.ch+":x" {
						t.Fatalf("after %s: got %q, want %s:x", c.code, got, c.ch)
					}
				} else {
					me.none(t, lc, "after "+c.code)
				}
			}
		})
	}
}

// Without ReplicateNotify nothing of this changes: a notification that a STABLE function sends on the follower is
// not carried to the leader when the transaction moves there.
func TestRouteNotifyOffUnchanged(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			var fs, ls *Server
			ls, lc := serve(t, Config{Commit: applyTo(&fs)})
			fs, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
				if open {
					return ls.OpenBackend(ctx, info)
				}
				return dialLeader(ctx, ls, info, func(context.Context) error { return nil })
			}})
			query(t, fc, "CREATE TABLE t (a int)")
			query(t, fc, stableNotifier)
			ll := listen(t, ls, "ch", "sentinel")
			query(t, fc, "BEGIN; SELECT nf('a'); INSERT INTO t VALUES (1); COMMIT")
			query(t, fc, "SELECT nf('b'); INSERT INTO t VALUES (2)")
			ll.none(t, lc, "functions of the follower")
		})
	}
}

// Only a LISTEN takes effect before the COMMIT (PreCommit_Notify has no Exec_UnlistenPreCommit): an UNLISTEN, and a
// LISTEN that a failed string leaves behind, wait for the commit, so that a block that does not commit loses nothing
// and a block that rolls back to a savepoint does not keep them.
func TestRouteNotifyListenOnlyBeforeCommit(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			fs, _, fc, lc, _, _ := notifyPair(t, open)
			query(t, fc, "CREATE TABLE t (a int)")
			me := listen(t, fs, "a", "sentinel")

			// The UNLISTEN of a string that fails is not done: the notification that arrives meanwhile is kept.
			if err := me.c.Exec(context.Background(), "BEGIN; INSERT INTO t VALUES (1); UNLISTEN a; SELECT 1/0; COMMIT").Close(); pgCode(err) != "22012" {
				t.Fatalf("the string that fails: %v, want 22012", err)
			}
			query(t, lc, "NOTIFY a, 'x'")
			query(t, me.c, "ROLLBACK")
			if got := me.next(t); got != "a:x" {
				t.Fatalf("got %q, want a:x", got)
			}

			// A LISTEN of a failed string is undone by ROLLBACK TO the savepoint before it.
			query(t, me.c, "BEGIN; INSERT INTO t VALUES (2); SAVEPOINT s")
			if err := me.c.Exec(context.Background(), "LISTEN b; SELECT 1/0; COMMIT").Close(); pgCode(err) != "22012" {
				t.Fatalf("the string that fails: %v, want 22012", err)
			}
			query(t, me.c, "ROLLBACK TO s; COMMIT")
			query(t, lc, "NOTIFY b, 'no'")
			me.none(t, lc, "a LISTEN that was rolled back to a savepoint")
		})
	}
}

// On the node that writes, an UNLISTEN of a transaction whose commit fails does not stop the session hearing what the
// hook delivered meanwhile.
func TestNotifyUnlistenWaitsForCommit(t *testing.T) {
	var s *Server
	fail := true
	s, sc := serve(t, Config{ReplicateNotify: true, Commit: func(ctx context.Context, segs []Segment, w *Writer) error {
		if fail {
			s.Deliver([]Notification{{PID: 1, Channel: "a", Payload: "x"}}) // another transaction's, meanwhile
			return Errorf("40001", "the commit fails")
		}
		return w.Commit()
	}})
	fail = false
	query(t, sc, "CREATE TABLE t (a int)")
	l := listen(t, s, "a")
	fail = true
	query(t, l.c, "BEGIN; INSERT INTO t VALUES (1); UNLISTEN a")
	if err := l.c.Exec(context.Background(), "COMMIT").Close(); pgCode(err) != "40001" {
		t.Fatalf("COMMIT: %v, want 40001", err)
	}
	if got := l.next(t); got != "a:x" {
		t.Fatalf("got %q, want a:x", got)
	}
}

// Many notifications noted on the follower go to the leader in several statements: 3000 of them (more than the
// columns of one SELECT) commit, in a block that moves, in an implicit transaction and in a block that only read. A
// total that the leader's message cannot hold fails with 54000 at once, and the session goes on.
func TestRouteNotifyManyFromFunction(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open=%v", open), func(t *testing.T) {
			fs, ls, fc, lc, _, h := notifyPair(t, open)
			query(t, fc, "CREATE TABLE t (a int)")
			query(t, fc, `CREATE FUNCTION nfn(n int, pad int) RETURNS int STABLE LANGUAGE plpgsql AS $$ BEGIN
				FOR i IN 1..n LOOP PERFORM pg_notify('ch', i::text || repeat('x', pad)); END LOOP; RETURN n; END $$`)
			nl := notifyListeners{[]*listener{listen(t, fs, "ch", "sentinel"), listen(t, ls, "ch", "sentinel")}, lc, h}
			h.take()
			count := func(what string, n int) {
				t.Helper()
				for _, l := range nl.ls {
					for i := 1; i <= n; i++ {
						if got := l.next(t); got != "ch:"+fmt.Sprint(i) {
							t.Fatalf("%s: notification %d is %q", what, i, got)
						}
					}
				}
				h.take()
				query(t, lc, "NOTIFY sentinel, 'end'")
				for _, l := range nl.ls {
					if got := l.next(t); got != "sentinel:end" {
						t.Fatalf("%s: more than %d notifications: %q", what, n, got)
					}
				}
			}
			query(t, fc, "BEGIN; SELECT nfn(3000, 0); INSERT INTO t VALUES (1); COMMIT")
			count("a block that moves", 3000)
			query(t, fc, "SELECT nfn(3000, 0); INSERT INTO t VALUES (2)")
			count("an implicit transaction", 3000)
			query(t, fc, "BEGIN; SELECT nfn(3000, 0); COMMIT")
			count("a block that only read", 3000)
			pipeline(t, fc, "SELECT nfn(3000, 0)", "INSERT INTO t VALUES (3)")
			count("a pipeline", 3000)

			// 3000 notifications of 3 KB are 9 MB.
			start := time.Now()
			query(t, fc, "BEGIN; SELECT nfn(3000, 3000)")
			err := fc.Exec(context.Background(), "INSERT INTO t VALUES (4)").Close()
			if pgCode(err) != "54000" {
				t.Fatalf("too many notifications for one message: %v, want 54000", err)
			}
			query(t, fc, "ROLLBACK")
			if d := time.Since(start); d > 10*time.Second {
				t.Fatalf("took %v", d)
			}
			query(t, fc, "INSERT INTO t VALUES (5)")
		})
	}
}

// RouteInfo.PID, which DialBackend sends as pqlite.pid (a leader of an older version refuses the setting), is set only
// with ReplicateNotify.
func TestRouteInfoPIDOnlyWithReplicateNotify(t *testing.T) {
	for _, flag := range []bool{false, true} {
		var got RouteInfo
		_, c := serve(t, Config{ReplicateNotify: flag, Route: func(_ context.Context, info RouteInfo) (Backend, error) {
			got = info
			return nil, nil
		}})
		query(t, c, "CREATE TABLE t (a int)")
		if (got.PID != 0) != flag {
			t.Errorf("ReplicateNotify=%v: RouteInfo.PID = %d", flag, got.PID)
		}
	}
}
