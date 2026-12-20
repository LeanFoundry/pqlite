package sqlitex

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// wantErr checks that err is a *pgerr.Error with the given SQLSTATE.
func wantErr(t *testing.T, err error, code string) *pgerr.Error {
	t.Helper()
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v (%T), want *pgerr.Error %s", err, err, code)
	}
	if pe.Code != code {
		t.Fatalf("SQLSTATE %s (%q), want %s", pe.Code, pe.Message, code)
	}
	return pe
}

// The tests below are one per row of the error table in section 7.

func TestErrorPendingGoErrorUnchanged(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	_, err := queryAll(w, "SELECT pgi(2)")
	pe := wantErr(t, err, pgerr.DivisionByZero)
	if pe.Message != "division by zero" {
		t.Errorf("message = %q", pe.Message)
	}
	// A plain Go error from a callback also comes back unchanged.
	_, err = queryAll(w, "SELECT pgv(8)")
	if err == nil || err.Error() != "plain go error" {
		t.Errorf("plain error = %v", err)
	}
	// The slot is empty again: the next failure is mapped from SQLite's code.
	_, err = queryAll(w, "SELECT * FROM missing")
	wantErr(t, err, pgerr.InternalError)
	// A successful callback leaves nothing behind.
	if got := scalar(t, w, "SELECT pgi(1, 4)"); got != "4" {
		t.Errorf("pgi(1, 4) = %s", got)
	}
}

func TestErrorUniqueAndPrimaryKey(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE u(a INTEGER, b TEXT, UNIQUE(a))")
	exec(t, w, "CREATE TABLE p(k TEXT PRIMARY KEY)")
	exec(t, w, "INSERT INTO u VALUES (1, 'x')")
	exec(t, w, "INSERT INTO p VALUES ('x')")
	_, err := w.Exec(context.Background(), "INSERT INTO u VALUES (1, 'y')")
	wantErr(t, err, pgerr.UniqueViolation) // 2067
	_, err = w.Exec(context.Background(), "INSERT INTO p VALUES ('x')")
	wantErr(t, err, pgerr.UniqueViolation) // 1555
}

func TestErrorNotNull(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE n(a INTEGER NOT NULL)")
	_, err := w.Exec(context.Background(), "INSERT INTO n VALUES (NULL)")
	wantErr(t, err, pgerr.NotNullViolation)
}

func TestErrorCheck(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE c(a INTEGER CHECK (a > 0))")
	_, err := w.Exec(context.Background(), "INSERT INTO c VALUES (0)")
	wantErr(t, err, pgerr.CheckViolation)
}

func TestErrorForeignKey(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE parent(id INTEGER PRIMARY KEY)")
	exec(t, w, "CREATE TABLE child(p INTEGER REFERENCES parent(id))")
	_, err := w.Exec(context.Background(), "INSERT INTO child VALUES (99)")
	wantErr(t, err, pgerr.ForeignKeyViolation)
}

// foreign_keys is on for every connection, so a violation on a plain reader
// connection of a database with the schema is rejected too.
func TestForeignKeysOnEveryConnection(t *testing.T) {
	f := open(t)
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*Conn{"writer": f.db.Writer(), "reader": r} {
		if got := scalar(t, c, "PRAGMA foreign_keys"); got != "1" {
			t.Errorf("%s: PRAGMA foreign_keys = %s, want 1", name, got)
		}
	}
}

// The row size limit is 8 MB for each value and for a whole row (plan, section 7).
func TestErrorRowSizeLimit(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE v(a BLOB, b BLOB)")
	const limit = 8 << 20
	ins := func(a, b int) error {
		_, err := w.Exec(context.Background(), "INSERT INTO v VALUES (?, ?)", make([]byte, a), make([]byte, b))
		return err
	}
	if err := ins(limit-1024, 0); err != nil {
		t.Fatalf("value of 8 MB - 1 KB: %v", err)
	}
	pe := wantErr(t, ins(limit+1, 0), pgerr.ProgramLimitExceeded)
	if want := "row is too big: maximum size 8388608"; pe.Message != want { // hio.c:538, without the size of the row
		t.Errorf("message = %q, want %q", pe.Message, want)
	}
	// Two values under the limit whose row is over it.
	wantErr(t, ins(limit/2+1024, limit/2+1024), pgerr.ProgramLimitExceeded)
	if got := scalar(t, w, "SELECT count(*) FROM v"); got != "1" {
		t.Errorf("rows = %s, want 1", got)
	}
}

func TestErrorBusyIsLockNotAvailable(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	r, _ := f.db.OpenReader()
	exec(t, w, "BEGIN IMMEDIATE")
	start := time.Now()
	_, err := r.Exec(context.Background(), "BEGIN IMMEDIATE")
	wantErr(t, err, pgerr.LockNotAvailable) // plain code 5, busy_timeout 0
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("BEGIN IMMEDIATE waited %v with busy_timeout=0", d)
	}
	exec(t, w, "ROLLBACK")
}

func TestErrorLockedIsObjectInUse(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(a INTEGER)")
	exec(t, w, "INSERT INTO t VALUES (1),(2)")
	rows, err := w.Query(context.Background(), "SELECT a FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if err := rows.Next(make([]driver.Value, 1)); err != nil {
		t.Fatal(err)
	}
	_, err = w.Exec(context.Background(), "DROP TABLE t")
	wantErr(t, err, pgerr.ObjectInUse)
}

func TestErrorBusySnapshotIsSerializationFailure(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	r, _ := f.db.OpenReader()
	exec(t, w, "CREATE TABLE t(a INTEGER)")
	exec(t, r, "BEGIN")
	scalar(t, r, "SELECT count(*) FROM t") // pins the read snapshot
	exec(t, w, "INSERT INTO t VALUES (1)") // another transaction commits
	_, err := r.Exec(context.Background(), "INSERT INTO t VALUES (2)")
	pe := wantErr(t, err, pgerr.TRSerializationFailure) // 517, not plain 5
	if pe.Message != "could not serialize access due to concurrent update" {
		t.Errorf("message = %q", pe.Message)
	}
	exec(t, r, "ROLLBACK")
}

func TestErrorInterrupt(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	big := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<1000000000) SELECT count(*) FROM c"

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := queryAll2(ctx, w, big)
	pe := wantErr(t, err, pgerr.QueryCanceled)
	if pe.Message != "canceling statement due to user request" {
		t.Errorf("cancel message = %q", pe.Message)
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	_, err = queryAll2(ctx2, w, big)
	pe = wantErr(t, err, pgerr.QueryCanceled)
	if pe.Message != "canceling statement due to statement timeout" {
		t.Errorf("timeout message = %q", pe.Message)
	}

	// A callback that sees the cancel flag reports the same error.
	ctx3, cancel3 := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel3)
	_, err = queryAll2(ctx3, w, "SELECT pgv(7)")
	wantErr(t, err, pgerr.QueryCanceled)
}

func TestErrorNoMem(t *testing.T) {
	f := open(t)
	// The sorter keeps 100 values of 1 MB in memory; the hard heap limit is 48 MB.
	// No value is over the 8 MB row limit.
	exec(t, f.db.Writer(), "PRAGMA temp_store=MEMORY")
	_, err := queryAll(f.db.Writer(), "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<100) SELECT hex(randomblob(500000)) FROM c ORDER BY 1")
	wantErr(t, err, pgerr.OutOfMemory)
	if got := scalar(t, f.db.Writer(), "SELECT 1"); got != "1" {
		t.Errorf("connection unusable after NOMEM")
	}
}

func TestErrorFull(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(a TEXT)")
	pages := scalar(t, w, "PRAGMA page_count")
	exec(t, w, "PRAGMA max_page_count="+pages)
	_, err := w.Exec(context.Background(), "INSERT INTO t SELECT hex(randomblob(500)) FROM gs(1, 100)")
	wantErr(t, err, pgerr.DiskFull)
}

func TestErrorTooBig(t *testing.T) {
	f := open(t)
	_, err := queryAll(f.db.Writer(), "SELECT zeroblob(2000000000)")
	wantErr(t, err, pgerr.ProgramLimitExceeded)
}

func TestErrorIOCorruptNotADB(t *testing.T) {
	// NOTADB: a file that is not a database.
	path := filepath.Join(t.TempDir(), "junk.db")
	if err := os.WriteFile(path, []byte("this is certainly not an sqlite database file, just text"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Open(Options{Path: path, TmpDir: testTmp})
	wantErr(t, err, pgerr.DataCorrupted)

	// CORRUPT: overwrite a table's root page.
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(a TEXT)")
	exec(t, w, "INSERT INTO t SELECT hex(randomblob(100)) FROM gs(1, 100)")
	good := f.db.opts.Path
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	fh, err := os.OpenFile(good, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	junk := make([]byte, 4096)
	for i := range junk {
		junk[i] = 0xA5
	}
	if _, err := fh.WriteAt(junk, 4096); err != nil { // page 2, the root of t
		t.Fatal(err)
	}
	fh.Close()
	db, err := Open(Options{Path: good, TmpDir: testTmp, TableFuncs: nil})
	if err != nil {
		t.Fatalf("reopen corrupted: %v", err)
	}
	defer db.Close()
	_, err = queryAll(db.Writer(), "SELECT count(*) FROM t")
	wantErr(t, err, pgerr.DataCorrupted)

	// IOERR cannot be provoked portably; check the code mapping directly.
	wantErr(t, mapCode(10, "disk I/O error"), pgerr.IoError)
	wantErr(t, mapCode(10|(2<<8), "disk I/O error"), pgerr.IoError) // IOERR_SHORT_READ
}

func TestErrorAnythingElseIsInternal(t *testing.T) {
	f := open(t)
	_, err := queryAll(f.db.Writer(), "SELEC 1")
	pe := wantErr(t, err, pgerr.InternalError)
	if pe.Message == "" {
		t.Errorf("empty message")
	}
	wantErr(t, mapCode(8, "attempt to write a readonly database"), pgerr.InternalError)
}

func TestMapErrorContext(t *testing.T) {
	wantErr(t, MapError(context.Canceled), pgerr.QueryCanceled)
	wantErr(t, MapError(context.DeadlineExceeded), pgerr.QueryCanceled)
	pe := pgerr.New(pgerr.DivisionByZero, "x")
	if MapError(pe) != pe {
		t.Errorf("a *pgerr.Error must pass through unchanged")
	}
	wantErr(t, MapError(errors.New("boom")), pgerr.InternalError)
}

func TestRowsCloseAfterFailedNext(t *testing.T) {
	f := open(t)
	// The callback fails on the second row, so Query succeeds and Next fails.
	rows, err := f.db.Writer().Query(context.Background(), "SELECT CASE WHEN x=2 THEN pgv(2) ELSE x END FROM (SELECT 1 AS x UNION ALL SELECT 2)")
	if err != nil {
		t.Fatal(err)
	}
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		t.Fatal(err)
	}
	err = rows.Next(dest)
	wantErr(t, err, pgerr.DivisionByZero)
	if err := rows.Close(); err != nil {
		t.Errorf("Close after the failed Next re-reported %v", err)
	}
}

// A cancellation cause that is a *pgerr.Error comes back as is, from the
// callback path (CancelErr) and from the SQLite interrupt path.
func TestCancelCauseReturned(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	cause := pgerr.New(pgerr.LockNotAvailable, "canceling statement due to lock timeout")
	for name, q := range map[string]string{
		"callback":  "SELECT pgv(7)",
		"interrupt": "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<1000000000) SELECT count(*) FROM c",
	} {
		ctx, cancel := context.WithCancelCause(context.Background())
		time.AfterFunc(50*time.Millisecond, func() { cancel(cause) })
		_, err := queryAll2(ctx, w, q)
		if pe := wantErr(t, err, pgerr.LockNotAvailable); pe != cause {
			t.Errorf("%s: err = %v, want the cause itself", name, err)
		}
	}
}

// Conn.fail returns a *ConstraintError for each extended constraint code; errors.As still finds the
// mapped *pgerr.Error through it.
func TestConstraintOf(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE cp(id INTEGER PRIMARY KEY)")
	exec(t, w, "CREATE TABLE cc(a INTEGER NOT NULL, b INTEGER UNIQUE, c INTEGER CHECK (c > 0), d INTEGER PRIMARY KEY, p INTEGER REFERENCES cp(id) ON DELETE RESTRICT)")
	exec(t, w, "CREATE TABLE ck(k TEXT PRIMARY KEY)")
	exec(t, w, "INSERT INTO cp VALUES (1)")
	exec(t, w, "INSERT INTO cc VALUES (1, 1, 1, 1, 1)")
	exec(t, w, "INSERT INTO ck VALUES ('x')")
	for _, c := range []struct {
		sql      string
		code     int
		sqlstate string
		text     string
	}{
		{"INSERT INTO cc VALUES (NULL, 2, 1, 2, 1)", 1299, pgerr.NotNullViolation, "NOT NULL constraint failed: cc.a"},
		{"INSERT INTO cc VALUES (1, 2, 0, 2, 1)", 275, pgerr.CheckViolation, "CHECK constraint failed: c > 0"},
		{"INSERT INTO cc VALUES (1, 1, 1, 2, 1)", 2067, pgerr.UniqueViolation, "UNIQUE constraint failed: cc.b"},
		{"INSERT INTO ck VALUES ('x')", 1555, pgerr.UniqueViolation, "UNIQUE constraint failed: ck.k"},
		{"INSERT INTO cc VALUES (1, 2, 1, 2, 99)", 787, pgerr.ForeignKeyViolation, "FOREIGN KEY constraint failed"},
		{"DELETE FROM cp", 1811, pgerr.RestrictViolation, "FOREIGN KEY constraint failed"},
	} {
		_, err := w.Exec(context.Background(), c.sql)
		var ce *ConstraintError
		if !errors.As(err, &ce) {
			t.Errorf("%s: err = %v (%T), want *ConstraintError", c.sql, err, err)
			continue
		}
		if ce.Code != c.code || ce.Text != c.text || ce.Err == nil || ce.Error() != ce.Err.Error() {
			t.Errorf("%s: Code %d, Text %q, Err %v, want code %d, text %q", c.sql, ce.Code, ce.Text, ce.Err, c.code, c.text)
		}
		wantErr(t, err, c.sqlstate)
		if got := MapError(err); got != ce.Err {
			t.Errorf("%s: MapError = %v, want the wrapped error", c.sql, got)
		}
	}
	// An error that is no constraint is not wrapped.
	_, err := w.Exec(context.Background(), "SELECT * FROM missing")
	var ce *ConstraintError
	if errors.As(err, &ce) {
		t.Errorf("missing table: got %v, want no ConstraintError", ce)
	}
}

// U7 and U12 of WP2.6 Part F: PRAGMA defer_foreign_keys=ON keeps the violation of a statement for COMMIT, survives
// ROLLBACK TO of a savepoint (which takes the row and its violation back), and OFF drops the violations that are
// pending. A COMMIT that fails on one leaves the transaction open.
func TestDeferForeignKeys(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	ctx := context.Background()
	exec(t, w, "CREATE TABLE dfp(id INTEGER PRIMARY KEY)")
	exec(t, w, "CREATE TABLE dfc(p INTEGER REFERENCES dfp(id))")
	exec(t, w, "BEGIN")
	exec(t, w, "PRAGMA defer_foreign_keys=ON")
	exec(t, w, "SAVEPOINT s")
	exec(t, w, "INSERT INTO dfc VALUES (9)")
	exec(t, w, "ROLLBACK TO s")
	exec(t, w, "RELEASE s")
	exec(t, w, "COMMIT") // the rolled-back violation is not counted any more

	exec(t, w, "BEGIN")
	exec(t, w, "PRAGMA defer_foreign_keys=ON")
	exec(t, w, "INSERT INTO dfc VALUES (9)")
	_, err := w.Exec(ctx, "COMMIT")
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Code != 787 {
		t.Fatalf("COMMIT with a pending violation: %v, want a 787 ConstraintError", err)
	}
	if !w.InTransaction() {
		t.Fatal("the transaction ended with the failed COMMIT")
	}
	exec(t, w, "ROLLBACK")

	exec(t, w, "BEGIN")
	exec(t, w, "PRAGMA defer_foreign_keys=ON")
	exec(t, w, "INSERT INTO dfc VALUES (9)")
	exec(t, w, "PRAGMA defer_foreign_keys=OFF")
	exec(t, w, "COMMIT") // OFF dropped the violation
	exec(t, w, "DELETE FROM dfc")
}

// An error of SQLite that is not the client's mistake says that it comes from pqlite, without SQLite's error class
// and result code.
func TestErrorSQLiteLeaksNamePqlite(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	_, err := queryAll(w, "SELECT * FROM missing")
	pe := wantErr(t, err, pgerr.InternalError)
	if pe.Message != "pqlite internal error: no such table: missing" || pe.Hint == "" {
		t.Errorf("no such table: %q, hint %q", pe.Message, pe.Hint)
	}
	_, err = queryAll(w, "SELECT nosuchfn(1)")
	pe = wantErr(t, err, pgerr.InternalError)
	if pe.Message != "pqlite internal error: no such function: nosuchfn" {
		t.Errorf("no such function: %q", pe.Message)
	}
	// A function that SQLite cannot rely on in an index is a feature that pqlite lacks.
	exec(t, w, "CREATE TABLE nd(a INTEGER)")
	_, err = w.Exec(context.Background(), "CREATE INDEX nd_i ON nd (pgv(1, a))")
	pe = wantErr(t, err, pgerr.FeatureNotSupported)
	if want := "a function that SQLite cannot treat as deterministic in index expressions is not supported in pqlite yet"; pe.Message != want {
		t.Errorf("non-deterministic: %q, want %q", pe.Message, want)
	}
	// A limit of SQLite is a limit of pqlite.
	_, err = queryAll(w, "SELECT 1"+strings.Repeat(" UNION ALL SELECT 1", 600))
	pe = wantErr(t, err, pgerr.ProgramLimitExceeded)
	if pe.Message != "pqlite limit exceeded: too many terms in compound SELECT" {
		t.Errorf("compound select: %q", pe.Message)
	}
}

// A Go error that is neither SQLite's nor a PostgreSQL error says that pqlite raised it.
func TestMapErrorGoErrorNamesPqlite(t *testing.T) {
	pe := MapError(errors.New("plain go error"))
	if pe.Code != pgerr.InternalError || pe.Message != "pqlite internal error: plain go error" || pe.Hint == "" {
		t.Errorf("a Go error became %s %q hint %q", pe.Code, pe.Message, pe.Hint)
	}
}

// pqlite_partcheck(cond) is the test of the partition constraint of a row that a statement writes through a partition: a
// false condition stops the statement as a CHECK constraint does (a ConstraintError, so that the replay of the statement
// diagnoses the row), a true or NULL one lets the row pass, and the rows before the failing one are rolled back.
func TestPartCheck(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	ctx := context.Background()
	exec(t, w, "CREATE TABLE pc(a INTEGER)")
	exec(t, w, "INSERT INTO pc SELECT column1 FROM (VALUES (1), (2), (3)) WHERE pqlite_partcheck(column1 > 0) AND pqlite_partcheck(NULL)")
	_, err := w.Exec(ctx, "INSERT INTO pc SELECT column1 + 10 FROM (VALUES (1), (2), (3)) WHERE pqlite_partcheck(column1 < 3)")
	var ce *ConstraintError
	if !errors.As(err, &ce) || ce.Code != 275 {
		t.Fatalf("a false condition: %v (%T), want a 275 ConstraintError", err, err)
	}
	wantErr(t, err, pgerr.CheckViolation)
	rows, err := w.Query(ctx, "SELECT count(*) FROM pc")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil || dest[0] != int64(3) {
		t.Fatalf("rows after the failed statement: %v, %v, want 3", dest[0], err)
	}
}
