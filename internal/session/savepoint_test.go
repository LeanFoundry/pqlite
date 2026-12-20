package session

import (
	"context"
	"strings"
	"testing"
)

// rowsJoined is the rows of a query as one string, for the table tx_sp of these tests.
func rowsJoined(t *testing.T, s *Session, sql string) string {
	t.Helper()
	return strings.Join(rowsOf(t, s, sql), ";")
}

const savepointRowsSQL = "SELECT id, note FROM tx_sp ORDER BY id"

// openSP opens a session with the table tx_sp of tests/golden/tx/savepoint.sql.
func openSP(t *testing.T) *Session {
	t.Helper()
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE tx_sp (id int, note text)")
	return s
}

// wantRows checks the rows of tx_sp.
func wantRows(t *testing.T, s *Session, want string) {
	t.Helper()
	if got := rowsJoined(t, s, savepointRowsSQL); got != want {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// runAll runs each statement as its own query string and fails the test on an error.
func runAll(t *testing.T, s *Session, stmts ...string) {
	t.Helper()
	for _, sql := range stmts {
		mustRun(t, s, sql)
	}
}

// ROLLBACK TO undoes the later work and keeps the earlier work and the savepoint (xact.c:4610-4699).
func TestSavepointRollbackTo(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "INSERT INTO tx_sp VALUES (1, 'before')", "SAVEPOINT s1", "INSERT INTO tx_sp VALUES (2, 'undone')")
	wantRows(t, s, "1|before;2|undone")
	c := mustRun(t, s, "ROLLBACK TO s1")
	if len(c.tags) != 1 || c.tags[0] != "ROLLBACK" {
		t.Errorf("ROLLBACK TO answered %v, want ROLLBACK", c.tags)
	}
	wantRows(t, s, "1|before")
	runAll(t, s, "INSERT INTO tx_sp VALUES (3, 'after')")
	// The savepoint is still there, and again.
	runAll(t, s, "ROLLBACK TO s1")
	wantRows(t, s, "1|before")
	runAll(t, s, "INSERT INTO tx_sp VALUES (3, 'after')", "COMMIT")
	wantRows(t, s, "1|before;3|after")
}

// SAVEPOINT and RELEASE answer with their own tags.
func TestSavepointTags(t *testing.T) {
	s := openSP(t)
	mustRun(t, s, "BEGIN")
	for _, c := range []struct{ sql, tag string }{
		{"SAVEPOINT a", "SAVEPOINT"}, {"RELEASE a", "RELEASE"}, {"SAVEPOINT a", "SAVEPOINT"}, {"RELEASE SAVEPOINT a", "RELEASE"},
		{"SAVEPOINT a", "SAVEPOINT"}, {"ROLLBACK TO SAVEPOINT a", "ROLLBACK"},
	} {
		if got := mustRun(t, s, c.sql).tags; len(got) != 1 || got[0] != c.tag {
			t.Errorf("%s answered %v, want %s", c.sql, got, c.tag)
		}
	}
	mustRun(t, s, "ROLLBACK")
}

// ROLLBACK TO an outer savepoint ends the inner ones, and ROLLBACK TO an inner one keeps the outer ones.
func TestSavepointNested(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "INSERT INTO tx_sp VALUES (1, 'base')", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (2, 'in a')",
		"SAVEPOINT b", "INSERT INTO tx_sp VALUES (3, 'in b')", "SAVEPOINT c", "INSERT INTO tx_sp VALUES (4, 'in c')")
	runAll(t, s, "ROLLBACK TO c")
	wantRows(t, s, "1|base;2|in a;3|in b")
	runAll(t, s, "ROLLBACK TO b")
	wantRows(t, s, "1|base;2|in a")
	runAll(t, s, "ROLLBACK TO a")
	wantRows(t, s, "1|base")
	runAll(t, s, "SAVEPOINT b", "SAVEPOINT c", "ROLLBACK TO a")
	_, err := run(s, "ROLLBACK TO b")
	wantErr(t, err, "3B001", `savepoint "b" does not exist`)
	if s.TxStatus() != 'E' {
		t.Errorf("status %c after an unknown savepoint, want E", s.TxStatus())
	}
	runAll(t, s, "ROLLBACK TO a")
	wantRows(t, s, "1|base")
	runAll(t, s, "COMMIT")
	wantRows(t, s, "1|base")
}

// A duplicate name is allowed, and ROLLBACK TO and RELEASE use the innermost one (xact.c:4392-4468).
func TestSavepointDuplicateNames(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "INSERT INTO tx_sp VALUES (1, 'base')", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (2, 'outer a')",
		"SAVEPOINT a", "INSERT INTO tx_sp VALUES (3, 'inner a')", "ROLLBACK TO a")
	wantRows(t, s, "1|base;2|outer a")
	runAll(t, s, "INSERT INTO tx_sp VALUES (4, 'after inner')", "RELEASE a")
	wantRows(t, s, "1|base;2|outer a;4|after inner")
	runAll(t, s, "ROLLBACK TO a")
	wantRows(t, s, "1|base")
	runAll(t, s, "COMMIT")
	wantRows(t, s, "1|base")
}

// RELEASE of an outer name ends every level up to it and keeps the work (xact.c:4500-4576); of an inner one it
// leaves the outer.
func TestSavepointRelease(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (1, 'in a')", "SAVEPOINT b", "INSERT INTO tx_sp VALUES (2, 'in b')", "RELEASE a")
	wantRows(t, s, "1|in a;2|in b")
	_, err := run(s, "ROLLBACK TO b")
	wantErr(t, err, "3B001", `savepoint "b" does not exist`)
	runAll(t, s, "ROLLBACK")
	wantRows(t, s, "")

	runAll(t, s, "BEGIN", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (1, 'in a')", "SAVEPOINT b", "INSERT INTO tx_sp VALUES (2, 'in b')",
		"RELEASE SAVEPOINT b", "ROLLBACK TO SAVEPOINT a")
	wantRows(t, s, "")
	runAll(t, s, "COMMIT")

	// The work of a released savepoint commits with the block.
	runAll(t, s, "BEGIN", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (1, 'in a')", "SAVEPOINT b", "INSERT INTO tx_sp VALUES (2, 'in b')", "RELEASE a", "COMMIT")
	wantRows(t, s, "1|in a;2|in b")
}

// UPDATE and DELETE are undone too.
func TestSavepointUpdateDelete(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "INSERT INTO tx_sp VALUES (1, 'one'), (2, 'two')", "BEGIN", "SAVEPOINT a",
		"UPDATE tx_sp SET note = 'changed' WHERE id = 1", "DELETE FROM tx_sp WHERE id = 2")
	wantRows(t, s, "1|changed")
	runAll(t, s, "ROLLBACK TO a")
	wantRows(t, s, "1|one;2|two")
	runAll(t, s, "COMMIT")
}

// COMMIT keeps all the work, and ROLLBACK undoes all of it, whatever savepoints are open (xact.c:4111-4153).
func TestSavepointEndOfBlock(t *testing.T) {
	s := openSP(t)
	body := []string{"BEGIN", "INSERT INTO tx_sp VALUES (1, 'base')", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (2, 'in a')",
		"SAVEPOINT b", "INSERT INTO tx_sp VALUES (3, 'in b')"}
	runAll(t, s, body...)
	runAll(t, s, "COMMIT")
	wantRows(t, s, "1|base;2|in a;3|in b")
	runAll(t, s, "DELETE FROM tx_sp")
	runAll(t, s, body...)
	runAll(t, s, "ROLLBACK")
	wantRows(t, s, "")
	if s.write != nil || len(s.frames) != 0 {
		t.Errorf("after the block: writer held %v, savepoints %d", s.write != nil, len(s.frames))
	}
	// A new block starts with no savepoint.
	runAll(t, s, "BEGIN")
	_, err := run(s, "ROLLBACK TO a")
	wantErr(t, err, "3B001", `savepoint "a" does not exist`)
	runAll(t, s, "ROLLBACK")
}

// Outside a block the three statements are 25P01, in an implicit block of several statements too, and the
// session stays usable (xact.c:3744-3767).
func TestSavepointOutsideBlock(t *testing.T) {
	s := openSP(t)
	for _, c := range []struct{ sql, msg string }{
		{"SAVEPOINT a", "SAVEPOINT can only be used in transaction blocks"},
		{"RELEASE a", "RELEASE SAVEPOINT can only be used in transaction blocks"},
		{"RELEASE SAVEPOINT a", "RELEASE SAVEPOINT can only be used in transaction blocks"},
		{"ROLLBACK TO a", "ROLLBACK TO SAVEPOINT can only be used in transaction blocks"},
		{"ROLLBACK TO SAVEPOINT a", "ROLLBACK TO SAVEPOINT can only be used in transaction blocks"},
		{"SELECT 1 AS one; SAVEPOINT a", "SAVEPOINT can only be used in transaction blocks"},
		{"INSERT INTO tx_sp VALUES (1, 'x'); RELEASE a", "RELEASE SAVEPOINT can only be used in transaction blocks"},
		{"SELECT 1 AS one; ROLLBACK TO a", "ROLLBACK TO SAVEPOINT can only be used in transaction blocks"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, "25P01", c.msg)
		if s.TxStatus() != 'I' {
			t.Errorf("%s: status %c, want I", c.sql, s.TxStatus())
		}
	}
	wantRows(t, s, "") // the implicit transaction of the INSERT was rolled back
}

// An unknown name is 3B001, and it fails the block (xact.c:4500-4576, 4610-4699).
func TestSavepointUnknown(t *testing.T) {
	s := openSP(t)
	for _, c := range [][]string{
		{"BEGIN", "RELEASE nope"},
		{"BEGIN", "ROLLBACK TO nope"},
		{"BEGIN", "SAVEPOINT a", "RELEASE a", "RELEASE a"},
		{"BEGIN", "SAVEPOINT a", "RELEASE a", "ROLLBACK TO a"},
	} {
		for _, sql := range c[:len(c)-1] {
			mustRun(t, s, sql)
		}
		name := "nope"
		if len(c) > 2 {
			name = "a"
		}
		_, err := run(s, c[len(c)-1])
		wantErr(t, err, "3B001", `savepoint "`+name+`" does not exist`)
		if s.TxStatus() != 'E' {
			t.Errorf("%v: status %c, want E", c, s.TxStatus())
		}
		mustRun(t, s, "ROLLBACK")
	}
}

// Names fold to lower case unless quoted.
func TestSavepointNameFolding(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "SAVEPOINT Fold", "ROLLBACK TO fold", "RELEASE FOLD", "COMMIT")
	runAll(t, s, "BEGIN", `SAVEPOINT "Quoted"`)
	_, err := run(s, "ROLLBACK TO quoted")
	wantErr(t, err, "3B001", `savepoint "quoted" does not exist`)
	runAll(t, s, `ROLLBACK TO "Quoted"`, `RELEASE "Quoted"`, "COMMIT")
}

// A savepoint before the first write is only noted: no writer is taken until the first write, and then
// ROLLBACK TO the savepoint undoes what that write did (D1, D2). A read-only block never takes the writer.
func TestSavepointPending(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "SAVEPOINT a", "SAVEPOINT b", "SELECT 1")
	if s.write != nil {
		t.Fatal("SAVEPOINT took the writer")
	}
	runAll(t, s, "INSERT INTO tx_sp VALUES (1, 'in b')")
	if s.write == nil {
		t.Fatal("INSERT did not take the writer")
	}
	runAll(t, s, "ROLLBACK TO b")
	wantRows(t, s, "")
	runAll(t, s, "INSERT INTO tx_sp VALUES (2, 'again')", "ROLLBACK TO a")
	wantRows(t, s, "")
	runAll(t, s, "INSERT INTO tx_sp VALUES (3, 'kept')", "RELEASE a", "COMMIT")
	wantRows(t, s, "3|kept")

	// Released before the writer is taken: nothing to undo.
	runAll(t, s, "BEGIN", "SAVEPOINT a", "RELEASE a", "INSERT INTO tx_sp VALUES (4, 'x')")
	_, err := run(s, "ROLLBACK TO a")
	wantErr(t, err, "3B001", `savepoint "a" does not exist`)
	runAll(t, s, "ROLLBACK")

	runAll(t, s, "INSERT INTO tx_sp VALUES (1, 'one')", "BEGIN READ ONLY", "SAVEPOINT a")
	wantRows(t, s, "1|one;3|kept")
	runAll(t, s, "ROLLBACK TO a", "SAVEPOINT b", "RELEASE a")
	if s.write != nil {
		t.Error("a read-only block took the writer")
	}
	runAll(t, s, "COMMIT")
}

// The failed INSERT of a read-only block fails the block, and ROLLBACK TO recovers it without a writer.
func TestSavepointReadOnlyRecovers(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "INSERT INTO tx_sp VALUES (1, 'one')", "BEGIN READ ONLY", "SAVEPOINT a")
	_, err := run(s, "INSERT INTO tx_sp VALUES (2, 'refused')")
	wantErr(t, err, "25006", "cannot execute INSERT in a read-only transaction")
	runAll(t, s, "ROLLBACK TO a")
	wantRows(t, s, "1|one")
	if got := show(t, s, "transaction_read_only"); got != "on" {
		t.Errorf("transaction_read_only %q, want on", got)
	}
	runAll(t, s, "COMMIT")
}

// A savepoint taken after the first write is made in SQLite at once.
func TestSavepointOnWriter(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "INSERT INTO tx_sp VALUES (1, 'one')", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (2, 'two')", "SAVEPOINT b", "INSERT INTO tx_sp VALUES (3, 'three')")
	if s.write == nil || !s.write.Conn.InTransaction() {
		t.Fatal("no writer")
	}
	runAll(t, s, "ROLLBACK TO a", "RELEASE a")
	wantRows(t, s, "1|one")
	runAll(t, s, "COMMIT")
	wantRows(t, s, "1|one")
}

// transaction_read_only goes back to the value of the savepoint at ROLLBACK TO and at RELEASE (xact.c:5222, 5392).
func TestSavepointRestoresReadOnly(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "SAVEPOINT a", "SET TRANSACTION READ ONLY")
	if got := show(t, s, "transaction_read_only"); got != "on" {
		t.Fatalf("transaction_read_only %q, want on", got)
	}
	runAll(t, s, "ROLLBACK TO a")
	if got := show(t, s, "transaction_read_only"); got != "off" {
		t.Errorf("after ROLLBACK TO: %q, want off", got)
	}
	runAll(t, s, "INSERT INTO tx_sp VALUES (1, 'writes again')", "SET TRANSACTION READ ONLY", "SAVEPOINT b", "RELEASE b")
	if got := show(t, s, "transaction_read_only"); got != "on" {
		t.Errorf("after RELEASE: %q, want on", got)
	}
	runAll(t, s, "ROLLBACK")
}

// The hooks of the transaction settings refuse in a subtransaction what they refuse at depth > 0 (variable.c:551, 600, 630).
func TestSavepointModeHooks(t *testing.T) {
	for _, c := range []struct {
		begin, set, msg string
	}{
		{"BEGIN", "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE", "SET TRANSACTION ISOLATION LEVEL must not be called in a subtransaction"},
		{"BEGIN", "SET TRANSACTION DEFERRABLE", "SET TRANSACTION [NOT] DEFERRABLE cannot be called within a subtransaction"},
		{"BEGIN READ ONLY", "SET TRANSACTION READ WRITE", "cannot set transaction read-write mode inside a read-only transaction"},
	} {
		s := open(t, nil)
		runAll(t, s, c.begin, "SAVEPOINT a")
		_, err := run(s, c.set)
		wantErr(t, err, "25001", c.msg)
		runAll(t, s, "ROLLBACK TO a")
		// The same statement is fine at the top level.
		runAll(t, s, "RELEASE a")
		if c.begin == "BEGIN" {
			runAll(t, s, c.set)
		}
		runAll(t, s, "ROLLBACK")
	}
}

// DDL and savepoints: a table made in a savepoint is gone after ROLLBACK TO and stays after RELEASE.
func TestSavepointDDL(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_d3 (id int, note text)", "INSERT INTO tx_d3 VALUES (1, 'one')")
	runAll(t, s, "BEGIN", "SAVEPOINT a", "CREATE TABLE tx_d1 (id int, note text)", "INSERT INTO tx_d1 VALUES (1, 'one')")
	if got := rowsJoined(t, s, "SELECT id, note FROM tx_d1"); got != "1|one" {
		t.Errorf("tx_d1 %q", got)
	}
	runAll(t, s, "ROLLBACK TO a")
	_, err := run(s, "SELECT id, note FROM tx_d1")
	wantErr(t, err, "42P01", `relation "tx_d1" does not exist`)
	runAll(t, s, "ROLLBACK TO a", "CREATE TABLE tx_d1 (id int, note text)", "INSERT INTO tx_d1 VALUES (2, 'two')", "COMMIT")
	if got := rowsJoined(t, s, "SELECT id, note FROM tx_d1"); got != "2|two" {
		t.Errorf("tx_d1 after COMMIT %q", got)
	}

	runAll(t, s, "BEGIN", "SAVEPOINT a", "CREATE TABLE tx_d2 (id int)", "INSERT INTO tx_d2 VALUES (1)", "RELEASE a", "COMMIT")
	if got := rowsJoined(t, s, "SELECT id FROM tx_d2"); got != "1" {
		t.Errorf("tx_d2 %q", got)
	}
	runAll(t, s, "BEGIN", "SAVEPOINT a", "CREATE TABLE tx_d5 (id int)", "RELEASE a", "ROLLBACK")
	_, err = run(s, "SELECT id FROM tx_d5")
	wantErr(t, err, "42P01", `relation "tx_d5" does not exist`)

	runAll(t, s, "BEGIN", "SAVEPOINT a", "ALTER TABLE tx_d3 ADD COLUMN extra int")
	if got := rowsJoined(t, s, "SELECT id, note, extra FROM tx_d3"); got != "1|one|<null>" {
		t.Errorf("after ALTER: %q", got)
	}
	runAll(t, s, "ROLLBACK TO a")
	_, err = run(s, "SELECT id, note, extra FROM tx_d3")
	wantErr(t, err, "42703", `column "extra" does not exist`)
	runAll(t, s, "ROLLBACK TO a", "SAVEPOINT b", "DROP TABLE tx_d3")
	_, err = run(s, "SELECT id FROM tx_d3")
	wantErr(t, err, "42P01", `relation "tx_d3" does not exist`)
	runAll(t, s, "ROLLBACK TO b")
	if got := rowsJoined(t, s, "SELECT id, note FROM tx_d3"); got != "1|one" {
		t.Errorf("tx_d3 after the rolled back DROP: %q", got)
	}
	runAll(t, s, "COMMIT")

	// A table made before the savepoint stays.
	runAll(t, s, "BEGIN", "CREATE TABLE tx_d4 (id int)", "SAVEPOINT a", "INSERT INTO tx_d4 VALUES (1)", "ROLLBACK TO a")
	if got := rowsJoined(t, s, "SELECT id FROM tx_d4"); got != "" {
		t.Errorf("tx_d4 %q", got)
	}
	runAll(t, s, "COMMIT")
}

// nextval keeps counting across ROLLBACK TO and ROLLBACK (R37, D13): the rows that SQLite rolled back are
// written again.
func TestSavepointSequence(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE tx_d_seq")
	next := func(want string) {
		t.Helper()
		if got := rowsJoined(t, s, "SELECT nextval('tx_d_seq')"); got != want {
			t.Errorf("nextval %s, want %s", got, want)
		}
	}
	runAll(t, s, "BEGIN")
	next("1")
	runAll(t, s, "SAVEPOINT a")
	next("2")
	next("3")
	runAll(t, s, "ROLLBACK TO a")
	next("4")
	runAll(t, s, "COMMIT")
	next("5")
	runAll(t, s, "BEGIN")
	next("6")
	runAll(t, s, "ROLLBACK")
	next("7")
	runAll(t, s, "BEGIN", "SAVEPOINT a")
	next("8")
	runAll(t, s, "ROLLBACK TO a", "ROLLBACK")
	next("9")
	// A sequence made inside the savepoint goes away with it.
	runAll(t, s, "BEGIN", "SAVEPOINT a", "CREATE SEQUENCE tx_d_new")
	if got := rowsJoined(t, s, "SELECT nextval('tx_d_new')"); got != "1" {
		t.Errorf("new sequence %s", got)
	}
	runAll(t, s, "ROLLBACK TO a", "COMMIT")
	next("10")
	if _, err := run(s, "SELECT nextval('tx_d_new')"); err == nil {
		t.Error("the sequence of the rolled back savepoint exists")
	}
}

// An error with a savepoint keeps the transaction and its writer; without one the writer goes (D3). In both
// the block refuses every statement but its ends (postgres.c:2862-2871).
func TestFailedTxKeepsWriterOnlyWithSavepoints(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_ab (id int PRIMARY KEY, note text)", "INSERT INTO tx_ab VALUES (1, 'one')")
	runAll(t, s, "BEGIN", "INSERT INTO tx_ab VALUES (2, 'two')")
	_, err := run(s, "INSERT INTO tx_ab VALUES (1, 'duplicate')")
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
	if s.TxStatus() != 'E' || s.write != nil {
		t.Errorf("no savepoint: status %c, writer held %v, want E and false", s.TxStatus(), s.write != nil)
	}
	runAll(t, s, "ROLLBACK")

	runAll(t, s, "BEGIN", "INSERT INTO tx_ab VALUES (2, 'two')", "SAVEPOINT a")
	_, err = run(s, "INSERT INTO tx_ab VALUES (1, 'duplicate')")
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
	if s.TxStatus() != 'E' || s.write == nil {
		t.Errorf("with a savepoint: status %c, writer held %v, want E and true", s.TxStatus(), s.write != nil)
	}
	_, err = run(s, "SELECT 1")
	wantErr(t, err, "25P02", errFailedTxMsg)
	if s.write == nil {
		t.Error("a refused statement released the writer")
	}
	runAll(t, s, "ROLLBACK TO a")
	if s.TxStatus() != 'T' {
		t.Errorf("after ROLLBACK TO: status %c, want T", s.TxStatus())
	}
	runAll(t, s, "COMMIT")
	if got := rowsJoined(t, s, "SELECT id, note FROM tx_ab ORDER BY id"); got != "1|one;2|two" {
		t.Errorf("rows %q", got)
	}
}

// Every statement but ROLLBACK, COMMIT, PREPARE TRANSACTION and ROLLBACK TO gives 25P02 in a failed block.
func TestFailedTxRefuses(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_ab (id int PRIMARY KEY, note text)", "INSERT INTO tx_ab VALUES (1, 'one')")
	for _, withSavepoint := range []bool{false, true} {
		runAll(t, s, "BEGIN")
		if withSavepoint {
			runAll(t, s, "SAVEPOINT a")
		}
		_, err := run(s, "INSERT INTO tx_ab VALUES (1, 'duplicate')")
		wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
		for _, sql := range []string{"SELECT 1 AS one", "INSERT INTO tx_ab VALUES (2, 'two')", "SAVEPOINT x", "RELEASE a", "BEGIN",
			"SET work_mem = '8MB'", "SHOW work_mem", "CREATE TABLE tx_ab2 (id int)"} {
			_, err := run(s, sql)
			wantErr(t, err, "25P02", errFailedTxMsg)
			if s.TxStatus() != 'E' {
				t.Errorf("%s: status %c, want E", sql, s.TxStatus())
			}
		}
		runAll(t, s, "ROLLBACK")
	}
	if got := rowsJoined(t, s, "SELECT id, note FROM tx_ab ORDER BY id"); got != "1|one" {
		t.Errorf("rows %q", got)
	}
}

// ROLLBACK TO a name that does not exist in a failed block is 3B001 and the block stays failed (xact.c:4610).
func TestFailedTxRollbackToUnknown(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_ab (id int PRIMARY KEY, note text)", "INSERT INTO tx_ab VALUES (1, 'one')")
	for _, sp := range []string{"", "SAVEPOINT a"} {
		mustRun(t, s, "BEGIN")
		if sp != "" {
			mustRun(t, s, sp)
		}
		_, err := run(s, "INSERT INTO tx_ab VALUES (1, 'duplicate')")
		wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
		_, err = run(s, "ROLLBACK TO nope")
		wantErr(t, err, "3B001", `savepoint "nope" does not exist`)
		_, err = run(s, "SELECT 1")
		wantErr(t, err, "25P02", errFailedTxMsg)
		runAll(t, s, "ROLLBACK")
	}
}

// Two errors and two recoveries in one block, the earlier work staying (aborted.sql).
func TestFailedTxRecoveries(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_ab (id int PRIMARY KEY, note text)", "INSERT INTO tx_ab VALUES (1, 'one')")
	rows := func() string { return rowsJoined(t, s, "SELECT id, note FROM tx_ab ORDER BY id") }
	dup := func(id string) {
		t.Helper()
		_, err := run(s, "INSERT INTO tx_ab VALUES ("+id+", 'duplicate')")
		wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
	}
	runAll(t, s, "BEGIN", "SAVEPOINT a", "INSERT INTO tx_ab VALUES (2, 'two')")
	dup("1")
	runAll(t, s, "ROLLBACK TO a")
	if got := rows(); got != "1|one" {
		t.Errorf("after the first recovery: %q", got)
	}
	runAll(t, s, "INSERT INTO tx_ab VALUES (3, 'three')")
	dup("3")
	runAll(t, s, "ROLLBACK TO a")
	if got := rows(); got != "1|one" {
		t.Errorf("after the second recovery: %q", got)
	}
	runAll(t, s, "INSERT INTO tx_ab VALUES (4, 'four')", "COMMIT")
	if got := rows(); got != "1|one;4|four" {
		t.Errorf("after COMMIT: %q", got)
	}

	// An error at depth 2, rolled back to depth 1 and to depth 2.
	runAll(t, s, "DELETE FROM tx_ab WHERE id > 1", "BEGIN", "INSERT INTO tx_ab VALUES (2, 'two')", "SAVEPOINT a",
		"INSERT INTO tx_ab VALUES (3, 'three')", "SAVEPOINT b", "INSERT INTO tx_ab VALUES (4, 'four')")
	dup("1")
	runAll(t, s, "ROLLBACK TO a")
	if got := rows(); got != "1|one;2|two" {
		t.Errorf("after ROLLBACK TO a: %q", got)
	}
	runAll(t, s, "INSERT INTO tx_ab VALUES (5, 'five')", "COMMIT")
	if got := rows(); got != "1|one;2|two;5|five" {
		t.Errorf("after COMMIT: %q", got)
	}
	runAll(t, s, "DELETE FROM tx_ab WHERE id > 1", "BEGIN", "SAVEPOINT a", "SAVEPOINT b", "INSERT INTO tx_ab VALUES (2, 'two')")
	dup("1")
	runAll(t, s, "ROLLBACK TO b")
	if got := rows(); got != "1|one" {
		t.Errorf("after ROLLBACK TO b: %q", got)
	}
	runAll(t, s, "RELEASE b", "RELEASE a", "COMMIT")

	// The same savepoint after two failures, then a second savepoint; the failure is not a DML one.
	runAll(t, s, "BEGIN", "SAVEPOINT a")
	_, err := run(s, "SELECT 1 / 0")
	wantErr(t, err, "22012", "division by zero")
	runAll(t, s, "ROLLBACK TO a", "SAVEPOINT b", "INSERT INTO tx_ab VALUES (2, 'two')")
	dup("2")
	runAll(t, s, "ROLLBACK TO b")
	if got := rows(); got != "1|one" {
		t.Errorf("after the division error: %q", got)
	}
	runAll(t, s, "COMMIT")
}

// COMMIT of a failed block rolls back everything, savepoints or not, and its tag says ROLLBACK (xact.c:4252-4272).
func TestFailedTxCommitRollsBack(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_ab (id int PRIMARY KEY, note text)", "INSERT INTO tx_ab VALUES (1, 'one')")
	for _, sp := range []bool{false, true} {
		runAll(t, s, "BEGIN", "INSERT INTO tx_ab VALUES (6, 'six')")
		if sp {
			runAll(t, s, "SAVEPOINT a")
		}
		_, err := run(s, "INSERT INTO tx_ab VALUES (1, 'duplicate')")
		wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
		if tags := mustRun(t, s, "COMMIT").tags; len(tags) != 1 || tags[0] != "ROLLBACK" {
			t.Errorf("COMMIT answered %v, want ROLLBACK", tags)
		}
		if s.TxStatus() != 'I' || s.write != nil || len(s.frames) != 0 {
			t.Errorf("after COMMIT: status %c, writer held %v, savepoints %d", s.TxStatus(), s.write != nil, len(s.frames))
		}
		if got := rowsJoined(t, s, "SELECT id, note FROM tx_ab ORDER BY id"); got != "1|one" {
			t.Errorf("rows %q", got)
		}
	}
	// ROLLBACK and PREPARE TRANSACTION end a failed block with savepoints too.
	for _, end := range []string{"ROLLBACK", "PREPARE TRANSACTION 'x'"} {
		runAll(t, s, "BEGIN", "INSERT INTO tx_ab VALUES (7, 'seven')", "SAVEPOINT a")
		_, err := run(s, "INSERT INTO tx_ab VALUES (1, 'duplicate')")
		wantErr(t, err, "23505", `duplicate key value violates unique constraint "tx_ab_pkey"`)
		runAll(t, s, end)
		if s.TxStatus() != 'I' || s.write != nil {
			t.Errorf("%s: status %c, writer held %v", end, s.TxStatus(), s.write != nil)
		}
	}
	// PREPARE TRANSACTION of a healthy block with savepoints is refused and rolls everything back.
	runAll(t, s, "BEGIN", "INSERT INTO tx_ab VALUES (7, 'seven')", "SAVEPOINT a", "INSERT INTO tx_ab VALUES (8, 'eight')")
	_, err := run(s, "PREPARE TRANSACTION 'x'")
	wantErr(t, err, "55000", "prepared transactions are disabled")
	if got := rowsJoined(t, s, "SELECT id, note FROM tx_ab ORDER BY id"); got != "1|one" {
		t.Errorf("rows %q", got)
	}
}

// If SQLite ended the transaction itself, the savepoints are gone: ROLLBACK TO is 25P02 until ROLLBACK (D4). The
// test makes SQLite end the transaction, as an interrupted write does (U1).
func TestFailedTxSavepointsLost(t *testing.T) {
	s := openSP(t)
	runAll(t, s, "BEGIN", "INSERT INTO tx_sp VALUES (1, 'one')", "SAVEPOINT a", "INSERT INTO tx_sp VALUES (2, 'two')")
	if _, err := s.write.Conn.Exec(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	_, err := run(s, "SELECT 1 / 0")
	wantErr(t, err, "22012", "division by zero")
	if s.TxStatus() != 'E' || s.write != nil {
		t.Errorf("status %c, writer held %v, want E and false", s.TxStatus(), s.write != nil)
	}
	_, err = run(s, "ROLLBACK TO a")
	wantErr(t, err, "25P02", errFailedTxMsg)
	_, err = run(s, "ROLLBACK TO nope")
	wantErr(t, err, "3B001", `savepoint "nope" does not exist`)
	if s.TxStatus() != 'E' {
		t.Errorf("status %c, want E", s.TxStatus())
	}
	runAll(t, s, "ROLLBACK")
	if s.TxStatus() != 'I' {
		t.Errorf("status %c after ROLLBACK, want I", s.TxStatus())
	}
	wantRows(t, s, "")
	// The next block starts clean.
	runAll(t, s, "BEGIN", "SAVEPOINT a", "ROLLBACK TO a", "COMMIT")
}

// ROLLBACK TO through Parse, Bind and Execute works in a failed block, which refuses a parsed SELECT (postgres.c:2862-2871,
// 1741, 2252).
func TestFailedTxExtended(t *testing.T) {
	s := openSP(t)
	mustParse(t, s, "ins", "INSERT INTO tx_sp VALUES (1, 'in a')")
	mustParse(t, s, "dup", "SELECT 1 / 0")
	mustParse(t, s, "back", "ROLLBACK TO a")
	mustParse(t, s, "nope", "ROLLBACK TO nope")
	mustParse(t, s, "sel", "SELECT id, note FROM tx_sp")
	runAll(t, s, "BEGIN", "SAVEPOINT a")
	mustBind(t, s, "", "ins")
	mustExec(t, s, "")
	mustBind(t, s, "", "dup")
	if _, err := execPortal(s, ""); errOf(t, err).Code != "22012" {
		t.Fatalf("SELECT 1 / 0: %v", err)
	}
	if s.TxStatus() != 'E' || s.write == nil {
		t.Fatalf("status %c, writer held %v, want E and true", s.TxStatus(), s.write != nil)
	}
	if err := parse(s, "late", "SELECT 2"); err == nil || errOf(t, err).Code != "25P02" {
		t.Errorf("Parse of a SELECT in a failed block: %v", err)
	}
	mustBind(t, s, "", "nope")
	_, err := execPortal(s, "")
	wantErr(t, err, "3B001", `savepoint "nope" does not exist`)
	mustBind(t, s, "", "back")
	c := mustExec(t, s, "")
	if len(c.tags) != 1 || c.tags[0] != "ROLLBACK" || s.TxStatus() != 'T' {
		t.Errorf("ROLLBACK TO answered %v, status %c", c.tags, s.TxStatus())
	}
	mustSync(t, s)
	mustBind(t, s, "", "sel")
	if c := mustExec(t, s, ""); len(c.sets) != 1 || len(c.sets[0].rows) != 0 {
		t.Errorf("rows after ROLLBACK TO: %+v", c.sets)
	}
	runAll(t, s, "COMMIT")
}

// A portal bound at a deeper level than the savepoint is dropped by ROLLBACK TO; one bound at the level of the
// savepoint or above, or at a level that RELEASE ended, stays (portalmem.c:1043-1190, D11).
func TestSavepointPortals(t *testing.T) {
	s := openSP(t)
	mustParse(t, s, "sel", "SELECT count(*) FROM tx_sp")
	runAll(t, s, "BEGIN")
	mustBind(t, s, "top", "sel")
	runAll(t, s, "SAVEPOINT a")
	mustBind(t, s, "inner", "sel")
	runAll(t, s, "SAVEPOINT b")
	mustBind(t, s, "deep", "sel")
	runAll(t, s, "RELEASE b") // deep now belongs to the level of a
	mustBind(t, s, "unnamed-ish", "sel")
	runAll(t, s, "SAVEPOINT c")
	mustBind(t, s, "", "sel")
	runAll(t, s, "ROLLBACK TO c")
	if s.unnamedPortal != nil {
		t.Error("the unnamed portal of the savepoint survived ROLLBACK TO")
	}
	for _, name := range []string{"top", "inner", "deep", "unnamed-ish"} {
		if s.portals[name] == nil {
			t.Errorf("portal %s was dropped by ROLLBACK TO c", name)
		}
	}
	runAll(t, s, "ROLLBACK TO a")
	for name, want := range map[string]bool{"top": true, "inner": false, "deep": false, "unnamed-ish": false} {
		if got := s.portals[name] != nil; got != want {
			t.Errorf("portal %s exists %v after ROLLBACK TO a, want %v", name, got, want)
		}
	}
	if _, err := execPortal(s, "inner"); err == nil || errOf(t, err).Code != "34000" {
		t.Errorf("Execute of a dropped portal: %v", err)
	}
	runAll(t, s, "ROLLBACK TO a") // the error failed the block
	mustExec(t, s, "top")
	runAll(t, s, "COMMIT")
}

// In a failed block the portals of the failed level cannot run, and those of the levels above run again after ROLLBACK TO.
func TestFailedTxPortals(t *testing.T) {
	s := openSP(t)
	mustParse(t, s, "sel", "SELECT count(*) FROM tx_sp")
	mustParse(t, s, "dup", "SELECT 1 / 0")
	runAll(t, s, "BEGIN")
	mustBind(t, s, "top", "sel")
	runAll(t, s, "SAVEPOINT a")
	mustBind(t, s, "inner", "sel")
	mustBind(t, s, "", "dup")
	if _, err := execPortal(s, ""); err == nil {
		t.Fatal("no error")
	}
	if !s.portals["inner"].failed || s.portals["top"].failed {
		t.Errorf("failed: inner %v, top %v, want true and false", s.portals["inner"].failed, s.portals["top"].failed)
	}
	runAll(t, s, "ROLLBACK TO a")
	mustExec(t, s, "top")
	runAll(t, s, "COMMIT")
}

// The sequence rows follow the files of PostgreSQL: nextval writes the current file, which no rollback undoes,
// and ALTER SEQUENCE ... RESTART makes a new file, which the end of the subtransaction that made it drops
// (sequence.c:529). Expected values are those of PostgreSQL 18.7.
func TestSavepointSequenceFiles(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []string
		want  string // the nextval results in order
	}{
		{"altered before the savepoint", []string{"BEGIN", "N", "ALTER SEQUENCE sq RESTART WITH 100", "SAVEPOINT a", "ROLLBACK TO a", "N", "COMMIT", "N"}, "1,100,101"},
		{"altered inside the savepoint", []string{"BEGIN", "SAVEPOINT a", "ALTER SEQUENCE sq RESTART WITH 50", "ROLLBACK TO a", "N", "ROLLBACK", "N"}, "1,2"},
		{"values of the dropped file", []string{"BEGIN", "N", "SAVEPOINT a", "ALTER SEQUENCE sq RESTART WITH 100", "N", "N", "ROLLBACK TO a", "N", "ROLLBACK", "N"}, "1,100,101,2,3"},
		{"two files", []string{"BEGIN", "ALTER SEQUENCE sq RESTART WITH 10", "SAVEPOINT a", "ALTER SEQUENCE sq RESTART WITH 20", "N", "ROLLBACK TO a", "N", "COMMIT", "N"}, "20,10,11"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, nil)
			mustRun(t, s, "CREATE SEQUENCE sq")
			var got []string
			for _, sql := range c.steps {
				if sql == "N" {
					got = append(got, rowsJoined(t, s, "SELECT nextval('sq')"))
					continue
				}
				mustRun(t, s, sql)
			}
			if g := strings.Join(got, ","); g != c.want {
				t.Errorf("nextval gave %s, want %s", g, c.want)
			}
		})
	}
}

// A portal that fails is failed whatever its level (pquery.c:810, MarkPortalFailed): ROLLBACK TO the savepoint
// of a later level does not make it run again. The same holds for the fetch of a suspended portal.
func TestFailedTxOuterPortalFails(t *testing.T) {
	s := openSP(t)
	mustRun(t, s, "INSERT INTO tx_sp VALUES (1, 'x'), (2, 'y')")
	mustParse(t, s, "bad", "SELECT 1 / 0")
	mustParse(t, s, "rows", savepointRowsSQL)
	runAll(t, s, "BEGIN")
	mustBind(t, s, "p", "bad")
	mustBind(t, s, "q", "rows")
	if _, err := s.Execute(t.Context(), "q", 1, &capture{}); err != nil {
		t.Fatal(err)
	}
	runAll(t, s, "SAVEPOINT a")
	if _, err := execPortal(s, "p"); errOf(t, err).Code != "22012" {
		t.Fatalf("Execute p: %v", err)
	}
	runAll(t, s, "ROLLBACK TO a")
	_, err := execPortal(s, "p")
	wantErr(t, err, "55000", `portal "p" cannot be run`)

	// A failing fetch of the suspended portal q.
	runAll(t, s, "ROLLBACK TO a", "SAVEPOINT b")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.Execute(ctx, "q", 1, &capture{})
	wantErr(t, err, "57014", "canceling statement due to user request")
	runAll(t, s, "ROLLBACK TO b")
	_, err = execPortal(s, "q")
	wantErr(t, err, "55000", `portal "q" cannot be run`)
	runAll(t, s, "ROLLBACK")
}

// ROLLBACK TO makes a statement that was analysed after the catalog change of the savepoint be analysed again:
// the catalog Tx keeps one version for all its changes, so the version alone does not tell (D13, RevalidateCachedQuery).
func TestSavepointRevalidatesPrepared(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE tx_rv (a int)")
	described := func(name string) error {
		_, _, _, err := s.DescribeStatement(t.Context(), name)
		return err
	}

	// A table made in the savepoint: a statement on it is 42P01 at Describe and Bind after ROLLBACK TO.
	runAll(t, s, "BEGIN", "SAVEPOINT a", "CREATE TABLE tx_rv_new (a int)")
	mustParse(t, s, "new", "SELECT * FROM tx_rv_new")
	runAll(t, s, "ROLLBACK TO a")
	wantErr(t, described("new"), "42P01", `relation "tx_rv_new" does not exist`)
	runAll(t, s, "ROLLBACK TO a")
	err := bindTo(s, "", "new")
	wantErr(t, err, "42P01", `relation "tx_rv_new" does not exist`)
	runAll(t, s, "ROLLBACK")

	// A column added in the savepoint, a statement made before it and one made after it.
	mustParse(t, s, "old", "SELECT * FROM tx_rv")
	runAll(t, s, "BEGIN", "SAVEPOINT a", "ALTER TABLE tx_rv ADD COLUMN b int")
	mustParse(t, s, "wide", "SELECT * FROM tx_rv")
	wantErr(t, bindTo(s, "", "old"), "0A000", "cached plan must not change result type")
	runAll(t, s, "ROLLBACK TO a")
	mustBind(t, s, "", "old")
	mustExec(t, s, "")
	wantErr(t, described("wide"), "0A000", "cached plan must not change result type")
	runAll(t, s, "ROLLBACK")
}
