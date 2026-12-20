package stream

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// until polls cond every 50 ms for up to d and fails with what when it stays false.
func until(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for dl := time.Now().Add(d); time.Now().Before(dl); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("not within %v: %s", d, what)
}

// pgRows runs query on c and returns its rows, as space separated values, one row to a line.
func pgRows(t *testing.T, c *pgx.Conn, query string) string {
	t.Helper()
	rows, err := c.Query(context.Background(), query)
	if err != nil {
		return "error: " + err.Error()
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(fmt.Sprint(vals), "["), "]"))
	}
	if err := rows.Err(); err != nil {
		return "error: " + err.Error()
	}
	return strings.Join(out, "\n")
}

// caughtUp is true when r is ready and has applied everything that p has.
func caughtUp(p, r *StreamNode) func() bool {
	return func() bool { return r.Ready() == nil && r.Status().AppliedIndex == p.Status().AppliedIndex }
}

// A replica copies the primary's database, then follows its changes: rows, DDL, sequences and the catalog rows of a
// temporary table arrive; a write on the replica is refused with 25006; pg_is_in_recovery() is true on it and false
// on the primary; the primary lists the replica with everything acknowledged and prunes its log to it; and a restarted
// replica resumes without copying again. The test runs in a process of its own.
func TestStreamReplica(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	paddr := freePort(t)
	p := streamKeyed(t, t.TempDir(), func(c *Config) { c.Listen = paddr })
	pc := streamConnect(t, p)
	pgExec(t, pc, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'one'), (2, 'two')`, `CREATE SEQUENCE sq`)

	rdir := t.TempDir()
	open := func() *StreamNode {
		return streamKeyed(t, rdir, func(c *Config) { c.Primary = paddr })
	}
	r := open()
	if err := r.Ready(); err == nil {
		t.Fatal("a replica that has not copied the database is ready")
	}
	until(t, 30*time.Second, "the replica copies the database and catches up", caughtUp(p, r))
	rc := streamConnect(t, r)
	for _, q := range []string{`SELECT id, v FROM t ORDER BY id`} {
		if got, want := pgRows(t, rc, q), pgRows(t, pc, q); got != want || got == "" {
			t.Fatalf("%s on the replica: %q, on the primary: %q", q, got, want)
		}
	}
	st := r.Status()
	if st.State != "replica" || st.Replica == nil || !st.Replica.Connected || st.Replica.BaseCopies != 1 || st.Replica.Primary != paddr {
		t.Fatalf("replica status %+v %+v", st, st.Replica)
	}

	_, err := rc.Exec(ctx, `INSERT INTO t VALUES (9, 'nine')`)
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "25006" {
		t.Fatalf("a write on the replica: %v, want 25006", err)
	}
	for c, want := range map[*pgx.Conn]string{rc: "true", pc: "false"} {
		if got := pgRows(t, c, `SELECT pg_is_in_recovery()`); got != want {
			t.Fatalf("pg_is_in_recovery() = %s, want %s", got, want)
		}
	}

	// New writes arrive within 5 s: rows, DDL, a sequence, and a temporary table that its session drops.
	pgExec(t, pc, `INSERT INTO t VALUES (3, 'three')`, `ALTER TABLE t ADD COLUMN w int DEFAULT 7`, `CREATE INDEX t_v ON t (v)`,
		`UPDATE t SET w = 8 WHERE id = 3`, `CREATE TEMP TABLE tmp (x int)`, `INSERT INTO tmp VALUES (1)`)
	if got := pgRows(t, pc, `SELECT nextval('sq')`); got != "1" {
		t.Fatalf("nextval = %s", got)
	}
	until(t, 5*time.Second, "the replica has the changes", caughtUp(p, r))
	for _, q := range []string{`SELECT id, v, w FROM t ORDER BY id`, `SELECT last_value FROM sq`, `SELECT indexname FROM pg_indexes WHERE tablename = 't' ORDER BY 1`} {
		if got, want := pgRows(t, rc, q), pgRows(t, pc, q); got != want || got == "" || strings.HasPrefix(got, "error") {
			t.Fatalf("%s on the replica: %q, on the primary: %q", q, got, want)
		}
	}
	if got := pgRows(t, rc, `SELECT count(*) FROM tmp`); !strings.HasPrefix(got, "error") {
		t.Fatalf("the replica has the rows of a temporary table of the primary's session: %s", got)
	}
	pc.Close(ctx) // the session's temp schema drops, and the drop replicates
	pc = streamConnect(t, p)
	until(t, 5*time.Second, "the replica has the temp schema drop", caughtUp(p, r))

	// The primary lists the replica with everything acknowledged and keeps no log that it has.
	until(t, 5*time.Second, "the primary lists the replica at its index", func() bool {
		s := p.Status()
		return len(s.Replicas) == 1 && s.Replicas[0].NodeID == r.NodeID() && s.Replicas[0].Connected && s.Replicas[0].AckedIndex == s.AppliedIndex
	})
	until(t, 5*time.Second, "the primary prunes its log to the replica", func() bool { return len(logIndexes(t, p)) == 0 })
	if lg := p.Status().Log; lg == nil || lg.LastIndex != p.Status().AppliedIndex || lg.MaxBytes != DefaultReplicationMaxLog {
		t.Fatalf("log status %+v", lg)
	}
	if got := p.Status().Replicas[0].LagEntries; got != 0 {
		t.Fatalf("lag %d", got)
	}
	if code, body := streamAdminGet(t, p.HealthHandler(), "/metrics"); code != 200 || !strings.Contains(body, "pqlite_replication_lag_entries") {
		t.Fatalf("GET /metrics: %d, want pqlite_replication_lag_entries", code)
	}

	// A restarted replica resumes from its index: changes made while it was down arrive with no copy.
	rc.Close(ctx)
	r.Close()
	pgExec(t, pc, `INSERT INTO t VALUES (4, 'four', 1)`)
	r = open()
	until(t, 30*time.Second, "the restarted replica catches up", caughtUp(p, r))
	if got := r.Status().Replica.BaseCopies; got != 0 {
		t.Fatalf("the restarted replica copied the database %d times", got)
	}
	rc = streamConnect(t, r)
	if got, want := pgRows(t, rc, `SELECT id FROM t ORDER BY id`), "1\n2\n3\n4"; got != want {
		t.Fatalf("rows on the restarted replica: %q, want %q", got, want)
	}
	if left, _ := filepath.Glob(filepath.Join(rdir, "tmp", "stream-base*")); len(left) != 0 {
		t.Fatalf("base copy left behind: %v", left)
	}
}

// A replica that the log cap cuts off loses its stream: prune closes the connection of the slot that it drops, and
// leaves the one of a slot that it keeps. The test runs in a process of its own.
func TestStreamCapClosesConn(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	s := streamKeyed(t, t.TempDir(), func(c *Config) { c.ReplicationMaxLog = 3000 })
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`)
	conn := func(id string) net.Conn {
		a, b := net.Pipe()
		s.mu.Lock()
		s.conns[id] = &replicaConn{conn: a}
		s.mu.Unlock()
		t.Cleanup(func() { a.Close(); b.Close() })
		return b
	}
	slowEnd, fastEnd := conn("slow"), conn("fast")
	s.ackSlot("slow", s.Status().AppliedIndex)
	for i := 0; i < 6; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d, '%s')`, i, strings.Repeat("y", 1000)))
	}
	s.ackSlot("fast", s.Status().AppliedIndex)
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	slowEnd.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := slowEnd.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the connection of the slot that the cap dropped: read %v, want EOF", err)
	}
	fastEnd.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := fastEnd.Read(make([]byte, 1)); err == io.EOF {
		t.Fatal("the connection of the slot that the cap kept is closed")
	}
}
