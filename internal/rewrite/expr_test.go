package rewrite_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// The OIDs of the pg_proc functions that the hand-built trees call.
const (
	procInt28eq = 1850 // int2 = int8, not native
	procInt2eq  = pgoid.F_INT2EQ
	relPgClass  = 1259 // pg_class
)

func i4(v int64) *analyze.Const { return &analyze.Const{Type: pgoid.INT4OID, Val: v} }
func i8(v int64) *analyze.Const { return &analyze.Const{Type: pgoid.INT8OID, Val: v} }
func i2(v int64) *analyze.Const { return &analyze.Const{Type: pgoid.INT2OID, Val: v} }

// pgClass is the entry for the catalog relation pg_class and its range table reference.
var pgClass = &analyze.RangeTblEntry{Kind: analyze.RTERelation, RelID: relPgClass, RelKind: 'r'}

// natts is the column relnatts of pg_class, an int2, attribute 19.
func natts() *analyze.Var { return &analyze.Var{RT: 1, Att: 19, Type: pgoid.INT2OID, TypMod: -1} }

// selectQ is a SELECT of exprs over the range table and FROM list given.
func selectQ(rtable []*analyze.RangeTblEntry, from []analyze.JoinNode, exprs ...analyze.Expr) *analyze.Query {
	q := &analyze.Query{CommandType: analyze.CmdSelect, RTable: rtable, JoinTree: &analyze.FromExpr{FromList: from}}
	for i, x := range exprs {
		q.TargetList = append(q.TargetList, &analyze.TargetEntry{Expr: x, ResNo: int16(i + 1), ResName: "x"})
	}
	return q
}

func fromPgClass() []analyze.JoinNode { return []analyze.JoinNode{&analyze.RangeTblRef{RTIndex: 1}} }

func rewriteQ(t *testing.T, q *analyze.Query) (*rewrite.Plan, error) {
	t.Helper()
	_, snap, _ := testdb.Open(t)
	return (&rewrite.Rewriter{Cat: snap}).Query(context.Background(), q)
}

func wantSQL(t *testing.T, q *analyze.Query, want string) *rewrite.Plan {
	t.Helper()
	p, err := rewriteQ(t, q)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Steps[0].(rewrite.ExecSQL).SQL; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	return p
}

func wantError(t *testing.T, q *analyze.Query, code, message string) {
	t.Helper()
	_, err := rewriteQ(t, q)
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Fatalf("error %v, want %s %q", err, code, message)
	}
	if pe.Code != code || pe.Message != message {
		t.Errorf("error %s %q, want %s %q", pe.Code, pe.Message, code, message)
	}
}

// userRelation commits a catalog row for table oid, with names that hold a double quote, and
// its column 3, and returns a snapshot that has them.
func userRelation(t *testing.T, oid uint32) *catalog.Snapshot {
	t.Helper()
	ctx := context.Background()
	db, _, _ := testdb.Open(t)
	w := db.Writer()
	cache := catalog.NewCache(1 << 20)
	if _, err := w.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	tx, err := cache.BeginWrite(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.InsertClass(ctx, &catalog.Class{OID: oid, Name: `T"1`, Namespace: 2200, Owner: 10, Kind: 'r', Persistence: 'p', NAtts: 3}); err != nil {
		t.Fatal(err)
	}
	if err := tx.InsertAttribute(ctx, &catalog.Attribute{RelID: oid, Name: `a"b`, TypeID: pgoid.INT4OID, Len: 4, Num: 3, TypMod: -1, ByVal: true, Align: 'i', Storage: 'p', IsLocal: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	tx.End()
	r, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	snap, err := cache.Begin(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { snap.Close(); r.Close() })
	return snap
}

// TestUserRelation: a relation from 12000 up is t<oid> and its columns c<attnum>, not names of the
// user (rule 3): PhysTable and PhysColumn switch at 12000, where initdb's unpinned OIDs start.
func TestUserRelation(t *testing.T) {
	for _, oid := range []uint32{12000, 12500, 16385} {
		rte := &analyze.RangeTblEntry{Kind: analyze.RTERelation, RelID: oid, RelKind: 'r'}
		v := &analyze.Var{RT: 1, Att: 3, Type: pgoid.INT4OID, TypMod: -1}
		q := selectQ([]*analyze.RangeTblEntry{rte}, fromPgClass(), v)
		p, err := (&rewrite.Rewriter{Cat: userRelation(t, oid)}).Query(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := p.Steps[0].(rewrite.ExecSQL).SQL, fmt.Sprintf(`SELECT r1_1.c3 AS c1 FROM t%d AS r1_1`, oid); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
		if p.Result[0].Type != pgoid.INT4OID || p.Result[0].TypLen != 4 || p.Result[0].Name != "x" {
			t.Errorf("result column %+v", p.Result[0])
		}
	}
}

// TestResultColumns: a column of the result has the name, type, length, origin of its entry.
func TestResultColumns(t *testing.T) {
	q := selectQ([]*analyze.RangeTblEntry{pgClass}, fromPgClass(), natts())
	q.TargetList[0].ResOrigTbl, q.TargetList[0].ResOrigCol = relPgClass, 19
	q.TargetList = append(q.TargetList, &analyze.TargetEntry{Expr: i4(1), ResNo: 2, ResJunk: true})
	p := wantSQL(t, q, `SELECT r1_1."relnatts" AS c1 FROM "pg_class" AS r1_1`)
	want := rewrite.Column{Name: "x", Type: pgoid.INT2OID, TypMod: -1, TypLen: 2, TableOID: relPgClass, AttNum: 19}
	if len(p.Result) != 1 || p.Result[0] != want {
		t.Errorf("result %+v, want %+v", p.Result, want)
	}
	if p.Tag != "SELECT" || p.Writes {
		t.Errorf("tag %q, writes %v", p.Tag, p.Writes)
	}
}

// TestSubLinkParam: a sub-link parameter is the output column c<id> of its sub-select.
func TestSubLinkParam(t *testing.T) {
	wantSQL(t, selectQ(nil, nil, &analyze.Param{Kind: 2, ID: 1, Type: pgoid.INT4OID}), `SELECT c1 AS c1`)
}

// TestExternParam: an extern parameter is ?n with the ArgRef of its number, and its type is in
// ParamTypes; one used twice is bound twice.
func TestExternParam(t *testing.T) {
	p2 := &analyze.Param{Kind: 0, ID: 2, Type: pgoid.INT4OID, TypMod: -1}
	p := wantSQL(t, selectQ(nil, nil, p2, p2), `SELECT ?1 AS c1, ?2 AS c2`)
	step := p.Steps[0].(rewrite.ExecSQL)
	if len(step.Args) != 2 || step.Args[0].Param != 2 || step.Args[1].Param != 2 {
		t.Errorf("args %+v", step.Args)
	}
	if len(p.ParamTypes) != 2 || p.ParamTypes[0] != 0 || p.ParamTypes[1] != pgoid.INT4OID {
		t.Errorf("param types %v", p.ParamTypes)
	}
}

// TestJoinAndGroupVars: a Var on a join entry is its alias variable and a Var on the grouping entry
// the grouping expression (flatten_join_alias_vars, flatten_group_exprs).
func TestJoinAndGroupVars(t *testing.T) {
	oid := &analyze.Var{RT: 1, Att: 1, Type: pgoid.OIDOID, TypMod: -1}
	join := &analyze.RangeTblEntry{Kind: analyze.RTEJoin, JoinAliasVars: []analyze.Expr{oid}}
	group := &analyze.RangeTblEntry{Kind: analyze.RTEGroup, GroupExprs: []analyze.Expr{oid}}
	rt := []*analyze.RangeTblEntry{pgClass, join, group}
	wantSQL(t, selectQ(rt, fromPgClass(),
		&analyze.Var{RT: 2, Att: 1, Type: pgoid.OIDOID, TypMod: -1},
		&analyze.Var{RT: 3, Att: 1, Type: pgoid.OIDOID, TypMod: -1}),
		`SELECT r1_1."oid" AS c1, r1_1."oid" AS c2 FROM "pg_class" AS r1_1`)
}

// TestSubQueryVar: a column of a sub-select or VALUES entry is c<attnum>.
func TestSubQueryVar(t *testing.T) {
	sub := &analyze.RangeTblEntry{Kind: analyze.RTESubquery, Subquery: &analyze.Query{}}
	q := selectQ([]*analyze.RangeTblEntry{sub}, nil, &analyze.Var{RT: 1, Att: 2, Type: pgoid.INT4OID, TypMod: -1})
	wantSQL(t, q, `SELECT r1_1.c2 AS c1`)
}

func TestUnsupportedNodes(t *testing.T) {
	rt := []*analyze.RangeTblEntry{pgClass}
	for _, c := range []struct {
		name string
		x    analyze.Expr
		want string
	}{
		{"whole-row variable", &analyze.Var{RT: 1, Att: 0, Type: pgoid.INT4OID}, "a whole-row reference outside the json functions, count and pg_typeof is not supported in pqlite yet"},
		{"system column", &analyze.Var{RT: 1, Att: -1, Type: pgoid.INT4OID}, "system columns are not supported in pqlite yet"},
		{"aggregate", &analyze.Aggref{Type: pgoid.INT8OID, LevelsUp: 1}, "an aggregate of an outer query is not supported in pqlite yet"},
	} {
		t.Run(c.name, func(t *testing.T) { wantError(t, selectQ(rt, fromPgClass(), c.x), pgerr.FeatureNotSupported, c.want) })
	}
	// A system column must give its own error, not the tid type's.
	wantError(t, selectQ(rt, fromPgClass(), &analyze.Var{RT: 1, Att: -1, Type: pgoid.TIDOID}), pgerr.FeatureNotSupported, "system columns are not supported in pqlite yet")
}

// The Go-equality tests need a registered function that is not native: textregexeq stands for an
// equality operator that SQLite lacks (every registered comparison of the allowlist types is
// native).
const procGoEq = pgoid.F_TEXTREGEXEQ

func relname() *analyze.Var       { return &analyze.Var{RT: 1, Att: 2, Type: pgoid.TEXTOID, TypMod: -1} }
func txt(s string) *analyze.Const { return &analyze.Const{Type: pgoid.TEXTOID, Val: s} }

// setConfig is set_config('pqlite.x', 'y', false): a volatile text.
func setConfig() *analyze.FuncExpr {
	return &analyze.FuncExpr{FuncID: 2078, ResultType: pgoid.TEXTOID, Vol: 'v', Args: []analyze.Expr{txt("pqlite.x"), txt("y"), &analyze.Const{Type: pgoid.BOOLOID, Val: int64(0)}}}
}

func goEq(a, b analyze.Expr) analyze.OpExpr {
	return analyze.OpExpr{OpFuncID: procGoEq, ResultType: pgoid.BOOLOID, Args: []analyze.Expr{a, b}, Vol: 'i'}
}

func textList(vs ...string) *analyze.ArrayExpr {
	a := &analyze.ArrayExpr{ArrayType: pgoid.TEXTARRAYOID, ElemType: pgoid.TEXTOID}
	for _, v := range vs {
		a.Elems = append(a.Elems, txt(v))
	}
	return a
}

// wantRuns checks the SQL of q, runs it, and checks its error: an error the SQL gives at run time
// is not one.
func wantRuns(t *testing.T, h *harness, q *analyze.Query, want string) {
	t.Helper()
	p, err := h.rw.Query(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	sql := p.Steps[0].(rewrite.ExecSQL).SQL
	if sql != want {
		t.Errorf("got  %s\nwant %s", sql, want)
	}
	if _, err := h.run(sql); err != nil {
		t.Errorf("%s: %v", sql, err)
	}
}

func wantFails(t *testing.T, h *harness, q *analyze.Query, message string) {
	t.Helper()
	_, err := h.rw.Query(t.Context(), q)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != message {
		t.Errorf("error %v, want 0A000 %q", err, message)
	}
}

// TestArrayOpChains: over an ArrayExpr, a native = ANY is IN, a native <> ALL is NOT IN, and any
// other operator is an OR or AND chain that repeats the left side; a volatile left side is 0A000
// where it would be repeated.
func TestArrayOpChains(t *testing.T) {
	h := newHarness(t)
	rt := []*analyze.RangeTblEntry{pgClass}
	saop := func(l analyze.Expr, useOr bool, op uint32, a *analyze.ArrayExpr) *analyze.Query {
		return selectQ(rt, fromPgClass(), &analyze.ScalarArrayOpExpr{OpFuncID: op, UseOr: useOr, InputColl: pgoid.DEFAULT_COLLATION_OID, Args: []analyze.Expr{l, a}, Vol: 'i'})
	}
	const from = ` FROM "pg_class" AS r1_1`
	wantRuns(t, h, saop(relname(), false, procGoEq, textList("a", "b")),
		`SELECT (pgi(1254, r1_1."relname", 'a') AND pgi(1254, r1_1."relname", 'b')) AS c1`+from)
	wantRuns(t, h, saop(relname(), true, procGoEq, textList("a", "b")),
		`SELECT (pgi(1254, r1_1."relname", 'a') OR pgi(1254, r1_1."relname", 'b')) AS c1`+from)
	wantRuns(t, h, saop(relname(), true, procGoEq, textList("a")), `SELECT pgi(1254, r1_1."relname", 'a') AS c1`+from)
	wantRuns(t, h, saop(relname(), true, pgoid.F_TEXTEQ, textList("a", "b")), `SELECT (r1_1."relname" IN ('a', 'b')) AS c1`+from)
	wantRuns(t, h, saop(relname(), false, pgoid.F_TEXTNE, textList("a", "b")), `SELECT (r1_1."relname" NOT IN ('a', 'b')) AS c1`+from)
	wantRuns(t, h, saop(relname(), false, pgoid.F_TEXTEQ, textList("a", "b")),
		`SELECT ((r1_1."relname" = 'a') AND (r1_1."relname" = 'b')) AS c1`+from)
	wantRuns(t, h, saop(relname(), true, pgoid.F_TEXTNE, textList("a", "b")),
		`SELECT ((r1_1."relname" <> 'a') OR (r1_1."relname" <> 'b')) AS c1`+from)
	// A native IN evaluates its left side once; a chain of one element does too.
	wantRuns(t, h, saop(setConfig(), true, pgoid.F_TEXTEQ, textList("a", "b")),
		`SELECT (pgv(2078, 'pqlite.x', 'y', 0) IN ('a', 'b')) AS c1`+from)
	wantRuns(t, h, saop(setConfig(), true, procGoEq, textList("a")), `SELECT pgi(1254, pgv(2078, 'pqlite.x', 'y', 0), 'a') AS c1`+from)
	wantFails(t, h, saop(setConfig(), true, procGoEq, textList("a", "b")), "ANY/ALL over a list with a volatile left operand is not supported in pqlite yet")
}

// TestGoEquality: IS DISTINCT FROM, NULLIF and CASE over an equality that SQLite lacks.
func TestGoEquality(t *testing.T) {
	h := newHarness(t)
	rt := []*analyze.RangeTblEntry{pgClass}
	const from = ` FROM "pg_class" AS r1_1`
	q := func(x analyze.Expr) *analyze.Query { return selectQ(rt, fromPgClass(), x) }

	d := goEq(relname(), txt("a"))
	wantRuns(t, h, q(&analyze.DistinctExpr{OpExpr: d}),
		`SELECT CASE WHEN r1_1."relname" IS NULL THEN 'a' IS NOT NULL WHEN 'a' IS NULL THEN 1 ELSE NOT pgi(1254, r1_1."relname", 'a') END AS c1`+from)
	wantFails(t, h, q(&analyze.DistinctExpr{OpExpr: goEq(setConfig(), txt("a"))}), "IS DISTINCT FROM with a volatile argument is not supported in pqlite yet")

	wantRuns(t, h, q(&analyze.NullIfExpr{OpExpr: d}), `SELECT CASE WHEN pgi(1254, r1_1."relname", 'a') THEN NULL ELSE r1_1."relname" END AS c1`+from)
	wantFails(t, h, q(&analyze.NullIfExpr{OpExpr: goEq(setConfig(), txt("a"))}), "NULLIF with a volatile first argument is not supported in pqlite yet")

	test := &analyze.CaseTestExpr{Type: pgoid.TEXTOID, TypMod: -1}
	when := func(s string, n int64) *analyze.CaseWhen {
		op := goEq(test, txt(s))
		return &analyze.CaseWhen{Cond: &op, Result: i4(n)}
	}
	wantRuns(t, h, q(&analyze.CaseExpr{Type: pgoid.INT4OID, Arg: relname(), Whens: []*analyze.CaseWhen{when("a", 1), when("b", 2)}}),
		`SELECT CASE WHEN pgi(1254, r1_1."relname", 'a') THEN 1 WHEN pgi(1254, r1_1."relname", 'b') THEN 2 ELSE NULL END AS c1`+from)
	// The test expression is written once where one WHEN uses it once.
	wantRuns(t, h, q(&analyze.CaseExpr{Type: pgoid.INT4OID, Arg: setConfig(), Whens: []*analyze.CaseWhen{when("a", 1)}}),
		`SELECT CASE WHEN pgi(1254, pgv(2078, 'pqlite.x', 'y', 0), 'a') THEN 1 ELSE NULL END AS c1`+from)
	wantFails(t, h, q(&analyze.CaseExpr{Type: pgoid.INT4OID, Arg: setConfig(), Whens: []*analyze.CaseWhen{when("a", 1), when("b", 2)}}),
		"CASE with a volatile test expression is not supported in pqlite yet")
}

// TestLiterals: stored forms come out as SQLite literals without a CAST.
func TestLiterals(t *testing.T) {
	var xs []analyze.Expr
	for _, c := range []struct {
		typ uint32
		v   pgtypes.Datum
	}{
		{pgoid.TEXTOID, "a'b"}, {pgoid.BYTEAOID, []byte{}}, {pgoid.INT8OID, int64(-5)}, {pgoid.FLOAT8OID, 3.0},
	} {
		xs = append(xs, &analyze.Const{Type: c.typ, Val: c.v})
	}
	p := wantSQL(t, selectQ(nil, nil, xs...), `SELECT 'a''b' AS c1, x'' AS c2, -5 AS c3, 3e+00 AS c4`)
	if strings.Contains(p.Steps[0].(rewrite.ExecSQL).SQL, "CAST") {
		t.Error("CAST in the SQL")
	}
}

// TestPlanWrites: a plan that calls nextval or setval writes a sequence, so the session must hold the
// writer for it (R33); one that calls currval, lastval or any other function does not. The call may
// be in a sub-select.
func TestPlanWrites(t *testing.T) {
	call := func(id uint32, vol byte, args ...analyze.Expr) analyze.Expr {
		return &analyze.FuncExpr{FuncID: id, ResultType: pgoid.INT8OID, Vol: vol, Args: args}
	}
	sub := func(x analyze.Expr) analyze.Expr {
		return &analyze.SubLink{Kind: analyze.SubLinkExpr, Subselect: selectQ(nil, nil, x)}
	}
	for _, c := range []struct {
		name   string
		x      analyze.Expr
		writes bool
	}{
		{"nextval", call(pgoid.F_NEXTVAL, 'v', i4(1)), true},
		{"setval", call(pgoid.F_SETVAL_REGCLASS_INT8, 'v', i4(1), i8(5)), true},
		{"setval3", call(pgoid.F_SETVAL_REGCLASS_INT8_BOOL, 'v', i4(1), i8(5), &analyze.Const{Type: pgoid.BOOLOID, Val: int64(1)}), true},
		{"nextval in a sub-select", sub(call(pgoid.F_NEXTVAL, 'v', i4(1))), true},
		{"currval", call(pgoid.F_CURRVAL, 'v', i4(1)), false},
		{"lastval", call(pgoid.F_LASTVAL, 'v'), false},
	} {
		p, err := rewriteQ(t, selectQ(nil, nil, c.x))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if p.Writes != c.writes {
			t.Errorf("%s: Writes %v, want %v", c.name, p.Writes, c.writes)
		}
	}
}

// TestPlaceholderFunctionsAreUnsupported: the SQL functions of pg_proc whose body is the placeholder "see
// system_functions.sql", and that package pgfunc has no body for, are 0A000 at rewrite; run as SQL they gave
// 42601 "syntax error at or near "see"".
func TestPlaceholderFunctionsAreUnsupported(t *testing.T) {
	rt := []*analyze.RangeTblEntry{pgClass}
	for _, c := range []struct {
		oid  int32
		name string
	}{
		{pgoid.F_PG_RELATION_SIZE_REGCLASS, "pg_relation_size"},
		{pgoid.F_SUBSTRING_TEXT_TEXT_TEXT, "substring"},
		{pgoid.F_PATH_CONTAIN_PT, "path_contain_pt"},
		{pgoid.F_POLYGON_CIRCLE, "polygon"},
		{pgoid.F_INT8PL_INET, "int8pl_inet"},
		{pgoid.F_NUMERIC_PL_PG_LSN, "numeric_pl_pg_lsn"},
		{pgoid.F_XPATH_TEXT_XML, "xpath"},
		{pgoid.F_XPATH_EXISTS_TEXT_XML, "xpath_exists"},
		{pgoid.F_TS_DEBUG_REGCONFIG_TEXT, "ts_debug"},
		{pgoid.F_TS_DEBUG_TEXT, "ts_debug"},
	} {
		t.Run(fmt.Sprintf("%s %d", c.name, c.oid), func(t *testing.T) {
			wantError(t, selectQ(rt, fromPgClass(), &analyze.FuncExpr{FuncID: uint32(c.oid), ResultType: pgoid.INT8OID, Vol: 'i'}),
				pgerr.FeatureNotSupported, "function "+c.name+" is not supported in pqlite yet")
		})
	}
}
