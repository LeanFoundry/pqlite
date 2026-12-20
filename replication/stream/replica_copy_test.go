package stream

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a log destination that a test reads while nodes write to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// streamLogger is a logger that writes to a buffer.
func streamLogger() (*slog.Logger, *syncBuffer) {
	buf := &syncBuffer{}
	return slog.New(slog.NewTextHandler(buf, nil)), buf
}

// userTable is the name that the file gives the table t of a test: the user table with the highest OID.
func userTable(t *testing.T, s *StreamNode) string {
	t.Helper()
	var name string
	if err := s.DB().QueryRow(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name GLOB 't[0-9]*' ORDER BY CAST(substr(name, 2) AS INTEGER) DESC LIMIT 1`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// A replica copies the database again when the log no longer holds what it needs (it was stopped while the primary
// wrote past the cap: pruned) and when the primary starts a new stream (the log was off in between: stream_changed).
// The test runs in a process of its own.
func TestStreamReplicaRecopy(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	paddr := freePort(t)
	pdir := t.TempDir()
	lg, logs := streamLogger()
	primary := func(mutate ...func(*Config)) *StreamNode {
		return streamKeyed(t, pdir, append([]func(*Config){func(c *Config) { c.Listen, c.ReplicationMaxLog, c.Logger = paddr, 64<<10, lg }}, mutate...)...)
	}
	p := primary()
	pc := streamConnect(t, p)
	pgExec(t, pc, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (0, 'zero')`)
	rdir := t.TempDir()
	open := func() *StreamNode { return streamKeyed(t, rdir, func(c *Config) { c.Primary = paddr }) }
	r := open()
	until(t, 30*time.Second, "the replica copies the database", caughtUp(p, r))
	replica := r.NodeID()
	r.Close()

	// The primary writes about 240 KB with a replica that is away: the cap cuts its slot off.
	for i := 1; i <= 60; i++ {
		pgExec(t, pc, fmt.Sprintf(`INSERT INTO t VALUES (%d, '%s')`, i, strings.Repeat("x", 4000)))
	}
	until(t, 15*time.Second, "the cap drops the slot of the replica that is away", func() bool { _, ok := p.slotAcked(replica); return !ok })
	r = open()
	until(t, 30*time.Second, "the replica copies the database again", caughtUp(p, r))
	if got := r.Status().Replica.BaseCopies; got != 1 {
		t.Fatalf("the restarted replica copied %d times, want 1", got)
	}
	if !strings.Contains(logs.String(), "reason=pruned") {
		t.Fatalf("the primary did not log a copy for reason pruned:\n%s", logs.String())
	}
	rc := streamConnect(t, r)
	q := `SELECT id, length(v) FROM t ORDER BY id`
	if got, want := pgRows(t, rc, q), pgRows(t, pc, q); got != want || !strings.Contains(got, "60 4000") {
		t.Fatalf("rows on the replica after the copy: %q\non the primary: %q", got, want)
	}

	// The log goes off and on: a new stream.
	rc.Close(ctx)
	pc.Close(ctx)
	p.Close()
	off := primary(func(c *Config) { c.ClusterKeys = nil })
	pc = streamConnect(t, off)
	pgExec(t, pc, `INSERT INTO t VALUES (100, 'while the log is off')`)
	pc.Close(ctx)
	off.Close()
	p = primary()
	pc = streamConnect(t, p)
	pgExec(t, pc, `INSERT INTO t VALUES (101, 'in the new stream')`)
	until(t, 40*time.Second, "the replica copies the new stream", func() bool {
		return r.Status().Replica.BaseCopies == 2 && caughtUp(p, r)()
	})
	if !strings.Contains(logs.String(), "reason=stream_changed") {
		t.Fatalf("the primary did not log a copy for reason stream_changed:\n%s", logs.String())
	}
	rc = streamConnect(t, r)
	q = `SELECT id FROM t WHERE id >= 100 ORDER BY id`
	if got := pgRows(t, rc, q); got != "100\n101" {
		t.Fatalf("rows on the replica after the new stream: %q", got)
	}
}

// A directory that holds a primary's database is not a replica's: the node refuses it, naming the stream and the
// index and the two ways out; the same directory opens as a primary.
func TestStreamReplicaRefusesPrimaryData(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	dir := t.TempDir()
	p := streamKeyed(t, dir)
	pgExec(t, streamConnect(t, p), `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)
	id, index := p.ident.Load().id, p.Status().AppliedIndex
	p.Close()

	_, err := Open(context.Background(), Config{DataDir: dir, Database: "pg",
		ClusterKeys: [][]byte{make([]byte, 32)}, Listen: freePort(t), Primary: freePort(t)})
	if err == nil {
		t.Fatal("a replica opened a primary's directory")
	}
	for _, want := range []string{dir, "holds a primary's database", "stream " + id, fmt.Sprintf("index %d", index), "pqlite.db", "start it without a primary address"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q lacks %q", err, want)
		}
	}
	p = streamKeyed(t, dir)
	if p.Status().State != "primary" || p.Status().AppliedIndex != index {
		t.Fatalf("the directory did not open as a primary after the refusal: %+v", p.Status())
	}
}

// A replica refuses a database with tables of its own and no change log, such as a one-node server's that never
// had a cluster key, instead of replacing it with the primary's copy. The test runs in a process of its own.
func TestStreamReplicaRefusesPlainData(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	dir := t.TempDir()
	cfg := Config{DataDir: dir, Database: "pg"}
	p, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	pgExec(t, streamConnect(t, p), `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)
	p.Close()

	cfg.ClusterKeys, cfg.Listen, cfg.Primary = [][]byte{make([]byte, 32)}, freePort(t), freePort(t)
	if _, err := Open(context.Background(), cfg); err == nil {
		t.Fatal("a replica opened a database with tables and no change log")
	} else {
		for _, want := range []string{dir, "tables of its own", "pqlite.db", "start it without a primary address"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q lacks %q", err, want)
			}
		}
	}
	cfg.ClusterKeys, cfg.Listen, cfg.Primary = nil, "", ""
	p, err = Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var n int
	if err := streamConnect(t, p).QueryRow(context.Background(), `SELECT count(*) FROM t`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the row after the refusal: %d, %v", n, err)
	}
}

// A replica with the first-copy marker accepts a database with tables of its own and no change log, which the first
// copy replaces; the marker is gone after the copy, and a restart with the marker left behind by a stop between the
// copy and its removal removes it. The test runs in a process of its own.
func TestStreamReplicaFirstCopyMarker(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	paddr := freePort(t)
	p := streamKeyed(t, t.TempDir(), func(c *Config) { c.Listen = paddr })
	pgExec(t, streamConnect(t, p), `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'primary')`)

	dir := t.TempDir()
	old, err := Open(context.Background(), Config{DataDir: dir, Database: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	pgExec(t, streamConnect(t, old), `CREATE TABLE old_only (id int PRIMARY KEY)`, `INSERT INTO old_only VALUES (1)`)
	old.Close()
	marker := filepath.Join(dir, firstCopyFile)
	if err := MarkFirstCopyPending(dir); err != nil {
		t.Fatal(err)
	}

	r := streamKeyed(t, dir, func(c *Config) { c.Primary = paddr })
	until(t, 30*time.Second, "the replica copies the database", caughtUp(p, r))
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the marker is still there after the first copy: %v", err)
	}
	if got, want := pgRows(t, streamConnect(t, r), `SELECT id, v FROM t ORDER BY id`), "1 primary"; got != want {
		t.Fatalf("rows on the replica after the copy: %q, want %q", got, want)
	}
	r.Close()

	if err := MarkFirstCopyPending(dir); err != nil {
		t.Fatal(err)
	}
	r2 := streamKeyed(t, dir, func(c *Config) { c.Primary = paddr })
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the marker is still there after the open of a copied database: %v", err)
	}
	r2.Close()
}

// A change that does not apply to the replica's rows makes it copy the database again: a row that only the replica
// has, with the key that the primary then inserts. The test runs in a process of its own.
func TestStreamReplicaConflictRecopies(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	paddr := freePort(t)
	p := streamKeyed(t, t.TempDir(), func(c *Config) { c.Listen = paddr })
	pc := streamConnect(t, p)
	pgExec(t, pc, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'one')`)
	r := streamKeyed(t, t.TempDir(), func(c *Config) { c.Primary = paddr })
	until(t, 30*time.Second, "the replica copies the database", caughtUp(p, r))

	w, err := r.store.Server().BeginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(ctx, fmt.Sprintf(`INSERT INTO "%s" (c1, c2) VALUES (5, 'stray')`, userTable(t, r))); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	pgExec(t, pc, `INSERT INTO t VALUES (5, 'real')`)
	until(t, 30*time.Second, "the replica copies the database again", func() bool {
		return r.Status().Replica.BaseCopies == 2 && caughtUp(p, r)()
	})
	rc := streamConnect(t, r)
	if got, want := pgRows(t, rc, `SELECT id, v FROM t ORDER BY id`), "1 one\n5 real"; got != want {
		t.Fatalf("rows on the replica after the copy: %q, want %q", got, want)
	}
}
