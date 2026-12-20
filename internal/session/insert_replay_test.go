package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// diagnosed runs the INSERT sql, which must fail, and returns the error that the client gets.
func diagnosed(t *testing.T, s *Session, sql string) *pgerr.Error {
	t.Helper()
	c, err := run(s, sql)
	if err == nil {
		t.Fatalf("%s: no error", sql)
	}
	if len(c.sets) != 0 || len(c.tags) != 0 {
		t.Errorf("%s: the failed statement sent %d sets and tags %v", sql, len(c.sets), c.tags)
	}
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		t.Fatalf("%s: error %v (%T) is no *pgerr.Error", sql, err, err)
	}
	return pe
}

// A failed INSERT replays row by row and reports the PostgreSQL error, for every form of INSERT.
func TestReplayInsertForms(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rf_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0) DEFAULT 1)")
	mustRun(t, s, "CREATE TABLE rf_src (a integer, b text, c integer)")
	mustRun(t, s, "INSERT INTO rf_src VALUES (10, 'x', 1), (11, NULL, 1), (12, 'z', 1)")
	mustRun(t, s, "CREATE TABLE rf_d (a integer NOT NULL, b integer CHECK (b > 0) DEFAULT -1)")
	mustRun(t, s, "INSERT INTO rf_t VALUES (1, 'one', 1)")
	for _, c := range []struct{ sql, code, msg, detail string }{
		{"INSERT INTO rf_t VALUES (2, NULL, 1)", pgerr.NotNullViolation,
			`null value in column "b" of relation "rf_t" violates not-null constraint`, "Failing row contains (2, null, 1)."},
		{"INSERT INTO rf_t (a, b) VALUES (2, 'x'), (3, NULL)", pgerr.NotNullViolation,
			`null value in column "b" of relation "rf_t" violates not-null constraint`, "Failing row contains (3, null, 1)."},
		{"INSERT INTO rf_t VALUES (1, 'dup', 1)", pgerr.UniqueViolation,
			`duplicate key value violates unique constraint "rf_t_pkey"`, "Key (a)=(1) already exists."},
		{"INSERT INTO rf_t VALUES (5, 'p', 1), (5, 'q', 1)", pgerr.UniqueViolation,
			`duplicate key value violates unique constraint "rf_t_pkey"`, "Key (a)=(5) already exists."},
		{"INSERT INTO rf_t SELECT a, b, c FROM rf_src", pgerr.NotNullViolation,
			`null value in column "b" of relation "rf_t" violates not-null constraint`, "Failing row contains (11, null, 1)."},
		{"INSERT INTO rf_t SELECT a - 9, b || '!', c - 1 FROM rf_src", pgerr.CheckViolation,
			`new row for relation "rf_t" violates check constraint "rf_t_c_check"`, "Failing row contains (1, x!, 0)."},
		{"INSERT INTO rf_d DEFAULT VALUES", pgerr.NotNullViolation,
			`null value in column "a" of relation "rf_d" violates not-null constraint`, "Failing row contains (null, -1)."},
		{"INSERT INTO rf_d (a) VALUES (1)", pgerr.CheckViolation,
			`new row for relation "rf_d" violates check constraint "rf_d_b_check"`, "Failing row contains (1, -1)."},
		// The source reads the target: the rows are read before the first is inserted.
		{"INSERT INTO rf_t SELECT a, b, c FROM rf_t", pgerr.UniqueViolation,
			`duplicate key value violates unique constraint "rf_t_pkey"`, "Key (a)=(1) already exists."},
		{"INSERT INTO rf_t SELECT a + 1, b, c FROM rf_t UNION ALL SELECT a + 1, NULL, 1 FROM rf_t", pgerr.NotNullViolation,
			`null value in column "b" of relation "rf_t" violates not-null constraint`, "Failing row contains (2, null, 1)."},
	} {
		pe := diagnosed(t, s, c.sql)
		if pe.Code != c.code || pe.Message != c.msg || pe.Detail != c.detail {
			t.Errorf("%s:\n got %s %q DETAIL %q\nwant %s %q DETAIL %q", c.sql, pe.Code, pe.Message, pe.Detail, c.code, c.msg, c.detail)
		}
	}
	if got := mustRun(t, s, "SELECT count(*) FROM rf_t").sets[0].rows[0][0]; got != "1" {
		t.Errorf("rf_t has %s rows after the failed statements, want 1", got)
	}
}

// A failed INSERT ... RETURNING sends no row, from the statement or from the replay.
func TestReplayReturningSendsNothing(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rr_t (a integer PRIMARY KEY, b integer CHECK (b > 0))")
	pe := diagnosed(t, s, "INSERT INTO rr_t VALUES (1, 1), (2, 0), (3, 3) RETURNING a, b")
	if pe.Code != pgerr.CheckViolation || pe.Detail != "Failing row contains (2, 0)." {
		t.Errorf("error %s %q DETAIL %q, want 23514 with the row (2, 0)", pe.Code, pe.Message, pe.Detail)
	}
}

// A row that refers to a later row of the same statement is no failure of its own: the replay defers the
// foreign keys, and the unique violation of the third row is what PostgreSQL reports.
func TestReplayDefersForeignKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rd_t (id integer PRIMARY KEY, parent integer REFERENCES rd_t, u integer UNIQUE)")
	pe := diagnosed(t, s, "INSERT INTO rd_t VALUES (1, 2, 1), (2, NULL, 2), (3, NULL, 2)")
	if pe.Code != pgerr.UniqueViolation || pe.Detail != "Key (u)=(2) already exists." {
		t.Errorf("error %s %q DETAIL %q, want 23505 for u = 2", pe.Code, pe.Message, pe.Detail)
	}
	mustRun(t, s, "INSERT INTO rd_t VALUES (1, 2, 1), (2, NULL, 2)")
}

// PostgreSQL draws the default of every row up to the failing one, and gives nothing back: after a three-row
// INSERT whose third row fails, currval is 3 and the next INSERT gets 4. The Go state of the sequence is what
// the replay drew, and abortWrite writes it into the row that the rollback has undone.
func TestReplayKeepsSerial(t *testing.T) {
	for _, block := range []bool{false, true} {
		s := open(t, nil)
		mustRun(t, s, "CREATE TABLE rk_t (id serial PRIMARY KEY, n integer CHECK (n > 0))")
		if block {
			mustRun(t, s, "BEGIN")
		}
		pe := diagnosed(t, s, "INSERT INTO rk_t (n) VALUES (1), (2), (-3)")
		if pe.Code != pgerr.CheckViolation || pe.Detail != "Failing row contains (3, -3)." {
			t.Errorf("block=%v: error %s %q DETAIL %q, want 23514 with the row (3, -3)", block, pe.Code, pe.Message, pe.Detail)
		}
		if block {
			mustRun(t, s, "ROLLBACK")
		}
		if got := mustRun(t, s, "SELECT currval('rk_t_id_seq')").sets[0].rows[0][0]; got != "3" {
			t.Errorf("block=%v: currval %s after the failure, want 3", block, got)
		}
		mustRun(t, s, "INSERT INTO rk_t (n) VALUES (4)")
		if got := mustRun(t, s, "SELECT id, n FROM rk_t").sets[0].rows; len(got) != 1 || got[0][0] != "4" {
			t.Errorf("block=%v: rows %v after the next INSERT, want one row with id 4", block, got)
		}
		// The sequence row, which the session writes again, agrees with the session.
		if got := mustRun(t, s, "SELECT last_value, is_called FROM rk_t_id_seq").sets[0].rows[0]; got[0] != "4" || got[1] != "t" {
			t.Errorf("block=%v: the sequence row is %v, want 4, t", block, got)
		}
	}
}

// A failure of the third row of a statement fed by a SELECT draws for the rows that the replay evaluated, up to
// and including the failing one: a source that the replay streams is not read past it.
func TestReplayDrawsUpToTheFailingRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rs_t (id serial, n integer CHECK (n > 0))")
	mustRun(t, s, "CREATE TABLE rs_src (n integer)")
	mustRun(t, s, "INSERT INTO rs_src VALUES (1), (2), (0), (4), (5), (6)")
	diagnosed(t, s, "INSERT INTO rs_t (n) SELECT n FROM rs_src")
	if got := mustRun(t, s, "SELECT currval('rs_t_id_seq')").sets[0].rows[0][0]; got != "3" {
		t.Errorf("currval %s after the failure, want 3", got)
	}
}

// The DEFAULTs of a multi-row VALUES list are drawn inside the list, which the replay reads one row at a time too.
func TestReplayDrawsInValues(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rv_t (id serial, n integer CHECK (n > 0))")
	diagnosed(t, s, "INSERT INTO rv_t VALUES (DEFAULT, 5), (DEFAULT, -1), (DEFAULT, 6), (DEFAULT, 7)")
	if got := mustRun(t, s, "SELECT currval('rv_t_id_seq')").sets[0].rows[0][0]; got != "2" {
		t.Errorf("currval %s after the failure, want 2", got)
	}
}

// The replay ends with a rollback to the statement's savepoint: the statements before it in the block stay,
// its own rows and temporary tables are gone, and no savepoint is left, all before fail() ends the block.
func TestReplayInTransaction(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ri_t (a integer PRIMARY KEY, b integer CHECK (b > 0))")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO ri_t VALUES (1, 1), (2, 2)")
	stmts, err := parser.Parse("INSERT INTO ri_t VALUES (3, 3), (4, 0), (5, 5)")
	if err != nil || len(stmts) != 1 {
		t.Fatalf("parse: %d statements, %v", len(stmts), err)
	}
	s.startWait()
	_, err = s.exec(ctx, stmt{"", 0, stmts[0].Node}, true, &capture{})
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.CheckViolation || pe.Detail != "Failing row contains (4, 0)." {
		t.Fatalf("error %v, want 23514 with the row (4, 0)", err)
	}
	conn := s.write.Conn
	count := func(sql string) string {
		t.Helper()
		rows, err := conn.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(dest[0])
	}
	cl, err := s.ctx.Snapshot.ClassByName(ctx, "ri_t", 2200)
	if err != nil || cl == nil {
		t.Fatalf("table ri_t: %v", err)
	}
	if got := count("SELECT group_concat(c1) FROM (SELECT c1 FROM " + catalog.PhysTable(cl) + " ORDER BY c1)"); got != "1,2" {
		t.Errorf("rows of the block after the replay: %q, want 1,2", got)
	}
	if got := count("SELECT count(*) FROM sqlite_temp_master WHERE name LIKE 'pqlite_%'"); got != "0" {
		t.Errorf("%s temporary tables of the replay are left", got)
	}
	if _, err := conn.Exec(ctx, "RELEASE pqlite_s"); err == nil || !strings.Contains(err.Error(), "no such savepoint") {
		t.Errorf("RELEASE pqlite_s after the replay: %v, want no such savepoint", err)
	}
	s.fail()
}

// Every constraint code of SQLite is replayed, and a foreign key that SQLite finds at the end of the statement is told
// apart, since the replay then runs to its end.
func TestReplayedConstraintCodes(t *testing.T) {
	for _, c := range []struct {
		code int
		fk   bool
	}{{275, false}, {1299, false}, {1555, false}, {2067, false}, {787, true}, {1811, false}} {
		err := &sqlitex.ConstraintError{Code: c.code, Err: pgerr.New(pgerr.IntegrityConstraintViolation, "x")}
		if fk, ok := replayable(err); !ok || fk != c.fk {
			t.Errorf("code %d: replayable (%v, %v), want (%v, true)", c.code, fk, ok, c.fk)
		}
	}
	if _, ok := replayable(pgerr.New(pgerr.IntegrityConstraintViolation, "x")); ok {
		t.Error("an error that is no ConstraintError is replayable")
	}
}

// If the replay cannot start (here the savepoint fails on a cancelled context), no row has been evaluated: the
// sequences keep what the statement drew and the caller gets the statement's error.
func TestReplaySetupFailureKeepsSequences(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE rsf_seq")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SELECT 1 FROM (VALUES (1)) v WHERE false")
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	mark := s.seqMark()
	mustRun(t, s, "SELECT nextval('rsf_seq')")
	if len(s.seqs) != 1 {
		t.Fatalf("%d sequences in the session, want 1", len(s.seqs))
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	orig := errors.New("the statement's error")
	got := s.replayDML(cancelled, s.write.Conn, &pgfunc.Ctx{}, &rewrite.Replay{}, nil, mark, nil, false, orig, nil)
	if got != orig {
		t.Errorf("replayDML returned %v, want the statement's error", got)
	}
	if len(s.seqs) != 1 {
		t.Errorf("the session has %d sequences after the failed setup, want the 1 the statement drew", len(s.seqs))
	}
	s.fail()
}
