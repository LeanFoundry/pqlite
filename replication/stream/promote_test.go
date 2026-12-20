package stream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// streamPost posts to the admin handler of s.
func streamPost(t *testing.T, s *StreamNode, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
	return rec.Code, rec.Body.String()
}

// streamPair is a primary and a replica that has copied its database, both with a table t of one row, the primary
// with a connection.
func streamPair(t *testing.T) (p, r *StreamNode, paddr, raddr string) {
	t.Helper()
	paddr, raddr = freePort(t), freePort(t)
	p = streamKeyed(t, t.TempDir(), func(c *Config) { c.Listen = paddr })
	pgExec(t, streamConnect(t, p), `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'one')`)
	r = streamKeyed(t, t.TempDir(), func(c *Config) { c.Listen, c.Primary = raddr, paddr })
	until(t, 30*time.Second, "the replica copies the database", caughtUp(p, r))
	return p, r, paddr, raddr
}

// POST /promote makes a replica a primary: it takes writes, on sessions that were open as well, has a new stream id
// and pg_is_in_recovery() false, and a new replica copies its database with the rows written after the promotion.
// A second promotion is refused with 409. The old primary's directory is not a replica's, and the promoted node's
// directory opens as a primary, and as no replica of the old one. The test runs in a process of its own.
func TestStreamPromote(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	p, r, paddr, raddr := streamPair(t)
	rc := streamConnect(t, r)
	oldID := r.ident.Load().id
	if code, body := streamPost(t, p, "/promote"); code != http.StatusConflict {
		t.Fatalf("POST /promote on the primary: %d %s, want 409", code, body)
	}
	select {
	case <-r.Promoted():
		t.Fatal("a replica is promoted before it is")
	default:
	}
	p.Close()

	code, body := streamPost(t, r, "/promote")
	var st StreamStatus
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.State != "primary" {
		t.Fatalf("POST /promote: %d %s", code, body)
	}
	select {
	case <-r.Promoted():
	default:
		t.Fatal("Promoted() is open after the promotion")
	}
	if code, _ := streamPost(t, r, "/promote"); code != http.StatusConflict {
		t.Fatalf("a second POST /promote: %d, want 409", code)
	}
	if id := r.ident.Load().id; id == oldID || len(id) != 32 {
		t.Fatalf("stream id %q after the promotion, was %q", id, oldID)
	}
	pgExec(t, rc, `INSERT INTO t VALUES (2, 'after')`) // a session from before the promotion
	if got := pgRows(t, rc, `SELECT pg_is_in_recovery()`); got != "false" {
		t.Fatalf("pg_is_in_recovery() after the promotion: %s", got)
	}

	// A new replica copies the promoted node, with its row.
	n := streamKeyed(t, t.TempDir(), func(c *Config) { c.Primary = raddr })
	until(t, 30*time.Second, "a new replica copies the promoted node", caughtUp(r, n))
	if got := pgRows(t, streamConnect(t, n), `SELECT id FROM t ORDER BY id`); got != "1\n2" {
		t.Fatalf("rows on the new replica: %q", got)
	}
	pgExec(t, rc, `INSERT INTO t VALUES (3, 'streamed')`)
	until(t, 5*time.Second, "the new replica follows the promoted node", caughtUp(r, n))

	// The old primary's directory holds a primary's database, so it is no replica of the promoted node.
	_, err := Open(ctx, Config{DataDir: p.cfg.DataDir, Database: "pg",
		ClusterKeys: [][]byte{make([]byte, 32)}, Listen: freePort(t), Primary: raddr})
	if err == nil || !strings.Contains(err.Error(), "holds a primary's database") {
		t.Fatalf("the old primary's directory as a replica: %v, want a refusal", err)
	}
	// The promoted node holds a primary's database too: it opens as a primary, and not with SQLRAFT_PRIMARY.
	rc.Close(ctx)
	r.Close()
	_, err = Open(ctx, Config{DataDir: r.cfg.DataDir, Database: "pg",
		ClusterKeys: [][]byte{make([]byte, 32)}, Listen: freePort(t), Primary: paddr})
	if err == nil || !strings.Contains(err.Error(), "holds a primary's database") {
		t.Fatalf("the promoted node's directory with SQLRAFT_PRIMARY: %v, want a refusal", err)
	}
	r = streamKeyed(t, r.cfg.DataDir, func(c *Config) { c.Listen = raddr })
	if got := r.Status(); got.State != "primary" || got.AppliedIndex == 0 {
		t.Fatalf("the promoted node's directory without SQLRAFT_PRIMARY: %+v", got)
	}
	if got := pgRows(t, streamConnect(t, r), `SELECT id FROM t ORDER BY id`); got != "1\n2\n3" {
		t.Fatalf("rows after the restart: %q", got)
	}
}

// pg_promote() promotes a replica, true once it is a primary, and fails with 55000 on a node that is not a replica,
// the promoted node included. The test runs in a process of its own.
func TestStreamPgPromote(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	p, r, _, _ := streamPair(t)
	pc, rc := streamConnect(t, p), streamConnect(t, r)
	for _, q := range []string{`SELECT pg_promote()`, `SELECT pg_promote(false)`} {
		_, err := pc.Exec(context.Background(), q)
		if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "55000" {
			t.Fatalf("%s on a primary: %v, want 55000", q, err)
		}
	}
	if got := pgRows(t, rc, `SELECT pg_promote()`); got != "true" {
		t.Fatalf("pg_promote() on the replica: %q, want true", got)
	}
	if r.Status().State != "primary" {
		t.Fatalf("state %q after pg_promote()", r.Status().State)
	}
	pgExec(t, rc, `INSERT INTO t VALUES (2, 'after')`)
	_, err := rc.Exec(context.Background(), `SELECT pg_promote()`)
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "55000" {
		t.Fatalf("pg_promote() on the promoted node: %v, want 55000", err)
	}
}

// A directory whose database says replica, started with no SQLRAFT_PRIMARY, is promoted at start: it opens as a
// primary with a new stream id. The test runs in a process of its own.
func TestStreamPromoteAtStart(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	_, r, _, _ := streamPair(t)
	oldID := r.ident.Load().id
	r.Close()
	s := streamKeyed(t, r.cfg.DataDir)
	select {
	case <-s.Promoted():
	default:
		t.Fatal("a replica directory with no SQLRAFT_PRIMARY is not promoted at start")
	}
	if got := s.Status(); got.State != "primary" || s.ident.Load().id == oldID {
		t.Fatalf("status %+v, stream id %q (was %q)", got, s.ident.Load().id, oldID)
	}
	c := streamConnect(t, s)
	pgExec(t, c, `INSERT INTO t VALUES (2, 'after')`)
	if got := pgRows(t, c, `SELECT id FROM t ORDER BY id`); got != "1\n2" {
		t.Fatalf("rows: %q", got)
	}
}
