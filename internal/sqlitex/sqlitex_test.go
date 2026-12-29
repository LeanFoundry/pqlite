package sqlitex

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// testTmp is SQLITE_TMPDIR for the whole test process.
var testTmp string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sqlitex-tmp-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	testTmp = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fixture is one open database with the test functions behind pgi and pgv.
type fixture struct {
	db *DB

	sortCalls atomic.Int64
	sortLast  int64
	onLast    func() // called by pgi(4, x) on call number sortLast
}

// Test function OIDs behind pgi and pgv.
const (
	fnSum      = 1 // sum of the integer arguments
	fnFail     = 2 // returns a pgerr.Error
	fnSleep    = 3 // sleeps 200 us, returns its argument
	fnSortKey  = 4 // identity; counts calls and runs onLast on call sortLast
	fnNested   = 5 // runs SELECT count(*) FROM t on the calling connection
	fnWhoAmI   = 6 // 'writer' or 'reader'
	fnPoll     = 7 // loops until the connection is cancelled
	fnPlainErr = 8 // returns a plain Go error
	fnBump     = 9 // runs UPDATE s SET v = v + 1 RETURNING v on the calling connection
)

func (f *fixture) call(c *Conn, oid int64, args []driver.Value) (driver.Value, error) {
	switch oid {
	case fnSum:
		var s int64
		for _, a := range args {
			s += a.(int64)
		}
		return s, nil
	case fnFail:
		return nil, pgerr.New(pgerr.DivisionByZero, "division by zero")
	case fnSleep:
		time.Sleep(200 * time.Microsecond)
		return args[0], nil
	case fnSortKey:
		if f.sortCalls.Add(1) == f.sortLast && f.onLast != nil {
			f.onLast()
		}
		return args[0], nil
	case fnNested:
		rows, err := c.Query(context.Background(), "SELECT count(*) FROM t")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			return nil, err
		}
		return dest[0], nil
	case fnBump:
		rows, err := c.Query(context.Background(), "UPDATE s SET v = v + 1 RETURNING v")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			return nil, err
		}
		return dest[0], nil
	case fnWhoAmI:
		if c == f.db.Writer() {
			return "writer", nil
		}
		return "reader", nil
	case fnPoll:
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if err := c.CancelErr(); err != nil {
				return nil, err
			}
			time.Sleep(time.Millisecond)
		}
		return int64(1), nil
	case fnPlainErr:
		return nil, errors.New("plain go error")
	}
	return nil, fmt.Errorf("unknown test function %d", oid)
}

// gsFunc is a table function: gs(start, stop) yields the integers start..stop.
var gsFunc = TableFunc{
	Columns: []string{"value INTEGER"},
	NArgs:   2,
	Open: func(c *Conn, args []driver.Value) (RowSource, error) {
		start, ok1 := args[0].(int64)
		stop, ok2 := args[1].(int64)
		if !ok1 || !ok2 {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "gs needs integers")
		}
		if stop-start > 1000000 {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "gs range too large")
		}
		next := start
		return rowFunc(func() ([]driver.Value, error) {
			if next > stop {
				return nil, io.EOF
			}
			next++
			return []driver.Value{next - 1}, nil
		}), nil
	},
}

type rowFunc func() ([]driver.Value, error)

func (f rowFunc) Next() ([]driver.Value, error) { return f() }

// open opens a database under t.TempDir() with the test functions.
func open(t *testing.T, mod ...func(*Options)) *fixture {
	t.Helper()
	f := &fixture{}
	opts := Options{
		Path:       filepath.Join(t.TempDir(), "test.db"),
		TmpDir:     testTmp,
		Call:       f.call,
		TableFuncs: map[string]TableFunc{"gs": gsFunc},
	}
	for _, m := range mod {
		m(&opts)
	}
	db, err := Open(opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f.db = db
	t.Cleanup(func() { db.Close() })
	return f
}

func exec(t *testing.T, c *Conn, sql string, args ...driver.Value) int64 {
	t.Helper()
	n, err := c.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// queryAll returns every row of sql as text.
func queryAll(c *Conn, sql string, args ...driver.Value) ([]string, error) {
	rows, err := c.Query(context.Background(), sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	dest := make([]driver.Value, len(rows.Columns()))
	for {
		if err := rows.Next(dest); err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, err
		}
		parts := make([]string, len(dest))
		for i, d := range dest {
			parts[i] = fmt.Sprint(d)
		}
		out = append(out, strings.Join(parts, "|"))
	}
}

func scalar(t *testing.T, c *Conn, sql string, args ...driver.Value) string {
	t.Helper()
	rows, err := queryAll(c, sql, args...)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%s: rows=%v err=%v", sql, rows, err)
	}
	return rows[0]
}

func TestOpenClosePersists(t *testing.T) {
	f := open(t)
	exec(t, f.db.Writer(), "CREATE TABLE t(a INTEGER)")
	exec(t, f.db.Writer(), "INSERT INTO t VALUES (1),(2)")
	path := f.db.opts.Path
	if err := f.db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path + "-wal"); err == nil {
		t.Errorf("WAL file left after Close")
	}
	db, err := Open(Options{Path: path, TmpDir: testTmp})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	if got := scalar(t, db.Writer(), "SELECT count(*) FROM t"); got != "2" {
		t.Errorf("count after reopen = %s", got)
	}
}

func TestReaderSlots(t *testing.T) {
	f := open(t, func(o *Options) { o.PoolSize = 2 })
	exec(t, f.db.Writer(), "CREATE TABLE t(a INTEGER)")
	exec(t, f.db.Writer(), "INSERT INTO t VALUES (7)")

	r1, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	r2, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	if r1 == r2 || r1 == f.db.Writer() || r2 == f.db.Writer() {
		t.Fatalf("readers and writer must be distinct connections")
	}
	if _, err := f.db.OpenReader(); err == nil {
		t.Fatalf("third reader opened with PoolSize 2")
	}
	if got := scalar(t, r1, "SELECT a FROM t"); got != "7" {
		t.Errorf("reader sees %s", got)
	}
	// Closing frees the slot; Close twice is harmless.
	if err := r1.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r1.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	r3, err := f.db.OpenReader()
	if err != nil {
		t.Fatalf("reader after Close: %v", err)
	}
	if got := scalar(t, r3, "SELECT pgi(6)"); got != "reader" {
		t.Errorf("callback in a reused slot saw %s", got)
	}
	// DB.Close closes the readers that are still open; their own Close is then a no-op.
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r2.Close(); err != nil {
		t.Fatalf("Close after DB.Close: %v", err)
	}
	if _, err := f.db.OpenReader(); err == nil {
		t.Errorf("OpenReader after DB.Close succeeded")
	}
}

func TestDefaultPoolSize(t *testing.T) {
	f := open(t)
	for i := 0; i < 4; i++ {
		if _, err := f.db.OpenReader(); err != nil {
			t.Fatalf("reader %d: %v", i, err)
		}
	}
	if _, err := f.db.OpenReader(); err == nil {
		t.Fatalf("fifth reader opened with the default PoolSize")
	}
}

func TestPragmas(t *testing.T) {
	f := open(t)
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ pragma, val string }{
		{"journal_mode", "wal"},
		{"synchronous", "2"}, // FULL
		{"busy_timeout", "0"},
		{"cache_size", "-2048"},
		{"temp_store", "1"}, // FILE
		{"wal_autocheckpoint", "1000"},
		{"journal_size_limit", "67108864"},
		{"hard_heap_limit", fmt.Sprint(48 << 20)},
		{"soft_heap_limit", fmt.Sprint(40 << 20)},
	}
	for name, c := range map[string]*Conn{"writer": f.db.Writer(), "reader": r} {
		for _, w := range want {
			if got := scalar(t, c, "PRAGMA "+w.pragma); got != w.val {
				t.Errorf("%s: PRAGMA %s = %s, want %s", name, w.pragma, got, w.val)
			}
		}
	}
}

// RelaxedSync lowers the writer to synchronous NORMAL, also after a reopen; readers keep FULL.
func TestRelaxedSync(t *testing.T) {
	f := open(t, func(o *Options) { o.RelaxedSync = true })
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	w := f.db.Writer()
	if got := scalar(t, w, "PRAGMA synchronous"); got != "1" {
		t.Errorf("writer: synchronous = %s, want 1 (NORMAL)", got)
	}
	if got := scalar(t, r, "PRAGMA synchronous"); got != "2" {
		t.Errorf("reader: synchronous = %s, want 2 (FULL)", got)
	}
	if err := w.Reopen(); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, f.db.Writer(), "PRAGMA synchronous"); got != "1" {
		t.Errorf("writer after Reopen: synchronous = %s, want 1 (NORMAL)", got)
	}
}

func TestTempFilesUseTmpDir(t *testing.T) {
	f := open(t)
	c := f.db.Writer()
	exec(t, c, "CREATE TABLE s(v TEXT)")
	// 200,000 rows of about 100 bytes exceed the 2 MB cache, so the sorter spills.
	exec(t, c, "WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM r WHERE i<200000) INSERT INTO s SELECT hex(randomblob(50)) FROM r")
	rows, err := c.Query(context.Background(), "SELECT v FROM s ORDER BY v")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	ents, _ := os.ReadDir("/proc/self/fd")
	for _, e := range ents {
		if l, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && strings.HasPrefix(l, testTmp) {
			found = true
		}
	}
	if !found {
		t.Errorf("no open file under SQLITE_TMPDIR %s during a spilled sort", testTmp)
	}
	if got := os.Getenv("SQLITE_TMPDIR"); got != testTmp {
		t.Errorf("SQLITE_TMPDIR = %q", got)
	}
}

func TestStatementCache(t *testing.T) {
	f := open(t)
	c := f.db.Writer()
	exec(t, c, "CREATE TABLE t(a INTEGER)")
	for i := 0; i < 40; i++ {
		exec(t, c, fmt.Sprintf("INSERT INTO t VALUES (%d)", i))
	}
	if n := len(c.stmts); n != StmtCacheSize || StmtCacheSize != 32 {
		t.Fatalf("cache holds %d statements, want 32", n)
	}
	// The same text is reused, not prepared again.
	before := c.stmts["INSERT INTO t VALUES (39)"]
	exec(t, c, "INSERT INTO t VALUES (39)")
	if c.stmts["INSERT INTO t VALUES (39)"] != before {
		t.Errorf("cached statement was replaced")
	}
	// The same text while its statement is mid-iteration (a callback re-entering SQL).
	rows, err := c.Query(context.Background(), "SELECT a FROM t ORDER BY a")
	if err != nil {
		t.Fatal(err)
	}
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil || dest[0] != int64(0) {
		t.Fatalf("outer first row %v %v", dest, err)
	}
	inner, err := queryAll(c, "SELECT a FROM t ORDER BY a LIMIT 2")
	if err != nil || len(inner) != 2 {
		t.Fatalf("inner %v %v", inner, err)
	}
	outer2, err := queryAll(c, "SELECT a FROM t ORDER BY a")
	if err != nil || len(outer2) != 41 {
		t.Fatalf("second outer-text query: %d rows, %v", len(outer2), err)
	}
	if err := rows.Next(dest); err != nil || dest[0] != int64(1) {
		t.Fatalf("outer second row %v %v", dest, err)
	}
	rows.Close()
	if n := len(c.stmts); n > StmtCacheSize {
		t.Errorf("cache grew to %d", n)
	}
}

// Statements that hold large literals do not fill SQLite's heap from the cache: it keeps no more than StmtCacheBytes of
// SQL, and still keeps the short statements next to a large one.
func TestStatementCacheBytes(t *testing.T) {
	c := open(t).db.Writer()
	exec(t, c, "CREATE TABLE t(a INTEGER, b BLOB)")
	exec(t, c, "INSERT INTO t VALUES (0, NULL)")
	literal := strings.Repeat("ab", 1<<20)
	for i := 1; i <= 40; i++ {
		exec(t, c, fmt.Sprintf("INSERT INTO t VALUES (%d, x'%s')", i, literal))
	}
	if c.stmts["INSERT INTO t VALUES (0, NULL)"] == nil {
		t.Error("the large statements drove a short one out of the cache")
	}
	quarter := strings.Repeat("ab", StmtCacheBytes/8)
	for i := 41; i <= 50; i++ {
		exec(t, c, fmt.Sprintf("INSERT INTO t VALUES (%d, x'%s')", i, quarter))
	}
	for i := 51; i <= 90; i++ { // the text is short, the argument is not
		exec(t, c, fmt.Sprintf("INSERT INTO t VALUES (%d, ?)", i), make([]byte, 1<<20))
	}
	n := 0
	for sql := range c.stmts {
		n += len(sql)
	}
	if n > StmtCacheBytes || n != c.stmtBytes || len(c.stmts) < 3 {
		t.Errorf("the cache holds %d statements of %d bytes, counted as %d; want 3 or more within %d", len(c.stmts), n, c.stmtBytes, StmtCacheBytes)
	}
}

func TestCallbacksReachOwnConnection(t *testing.T) {
	f := open(t)
	r, _ := f.db.OpenReader()
	if got := scalar(t, f.db.Writer(), "SELECT pgv(6)"); got != "writer" {
		t.Errorf("writer callback saw %s", got)
	}
	if got := scalar(t, r, "SELECT pgi(6)"); got != "reader" {
		t.Errorf("reader callback saw %s", got)
	}
	if got := scalar(t, r, "SELECT pgi(1, 2, 3, 4)"); got != "9" {
		t.Errorf("pgi(1, 2, 3, 4) = %s, want 9", got)
	}
	// A callback sees its own connection's uncommitted writes (S2).
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(a INTEGER)")
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "INSERT INTO t VALUES (1),(2),(3)")
	if got := scalar(t, w, "SELECT pgv(5)"); got != "3" {
		t.Errorf("nested count in transaction = %s, want 3", got)
	}
	exec(t, w, "ROLLBACK")
}

// TestNestedQueryInCallback is U2 of WP2.7 Part G: a scalar function called by a statement on the
// writer runs an UPDATE ... RETURNING on the same connection, as nextval does. Each row of the outer
// statement sees the value the one before wrote, the write is part of the surrounding transaction, and
// it is gone after ROLLBACK.
func TestNestedQueryInCallback(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE s(v INTEGER)")
	exec(t, w, "INSERT INTO s VALUES (0)")
	exec(t, w, "BEGIN IMMEDIATE")
	rows, err := queryAll(w, "SELECT pgv(9) FROM gs(1, 5)")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rows, ","); got != "1,2,3,4,5" {
		t.Errorf("nested UPDATE ... RETURNING gave %s, want 1,2,3,4,5", got)
	}
	// The outer statement scans the table the callback writes, as SELECT nextval('s') FROM s would.
	if _, err := queryAll(w, "SELECT pgv(9) FROM s"); err != nil {
		t.Errorf("scan of the written table: %v", err)
	}
	if got := scalar(t, w, "SELECT v FROM s"); got != "6" {
		t.Errorf("v after the scan = %s, want 6", got)
	}
	exec(t, w, "ROLLBACK")
	if got := scalar(t, w, "SELECT v FROM s"); got != "0" {
		t.Errorf("v after ROLLBACK = %s, want 0", got)
	}
	// Outside a transaction the nested write commits with the statement.
	if _, err := queryAll(w, "SELECT pgv(9) FROM gs(1, 3)"); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, w, "SELECT v FROM s"); got != "3" {
		t.Errorf("v after autocommit statement = %s, want 3", got)
	}
}

func TestPgiIsDeterministicPgvIsNot(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(a INTEGER, b INTEGER GENERATED ALWAYS AS (pgi(1, a, 1)) VIRTUAL)")
	exec(t, w, "CREATE INDEX t_i ON t(pgi(1, a, 1))")
	if _, err := w.Exec(context.Background(), "CREATE INDEX t_v ON t(pgv(1, a, 1))"); err == nil {
		t.Errorf("index on pgv() was accepted")
	}
}

func TestTableFunction(t *testing.T) {
	f := open(t)
	r, _ := f.db.OpenReader()
	for name, c := range map[string]*Conn{"writer": f.db.Writer(), "reader": r} {
		if got := scalar(t, c, "SELECT sum(value) FROM gs(1, 100)"); got != "5050" {
			t.Errorf("%s: sum = %s", name, got)
		}
	}
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(n INTEGER)")
	exec(t, w, "INSERT INTO t VALUES (2),(3)")
	got, err := queryAll(w, "SELECT t.n, g.value FROM t, gs(1, t.n) g ORDER BY 1, 2")
	if err != nil || strings.Join(got, ",") != "2|1,2|2,3|1,3|2,3|3" {
		t.Errorf("correlated gs: %v %v", got, err)
	}
	_, err = queryAll(w, "SELECT value FROM gs(1, 100000000)")
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.ProgramLimitExceeded {
		t.Errorf("Open error: %v, want 54000", err)
	}
}

func TestTableFunctionWrongArgCount(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	_, err := queryAll(w, "SELECT value FROM gs(1)")
	pe := wantErr(t, err, pgerr.InternalError)
	if !strings.Contains(pe.Message, "gs") {
		t.Errorf("message %q does not name the function", pe.Message)
	}
	if got := scalar(t, w, "SELECT sum(value) FROM gs(1, 3)"); got != "6" {
		t.Errorf("connection unusable after the error: %s", got)
	}
}

// nestedSource is a RowSource that holds a nested Rows on the same connection.
type nestedSource struct {
	r      *Rows
	dest   []driver.Value
	closes *int
}

func (s *nestedSource) Next() ([]driver.Value, error) {
	if err := s.r.Next(s.dest); err != nil {
		return nil, err
	}
	return []driver.Value{s.dest[0]}, nil
}

func (s *nestedSource) Close() error {
	*s.closes++
	return s.r.Close()
}

func TestRowSourceClosed(t *testing.T) {
	var opens, closes int
	src := TableFunc{Columns: []string{"v INTEGER"}, NArgs: 1,
		Open: func(c *Conn, _ []driver.Value) (RowSource, error) {
			r, err := c.Query(context.Background(), "SELECT x FROM t")
			if err != nil {
				return nil, err
			}
			opens++
			return &nestedSource{r: r, dest: make([]driver.Value, 1), closes: &closes}, nil
		}}
	f := open(t, func(o *Options) { o.TableFuncs = map[string]TableFunc{"src": src} })
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(x INTEGER)")
	exec(t, w, "INSERT INTO t VALUES (1),(2),(3)")

	// The statement stops early: the cursor's Close must close the source.
	if got, err := queryAll(w, "SELECT v FROM src(0) LIMIT 1"); err != nil || len(got) != 1 {
		t.Fatalf("limit 1: %v %v", got, err)
	}
	if w.active != 0 {
		t.Fatalf("nesting counter = %d after the statement, want 0", w.active)
	}
	if opens != closes {
		t.Errorf("after LIMIT: %d sources opened, %d closed", opens, closes)
	}
	// SQLite reuses the cursor for each outer row: Filter closes the previous source.
	opens, closes = 0, 0
	if got := scalar(t, w, "SELECT count(*) FROM t, src(t.x)"); got != "9" {
		t.Fatalf("correlated count = %s", got)
	}
	if opens != 3 || closes != 3 || w.active != 0 {
		t.Errorf("correlated: opened %d, closed %d, active %d; want 3, 3, 0", opens, closes, w.active)
	}
	// The next statement's cancel works.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := queryAll2(ctx, w, "SELECT pgv(7)")
	wantErr(t, err, pgerr.QueryCanceled)
}

func heapAlloc() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func TestReaderCycleDoesNotLeak(t *testing.T) {
	f := open(t)
	cycle := func(n int) {
		for i := 0; i < n; i++ {
			c, err := f.db.OpenReader()
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	cycle(200) // warm up
	before := heapAlloc()
	cycle(2000)
	growth := int64(heapAlloc()) - int64(before)
	t.Logf("Go heap growth over 2000 reader open/close cycles: %d bytes", growth)
	if growth > 64<<10 {
		t.Errorf("Go heap grew %d bytes over 2000 reader open/close cycles, limit 64 KiB", growth)
	}
}

func TestRollbackHookTracksRollbacks(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE ins(k INTEGER)")
	big := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<1000000000) "

	before := w.Rollbacks()
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "INSERT INTO ins VALUES (-1),(-2),(-3)")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := w.Exec(ctx, big+"INSERT INTO ins SELECT x FROM c")
	if err == nil {
		t.Fatal("interrupted write succeeded")
	}
	if w.Rollbacks() != before+1 {
		t.Errorf("Rollbacks went %d -> %d, want +1 after an interrupted write", before, w.Rollbacks())
	}
	// SQLite rolled back the whole transaction: autocommit again, earlier rows gone.
	if got := scalar(t, w, "SELECT count(*) FROM ins"); got != "0" {
		t.Errorf("rows after interrupted write = %s, want 0", got)
	}
	exec(t, w, "BEGIN IMMEDIATE") // fails if the transaction were still open
	exec(t, w, "INSERT INTO ins VALUES (1)")

	// An interrupted read leaves the transaction open and fires no hook.
	before = w.Rollbacks()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if _, err := queryAll2(ctx2, w, big+"SELECT count(*) FROM c"); err == nil {
		t.Fatal("interrupted read succeeded")
	}
	if w.Rollbacks() != before {
		t.Errorf("interrupted read changed Rollbacks")
	}
	exec(t, w, "COMMIT")
	if got := scalar(t, w, "SELECT count(*) FROM ins"); got != "1" {
		t.Errorf("committed rows = %s, want 1", got)
	}
}

// DeferredFKs sees the violations of a deferred foreign key until they are fixed, and the violations that
// defer_foreign_keys put off until it is turned off.
func TestDeferredFKs(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "PRAGMA foreign_keys=ON")
	exec(t, w, "CREATE TABLE dfp(id INTEGER PRIMARY KEY)")
	exec(t, w, "CREATE TABLE dfc(p INTEGER REFERENCES dfp(id) DEFERRABLE INITIALLY DEFERRED)")
	exec(t, w, "CREATE TABLE dfi(p INTEGER REFERENCES dfp(id))")
	if w.DeferredFKs() {
		t.Error("DeferredFKs outside a transaction")
	}
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "INSERT INTO dfc VALUES (1)")
	if !w.DeferredFKs() {
		t.Error("no DeferredFKs after a deferred violation")
	}
	exec(t, w, "INSERT INTO dfp VALUES (1)")
	if w.DeferredFKs() {
		t.Error("DeferredFKs after the violation was fixed")
	}
	exec(t, w, "PRAGMA defer_foreign_keys=ON")
	exec(t, w, "INSERT INTO dfi VALUES (2)")
	if !w.DeferredFKs() {
		t.Error("no DeferredFKs after an immediate violation that the pragma put off")
	}
	exec(t, w, "PRAGMA defer_foreign_keys=OFF")
	if w.DeferredFKs() {
		t.Error("DeferredFKs after the pragma was turned off: SQLite forgets those violations")
	}
	exec(t, w, "ROLLBACK")

	// The pragma turned OFF also forgets a violation of a key that is declared deferred, which is pending from before it was
	// turned ON. DeferForeignKeys notes that, if there was one.
	ctx := context.Background()
	exec(t, w, "BEGIN IMMEDIATE")
	if err := w.DeferForeignKeys(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := w.DeferForeignKeys(ctx, false); err != nil || w.CountersLost() {
		t.Errorf("OFF with nothing pending: %v, lost %v", err, w.CountersLost())
	}
	exec(t, w, "INSERT INTO dfc VALUES (5)")
	exec(t, w, "PRAGMA defer_foreign_keys=ON")
	exec(t, w, "INSERT INTO dfi VALUES (6)")
	if err := w.DeferForeignKeys(ctx, false); err != nil {
		t.Fatal(err)
	}
	if w.DeferredFKs() || !w.CountersLost() {
		t.Errorf("after OFF with a violation pending: DeferredFKs %v, CountersLost %v; want false, true", w.DeferredFKs(), w.CountersLost())
	}
	w.SetCountersLost(false)
	exec(t, w, "ROLLBACK")

	// ROLLBACK TO a savepoint puts the counters back, as they were when it was made.
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "INSERT INTO dfc VALUES (5)")
	exec(t, w, "SAVEPOINT a")
	exec(t, w, "PRAGMA defer_foreign_keys=OFF")
	if w.DeferredFKs() {
		t.Error("the pragma OFF kept the violation of the deferred key")
	}
	exec(t, w, "ROLLBACK TO a")
	if !w.DeferredFKs() {
		t.Error("ROLLBACK TO did not put the counters back")
	}
	exec(t, w, "ROLLBACK")
}

func TestInTransactionAndReopen(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE ins(k INTEGER)")
	if w.InTransaction() {
		t.Error("InTransaction in autocommit mode")
	}
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "INSERT INTO ins VALUES (1)")
	if !w.InTransaction() {
		t.Error("not InTransaction after BEGIN")
	}
	if err := w.Reopen(); err != nil {
		t.Fatal(err)
	}
	if w.InTransaction() {
		t.Error("InTransaction after Reopen")
	}
	if f.db.Writer() != w {
		t.Error("Reopen changed the writer connection")
	}
	if got := scalar(t, w, "SELECT count(*) FROM ins"); got != "0" {
		t.Errorf("rows after Reopen = %s, want 0: the transaction was not rolled back", got)
	}
	if got := scalar(t, w, "SELECT pgv(6)"); got != "writer" {
		t.Errorf("pgv(6) on the reopened connection = %s, want writer", got)
	}
	if got := scalar(t, w, "SELECT sum(value) FROM gs(1, 100)"); got != "5050" {
		t.Errorf("gs on the reopened connection = %s, want 5050", got)
	}
	exec(t, w, "BEGIN IMMEDIATE") // fails if the transaction were still open
	exec(t, w, "COMMIT")

	f.db.Close()
	if !w.InTransaction() {
		t.Error("InTransaction false on a closed connection")
	}
	if err := w.Reopen(); err == nil {
		t.Error("Reopen succeeded on a closed database")
	}
}

// A row set opened before Reopen belongs to the old SQLite connection: Next and
// Close fail without touching its statement, which Reopen closed, or the
// statement count of the new connection.
func TestRowsAcrossReopen(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE ins(k INTEGER)")
	exec(t, w, "INSERT INTO ins VALUES (1),(2)")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err := w.Query(ctx, "SELECT k FROM ins")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Reopen(); err != nil {
		t.Fatal(err)
	}
	if got := len(rows.Columns()); got != 0 {
		t.Errorf("Columns of a stale row set returned %d columns, want none", got)
	}
	if err := rows.Next(make([]driver.Value, 1)); err == nil || err == io.EOF {
		t.Errorf("Next on a stale row set = %v, want an error", err)
	}
	if err := rows.Close(); err == nil {
		t.Error("Close on a stale row set succeeded")
	}
	if err := rows.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
	if w.active != 0 {
		t.Errorf("active = %d after closing a stale row set, want 0", w.active)
	}
	if err := w.CancelErr(); err != nil {
		t.Errorf("CancelErr = %v on the new connection", err)
	}
	if got := scalar(t, w, "SELECT count(*) FROM ins"); got != "2" {
		t.Errorf("count after the stale row set = %s, want 2", got)
	}
}

// After a Reopen that failed the connection is closed: its users get an error
// instead of a crash, and the next Reopen brings it back.
func TestClosedConnFailsAndReopenRecovers(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE ins(k INTEGER)")
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "INSERT INTO ins VALUES (1)")
	good := f.db.opts.Path
	f.db.opts.Path = filepath.Join(t.TempDir(), "missing", "test.db")
	if err := w.Reopen(); err == nil {
		t.Fatal("Reopen succeeded on an unopenable path")
	}
	// A panic here would end the test binary, so each call recovers.
	try := func(name string, fn func() error) {
		t.Helper()
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("%s on a closed connection panicked: %v", name, p)
			}
		}()
		if err := fn(); err == nil {
			t.Errorf("%s on a closed connection succeeded", name)
		}
	}
	bg := context.Background()
	try("Exec", func() error { _, err := w.Exec(bg, "BEGIN IMMEDIATE"); return err })
	try("Query", func() error {
		r, err := w.Query(bg, "SELECT 1")
		if r != nil {
			r.Close()
		}
		return err
	})
	try("checkpoint", func() error { _, err := w.Exec(bg, "PRAGMA wal_checkpoint(TRUNCATE)"); return err })
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	try("Exec with a cancellable context", func() error { _, err := w.Exec(ctx, "SELECT 1"); return err })
	if !w.InTransaction() {
		t.Error("InTransaction false on a closed connection")
	}
	if w.active != 0 {
		t.Errorf("active = %d after calls on a closed connection, want 0", w.active)
	}

	f.db.opts.Path = good
	if err := w.Reopen(); err != nil {
		t.Fatalf("second Reopen: %v", err)
	}
	if w.InTransaction() {
		t.Error("InTransaction after the second Reopen")
	}
	exec(t, w, "BEGIN IMMEDIATE")
	if got := scalar(t, w, "SELECT count(*) FROM ins"); got != "0" {
		t.Errorf("rows = %s, want 0: the first transaction was not rolled back", got)
	}
	exec(t, w, "COMMIT")
}

// Reopen must finalize every statement of the old connection, the uncached
// ones included: SQLite keeps a connection with a live statement open as
// a zombie that holds its transaction and the write lock.
func TestReopenFinalizesLiveStatements(t *testing.T) {
	bg := context.Background()
	for _, tc := range []struct {
		name string
		sql  []string // one Query each; the same text twice makes the second uncached
	}{
		{"uncached", []string{"SELECT k FROM ins", "SELECT k FROM ins"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			w := f.db.Writer()
			exec(t, w, "CREATE TABLE ins(k INTEGER)")
			exec(t, w, "INSERT INTO ins VALUES (1),(2)")
			exec(t, w, "BEGIN IMMEDIATE")
			exec(t, w, "INSERT INTO ins VALUES (3)")
			var rows []*Rows
			for _, q := range tc.sql {
				r, err := w.Query(bg, q)
				if err != nil {
					t.Fatal(err)
				}
				rows = append(rows, r)
			}
			if err := w.Reopen(); err != nil {
				t.Fatal(err)
			}
			if w.InTransaction() {
				t.Error("InTransaction after Reopen")
			}
			for i, r := range rows {
				if err := r.Next(make([]driver.Value, 1)); err != errReopened {
					t.Errorf("Next of stale row set %d = %v, want errReopened", i, err)
				}
				if err := r.Close(); err != errReopened {
					t.Errorf("Close of stale row set %d = %v, want errReopened", i, err)
				}
			}
			if _, err := w.Exec(bg, "BEGIN IMMEDIATE"); err != nil {
				t.Fatalf("BEGIN IMMEDIATE on the new writer: %v", err)
			}
			exec(t, w, "ROLLBACK")
		})
	}
}

func TestCloseEndsLiveRows(t *testing.T) {
	f := open(t)
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := r.Query(context.Background(), "SELECT 1 UNION ALL SELECT 2")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Next(make([]driver.Value, 1)); err != errReopened {
		t.Errorf("Next after the connection closed = %v, want errReopened", err)
	}
	if err := rows.Close(); err != errReopened {
		t.Errorf("Close after the connection closed = %v, want errReopened", err)
	}
}

func queryAll2(ctx context.Context, c *Conn, sql string) ([]string, error) {
	rows, err := c.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dest := make([]driver.Value, len(rows.Columns()))
	for {
		if err := rows.Next(dest); err != nil {
			return nil, err
		}
	}
}

// TestOnlySqlitexImportsDriver checks every package of pqlite.
func TestOnlySqlitexImportsDriver(t *testing.T) {
	cmd := osexec.Command("go", "list", "-e", "-deps",
		"-f", `{{.ImportPath}}|{{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}`, "./...")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		t.Logf("go list: %v (continuing with its output)", err)
	}
	forbidden := []string{"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite", "github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"}
	seen := 0
	for _, line := range strings.Split(string(out), "\n") {
		pkg, imports, ok := strings.Cut(line, "|")
		if !ok || !strings.HasPrefix(pkg, "github.com/LeanFoundry/pqlite/") {
			continue
		}
		seen++
		// The driver's own packages, and the packages that the public tree adds from sqlraft (replication/ and
		// internal/repl/), which use the driver themselves: the public tree has them under its module.
		if strings.HasPrefix(pkg, "github.com/LeanFoundry/pqlite/internal/sqlitex") || strings.HasPrefix(pkg, forbidden[0]) ||
			strings.HasPrefix(pkg, "github.com/LeanFoundry/pqlite/replication/") ||
			strings.HasPrefix(pkg, "github.com/LeanFoundry/pqlite/internal/repl/") {
			continue
		}
		for _, imp := range strings.Fields(imports) {
			for _, f := range forbidden {
				if imp == f {
					t.Errorf("%s imports %s", pkg, f)
				}
			}
		}
	}
	if seen < 2 {
		t.Errorf("go list reported %d module packages", seen)
	}
}
