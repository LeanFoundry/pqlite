package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// dumpDB returns the schema of main and every row of its tables, sorted, read through a new reader of db.
func dumpDB(t *testing.T, db *sqlitex.DB) string {
	t.Helper()
	ctx := context.Background()
	c, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	query := func(sql string) []string {
		r, err := c.Query(ctx, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		defer r.Close()
		var out []string
		row := make([]driver.Value, len(r.Columns()))
		for r.Next(row) == nil {
			out = append(out, fmt.Sprint(row))
		}
		return out
	}
	var b strings.Builder
	tables := query("SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	for _, line := range query("SELECT type, name, sql FROM sqlite_schema ORDER BY type, name") {
		fmt.Fprintln(&b, line)
	}
	for _, tb := range tables {
		name := strings.Trim(tb, "[]")
		rows := query(fmt.Sprintf("SELECT * FROM %q", name))
		slices.Sort(rows)
		fmt.Fprintln(&b, name, rows)
	}
	return b.String()
}

// A Commit hook gets every write of the sessions as segments: replayed on a copy of the database as it was at the
// start, they give the same database, less the rows of temporary tables. A hook that fails without calling commit
// keeps the write out of the file.
func TestCommitHookSegments(t *testing.T) {
	ctx := context.Background()
	follower, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	fw := follower.Writer()
	calls, refuse := 0, false
	var temp []sqlitex.Segment // the temporary rows of every commit
	hook := func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error {
		calls++
		if refuse {
			return pgerr.New(pgerr.ConnectionFailure, "the hook refused the commit")
		}
		if _, err := fw.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		for _, s := range segs {
			temp = append(temp, sqlitex.Segment{Changeset: s.Temp})
		}
		if err := fw.ApplySegments(ctx, segs); err != nil {
			fw.Exec(ctx, "ROLLBACK")
			return err
		}
		if _, err := fw.Exec(ctx, "COMMIT"); err != nil {
			return err
		}
		return w.Commit()
	}
	h, err := NewHandler(Config{Commit: hook})
	if err != nil {
		t.Fatal(err)
	}
	leader, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  leader.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return leader.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	var sess [2]*Session
	for i := range sess {
		s, err := h.Open(ctx, wire.Startup{User: "postgres", Database: "postgres"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		sess[i] = s.(*Session)
	}
	a, b := sess[0], sess[1]

	for _, sql := range []string{
		"CREATE TABLE t (id serial PRIMARY KEY, v text)",
		"INSERT INTO t (v) VALUES ('a'), ('b'), ('c')",
		"BEGIN",
		"UPDATE t SET v = v || '!' WHERE id = 1",
		"ALTER TABLE t ADD COLUMN w int",
		"UPDATE t SET w = id * 10",
		"CREATE INDEX t_w ON t (w)",
		"DELETE FROM t WHERE id = 2",
		"COMMIT",
	} {
		mustRun(t, a, sql)
	}
	if calls == 0 {
		t.Fatal("the hook was never called")
	}
	if got, want := dumpDB(t, follower), dumpDB(t, leader); got != want {
		t.Fatalf("the replayed database differs\nreplayed:\n%s\nleader:\n%s", got, want)
	}

	// A temporary table replicates without its rows (D4), which Segment.Temp holds.
	mustRun(t, a, "CREATE TEMP TABLE tt (x int)")
	mustRun(t, a, "INSERT INTO tt VALUES (1)")
	if dumpDB(t, follower) == dumpDB(t, leader) {
		t.Fatal("the row of the temporary table reached the follower")
	}
	temp, applied := nil, temp
	if _, err := fw.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if err := fw.ApplySegments(ctx, applied); err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if got, want := dumpDB(t, follower), dumpDB(t, leader); got != want {
		t.Fatalf("with the temporary rows the replayed database differs\nreplayed:\n%s\nleader:\n%s", got, want)
	}
	mustRun(t, a, "DROP TABLE tt")
	if got, want := dumpDB(t, follower), dumpDB(t, leader); got != want {
		t.Fatalf("after DROP the replayed database differs\nreplayed:\n%s\nleader:\n%s", got, want)
	}

	refuse = true
	if _, err := run(a, "INSERT INTO t (v) VALUES ('refused')"); err == nil || !strings.Contains(err.Error(), "refused the commit") {
		t.Fatalf("INSERT with a hook that refuses: %v, want the hook's error", err)
	}
	refuse = false
	if got := rowsOf(t, b, "SELECT count(*) FROM t WHERE v = 'refused'"); got[0] != "0" {
		t.Fatalf("another session sees %v refused rows, want 0", got)
	}

	// The draws of a transaction that rolls back stay spent: their rows go through the hook after the ROLLBACK.
	for _, sql := range []string{"BEGIN", "INSERT INTO t (v) VALUES ('x'), ('y')", "ROLLBACK"} {
		mustRun(t, a, sql)
	}
	if got, want := dumpDB(t, follower), dumpDB(t, leader); got != want {
		t.Fatalf("after a rollback the replayed database differs\nreplayed:\n%s\nleader:\n%s", got, want)
	}
	// 4 is drawn again: the hook that refused its transaction refused the restore of its draw as well.
	if got := rowsOf(t, b, "SELECT nextval('t_id_seq')"); got[0] != "6" {
		t.Fatalf("nextval after the rollback = %v, want 6", got)
	}
}

// With Config.ReadOnly true, as in PostgreSQL's recovery, every transaction is read-only and cannot become read-write;
// when it turns false, the next transaction writes.
func TestReadOnlyHook(t *testing.T) {
	recovery := false
	s, _ := openTwoWith(t, Config{ReadOnly: func() bool { return recovery }})
	mustRun(t, s, "CREATE TABLE ro (v int)")
	recovery = true
	if got := rowsOf(t, s, "SHOW transaction_read_only"); got[0] != "on" {
		t.Fatalf("transaction_read_only = %v, want on", got)
	}
	for sql, code := range map[string]string{
		"INSERT INTO ro VALUES (1)":       pgerr.ReadOnlySqlTransaction,
		"CREATE TABLE ro2 (v int)":        pgerr.ReadOnlySqlTransaction,
		"SET transaction_read_only = off": pgerr.FeatureNotSupported,
		"BEGIN READ WRITE":                pgerr.FeatureNotSupported,
		"SET default_transaction_read_only = off; INSERT INTO ro VALUES (1)": pgerr.ReadOnlySqlTransaction,
	} {
		_, err := run(s, sql)
		if e, ok := err.(*pgerr.Error); !ok || e.Code != code {
			t.Errorf("%s: %v, want %s", sql, err, code)
		}
		run(s, "ROLLBACK")
	}
	recovery = false
	mustRun(t, s, "INSERT INTO ro VALUES (1)")
	if got := rowsOf(t, s, "SELECT count(*) FROM ro"); got[0] != "1" {
		t.Fatalf("count = %v, want 1", got)
	}
}

// A Commit hook's Writer runs SQLite statements in the transaction it commits: what it writes commits with the
// transaction, or rolls back with it when the hook returns an error. The hook cannot roll back through it, and the
// Writer ends at Commit.
func TestCommitHookWriter(t *testing.T) {
	var counts []int64
	refuse := false
	var rollbackErr, againErr error
	hook := func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error {
		rollbackErr = w.Rollback()
		if _, err := w.Exec(ctx, "CREATE TABLE IF NOT EXISTS hookrec (n INTEGER)"); err != nil {
			return err
		}
		rows, err := w.Query(ctx, "SELECT count(*) FROM hookrec")
		if err != nil {
			return err
		}
		row := make([]driver.Value, 1)
		err = rows.Next(row)
		rows.Close()
		if err != nil {
			return err
		}
		counts = append(counts, row[0].(int64))
		if _, err := w.Exec(ctx, "INSERT INTO hookrec VALUES (?)", int64(len(segs))); err != nil {
			return err
		}
		if refuse {
			return pgerr.New(pgerr.ConnectionFailure, "the hook refused the commit")
		}
		err = w.Commit()
		_, againErr = w.Exec(ctx, "SELECT 1")
		return err
	}
	s, _ := openTwoWith(t, Config{Commit: hook})
	mustRun(t, s, "CREATE TABLE t (v int)")
	refuse = true
	if _, err := run(s, "INSERT INTO t VALUES (1)"); err == nil {
		t.Fatal("the refused INSERT succeeded")
	}
	refuse = false
	mustRun(t, s, "INSERT INTO t VALUES (2)")
	if fmt.Sprint(counts) != "[0 1 1]" {
		t.Fatalf("the hook saw %v rows of its own table, want [0 1 1]: the refused transaction's row must roll back", counts)
	}
	if rollbackErr != errHookRollback || againErr != errWriterDone {
		t.Fatalf("Rollback in the hook: %v; Exec after Commit: %v", rollbackErr, againErr)
	}
	if got := rowsOf(t, s, "SELECT v FROM t"); fmt.Sprint(got) != "[2]" {
		t.Fatalf("t holds %v, want [2]", got)
	}
}

// The end of a session drops its temp schema through the Commit hook, as any write transaction, so that a
// replicating hook sees the drop; a refused drop leaves the schema in place (D10).
func TestCommitHookDropsTempSchema(t *testing.T) {
	var calls int
	refuse := false
	hook := func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error {
		calls++
		if refuse {
			return pgerr.New(pgerr.ConnectionFailure, "the hook refused the commit")
		}
		return w.Commit()
	}
	for _, refused := range []bool{true, false} {
		refuse = false
		s, other := openTwoWith(t, Config{Commit: hook})
		mustRun(t, s, "CREATE TEMP TABLE tt (v int)")
		schemas := func() string {
			return fmt.Sprint(rowsOf(t, other, "SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pg_temp_%'"))
		}
		if got := schemas(); got != "[1]" {
			t.Fatalf("refused=%v: %s temp schemas before the end of the session, want [1]", refused, got)
		}
		calls, refuse = 0, refused
		s.Close()
		want := "[0]"
		if refused {
			want = "[1]"
		}
		if got := schemas(); calls != 1 || got != want {
			t.Fatalf("refused=%v: the hook ran %d times at the end of the session and %s temp schemas are left; want 1 and %s", refused, calls, got, want)
		}
	}
}

// A Commit hook that returns nil without committing has not committed the transaction: the client gets an error, the
// transaction rolls back, and the session goes on.
func TestCommitHookReturnsWithoutCommit(t *testing.T) {
	skip := false
	s, _ := openTwoWith(t, Config{Commit: func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error {
		if skip {
			return nil
		}
		return w.Commit()
	}})
	mustRun(t, s, "CREATE TABLE t (v int)")
	skip = true
	_, err := run(s, "INSERT INTO t VALUES (1)")
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.InternalError {
		t.Fatalf("INSERT with a hook that does not commit: %v, want an internal error", err)
	}
	skip = false
	if got := rowsOf(t, s, "SELECT count(*) FROM t"); got[0] != "0" {
		t.Fatalf("t has %v rows after the refused INSERT, want 0", got)
	}
	mustRun(t, s, "INSERT INTO t VALUES (2)")
	if got := rowsOf(t, s, "SELECT v FROM t"); fmt.Sprint(got) != "[2]" {
		t.Fatalf("t holds %v, want [2]", got)
	}
}

// A transaction whose changes do not fit SQLite's heap at COMMIT fails with the cause, 53200, and fails alone. The
// text about savepoints is only for a transaction that lost a recorded schema change.
func TestCommitCaptureErrors(t *testing.T) {
	s, _ := openTwoWith(t, Config{Commit: func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error { return w.Commit() }})
	mustRun(t, s, "CREATE TABLE big (n int PRIMARY KEY, body text)")
	mustRun(t, s, "BEGIN")
	for i := 0; i < 40; i++ {
		mustRun(t, s, fmt.Sprintf("INSERT INTO big VALUES (%d, repeat('x', 1048576))", i))
	}
	_, err := run(s, "COMMIT")
	wantErr(t, err, pgerr.OutOfMemory, "out of memory")
	mustRun(t, s, "INSERT INTO big VALUES (100, repeat('x', 1048576))")
	if got := rowsOf(t, s, "SELECT count(*) FROM big"); got[0] != "1" {
		t.Fatalf("%v rows after the failed COMMIT and one INSERT, want 1", got)
	}

	for _, q := range []string{"BEGIN", "SAVEPOINT s", "CREATE TABLE gone (a int)", "ROLLBACK TO s"} {
		mustRun(t, s, q)
	}
	_, err = run(s, "COMMIT")
	wantErr(t, err, pgerr.FeatureNotSupported, "cannot commit a transaction that rolled back to a savepoint set before a schema change it then undid")
}

// A Commit hook that returns an error after its Commit has committed the transaction: the client gets the error, and
// the session agrees with the database, where the row is. Its sequence value stays used, as after any commit.
func TestCommitHookErrorAfterCommit(t *testing.T) {
	fail := false
	s, _ := openTwoWith(t, Config{Commit: func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error {
		if err := w.Commit(); err != nil {
			return err
		}
		if fail {
			return pgerr.New("58000", "recorded nothing")
		}
		return nil
	}})
	mustRun(t, s, "CREATE TABLE t (v int)")
	mustRun(t, s, "CREATE SEQUENCE sq")
	fail = true
	_, err := run(s, "INSERT INTO t VALUES (nextval('sq'))")
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != "58000" || !strings.Contains(pe.Message, "committed") {
		t.Fatalf("INSERT with a hook that fails after its commit: %v, want 58000 that says the transaction committed", err)
	}
	fail = false
	if got := rowsOf(t, s, "SELECT v FROM t"); fmt.Sprint(got) != "[1]" {
		t.Fatalf("t holds %v, want [1]: the transaction committed", got)
	}
	if got := rowsOf(t, s, "SELECT nextval('sq')"); got[0] != "2" {
		t.Fatalf("nextval gave %v, want 2", got)
	}
	mustRun(t, s, "INSERT INTO t VALUES (3)")
}
