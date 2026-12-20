package session

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/wire"
)

// sent is what Notifications returns, as "pid channel payload" lines.
func sent(s *Session) []string {
	var out []string
	for _, n := range s.Notifications() {
		out = append(out, fmt.Sprintf("%d %s %s", n.PID, n.Channel, n.Payload))
	}
	return out
}

func wantSent(t *testing.T, what string, s *Session, want ...string) {
	t.Helper()
	if got := sent(s); !slices.Equal(got, want) {
		t.Errorf("%s: notifications %q, want %q", what, got, want)
	}
}

// TestNotify: NOTIFY, LISTEN, UNLISTEN and pg_notify with what PostgreSQL 18.7 sent for the same statements on one
// connection (the order of the notifications, the duplicates collapsed, what a savepoint or a rollback forgets).
func TestNotify(t *testing.T) {
	s := open(t, nil)
	s.SetPID(42)
	runAll(t, s, `LISTEN foo`, `NOTIFY foo, 'a'`)
	wantSent(t, "autocommit", s, "42 foo a")

	// One notification per channel and payload in a transaction, in the order of the first; ROLLBACK TO forgets the
	// later ones.
	runAll(t, s, `BEGIN`, `NOTIFY foo, 'b'`, `NOTIFY foo, 'b'`, `NOTIFY foo, 'c'`, `NOTIFY foo, 'b'`, `SAVEPOINT s`,
		`NOTIFY foo, 'd'`, `ROLLBACK TO s`, `NOTIFY foo, 'e'`, `NOTIFY foo, 'd'`)
	wantSent(t, "before commit", s)
	runAll(t, s, `COMMIT`)
	wantSent(t, "commit", s, "42 foo b", "42 foo c", "42 foo e", "42 foo d")

	// LISTEN takes effect at COMMIT, and the notification of the same transaction reaches it.
	runAll(t, s, `BEGIN`, `LISTEN bar`, `NOTIFY bar, 'x'`, `COMMIT`)
	wantSent(t, "listen and notify", s, "42 bar x")
	runAll(t, s, `BEGIN`, `NOTIFY foo, 'rolled'`, `ROLLBACK`)
	wantSent(t, "rollback", s)
	runAll(t, s, `BEGIN`, `UNLISTEN foo`, `NOTIFY foo, 'gone'`, `NOTIFY bar, 'y'`, `COMMIT`)
	wantSent(t, "unlisten", s, "42 bar y")
	runAll(t, s, `BEGIN`, `LISTEN zed`, `ROLLBACK`, `NOTIFY zed, 'no'`)
	wantSent(t, "rolled back listen", s)
	if _, err := run(s, `BEGIN; NOTIFY bar, 'inerr'; SELECT 1/0; COMMIT`); err == nil {
		t.Fatal("division by zero did not fail")
	}
	runAll(t, s, `ROLLBACK`)
	wantSent(t, "error in the transaction", s)
	runAll(t, s, `BEGIN`, `SAVEPOINT s`, `NOTIFY bar, 'sub'`)
	if _, err := run(s, `SELECT 1/0`); err == nil {
		t.Fatal("division by zero did not fail")
	}
	runAll(t, s, `ROLLBACK TO s`, `NOTIFY bar, 'after'`, `COMMIT`)
	wantSent(t, "error in a savepoint", s, "42 bar after")

	// pg_notify: a NULL channel is the empty one and a NULL payload is empty; the names are as the identifier case
	// folds them.
	wantOne(t, s, `SELECT pg_notify('foo', 'p') IS NULL, pg_notify('foo', 'p')::text = '', pg_typeof(pg_notify('foo', 'p'))`, "f|t|void")
	runAll(t, s, `SELECT pg_notify('bar', NULL)`, `NOTIFY "Mixed", 'm'`, `LISTEN "Mixed"`, `NOTIFY "Mixed"`, `NOTIFY mixed, 'low'`)
	wantSent(t, "pg_notify", s, "42 bar ", "42 Mixed ")
	runAll(t, s, `SELECT 1 ; NOTIFY bar, 'multi' ; SELECT 2`)
	wantSent(t, "one query string", s, "42 bar multi")
	wantSQLErr(t, s, `SELECT pg_notify('', 'p')`, "22023", "channel name cannot be empty")
	wantSQLErr(t, s, `SELECT pg_notify(NULL, 'p')`, "22023", "channel name cannot be empty")
	wantSQLErr(t, s, `SELECT pg_notify(repeat('c', 64), 'p')`, "22023", "channel name too long")
	wantSQLErr(t, s, `SELECT pg_notify('foo', repeat('x', 8000))`, "22023", "payload string too long")
	wantSQLErr(t, s, `NOTIFY foo, '`+strings.Repeat("x", 8000)+`'`, "22023", "payload string too long")
	runAll(t, s, `SELECT pg_notify(repeat('c', 63), repeat('x', 7999))`)
	wantSent(t, "the longest", s)

	// UNLISTEN * and DISCARD ALL end every LISTEN; a read-only transaction may notify.
	runAll(t, s, `UNLISTEN *`, `NOTIFY bar, 'after'`, `LISTEN bar`, `LISTEN bar`, `NOTIFY bar, 'twice'`)
	wantSent(t, "unlisten all", s, "42 bar twice")
	runAll(t, s, `BEGIN READ ONLY`, `NOTIFY bar, 'ro'`, `COMMIT`)
	wantSent(t, "read only", s, "42 bar ro")
	runAll(t, s, `DISCARD ALL`, `NOTIFY bar, 'discarded'`)
	wantSent(t, "discard all", s)

	// The extended protocol runs them as well.
	runAll(t, s, `LISTEN ext`)
	mustParse(t, s, "n1", `NOTIFY ext, 'viaparse'`)
	mustBind(t, s, "", "n1")
	if _, tag := rowsAndTag(t, mustExec(t, s, "")); tag != "NOTIFY" {
		t.Errorf("tag %q, want NOTIFY", tag)
	}
	mustSync(t, s)
	wantSent(t, "extended", s, "42 ext viaparse")
}

// TestNotifyBetweenSessions: a notification goes to the other session that listens, with the sender's PID, when
// the sender commits, and wakes the connection of the listener; a session that has left gets none.
func TestNotifyBetweenSessions(t *testing.T) {
	a, b := openTwo(t)
	a.SetPID(1)
	b.SetPID(2)
	runAll(t, a, `LISTEN ch`)
	runAll(t, b, `BEGIN`, `NOTIFY ch, 'one'`, `NOTIFY other, 'x'`)
	wantSent(t, "before commit", a)
	select {
	case <-a.Wake():
		t.Fatal("woken before the commit")
	default:
	}
	runAll(t, b, `COMMIT`)
	select {
	case <-a.Wake():
	case <-time.After(time.Second):
		t.Fatal("not woken by the commit")
	}
	runAll(t, b, `NOTIFY ch, 'two'`)
	wantSent(t, "the listener", a, "2 ch one", "2 ch two")
	wantSent(t, "the sender, which does not listen", b)

	// A LISTEN that is still open does not hear what was sent before it commits.
	runAll(t, b, `BEGIN`, `LISTEN ch`)
	runAll(t, a, `NOTIFY ch, 'three'`)
	runAll(t, b, `COMMIT`)
	runAll(t, a, `NOTIFY ch, 'four'`)
	wantSent(t, "listen after the notification", b, "1 ch four")
	wantSent(t, "the listener that sends too", a, "1 ch three", "1 ch four")

	b.Close()
	runAll(t, a, `NOTIFY ch, 'five'`)
	wantSent(t, "the listener that has left", b)
	wantSent(t, "the one that stays", a, "1 ch five")
}

// A statement that runs again on the writer (a STABLE function that calls nextval, which the first run, without the
// writer, found out too late) does not send the notification of its first run as well: the notification that stands
// is the one of the run that counts, as the savepoint of the statement forgets the first.
func TestNotifyStatementRunAgain(t *testing.T) {
	s := open(t, nil)
	s.SetPID(7)
	runAll(t, s, `CREATE SEQUENCE nrun_seq`,
		`CREATE FUNCTION nrun() RETURNS bigint LANGUAGE plpgsql STABLE AS $$ BEGIN PERFORM pg_notify('nrun', clock_timestamp()::text); PERFORM nextval('nrun_seq'); RETURN 1; END $$`,
		`LISTEN nrun`)
	runAll(t, s, `SELECT nrun()`)
	if got := sent(s); len(got) != 1 {
		t.Fatalf("one statement sent %d notifications %q, want 1", len(got), got)
	}
}

// A session that runs for another node's (a forwarded one) sends notifications as that session, and records no LISTEN or
// UNLISTEN: the session that it runs for listens, on its own node. Without ReplicateNotify nothing of this applies.
func TestNotifyForwardedSession(t *testing.T) {
	st := wire.Startup{User: "postgres", Database: "postgres", Forwarded: true, PID: 77}
	s := openStartup(t, Config{ReplicateNotify: true}, st, 2<<20)
	s.SetPID(5) // the connection's own, which BackendKeyData carries
	runAll(t, s, `LISTEN foo`, `BEGIN`, `LISTEN bar`, `COMMIT`)
	runAll(t, s, `BEGIN`, `NOTIFY foo, 'a'`, `NOTIFY bar, 'b'`)
	if got := s.pendingNotifications(); fmt.Sprint(got) != "[{77 foo a} {77 bar b}]" {
		t.Errorf("a forwarded session's notifications: %v, want those of PID 77", got)
	}
	runAll(t, s, `ROLLBACK`)
	if n := len(s.notify.listening); n != 0 {
		t.Errorf("a forwarded session listens to %d channels, want 0", n)
	}

	s = openStartup(t, Config{}, st, 2<<20)
	s.SetPID(5)
	runAll(t, s, `LISTEN foo`, `NOTIFY foo, 'a'`)
	wantSent(t, "without ReplicateNotify", s, "5 foo a")
}

// mayCommit: a string with a COMMIT may commit, an implicit transaction ends in one, a string that ends in ROLLBACK
// does not.
func TestMayCommit(t *testing.T) {
	for _, c := range []struct {
		sql   string
		block bool
		want  bool
	}{
		{"SELECT 1", false, true},
		{"SELECT 1", true, false},
		{"COMMIT", true, true},
		{"INSERT INTO t VALUES (1); COMMIT", true, true},
		{"BEGIN; SELECT 1", false, false},
		{"BEGIN; SELECT 1; COMMIT", false, true},
		{"ROLLBACK", true, false},
		{"BEGIN; LISTEN a; ROLLBACK", false, false},
	} {
		s := open(t, nil)
		s.block = c.block
		stmts, err := parseQuery(c.sql)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.mayCommit(stmts); got != c.want {
			t.Errorf("mayCommit(%q, block=%v) = %v, want %v", c.sql, c.block, got, c.want)
		}
	}
}
