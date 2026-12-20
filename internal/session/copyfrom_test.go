package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// runFrom runs a COPY FROM STDIN whose client sends the chunks, one CopyData each, and then CopyDone.
func runFrom(s *Session, sql string, chunks ...string) (*copyCapture, error) {
	c := &copyCapture{in: chunks}
	return c, s.Simple(context.Background(), sql, c)
}

// mustFrom is runFrom for a COPY that must succeed with the tag.
func mustFrom(t *testing.T, s *Session, sql, tag string, chunks ...string) *copyCapture {
	t.Helper()
	c, err := runFrom(s, sql, chunks...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if !c.inBegun || !slices.Equal(c.tags, []string{tag}) {
		t.Fatalf("%s: CopyIn %v, tags %v, want %q", sql, c.inBegun, c.tags, tag)
	}
	return c
}

// cell returns the first value of the first row of a query.
func cell(t *testing.T, s *Session, sql string) string {
	t.Helper()
	c := mustRun(t, s, sql)
	if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
		t.Fatalf("%s returned %+v", sql, c.sets)
	}
	return c.sets[0].rows[0][0]
}

// wantWhere checks an error of a COPY: its code, message and CONTEXT.
func wantWhere(t *testing.T, err error, code, msg, where string) *pgerr.Error {
	t.Helper()
	pe := wantErr(t, err, code, msg)
	if pe != nil && pe.Where != where {
		t.Errorf("CONTEXT %q, want %q", pe.Where, where)
	}
	return pe
}

// idLines is the lines "i<TAB>row i" for i from lo to hi.
func idLines(lo, hi int) string {
	var b strings.Builder
	for i := lo; i <= hi; i++ {
		fmt.Fprintf(&b, "%d\trow %d\n", i, i)
	}
	return b.String()
}

// chop cuts s into chunks of size bytes.
func chop(s string, size int) []string {
	var out []string
	for len(s) > size {
		out, s = append(out, s[:size]), s[size:]
	}
	return append(out, s)
}

// TestCopyFromBatches loads around the sizes of a batch, with data in chunks that cut lines anywhere.
func TestCopyFromBatches(t *testing.T) {
	s := open(t, nil)
	for _, n := range []int{0, 1, 499, 500, 501, 1000, 1201} {
		tbl := "cfb" + strconv.Itoa(n)
		mustRun(t, s, `CREATE TABLE `+tbl+` (id int PRIMARY KEY, v text)`)
		c := mustFrom(t, s, `COPY `+tbl+` FROM STDIN`, fmt.Sprintf("COPY %d", n), chop(idLines(1, n), 997)...)
		if c.inCols != 2 || c.reads != len(c.in) {
			t.Errorf("%d rows: CopyIn columns %d, %d of %d messages read", n, c.inCols, c.reads, len(c.in))
		}
		want := fmt.Sprint(n, " ", n*(n+1)/2)
		if got := cell(t, s, `SELECT count(*) || ' ' || coalesce(sum(id), 0) FROM `+tbl); got != want {
			t.Errorf("%d rows: table has %s, want %s", n, got, want)
		}
	}
	if got := cell(t, s, `SELECT v FROM cfb1201 WHERE id = 777`); got != "row 777" {
		t.Errorf("row 777: %q", got)
	}
	// Chunks of one byte, with every kind of line end and the end marker.
	mustRun(t, s, `CREATE TABLE cfb_bytes (id int, v text)`)
	mustFrom(t, s, `COPY cfb_bytes FROM STDIN`, "COPY 3", chop("1\ta\\tb\n2\t\\N\n3\t\xc3\xa9\n\\.\nignored\n", 1)...)
	if got := cell(t, s, `SELECT string_agg(coalesce(v, '-'), ',' ORDER BY id) FROM cfb_bytes`); got != "a\tb,-,é" {
		t.Errorf("values %q", got)
	}
	// The end marker ends the data; what follows it is read and dropped.
	mustRun(t, s, `CREATE TABLE cfb_end (id int, v text)`)
	mustFrom(t, s, `COPY cfb_end FROM STDIN`, "COPY 2", idLines(1, 2)+"\\.\n", "not data\n", "more\n")
	// A last line without a line end counts.
	mustRun(t, s, `CREATE TABLE cfb_last (id int, v text)`)
	mustFrom(t, s, `COPY cfb_last FROM STDIN`, "COPY 2", "1\tone\n2\ttwo")
}

// TestCopyFromWide loads 100 columns, which limit a batch to the variables of SQLite: 327 rows.
func TestCopyFromWide(t *testing.T) {
	s := open(t, nil)
	var cols, row []string
	for i := 1; i <= 100; i++ {
		cols = append(cols, "c"+strconv.Itoa(i)+" int")
		row = append(row, strconv.Itoa(i))
	}
	mustRun(t, s, `CREATE TABLE cfw (`+strings.Join(cols, ", ")+`)`)
	line := strings.Join(row, "\t") + "\n"
	c := mustFrom(t, s, `COPY cfw FROM STDIN`, "COPY 700", strings.Repeat(line, 700))
	if c.inCols != 100 {
		t.Errorf("CopyIn columns %d", c.inCols)
	}
	if got := cell(t, s, `SELECT count(*) || ' ' || sum(c1) || ' ' || sum(c100) FROM cfw`); got != "700 700 70000" {
		t.Errorf("table: %s", got)
	}
}

// TestCopyFromColumns covers the column list, the defaults of the columns left out, and the options.
func TestCopyFromColumns(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfc (id serial PRIMARY KEY, a int, b text DEFAULT 'dflt', c int DEFAULT 7, d text)`)
	mustFrom(t, s, `COPY cfc (a) FROM STDIN`, "COPY 2", "1\n2\n")
	mustFrom(t, s, `COPY cfc (c, a) FROM STDIN`, "COPY 2", "30\t3\n\\N\t4\n")
	mustFrom(t, s, `COPY cfc (b, d, a, id) FROM STDIN`, "COPY 1", "bb\t\\N\t6\t100\n")
	want := "1,1,dflt,7,-;2,2,dflt,7,-;3,3,dflt,30,-;4,4,dflt,,-;100,6,bb,7,-"
	got := cell(t, s, `SELECT string_agg(id || ',' || a || ',' || b || ',' || coalesce(c::text, '') || ',' || coalesce(d, '-'), ';' ORDER BY id) FROM cfc`)
	if got != want {
		t.Errorf("rows %s, want %s", got, want)
	}
	// A dropped column is skipped by the default list.
	mustRun(t, s, `CREATE TABLE cfd (a int, gone int, b text)`)
	mustRun(t, s, `ALTER TABLE cfd DROP COLUMN gone`)
	if c := mustFrom(t, s, `COPY cfd FROM STDIN`, "COPY 1", "1\tone\n"); c.inCols != 2 {
		t.Errorf("columns %d", c.inCols)
	}
	// The options: the null marker, the delimiter and the header line, which is skipped or checked.
	mustRun(t, s, `CREATE TABLE cfo (a int, b text)`)
	mustFrom(t, s, `COPY cfo FROM STDIN (NULL 'NA', DELIMITER '|', HEADER)`, "COPY 3", "whatever|header\n1|NA\n2|\\N\n3|x\n")
	if got := cell(t, s, `SELECT count(*) FROM cfo WHERE b IS NULL`); got != "1" {
		t.Errorf("%s nulls", got)
	}
	mustFrom(t, s, `COPY cfo FROM STDIN (HEADER match)`, "COPY 1", "a\tb\n9\tz\n")
	mustFrom(t, s, `COPY cfo FROM STDIN (HEADER)`, "COPY 0", "only a header\n")
	_, err := runFrom(s, `COPY cfo FROM STDIN (HEADER match)`, "b\ta\n1\tx\n")
	wantWhere(t, err, "22P04", `column name mismatch in header line field 1: got "b", expected "a"`, `COPY cfo, line 1: "b	a"`)
	// Errors of the options come before CopyInResponse, with their position.
	c, err := runFrom(s, `COPY cfo FROM STDIN (FORMAT foo)`, "1\tx\n")
	pe := wantErr(t, err, "22023", `COPY format "foo" not recognized`)
	if pe.Position != 22 || c.inBegun {
		t.Errorf("position %d, CopyIn %v", pe.Position, c.inBegun)
	}
}

// TestCopyFromTypes checks each field with the input function of its type and its type modifier.
func TestCopyFromTypes(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cft (v varchar(5), c char(3), f float8, b bool, by bytea, ia int[], ts text)`)
	mustFrom(t, s, `COPY cft FROM STDIN`, "COPY 3",
		"abcde\tab\t1.5e3\tyes\t\\\\x4142\t{1,2,NULL}\ta\\tb\n"+
			"\\N\t\\N\tNaN\t\\N\t\\N\t\\N\t\\N\n"+
			"\xc3\xa9\tx y\t-Infinity\tf\t\\\\x\t{}\t\n")
	got := cell(t, s, `SELECT string_agg(coalesce(v, '-') || '|' || coalesce(length(c)::text, '-') || '|' || coalesce(c || '.', '-') || '|' || f || '|' || coalesce(b::text, '-') || '|' || coalesce(length(by)::text, '-') || '|' || coalesce(ia::text, '-') || '|' || coalesce(ts, '-'), ';' ORDER BY f) FROM cft`)
	want := "é|3|x y.|-Infinity|false|0|{}|;abcde|2|ab.|1500|true|2|{1,2,NULL}|a\tb;-|-|-|NaN|-|-|-|-"
	if got != want {
		t.Errorf("rows %q, want %q", got, want)
	}
	for _, tc := range []struct{ data, msg, where string }{
		{"abcdef\tx\t1\tt\t\\\\x\t{}\tt\n", "value too long for type character varying(5)", `COPY cft, line 1, column v: "abcdef"`},
		{"a\txxxx\t1\tt\t\\\\x\t{}\tt\n", "value too long for type character(3)", `COPY cft, line 1, column c: "xxxx"`},
		{"a\tb\t1\tmaybe\t\\\\x\t{}\tt\n", `invalid input syntax for type boolean: "maybe"`, `COPY cft, line 1, column b: "maybe"`},
		{"a\tb\t1\tt\t\\\\xZZ\t{}\tt\n", `invalid hexadecimal digit: "Z"`, `COPY cft, line 1, column by: "\xZZ"`},
		{"a\tb\t1\tt\t\\\\x\t{1,x}\tt\n", `invalid input syntax for type integer: "x"`, `COPY cft, line 1, column ia: "{1,x}"`},
	} {
		_, err := runFrom(s, `COPY cft FROM STDIN`, tc.data)
		pe := errOf(t, err)
		if pe.Message != tc.msg || pe.Where != tc.where {
			t.Errorf("%q: %s %q CONTEXT %q, want %q CONTEXT %q", tc.data, pe.Code, pe.Message, pe.Where, tc.msg, tc.where)
		}
	}
	if got := count(t, s, "cft"); got != "3" {
		t.Errorf("failed COPYs left rows: %s", got)
	}
}

// TestCopyFromContext checks the CONTEXT of each kind of error and that a failed COPY loads nothing.
func TestCopyFromContext(t *testing.T) {
	s := open(t, nil)
	long := strings.Repeat("x", 130)
	mustRun(t, s, `CREATE TABLE cfx_nn (a int, b int NOT NULL, c text)`)
	mustRun(t, s, `CREATE TABLE cfx_chk (a int CHECK (a > 0), t text)`)
	mustRun(t, s, `CREATE TABLE cfx_uq (id int PRIMARY KEY, t text, u int UNIQUE)`)
	mustRun(t, s, `INSERT INTO cfx_uq VALUES (1, 'existing', 100)`)
	mustRun(t, s, `CREATE TABLE cfx_parent (id int PRIMARY KEY)`)
	mustRun(t, s, `INSERT INTO cfx_parent VALUES (1), (2)`)
	mustRun(t, s, `CREATE TABLE cfx_child (id int, pid int REFERENCES cfx_parent)`)
	mustRun(t, s, `CREATE TABLE cfx_cols (a int, b int, c int)`)
	mustRun(t, s, `CREATE TABLE cfx_txt (a int, t text)`)
	for _, tc := range []struct {
		name, table, data, code, msg, where string
	}{
		{"conversion", "cfx_cols", "1\t2\t3\n4\tabc\t6\n", "22P02", `invalid input syntax for type integer: "abc"`, `COPY cfx_cols, line 2, column b: "abc"`},
		{"clipped column", "cfx_txt", long + "\tx\n", "22P02", `invalid input syntax for type integer: "` + long + `"`, `COPY cfx_txt, line 1, column a: "` + long[:100] + `..."`},
		{"missing", "cfx_cols", "1\t2\t3\n4\t5\n", "22P04", `missing data for column "c"`, "COPY cfx_cols, line 2: \"4\t5\""},
		{"extra", "cfx_cols", "1\t2\t3\t4\n", "22P04", "extra data after last expected column", "COPY cfx_cols, line 1: \"1\t2\t3\t4\""},
		{"not null", "cfx_nn", "1\t1\tok\n2\t\\N\tnull in b\n", "23502", `null value in column "b" of relation "cfx_nn" violates not-null constraint`, "COPY cfx_nn, line 2: \"2\t\\N\tnull in b\""},
		{"check", "cfx_chk", "1\tok\n-5\tbad\n", "23514", `new row for relation "cfx_chk" violates check constraint "cfx_chk_a_check"`, "COPY cfx_chk, line 2: \"-5\tbad\""},
		{"clipped line", "cfx_chk", "-1\t" + long + "\n", "23514", `new row for relation "cfx_chk" violates check constraint "cfx_chk_a_check"`, "COPY cfx_chk, line 1: \"-1\t" + long[:97] + "...\""},
		{"unique in the table", "cfx_uq", "2\tnew\t200\n1\tsame\t300\n", "23505", `duplicate key value violates unique constraint "cfx_uq_pkey"`, "COPY cfx_uq, line 2"},
		{"unique index", "cfx_uq", "2\tnew\t200\n3\tsame u\t200\n", "23505", `duplicate key value violates unique constraint "cfx_uq_u_key"`, "COPY cfx_uq, line 2"},
		{"unique in the data", "cfx_uq", "5\tfive\t500\n6\tsix\t600\n5\tagain\t700\n", "23505", `duplicate key value violates unique constraint "cfx_uq_pkey"`, "COPY cfx_uq, line 3"},
		{"foreign key", "cfx_child", "1\t1\n2\t2\n3\t9\n", "23503", `insert or update on table "cfx_child" violates foreign key constraint "cfx_child_pid_fkey"`, ""},
		{"end marker", "cfx_txt", "1\tone\n\\.x\n", "22P04", "end-of-copy marker is not alone on its line", "COPY cfx_txt, line 2"},
		{"carriage return", "cfx_txt", "1\tone\n2\ttwo\r\n3\tthree\n", "22P04", "literal carriage return found in data", "COPY cfx_txt, line 2"},
		{"bad UTF8", "cfx_txt", "1\tone\n2\t\xff\n", "22021", `invalid byte sequence for encoding "UTF8": 0xff`, "COPY cfx_txt, line 2"},
	} {
		_, err := runFrom(s, `COPY `+tc.table+` FROM STDIN`, tc.data)
		pe := errOf(t, err)
		if pe.Code != tc.code || pe.Message != tc.msg || pe.Where != tc.where {
			t.Errorf("%s: %s %q CONTEXT %q, want %s %q CONTEXT %q", tc.name, pe.Code, pe.Message, pe.Where, tc.code, tc.msg, tc.where)
		}
	}
	for _, tbl := range []string{"cfx_nn", "cfx_chk", "cfx_child", "cfx_cols", "cfx_txt"} {
		if got := count(t, s, tbl); got != "0" {
			t.Errorf("%s has %s rows after the failed COPYs", tbl, got)
		}
	}
	if got := count(t, s, "cfx_uq"); got != "1" {
		t.Errorf("cfx_uq has %s rows", got)
	}
	// The NOT NULL detail shows the row.
	_, err := runFrom(s, `COPY cfx_nn FROM STDIN`, "2\t\\N\tnull in b\n")
	if pe := errOf(t, err); pe.Detail != "Failing row contains (2, null, null in b)." {
		t.Errorf("detail %q", pe.Detail)
	}
}

// TestCopyFromErrorOrder checks which error a COPY reports when the rows before a bad line and the line itself
// both have one: PostgreSQL has found NOT NULL and CHECK at once, and unique keys only when it inserts.
func TestCopyFromErrorOrder(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfe_nn (a int NOT NULL, b int)`)
	_, err := runFrom(s, `COPY cfe_nn FROM STDIN`, "1\t1\n\\N\t2\nx\t3\n")
	wantWhere(t, err, "23502", `null value in column "a" of relation "cfe_nn" violates not-null constraint`, "COPY cfe_nn, line 2: \"\\N\t2\"")
	mustRun(t, s, `CREATE TABLE cfe_uq (a int PRIMARY KEY, b int)`)
	_, err = runFrom(s, `COPY cfe_uq FROM STDIN`, "1\t1\n1\t2\nx\t3\n")
	wantWhere(t, err, "22P02", `invalid input syntax for type integer: "x"`, `COPY cfe_uq, line 3, column a: "x"`)
	if got := count(t, s, "cfe_uq"); got != "0" {
		t.Errorf("rows %s", got)
	}
	// A unique violation in the third batch of 500 rows is on its own line.
	_, err = runFrom(s, `COPY cfe_uq FROM STDIN`, idLines(1, 1200)+"1200\tagain\n")
	wantWhere(t, err, "22P02", `invalid input syntax for type integer: "row 1"`, `COPY cfe_uq, line 1, column b: "row 1"`)
}

// TestCopyFromBatchErrors puts the failing row in the first, the third and the last position of batches.
func TestCopyFromBatchErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfq (id int PRIMARY KEY, v text)`)
	mustRun(t, s, `INSERT INTO cfq VALUES (1, 'first')`)
	batches := 0
	copyBatchHook = func() { batches++ }
	defer func() { copyBatchHook = nil }()
	for _, tc := range []struct {
		name, data string
		line       int
	}{
		{"first row of the first batch", "1\tdup\n" + idLines(2, 600), 1},
		{"third row of the first batch", idLines(2, 3) + "1\tdup\n" + idLines(4, 600), 3},
		{"row 500", idLines(2, 499) + "1\tdup\n" + idLines(500, 600), 499},
		{"first row of the second batch", idLines(2, 500) + "1\tdup\n" + idLines(501, 600), 500},
		{"third row of the third batch", idLines(2, 1001) + "1\tdup\n", 1001},
		{"duplicate within a batch", idLines(2, 300) + "7\tdup\n", 300},
		{"last row", idLines(2, 700) + "1\tdup\n", 700},
		{"third row of the last batch, after two that went in", idLines(2, 1003) + "1\tdup\n", 1003},
	} {
		_, err := runFrom(s, `COPY cfq FROM STDIN`, chop(tc.data, 4000)...)
		wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cfq_pkey"`, "COPY cfq, line "+strconv.Itoa(tc.line))
		if got := count(t, s, "cfq"); got != "1" {
			t.Errorf("%s: %s rows", tc.name, got)
		}
		if tc.line == 1003 && batches != 3 { // two full batches went in, and the failing one of 3 rows ran
			t.Errorf("%s: %d batches ran", tc.name, batches)
		}
		batches = 0
	}
}

func TestCopyFromKinds(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfk (a int)`)
	mustRun(t, s, `CREATE VIEW cfk_v AS SELECT a FROM cfk`)
	mustRun(t, s, `CREATE SEQUENCE cfk_s`)
	mustRun(t, s, `CREATE INDEX cfk_i ON cfk (a)`)
	// A view or a sequence is refused after CopyInResponse, as CopyFrom does.
	c, err := runFrom(s, `COPY cfk_v FROM STDIN`, "1\n")
	pe := wantErr(t, err, "42809", `cannot copy to view "cfk_v"`)
	if pe.Hint != "To enable copying to a view, provide an INSTEAD OF INSERT trigger." || !c.inBegun {
		t.Errorf("hint %q, CopyIn %v", pe.Hint, c.inBegun)
	}
	c, err = runFrom(s, `COPY cfk_s FROM STDIN`, "1\n")
	wantErr(t, err, "42809", `cannot copy to sequence "cfk_s"`)
	if !c.inBegun {
		t.Error("no CopyIn for the sequence")
	}
	// The rest is refused before it.
	for _, tc := range []struct{ sql, code, msg string }{
		{`COPY cfk_i FROM STDIN`, "42809", `cannot open relation "cfk_i"`},
		{`COPY nosuch FROM STDIN`, "42P01", `relation "nosuch" does not exist`},
		{`COPY cfk (nope) FROM STDIN`, "42703", `column "nope" of relation "cfk" does not exist`},
		{`COPY cfk (a, a) FROM STDIN`, "42701", `column "a" specified more than once`},
		{`COPY cfk FROM STDIN (DELIMITER 'ab')`, "0A000", "COPY delimiter must be a single one-byte character"},
		{`COPY cfk FROM STDIN (FORMAT csv)`, "0A000", `COPY format "csv" is not supported in pqlite yet`},
		{`COPY cfk FROM PROGRAM 'cat'`, "0A000", "COPY PROGRAM is not supported in pqlite yet"},
	} {
		c, err := runFrom(s, tc.sql, "1\n")
		wantErr(t, err, tc.code, tc.msg)
		if c.inBegun {
			t.Errorf("%s: CopyIn was sent", tc.sql)
		}
	}
	// The view is refused after the file opens, so a missing file is the error.
	missing := t.TempDir() + "/missing.data"
	_, err = run(s, `COPY cfk_v FROM '`+missing+`'`)
	wantErr(t, err, "58P01", `could not open file "`+missing+`" for reading: No such file or directory`)
}

// TestCopyFromDefaultsAndSerial loads into a serial column and checks that the sequence goes on after a COPY.
func TestCopyFromSerial(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfs (id serial PRIMARY KEY, v text)`)
	mustFrom(t, s, `COPY cfs (v) FROM STDIN`, "COPY 600", strings.Repeat("x\n", 600))
	if got := cell(t, s, `SELECT min(id) || ',' || max(id) FROM cfs`); got != "1,600" {
		t.Errorf("ids %s", got)
	}
	mustRun(t, s, `INSERT INTO cfs (v) VALUES ('after')`)
	if got := cell(t, s, `SELECT max(id) FROM cfs`); got != "601" {
		t.Errorf("max id %s", got)
	}
}

// TestCopyFromIdentity: COPY does not go through the rewriter's OVERRIDING check, so it loads the values that it is
// given into a GENERATED ALWAYS identity column, and takes nextval for the column it is not given
// (tests/regress/pg18/sql/identity.sql, "COPY tests").
func TestCopyFromIdentity(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfi (a int GENERATED ALWAYS AS IDENTITY, b text, c bigint)`)
	mustFrom(t, s, `COPY cfi FROM STDIN`, "COPY 2", "100\tfoo\t200\n101\tbar\t201\n")
	mustFrom(t, s, `COPY cfi (b, c) FROM STDIN`, "COPY 2", "foo2\t202\nbar2\t203\n")
	if got := cell(t, s, `SELECT string_agg(a || b, ',' ORDER BY c) FROM cfi`); got != "100foo,101bar,1foo2,2bar2" {
		t.Errorf("rows %s", got)
	}
}

func TestCopyFromTransactions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cftx (id int PRIMARY KEY, note text)`)
	// Rows are visible in the block and vanish with ROLLBACK.
	mustRun(t, s, `BEGIN`)
	mustFrom(t, s, `COPY cftx FROM STDIN`, "COPY 2", "1\tone\n2\ttwo\n")
	if got := count(t, s, "cftx"); got != "2" {
		t.Errorf("in the block: %s", got)
	}
	mustRun(t, s, `ROLLBACK`)
	if got := count(t, s, "cftx"); got != "0" {
		t.Errorf("after ROLLBACK: %s", got)
	}
	// ROLLBACK TO undoes the rows after the savepoint only, also when a COPY failed.
	mustRun(t, s, `BEGIN`)
	mustFrom(t, s, `COPY cftx FROM STDIN`, "COPY 2", "10\tten\n11\televen\n")
	mustRun(t, s, `SAVEPOINT a`)
	mustFrom(t, s, `COPY cftx FROM STDIN`, "COPY 1", "12\ttwelve\n")
	_, err := runFrom(s, `COPY cftx FROM STDIN`, "13\tok\n10\tduplicate\n")
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cftx_pkey"`, "COPY cftx, line 2")
	// The block has failed: nothing runs and no CopyInResponse is sent.
	c, err := runFrom(s, `COPY cftx FROM STDIN`, "14\tx\n")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	if c.inBegun {
		t.Error("CopyIn in a failed block")
	}
	mustRun(t, s, `ROLLBACK TO a`)
	if got := cell(t, s, `SELECT string_agg(id::text, ',' ORDER BY id) FROM cftx`); got != "10,11" {
		t.Errorf("after ROLLBACK TO: %s", got)
	}
	mustFrom(t, s, `COPY cftx FROM STDIN`, "COPY 1", "14\tfourteen\n")
	mustRun(t, s, `RELEASE a`)
	mustRun(t, s, `COMMIT`)
	if got := cell(t, s, `SELECT string_agg(id::text, ',' ORDER BY id) FROM cftx`); got != "10,11,14" {
		t.Errorf("after COMMIT: %s", got)
	}
	// A failed COPY outside a block leaves nothing, and the next statement runs.
	_, err = runFrom(s, `COPY cftx FROM STDIN`, "60\tsixty\n10\tduplicate\n")
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "cftx_pkey"`)
	if got := count(t, s, "cftx"); got != "3" {
		t.Errorf("after the failed COPY: %s", got)
	}
	// COPY after DML in the block sees it, and the other way round.
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `INSERT INTO cftx VALUES (80, 'inserted')`)
	mustFrom(t, s, `COPY cftx FROM STDIN`, "COPY 1", "81\tcopied\n")
	mustRun(t, s, `DELETE FROM cftx WHERE id = 80`)
	if got := cell(t, s, `SELECT count(*) FROM cftx WHERE id >= 80`); got != "1" {
		t.Errorf("rows >= 80: %s", got)
	}
	mustRun(t, s, `COMMIT`)
}

func TestCopyFromReadOnly(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfr (id int)`)
	for _, setup := range []string{`BEGIN READ ONLY`, `BEGIN; SET TRANSACTION READ ONLY`} {
		mustRun(t, s, setup)
		c, err := runFrom(s, `COPY cfr FROM STDIN`, "1\n")
		wantErr(t, err, "25006", "cannot execute COPY FROM in a read-only transaction")
		if c.inBegun {
			t.Error("CopyIn in a read-only transaction")
		}
		mustRun(t, s, `ROLLBACK`)
	}
	mustRun(t, s, `SET default_transaction_read_only = on`)
	_, err := runFrom(s, `COPY cfr FROM STDIN`, "1\n")
	wantErr(t, err, "25006", "cannot execute COPY FROM in a read-only transaction")
	// The relation comes first, and the options after it.
	_, err = runFrom(s, `COPY nosuch FROM STDIN`, "1\n")
	wantErr(t, err, "42P01", `relation "nosuch" does not exist`)
	_, err = runFrom(s, `COPY cfr FROM STDIN (FORMAT foo)`, "1\n")
	wantErr(t, err, "25006", "cannot execute COPY FROM in a read-only transaction")
	// The column list comes before both (copy.c:197, 342).
	_, err = runFrom(s, `COPY cfr (nope) FROM STDIN`, "1\n")
	wantErr(t, err, "42703", `column "nope" of relation "cfr" does not exist`)
	_, err = runFrom(s, `COPY cfr (nope) FROM STDIN (FORMAT foo)`, "1\n")
	wantErr(t, err, "42703", `column "nope" of relation "cfr" does not exist`)
	mustRun(t, s, `SET default_transaction_read_only = off`)
	_, err = runFrom(s, `COPY cfr (nope) FROM STDIN (FORMAT foo)`, "1\n")
	wantErr(t, err, "42703", `column "nope" of relation "cfr" does not exist`)
	mustFrom(t, s, `COPY cfr FROM STDIN`, "COPY 1", "1\n")
}

// TestCopyFromClient covers the client ending the COPY with CopyFail, and the end marker followed by one.
func TestCopyFromClient(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfl (id int, v text)`)
	for _, tc := range []struct {
		name  string
		in    []string
		where string
	}{
		{"before data", nil, "COPY cfl, line 1"},
		{"after lines", []string{"1\ta\n2\tb\n"}, "COPY cfl, line 3"},
		{"inside a line", []string{"1\ta\n2\t"}, "COPY cfl, line 2"},
		{"after the end marker", []string{"1\ta\n\\.\n"}, "COPY cfl, line 2"},
	} {
		c := &copyCapture{in: tc.in, end: pgerr.New("57014", "COPY from stdin failed: client said so")}
		err := s.Simple(context.Background(), `COPY cfl FROM STDIN`, c)
		wantWhere(t, err, "57014", "COPY from stdin failed: client said so", tc.where)
		if got := count(t, s, "cfl"); got != "0" {
			t.Errorf("%s: %s rows", tc.name, got)
		}
	}
	// A connection that goes away is 08006.
	c := &copyCapture{in: []string{"1\ta\n"}, end: pgerr.New("08006", "unexpected EOF on client connection with an open transaction")}
	wantErr(t, s.Simple(context.Background(), `COPY cfl FROM STDIN`, c), "08006", "unexpected EOF on client connection with an open transaction")
}

func TestCopyFromTimeouts(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfm (id int, v text)`)
	mustRun(t, s, `SET statement_timeout = 50`)
	// The client sends two lines and then nothing: the timeout ends the wait for the next message.
	c := &copyCapture{in: []string{"1\ta\n2\tb\n"}, idle: true}
	start := time.Now()
	err := s.Simple(context.Background(), `COPY cfm FROM STDIN`, c)
	wantWhere(t, err, "57014", "canceling statement due to statement timeout", "COPY cfm, line 3")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	if got := count(t, s, "cfm"); got != "0" {
		t.Errorf("%s rows", got)
	}
	// The data is complete but the batch runs after the timeout.
	c = &copyCapture{in: []string{idLines(1, 10)}, onRead: func(n int) {
		if n == 1 {
			time.Sleep(80 * time.Millisecond)
		}
	}}
	err = s.Simple(context.Background(), `COPY cfm FROM STDIN`, c)
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if got := count(t, s, "cfm"); got != "0" {
		t.Errorf("%s rows", got)
	}
	// A cancel ends the wait too.
	mustRun(t, s, `SET statement_timeout = 0`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	err = s.Simple(ctx, `COPY cfm FROM STDIN`, &copyCapture{idle: true})
	wantErr(t, err, "57014", "canceling statement due to user request")
	mustFrom(t, s, `COPY cfm FROM STDIN`, "COPY 1", "1\ta\n")
}

func TestCopyFromMemory(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfy (id int, v text)`)
	mustRun(t, s, `SET pqlite.statement_mem = '64kB'`)
	// One message that outgrows the reader's share.
	_, err := runFrom(s, `COPY cfy FROM STDIN`, "1\t"+strings.Repeat("x", 100<<10)+"\n")
	wantWhere(t, err, "53200", "out of memory", "COPY cfy, line 1")
	// Many rows that outgrow the batch's.
	_, err = runFrom(s, `COPY cfy FROM STDIN`, chop(strings.Repeat("1\t"+strings.Repeat("y", 200)+"\n", 500), 4000)...)
	pe := wantErr(t, err, "53200", "out of memory")
	if pe.Where == "" {
		t.Error("no CONTEXT")
	}
	// Rows that fit run in several batches, which release what they hold.
	mustFrom(t, s, `COPY cfy FROM STDIN`, "COPY 1500", chop(strings.Repeat("1\tz\n", 1500), 1000)...)
	if got := count(t, s, "cfy"); got != "1500" {
		t.Errorf("%s rows", got)
	}
	// A batch ends at about 1 MB of field text, so that wide rows do not wait for 500 of them.
	mustRun(t, s, `SET pqlite.statement_mem = '16MB'`)
	big := strings.Repeat("w", 200<<10)
	mustFrom(t, s, `COPY cfy FROM STDIN`, "COPY 12", chop(strings.Repeat("2\t"+big+"\n", 12), 64<<10)...)
}

// TestCopyFromLockTimeout checks that the wait for the writer is over before CopyInResponse.
func TestCopyFromLockTimeout(t *testing.T) {
	a, b := openShared(t)
	mustRun(t, a, `CREATE TABLE cfw_t (id int)`)
	mustRun(t, a, `BEGIN`)
	mustRun(t, a, `INSERT INTO cfw_t VALUES (1)`)
	mustRun(t, b, `SET lock_timeout = 50`)
	c, err := runFrom(b, `COPY cfw_t FROM STDIN`, "2\n")
	wantErr(t, err, "55P03", "canceling statement due to lock timeout")
	if c.inBegun {
		t.Error("CopyIn before the lock")
	}
	mustRun(t, a, `COMMIT`)
	mustFrom(t, b, `COPY cfw_t FROM STDIN`, "COPY 1", "2\n")
}

func TestCopyFromFile(t *testing.T) {
	s := open(t, nil)
	dir := t.TempDir()
	write := func(name, data string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mustRun(t, s, `CREATE TABLE cff (id int PRIMARY KEY, v text)`)
	p := write("a.data", idLines(1, 1201))
	c := mustRun(t, s, `COPY cff FROM '`+p+`'`)
	if !slices.Equal(c.tags, []string{"COPY 1201"}) {
		t.Errorf("tags %v", c.tags)
	}
	if got := cell(t, s, `SELECT count(*) || ' ' || sum(id) FROM cff`); got != "1201 721801" {
		t.Errorf("table: %s", got)
	}
	// The end marker ends a file too, a header is skipped, and an empty file loads nothing.
	mustRun(t, s, `CREATE TABLE cff2 (id int, v text)`)
	if c := mustRun(t, s, `COPY cff2 FROM '`+write("b.data", "h\th\n1\tone\n\\.\nrest\n")+`' (HEADER)`); c.tags[0] != "COPY 1" {
		t.Errorf("tags %v", c.tags)
	}
	if c := mustRun(t, s, `COPY cff2 FROM '`+write("empty.data", "")+`'`); c.tags[0] != "COPY 0" {
		t.Errorf("tags %v", c.tags)
	}
	// A relative path is relative to the working directory of the server.
	t.Chdir(dir)
	write("rel.data", "7\tseven\n")
	if c := mustRun(t, s, `COPY cff2 FROM 'rel.data'`); c.tags[0] != "COPY 1" {
		t.Errorf("tags %v", c.tags)
	}
	// An error in the data has the CONTEXT, and nothing is loaded.
	bad := write("bad.data", "1\tone\nx\ttwo\n")
	_, err := run(s, `COPY cff2 FROM '`+bad+`'`)
	wantWhere(t, err, "22P02", `invalid input syntax for type integer: "x"`, `COPY cff2, line 2, column id: "x"`)
	// Errors of the file.
	_, err = run(s, `COPY cff2 FROM '`+dir+`/nosuch.data'`)
	pe := wantErr(t, err, "58P01", `could not open file "`+dir+`/nosuch.data" for reading: No such file or directory`)
	if !strings.HasPrefix(pe.Hint, "COPY FROM instructs the PostgreSQL server process to read a file.") {
		t.Errorf("hint %q", pe.Hint)
	}
	_, err = run(s, `COPY cff2 FROM '`+dir+`'`)
	wantErr(t, err, "42809", `"`+dir+`" is a directory`)
	// The checks before the file come first.
	_, err = run(s, `COPY cff2 (nope) FROM '`+dir+`/nosuch.data'`)
	wantErr(t, err, "42703", `column "nope" of relation "cff2" does not exist`)
	if got := count(t, s, "cff2"); got != "2" {
		t.Errorf("cff2 has %s rows", got)
	}
}

// TestCopyFromExtended runs COPY FROM through Parse, Bind and Execute.
func TestCopyFromExtended(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustRun(t, s, `CREATE TABLE cfp (id int PRIMARY KEY, v text)`)
	mustParse(t, s, "c", `COPY cfp FROM STDIN`)
	for i, data := range []string{"1\tone\n2\ttwo\n", "3\tthree\n"} {
		if err := s.Bind(ctx, "", "c", nil, nil, []int16{7}); err != nil {
			t.Fatal(err)
		}
		cols, rows, err := s.DescribePortal(ctx, "")
		if err != nil || len(cols) != 0 || rows {
			t.Fatalf("Describe: %v, %v, %v", cols, rows, err)
		}
		c := &copyCapture{in: []string{data}}
		if _, err := s.Execute(ctx, "", 1, c); err != nil {
			t.Fatalf("Execute %d: %v", i, err)
		}
		if !c.inBegun || c.inCols != 2 || !slices.Equal(c.tags, []string{"COPY " + strconv.Itoa(2-i)}) {
			t.Errorf("Execute %d: CopyIn %v with %d columns, tags %v", i, c.inBegun, c.inCols, c.tags)
		}
		mustSync(t, s)
	}
	if got := count(t, s, "cfp"); got != "3" {
		t.Errorf("rows %s", got)
	}
	// An error ends the implicit transaction at Sync, and the rows of the failed COPY do not stay.
	if err := s.Bind(ctx, "", "c", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, err := s.Execute(ctx, "", 0, &copyCapture{in: []string{"4\tfour\n1\tdup\n"}})
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cfp_pkey"`, "COPY cfp, line 2")
	mustSync(t, s)
	if got := count(t, s, "cfp"); got != "3" {
		t.Errorf("rows %s after the failed COPY", got)
	}
}

// TestCopyFromTransactionTimeout checks that the FATAL of transaction_timeout ends a COPY that waits for the
// client, without the CONTEXT of a line.
func TestCopyFromTransactionTimeout(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfz (id int)`)
	mustRun(t, s, `SET transaction_timeout = 80`)
	mustRun(t, s, `BEGIN`)
	err := s.Simple(context.Background(), `COPY cfz FROM STDIN`, &copyCapture{in: []string{"1\n"}, idle: true})
	pe := wantErr(t, err, "25P04", "terminating connection due to transaction timeout")
	if pe.Severity != "FATAL" || pe.Where != "" {
		t.Errorf("severity %q, CONTEXT %q", pe.Severity, pe.Where)
	}
}

func TestCopyUnnumber(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{`INSERT INTO "t?1" (a, b) VALUES (?1, ?2), (?3, '?4')`, `INSERT INTO "t?1" (a, b) VALUES (?, ?), (?, '?4')`, true},
		{`SELECT ?1, ?2, ?3`, `SELECT ?, ?, ?`, true},
		{`SELECT ?2, ?1`, `SELECT ?2, ?1`, false},
		{`SELECT ?1, ?1`, `SELECT ?1, ?1`, false},
		{`SELECT 1`, `SELECT 1`, false},
		{`SELECT [a?9], "b?9", ?1`, `SELECT [a?9], "b?9", ?`, true},
	} {
		if got, ok := unnumber(c.in); got != c.want || ok != c.ok {
			t.Errorf("unnumber(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// TestCopyFromForeignKeys: a foreign key is tested after the whole batch, also for the rows at the end of the data, and
// it does not hide the error of a later row when the batch is run again to find it.
func TestCopyFromForeignKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE tree (id int PRIMARY KEY, parent int REFERENCES tree, v int UNIQUE)`)
	mustFrom(t, s, `COPY tree FROM STDIN`, "COPY 2", "2\t1\t20\n1\t\\N\t10\n")
	mustRun(t, s, `DELETE FROM tree`)
	// Five rows at the end, each the child of the next.
	mustFrom(t, s, `COPY tree FROM STDIN`, "COPY 5", "1\t2\t1\n2\t3\t2\n3\t4\t3\n4\t5\t4\n5\t\\N\t5\n")
	mustRun(t, s, `DELETE FROM tree`)
	// Full batches, with the parents of a batch in it.
	var b strings.Builder
	for i := 1; i <= 1000; i++ {
		parent := `\N`
		if i%2 == 1 {
			parent = strconv.Itoa(i + 1)
		}
		fmt.Fprintf(&b, "%d\t%s\t%d\n", i, parent, i)
	}
	mustFrom(t, s, `COPY tree FROM STDIN`, "COPY 1000", chop(b.String(), 997)...)
	mustRun(t, s, `DELETE FROM tree`)

	// A later row has the error, the earlier one a parent that comes after it.
	_, err := runFrom(s, `COPY tree FROM STDIN`, "2\t1\t1\n1\t\\N\t2\n3\t1\t1\n")
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "tree_v_key"`, "COPY tree, line 3")
	_, err = runFrom(s, `COPY tree FROM STDIN`, "2\t1\t1\n1\t\\N\t2\n3\t1\t\\N\n3\t1\t3\n")
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "tree_pkey"`)
	// Only the foreign key fails: no CONTEXT, for one row, a few and a full batch.
	for _, data := range []string{"1\t5\t1\n", "2\t1\t1\n1\t\\N\t2\n3\t7\t3\n", strings.Replace(idLines(1, 499), "\trow ", "\t1\t", 499) + "500\t9999\t500\n"} {
		_, err = runFrom(s, `COPY tree FROM STDIN`, chop(data, 997)...)
		pe := wantErr(t, err, "23503", `insert or update on table "tree" violates foreign key constraint "tree_parent_fkey"`)
		if pe.Where != "" {
			t.Errorf("CONTEXT %q", pe.Where)
		}
	}
	// The foreign key that the rows have left over is not deferred any longer.
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `SAVEPOINT a`)
	_, err = runFrom(s, `COPY tree FROM STDIN`, "2\t1\t1\n1\t\\N\t2\n3\t7\t3\n")
	wantErr(t, err, "23503", `insert or update on table "tree" violates foreign key constraint "tree_parent_fkey"`)
	mustRun(t, s, `ROLLBACK TO a`)
	_, err = run(s, `INSERT INTO tree VALUES (50, 99, 50)`)
	wantErr(t, err, "23503", `insert or update on table "tree" violates foreign key constraint "tree_parent_fkey"`)
	mustRun(t, s, `ROLLBACK`)
	if got := count(t, s, "tree"); got != "0" {
		t.Errorf("%s rows", got)
	}
}

// TestCopyFromPending: the rows that wait when the client fails the COPY are inserted first, and an error of a row is
// reported before the failure (copyfrom.c:1361), but a unique key is not tested yet.
func TestCopyFromPending(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfp (a int, b int NOT NULL)`)
	c := &copyCapture{in: []string{"1\t\\N\n"}, end: pgerr.New("57014", "COPY from stdin failed: client said so")}
	err := s.Simple(context.Background(), `COPY cfp FROM STDIN`, c)
	wantWhere(t, err, "23502", `null value in column "b" of relation "cfp" violates not-null constraint`, "COPY cfp, line 1: \"1\t\\N\"")
	// A good row does not change the failure, and a unique key that fails is not reported.
	mustRun(t, s, `CREATE TABLE cfp2 (a int PRIMARY KEY)`)
	mustRun(t, s, `INSERT INTO cfp2 VALUES (1)`)
	c = &copyCapture{in: []string{"1\n"}, end: pgerr.New("57014", "COPY from stdin failed: client said so")}
	wantWhere(t, s.Simple(context.Background(), `COPY cfp2 FROM STDIN`, c), "57014", "COPY from stdin failed: client said so", "COPY cfp2, line 2")
	// The same for an error in the data of a later line.
	_, err = runFrom(s, `COPY cfp FROM STDIN`, "1\t\\N\nx\ty\n")
	wantWhere(t, err, "23502", `null value in column "b" of relation "cfp" violates not-null constraint`, "COPY cfp, line 1: \"1\t\\N\"")
}

// TestCopyFromRegclass: a reg* column takes a name, which is looked up on the snapshot of the COPY.
func TestCopyFromRegclass(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfg (a int, r regclass)`)
	mustRun(t, s, `CREATE TABLE cfg_target (a int)`)
	mustFrom(t, s, `COPY cfg FROM STDIN`, "COPY 3", "1\tcfg_target\n2\t\"cfg_target\"\n3\t"+"1234\n")
	if got := cell(t, s, `SELECT count(*) FROM cfg WHERE r = 'cfg_target'::regclass`); got != "2" {
		t.Errorf("%s rows name the table", got)
	}
	_, err := runFrom(s, `COPY cfg FROM STDIN`, "1\tnosuch\n")
	wantWhere(t, err, "42P01", `relation "nosuch" does not exist`, `COPY cfg, line 1, column r: "nosuch"`)
	mustRun(t, s, `CREATE TABLE cfg2 (t regtype)`)
	mustFrom(t, s, `COPY cfg2 FROM STDIN`, "COPY 1", "int4\n")
	if got := cell(t, s, `SELECT t::oid FROM cfg2`); got != "23" {
		t.Errorf("regtype column holds %s, want 23", got)
	}
	_, err = runFrom(s, `COPY cfg2 FROM STDIN`, "nosuch\n")
	wantWhere(t, err, "42704", `type "nosuch" does not exist`, `COPY cfg2, line 1, column t: "nosuch"`)
}

// TestCopyFromInterrupt: a statement that is interrupted while it inserts has the line that the COPY has read.
func TestCopyFromInterrupt(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfi (id int PRIMARY KEY, v text)`)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { copyBatchHook = nil }()
	n := 0
	copyBatchHook = func() {
		if n++; n == 2 {
			cancel()
		}
	}
	err := s.Simple(ctx, `COPY cfi FROM STDIN`, &copyCapture{in: chop(idLines(1, 1200), 997)})
	wantWhere(t, err, "57014", "canceling statement due to user request", "COPY cfi, line 1000")
	copyBatchHook = nil
	if got := count(t, s, "cfi"); got != "0" {
		t.Errorf("%s rows after the interrupt", got)
	}
	// The session works on, and the rows are what the data has.
	mustFrom(t, s, `COPY cfi FROM STDIN`, "COPY 1200", chop(idLines(1, 1200), 997)...)
}

// TestCopyFromSequence: a batch that fails for a unique key has drawn the sequence values of all its rows, as
// PostgreSQL 18 does (it computes the defaults of the rows that it buffers before it inserts them): 7 is the last value
// there after the rows 10, 11, 2 and 12 of the batch, and nextval gives 8 (U7).
func TestCopyFromSequence(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfsq (id serial, v int UNIQUE)`)
	mustRun(t, s, `INSERT INTO cfsq (v) VALUES (1), (2), (3)`)
	_, err := runFrom(s, `COPY cfsq (v) FROM STDIN`, "10\n11\n2\n12\n")
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cfsq_v_key"`, "COPY cfsq, line 3")
	if got := cell(t, s, `SELECT nextval('cfsq_id_seq')`); got != "8" {
		t.Errorf("nextval is %s, PostgreSQL gives 8", got)
	}
	// A row that fails for NOT NULL is found when it is read, and the rows after it have drawn nothing.
	mustRun(t, s, `CREATE TABLE cfsq2 (id serial, v int NOT NULL)`)
	_, err = runFrom(s, `COPY cfsq2 (v) FROM STDIN`, "10\n\\N\n12\n")
	wantErr(t, err, "23502", `null value in column "v" of relation "cfsq2" violates not-null constraint`)
	if got := cell(t, s, `SELECT nextval('cfsq2_id_seq')`); got != "3" {
		t.Errorf("nextval is %s", got)
	}
}

// TestCopyFromSequenceRollback: the rows that a failed batch draws after TRUNCATE ... RESTART IDENTITY do not go back
// into the sequence when the transaction rolls back: PostgreSQL has last_value 10 again (S4-1).
func TestCopyFromSequenceRollback(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cfsr (id serial PRIMARY KEY, u int UNIQUE)`)
	mustRun(t, s, `INSERT INTO cfsr (u) VALUES (101),(102),(103),(104),(105),(106),(107),(108),(109),(110)`)
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `TRUNCATE cfsr RESTART IDENTITY`)
	_, err := runFrom(s, `COPY cfsr (u) FROM STDIN`, "1\n2\n2\n3\n4\n5\n")
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cfsr_u_key"`, "COPY cfsr, line 3")
	mustRun(t, s, `ROLLBACK`)
	if got := cell(t, s, `SELECT last_value FROM cfsr_id_seq`); got != "10" {
		t.Errorf("last_value is %s, PostgreSQL has 10", got)
	}
	mustRun(t, s, `INSERT INTO cfsr (u) VALUES (999)`)
}

// TestCopyFromTriggers: a COPY into a table with triggers fires the statement triggers once, the BEFORE ROW triggers
// for each line as it is read (a row that one returns NULL for is not counted), and the AFTER ROW triggers at the end,
// as PostgreSQL does (the expected notices are PostgreSQL 18.7's). A line that fails shows the notices of the lines before
// it once, and the CONTEXT of the line.
func TestCopyFromTriggers(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE cp_par (id int PRIMARY KEY);
		INSERT INTO cp_par VALUES (1), (2);
		CREATE TABLE cp_t (id int PRIMARY KEY, v text, p int REFERENCES cp_par(id));
		CREATE FUNCTION cp_r() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE '% % %', TG_NAME, TG_WHEN, NEW.id; IF NEW.v = 'fail' THEN RAISE EXCEPTION 'boom %', NEW.id; END IF; IF NEW.v = 'skip' THEN RETURN NULL; END IF; RETURN NEW; END $$;
		CREATE FUNCTION cp_s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'S % % rows=%', TG_NAME, TG_WHEN, (SELECT count(*) FROM cp_t); IF TG_ARGV[0] = 'fail' THEN RAISE EXCEPTION 'stmt fail'; END IF; RETURN NULL; END $$;
		CREATE TRIGGER a_bs BEFORE INSERT ON cp_t FOR EACH STATEMENT EXECUTE FUNCTION cp_s('ok');
		CREATE TRIGGER b_br BEFORE INSERT ON cp_t FOR EACH ROW EXECUTE FUNCTION cp_r();
		CREATE TRIGGER c_ar AFTER INSERT ON cp_t FOR EACH ROW EXECUTE FUNCTION cp_r();
		CREATE TRIGGER d_as AFTER INSERT ON cp_t FOR EACH STATEMENT EXECUTE FUNCTION cp_s('ok');
	`)
	table := func(want ...string) {
		t.Helper()
		var rows [][]string
		for i := 0; i+2 < len(want); i += 3 {
			rows = append(rows, want[i:i+3])
		}
		assertRows(t, rowsText(t, s, `SELECT id, v, p FROM cp_t ORDER BY id`), rows)
	}
	notices := func(c *copyCapture, want ...string) {
		t.Helper()
		if got := noticeMsgs(&c.capture); !slices.Equal(got, want) {
			t.Errorf("notices\n got %q\nwant %q", got, want)
		}
	}
	c := mustFrom(t, s, `COPY cp_t FROM STDIN`, "COPY 2", "1\ta\t1\n2\tskip\t1\n3\tc\t2\n")
	notices(c, "S a_bs BEFORE rows=0", "b_br BEFORE 1", "b_br BEFORE 2", "b_br BEFORE 3", "c_ar AFTER 1", "c_ar AFTER 3", "S d_as AFTER rows=2")
	table("1", "a", "1", "3", "c", "2")

	c, err := runFrom(s, `COPY cp_t FROM STDIN`, "4\td\t1\n5\tfail\t1\n6\tf\t1\n")
	wantWhere(t, err, "P0001", "boom 5", "PL/pgSQL function cp_r() line 1 at RAISE\nCOPY cp_t, line 2: \"5\tfail\t1\"")
	notices(c, "S a_bs BEFORE rows=2", "b_br BEFORE 4", "b_br BEFORE 5")

	c, err = runFrom(s, `COPY cp_t FROM STDIN`, "7\tg\t1\nx\th\t1\n")
	wantWhere(t, err, "22P02", `invalid input syntax for type integer: "x"`, "COPY cp_t, line 2, column id: \"x\"")
	notices(c, "S a_bs BEFORE rows=2", "b_br BEFORE 7")

	// A foreign key is tested when the lines are done, and has no CONTEXT.
	c, err = runFrom(s, `COPY cp_t FROM STDIN`, "8\tg\t9\n")
	wantWhere(t, err, "23503", `insert or update on table "cp_t" violates foreign key constraint "cp_t_p_fkey"`, "")
	notices(c, "S a_bs BEFORE rows=2", "b_br BEFORE 8")

	c, err = runFrom(s, `COPY cp_t FROM STDIN`, "9\tg\t1\n1\th\t1\n")
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cp_t_pkey"`, "COPY cp_t, line 2: \"1\th\t1\"")
	notices(c, "S a_bs BEFORE rows=2", "b_br BEFORE 9", "b_br BEFORE 1")
	table("1", "a", "1", "3", "c", "2")

	// Statement triggers only: the rows go in by batches, and the triggers fire once.
	mustRun(t, s, `DROP TRIGGER c_ar ON cp_t; DROP TRIGGER b_br ON cp_t`)
	c = mustFrom(t, s, `COPY cp_t FROM STDIN`, "COPY 2", "10\ta\t1\n11\tb\t1\n")
	notices(c, "S a_bs BEFORE rows=2", "S d_as AFTER rows=4")
	// An error of an AFTER STATEMENT trigger undoes the rows, and has no CONTEXT of the COPY.
	mustRun(t, s, `ALTER TABLE cp_t DISABLE TRIGGER a_bs; ALTER TABLE cp_t DISABLE TRIGGER d_as; CREATE TRIGGER e_as AFTER INSERT ON cp_t FOR EACH STATEMENT EXECUTE FUNCTION cp_s('fail')`)
	c, err = runFrom(s, `COPY cp_t FROM STDIN`, "12\ta\t1\n")
	wantWhere(t, err, "P0001", "stmt fail", "PL/pgSQL function cp_s() line 1 at RAISE")
	notices(c, "S e_as AFTER rows=5")
	table("1", "a", "1", "3", "c", "2", "10", "a", "1", "11", "b", "1")

	// Without BEFORE ROW triggers PostgreSQL inserts in batches, and a unique violation has the number of the line only;
	// the AFTER ROW triggers fire once for each of the many lines.
	mustRun(t, s, `
		CREATE TABLE cp_a (id int PRIMARY KEY);
		CREATE FUNCTION cp_a_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO cp_a_log VALUES (NEW.id); RETURN NULL; END $$;
		CREATE TABLE cp_a_log (id int);
		CREATE TRIGGER cp_a_ar AFTER INSERT ON cp_a FOR EACH ROW EXECUTE FUNCTION cp_a_fn();
		INSERT INTO cp_a VALUES (0);
	`)
	mustFrom(t, s, `COPY cp_a FROM STDIN`, "COPY 700", ids(1, 700))
	if got := cell(t, s, `SELECT count(*) FROM cp_a_log`); got != "701" {
		t.Errorf("AFTER ROW trigger ran %s times, want 701", got)
	}
	_, err = runFrom(s, `COPY cp_a FROM STDIN`, "5000\n0\n")
	wantWhere(t, err, "23505", `duplicate key value violates unique constraint "cp_a_pkey"`, "COPY cp_a, line 2")
}

// ids is the lines "i" for i from lo to hi.
func ids(lo, hi int) string {
	var b strings.Builder
	for i := lo; i <= hi; i++ {
		fmt.Fprintf(&b, "%d\n", i)
	}
	return b.String()
}
