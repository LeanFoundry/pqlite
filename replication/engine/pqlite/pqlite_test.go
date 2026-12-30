package pqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/server"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/replication/engine"
	"github.com/LeanFoundry/pqlite/replication/engine/enginetest"
)

func TestConformance(t *testing.T) {
	enginetest.Run(t, func(*testing.T) engine.Engine { return New(server.Config{}) })
}

// A Segments change applies its rows and then its schema statement. Applied
// again, its rows conflict: ApplyChange reports ErrChangeConflict and leaves
// nothing of it behind. Other kinds are refused.
func TestApplySegments(t *testing.T) {
	ctx := context.Background()
	st, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: t.TempDir(), Name: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const schema = `CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)`
	run := func(index uint64, fn func(a engine.Apply) error) error {
		t.Helper()
		a, err := st.Begin(ctx, index)
		if err != nil {
			t.Fatal(err)
		}
		if err := fn(a); err != nil {
			a.Rollback()
			return err
		}
		return a.Commit(index)
	}
	if err := run(1, func(a engine.Apply) error {
		for _, q := range []string{schema, `INSERT INTO t VALUES (1, 'a')`} {
			if _, err := a.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The changeset of UPDATE t SET v = 'b' WHERE id = 1, made on a plain
	// database with the same row.
	plain, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "plain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	c, err := plain.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, q := range []string{schema, `INSERT INTO t VALUES (1, 'a')`} {
		if _, err := c.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var s *raw.Session
	if err := c.Raw(func(dc any) error {
		r, err := raw.FromDriverConn(dc)
		if err != nil {
			return err
		}
		if s, err = r.NewSession("main", true); err != nil {
			return err
		}
		return s.Attach("")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, `UPDATE t SET v = 'b' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var cs []byte
	if err := c.Raw(func(any) (err error) {
		defer s.Delete()
		cs, err = s.Changeset()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	change := engine.Change{Kind: engine.Segments, Segs: []engine.Segment{{Changeset: cs, DDL: `CREATE TABLE u(x INTEGER)`}}}

	apply := func(index uint64, c engine.Change) error {
		return run(index, func(a engine.Apply) error { return st.ApplyChange(ctx, a, c) })
	}
	if err := apply(2, change); err != nil {
		t.Fatal(err)
	}
	if err := apply(3, change); !errors.Is(err, engine.ErrChangeConflict) {
		t.Fatalf("second apply: %v, want ErrChangeConflict", err)
	}
	var v string
	var tables int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT (SELECT v FROM t), (SELECT count(*) FROM sqlite_schema WHERE name = 'u')`).Scan(&v, &tables); err != nil || v != "b" || tables != 1 {
		t.Fatalf("v = %q, %d tables u, %v; want b and 1", v, tables, err)
	}
	if got := st.Applied(); got != 2 {
		t.Fatalf("Applied = %d, want 2", got)
	}
	if err := apply(4, engine.Change{Kind: engine.Changeset, Data: cs}); !errors.Is(err, engine.ErrUnsupported) {
		t.Fatalf("a Changeset change: %v, want ErrUnsupported", err)
	}
}

// Each Open, not only the first one that runs Init, gives the Go heap its
// share of pqlite.memory_limit.
func TestOpenSetsGoMemoryLimit(t *testing.T) {
	ctx := context.Background()
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(-1))
	dir := t.TempDir()
	for _, limit := range []string{"128MB", "64MB"} {
		debug.SetMemoryLimit(math.MaxInt64)
		st, err := New(server.Config{Settings: map[string]string{"pqlite.memory_limit": limit}}).Open(ctx, engine.OpenOptions{Dir: dir, Name: "pg"})
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		mb := map[string]int64{"128MB": 128, "64MB": 64}[limit]
		if want, _, _ := server.MemoryShares(mb << 20); debug.SetMemoryLimit(-1) != want {
			t.Fatalf("pqlite.memory_limit=%s: Go limit %d, want %d", limit, debug.SetMemoryLimit(-1), want)
		}
	}
}

// The writer commits with synchronous FULL unless the node relaxes it.
func TestRelaxedSyncSetsWriterPragma(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		relaxed bool
		want    int64 // PRAGMA synchronous: 1 NORMAL, 2 FULL
	}{{false, 2}, {true, 1}} {
		st, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: t.TempDir(), Name: "pg", RelaxedSync: c.relaxed})
		if err != nil {
			t.Fatal(err)
		}
		w, err := st.(*Store).srv.BeginWrite(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := w.Query(ctx, "PRAGMA synchronous")
		if err != nil {
			t.Fatal(err)
		}
		v := make([]driver.Value, 1)
		if err := rows.Next(v); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		w.Rollback()
		st.Close()
		if v[0] != c.want {
			t.Fatalf("relaxed=%v: synchronous = %v, want %d", c.relaxed, v[0], c.want)
		}
	}
}

// Close ends the sessions of the server before it closes the database: a
// statement that runs fails, and none runs on after Close returns.
func TestCloseEndsSessions(t *testing.T) {
	ctx := context.Background()
	st, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: t.TempDir(), Name: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go st.(*Store).Server().Serve(ln)
	c, err := pgconn.Connect(ctx, "host=127.0.0.1 user=postgres dbname=postgres sslmode=disable port="+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	res := make(chan error, 1)
	go func() { res <- c.Exec(ctx, `SELECT pg_sleep(30)`).Close() }()
	time.Sleep(300 * time.Millisecond)
	st.Close()
	select {
	case err := <-res:
		if err == nil {
			t.Fatal("the statement that ran during Close succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a statement still runs 5 s after Close returned")
	}
}

// A coordinated backup stages a copy while writes wait, finalizes it after,
// and verifies it read-only: the copy lists the table with its rows, and a
// copy with damaged pages fails verification.
func TestStageFinalizeVerifyCopy(t *testing.T) {
	ctx := context.Background()
	st, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: t.TempDir(), Name: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a, err := st.Begin(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)`, `INSERT INTO t VALUES (1, 'a'), (2, 'b')`} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Commit(1); err != nil {
		t.Fatal(err)
	}
	stager, ok := st.(engine.CopyStager)
	if !ok || !engine.CanVerify(st) {
		t.Fatalf("pqlite store: CopyStager %v, CanVerify %v; want both", ok, engine.CanVerify(st))
	}
	dir := t.TempDir()
	files, err := stager.StageCopy(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if files, err = stager.FinalizeCopy(ctx, dir, files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name != server.DBFile || files[0].SHA256 == "" {
		t.Fatalf("finalized files %+v", files)
	}
	v, err := engine.VerifyCopied(ctx, st, dir, files)
	if err != nil {
		t.Fatal(err)
	}
	var rows int64 = -1
	for _, tv := range v.Tables {
		if tv.Name == "t" {
			rows = tv.Rows
		}
	}
	if rows != 2 {
		t.Fatalf("verification %+v: table t has %d rows, want 2", v, rows)
	}

	p := filepath.Join(dir, server.DBFile)
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	st2, _ := f.Stat()
	junk := make([]byte, st2.Size()-4096)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := f.WriteAt(junk, 4096); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := engine.VerifyCopied(ctx, st, dir, files); err == nil {
		t.Fatal("a damaged copy passed verification")
	}
}

// SQLite's own connections do not have the function of an index on lower(v): a
// copy for a replica and a staged one for a backup hold the index all the same.
func TestCopyIndexOnExpression(t *testing.T) {
	ctx := context.Background()
	st, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: t.TempDir(), Name: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := serve(t, st)
	if err := c.Exec(ctx, `CREATE TABLE t(v text); CREATE INDEX i ON t(lower(v)); INSERT INTO t VALUES ('Kept')`).Close(); err != nil {
		t.Fatal(err)
	}
	for name, copyTo := range map[string]func(context.Context, string) ([]engine.File, error){
		"Copy": st.Copy, "StageCopy": st.(engine.CopyStager).StageCopy,
	} {
		dir := t.TempDir()
		if _, err := copyTo(ctx, dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cp, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: dir, Name: "pg"})
		if err != nil {
			t.Fatalf("%s: open the copy: %v", name, err)
		}
		defer cp.Close()
		r := serve(t, cp).ExecParams(ctx, `SELECT v FROM t WHERE lower(v) = 'kept' AND to_regclass('i') IS NOT NULL`, nil, nil, nil, nil).Read()
		if r.Err != nil || len(r.Rows) != 1 || string(r.Rows[0][0]) != "Kept" {
			t.Fatalf("%s: the copy gives %q, %v, want one row Kept", name, r.Rows, r.Err)
		}
	}
}

// serve listens for clients of st and connects one.
func serve(t *testing.T, st engine.Store) *pgconn.PgConn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go st.(*Store).Server().Serve(ln)
	c, err := pgconn.Connect(context.Background(), "host=127.0.0.1 user=postgres dbname=postgres sslmode=disable port="+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	return c
}

// A database whose last writer was a Raft node has its index in _pqlite_meta
// alone; a store opened on it, as a StreamNode's, goes on from there.
func TestAppliedFromMeta(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() engine.Store {
		t.Helper()
		st, err := New(server.Config{}).Open(ctx, engine.OpenOptions{Dir: dir, Name: "pg"})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	a, err := st.Begin(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE _pqlite_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID`,
		`INSERT INTO _pqlite_meta VALUES ('applied_index', '77')`,
	} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Commit(0); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st = open()
	defer st.Close()
	if got := st.Applied(); got != 77 {
		t.Fatalf("Applied = %d, want 77", got)
	}
}
