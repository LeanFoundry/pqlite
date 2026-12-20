package session

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// copyCapture is a capture that is also a wire.Copier, for COPY TO STDOUT: it keeps the CopyData payloads.
type copyCapture struct {
	capture
	out    []string // the CopyData payloads, in order
	ncols  int      // columns of the CopyOutResponse
	begun  bool     // CopyOut was called
	done   bool     // CopyDone was called
	onData func(n int)

	// COPY FROM STDIN: the client sends the payloads of in, one CopyData each, and then ends with end (io.EOF for
	// CopyDone); with idle set it sends nothing more and waits for the statement to end instead.
	in      []string
	end     error
	idle    bool
	inBegun bool // CopyIn was called
	inCols  int  // its columns
	reads   int  // messages given to the statement
	onRead  func(n int)
}

func (c *copyCapture) CopyIn(ncols int) (wire.CopyReader, error) {
	c.inBegun, c.inCols = true, ncols
	return &fakeCopyReader{c: c}, nil
}

// fakeCopyReader is the client of a COPY FROM STDIN.
type fakeCopyReader struct{ c *copyCapture }

func (r *fakeCopyReader) Next(ctx context.Context) ([]byte, error) {
	c := r.c
	if c.onRead != nil {
		c.onRead(c.reads)
	}
	if c.reads < len(c.in) {
		c.reads++
		return []byte(c.in[c.reads-1]), nil
	}
	if c.idle {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	if c.end != nil {
		return nil, c.end
	}
	return nil, io.EOF
}

func (c *copyCapture) CopyOut(ncols int) { c.begun, c.ncols = true, ncols }

func (c *copyCapture) CopyData(p []byte) error {
	c.out = append(c.out, string(p))
	if c.onData != nil {
		c.onData(len(c.out))
	}
	return nil
}

func (c *copyCapture) CopyDone() { c.done = true }

// runCopy sends sql through Simple with a Results that has the Copier.
func runCopy(s *Session, sql string) (*copyCapture, error) {
	c := &copyCapture{}
	err := s.Simple(context.Background(), sql, c)
	return c, err
}

// copyOut runs a COPY TO STDOUT and returns its output as one string, after checking the tag.
func copyOut(t *testing.T, s *Session, sql string, wantTag string) string {
	t.Helper()
	c, err := runCopy(s, sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if !c.begun || !c.done || len(c.tags) != 1 || c.tags[0] != wantTag {
		t.Fatalf("%s: begun %v, done %v, tags %v, want %q", sql, c.begun, c.done, c.tags, wantTag)
	}
	if len(c.sets) != 0 {
		t.Fatalf("%s: sent %d result sets besides the COPY", sql, len(c.sets))
	}
	return strings.Join(c.out, "")
}

func TestCopyToStdout(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE ct (id int, name text, price float8, ok bool, note text)`)
	mustRun(t, s, `INSERT INTO ct VALUES (1, 'apple', 1.50, true, 'fresh'), (2, 'pear', 2.25, false, NULL), (3, NULL, NULL, NULL, NULL)`)
	c, err := runCopy(s, `COPY ct TO STDOUT`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1\tapple\t1.5\tt\tfresh\n", "2\tpear\t2.25\tf\t\\N\n", "3\t\\N\t\\N\t\\N\t\\N\n"}
	if !slices.Equal(c.out, want) || c.ncols != 5 || !c.done || !slices.Equal(c.tags, []string{"COPY 3"}) {
		t.Errorf("out %q, ncols %d, done %v, tags %v", c.out, c.ncols, c.done, c.tags)
	}
	if got := copyOut(t, s, `COPY (SELECT id FROM ct WHERE id > 99) TO STDOUT`, "COPY 0"); got != "" {
		t.Errorf("no rows wrote %q", got)
	}
	if got := copyOut(t, s, `COPY ct (name, id) TO STDOUT`, "COPY 3"); got != "apple\t1\npear\t2\n\\N\t3\n" {
		t.Errorf("column list wrote %q", got)
	}
}

func TestCopyToEscapesAndOptions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE ce (id int, v text)`)
	mustRun(t, s, `INSERT INTO ce VALUES (1, E'a\tb'), (2, E'l1\nl2'), (3, E'back\\slash'), (4, E'\b\f\v\r'), (5, ''), (6, '\N'), (7, NULL), (8, 'a|b')`)
	want := "1\ta\\tb\n2\tl1\\nl2\n3\tback\\\\slash\n4\t\\b\\f\\v\\r\n5\t\n6\t\\\\N\n7\t\\N\n8\ta|b\n"
	if got := copyOut(t, s, `COPY ce TO STDOUT`, "COPY 8"); got != want {
		t.Errorf("escapes: %q, want %q", got, want)
	}
	got := copyOut(t, s, `COPY ce TO STDOUT (DELIMITER '|', NULL 'nil', HEADER)`, "COPY 8")
	if !strings.HasPrefix(got, "id|v\n1|a\\tb\n") || !strings.Contains(got, "7|nil\n") || !strings.Contains(got, "8|a\\|b\n") {
		t.Errorf("DELIMITER, NULL and HEADER: %q", got)
	}
	// The header of a query has the names of its columns.
	if got := copyOut(t, s, `COPY (SELECT 1 AS "a	b", 2) TO STDOUT WITH (HEADER true)`, "COPY 1"); got != "a\\tb\t?column?\n1\t2\n" {
		t.Errorf("query header: %q", got)
	}
	if got := copyOut(t, s, `COPY (SELECT 1 WHERE false) TO STDOUT (HEADER)`, "COPY 0"); got != "?column?\n" {
		t.Errorf("header of no rows: %q", got)
	}
}

func TestCopyToColumns(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cc (a int, gone int, b text)`)
	mustRun(t, s, `INSERT INTO cc (a, gone, b) VALUES (1, 100, 'one')`)
	mustRun(t, s, `ALTER TABLE cc DROP COLUMN gone`)
	if got := copyOut(t, s, `COPY cc TO STDOUT`, "COPY 1"); got != "1\tone\n" {
		t.Errorf("default list: %q", got)
	}
	if got := copyOut(t, s, `COPY (SELECT * FROM cc) TO STDOUT`, "COPY 1"); got != "1\tone\n" {
		t.Errorf("query: %q", got)
	}
	for _, tc := range []struct{ sql, code, msg, detail string }{
		{`COPY cc (a, nope) TO STDOUT`, "42703", `column "nope" of relation "cc" does not exist`, ""},
		{`COPY cc (gone) TO STDOUT`, "42703", `column "gone" of relation "cc" does not exist`, ""},
		{`COPY cc (a, b, a) TO STDOUT`, "42701", `column "a" specified more than once`, ""},
		{`COPY nosuch TO STDOUT`, "42P01", `relation "nosuch" does not exist`, ""},
		{`COPY nosuch.cc TO STDOUT`, "3F000", `schema "nosuch" does not exist`, ""},
		{`COPY public.nosuch TO STDOUT`, "42P01", `relation "public.nosuch" does not exist`, ""},
	} {
		c, err := runCopy(s, tc.sql)
		pe := wantErr(t, err, tc.code, tc.msg)
		if pe != nil && pe.Detail != tc.detail {
			t.Errorf("%s: detail %q, want %q", tc.sql, pe.Detail, tc.detail)
		}
		if c.begun {
			t.Errorf("%s: CopyOutResponse went out before the error", tc.sql)
		}
	}
	mustRun(t, s, `CREATE SCHEMA cs`)
	mustRun(t, s, `CREATE TABLE cs."Mixed Case" ("Col A" int, "select" text)`)
	mustRun(t, s, `INSERT INTO cs."Mixed Case" VALUES (1, 'x')`)
	if got := copyOut(t, s, `COPY cs."Mixed Case" ("select") TO STDOUT`, "COPY 1"); got != "x\n" {
		t.Errorf("quoted names: %q", got)
	}
}

func TestCopyToKinds(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE ck (id int, name text)`)
	mustRun(t, s, `INSERT INTO ck VALUES (1, 'a'), (2, 'b')`)
	mustRun(t, s, `CREATE VIEW ckv AS SELECT id, name FROM ck`)
	mustRun(t, s, `CREATE SEQUENCE cks`)
	_, err := runCopy(s, `COPY ckv TO STDOUT`)
	if pe := wantErr(t, err, "42809", `cannot copy from view "ckv"`); pe != nil && pe.Hint != "Try the COPY (SELECT ...) TO variant." {
		t.Errorf("view hint %q", pe.Hint)
	}
	_, err = runCopy(s, `COPY cks TO STDOUT`)
	if pe := wantErr(t, err, "42809", `cannot copy from sequence "cks"`); pe != nil && pe.Hint != "" {
		t.Errorf("sequence hint %q", pe.Hint)
	}
	if got := copyOut(t, s, `COPY (SELECT id, name FROM ckv ORDER BY id DESC) TO STDOUT`, "COPY 2"); got != "2\tb\n1\ta\n" {
		t.Errorf("view in a query: %q", got)
	}
	if got := copyOut(t, s, `COPY (SELECT last_value, is_called FROM cks) TO STDOUT`, "COPY 1"); got != "1\tf\n" {
		t.Errorf("sequence in a query: %q", got)
	}
	mustRun(t, s, `CREATE INDEX cki ON ck (id)`)
	for _, tc := range []struct{ sql, code, msg, detail string }{
		{`COPY cki (nope) TO STDOUT`, "42809", `cannot open relation "cki"`, "This operation is not supported for indexes."},
	} {
		_, err := runCopy(s, tc.sql)
		if pe := wantErr(t, err, tc.code, tc.msg); pe.Detail != tc.detail {
			t.Errorf("%s: detail %q", tc.sql, pe.Detail)
		}
	}
	// PROGRAM is refused once the relation and the column list are right, as PostgreSQL opens them first.
	for _, tc := range []struct{ sql, code, msg string }{
		{`COPY nosuch TO PROGRAM 'cat'`, "42P01", `relation "nosuch" does not exist`},
		{`COPY ck (nope) TO PROGRAM 'cat'`, "42703", `column "nope" of relation "ck" does not exist`},
		{`COPY ckv TO PROGRAM 'cat'`, "42809", `cannot copy from view "ckv"`},
		{`COPY ck TO PROGRAM 'cat'`, "0A000", "COPY PROGRAM is not supported in pqlite yet"},
		{`COPY (SELECT 1) TO PROGRAM 'cat'`, "0A000", "COPY PROGRAM is not supported in pqlite yet"},
	} {
		c, err := runCopy(s, tc.sql)
		wantErr(t, err, tc.code, tc.msg)
		if c.begun {
			t.Errorf("%s: CopyOutResponse went out before the error", tc.sql)
		}
	}
}

func TestCopyToQueryForms(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cq (id int PRIMARY KEY, v text)`)
	mustRun(t, s, `INSERT INTO cq VALUES (1, 'one'), (2, 'two')`)
	for _, tc := range []struct{ sql, tag, want string }{
		{`COPY (VALUES (1, 'a'), (2, NULL)) TO STDOUT`, "COPY 2", "1\ta\n2\t\\N\n"},
		{`COPY (SELECT id * 10 FROM cq ORDER BY 1) TO STDOUT`, "COPY 2", "10\n20\n"},
		{`COPY (SELECT count(*), max(v) FROM cq) TO STDOUT`, "COPY 1", "2\ttwo\n"},
		{`COPY (INSERT INTO cq VALUES (3, 'three'), (4, 'four') RETURNING id, v) TO STDOUT`, "COPY 2", "3\tthree\n4\tfour\n"},
		{`COPY (UPDATE cq SET v = v || '!' WHERE id > 2 RETURNING id, v) TO STDOUT`, "COPY 2", "3\tthree!\n4\tfour!\n"},
		{`COPY (DELETE FROM cq WHERE id = 4 RETURNING *) TO STDOUT`, "COPY 1", "4\tfour!\n"},
		{`COPY (UPDATE cq SET v = 'x' WHERE id = 100 RETURNING id) TO STDOUT`, "COPY 0", ""},
	} {
		if got := copyOut(t, s, tc.sql, tc.tag); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.sql, got, tc.want)
		}
	}
	if got := copyOut(t, s, `COPY (SELECT id, v FROM cq ORDER BY id) TO STDOUT`, "COPY 3"); got != "1\tone\n2\ttwo\n3\tthree!\n" {
		t.Errorf("the changes were not applied: %q", got)
	}
	// A statement that fails changes nothing.
	c, err := runCopy(s, `COPY (INSERT INTO cq VALUES (5, 'five'), (1, 'dup') RETURNING id) TO STDOUT`)
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "cq_pkey"`)
	if len(c.out) != 0 { // SQLite makes every change before the first row: PostgreSQL has sent the rows before the failing one
		t.Errorf("rows %q were sent before the error", c.out)
	}
	if got := copyOut(t, s, `COPY (SELECT count(*) FROM cq) TO STDOUT`, "COPY 1"); got != "3\n" {
		t.Errorf("a failed COPY changed the table: %q rows", got)
	}
	for _, tc := range []struct{ sql, code, msg string }{
		{`COPY (INSERT INTO cq VALUES (6, 'six')) TO STDOUT`, "0A000", "COPY query must have a RETURNING clause"},
		{`COPY (UPDATE cq SET v = 'x') TO STDOUT`, "0A000", "COPY query must have a RETURNING clause"},
		{`COPY (DELETE FROM cq) TO STDOUT`, "0A000", "COPY query must have a RETURNING clause"},
		{`COPY (UPDATE cq SET id = 1 / 0) TO STDOUT`, "0A000", "COPY query must have a RETURNING clause"},
		{`COPY (SELECT 1 INTO cq_into) TO STDOUT`, "0A000", "COPY (SELECT INTO) is not supported"},
		{`COPY (SELECT nope FROM cq) TO STDOUT`, "42703", `column "nope" does not exist`},
	} {
		c, err := runCopy(s, tc.sql)
		wantErr(t, err, tc.code, tc.msg)
		if c.begun {
			t.Errorf("%s: CopyOutResponse went out before the error", tc.sql)
		}
	}
	if got := copyOut(t, s, `COPY (SELECT count(*) FROM cq) TO STDOUT`, "COPY 1"); got != "3\n" {
		t.Errorf("a refused COPY changed the table: %q", got)
	}
	// A failure while the rows are written comes after CopyOutResponse and the rows before it.
	mustRun(t, s, `CREATE TABLE cz (g int)`)
	mustRun(t, s, `INSERT INTO cz VALUES (1), (2), (3), (4), (5)`)
	c, err = runCopy(s, `COPY (SELECT 6 / (3 - g) FROM cz) TO STDOUT`)
	wantErr(t, err, "22012", "division by zero")
	if !c.begun || c.done || !slices.Equal(c.out, []string{"3\n", "6\n"}) {
		t.Errorf("begun %v, done %v, out %q", c.begun, c.done, c.out)
	}
}

func TestCopyToStatementStates(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cs (id int)`)
	mustRun(t, s, `INSERT INTO cs VALUES (1)`)
	// A failed block refuses it, a read-only one runs a query but not a change.
	mustRun(t, s, `BEGIN`)
	_, err := run(s, `SELECT 1/0`)
	wantErr(t, err, "22012", "division by zero")
	_, err = runCopy(s, `COPY cs TO STDOUT`)
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustRun(t, s, `ROLLBACK`)
	mustRun(t, s, `BEGIN READ ONLY`)
	if got := copyOut(t, s, `COPY cs TO STDOUT`, "COPY 1"); got != "1\n" {
		t.Errorf("read only: %q", got)
	}
	// The RETURNING check comes before the read-only check.
	_, err = runCopy(s, `COPY (INSERT INTO cs VALUES (2)) TO STDOUT`)
	wantErr(t, err, "0A000", "COPY query must have a RETURNING clause")
	mustRun(t, s, `ROLLBACK`)
	mustRun(t, s, `BEGIN READ ONLY`)
	c, err := runCopy(s, `COPY (INSERT INTO cs VALUES (2) RETURNING id) TO STDOUT`)
	wantErr(t, err, "25006", "cannot execute INSERT in a read-only transaction")
	if c.begun {
		t.Error("CopyOutResponse went out before the error")
	}
	mustRun(t, s, `ROLLBACK`)
	// It sees what its transaction wrote, and its own changes go with the transaction.
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `INSERT INTO cs VALUES (3)`)
	mustRun(t, s, `SAVEPOINT a`)
	copyOut(t, s, `COPY (INSERT INTO cs VALUES (4) RETURNING id) TO STDOUT`, "COPY 1")
	if got := copyOut(t, s, `COPY cs TO STDOUT`, "COPY 3"); got != "1\n3\n4\n" {
		t.Errorf("in a transaction: %q", got)
	}
	mustRun(t, s, `ROLLBACK TO a`)
	if got := copyOut(t, s, `COPY cs TO STDOUT`, "COPY 2"); got != "1\n3\n" {
		t.Errorf("after ROLLBACK TO: %q", got)
	}
	mustRun(t, s, `COMMIT`)
	// The implicit transaction of a query string ends with the last statement.
	c, err = runCopy(s, `COPY (INSERT INTO cs VALUES (5) RETURNING id) TO STDOUT; COPY cs TO STDOUT`)
	if err != nil || !slices.Equal(c.tags, []string{"COPY 1", "COPY 3"}) || !slices.Equal(c.out, []string{"5\n", "1\n", "3\n", "5\n"}) {
		t.Errorf("two COPY: %v, tags %v, out %q", err, c.tags, c.out)
	}
}

func TestCopyToInterrupt(t *testing.T) {
	s := open(t, nil)
	fillCopy(t, s, "ci", 1000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &copyCapture{onData: func(n int) {
		if n == 10 {
			cancel()
		}
	}}
	err := s.Simple(ctx, `COPY (SELECT id FROM ci ORDER BY id) TO STDOUT`, c)
	wantErr(t, err, "57014", "canceling statement due to user request")
	if len(c.out) != 10 || c.done {
		t.Errorf("%d rows were sent after the cancel, CopyDone %v", len(c.out), c.done)
	}
	mustRun(t, s, `SELECT 1`)
}

func TestCopyToFile(t *testing.T) {
	s := open(t, nil)
	dir := t.TempDir()
	mustRun(t, s, `CREATE TABLE cf (id int, v text)`)
	mustRun(t, s, `INSERT INTO cf VALUES (1, 'one'), (2, NULL)`)
	path := filepath.Join(dir, "out.data")
	c := mustRun(t, s, `COPY cf TO '`+path+`' (HEADER)`)
	if !slices.Equal(c.tags, []string{"COPY 2"}) || len(c.sets) != 0 {
		t.Errorf("tags %v, sets %d", c.tags, len(c.sets))
	}
	if got := readFile(t, path); got != "id\tv\n1\tone\n2\t\\N\n" {
		t.Errorf("file: %q", got)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	// An existing file is truncated and keeps its mode.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, s, `COPY (SELECT 7) TO '`+path+`'`)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 || readFile(t, path) != "7\n" {
		t.Errorf("rewrite: mode %v, %v, %q", fi.Mode(), err, readFile(t, path))
	}
	// A large result is written through the buffer.
	fillCopy(t, s, "cbig", 5000)
	mustRun(t, s, `COPY cbig TO '`+path+`'`)
	want := 0
	for g := 1; g <= 5000; g++ {
		want += len(strconv.Itoa(g)) + 1 + len(copyPad) + 1
	}
	if got := readFile(t, path); len(got) != want {
		t.Errorf("file has %d bytes, want %d", len(got), want)
	}
	// A relative path is refused before the query runs.
	mustRun(t, s, `CREATE TABLE cr (id int)`)
	for _, sql := range []string{
		`COPY cf TO 'rel.data'`, `COPY cf TO './rel.data'`, `COPY (SELECT 1) TO 'rel.data'`,
		`COPY (INSERT INTO cr VALUES (1) RETURNING id) TO 'rel.data'`,
	} {
		_, err := run(s, sql)
		wantErr(t, err, "42602", "relative path not allowed for COPY to file")
	}
	if c := mustRun(t, s, `SELECT count(*) FROM cr`); c.sets[0].rows[0][0] != "0" {
		t.Errorf("a refused COPY inserted rows")
	}
	// Open errors: the text of the system, with a HINT for a missing directory.
	_, err := run(s, `COPY cf TO '`+dir+`/nodir/x.data'`)
	pe := wantErr(t, err, "58P01", `could not open file "`+dir+`/nodir/x.data" for writing: No such file or directory`)
	if pe != nil && !strings.HasPrefix(pe.Hint, "COPY TO instructs the PostgreSQL server process to write a file.") {
		t.Errorf("hint %q", pe.Hint)
	}
	_, err = run(s, `COPY cf TO '`+dir+`'`)
	wantErr(t, err, "42809", `could not open file "`+dir+`" for writing: Is a directory`)
	// The checks before the file come first: the options, the column list, the kind of relation.
	_, err = run(s, `COPY cf TO '`+dir+`/nodir/x.data' (DELIMITER 'ab')`)
	wantErr(t, err, "0A000", "COPY delimiter must be a single one-byte character")
	_, err = run(s, `COPY cf (nope) TO 'rel.data'`)
	wantErr(t, err, "42703", `column "nope" of relation "cf" does not exist`)
	if _, err := os.Stat(filepath.Join(dir, "nodir")); err == nil {
		t.Error("a directory was created")
	}
}

// copyPad is the text column of the rows that fillCopy makes.
const copyPad = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"

// fillCopy makes the table (id int, v text) and gives it the rows 1 to n, 500 to a statement.
func fillCopy(t *testing.T, s *Session, table string, n int) {
	t.Helper()
	mustRun(t, s, "CREATE TABLE "+table+" (id int, v text)")
	for lo := 1; lo <= n; lo += 500 {
		var vals []string
		for g := lo; g < lo+500 && g <= n; g++ {
			vals = append(vals, "("+strconv.Itoa(g)+", '"+copyPad+"')")
		}
		mustRun(t, s, "INSERT INTO "+table+" VALUES "+strings.Join(vals, ", "))
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCopyToExtended runs COPY through Parse, Bind and Execute: Describe reports no columns, and a result
// format code that PostgreSQL would reject for a row does not hide the Copier.
func TestCopyToExtended(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustRun(t, s, `CREATE TABLE cx (id int, v text)`)
	mustRun(t, s, `INSERT INTO cx VALUES (1, 'a'), (2, NULL)`)
	mustParse(t, s, "c", `COPY cx TO STDOUT`)
	for _, formats := range [][]int16{nil, {7}} {
		if err := s.Bind(ctx, "", "c", nil, nil, formats); err != nil {
			t.Fatal(err)
		}
		cols, rows, err := s.DescribePortal(ctx, "")
		if err != nil || len(cols) != 0 || rows {
			t.Fatalf("Describe: %v, %v, %v", cols, rows, err)
		}
		c := &copyCapture{}
		if _, err := s.Execute(ctx, "", 0, c); err != nil {
			t.Fatalf("Execute with formats %v: %v", formats, err)
		}
		if !c.begun || !c.done || strings.Join(c.out, "") != "1\ta\n2\t\\N\n" || !slices.Equal(c.tags, []string{"COPY 2"}) {
			t.Errorf("formats %v: out %q, done %v, tags %v", formats, c.out, c.done, c.tags)
		}
		mustSync(t, s)
	}
}

// TestCopyOptionLocations checks that the parser gives each option the location of its first token, which
// copyOptions turns into the position of an option error.
func TestCopyOptionLocations(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []string // the text each option starts with
	}{
		{`COPY t TO STDOUT (foo, FORMAT text, delimiter '|')`, []string{"foo", "FORMAT", "delimiter"}},
		{`COPY t TO STDOUT WITH DELIMITER AS ',' NULL 'x' HEADER`, []string{"DELIMITER", "NULL", "HEADER"}},
		{`COPY BINARY t TO STDOUT USING DELIMITERS ','`, []string{"BINARY", "DELIMITERS"}},
		{`COPY t FROM STDIN FREEZE FORCE NOT NULL a ENCODING 'x'`, []string{"FREEZE", "FORCE", "ENCODING"}},
	} {
		stmts, err := parseQuery(tc.sql)
		if err != nil {
			t.Fatal(err)
		}
		n := stmts[0].Node.(*nodes.CopyStmt)
		var got []string
		for _, it := range n.Options.Items {
			got = append(got, tc.sql[it.(*nodes.DefElem).Loc.Start:][:len(tc.want[len(got)])])
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: options start with %q, want %q", tc.sql, got, tc.want)
		}
	}
}

func TestCopyToOptionPositions(t *testing.T) {
	s := open(t, nil)
	// The text before the option has a multibyte character: the position counts characters.
	for _, tc := range []struct{ sql, at, msg string }{
		{`COPY (SELECT 'é') TO STDOUT (foo)`, "foo", `option "foo" not recognized`},
		{`COPY (SELECT 'é') TO STDOUT (FORMAT foo)`, "FORMAT", `COPY format "foo" not recognized`},
		{`COPY (SELECT 'é') TO STDOUT (HEADER, HEADER false)`, "HEADER false", "conflicting or redundant options"},
		{`COPY (SELECT 'é') TO STDOUT WITH DELIMITER ',' DELIMITER ';'`, "DELIMITER ';'", "conflicting or redundant options"},
	} {
		_, err := runCopy(s, tc.sql)
		pe := errOf(t, err)
		want := utf8.RuneCountInString(tc.sql[:strings.Index(tc.sql, tc.at)]) + 1
		if pe.Message != tc.msg || pe.Position != want {
			t.Errorf("%s: %q at %d, want %q at %d", tc.sql, pe.Message, pe.Position, tc.msg, want)
		}
	}
	// An error without an option has no position.
	_, err := runCopy(s, `COPY (SELECT 1) TO STDOUT (DELIMITER 'ab')`)
	if pe := errOf(t, err); pe.Position != 0 {
		t.Errorf("position %d, want none", pe.Position)
	}
}

// TestCopyToExtendedStates covers Execute with a row limit, a failed block and the isolation levels that pin
// a snapshot.
func TestCopyToExtendedStates(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustRun(t, s, `CREATE TABLE cy (id int)`)
	mustRun(t, s, `INSERT INTO cy VALUES (1), (2)`)
	// A row limit does not apply to a statement that returns no rows: it runs to the end.
	mustParse(t, s, "c", `COPY cy TO STDOUT`)
	if err := s.Bind(ctx, "", "c", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	c := &copyCapture{}
	if suspended, err := s.Execute(ctx, "", 1, c); err != nil || suspended {
		t.Fatalf("Execute with a row limit: suspended %v, %v", suspended, err)
	}
	if strings.Join(c.out, "") != "1\n2\n" || !c.done || !slices.Equal(c.tags, []string{"COPY 2"}) {
		t.Errorf("out %q, done %v, tags %v", c.out, c.done, c.tags)
	}
	mustSync(t, s)
	// A failed block refuses the portal.
	mustRun(t, s, `BEGIN`)
	_, err := run(s, `SELECT 1/0`)
	wantErr(t, err, "22012", "division by zero")
	err = s.Bind(ctx, "", "c", nil, nil, nil)
	if err == nil {
		_, err = s.Execute(ctx, "", 0, &copyCapture{})
	}
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustSync(t, s)
	mustRun(t, s, `ROLLBACK`)
	// A pinned snapshot is read as it is, and a statement that writes takes the writer.
	mustRun(t, s, `BEGIN ISOLATION LEVEL REPEATABLE READ`)
	if got := copyOut(t, s, `COPY cy TO STDOUT`, "COPY 2"); got != "1\n2\n" {
		t.Errorf("repeatable read: %q", got)
	}
	if got := copyOut(t, s, `COPY (INSERT INTO cy VALUES (3) RETURNING id) TO STDOUT`, "COPY 1"); got != "3\n" {
		t.Errorf("repeatable read, INSERT: %q", got)
	}
	if got := copyOut(t, s, `COPY cy TO STDOUT`, "COPY 3"); got != "1\n2\n3\n" {
		t.Errorf("repeatable read, after the writer: %q", got)
	}
	mustRun(t, s, `COMMIT`)
}

func TestCopyToStatementTimeout(t *testing.T) {
	s := open(t, nil)
	fillCopy(t, s, "ct1", 100)
	mustRun(t, s, `SET statement_timeout = 50`)
	c := &copyCapture{onData: func(n int) { time.Sleep(60 * time.Millisecond) }}
	err := s.Simple(context.Background(), `COPY ct1 TO STDOUT`, c)
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if len(c.out) != 1 || c.done {
		t.Errorf("%d rows were sent, CopyDone %v", len(c.out), c.done)
	}
	mustRun(t, s, `SET statement_timeout = 0`)
	copyOut(t, s, `COPY ct1 TO STDOUT`, "COPY 100")
}

// TestCopyToFileFull writes to /dev/full: the error of a small output comes when the file is closed, that of a
// large one when the buffer is written.
func TestCopyToFileFull(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	s := open(t, nil)
	fillCopy(t, s, "cfull", 2000)
	_, err := run(s, `COPY (SELECT 1) TO '/dev/full'`)
	wantErr(t, err, "53100", `could not close file "/dev/full": No space left on device`)
	_, err = run(s, `COPY cfull TO '/dev/full'`)
	wantErr(t, err, "53100", "could not write to COPY file: No space left on device")
	// A COPY that failed for another reason reports that reason, not the file's.
	_, err = run(s, `COPY (SELECT id / 0 FROM cfull) TO '/dev/full'`)
	wantErr(t, err, "22012", "division by zero")
	mustRun(t, s, `SELECT 1`)
}
