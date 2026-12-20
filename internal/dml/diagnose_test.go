package dml

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

// env is a write transaction on a copy of the template database, as the session opens one, with the
// function context that the callbacks of CHECK constraints and index expressions find in Conn.Data.
type env struct {
	t  *testing.T
	x  *ddl.Ctx
	rc *Ctx
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, _, _ := testdb.OpenCalls(t, exec.Dispatch, nil)
	cache := catalog.NewCache(2 << 20)
	pe := pgtypes.DefaultEnv()
	pe.ByteaOutput, pe.ExtraFloatDigits, pe.Zone = "escape", 0, pgdt.FixedZone(-5*3600)
	fn := &pgfunc.Ctx{Env: pe, Mem: pgfunc.NewAccountant(1 << 20)}
	e := &env{t: t}
	e.x = &ddl.Ctx{Conn: db.Writer(), User: "postgres", Owner: 10, TopLevel: true, Fn: fn, Notice: func(*pgerr.Error) {},
		Analyzer: func() *analyze.Analyzer {
			return &analyze.Analyzer{Cat: e.x.Tx.Snapshot, Path: e.x.Path, Env: pe, Call: fn.Call, Database: "postgres"}
		}}
	ctx := context.Background()
	if _, err := e.x.Conn.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	tx, err := cache.BeginWrite(ctx, e.x.Conn)
	if err != nil {
		t.Fatal(err)
	}
	e.x.Tx = tx
	e.x.Names = []string{"$user", "public"}
	if e.x.Path, err = tx.ResolveSearchPath(ctx, e.x.Names, "postgres", 0); err != nil {
		t.Fatal(err)
	}
	e.x.Conn.Data = fn
	t.Cleanup(func() {
		e.x.Conn.Exec(ctx, "ROLLBACK")
		e.x.Tx.End()
	})
	return e
}

// ctx is what diagnose runs with; the catalog snapshot is the one of the transaction, which sees its writes.
func (e *env) ctx() *Ctx {
	return &Ctx{Conn: e.x.Conn, Cat: e.x.Tx.Snapshot, Env: e.x.Fn.Env, Mem: e.x.Fn.Mem}
}

// run executes DDL that must succeed.
func (e *env) run(sql string) {
	e.t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		e.t.Fatalf("%s: %d statements, error %v", sql, len(stmts), err)
	}
	e.x.SQL = sql
	if _, err := ddl.Exec(context.Background(), e.x, stmts[0].Node); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// rel is the OID of the table name in public.
func (e *env) rel(name string) uint32 {
	e.t.Helper()
	c, err := e.x.Tx.ClassByName(context.Background(), name, 2200)
	if err != nil || c == nil {
		e.t.Fatalf("table %s: %v, %v", name, c, err)
	}
	return c.OID
}

// insert writes rows into the SQLite table of name, the columns named by number, as the replay's Apply does.
func (e *env) insert(name, cols string, rows ...string) {
	e.t.Helper()
	sql := "INSERT INTO t" + strconv.FormatUint(uint64(e.rel(name)), 10) + " (" + cols + ") VALUES " + strings.Join(rows, ", ")
	if _, err := e.x.Conn.Exec(context.Background(), sql); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// scratch makes temp.pqlite_x of the table name, as Replay does, and puts the row in it; row may have
// placeholders for args.
func (e *env) scratch(name, cols, row string, args ...driver.Value) {
	e.t.Helper()
	ctx := context.Background()
	e.x.Conn.Exec(ctx, "DROP TABLE IF EXISTS temp.pqlite_x")
	sql, err := ddl.ScratchDDL(ctx, e.x.Tx.Snapshot, e.rel(name), "pqlite_x")
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.x.Conn.Exec(ctx, sql); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	sql = "INSERT INTO temp.pqlite_x (" + cols + ") VALUES " + row
	if _, err := e.x.Conn.Exec(ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// diag is diagnose without a self row or excluded indexes, as an INSERT calls it.
func (e *env) diag(name string) *pgerr.Error {
	e.t.Helper()
	err := diagnose(context.Background(), e.ctx(), e.rel(name), 0, nil, nil)
	if err == nil {
		return nil
	}
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		e.t.Fatalf("diagnose: %v (%T), want a *pgerr.Error", err, err)
	}
	return pe
}

// want checks the code, message and DETAIL of an error.
func want(t *testing.T, pe *pgerr.Error, code, msg, detail string) {
	t.Helper()
	if pe == nil {
		t.Fatalf("no error, want %s %q", code, msg)
	}
	if pe.Code != code || pe.Message != msg || pe.Detail != detail {
		t.Fatalf("error %s %q detail %q\nwant      %s %q detail %q", pe.Code, pe.Message, pe.Detail, code, msg, detail)
	}
}

// TestRowDescription: ExecBuildSlotValueDescription (execMain.c:2417): the values in their output form,
// null for NULL, a value of more than 64 bytes cut at a character boundary and followed by "...", and no
// dropped column.
func TestRowDescription(t *testing.T) {
	text := &catalog.Attribute{TypeID: pgoid.TEXTOID}
	int4 := &catalog.Attribute{TypeID: pgoid.INT4OID}
	bpchar := &catalog.Attribute{TypeID: pgoid.BPCHAROID}
	dropped := &catalog.Attribute{TypeID: pgoid.TEXTOID, IsDropped: true}
	for _, c := range []struct {
		name  string
		attrs []*catalog.Attribute
		vals  []driver.Value
		want  string
	}{
		{"null", []*catalog.Attribute{int4, text, int4}, []driver.Value{int64(2), nil, int64(1)}, "(2, null, 1)"},
		{"bpchar padding", []*catalog.Attribute{int4, bpchar}, []driver.Value{int64(1), "a   "}, "(1, a   )"},
		{"64 bytes", []*catalog.Attribute{text}, []driver.Value{strings.Repeat("x", 64)}, "(" + strings.Repeat("x", 64) + ")"},
		{"100 bytes", []*catalog.Attribute{text, int4}, []driver.Value{strings.Repeat("x", 100), nil}, "(" + strings.Repeat("x", 64) + "..., null)"},
		{"70 bytes", []*catalog.Attribute{text}, []driver.Value{strings.Repeat("x", 70)}, "(" + strings.Repeat("x", 64) + "...)"},
		{"multibyte", []*catalog.Attribute{text}, []driver.Value{strings.Repeat("é", 40)}, "(" + strings.Repeat("é", 32) + "...)"},
		{"cut inside a character", []*catalog.Attribute{text}, []driver.Value{"x" + strings.Repeat("é", 40)}, "(x" + strings.Repeat("é", 31) + "...)"},
		{"dropped column", []*catalog.Attribute{int4, dropped, int4}, []driver.Value{int64(1), "gone", int64(-1)}, "(1, -1)"},
	} {
		if got := rowDescription(nil, c.attrs, c.vals); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// TestDiagnoseOrder: ExecConstraints (execMain.c:2000) tests NOT NULL in attnum order, then the CHECKs in
// the order of their names; unique indexes come after both (nodeModifyTable.c ExecInsert), in OID order.
func TestDiagnoseOrder(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_do (a integer, b text NOT NULL, c integer NOT NULL, d integer, CONSTRAINT zz CHECK (d < 10), CONSTRAINT aa CHECK (d > 20), UNIQUE (a))`)
	e.run(`CREATE UNIQUE INDEX dml_do_c ON dml_do (c)`)
	e.insert("dml_do", "c1, c2, c3, c4", "(1, 'x', 1, NULL)")

	// NOT NULL on column 2 and 3: the first by attnum. The row also breaks both CHECKs and both indexes.
	e.scratch("dml_do", "c1, c2, c3, c4", "(1, NULL, NULL, 15)")
	pe := e.diag("dml_do")
	want(t, pe, "23502", `null value in column "b" of relation "dml_do" violates not-null constraint`, "Failing row contains (1, null, null, 15).")
	if pe.Table != "dml_do" || pe.Column != "b" {
		t.Errorf("table %q, column %q, want dml_do and b", pe.Table, pe.Column)
	}

	// Without the NOT NULL violation, the CHECK whose name sorts first (zz was created first).
	e.scratch("dml_do", "c1, c2, c3, c4", "(1, 'y', 1, 15)")
	pe = e.diag("dml_do")
	want(t, pe, "23514", `new row for relation "dml_do" violates check constraint "aa"`, "Failing row contains (1, y, 1, 15).")
	if pe.Table != "dml_do" || pe.Constraint != "aa" {
		t.Errorf("table %q, constraint %q, want dml_do and aa", pe.Table, pe.Constraint)
	}

	// Without the CHECKs, a row that repeats only c breaks the index of c.
	e.run(`ALTER TABLE dml_do DROP CONSTRAINT aa`)
	e.run(`ALTER TABLE dml_do DROP CONSTRAINT zz`)
	e.scratch("dml_do", "c1, c2, c3, c4", "(2, 'y', 1, 15)")
	pe = e.diag("dml_do")
	want(t, pe, "23505", `duplicate key value violates unique constraint "dml_do_c"`, "Key (c)=(1) already exists.")

	// A row that repeats a and c breaks the index with the lowest OID.
	e.scratch("dml_do", "c1, c2, c3, c4", "(1, 'y', 1, 15)")
	pe = e.diag("dml_do")
	want(t, pe, "23505", `duplicate key value violates unique constraint "dml_do_a_key"`, "Key (a)=(1) already exists.")
	if pe.Table != "dml_do" || pe.Constraint != "dml_do_a_key" {
		t.Errorf("table %q, constraint %q, want dml_do and dml_do_a_key", pe.Table, pe.Constraint)
	}

	// A row that breaks nothing is no error.
	e.scratch("dml_do", "c1, c2, c3, c4", "(2, 'y', 2, NULL)")
	if pe := e.diag("dml_do"); pe != nil {
		t.Errorf("row that breaks nothing: %v", pe)
	}
}

// TestDiagnoseNullCheck: a CHECK whose result is NULL passes (ExecRelCheck, execMain.c:1860).
func TestDiagnoseNullCheck(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dn (a integer, CONSTRAINT dml_dn_c CHECK (a > 0))`)
	e.scratch("dml_dn", "c1", "(NULL)")
	if pe := e.diag("dml_dn"); pe != nil {
		t.Errorf("NULL result: %v, want no error", pe)
	}
	e.scratch("dml_dn", "c1", "(0)")
	want(t, e.diag("dml_dn"), "23514", `new row for relation "dml_dn" violates check constraint "dml_dn_c"`, "Failing row contains (0).")
}

// TestDiagnosePartitionConstraints: a row of a partitioned table breaks the NOT NULL and the CHECK of the partition that
// holds it, which the root does not have, and the error names the partition and shows the row as the root has it.
func TestDiagnosePartitionConstraints(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dp (a integer, k text, b integer) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE dml_dp_x PARTITION OF dml_dp FOR VALUES IN ('x')`)
	e.run(`CREATE TABLE dml_dp_y PARTITION OF dml_dp FOR VALUES IN ('y')`)
	e.run(`ALTER TABLE dml_dp_y ALTER COLUMN b SET NOT NULL`)
	e.run(`ALTER TABLE dml_dp_y ADD CONSTRAINT dml_dp_y_c CHECK (b > 0)`)
	e.run(`ALTER TABLE dml_dp ADD CONSTRAINT dml_dp_c CHECK (a > 0)`)
	e.scratch("dml_dp", "c1, c2, c3", "(1, 'x', NULL)")
	if pe := e.diag("dml_dp"); pe != nil {
		t.Errorf("NULL in a partition that allows it: %v", pe)
	}
	e.scratch("dml_dp", "c1, c2, c3", "(1, 'y', NULL)")
	want(t, e.diag("dml_dp"), "23502", `null value in column "b" of relation "dml_dp_y" violates not-null constraint`, "Failing row contains (1, y, null).")
	e.scratch("dml_dp", "c1, c2, c3", "(1, 'y', 0)")
	want(t, e.diag("dml_dp"), "23514", `new row for relation "dml_dp_y" violates check constraint "dml_dp_y_c"`, "Failing row contains (1, y, 0).")
	e.scratch("dml_dp", "c1, c2, c3", "(0, 'x', 3)")
	want(t, e.diag("dml_dp"), "23514", `new row for relation "dml_dp_x" violates check constraint "dml_dp_c"`, "Failing row contains (0, x, 3).")
}

// TestDiagnosePartitionCheck: a row written through a partition has to meet its partition constraint, which an UPDATE tests
// before the other constraints and an INSERT into a leaf after them; an INSERT into a partitioned partition tests it first and
// then routes the row below it.
func TestDiagnosePartitionCheck(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_pk (a integer, b integer NOT NULL) PARTITION BY RANGE (a)`)
	e.run(`CREATE TABLE dml_pk1 PARTITION OF dml_pk FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE dml_pk2 PARTITION OF dml_pk FOR VALUES FROM (10) TO (20) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE dml_pk2x PARTITION OF dml_pk2 FOR VALUES IN (1)`)
	root, p1, p2, p2x := e.rel("dml_pk"), e.rel("dml_pk1"), e.rel("dml_pk2"), e.rel("dml_pk2x")
	run := func(row string, part uint32, self *int64) *pgerr.Error {
		t.Helper()
		e.scratch("dml_pk", "c1, c2", row)
		err := diagnose(context.Background(), e.ctx(), root, part, self, nil)
		if err == nil {
			return nil
		}
		return asPG(t, err)
	}
	if pe := run("(5, 1)", p1, nil); pe != nil {
		t.Errorf("a row in the leaf: %v", pe)
	}
	want(t, run("(15, 1)", p1, nil), "23514", `new row for relation "dml_pk1" violates partition constraint`, "Failing row contains (15, 1).")
	want(t, run("(NULL, 1)", p1, nil), "23514", `new row for relation "dml_pk1" violates partition constraint`, "Failing row contains (null, 1).")
	// An INSERT into a leaf tests NOT NULL first, an UPDATE the partition constraint.
	want(t, run("(15, NULL)", p1, nil), "23502", `null value in column "b" of relation "dml_pk1" violates not-null constraint`, "Failing row contains (15, null).")
	self := int64(1)
	want(t, run("(15, NULL)", p1, &self), "23514", `new row for relation "dml_pk1" violates partition constraint`, "Failing row contains (15, null).")
	// A partitioned partition: its own constraint, then the routing below it.
	want(t, run("(5, 1)", p2, nil), "23514", `new row for relation "dml_pk2" violates partition constraint`, "Failing row contains (5, 1).")
	want(t, run("(15, 9)", p2, nil), "23514", `no partition of relation "dml_pk2" found for row`, "Partition key of the failing row contains (b) = (9).")
	if pe := run("(15, 1)", p2, nil); pe != nil {
		t.Errorf("a row of the sub-tree: %v", pe)
	}
	want(t, run("(5, 1)", p2x, nil), "23514", `new row for relation "dml_pk2x" violates partition constraint`, "Failing row contains (5, 1).")
}

// TestDiagnoseUnique: the DETAIL of a unique violation is the key as pg_get_indexdef_columns names it, with
// NULL keys equal only for NULLS NOT DISTINCT, a partial index that both rows must be in, and
// the self row and the excluded indexes left out.
func TestDiagnoseUnique(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_du (a integer, b integer, c char(4), d integer, UNIQUE (a, b), UNIQUE NULLS NOT DISTINCT (d))`)
	e.run(`CREATE UNIQUE INDEX dml_du_c ON dml_du (c)`)
	e.run(`CREATE UNIQUE INDEX dml_du_p ON dml_du (b) WHERE a > 100`)
	e.run(`CREATE TABLE dml_dx (a integer, b text)`)
	e.run(`CREATE UNIQUE INDEX dml_dx_l ON dml_dx (lower(b))`)
	cols := "c1, c2, c3, c4"
	e.insert("dml_du", cols, "(1, 1, 'a   ', NULL)", "(1, NULL, 'c   ', 2)", "(101, 7, 'f   ', 5)", "(5, 9, 'q   ', 8)")
	e.insert("dml_dx", "c1, c2", "(1, 'x')")

	for _, c := range []struct {
		name, row, index, detail string
	}{
		{"composite", "(1, 1, 'b   ', 1)", "dml_du_a_b_key", "Key (a, b)=(1, 1) already exists."},
		{"NULL key is distinct", "(1, NULL, 'z   ', 3)", "", ""},
		{"NULLS NOT DISTINCT", "(2, 2, 'e   ', NULL)", "dml_du_d_key", "Key (d)=(null) already exists."},
		{"bpchar", "(3, 3, 'a   ', 4)", "dml_du_c", "Key (c)=(a   ) already exists."},
		{"partial, both rows in", "(102, 7, 'g   ', 6)", "dml_du_p", "Key (b)=(7) already exists."},
		{"partial, new row out", "(5, 7, 'h   ', 7)", "", ""},
		{"partial, old row out", "(102, 9, 'r   ', 9)", "", ""},
	} {
		e.scratch("dml_du", cols, c.row)
		pe := e.diag("dml_du")
		if c.index == "" {
			if pe != nil {
				t.Errorf("%s: %v, want no error", c.name, pe)
			}
			continue
		}
		want(t, pe, "23505", `duplicate key value violates unique constraint "`+c.index+`"`, c.detail)
	}

	// An index expression is printed as pg_get_indexdef_columns prints it.
	e.scratch("dml_dx", "c1, c2", "(2, 'X')")
	want(t, e.diag("dml_dx"), "23505", `duplicate key value violates unique constraint "dml_dx_l"`, "Key (lower(b))=(x) already exists.")

	// The row that an UPDATE changes is not a conflict with itself, and an excluded index is not tested.
	e.scratch("dml_dx", "c1, c2", "(1, 'X')")
	self := int64(1)
	if err := diagnose(context.Background(), e.ctx(), e.rel("dml_dx"), 0, &self, nil); err != nil {
		t.Errorf("self row: %v, want none", err)
	}
	other := int64(2)
	if err := diagnose(context.Background(), e.ctx(), e.rel("dml_dx"), 0, &other, nil); err == nil {
		t.Errorf("another row: no error, want 23505")
	}
	e.scratch("dml_du", cols, "(1, 1, 'a   ', NULL)")
	excl := map[uint32]bool{}
	for _, n := range []string{"dml_du_a_b_key", "dml_du_d_key", "dml_du_c"} {
		excl[e.rel(n)] = true
	}
	if err := diagnose(context.Background(), e.ctx(), e.rel("dml_du"), 0, nil, excl); err != nil {
		t.Errorf("excluded indexes: %v, want none", err)
	}
	delete(excl, e.rel("dml_du_c"))
	want(t, asPG(t, diagnose(context.Background(), e.ctx(), e.rel("dml_du"), 0, nil, excl)), "23505", `duplicate key value violates unique constraint "dml_du_c"`, "Key (c)=(a   ) already exists.")
}

// TestNumericUniqueDiagnosis: a numeric key that is equal by value to one in the table is found through the
// sort-key index, and the DETAIL shows the value of the new row in its own scale (KD6); NULL repeats only for
// NULLS NOT DISTINCT, and a partial index tests only the rows that its predicate holds.
func TestNumericUniqueDiagnosis(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dn (id numeric PRIMARY KEY, v numeric(10,2) UNIQUE, n numeric UNIQUE NULLS NOT DISTINCT, p numeric, a integer, b numeric, UNIQUE (a, b))`)
	e.run(`CREATE UNIQUE INDEX dml_dn_p ON dml_dn (p) WHERE id > 100`)
	cols := "c1, c2, c3, c4, c5, c6"
	e.insert("dml_dn", cols, "('1.0', '1.50', '1', '5', 1, '1.0')", "('2', NULL, NULL, '7', 1, '2')", "('101', '3', '3', '7.0', NULL, NULL)")
	for _, c := range []struct {
		name, row, index, detail string
	}{
		{"primary key", "('1.00', '9', '9', NULL, 9, '9')", "dml_dn_pkey", "Key (id)=(1.00) already exists."},
		{"typmod", "('9', '1.500', '9', NULL, 9, '9')", "dml_dn_v_key", "Key (v)=(1.500) already exists."},
		{"NULLS NOT DISTINCT, value", "('9', '9', '1.000', NULL, 9, '9')", "dml_dn_n_key", "Key (n)=(1.000) already exists."},
		{"NULLS NOT DISTINCT, NULL", "('9', '9', NULL, NULL, 9, '9')", "dml_dn_n_key", "Key (n)=(null) already exists."},
		{"composite", "('9', '9', '9', NULL, 1, '1.00')", "dml_dn_a_b_key", "Key (a, b)=(1, 1.00) already exists."},
		{"composite, other int", "('9', '9', '9', NULL, 2, '1.00')", "", ""},
		{"NULL numeric is distinct", "('9', NULL, '9', NULL, 9, NULL)", "", ""},
		{"partial, both rows in", "('102', '9', '9', '7.00', 9, '9')", "dml_dn_p", "Key (p)=(7.00) already exists."},
		{"partial, new row out", "('5', '9', '9', '7.00', 9, '9')", "", ""},
		{"partial, old row out", "('102', '9', '9', '5', 9, '9')", "", ""},
	} {
		e.scratch("dml_dn", cols, c.row)
		pe := e.diag("dml_dn")
		if c.index == "" {
			if pe != nil {
				t.Errorf("%s: %v, want no error", c.name, pe)
			}
			continue
		}
		want(t, pe, "23505", `duplicate key value violates unique constraint "`+c.index+`"`, c.detail)
	}
	// The row that an UPDATE changes is not a conflict with itself, though its key is equal by value to the old one.
	e.scratch("dml_dn", cols, "('1.000', '1.50', '1.0', '5', 1, '1.00')")
	self := int64(1)
	if err := diagnose(context.Background(), e.ctx(), e.rel("dml_dn"), 0, &self, nil); err != nil {
		t.Errorf("self row: %v, want none", err)
	}
}

func asPG(t *testing.T, err error) *pgerr.Error {
	t.Helper()
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %v, want a *pgerr.Error", err)
	}
	return pe
}

// TestDiagnoseMemory: the row that diagnose holds is reserved from the statement's accountant.
func TestDiagnoseMemory(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dm (a text NOT NULL, b integer)`)
	e.scratch("dml_dm", "c1, c2", "(NULL, 1)")
	rc := e.ctx()
	rc.Mem = pgfunc.NewAccountant(1)
	err := diagnose(context.Background(), rc, e.rel("dml_dm"), 0, nil, nil)
	if pe := asPG(t, err); pe.Code != pgerr.OutOfMemory {
		t.Errorf("error %s %q, want 53200", pe.Code, pe.Message)
	}
	rc.Mem = pgfunc.NewAccountant(1 << 20)
	want(t, asPG(t, diagnose(context.Background(), rc, e.rel("dml_dm"), 0, nil, nil)), "23502", `null value in column "a" of relation "dml_dm" violates not-null constraint`, "Failing row contains (null, 1).")
}

// TestDiagnosePartialKey: the key of a partial index is not evaluated on a row that the predicate does not
// hold, the new one or one of the table (a division by zero in the key), and the index tests give way to the
// next unique index.
func TestDiagnosePartialKey(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dp (a integer, b integer, c integer)`)
	e.run(`CREATE UNIQUE INDEX dml_dp_q ON dml_dp ((b / a)) WHERE a <> 0`)
	e.run(`ALTER TABLE dml_dp ADD UNIQUE (c)`)
	e.insert("dml_dp", "c1, c2, c3", "(1, 1, 1)", "(0, 3, 9)")

	e.scratch("dml_dp", "c1, c2, c3", "(0, 5, 1)")
	want(t, e.diag("dml_dp"), "23505", `duplicate key value violates unique constraint "dml_dp_c_key"`, "Key (c)=(1) already exists.")
	// The new row is in the index and the table has a row outside it, whose key would divide by zero.
	e.scratch("dml_dp", "c1, c2, c3", "(2, 4, 2)")
	if pe := e.diag("dml_dp"); pe != nil {
		t.Errorf("row of the index, no conflict: %v", pe)
	}
	e.scratch("dml_dp", "c1, c2, c3", "(1, 1, 2)")
	want(t, e.diag("dml_dp"), "23505", `duplicate key value violates unique constraint "dml_dp_q"`, "Key ((b / a))=(1) already exists.")
}

// TestDiagnoseDeferrable: a deferrable unique index is tested after the immediate ones, whatever the OIDs.
func TestDiagnoseDeferrable(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dd (a integer UNIQUE DEFERRABLE, b integer UNIQUE)`)
	e.insert("dml_dd", "c1, c2", "(1, 1)")
	e.scratch("dml_dd", "c1, c2", "(1, 1)")
	want(t, e.diag("dml_dd"), "23505", `duplicate key value violates unique constraint "dml_dd_b_key"`, "Key (b)=(1) already exists.")
	e.scratch("dml_dd", "c1, c2", "(1, 2)")
	want(t, e.diag("dml_dd"), "23505", `duplicate key value violates unique constraint "dml_dd_a_key"`, "Key (a)=(1) already exists.")
}

// TestDiagnoseSettings: the values of the failing row follow the session settings, here bytea_output and
// extra_float_digits, and TimeZone for a timestamptz column.
func TestDiagnoseSettings(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_dt (b bytea, f double precision, t timestamptz, n integer NOT NULL)`)
	e.scratch("dml_dt", "c1, c2, c3, c4", "(?, ?, ?, NULL)", []byte{'a', 0, 'b'}, 1.0/3, int64(0))
	want(t, e.diag("dml_dt"), "23502", `null value in column "n" of relation "dml_dt" violates not-null constraint`, `Failing row contains (a\000b, 0.333333333333333, 2000-01-01 05:00:00+05, null).`)
}
