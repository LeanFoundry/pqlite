package stream

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/wire"
	"github.com/LeanFoundry/pqlite/replication/engine"
	"github.com/LeanFoundry/pqlite/replication/engine/pqlite"
)

// streamKeyed is a node with a cluster key, which turns the change log on: a primary, or a replica when mutate sets
// Config.Primary. It listens on a free port, or on the Listen that mutate sets.
func streamKeyed(t *testing.T, dir string, mutate ...func(*Config)) *StreamNode {
	t.Helper()
	cfg := Config{DataDir: dir, Database: "pg", ClusterKeys: [][]byte{make([]byte, 32)}, Listen: freePort(t)}
	for _, m := range mutate {
		m(&cfg)
	}
	s, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// logIndexes is the idx of every row of the change log, in order.
func logIndexes(t *testing.T, s *StreamNode) []uint64 {
	t.Helper()
	rows, err := s.DB().Query(`SELECT idx FROM _pqlite_changes ORDER BY idx`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var i uint64
		if err := rows.Scan(&i); err != nil {
			t.Fatal(err)
		}
		out = append(out, i)
	}
	return out
}

// userTables dumps the user tables of db (the files name them t<OID>), rows in the order of their first column.
func userTables(t *testing.T, db *sql.DB) string {
	t.Helper()
	names, err := db.Query(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name GLOB 't[0-9]*' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for names.Next() {
		var n string
		names.Scan(&n)
		tables = append(tables, n)
	}
	names.Close()
	var out strings.Builder
	for _, n := range tables {
		fmt.Fprintf(&out, "%s:", n)
		rows, err := db.Query(`SELECT * FROM "` + n + `" ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			rows.Scan(ptrs...)
			fmt.Fprintf(&out, " %v", vals)
		}
		rows.Close()
		out.WriteString("\n")
	}
	return out.String()
}

// With a cluster key the primary writes each change into _pqlite_changes in the transaction that makes it, with
// contiguous indexes and none for a rollback; no commit writes the index a second time in _pqlite_applied. Each row is a
// Segments change, and replaying the rows on a copy taken before the writes gives the primary's tables. A file whose
// role is replica refuses writes with 25006. The test runs in a process of its own.
func TestStreamLogAppend(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	s := streamKeyed(t, dir)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'one')`)
	before := s.Status().AppliedIndex
	if before == 0 {
		t.Fatalf("applied index %d after two writes", before)
	}
	baseDir := t.TempDir()
	if _, err := s.store.Copy(ctx, baseDir); err != nil {
		t.Fatal(err)
	}

	wake := s.changed()
	pgExec(t, c, `INSERT INTO t VALUES (2, 'two')`)
	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("a commit did not wake the waiters")
	}
	n := len(logIndexes(t, s))
	pgExec(t, c, `BEGIN`, `INSERT INTO t VALUES (3, 'rolled back')`, `ROLLBACK`)
	if got := len(logIndexes(t, s)); got != n {
		t.Fatalf("a rollback left %d rows in the log, had %d", got, n)
	}
	pgExec(t, c, `BEGIN`, `INSERT INTO t VALUES (4, 'four'), (5, 'five')`, `UPDATE t SET v = 'ONE' WHERE id = 1`, `COMMIT`,
		`DELETE FROM t WHERE id = 2`, `CREATE TABLE u (k int PRIMARY KEY)`, `INSERT INTO u VALUES (7)`)
	pgExec(t, c, `SELECT 1`) // a read-only statement writes nothing

	idxs := logIndexes(t, s)
	if len(idxs) == 0 || idxs[len(idxs)-1] != s.Status().AppliedIndex {
		t.Fatalf("log %v, applied index %d", idxs, s.Status().AppliedIndex)
	}
	for i, x := range idxs {
		if x != idxs[0]+uint64(i) {
			t.Fatalf("log indexes are not contiguous: %v", idxs)
		}
	}
	if idxs[0] != 1 {
		t.Fatalf("the log starts at %d, want 1", idxs[0])
	}
	if applied, err := pqlite.AppliedIndex(ctx, s.DB()); err != nil || applied != idxs[len(idxs)-1] {
		t.Fatalf("the database holds index %d, %v; want %d", applied, err, idxs[len(idxs)-1])
	}
	var recorded int
	if err := s.DB().QueryRow(`SELECT count(*) FROM _pqlite_applied WHERE applied >= ?`, idxs[len(idxs)-1]).Scan(&recorded); err != nil || recorded != 0 {
		t.Fatalf("%d rows of _pqlite_applied have the newest index, %v: a commit wrote it twice", recorded, err)
	}

	// Replay the rows after the copy's index on the copy.
	base, err := pqlite.New(streamPQConfig(s.cfg, "copy")).Open(ctx, engine.OpenOptions{Dir: baseDir, Name: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	if base.Applied() != before {
		t.Fatalf("the copy is at index %d, want %d", base.Applied(), before)
	}
	rows, err := s.DB().Query(`SELECT idx, change FROM _pqlite_changes WHERE idx > ? ORDER BY idx`, before)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var idx uint64
		var data []byte
		if err := rows.Scan(&idx, &data); err != nil {
			t.Fatal(err)
		}
		e, err := wire.Decode(data)
		if err != nil || e.Kind != wire.KindChange || e.Database != "pg" || e.Change.Kind != engine.Segments || len(e.Change.Segs) == 0 {
			t.Fatalf("row %d: %+v, %v; want a Segments change of database pg", idx, e, err)
		}
		a, err := base.Begin(ctx, idx)
		if err != nil {
			t.Fatal(err)
		}
		if err := base.ApplyChange(ctx, a, e.Change); err != nil {
			t.Fatalf("applying row %d: %v", idx, err)
		}
		if err := a.Commit(idx); err != nil {
			t.Fatal(err)
		}
	}
	rows.Close()
	if got, want := userTables(t, base.ReadDB()), userTables(t, s.DB()); got != want || !strings.Contains(want, "ONE") {
		t.Fatalf("tables after replay:\n%s\nwant:\n%s", got, want)
	}

	// A file that says it is a replica takes no writes of clients.
	c.Close(ctx)
	s.Close()
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(filepath.Join(dir, "pqlite.db"), "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE _pqlite_stream SET role = 'replica'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s = streamKeyed(t, dir, func(c *Config) { c.Primary = freePort(t) }) // a primary that is not there
	_, err = streamConnect(t, s).Exec(ctx, `INSERT INTO t VALUES (9, 'nine')`)
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "25006" {
		t.Fatalf("a write on a replica: %v, want 25006", err)
	}
}

// slotsOf is the slots in _pqlite_slots, as node=acked.
func slotsOf(t *testing.T, s *StreamNode) string {
	t.Helper()
	rows, err := s.DB().Query(`SELECT node_id, acked FROM _pqlite_slots ORDER BY node_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		var acked uint64
		rows.Scan(&id, &acked)
		out = append(out, fmt.Sprintf("%s=%d", id, acked))
	}
	return strings.Join(out, " ")
}

// The change log keeps the rows after the lowest acknowledged index of the slots, and the applied index when there
// are no slots; an acknowledgement only moves a slot forward; slots outlive a restart; and above
// Config.ReplicationMaxLog it drops the oldest rows and the slots that needed them. The test runs in a process of
// its own.
func TestStreamLogPrune(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	s := streamKeyed(t, dir)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (0, 'x')`)
	// With no slots, nothing needs the log.
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if got := logIndexes(t, s); len(got) != 0 || s.logBytes.Load() != 0 {
		t.Fatalf("log %v (%d bytes) with no slots", got, s.logBytes.Load())
	}
	// The newest row went, so the index stays in _pqlite_applied.
	if got, err := pqlite.AppliedIndex(ctx, s.DB()); err != nil || got != 2 {
		t.Fatalf("the database holds index %d, %v, after the log is empty; want 2", got, err)
	}
	for i := 1; i <= 3; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d, 'x')`, i))
	}
	if got := s.Status().AppliedIndex; got != 5 {
		t.Fatalf("applied index %d, want 5", got)
	}
	s.ackSlot("r1", 2)
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(logIndexes(t, s)); got != "[3 4 5]" {
		t.Fatalf("log after r1 acked 2: %s, want [3 4 5]", got)
	}
	s.ackSlot("r2", 4)
	s.ackSlot("r1", 1) // a slot does not move back
	if a, _ := s.slotAcked("r1"); a != 2 {
		t.Fatalf("r1 acked %d after a lower ack, want 2", a)
	}
	s.ackSlot("r1", 3)
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(logIndexes(t, s)); got != "[4 5]" {
		t.Fatalf("log after r1 acked 3 and r2 4: %s, want [4 5]", got)
	}
	if got := slotsOf(t, s); got != "r1=3 r2=4" {
		t.Fatalf("slots in the file: %q", got)
	}

	// Slots persist.
	c.Close(ctx)
	s.Close()
	s = streamKeyed(t, dir)
	if a, ok := s.slotAcked("r2"); !ok || a != 4 {
		t.Fatalf("r2 after a restart: %d, %v; want 4", a, ok)
	}
	if got := s.logBytes.Load(); got == 0 {
		t.Fatal("log bytes are 0 after a restart with rows in the log")
	}

	// The cap drops the oldest rows and the slot that needed them; a slot that is current stays.
	c.Close(ctx)
	s.Close()
	s = streamKeyed(t, dir, func(c *Config) { c.ReplicationMaxLog = 3000 })
	c = streamConnect(t, s)
	s.ackSlot("slow", s.Status().AppliedIndex)
	for i := 10; i < 16; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d, '%s')`, i, strings.Repeat("y", 1000)))
	}
	s.ackSlot("fast", s.Status().AppliedIndex)
	if got := s.logBytes.Load(); got <= 3000 {
		t.Fatalf("the log has %d bytes, want more than the cap", got)
	}
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	idxs := logIndexes(t, s)
	if len(idxs) == 0 || idxs[len(idxs)-1] != s.Status().AppliedIndex || s.logBytes.Load() > 3000 {
		t.Fatalf("log %v (%d bytes) after the cap", idxs, s.logBytes.Load())
	}
	if got := slotsOf(t, s); got != fmt.Sprintf("fast=%d", s.Status().AppliedIndex) {
		t.Fatalf("slots after the cap: %q, want only fast", got)
	}
	if _, ok := s.slotAcked("slow"); ok {
		t.Fatal("the slot slow is still in memory")
	}
	var n int64
	if err := s.DB().QueryRow(`SELECT coalesce(sum(length(change)), 0) FROM _pqlite_changes`).Scan(&n); err != nil || n != s.logBytes.Load() {
		t.Fatalf("log bytes in the file %d, %v; counted %d", n, err, s.logBytes.Load())
	}
}

// A file that has stream tables loses them when it opens without a cluster key, and the next open with one starts
// a new stream, so that replicas copy again. The test runs in a process of its own.
func TestStreamLogResetWhenOff(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	dir := t.TempDir()
	streamID := func(s *StreamNode) string {
		var id, role string
		if err := s.DB().QueryRow(`SELECT id, role FROM _pqlite_stream`).Scan(&id, &role); err != nil || len(id) != 32 || role != "primary" {
			t.Fatalf("_pqlite_stream: %q %q, %v", id, role, err)
		}
		return id
	}
	s := streamKeyed(t, dir)
	first := streamID(s)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)
	applied := s.Status().AppliedIndex
	c.Close(ctx)
	s.Close()

	s, err := Open(ctx, Config{DataDir: dir, Database: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN ('_pqlite_stream', '_pqlite_changes', '_pqlite_slots')`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("%d stream tables after an open without a key, %v", tables, err)
	}
	c = streamConnect(t, s)
	pgExec(t, c, `INSERT INTO t VALUES (2)`)
	c.Close(ctx)
	s.Close()

	s = streamKeyed(t, dir)
	if second := streamID(s); second == first {
		t.Fatalf("the stream id is %s again after the key was off", second)
	}
	if got := s.Status().AppliedIndex; got != applied {
		t.Fatalf("applied index %d, want %d: a write with the log off records none", got, applied)
	}
	if got := logIndexes(t, s); len(got) != 0 {
		t.Fatalf("the new stream starts with log rows %v", got)
	}
}

// Close records the newest index of the log in _pqlite_applied, the only place where earlier releases read it: their
// next commit would otherwise take an index that the log has. The test runs in a process of its own.
func TestStreamCloseRecordsIndex(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	dir := t.TempDir()
	s := streamKeyed(t, dir)
	s.ackSlot("r1", 0) // holds the log
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`, `INSERT INTO t VALUES (2)`)
	want := s.Status().AppliedIndex
	path := s.store.Path()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got uint64
	if err := db.QueryRow(`SELECT applied FROM _pqlite_applied`).Scan(&got); err != nil || got != want {
		t.Fatalf("_pqlite_applied = %d, %v, after Close; want %d", got, err, want)
	}
}

// A transaction whose change is over the size of a log row fails with an error that names the transaction and the
// limit, and the next one commits. The test runs in a process of its own.
func TestChangeOverRowLimit(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	s := streamS3(t, t.TempDir(), time.Hour, backup.DirObjects(t.TempDir()))
	c := streamConnect(t, s)
	ctx := context.Background()
	pgExec(t, c, `CREATE TABLE c (n int PRIMARY KEY, body bytea)`)
	insert := func(n int) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		for i := 0; i < n; i++ {
			body := make([]byte, 1<<20)
			rand.Read(body)
			if _, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO c VALUES (%d, '\x%x')`, i, body), pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("insert %d of %d: %v", i, n, err)
			}
		}
		return tx.Commit(ctx)
	}
	err := insert(9)
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "54000" || !strings.Contains(pe.Message, "transaction is too big") {
		t.Fatalf("COMMIT of 9 MiB: %v, want 54000 that names the transaction", err)
	}
	if err := insert(7); err != nil {
		t.Fatalf("COMMIT of 7 MiB after it: %v", err)
	}
	// An UPDATE takes the old and the new value: 5 MiB each.
	_, err = c.Exec(ctx, fmt.Sprintf(`UPDATE c SET body = '\x%x' WHERE n < 5`, make([]byte, 1<<20)), pgx.QueryExecModeSimpleProtocol)
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "54000" || !strings.Contains(pe.Message, "transaction is too big") {
		t.Fatalf("UPDATE of 5 MiB: %v, want 54000 that names the transaction", err)
	}
}
