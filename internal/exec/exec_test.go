package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // the XX000 logs of the tests that cause one
	os.Exit(testdb.Main(m))
}

// fakeOut is a wire.Results that records what the client would receive. A NULL value is "<NULL>".
type fakeOut struct {
	cols    []wire.Column
	rows    [][]string
	tags    []string
	descs   int
	onRow   func(n int, values [][]byte) error
	started bool
}

func (o *fakeOut) RowDescription(cols []wire.Column) {
	o.descs++
	o.cols = slices.Clone(cols)
}

func (o *fakeOut) DataRow(values [][]byte) error {
	row := make([]string, len(values))
	for i, v := range values {
		if v == nil {
			row[i] = "<NULL>"
		} else {
			row[i] = string(v)
		}
	}
	o.rows = append(o.rows, row)
	if o.onRow != nil {
		return o.onRow(len(o.rows), values)
	}
	return nil
}

func (o *fakeOut) Complete(tag string)   { o.tags = append(o.tags, tag) }
func (o *fakeOut) Empty()                {}
func (o *fakeOut) Notice(e *pgerr.Error) {}

// newCtx returns the ExecCtx of the writer connection of a fresh database.
func newCtx(t *testing.T) *rewrite.ExecCtx {
	t.Helper()
	w := open(t, false)
	return &rewrite.ExecCtx{Ctx: context.Background(), Conn: w, Fn: &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}}
}

func joined(rows [][]string) string {
	parts := make([]string, len(rows))
	for i, r := range rows {
		parts[i] = strings.Join(r, "|")
	}
	return strings.Join(parts, ";")
}

func intCol(name string) rewrite.Column {
	return rewrite.Column{Name: name, Type: pgoid.INT4OID, TypMod: -1, TypLen: 4}
}

func TestRunExecSQLReturns(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{
		Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT 1 AS c1, 'a' AS c2 UNION ALL SELECT NULL, ''`, Returns: true}},
		Result: []rewrite.Column{
			intCol("n"),
			{Name: "s", Type: pgoid.TEXTOID, TypMod: -1, TypLen: -1, TableOID: 1259, AttNum: 3},
		},
		Tag: "SELECT",
	}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 2" {
		t.Fatalf("tag %q, err %v", tag, err)
	}
	if got := joined(out.rows); got != "1|a;<NULL>|" {
		t.Errorf("rows %q", got)
	}
	if out.descs != 1 || len(out.cols) != 2 {
		t.Fatalf("descriptions %d, columns %d", out.descs, len(out.cols))
	}
	c0, c1 := out.cols[0], out.cols[1]
	if string(c0.Name) != "n" || c0.DataTypeOID != pgoid.INT4OID || c0.DataTypeSize != 4 || c0.TypeModifier != -1 || c0.TableOID != 0 || c0.Format != 0 {
		t.Errorf("column 1 %+v", c0)
	}
	if string(c1.Name) != "s" || c1.DataTypeOID != pgoid.TEXTOID || c1.DataTypeSize != -1 || c1.TableOID != 1259 || c1.TableAttributeNumber != 3 || c1.Format != 0 {
		t.Errorf("column 2 %+v", c1)
	}
}

func TestRunExecSQLWithoutReturns(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.ExecSQL{SQL: `CREATE TABLE tt (a INTEGER)`},
		rewrite.ExecSQL{SQL: `INSERT INTO tt VALUES (?1), (?2)`, Args: []rewrite.ArgRef{{Param: 2}, {Param: 1}}},
		rewrite.ExecSQL{SQL: `SELECT a AS c1 FROM tt ORDER BY a`, Returns: true},
	}, Result: []rewrite.Column{intCol("a")}}
	x.Params = []pgtypes.Datum{int64(7), int64(9)}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 2" || joined(out.rows) != "7;9" {
		t.Fatalf("tag %q, rows %q, err %v", tag, joined(out.rows), err)
	}
	// ?1 got Param 2 and ?2 got Param 1, so the table holds both either way; check the binding.
	wantRows(t, x.Conn, `SELECT group_concat(a) FROM (SELECT a FROM tt ORDER BY rowid)`, "9,7")
}

func TestRunParamOutOfRange(t *testing.T) {
	x := newCtx(t)
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT ?1`, Args: []rewrite.ArgRef{{Param: 1}}}}}
	_, err := Run(x, p, &fakeOut{}, nil)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.InternalError {
		t.Errorf("err %v", err)
	}
}

func tempTables(t *testing.T, c *sqlitex.Conn) string {
	t.Helper()
	got, err := query(c, `SELECT name FROM sqlite_temp_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, ",")
}

// A Materialize with Cols makes the table with those columns and fills it with INSERT OR IGNORE: of two rows
// with the same key the first stays (the worklist of an UPDATE ... FROM, plan WP2.6 Part D).
func TestRunMaterializeCols(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.Materialize{SQL: `SELECT 1 AS rid, ?1 AS v1 UNION ALL SELECT 1, 'dup' UNION ALL SELECT 2, 'two'`,
			Args: []rewrite.ArgRef{{Param: 1}}, Into: "pqlite_w1", Cols: "rid INTEGER PRIMARY KEY, v1"},
		rewrite.ExecSQL{SQL: `SELECT group_concat(rid || v1, ',') AS c1 FROM (SELECT * FROM pqlite_w1 ORDER BY rid)`, Returns: true},
	}, Result: []rewrite.Column{{Name: "s", Type: pgoid.TEXTOID, TypMod: -1, TypLen: -1}}}
	x.Params = []pgtypes.Datum{"one"}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 1" || joined(out.rows) != "1one,2two" {
		t.Fatalf("tag %q, rows %q, err %v", tag, joined(out.rows), err)
	}
	if got := tempTables(t, x.Conn); got != "" {
		t.Errorf("temp tables after success: %q", got)
	}

	// The INSERT fails: the table made before it is dropped too.
	p.Steps[0] = rewrite.Materialize{SQL: `SELECT * FROM nosuch`, Into: "pqlite_w1", Cols: "rid INTEGER PRIMARY KEY"}
	if _, err = Run(x, p, &fakeOut{}, nil); err == nil {
		t.Fatal("no error")
	}
	if got := tempTables(t, x.Conn); got != "" {
		t.Errorf("temp tables after error: %q", got)
	}
}

func TestRunMaterialize(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.Materialize{SQL: `SELECT ?1 AS a UNION ALL SELECT 2`, Args: []rewrite.ArgRef{{Param: 1}}, Into: "m_1"},
		rewrite.ExecSQL{SQL: `SELECT sum(a) AS c1 FROM m_1`, Returns: true},
	}, Result: []rewrite.Column{{Name: "s", Type: pgoid.INT8OID, TypMod: -1, TypLen: 8}}}
	x.Params = []pgtypes.Datum{int64(40)}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 1" || joined(out.rows) != "42" {
		t.Fatalf("tag %q, rows %q, err %v", tag, joined(out.rows), err)
	}
	if got := tempTables(t, x.Conn); got != "" {
		t.Errorf("temp tables after success: %q", got)
	}

	// A later step fails: the table is still dropped, and the step's error comes back.
	p.Steps = append(p.Steps, rewrite.ExecSQL{SQL: `SELECT * FROM nosuch`})
	if _, err = Run(x, p, &fakeOut{}, nil); err == nil {
		t.Fatal("no error")
	}
	if got := tempTables(t, x.Conn); got != "" {
		t.Errorf("temp tables after error: %q", got)
	}
}

func TestRunRowLoop(t *testing.T) {
	x := newCtx(t)
	var sum int64
	var first *pgtypes.Datum
	calls := 0
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.RowLoop{
		Source: rewrite.ExecSQL{SQL: `SELECT column1, column2 FROM (VALUES (1, 'a'), (2, NULL), (3, 'c'))`},
		Each: func(x *rewrite.ExecCtx, row []pgtypes.Datum) error {
			calls++
			if first == nil {
				first = &row[0]
			} else if first != &row[0] {
				t.Error("row slice not reused")
			}
			if len(row) != 2 {
				t.Errorf("row has %d values", len(row))
			}
			sum += row[0].(int64)
			if (row[1] == nil) != (row[0] == int64(2)) {
				t.Errorf("row %v", row)
			}
			return nil
		},
	}}}
	var out fakeOut
	tag, err := Run(x, p, &out, nil)
	if err != nil || calls != 3 || sum != 6 || len(out.rows) != 0 || out.descs != 0 {
		t.Fatalf("calls %d, sum %d, rows %v, err %v", calls, sum, out.rows, err)
	}
	if tag != "SELECT 0" {
		t.Errorf("tag %q", tag)
	}

	// An error of Each stops the loop and comes back unchanged.
	boom := errors.New("boom")
	calls = 0
	p.Steps[0] = rewrite.RowLoop{Source: p.Steps[0].(rewrite.RowLoop).Source, Each: func(*rewrite.ExecCtx, []pgtypes.Datum) error {
		calls++
		return boom
	}}
	if _, err = Run(x, p, &out, nil); err != boom || calls != 1 {
		t.Errorf("calls %d, err %v", calls, err)
	}
}

func TestRunGoStep(t *testing.T) {
	x := newCtx(t)
	var seen any
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.GoStep{Run: func(x *rewrite.ExecCtx) error { seen = x.Conn.Data; return nil }},
		rewrite.GoStep{Run: func(x *rewrite.ExecCtx) error { return pgerr.New(pgerr.DivisionByZero, "division by zero") }},
		rewrite.GoStep{Run: func(x *rewrite.ExecCtx) error { t.Error("step after an error ran"); return nil }},
	}}
	_, err := Run(x, p, &fakeOut{}, nil)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.DivisionByZero {
		t.Errorf("err %v", err)
	}
	if seen != any(x.Fn) {
		t.Errorf("Conn.Data in a step is %v, want the function context", seen)
	}
}

// R21: Conn.Data holds the statement's context during the steps and restores the previous value on every return.
func TestRunClearsConnData(t *testing.T) {
	x := newCtx(t)
	sel := rewrite.ExecSQL{SQL: `SELECT pgi(-1, 5) AS c1`, Returns: true}
	cols := []rewrite.Column{intCol("a")}

	for _, prev := range []any{nil, "outer"} {
		x.Conn.Data = prev
		if _, err := Run(x, &rewrite.Plan{Steps: []rewrite.Step{sel}, Result: cols}, &fakeOut{}, nil); err != nil {
			t.Fatal(err)
		}
		if x.Conn.Data != prev {
			t.Errorf("after success (prev=%v): got %v", prev, x.Conn.Data)
		}

		if _, err := Run(x, &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT pgi(-1, 2147483648)`}}}, &fakeOut{}, nil); err == nil {
			t.Fatal("no error")
		}
		if x.Conn.Data != prev {
			t.Errorf("after error (prev=%v): got %v", prev, x.Conn.Data)
		}

		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			Run(x, &rewrite.Plan{Steps: []rewrite.Step{rewrite.GoStep{Run: func(*rewrite.ExecCtx) error { panic("x") }}}}, &fakeOut{}, nil)
		}()
		if x.Conn.Data != prev {
			t.Errorf("after panic (prev=%v): got %v", prev, x.Conn.Data)
		}

		// The error of the client's DataRow also ends the statement.
		out := &fakeOut{onRow: func(int, [][]byte) error { return errors.New("gone") }}
		if _, err := Run(x, &rewrite.Plan{Steps: []rewrite.Step{sel}, Result: cols}, out, nil); err == nil || err.Error() != "gone" {
			t.Errorf("DataRow error: %v", err)
		}
		if x.Conn.Data != prev {
			t.Errorf("after a DataRow error (prev=%v): got %v", prev, x.Conn.Data)
		}
	}
}

// R24: DataRows are encoded from len(Plan.Result), not from SQLite's column count.
func TestRunEmptyResult(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT NULL FROM (VALUES (1), (2), (3))`, Returns: true}}, Tag: "SELECT"}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 3" {
		t.Fatalf("tag %q, err %v", tag, err)
	}
	if out.descs != 1 || len(out.cols) != 0 {
		t.Errorf("descriptions %d, columns %d", out.descs, len(out.cols))
	}
	if len(out.rows) != 3 || len(out.rows[0]) != 0 {
		t.Errorf("rows %v", out.rows)
	}
}

func TestRunMoreResultThanColumns(t *testing.T) {
	x := newCtx(t)
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT 1`, Returns: true}}, Result: []rewrite.Column{intCol("a"), intCol("b")}}
	_, err := Run(x, p, &fakeOut{}, nil)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.InternalError {
		t.Errorf("err %v", err)
	}
}

func TestRunCancel(t *testing.T) {
	big := `SELECT a.column1 AS c1 FROM (VALUES (1),(2),(3),(4),(5),(6),(7),(8),(9),(10)) a,
		(VALUES (1),(2),(3),(4),(5),(6),(7),(8),(9),(10)) b, (VALUES (1),(2),(3),(4),(5),(6),(7),(8),(9),(10)) c,
		(VALUES (1),(2),(3),(4),(5),(6),(7),(8),(9),(10)) d,
		(VALUES (1),(2),(3),(4),(5),(6),(7),(8),(9),(10)) e`
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: big, Returns: true}}, Result: []rewrite.Column{intCol("a")}}

	// Cancelled between two rows.
	x := newCtx(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x.Ctx = ctx
	out := &fakeOut{onRow: func(n int, _ [][]byte) error {
		if n == 5 {
			cancel()
		}
		return nil
	}}
	_, err := Run(x, p, out, nil)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.QueryCanceled {
		t.Fatalf("err %v", err)
	}
	// The Next after cancel() sees the cancel: at most one more row reaches DataRow.
	if len(out.rows) < 5 || len(out.rows) > 6 {
		t.Errorf("%d rows, cancelled after the 5th", len(out.rows))
	}
	if x.Conn.Data != nil {
		t.Errorf("Conn.Data after a cancel: %v", x.Conn.Data)
	}

	// Cancelled before the statement starts.
	x = newCtx(t)
	ctx, cancel2 := context.WithCancel(context.Background())
	cancel2()
	x.Ctx = ctx
	_, err = Run(x, p, &fakeOut{}, nil)
	if !errors.As(err, &pe) || pe.Code != pgerr.QueryCanceled {
		t.Errorf("pre-cancelled: err %v", err)
	}
}

// Rule 7: an error that maps to XX000 means that the emitted SQL is wrong: it is logged with the SQL, once.
func TestRunLogsInternalError(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	flags := log.Flags()
	log.SetFlags(0)
	defer log.SetFlags(flags)

	x := newCtx(t)
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT * FROM nosuchtable`, Returns: true}}}
	_, err := Run(x, p, &fakeOut{}, nil)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.InternalError {
		t.Fatalf("err %v", err)
	}
	got := buf.String()
	want := fmt.Sprintf("pqlite: emitted SQL failed: SELECT * FROM nosuchtable: %v\n", err)
	if got != want {
		t.Errorf("log %q, want %q", got, want)
	}

	// A limit of SQLite and a function that it cannot rely on are faults of the emitted SQL too.
	for _, sql := range []string{"SELECT 1" + strings.Repeat(" UNION ALL SELECT 1", 600), `CREATE INDEX nd_i ON nd (pgv(1, a))`} {
		buf.Reset()
		p = &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `CREATE TABLE IF NOT EXISTS nd (a INTEGER)`}, rewrite.ExecSQL{SQL: sql, Returns: true}}}
		_, err = Run(x, p, &fakeOut{}, nil)
		if err == nil || !strings.HasPrefix(buf.String(), "pqlite: emitted SQL failed: "+sql[:20]) {
			t.Errorf("%.30s: err %v, log %.80q", sql, err, buf.String())
		}
	}

	// An error that has a SQLSTATE of its own is not logged.
	buf.Reset()
	p = &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT pgi(-1, 2147483648)`}}}
	if _, err = Run(x, p, &fakeOut{}, nil); err == nil {
		t.Fatal("no error")
	}
	if buf.Len() != 0 {
		t.Errorf("logged %q", buf.String())
	}
}

// The values of a streaming statement are never kept: a statement of 100,000 rows sends them all
// through one [][]byte.
func TestRunStreams(t *testing.T) {
	const ten = `(VALUES (0),(1),(2),(3),(4),(5),(6),(7),(8),(9))`
	sql := `SELECT a.column1 + 10 * b.column1 + 100 * c.column1 + 1000 * d.column1 + 10000 * e.column1 AS c1, 'x' AS c2 FROM ` +
		strings.Join([]string{ten + " a", ten + " b", ten + " c", ten + " d", ten + " e"}, ", ")
	x := newCtx(t)
	p := &rewrite.Plan{
		Steps:  []rewrite.Step{rewrite.ExecSQL{SQL: sql, Returns: true}},
		Result: []rewrite.Column{intCol("n"), {Name: "s", Type: pgoid.TEXTOID, TypMod: -1, TypLen: -1}},
	}
	var rows, bad int
	var first *[]byte
	var sum int64
	out := &countOut{each: func(values [][]byte) {
		if first == nil {
			first = &values[0]
		} else if first != &values[0] {
			bad++
		}
		var n int64
		for _, c := range values[0] {
			n = n*10 + int64(c-'0')
		}
		sum += n
		rows++
	}}
	tag, err := Run(x, p, out, nil)
	if err != nil || tag != "SELECT 100000" || rows != 100000 || bad != 0 || sum != 99999*100000/2 {
		t.Errorf("tag %q, rows %d, bad %d, sum %d, err %v", tag, rows, bad, sum, err)
	}
}

// countOut is a wire.Results that keeps nothing.
type countOut struct{ each func(values [][]byte) }

func (o *countOut) RowDescription([]wire.Column)  {}
func (o *countOut) Complete(string)               {}
func (o *countOut) Empty()                        {}
func (o *countOut) Notice(*pgerr.Error)           {}
func (o *countOut) DataRow(values [][]byte) error { o.each(values); return nil }

// PostgreSQL sends RowDescription when the executor starts (ExecutorStart, execMain.c:351, then
// printtup_startup, printtup.c:136), before any row can fail.
func TestRunRowDescriptionBeforeError(t *testing.T) {
	cols := []rewrite.Column{intCol("a")}
	for _, c := range []struct {
		name, sql string
		rows      string
		code      string
	}{
		{"error on row 1", `SELECT pgi(-1, 2147483648) AS c1`, "", pgerr.NumericValueOutOfRange},
		{"error on row 2", `SELECT pgi(-1, column1) AS c1 FROM (VALUES (1), (2147483648))`, "1", pgerr.NumericValueOutOfRange},
		// The description is sent before the statement is prepared: SQL that does not prepare is a bug
		// of the rewriter (rule 7), and the client sees the description and then the error.
		{"prepare error", `SELECT * FROM nosuchtable`, "", pgerr.InternalError},
	} {
		x := newCtx(t)
		out := &fakeOut{}
		p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: c.sql, Returns: true}}, Result: cols}
		_, err := Run(x, p, out, nil)
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != c.code {
			t.Errorf("%s: err %v", c.name, err)
		}
		if out.descs != 1 || joined(out.rows) != c.rows {
			t.Errorf("%s: %d descriptions, rows %q", c.name, out.descs, joined(out.rows))
		}
	}
}

// The tag follows Plan.Tag: SELECT n counts the rows sent, the others sum the affected counts of the
// Counts steps; a Returns step that counts adds the rows it sent (P14, R4).
func TestRunTag(t *testing.T) {
	x := newCtx(t)
	if _, err := x.Conn.Exec(context.Background(), `CREATE TABLE tg (a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	ins := func(sql string, counts bool) rewrite.Step { return rewrite.ExecSQL{SQL: sql, Counts: counts} }
	for _, c := range []struct {
		name  string
		tag   string
		steps []rewrite.Step
		want  string
		rows  int
	}{
		{"select", "SELECT", []rewrite.Step{rewrite.ExecSQL{SQL: `SELECT 1 AS c1 UNION ALL SELECT 2`, Returns: true}}, "SELECT 2", 2},
		{"insert", "INSERT", []rewrite.Step{ins(`INSERT INTO tg VALUES (1), (2), (3)`, true)}, "INSERT 0 3", 0},
		{"insert sums the counted steps only", "INSERT", []rewrite.Step{
			ins(`INSERT INTO tg VALUES (4), (5)`, true), ins(`INSERT INTO tg VALUES (6)`, false), ins(`INSERT INTO tg VALUES (7)`, true),
		}, "INSERT 0 3", 0},
		{"update", "UPDATE", []rewrite.Step{ins(`UPDATE tg SET a = a + 10 WHERE a < 4`, true)}, "UPDATE 3", 0},
		{"update matching nothing", "UPDATE", []rewrite.Step{ins(`UPDATE tg SET a = 0 WHERE a < 0`, true)}, "UPDATE 0", 0},
		{"delete", "DELETE", []rewrite.Step{ins(`DELETE FROM tg WHERE a >= 10`, true)}, "DELETE 3", 0},
		{"returning counts the rows sent", "INSERT", []rewrite.Step{
			rewrite.ExecSQL{SQL: `INSERT INTO tg VALUES (8), (9) RETURNING a AS c1`, Returns: true, Counts: true},
		}, "INSERT 0 2", 2},
	} {
		var out fakeOut
		p := &rewrite.Plan{Steps: c.steps, Result: []rewrite.Column{intCol("a")}, Tag: c.tag}
		tag, err := Run(x, p, &out, nil)
		if err != nil || tag != c.want || len(out.rows) != c.rows {
			t.Errorf("%s: tag %q, rows %d, err %v; want %q, %d rows", c.name, tag, len(out.rows), err, c.want, c.rows)
		}
	}
}

// A *sqlitex.ConstraintError comes out of Run as it is, and still reads as a *pgerr.Error.
func TestRunConstraintErrorPassesThrough(t *testing.T) {
	x := newCtx(t)
	for _, sql := range []string{`CREATE TABLE cu (a INTEGER UNIQUE)`, `INSERT INTO cu VALUES (1)`} {
		if _, err := x.Conn.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	p := &rewrite.Plan{Steps: []rewrite.Step{rewrite.ExecSQL{SQL: `INSERT INTO cu VALUES (1)`, Counts: true}}, Tag: "INSERT"}
	_, err := Run(x, p, &fakeOut{}, nil)
	var ce *sqlitex.ConstraintError
	var pe *pgerr.Error
	if !errors.As(err, &ce) || ce.Code != 2067 || !errors.As(err, &pe) || pe.Code != pgerr.UniqueViolation {
		t.Fatalf("err = %v (%T), want a ConstraintError 2067 over 23505", err, err)
	}
}

// A Spool writes the rows of a DELETE ... RETURNING to a temporary table while the statement's cursor is open: values
// of every storage class go over unchanged, and the table is dropped at the end of the run.
func TestRunSpool(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.ExecSQL{SQL: `CREATE TABLE tt (a INTEGER PRIMARY KEY, b, c)`},
		rewrite.ExecSQL{SQL: `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000) INSERT INTO tt SELECT i, CASE i % 4 WHEN 0 THEN NULL WHEN 1 THEN 'x' || i WHEN 2 THEN i + 0.5 ELSE x'0102' END, i * 2 FROM n`},
		rewrite.Spool{Source: rewrite.ExecSQL{SQL: `DELETE FROM tt RETURNING a, b, c`, Returns: true}, Into: "pqlite_d1", NCols: 3},
		rewrite.ExecSQL{SQL: `SELECT count(*) AS c1 FROM tt`, Returns: true},
	}, Result: []rewrite.Column{{Name: "n", Type: pgoid.INT8OID, TypMod: -1, TypLen: 8}}}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 1" || joined(out.rows) != "0" {
		t.Fatalf("tag %q, rows %q, err %v", tag, joined(out.rows), err)
	}
	if got := tempTables(t, x.Conn); got != "" {
		t.Errorf("temp tables after the run: %q", got)
	}
}

// The spooled table can be read by a later step of the same run.
func TestRunSpoolRead(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.ExecSQL{SQL: `CREATE TABLE tt (a INTEGER PRIMARY KEY, b, c)`},
		rewrite.ExecSQL{SQL: `INSERT INTO tt VALUES (1, 'x', 2.5), (2, NULL, x'0102'), (3, 'z', 9223372036854775807)`},
		rewrite.Spool{Source: rewrite.ExecSQL{SQL: `DELETE FROM tt RETURNING a, b, c`, Returns: true}, Into: "pqlite_d1", NCols: 3},
		rewrite.ExecSQL{SQL: `SELECT c1 || ':' || ifnull(c2, 'null') || ':' || typeof(c3) || ':' || CASE typeof(c3) WHEN 'blob' THEN hex(c3) ELSE c3 END AS c1 FROM temp.pqlite_d1 ORDER BY c1`, Returns: true},
	}, Result: []rewrite.Column{{Name: "s", Type: pgoid.TEXTOID, TypMod: -1, TypLen: -1}}}
	tag, err := Run(x, p, &out, nil)
	want := "1:x:real:2.5;2:null:blob:0102;3:z:integer:9223372036854775807"
	if err != nil || tag != "SELECT 3" || joined(out.rows) != want {
		t.Fatalf("tag %q, rows %q, err %v, want %q", tag, joined(out.rows), err, want)
	}
}

// A Materialize with a Create makes the table with that statement and fills it with the SELECT, with its arguments.
func TestRunMaterializeCreate(t *testing.T) {
	x := newCtx(t)
	var out fakeOut
	x.Params = []pgtypes.Datum{int64(7)}
	p := &rewrite.Plan{Steps: []rewrite.Step{
		rewrite.Materialize{Create: `CREATE TEMP TABLE pqlite_s1 (a INTEGER, b TEXT)`, SQL: `SELECT ?, 'x'`, Into: "pqlite_s1", Args: []rewrite.ArgRef{{Param: 1}}},
		rewrite.ExecSQL{SQL: `SELECT a || b AS c1 FROM temp.pqlite_s1`, Returns: true},
	}, Result: []rewrite.Column{{Name: "s", Type: pgoid.TEXTOID, TypMod: -1, TypLen: -1}}}
	tag, err := Run(x, p, &out, nil)
	if err != nil || tag != "SELECT 1" || joined(out.rows) != "7x" {
		t.Fatalf("tag %q, rows %q, err %v", tag, joined(out.rows), err)
	}
	if got := tempTables(t, x.Conn); got != "" {
		t.Errorf("temp tables after the run: %q", got)
	}
}
