//go:build pqlite_regress

package session

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/srf"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// env is a handler on a scheduler over a database in a temporary directory.
type env struct {
	h   *Handler
	dir string // holds the database file
}

func newEnv(t *testing.T, settings map[string]string) *env {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(dir, "t.db"), TmpDir: dir, PoolSize: 2, Call: Dispatch, Agg: exec.AggDispatch, TableFuncs: srf.TableFuncs})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := catalog.Init(context.Background(), db.Writer(), catalog.InitOptions{}); err != nil { // for the statements that go through analysis
		t.Fatal(err)
	}
	if err := CreateTestTables(context.Background(), db.Writer()); err != nil {
		t.Fatal(err)
	}
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h, err := NewHandler(Config{Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	return &env{h, dir}
}

// session opens a session that is closed when the test ends.
func (e *env) session(t *testing.T) *Session {
	t.Helper()
	sess, err := e.h.Open(context.Background(), wire.Startup{User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	return sess.(*Session)
}

func runCtx(ctx context.Context, s *Session, sql string) (*capture, error) {
	c := &capture{}
	err := s.Simple(ctx, sql, c)
	return c, err
}

// writes returns the rows of pqlite_test_writes as session, started_us, ended_us.
func writes(t *testing.T, s *Session) [][3]int64 {
	t.Helper()
	c := mustRun(t, s, "SELECT session, started_us, ended_us FROM pqlite_test_writes")
	if len(c.sets) != 1 || len(c.sets[0].cols) != 3 {
		t.Fatalf("sets = %+v", c.sets)
	}
	var out [][3]int64
	for _, row := range c.sets[0].rows {
		var r [3]int64
		for i := range r {
			n, err := strconv.ParseInt(row[i], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			r[i] = n
		}
		out = append(out, r)
	}
	if got := c.sets[0].oids; len(got) != 3 || got[0] != oidInt8 || got[1] != oidInt8 || got[2] != oidInt8 {
		t.Errorf("column types %v, want three int8", got)
	}
	return out
}

func TestTestReadWaitsAndReturnsVoid(t *testing.T) {
	s := newEnv(t, nil).session(t)
	begin := time.Now()
	c := mustRun(t, s, "SELECT pqlite_test_read(50)")
	if d := time.Since(begin); d < 50*time.Millisecond || d > 2*time.Second {
		t.Errorf("pqlite_test_read(50) took %v", d)
	}
	rs := c.sets[0]
	if rs.cols[0] != "pqlite_test_read" || rs.oids[0] != 2278 || rs.rows[0][0] != "" || rs.nils[0][0] {
		t.Errorf("result %+v, want one void column pqlite_test_read holding an empty string", rs)
	}
}

func TestTestReadEndsOnCancelAndStatementTimeout(t *testing.T) {
	s := newEnv(t, nil).session(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	begin := time.Now()
	_, err := runCtx(ctx, s, "SELECT pqlite_test_read(30000)")
	wantErr(t, err, "57014", "canceling statement due to user request")
	if d := time.Since(begin); d > 2*time.Second {
		t.Errorf("cancel took %v", d)
	}

	mustRun(t, s, "SET statement_timeout = '100ms'")
	begin = time.Now()
	_, err = run(s, "SELECT pqlite_test_read(30000)")
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if d := time.Since(begin); d < 90*time.Millisecond || d > 2*time.Second {
		t.Errorf("statement_timeout 100ms ended it after %v", d)
	}
	mustRun(t, s, "SELECT pqlite_test_read(1)")
}

func TestTestWriteInsertsOneRowPerStatement(t *testing.T) {
	e := newEnv(t, nil)
	s1, s2 := e.session(t), e.session(t)
	c := mustRun(t, s1, "SELECT pqlite_test_write(5)")
	if rs := c.sets[0]; rs.cols[0] != "pqlite_test_write" || rs.oids[0] != 2278 || rs.rows[0][0] != "" {
		t.Errorf("result %+v, want one void column pqlite_test_write", rs)
	}
	mustRun(t, s2, "SELECT pqlite_test_write(5)")
	rows := writes(t, s1)
	if len(rows) != 2 || rows[0][0] == rows[1][0] {
		t.Fatalf("rows %v, want two with different sessions", rows)
	}
	for _, r := range rows {
		if r[2]-r[1] < 5000 {
			t.Errorf("row %v: held %d us, want at least 5000", r, r[2]-r[1])
		}
	}
	if rows[1][1] < rows[0][2] {
		t.Errorf("second write started at %d us before the first ended at %d us", rows[1][1], rows[0][2])
	}
}

// The first write of a transaction takes the writer, which stays held, with
// the row invisible to others, until COMMIT or ROLLBACK.
func TestWriteTransactionKeepsTheWriter(t *testing.T) {
	for _, end := range []string{"COMMIT", "ROLLBACK"} {
		t.Run(end, func(t *testing.T) {
			e := newEnv(t, map[string]string{"lock_timeout": "100ms"})
			s1, s2 := e.session(t), e.session(t)
			mustRun(t, s1, "BEGIN")
			mustRun(t, s1, "SELECT pqlite_test_write(1)")
			mustRun(t, s1, "SELECT pqlite_test_write(1)") // the same writer again

			begin := time.Now()
			_, err := run(s2, "SELECT pqlite_test_write(1)")
			wantErr(t, err, "55P03", "canceling statement due to lock timeout")
			if d := time.Since(begin); d < 90*time.Millisecond || d > time.Second {
				t.Errorf("55P03 after %v, want about 100 ms", d)
			}
			mustRun(t, s2, "SELECT pqlite_test_read(1)") // a read does not need the writer
			if rows := writes(t, s2); len(rows) != 0 {
				t.Errorf("s2 sees %v before %s", rows, end)
			}
			if rows := writes(t, s1); len(rows) != 2 {
				t.Errorf("s1 sees %d rows of its own transaction, want 2", len(rows))
			}

			mustRun(t, s1, end)
			mustRun(t, s2, "SELECT pqlite_test_write(1)")
			want := 3
			if end == "ROLLBACK" {
				want = 1
			}
			if rows := writes(t, s2); len(rows) != want {
				t.Errorf("after %s: %d rows, want %d", end, len(rows), want)
			}
		})
	}
}

func TestErrorInWriteTransactionReleasesTheWriter(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "2s"})
	s1, s2 := e.session(t), e.session(t)
	mustRun(t, s1, "BEGIN")
	mustRun(t, s1, "SELECT pqlite_test_write(1)")
	_, err := run(s1, "SELECT 1/0")
	wantErr(t, err, "22012", "division by zero")
	if s1.TxStatus() != 'E' {
		t.Fatalf("status %c, want E", s1.TxStatus())
	}
	begin := time.Now()
	mustRun(t, s2, "SELECT pqlite_test_write(1)")
	if d := time.Since(begin); d > time.Second {
		t.Errorf("s2 waited %v for a writer the failed transaction should have released", d)
	}
	_, err = run(s1, "SELECT pqlite_test_write(1)")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustRun(t, s1, "ROLLBACK")
	if rows := writes(t, s1); len(rows) != 1 {
		t.Errorf("%d rows, want only s2's", len(rows))
	}
}

func TestCancelledWriteInTransactionFailsIt(t *testing.T) {
	e := newEnv(t, nil)
	s1, s2 := e.session(t), e.session(t)
	mustRun(t, s1, "BEGIN")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := runCtx(ctx, s1, "SELECT pqlite_test_write(30000)")
	wantErr(t, err, "57014", "canceling statement due to user request")
	if s1.TxStatus() != 'E' {
		t.Fatalf("status %c, want E", s1.TxStatus())
	}
	mustRun(t, s2, "SELECT pqlite_test_write(1)")
	mustRun(t, s1, "ROLLBACK")
	if rows := writes(t, s1); len(rows) != 1 {
		t.Errorf("%d rows, want 1", len(rows))
	}
}

func TestQueuedWriteEndsOnCancelAndLeavesTheQueue(t *testing.T) {
	e := newEnv(t, nil)
	s1, s2 := e.session(t), e.session(t)
	mustRun(t, s1, "BEGIN")
	mustRun(t, s1, "SELECT pqlite_test_write(1)")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := runCtx(ctx, s2, "SELECT pqlite_test_write(1)")
	wantErr(t, err, "57014", "canceling statement due to user request")

	mustRun(t, s2, "SET statement_timeout = '100ms'")
	_, err = run(s2, "SELECT pqlite_test_write(1)")
	wantErr(t, err, "57014", "canceling statement due to statement timeout")

	mustRun(t, s1, "ROLLBACK")
	mustRun(t, s2, "SELECT pqlite_test_write(1)")
	if rows := writes(t, s2); len(rows) != 1 {
		t.Errorf("%d rows, want 1: a cancelled write ran", len(rows))
	}
}

func TestCloseReleasesTheWriter(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "2s"})
	s1, s2 := e.session(t), e.session(t)
	mustRun(t, s1, "BEGIN")
	mustRun(t, s1, "SELECT pqlite_test_write(1)")
	s1.Close()
	begin := time.Now()
	mustRun(t, s2, "SELECT pqlite_test_write(1)")
	if d := time.Since(begin); d > time.Second {
		t.Errorf("s2 waited %v after s1 closed", d)
	}
	if rows := writes(t, s2); len(rows) != 1 {
		t.Errorf("%d rows, want 1: Close must roll back", len(rows))
	}
}

func TestReadsQueueBehindThePool(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "100ms"})
	var ss [3]*Session
	for i := range ss {
		ss[i] = e.session(t)
	}
	done := make(chan error, 2)
	for _, s := range ss[:2] { // the pool has 2 slots
		go func() { _, err := run(s, "SELECT pqlite_test_read(500)"); done <- err }()
	}
	time.Sleep(100 * time.Millisecond)
	_, err := run(ss[2], "SELECT pqlite_test_read(1)")
	wantErr(t, err, "55P03", "canceling statement due to lock timeout")
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func TestTestAlloc(t *testing.T) {
	s := newEnv(t, nil).session(t)
	c := mustRun(t, s, "SELECT pqlite_test_alloc(1048576)")
	if rs := c.sets[0]; rs.cols[0] != "pqlite_test_alloc" || rs.oids[0] != oidInt8 || rs.rows[0][0] != "1048576" {
		t.Errorf("result %+v, want int8 1048576", rs)
	}
}

// A size below 0 or above pqlite.memory_limit is out of memory, not a panic.
func TestTestAllocOutOfMemory(t *testing.T) {
	s := newEnv(t, nil).session(t)
	for _, sql := range []string{"SELECT pqlite_test_alloc(-1)", "SELECT pqlite_test_alloc(1099511627776)"} {
		_, err := run(s, sql)
		wantErr(t, err, "53200", "out of memory")
	}
	mustRun(t, s, "SELECT pqlite_test_alloc(1)")
}

// The implicit transaction commits before CommandComplete, and neither a
// cancel request that arrives after the statement ended nor a cancelled
// context at COMMIT stops the commit.
func TestCancelAfterTheStatementStillCommits(t *testing.T) {
	e := newEnv(t, nil)
	s1, s2 := e.session(t), e.session(t)
	ctx, cancel := context.WithCancel(context.Background())
	beforeCommit = func(*Session) { cancel() }
	t.Cleanup(func() { beforeCommit = nil })
	c, err := runCtx(ctx, s1, "SELECT pqlite_test_write(1)")
	beforeCommit = nil
	if err != nil {
		t.Fatalf("cancel after the statement: %v", err)
	}
	if len(c.tags) != 1 || c.tags[0] != "SELECT 1" {
		t.Errorf("tags %v, want [SELECT 1]", c.tags)
	}
	if rows := writes(t, s2); len(rows) != 1 {
		t.Errorf("%d rows, want 1: the commit was stopped", len(rows))
	}

	mustRun(t, s1, "BEGIN")
	mustRun(t, s1, "SELECT pqlite_test_write(1)")
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := runCtx(ctx, s1, "COMMIT"); err != nil {
		t.Fatalf("COMMIT with a cancelled context: %v", err)
	}
	if rows := writes(t, s2); len(rows) != 2 {
		t.Errorf("%d rows, want 2", len(rows))
	}
}

// If the commit fails, the client gets the error and no CommandComplete.
func TestCommitFailureSendsNoCommandComplete(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "2s"})
	s1, s2 := e.session(t), e.session(t)
	// SQLite has no transaction to commit once the hook has rolled it back.
	beforeCommit = func(s *Session) { s.write.Conn.Exec(context.Background(), "ROLLBACK") }
	t.Cleanup(func() { beforeCommit = nil })
	c, err := run(s1, "SELECT pqlite_test_write(1)")
	beforeCommit = nil
	errOf(t, err)
	if len(c.tags) != 0 {
		t.Errorf("tags %v before the commit error, want none", c.tags)
	}
	if s1.TxStatus() != 'I' {
		t.Errorf("status %c, want I", s1.TxStatus())
	}
	begin := time.Now()
	mustRun(t, s2, "SELECT pqlite_test_write(1)")
	if d := time.Since(begin); d > time.Second {
		t.Errorf("s2 waited %v: the failed commit did not release the writer", d)
	}
	if rows := writes(t, s2); len(rows) != 1 {
		t.Errorf("%d rows, want 1", len(rows))
	}
}

// A ROLLBACK that fails while SQLite still has the transaction open must not
// hand the writer to the next session with that transaction.
func TestFailedRollbackDoesNotLeakTransaction(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "2s"})
	s1, s2 := e.session(t), e.session(t)
	mustRun(t, s1, "BEGIN")
	mustRun(t, s1, "SELECT pqlite_test_write(1)")
	// An interrupt that arrives while a statement is still pending makes
	// every ROLLBACK fail with SQLITE_INTERRUPT.
	ctx, cancel := context.WithCancel(context.Background())
	w := s1.write.Conn
	rows, err := w.Query(ctx, "SELECT session FROM pqlite_test_writes")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for w.CancelErr() == nil {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the interrupt follows the flag
	if _, err := w.Exec(context.Background(), "ROLLBACK"); err == nil {
		t.Fatal("ROLLBACK succeeded, so the test does not cover a failed one")
	}
	s1.Close()
	// The writer was reopened under the pending statement, which Close must survive.
	rows.Close()
	mustRun(t, s2, "SELECT pqlite_test_write(1)") // BEGIN fails if s1's transaction is still open
	if rows := writes(t, s2); len(rows) != 1 {
		t.Errorf("%d rows, want 1: s2 sees the uncommitted row of s1", len(rows))
	}
}

// When the reopen of a writer whose ROLLBACK failed fails too, the writer goes
// back closed: its users get an error, and the next release reopens it.
func TestClosedWriterIsReopenedByNextRelease(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "2s"})
	s1, s2 := e.session(t), e.session(t)
	mustRun(t, s1, "BEGIN")
	mustRun(t, s1, "SELECT pqlite_test_write(1)")
	ctx, cancel := context.WithCancel(context.Background())
	w := s1.write.Conn
	rows, err := w.Query(ctx, "SELECT session FROM pqlite_test_writes")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	for w.CancelErr() == nil {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the interrupt follows the flag
	// With the directory gone the reopen cannot open the file.
	moved := e.dir + ".moved"
	if err := os.Rename(e.dir, moved); err != nil {
		t.Fatal(err)
	}
	s1.Close() // the ROLLBACK fails, the reopen fails, the writer is released closed
	rows.Close()
	if err := os.Rename(moved, e.dir); err != nil {
		t.Fatal(err)
	}
	// BEGIN IMMEDIATE fails on the closed writer; releasing it reopens it.
	if _, err := runCtx(context.Background(), s2, "SELECT pqlite_test_write(1)"); err == nil {
		t.Fatal("a statement on the closed writer succeeded")
	}
	mustRun(t, s2, "SELECT pqlite_test_write(1)")
	if rows := writes(t, s2); len(rows) != 1 {
		t.Errorf("%d rows, want 1: s2 sees the uncommitted row of s1", len(rows))
	}
}

// One lock_timeout covers every queue a statement waits in.
func TestOneLockBudgetPerStatement(t *testing.T) {
	e := newEnv(t, map[string]string{"lock_timeout": "100ms"})
	var ss [5]*Session
	for i := range ss {
		ss[i] = e.session(t)
	}
	mustRun(t, ss[0], "BEGIN")
	mustRun(t, ss[0], "SELECT pqlite_test_write(1)") // the writer is held for good
	done := make(chan error, 2)
	for _, s := range ss[1:3] { // the read pool is full for 60 ms
		go func() { _, err := run(s, "SELECT pqlite_test_read(60)"); done <- err }()
	}
	time.Sleep(20 * time.Millisecond)
	begin := time.Now()
	_, err := run(ss[4], "SELECT pqlite_test_read(1), pqlite_test_write(1)")
	d := time.Since(begin)
	wantErr(t, err, "55P03", "canceling statement due to lock timeout")
	if d < 90*time.Millisecond || d > 130*time.Millisecond {
		t.Errorf("55P03 after %v, want about 100 ms in all (the read waited about 40 ms of it)", d)
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// The database newEnv opens has the aggregate callbacks, so a statement that aggregates runs.
func TestNewEnvRunsAnAggregate(t *testing.T) {
	s := newEnv(t, nil).session(t)
	if got := rowsOf(t, s, "SELECT max(x), string_agg(y, ',') FROM (VALUES (1, 'a'), (2, 'b')) v(x, y)"); len(got) != 1 || got[0] != "2|a,b" {
		t.Errorf("aggregates = %v", got)
	}
}
