package ddl

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

type addr = catalog.ObjectAddress

func ref(class, oid uint32, sub int32) addr { return addr{ClassID: class, ObjectID: oid, SubID: sub} }

func relRef(oid uint32, sub int32) addr { return ref(relationRelationID, oid, sub) }
func typeRef(oid uint32) addr           { return ref(typeRelationID, oid, 0) }
func procRef(oid uint32) addr           { return ref(procedureRelationID, oid, 0) }
func operRef(oid uint32) addr           { return ref(operatorRelationID, oid, 0) }
func collRef(oid uint32) addr           { return ref(collationRelationID, oid, 0) }
func wantRefs(t *testing.T, what string, got, want []addr) {
	t.Helper()
	if len(got) != len(want) || (len(got) > 0 && !slices.Equal(got, want)) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

// analyzer is an analyzer on the Tx of the environment, with the search path "$user", public.
func (e *env) analyzer() *analyze.Analyzer {
	return &analyze.Analyzer{Cat: e.x.Tx.Snapshot, Path: e.x.Path, Env: pgtypes.DefaultEnv(), Database: "postgres"}
}

// table makes the relation t of the public schema with the columns a (integer) and b (text), and
// the scope that a query on it has.
func (d d) table(name string) (uint32, *analyze.Scope) {
	d.t.Helper()
	ctx := context.Background()
	oid := d.class(2200, 'r', name)
	d.must(d.e.x.Tx.InsertAttribute(ctx, &catalog.Attribute{RelID: oid, Name: "b", TypeID: 25, Len: -1, Num: 2, TypMod: -1, Align: 'i', Storage: 'x', IsLocal: true, Collation: 100}))
	attrs, err := d.e.x.Tx.Attributes(ctx, oid)
	d.must(err)
	item := &analyze.ScopeItem{Name: "t", RTIndex: 1, RelID: oid, Aliased: true, RelVisible: true, ColsVisible: true}
	for _, a := range attrs {
		item.Cols = append(item.Cols, analyze.ScopeCol{Name: a.Name, AttNum: a.Num, Type: a.TypeID, TypMod: a.TypMod, Coll: a.Collation})
	}
	return oid, &analyze.Scope{Items: []*analyze.ScopeItem{item}}
}

// analyzed analyzes the expression sql in the scope sc.
func analyzed(t *testing.T, e *env, sc *analyze.Scope, sql string) analyze.Expr {
	t.Helper()
	full := "SELECT " + sql + " FROM t"
	stmt := parseOne(t, full).(*nodes.SelectStmt)
	x, err := e.analyzer().Expr(context.Background(), full, stmt.TargetList.Items[0].(*nodes.ResTarget).Val, sc, analyze.ExprKindSelectTarget)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return x
}

// TestExprRefs: find_expr_references_walker (dependency.c:1891) on expressions of the analyzer. The
// references come in the order of the walk, with duplicates: dedupRefs sorts them.
func TestExprRefs(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := d{t, e}
	cat := e.x.Tx.Snapshot
	R, sc := d.table("t")
	const (
		int4eq, int4gt, int4pl, int42eq = 96, 521, 551, 533
		texteq, upper, int8fn           = 98, 871, 481
	)

	for _, c := range []struct {
		sql  string
		want []addr
	}{
		// A Var is its column, an operator its own OID and a Const its type.
		{"t.a + 1", []addr{operRef(int4pl), relRef(R, 1), typeRef(pgoid.INT4OID)}},
		{"upper(t.b)", []addr{procRef(upper), relRef(R, 2)}},
		{"t.a::bigint", []addr{procRef(int8fn), relRef(R, 1)}},
		// No function stands for these, so the node names its type.
		{"t.a::text", []addr{typeRef(pgoid.TEXTOID), relRef(R, 1)}},
		{"t.b::varchar", []addr{typeRef(pgoid.VARCHAROID), relRef(R, 2)}},
		{`t.b COLLATE "C"`, []addr{collRef(pgoid.C_COLLATION_OID), relRef(R, 2)}},
		// The operators of the array and distinct forms; the array type is not a reference.
		{"t.a IN (1, 2)", []addr{operRef(int4eq), relRef(R, 1), typeRef(pgoid.INT4OID), typeRef(pgoid.INT4OID)}},
		{"t.a IS DISTINCT FROM 1", []addr{operRef(int4eq), relRef(R, 1), typeRef(pgoid.INT4OID)}},
		{"NULLIF(t.a, 1)", []addr{operRef(int4eq), relRef(R, 1), typeRef(pgoid.INT4OID)}},
		// Nodes with no reference of their own pass their arguments through.
		{"CASE WHEN t.a > 0 THEN t.b ELSE 'x' END", []addr{operRef(int4gt), relRef(R, 1), typeRef(pgoid.INT4OID), relRef(R, 2), typeRef(pgoid.TEXTOID)}},
		{"COALESCE(t.a, 2)", []addr{relRef(R, 1), typeRef(pgoid.INT4OID)}},
		{"GREATEST(t.a, 2)", []addr{relRef(R, 1), typeRef(pgoid.INT4OID)}},
		{"t.a IS NULL", []addr{relRef(R, 1)}},
		{"(t.a > 1) IS TRUE", []addr{operRef(int4gt), relRef(R, 1), typeRef(pgoid.INT4OID)}},
		{"t.a > 0 AND t.b = 'x'", []addr{operRef(int4gt), relRef(R, 1), typeRef(pgoid.INT4OID), operRef(texteq), relRef(R, 2), typeRef(pgoid.TEXTOID)}},
		{"json_object('a': t.a RETURNING text)", []addr{typeRef(pgoid.UNKNOWNOID), relRef(R, 1), typeRef(pgoid.TEXTOID)}},
		{"t.b IS JSON OBJECT", []addr{relRef(R, 2)}},
		{"current_date", nil},
		{"'1259'::regclass", []addr{typeRef(pgoid.REGCLASSOID), relRef(1259, 0)}},
		// A sub-SELECT: the test expression first, then the query: its relation, then what it uses.
		{"t.a IN (SELECT relnatts FROM pg_catalog.pg_class)", []addr{
			operRef(int42eq), relRef(R, 1), typeRef(pgoid.INT2OID), relRef(1259, 0), relRef(1259, relnatts(t, e)),
		}},
	} {
		got, err := exprRefs(ctx, cat, analyzed(t, e, sc, c.sql), R)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		wantRefs(t, c.sql, got, c.want)
	}
}

func relnatts(t *testing.T, e *env) int32 {
	t.Helper()
	attrs, err := e.x.Tx.Attributes(context.Background(), 1259)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range attrs {
		if a.Name == "relnatts" {
			return int32(a.Num)
		}
	}
	t.Fatal("pg_class has no relnatts")
	return 0
}

// TestExprRefsConst: the OID-alias rule for a Const (dependency.c:1967-1974), one row per alias type; an
// OID that is not in the catalog, a NULL and a collation that is the default add nothing.
func TestExprRefsConst(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cat := e.x.Tx.Snapshot
	oid := func(typ uint32, v int64) analyze.Expr { return &analyze.Const{Type: typ, Val: v} }
	for _, c := range []struct {
		what string
		e    analyze.Expr
		want []addr
	}{
		{"regproc", oid(pgoid.REGPROCOID, 1299), []addr{typeRef(pgoid.REGPROCOID), procRef(1299)}},
		{"regprocedure", oid(pgoid.REGPROCEDUREOID, 1299), []addr{typeRef(pgoid.REGPROCEDUREOID), procRef(1299)}},
		{"regoper", oid(pgoid.REGOPEROID, 551), []addr{typeRef(pgoid.REGOPEROID), operRef(551)}},
		{"regoperator", oid(pgoid.REGOPERATOROID, 551), []addr{typeRef(pgoid.REGOPERATOROID), operRef(551)}},
		{"regclass", oid(pgoid.REGCLASSOID, 1259), []addr{typeRef(pgoid.REGCLASSOID), relRef(1259, 0)}},
		{"regtype", oid(pgoid.REGTYPEOID, 23), []addr{typeRef(pgoid.REGTYPEOID), typeRef(23)}},
		{"regcollation", oid(pgoid.REGCOLLATIONOID, 950), []addr{typeRef(pgoid.REGCOLLATIONOID), collRef(950)}},
		{"regnamespace", oid(pgoid.REGNAMESPACEOID, 11), []addr{typeRef(pgoid.REGNAMESPACEOID), ref(namespaceRelationID, 11, 0)}},
		// pg_ts_config and pg_ts_dict have only bootstrap rows, which are pinned, so these record nothing.
		{"regconfig", oid(pgoid.REGCONFIGOID, 3748), []addr{typeRef(pgoid.REGCONFIGOID)}},
		{"regdictionary", oid(pgoid.REGDICTIONARYOID, 3765), []addr{typeRef(pgoid.REGDICTIONARYOID)}},
		{"no such class", oid(pgoid.REGCLASSOID, 4000000), []addr{typeRef(pgoid.REGCLASSOID)}},
		{"no such proc", oid(pgoid.REGPROCOID, 4000000), []addr{typeRef(pgoid.REGPROCOID)}},
		{"NULL", &analyze.Const{Type: pgoid.REGCLASSOID, IsNull: true}, []addr{typeRef(pgoid.REGCLASSOID)}},
		{"oid is no alias", oid(pgoid.OIDOID, 1259), []addr{typeRef(pgoid.OIDOID)}},
		{"collation", &analyze.Const{Type: pgoid.TEXTOID, Coll: pgoid.C_COLLATION_OID, Val: "x"}, []addr{typeRef(pgoid.TEXTOID), collRef(pgoid.C_COLLATION_OID)}},
		{"default collation", &analyze.Const{Type: pgoid.TEXTOID, Coll: pgoid.DEFAULT_COLLATION_OID, Val: "x"}, []addr{typeRef(pgoid.TEXTOID)}},
	} {
		got, err := exprRefs(ctx, cat, c.e, 0)
		if err != nil {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		wantRefs(t, c.what, got, c.want)
	}

	// Dependencies on roles are shared among databases, which pqlite has no way to record.
	_, err := exprRefs(ctx, cat, oid(pgoid.REGROLEOID, 10), 0)
	wantErr(t, err, "0A000", "constant of the type regrole cannot be used here")
}

// bogus is an Expr that the walker does not know.
type bogus struct{ analyze.Expr }

// TestExprRefsErrors: what the walker refuses, with the text of PostgreSQL's elog and ereport.
func TestExprRefsErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	cat := e.x.Tx.Snapshot
	for _, c := range []struct {
		what string
		e    analyze.Expr
		rel  uint32
		msg  string
	}{
		{"a node kind of no case", bogus{}, 1259, "unrecognized node type: ddl.bogus"},
		{"nested in a known one", &analyze.NullTest{Arg: bogus{}}, 1259, "unrecognized node type: ddl.bogus"},
		{"varno past the range table", &analyze.Var{RT: 2, Att: 1}, 1259, "invalid varno 2"},
		{"varno 0", &analyze.Var{RT: 0, Att: 1}, 1259, "invalid varno 0"},
		{"no range table", &analyze.Var{RT: 1, Att: 1}, 0, "invalid varno 1"},
		{"varlevelsup past the stack", &analyze.Var{RT: 1, Att: 1, LevelsUp: 1}, 1259, "invalid varlevelsup 1"},
		{"a Query with the wrong result relation", &analyze.SubLink{Kind: analyze.SubLinkExists, Subselect: &analyze.Query{CommandType: analyze.CmdInsert}}, 0, "invalid resultRelation 0"},
	} {
		got, err := exprRefs(ctx, cat, c.e, c.rel)
		if got != nil {
			t.Errorf("%s: references %v with the error", c.what, got)
		}
		wantErr(t, err, "XX000", c.msg)
	}
}

// exprSamples has one expression for each kind of node of package analyze, with the references the
// walker must find: none of PostgreSQL's cases may be left out.
func exprSamples() map[string]struct {
	e    analyze.Expr
	want []addr
} {
	const R = 70000
	v := func(att int16) analyze.Expr { return &analyze.Var{RT: 1, Att: att} }
	i4 := func() analyze.Expr { return &analyze.Const{Type: pgoid.INT4OID} }
	type sample = struct {
		e    analyze.Expr
		want []addr
	}
	op := analyze.OpExpr{OpNo: 96, OpFuncID: 65, Args: []analyze.Expr{v(1), i4()}}
	opRefs := []addr{operRef(96), relRef(R, 1), typeRef(pgoid.INT4OID)}
	return map[string]sample{
		"Const": {&analyze.Const{Type: pgoid.TEXTOID, Coll: pgoid.C_COLLATION_OID}, []addr{typeRef(pgoid.TEXTOID), collRef(pgoid.C_COLLATION_OID)}},
		"Var":   {v(2), []addr{relRef(R, 2)}},
		"Param": {&analyze.Param{Type: pgoid.INT2OID, Coll: pgoid.C_COLLATION_OID}, []addr{typeRef(pgoid.INT2OID), collRef(pgoid.C_COLLATION_OID)}},
		// The result of a function and an operator is not a reference: the function or operator is.
		"FuncExpr":     {&analyze.FuncExpr{FuncID: 871, ResultType: pgoid.TEXTOID, Args: []analyze.Expr{v(1)}}, []addr{procRef(871), relRef(R, 1)}},
		"OpExpr":       {&op, opRefs},
		"DistinctExpr": {&analyze.DistinctExpr{OpExpr: op}, opRefs},
		"NullIfExpr":   {&analyze.NullIfExpr{OpExpr: op}, opRefs},
		"ScalarArrayOpExpr": {&analyze.ScalarArrayOpExpr{OpNo: 96, OpFuncID: 65, Args: []analyze.Expr{v(1), &analyze.ArrayExpr{ArrayType: 1007, ElemType: pgoid.INT4OID, Elems: []analyze.Expr{i4()}}}},
			[]addr{operRef(96), relRef(R, 1), typeRef(pgoid.INT4OID)}},
		"ArrayExpr": {&analyze.ArrayExpr{ArrayType: 1007, ElemType: pgoid.INT4OID, Elems: []analyze.Expr{i4()}}, []addr{typeRef(pgoid.INT4OID)}},
		"BoolExpr":  {&analyze.BoolExpr{Op: analyze.NotExpr, Args: []analyze.Expr{v(1)}}, []addr{relRef(R, 1)}},
		"RelabelType": {&analyze.RelabelType{Arg: v(2), ResultType: pgoid.VARCHAROID, Coll: pgoid.C_COLLATION_OID},
			[]addr{typeRef(pgoid.VARCHAROID), collRef(pgoid.C_COLLATION_OID), relRef(R, 2)}},
		// The default collation is pinned and left out of a node that names one.
		"CoerceViaIO": {&analyze.CoerceViaIO{Arg: v(1), ResultType: pgoid.TEXTOID, Coll: pgoid.DEFAULT_COLLATION_OID}, []addr{typeRef(pgoid.TEXTOID), relRef(R, 1)}},
		"ArrayCoerceExpr": {&analyze.ArrayCoerceExpr{Arg: v(1), ElemExpr: &analyze.CaseTestExpr{Type: pgoid.INT4OID}, ResultType: pgoid.INT8ARRAYOID, Coll: pgoid.DEFAULT_COLLATION_OID},
			[]addr{typeRef(pgoid.INT8ARRAYOID), relRef(R, 1)}},
		// A domain is referred to by the coercion to it, as a type; the value of a check refers to nothing.
		"CoerceToDomain": {&analyze.CoerceToDomain{Arg: v(1), ResultType: 70010, Coll: pgoid.C_COLLATION_OID},
			[]addr{typeRef(70010), collRef(pgoid.C_COLLATION_OID), relRef(R, 1)}},
		"CoerceToDomainValue": {&analyze.CoerceToDomainValue{Type: pgoid.INT4OID}, nil},
		// A slice with an omitted lower bound: the nil bound is no reference.
		"SubscriptingRef": {&analyze.SubscriptingRef{ContainerType: 1007, ElemType: pgoid.INT4OID, ResultType: 1007,
			Upper: []analyze.Expr{i4()}, Lower: []analyze.Expr{nil}, Container: v(1)}, []addr{typeRef(pgoid.INT4OID), relRef(R, 1)}},
		// A CollateExpr gives its collation unconditionally.
		"CollateExpr": {&analyze.CollateExpr{Arg: v(2), CollOID: pgoid.DEFAULT_COLLATION_OID}, []addr{collRef(pgoid.DEFAULT_COLLATION_OID), relRef(R, 2)}},
		"CaseExpr": {&analyze.CaseExpr{Type: pgoid.TEXTOID, Arg: v(1), Whens: []*analyze.CaseWhen{{Cond: i4(), Result: v(2)}}, Default: &analyze.Const{Type: pgoid.TEXTOID}},
			[]addr{relRef(R, 1), typeRef(pgoid.INT4OID), relRef(R, 2), typeRef(pgoid.TEXTOID)}},
		"CaseTestExpr": {&analyze.CaseTestExpr{Type: pgoid.INT4OID}, nil},
		"CoalesceExpr": {&analyze.CoalesceExpr{Type: pgoid.INT4OID, Args: []analyze.Expr{v(1), i4()}}, []addr{relRef(R, 1), typeRef(pgoid.INT4OID)}},
		"MinMaxExpr":   {&analyze.MinMaxExpr{Type: pgoid.INT4OID, Args: []analyze.Expr{v(1), i4()}}, []addr{relRef(R, 1), typeRef(pgoid.INT4OID)}},
		"RowExpr":      {&analyze.RowExpr{RowTypeID: pgoid.RECORDOID, Args: []analyze.Expr{v(1), i4()}}, []addr{relRef(R, 1), typeRef(pgoid.INT4OID)}},
		"FieldSelect":  {&analyze.FieldSelect{Arg: v(1), FieldNum: 1, ResultType: pgoid.INT4OID}, []addr{relRef(R, 1)}},
		"NullTest":     {&analyze.NullTest{Arg: v(1)}, []addr{relRef(R, 1)}},
		"BooleanTest":  {&analyze.BooleanTest{Arg: v(1)}, []addr{relRef(R, 1)}},
		// The SQL/JSON nodes name nothing themselves: the walk reaches the parts of each.
		"JsonValueExpr": {&analyze.JsonValueExpr{Raw: v(1), Formatted: i4()}, []addr{relRef(R, 1), typeRef(pgoid.INT4OID)}},
		"JsonConstructorExpr": {&analyze.JsonConstructorExpr{Args: []analyze.Expr{v(1)}, Func: &analyze.Aggref{FnOID: 3175},
			Coercion: &analyze.CoerceViaIO{Arg: &analyze.CaseTestExpr{Type: pgoid.JSONOID}, ResultType: pgoid.TEXTOID, Coll: pgoid.DEFAULT_COLLATION_OID}},
			[]addr{relRef(R, 1), procRef(3175), typeRef(pgoid.TEXTOID)}},
		"JsonIsPredicate": {&analyze.JsonIsPredicate{Expr: v(2)}, []addr{relRef(R, 2)}},
		"JsonExpr": {&analyze.JsonExpr{Formatted: v(1), PathSpec: &analyze.Const{Type: pgoid.JSONPATHOID}, PassingValues: []analyze.Expr{v(2)},
			OnEmpty: &analyze.JsonBehavior{Expr: i4()}, OnError: &analyze.JsonBehavior{}},
			[]addr{relRef(R, 1), typeRef(pgoid.JSONPATHOID), relRef(R, 2), typeRef(pgoid.INT4OID)}},
		"SQLValueFunction": {&analyze.SQLValueFunction{Op: analyze.SVFCurrentUser, Type: pgoid.NAMEOID}, nil},
		// The order of Aggref: direct arguments, arguments, ORDER BY, DISTINCT, FILTER; the clauses
		// give their operators.
		"Aggref": {&analyze.Aggref{FnOID: 2108, Type: 20, DirectArgs: []analyze.Expr{i4()}, Args: []*analyze.TargetEntry{{Expr: v(1)}},
			Order: []*analyze.SortGroupClause{{EqOp: 96, SortOp: 97}}, Distinct: []*analyze.SortGroupClause{{EqOp: 98}}, Filter: v(2)},
			[]addr{procRef(2108), typeRef(pgoid.INT4OID), relRef(R, 1), operRef(96), operRef(97), operRef(98), relRef(R, 2)}},
		"WindowFunc": {&analyze.WindowFunc{FnOID: 3100, Type: 20, Args: []analyze.Expr{v(1)}, Filter: v(2), WinRef: 1},
			[]addr{procRef(3100), relRef(R, 1), relRef(R, 2)}},
		"GroupingFunc": {&analyze.GroupingFunc{Args: []analyze.Expr{v(1)}, Refs: []int{1}}, []addr{relRef(R, 1)}},
		"SubLink": {&analyze.SubLink{Kind: analyze.SubLinkAny,
			TestExpr: &analyze.OpExpr{OpNo: 551, Args: []analyze.Expr{v(1), &analyze.Param{Kind: 2, ID: 1, Type: pgoid.INT2OID}}},
			Subselect: &analyze.Query{RTable: []*analyze.RangeTblEntry{{Kind: analyze.RTERelation, RelID: 1259}},
				TargetList: []*analyze.TargetEntry{{Expr: &analyze.Var{RT: 1, Att: 16}}}}},
			[]addr{operRef(551), relRef(R, 1), typeRef(pgoid.INT2OID), relRef(1259, 0), relRef(1259, 16)}},
		// The type is not a reference: a SetToDefault is replaced before it is stored.
		"SetToDefault": {&analyze.SetToDefault{Type: pgoid.INT4OID}, nil},
		// merge_action() is text, a pinned type, and appears only in the RETURNING list of a MERGE.
		"MergeSupportFunc": {&analyze.MergeSupportFunc{Type: pgoid.TEXTOID}, nil},
	}
}

// TestExprKindsHandled: every node that implements analyze.Expr has a sample, and the walker takes
// each sample. The kinds are the receivers of exprNode methods in the sources of package analyze, as
// store_test.go's registry test finds them, so a new kind fails here until the walker knows it.
func TestExprKindsHandled(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, filepath.Join("..", "analyze"), func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, f := range pkgs["analyze"].Files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 || fd.Name.Name != "exprNode" {
				continue
			}
			kinds = append(kinds, fd.Recv.List[0].Type.(*ast.StarExpr).X.(*ast.Ident).Name)
		}
	}
	if len(kinds) < 20 {
		t.Fatalf("found %d node kinds %v: the test misses them", len(kinds), kinds)
	}
	e := newEnv(t)
	cat := e.x.Tx.Snapshot
	samples := exprSamples()
	for _, k := range kinds {
		s, ok := samples[k]
		if !ok {
			t.Errorf("node kind %s has no sample: add it, and its case to the walker", k)
			continue
		}
		if name := reflect.TypeOf(s.e).Elem().Name(); name != k {
			t.Errorf("sample %s is a %s", k, name)
		}
		got, err := exprRefs(context.Background(), cat, s.e, 70000)
		if err != nil {
			t.Errorf("%s: %v", k, err)
			continue
		}
		wantRefs(t, k, got, s.want)
	}
	for k := range samples {
		if !slices.Contains(kinds, k) {
			t.Errorf("sample %s is of no node kind", k)
		}
	}
}

// TestQueryRefs: the Query case of the walker (dependency.c:2331), reached through a sub-SELECT. The
// references are those after dedupRefs, in its order.
func TestQueryRefs(t *testing.T) {
	e := newEnv(t)
	cat := e.x.Tx.Snapshot
	cv := func(typ uint32) analyze.Expr { return &analyze.Const{Type: typ} }
	v := func(rt int, att int16, up int) analyze.Expr { return &analyze.Var{RT: rt, Att: att, LevelsUp: up} }
	sgc := func(eq, sort uint32) *analyze.SortGroupClause {
		return &analyze.SortGroupClause{EqOp: eq, SortOp: sort}
	}
	rel := func(oid uint32) *analyze.RangeTblEntry {
		return &analyze.RangeTblEntry{Kind: analyze.RTERelation, RelID: oid}
	}
	te := func(x analyze.Expr) *analyze.TargetEntry { return &analyze.TargetEntry{Expr: x} }
	sub := &analyze.Query{
		RTable: []*analyze.RangeTblEntry{
			rel(71001),
			rel(71002),
			// Only the merged column of a join is examined, and only when it is not a Var.
			{Kind: analyze.RTEJoin, JoinMergedCols: 1, JoinAliasVars: []analyze.Expr{
				&analyze.FuncExpr{FuncID: 72001, Args: []analyze.Expr{v(1, 7, 0)}}, &analyze.FuncExpr{FuncID: 72009, Args: []analyze.Expr{v(2, 8, 0)}}}},
			{Kind: analyze.RTEValues, ValuesLists: [][]analyze.Expr{{cv(73001)}}},
			// A sub-SELECT of the range table sees the outer query one level up.
			{Kind: analyze.RTESubquery, Subquery: &analyze.Query{RTable: []*analyze.RangeTblEntry{rel(71003)},
				TargetList: []*analyze.TargetEntry{te(v(1, 1, 0)), te(v(2, 3, 1))}}},
			{Kind: analyze.RTEGroup, GroupExprs: []analyze.Expr{v(1, 5, 0)}},
		},
		TargetList:    []*analyze.TargetEntry{te(v(2, 2, 0))},
		ReturningList: []*analyze.TargetEntry{te(cv(73002))},
		JoinTree: &analyze.FromExpr{
			FromList: []analyze.JoinNode{&analyze.JoinExpr{Larg: &analyze.RangeTblRef{RTIndex: 1}, Rarg: &analyze.RangeTblRef{RTIndex: 2},
				Quals: &analyze.OpExpr{OpNo: 74001, Args: []analyze.Expr{v(1, 1, 0), v(2, 1, 0)}}}},
			Quals: &analyze.OpExpr{OpNo: 74002},
		},
		HavingQual:  &analyze.FuncExpr{FuncID: 72002},
		LimitOffset: cv(73003),
		LimitCount:  cv(73004),
		GroupClause: []*analyze.SortGroupClause{sgc(74003, 74004)},
		// A window gives its in-range functions, a collation other than the default, its clauses and its offsets.
		WindowClause: []*analyze.WindowClause{{StartInRangeFunc: 72003, EndInRangeFunc: 72004, InRangeColl: 950, PartitionClause: []*analyze.SortGroupClause{sgc(74010, 0)},
			OrderClause: []*analyze.SortGroupClause{sgc(74011, 74012)}, StartOffset: cv(73005), EndOffset: cv(73006)}},
		SortClause:     []*analyze.SortGroupClause{sgc(74005, 0)},
		DistinctClause: []*analyze.SortGroupClause{sgc(74006, 74007)},
		SetOperations: &analyze.SetOperationStmt{Larg: &analyze.RangeTblRef{RTIndex: 1}, Rarg: &analyze.RangeTblRef{RTIndex: 2},
			GroupClauses: []*analyze.SortGroupClause{sgc(74008, 74009)}},
	}
	got, err := exprRefs(context.Background(), cat, &analyze.SubLink{Kind: analyze.SubLinkExists, Subselect: sub}, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantRefs(t, "SELECT", dedupRefs(got), []addr{
		operRef(74012), operRef(74011), operRef(74010), operRef(74009), operRef(74008), operRef(74007), operRef(74006), operRef(74005), operRef(74004), operRef(74003), operRef(74002), operRef(74001),
		typeRef(73006), typeRef(73005), typeRef(73004), typeRef(73003), typeRef(73002), typeRef(73001),
		procRef(72004), procRef(72003), procRef(72002), procRef(72001),
		relRef(71003, 1), relRef(71002, 1), relRef(71002, 2), relRef(71002, 3), relRef(71001, 1), relRef(71001, 5), relRef(71001, 7), collRef(950),
	})

	// An INSERT or UPDATE depends on each column of its target list that is not junk.
	for _, cmd := range []analyze.CmdType{analyze.CmdInsert, analyze.CmdUpdate} {
		q := &analyze.Query{CommandType: cmd, ResultRelation: 1, RTable: []*analyze.RangeTblEntry{rel(75001)},
			TargetList: []*analyze.TargetEntry{{Expr: cv(pgoid.INT4OID), ResNo: 1}, {Expr: cv(pgoid.INT4OID), ResNo: 3}, {Expr: cv(pgoid.INT4OID), ResNo: 2, ResJunk: true}}}
		got, err := exprRefs(context.Background(), cat, &analyze.SubLink{Kind: analyze.SubLinkExists, Subselect: q}, 0)
		if err != nil {
			t.Fatal(err)
		}
		wantRefs(t, "DML", dedupRefs(got), []addr{relRef(75001, 1), relRef(75001, 3), typeRef(pgoid.INT4OID)})
	}

	// A MERGE has the references of the expressions of its join condition and its actions, which query_tree_walker
	// reaches through the MergeAction nodes, and none for the columns that an action assigns.
	merge := &analyze.Query{CommandType: analyze.CmdMerge, ResultRelation: 1, RTable: []*analyze.RangeTblEntry{rel(75001)},
		MergeJoinCondition: &analyze.FuncExpr{FuncID: 72001},
		MergeActionList: []*analyze.MergeAction{
			{CommandType: analyze.CmdUpdate, Qual: &analyze.FuncExpr{FuncID: 72002}, TargetList: []*analyze.TargetEntry{{Expr: cv(73001), ResNo: 2}}},
			{CommandType: analyze.CmdDelete, Qual: &analyze.FuncExpr{FuncID: 72003}},
		}}
	got, err = exprRefs(context.Background(), cat, &analyze.SubLink{Kind: analyze.SubLinkExists, Subselect: merge}, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantRefs(t, "MERGE", dedupRefs(got), []addr{relRef(75001, 0), typeRef(73001), procRef(72003), procRef(72002), procRef(72001)})
}

// TestDedupRefs: eliminate_duplicate_dependencies and object_address_comparator (dependency.c:2651).
func TestDedupRefs(t *testing.T) {
	for _, c := range []struct {
		what      string
		got, want []addr
	}{
		{"none", nil, nil},
		{"one", []addr{typeRef(23)}, []addr{typeRef(23)}},
		// OID descending, then catalog ascending, then the column as unsigned: whole object first, and
		// -1 last.
		{"order", []addr{typeRef(23), relRef(5000, 2), collRef(950), relRef(5000, 1), ref(1247, 5000, 0), relRef(9000, 0)},
			[]addr{relRef(9000, 0), ref(1247, 5000, 0), relRef(5000, 1), relRef(5000, 2), collRef(950), typeRef(23)}},
		{"duplicates", []addr{typeRef(23), typeRef(23), relRef(9, 1), relRef(9, 1)}, []addr{typeRef(23), relRef(9, 1)}},
		// A reference to a part makes the one to the whole redundant, and only the first part takes
		// its place.
		{"whole and parts", []addr{relRef(9, 0), relRef(9, 3), relRef(9, 2), relRef(9, 2)}, []addr{relRef(9, 2), relRef(9, 3)}},
		{"whole and one part", []addr{relRef(9, 1), relRef(9, 0)}, []addr{relRef(9, 1)}},
		{"system column last", []addr{relRef(9, -1), relRef(9, 1), relRef(9, 0)}, []addr{relRef(9, 1), relRef(9, -1)}},
		{"another catalog's object stays", []addr{relRef(9, 0), ref(1247, 9, 0)}, []addr{ref(1247, 9, 0), relRef(9, 0)}},
	} {
		wantRefs(t, c.what, dedupRefs(slices.Clone(c.got)), c.want)
	}
}

// dependRows is the pg_depend rows of an object, as the Tx reads them: its dependencies.
func dependRows(t *testing.T, e *env, obj addr) []catalog.Depend {
	t.Helper()
	rows, err := e.x.Tx.References(context.Background(), obj)
	if err != nil {
		t.Fatal(err)
	}
	var out []catalog.Depend
	for _, r := range rows {
		out = append(out, *r)
	}
	return out
}

func wantDepends(t *testing.T, what string, got, want []catalog.Depend) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

// TestRecordOnExpr: recordDependencyOnExpr (dependency.c:1591) writes the references that are not
// pinned, in the order of dedupRefs. Most builtins are pinned, so the rows are few.
func TestRecordOnExpr(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := d{t, e}
	u := d.typ(2200, "dd_ut") // numbered below the table, so that the table sorts first
	R, _ := d.table("t")
	tx := e.x.Tx
	dep := func() addr { return ref(attrDefRelationID, d.oid(), 0) }
	record := func(depender addr, x analyze.Expr, dt catalog.DepType) error {
		return recordOnExpr(ctx, tx, depender, x, dt)
	}

	// upper(text) is a pinned function on pinned types: nothing is recorded for them. The user type
	// and the table that a regclass names are.
	fn := &analyze.FuncExpr{FuncID: 871, ResultType: pgoid.TEXTOID, Args: []analyze.Expr{
		&analyze.Const{Type: u}, &analyze.Const{Type: pgoid.TEXTOID},
		&analyze.Const{Type: pgoid.REGCLASSOID, Val: int64(R)}, &analyze.Const{Type: pgoid.REGCLASSOID, Val: int64(1259)}}}
	depender := dep()
	if err := record(depender, fn, catalog.DepNormal); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "recorded", dependRows(t, e, depender), []catalog.Depend{
		{Obj: depender, Ref: relRef(R, 0), Type: catalog.DepNormal},
		{Obj: depender, Ref: typeRef(u), Type: catalog.DepNormal},
	})
	// The same rows with the other behaviour.
	depender = dep()
	if err := record(depender, fn, catalog.DepAuto); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "auto", dependRows(t, e, depender), []catalog.Depend{
		{Obj: depender, Ref: relRef(R, 0), Type: catalog.DepAuto},
		{Obj: depender, Ref: typeRef(u), Type: catalog.DepAuto},
	})
	// Only pinned objects: no row.
	depender = dep()
	if err := record(depender, &analyze.FuncExpr{FuncID: 871, Args: []analyze.Expr{&analyze.Const{Type: pgoid.TEXTOID}}}, catalog.DepNormal); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "pinned", dependRows(t, e, depender), nil)

	// There is no range table: a Var fails, and writes nothing.
	depender = dep()
	err := record(depender, &analyze.OpExpr{OpNo: 96, Args: []analyze.Expr{&analyze.Var{RT: 1, Att: 1}, &analyze.Const{Type: u}}}, catalog.DepNormal)
	wantErr(t, err, "XX000", "invalid varno 1")
	wantDepends(t, "after the error", dependRows(t, e, depender), nil)
}

// TestRecordOnSingleRelExpr: recordDependencyOnSingleRelExpr (dependency.c:1634): the result type is
// a reference, and the references to the columns of the relation take the self behaviour, or run
// the other way.
func TestRecordOnSingleRelExpr(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := d{t, e}
	u := d.typ(2200, "dd_ut")
	R, sc := d.table("t")
	tx := e.x.Tx
	dep := func() addr { return ref(constraintRelationID, d.oid(), 0) }
	// t.a = <a constant of the user type>: a column of R, and a pinned operator and result type.
	cmp := &analyze.OpExpr{OpNo: 96, ResultType: pgoid.BOOLOID, Args: []analyze.Expr{&analyze.Var{RT: 1, Att: 1, Type: pgoid.INT4OID}, &analyze.Const{Type: u}}}
	n, a := catalog.DepNormal, catalog.DepAuto

	// The self references first, with the self behaviour, then the others.
	depender := dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{cmp}, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "split", dependRows(t, e, depender), []catalog.Depend{
		{Obj: depender, Ref: relRef(R, 1), Type: a},
		{Obj: depender, Ref: typeRef(u), Type: n},
	})

	// reverse_self: the column depends on the depender.
	depender = dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{cmp}, R, n, a, true); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "reversed, depender", dependRows(t, e, depender), []catalog.Depend{{Obj: depender, Ref: typeRef(u), Type: n}})
	var found bool
	for _, r := range dependRows(t, e, relRef(R, 1)) {
		found = found || r == catalog.Depend{Obj: relRef(R, 1), Ref: depender, Type: a}
	}
	if !found {
		t.Errorf("reversed: no row of column 1 that depends on %v", depender)
	}

	// The same behaviour for both and no reversal: no split, one list in the order of dedupRefs.
	depender = dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{cmp}, R, n, n, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "no split", dependRows(t, e, depender), []catalog.Depend{
		{Obj: depender, Ref: relRef(R, 1), Type: n},
		{Obj: depender, Ref: typeRef(u), Type: n},
	})

	// The result type is a reference, once, even when a Const has it too.
	depender = dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{&analyze.Const{Type: u}}, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "result type", dependRows(t, e, depender), []catalog.Depend{{Obj: depender, Ref: typeRef(u), Type: n}})
	depender = dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{&analyze.FuncExpr{FuncID: 871, ResultType: u}}, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "result type of a function", dependRows(t, e, depender), []catalog.Depend{{Obj: depender, Ref: typeRef(u), Type: n}})

	// A whole-row Var gives no row: the caller records the whole table when it needs one.
	depender = dep()
	whole := &analyze.FuncExpr{FuncID: 871, ResultType: u, Args: []analyze.Expr{&analyze.Var{RT: 1, Att: 0}}}
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{whole}, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "whole-row", dependRows(t, e, depender), []catalog.Depend{{Obj: depender, Ref: typeRef(u), Type: n}})

	// Pinned: the columns and operators of an expression of the analyzer; the integer result type is
	// pinned, so the column is the one row.
	depender = dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, []analyze.Expr{analyzed(t, e, sc, "t.a + 1")}, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "pinned", dependRows(t, e, depender), []catalog.Depend{{Obj: depender, Ref: relRef(R, 1), Type: a}})

	// A list, as for index expressions (index.c:1205): both read the column and the Const's type, the
	// references are deduplicated across the list, and there is one self row, before the others.
	depender = dep()
	list := []analyze.Expr{analyzed(t, e, sc, "t.a + 1"), cmp, analyzed(t, e, sc, "t.a * 2")}
	if err := recordOnSingleRelExpr(ctx, tx, depender, list, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "list", dependRows(t, e, depender), []catalog.Depend{
		{Obj: depender, Ref: relRef(R, 1), Type: a},
		{Obj: depender, Ref: typeRef(u), Type: n},
	})
	depender = dep()
	list = []analyze.Expr{analyzed(t, e, sc, "t.a + 1"), analyzed(t, e, sc, "t.a * 2")}
	if err := recordOnSingleRelExpr(ctx, tx, depender, list, R, n, a, false); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "list of two on one column", dependRows(t, e, depender), []catalog.Depend{{Obj: depender, Ref: relRef(R, 1), Type: a}})

	// No expression: nothing, whatever the behaviours.
	depender = dep()
	if err := recordOnSingleRelExpr(ctx, tx, depender, nil, R, n, a, true); err != nil {
		t.Fatal(err)
	}
	wantDepends(t, "nil", dependRows(t, e, depender), nil)

	// A Var of another range table entry fails.
	err := recordOnSingleRelExpr(ctx, tx, dep(), []analyze.Expr{&analyze.Var{RT: 2, Att: 1}}, R, n, a, false)
	wantErr(t, err, "XX000", "invalid varno 2")
}
