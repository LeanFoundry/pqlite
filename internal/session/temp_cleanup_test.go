package session

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// tempCluster is a handler on a database of its own, with its scheduler, for the tests of the cleanup
// of temp schemas.
type tempCluster struct {
	h    *Handler
	db   *sqlitex.DB
	sch  *sched.Scheduler[*sqlitex.Conn]
	logs []string // what the handler logged
}

func newTempCluster(t *testing.T) *tempCluster {
	t.Helper()
	c := &tempCluster{}
	h, err := NewHandler(Config{Log: func(format string, args ...any) { c.logs = append(c.logs, fmt.Sprintf(format, args...)) }})
	if err != nil {
		t.Fatal(err)
	}
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	c.h, c.db, c.sch = h, db, sch
	return c
}

// open starts a session; it is closed at the end of the test unless the test closed it.
func (c *tempCluster) open(t *testing.T) *Session {
	t.Helper()
	sess, err := c.h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	return sess.(*Session)
}

// sqliteTables lists the names of the tables and indexes of the SQLite file, from a reader of its own.
func (c *tempCluster) sqliteTables(t *testing.T) []string {
	t.Helper()
	r, err := c.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	rows, err := r.Query(context.Background(), "SELECT name FROM sqlite_schema ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	dest := make([]driver.Value, 1)
	for {
		if err := rows.Next(dest); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		out = append(out, dest[0].(string))
	}
}

// wantTables checks that the SQLite file has the tables of before, and says what differs.
func (c *tempCluster) wantTables(t *testing.T, before []string, when string) {
	t.Helper()
	got := c.sqliteTables(t)
	for _, name := range got {
		if !slices.Contains(before, name) {
			t.Errorf("after %s the SQLite file has %s, which it did not have before", when, name)
		}
	}
	for _, name := range before {
		if !slices.Contains(got, name) {
			t.Errorf("after %s the SQLite file lacks %s", when, name)
		}
	}
}

// makeTemp makes a temp table with a key and a serial column, an index and a view in s.
func makeTemp(t *testing.T, s *Session) {
	t.Helper()
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE tc_t (id serial PRIMARY KEY, a int)"},
		{sql: "CREATE INDEX tc_i ON tc_t (a)"},
		{sql: "INSERT INTO tc_t (a) VALUES (1), (2)"},
		{sql: "CREATE TEMP SEQUENCE tc_q"},
		{sql: "CREATE TEMP VIEW tc_v AS SELECT a FROM tc_t"},
	})
}

// wantNoTemp checks through s that no temp schema or relation is in the catalog.
func wantNoTemp(t *testing.T, s *Session) {
	t.Helper()
	if got := rowsOf(t, s, "SELECT nspname FROM pg_namespace WHERE nspname LIKE 'pg\\_temp\\_%'"); len(got) != 0 {
		t.Errorf("temp schemas left: %v", got)
	}
	if got := rowsOf(t, s, "SELECT relname FROM pg_class WHERE relname LIKE 'tc\\_%' OR relpersistence = 't'"); len(got) != 0 {
		t.Errorf("temp relations left: %v", got)
	}
	if got := rowsOf(t, s, "SELECT typname FROM pg_type WHERE typname LIKE 'tc\\_%'"); len(got) != 0 {
		t.Errorf("temp types left: %v", got)
	}
}

// Close drops the session's temp schema with its tables, and a session that looks after it sees nothing
// of them, in the catalog or in the SQLite file; the number is free again (D10).
func TestTempCleanupAtSessionEnd(t *testing.T) {
	c := newTempCluster(t)
	a, b := c.open(t), c.open(t)
	before := c.sqliteTables(t)
	makeTemp(t, a)
	if got := rowsOf(t, b, "SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pg\\_temp\\_%'"); got[0] != "1" {
		t.Fatalf("before Close: %v temp schemas", got)
	}
	if after := c.sqliteTables(t); len(after) <= len(before) {
		t.Fatalf("the temp table made nothing in the SQLite file: %v", after)
	}
	a.Close()
	wantNoTemp(t, b)
	c.wantTables(t, before, "Close")
	if got := c.h.temps.alloc(); got != 0 {
		t.Errorf("number after Close: %d, want 0 free", got)
	}
	// Closing again, or a session that never made one, does nothing.
	a.Close()
	b.Close()
}

// Close waits for the writer, which another session holds, as long as it takes, and then drops the schema.
func TestTempCleanupWaitsForWriter(t *testing.T) {
	ctx := context.Background()
	c := newTempCluster(t)
	a, b := c.open(t), c.open(t)
	makeTemp(t, a)
	mustRun(t, b, "BEGIN")
	if _, err := b.writer(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { a.Close(); close(done) }()
	select {
	case <-done:
		t.Fatal("Close returned while another session held the writer")
	case <-time.After(300 * time.Millisecond):
	}
	if got := oneInt(t, b, "SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pg\\_temp\\_%'"); got != "1" {
		t.Errorf("before the writer is released: %s temp schemas, want 1", got)
	}
	mustRun(t, b, "COMMIT")
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after the writer was released")
	}
	wantNoTemp(t, b)
}

// leave makes a schema that a crashed server would leave: the session's temp objects stay and the session
// forgets them, so that its Close does not drop them and its number is free.
func leave(s *Session) {
	s.releaseTempNumber()
	s.tempNS = 0
}

// CleanTemp drops every temp schema, whoever's, in one transaction (D11): the table, index, sequence and
// view of a schema left by a crash go, in the catalog and in the SQLite file.
func TestTempCleanupAtStart(t *testing.T) {
	c := newTempCluster(t)
	sess := c.open(t)
	before := c.sqliteTables(t)
	var ss []*Session
	for range 4 {
		s := c.open(t)
		s.tempNumber() // takes 0, 1, 2, 3
		ss = append(ss, s)
	}
	makeTemp(t, ss[3])
	if got := oneInt(t, sess, "SELECT nspname FROM pg_namespace WHERE nspname LIKE 'pg\\_temp\\_%'"); got != "pg_temp_3" {
		t.Fatalf("schema %s, want pg_temp_3", got)
	}
	leave(ss[3])
	if err := c.h.CleanTemp(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantNoTemp(t, sess)
	c.wantTables(t, before, "CleanTemp")
	// With nothing left it does nothing.
	if err := c.h.CleanTemp(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A schema left over that nobody cleaned goes at the first use of the number, with its tables, and the new
// session has the name free.
func TestTempLeftoverCleanedAtFirstUse(t *testing.T) {
	c := newTempCluster(t)
	old := c.open(t)
	makeTemp(t, old)
	leave(old)
	s := c.open(t)
	if got := rowsOf(t, s, "SELECT relname FROM pg_class WHERE relname = 'tc_t'"); len(got) != 1 {
		t.Fatalf("the leftover is not visible before: %v", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE tc_t (b text)"},
		{sql: "SELECT count(*) FROM tc_t", rows: []string{"0"}},
		{sql: "SELECT relname FROM pg_class WHERE relname LIKE 'tc\\_%' ORDER BY 1", rows: []string{"tc_t"}},
	})
}

// A session with a temp table that waits for its next message holds no connection of the scheduler: the
// writer and every reader are free, so that sessions never exhaust the pool.
func TestIdleSessionWithTempHoldsNoConnection(t *testing.T) {
	ctx := context.Background()
	c := newTempCluster(t)
	s := c.open(t)
	makeTemp(t, s)
	mustRun(t, s, "SELECT count(*) FROM tc_t")
	if s.write != nil || s.pin != nil {
		t.Fatalf("idle session holds writer %v, pin %v", s.write, s.pin)
	}
	w, err := c.sch.AcquireWrite(ctx, sched.NoWait())
	if err != nil {
		t.Fatalf("the writer is held: %v", err)
	}
	c.sch.Release(w)
	var leases []*sched.Lease[*sqlitex.Conn]
	for i := range 2 {
		l, err := c.sch.AcquireRead(ctx, sched.NoWait())
		if err != nil {
			t.Fatalf("reader %d is held: %v", i, err)
		}
		leases = append(leases, l)
	}
	for _, l := range leases {
		c.sch.Release(l)
	}
}

// failingTemp makes in s the temp schema that a cleanup cannot drop: a permanent table has a column of the
// type of a temp table, so that the cascade leaves it with no column, which pqlite does not support yet.
func failingTemp(t *testing.T, s *Session) {
	t.Helper()
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE tt (n int)"},
		{sql: "CREATE TABLE tc_p (r tt)"},
	})
}

// A cleanup that fails at Close is logged and keeps the number, so that no other session names the schema that
// is still there; the server and the other sessions go on.
func TestTempCleanupFailureAtClose(t *testing.T) {
	c := newTempCluster(t)
	a, b := c.open(t), c.open(t)
	failingTemp(t, a)
	a.Close()
	if len(c.logs) != 1 || !strings.Contains(c.logs[0], "pg_temp_0") || !strings.Contains(c.logs[0], "tables without columns are not supported in pqlite yet") {
		t.Errorf("log %q, want one line about pg_temp_0 and the unsupported drop", c.logs)
	}
	if got := oneInt(t, b, "SELECT count(*) FROM pg_namespace WHERE nspname = 'pg_temp_0'"); got != "1" {
		t.Errorf("the schema that could not be dropped: %s rows, want 1", got)
	}
	if got := c.h.temps.alloc(); got != 1 {
		t.Errorf("next number %d, want 1: 0 stays taken", got)
	}
	c.h.temps.release(1)
	runSteps(t, b, []seqStep{
		{sql: "CREATE TEMP TABLE tc_t (a int)"},
		{sql: "INSERT INTO tc_t VALUES (1)"},
		{sql: "SELECT a FROM tc_t", rows: []string{"1"}},
	})
	if got := oneInt(t, b, "SELECT nspname FROM pg_namespace WHERE oid = pg_my_temp_schema()"); got != "pg_temp_1" {
		t.Errorf("schema of b %s, want pg_temp_1", got)
	}
}

// A schema that CleanTemp cannot drop is logged and its number reserved; the others go, and the start goes on.
func TestTempCleanupFailureAtStart(t *testing.T) {
	c := newTempCluster(t)
	a, b, sess := c.open(t), c.open(t), c.open(t)
	failingTemp(t, a)
	makeTemp(t, b)
	leave(a)
	leave(b)
	if err := c.h.CleanTemp(context.Background()); err != nil {
		t.Fatalf("CleanTemp: %v", err)
	}
	if got := rowsOf(t, sess, "SELECT nspname FROM pg_namespace WHERE nspname LIKE 'pg\\_temp\\_%'"); len(got) != 1 || got[0] != "pg_temp_0" {
		t.Errorf("schemas left %v, want pg_temp_0 only", got)
	}
	if len(c.logs) != 1 || !strings.Contains(c.logs[0], "pg_temp_0") {
		t.Errorf("log %q, want one line about pg_temp_0", c.logs)
	}
	if got := c.h.temps.alloc(); got != 1 {
		t.Errorf("next number %d, want 1: 0 is reserved", got)
	}
}

// A session whose CREATE TEMP was rolled back has a number and no schema: Close sees that on a reader and
// does not wait for the writer.
func TestTempCloseWithoutSchemaDoesNotWait(t *testing.T) {
	ctx := context.Background()
	c := newTempCluster(t)
	a, b := c.open(t), c.open(t)
	runSteps(t, a, []seqStep{{sql: "BEGIN"}, {sql: "CREATE TEMP TABLE tc_x (a int)"}, {sql: "ROLLBACK"}})
	if !a.hasTempNum {
		t.Fatal("the session has no number")
	}
	mustRun(t, b, "BEGIN")
	if _, err := b.writer(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { a.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close waited for the writer")
	}
	if got := c.h.temps.alloc(); got != 0 {
		t.Errorf("number after Close: %d, want 0 free", got)
	}
	mustRun(t, b, "COMMIT")
}
