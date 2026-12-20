package analyze

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestAggregateCall: the Aggref that a call builds. Its argument types are those after DISTINCT and
// ORDER BY, which turn an unknown literal into text; FILTER is kept.
func TestAggregateCall(t *testing.T) {
	a := testAnalyzer(t)
	tests := []struct {
		sql      string
		fnoid    uint32
		argTypes []uint32
		nargs    int // target entries, the ones ORDER BY adds included
		order    int
		distinct int
		star     bool
		filter   bool
	}{
		{sql: "SELECT count(*)", fnoid: 2803, star: true},
		{sql: "SELECT count('a')", fnoid: 2147, argTypes: []uint32{pgoid.UNKNOWNOID}, nargs: 1},
		{sql: "SELECT count(DISTINCT 'a')", fnoid: 2147, argTypes: []uint32{pgoid.TEXTOID}, nargs: 1, distinct: 1},
		{sql: "SELECT string_agg('a', ',' ORDER BY 1)", fnoid: 3538, argTypes: []uint32{pgoid.TEXTOID, pgoid.TEXTOID}, nargs: 3, order: 1},
		{sql: "SELECT count(1) FILTER (WHERE true)", fnoid: 2147, argTypes: []uint32{pgoid.INT4OID}, nargs: 1, filter: true},
	}
	for _, tc := range tests {
		stmts, err := parser.Parse(tc.sql)
		if err != nil || len(stmts) != 1 {
			t.Fatalf("%s: %d statements, %v", tc.sql, len(stmts), err)
		}
		target := stmts[0].Node.(*nodes.SelectStmt).TargetList.Items[0].(*nodes.ResTarget).Val
		e, err := a.Expr(context.Background(), tc.sql, target, nil, ExprKindSelectTarget)
		agg, ok := e.(*Aggref)
		if err != nil || !ok {
			t.Errorf("%s: got %v, %v", tc.sql, e, err)
			continue
		}
		if agg.FnOID != tc.fnoid || agg.Type != pgoid.INT8OID && agg.Type != pgoid.TEXTOID || !slices.Equal(agg.ArgTypes, tc.argTypes) ||
			len(agg.Args) != tc.nargs || len(agg.Order) != tc.order || len(agg.Distinct) != tc.distinct || agg.Star != tc.star ||
			(agg.Filter != nil) != tc.filter || agg.Kind != 'n' || agg.LevelsUp != 0 || agg.Loc != 7 {
			t.Errorf("%s: got %+v", tc.sql, *agg)
		}
	}
}

// TestAggLevels: an Aggref of a sub-SELECT that has the level of the query around it is found from
// that query, and the level of an aggregate is the lowest of its Vars and aggregates.
func TestAggLevels(t *testing.T) {
	inner := &Aggref{LevelsUp: 1, Loc: 9}
	sub := &SubLink{Subselect: &Query{TargetList: []*TargetEntry{{Expr: inner}}}}
	top := &OpExpr{Args: []Expr{&Var{RT: 1, Att: 1, Loc: 3}, sub}}
	for _, tc := range []struct {
		level int
		found bool
	}{{0, true}, {1, false}, {2, false}} {
		if got := containsAggOfLevel(top, tc.level); got != tc.found {
			t.Errorf("containsAggOfLevel level %d: got %v", tc.level, got)
		}
	}
	if loc := locateAggOfLevel(top, 0); loc != 9 {
		t.Errorf("locateAggOfLevel: got %d, want 9", loc)
	}
	if loc := locateAggOfLevel(top, 1); loc != -1 {
		t.Errorf("locateAggOfLevel level 1: got %d, want -1", loc)
	}

	p := testAnalyzer(t).state(context.Background(), "SELECT 1", &Scope{}, ExprKindSelectTarget)
	for _, tc := range []struct {
		name  string
		agg   *Aggref
		level int
		err   string
	}{
		{"no Vars", &Aggref{}, 0, ""},
		{"outer Var", &Aggref{Args: []*TargetEntry{{Expr: &Var{RT: 1, Att: 1, LevelsUp: 1}}}}, 1, ""},
		{"local Var of a sub-SELECT", &Aggref{Args: []*TargetEntry{{Expr: &SubLink{Subselect: &Query{TargetList: []*TargetEntry{{Expr: &Var{RT: 1, Att: 1}}}}}}}}, 0, ""},
		{"lowest of two Vars", &Aggref{Args: []*TargetEntry{{Expr: &Var{RT: 1, Att: 1, LevelsUp: 2}}, {Expr: &Var{RT: 1, Att: 1, LevelsUp: 1}}}}, 1, ""},
		{"Var in FILTER", &Aggref{Filter: &Var{RT: 1, Att: 1, LevelsUp: 1}}, 1, ""},
		{"nested", &Aggref{Args: []*TargetEntry{{Expr: &Aggref{Loc: 5}}}}, 0, "aggregate function calls cannot be nested"},
		{"nested in FILTER", &Aggref{Filter: &Aggref{Loc: 5}}, 0, "aggregate function calls cannot be nested"},
		{"nested outer aggregate is not the same level", &Aggref{Args: []*TargetEntry{{Expr: &Aggref{LevelsUp: 1}}, {Expr: &Var{RT: 1, Att: 1}}}}, 0, ""},
	} {
		level, err := p.checkAggArguments(tc.agg)
		switch pe, _ := err.(*pgerr.Error); {
		case tc.err == "" && err != nil, tc.err != "" && (pe == nil || pe.Message != tc.err || pe.Code != pgerr.GroupingError):
			t.Errorf("%s: got %v", tc.name, err)
		case err == nil && level != tc.level:
			t.Errorf("%s: level %d, want %d", tc.name, level, tc.level)
		}
	}
}

// TestAggWhere: the clause of the query that has the aggregate decides, and the aggregate marks that
// query: one of the level above, from a sub-SELECT, marks the parent.
func TestAggWhere(t *testing.T) {
	a := testAnalyzer(t)
	parent := a.state(context.Background(), "SELECT 1", &Scope{}, ExprKindWhere)
	child := a.state(context.Background(), "SELECT 1", &Scope{}, ExprKindSelectTarget)
	child.parent = parent
	if err := child.checkAggLevels(&Aggref{Args: []*TargetEntry{{Expr: &Var{RT: 1, Att: 1, LevelsUp: 1}}}, Loc: 4}); err == nil ||
		err.(*pgerr.Error).Message != "aggregate functions are not allowed in WHERE" || !parent.hasAggs || child.hasAggs {
		t.Errorf("outer aggregate in WHERE: got %v, parent %v, child %v", err, parent.hasAggs, child.hasAggs)
	}
	parent.kind = ExprKindHaving
	if err := child.checkAggLevels(&Aggref{Args: []*TargetEntry{{Expr: &Var{RT: 1, Att: 1, LevelsUp: 1}}}}); err != nil {
		t.Errorf("outer aggregate in HAVING: %v", err)
	}
}

// TestCopyExpr: a copy shares no node with the original, which a change of the copy leaves as it was.
func TestCopyExpr(t *testing.T) {
	v := &Var{RT: 1, Att: 2, Type: pgoid.INT4OID, NullingRels: []int{3}}
	orig := &DistinctExpr{OpExpr{OpNo: 96, Args: []Expr{v, &CoalesceExpr{Args: []Expr{v, &Const{Type: pgoid.INT4OID}}}}}}
	cp := copyExpr(orig).(*DistinctExpr)
	cp.Args[0].(*Var).Att = 9
	cp.Args[1].(*CoalesceExpr).Args[0].(*Var).Att = 8
	cp.Args[1].(*CoalesceExpr).Args[1] = nil
	if v.Att != 2 || orig.Args[1].(*CoalesceExpr).Args[0].(*Var).Att != 2 || orig.Args[1].(*CoalesceExpr).Args[1] == nil || cp.OpNo != 96 {
		t.Errorf("original changed: %+v %+v", *v, *orig)
	}
}

// joinQuery is a query of two relations, pg_am (1) and pg_namespace (2), and the join of them (3)
// whose columns are the given alias Vars.
func joinQuery(alias ...Expr) *Query {
	rel := func(name string, cols ...string) *RangeTblEntry {
		return &RangeTblEntry{Kind: RTERelation, Eref: &Alias{Name: name, ColNames: cols}}
	}
	return &Query{RTable: []*RangeTblEntry{
		rel("a", "x", "y"), rel("b", "x", "z"),
		{Kind: RTEJoin, Eref: &Alias{Name: "unnamed_join", ColNames: []string{"x", "y", "z"}}, JoinAliasVars: alias},
	}}
}

// TestFlattenJoinAliasVars: a Var of a join becomes the expression the join gives its column, with
// the outer joins of the Var added to the Vars in it.
func TestFlattenJoinAliasVars(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", &Scope{}, ExprKindSelectTarget)
	ax := &Var{RT: 1, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 1}
	bx := &Var{RT: 2, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 2}
	q := joinQuery(
		&CoalesceExpr{Type: pgoid.INT4OID, Args: []Expr{ax, bx}},
		&Var{RT: 1, Att: 2, Type: pgoid.INT4OID, TypMod: -1},
		&RelabelType{Arg: &Var{RT: 2, Att: 2, Type: pgoid.VARCHAROID, TypMod: -1}, ResultType: pgoid.TEXTOID, Format: CoerceImplicitCast},
	)
	// The coalesce of a full join: the Vars take the nulling joins of the Var they stand for, and the
	// Var of the query keeps its location.
	got, err := p.flattenJoinAliasVars(q, &Var{RT: 3, Att: 1, Type: pgoid.INT4OID, NullingRels: []int{4}, Loc: 17})
	c, ok := got.(*CoalesceExpr)
	if err != nil || !ok || !slices.Equal(c.Args[0].(*Var).NullingRels, []int{4}) || !slices.Equal(c.Args[1].(*Var).NullingRels, []int{4}) {
		t.Fatalf("coalesce: got %#v, %v", got, err)
	}
	if len(ax.NullingRels) != 0 {
		t.Errorf("the alias Var of the join changed: %+v", *ax)
	}
	// A plain Var gets its location from the Var of the query and the union of the joins.
	got, err = p.flattenJoinAliasVars(q, &Var{RT: 3, Att: 2, NullingRels: []int{5}, Loc: 17})
	if v, ok := got.(*Var); err != nil || !ok || v.RT != 1 || v.Loc != 17 || !slices.Equal(v.NullingRels, []int{5}) {
		t.Errorf("var: got %#v, %v", got, err)
	}
	// An implicit relabel is standard, through to its Var.
	got, err = p.flattenJoinAliasVars(q, &Var{RT: 3, Att: 3, NullingRels: []int{6}})
	if r, ok := got.(*RelabelType); err != nil || !ok || !slices.Equal(r.Arg.(*Var).NullingRels, []int{6}) {
		t.Errorf("relabel: got %#v, %v", got, err)
	}
	// A Var of a relation, or a whole-row Var, stays.
	for _, v := range []*Var{{RT: 1, Att: 1}, {RT: 3, Att: 0}} {
		if got, err := p.flattenJoinAliasVars(q, v); err != nil || got != Expr(v) {
			t.Errorf("%+v: got %#v, %v", *v, got, err)
		}
	}
	// An alias expression of another kind cannot take nulling joins.
	q = joinQuery(&OpExpr{Args: []Expr{ax}}, ax, ax)
	if _, err := p.flattenJoinAliasVars(q, &Var{RT: 3, Att: 1, NullingRels: []int{4}}); err == nil || err.(*pgerr.Error).Message != "unsupported join alias expression" {
		t.Errorf("operator alias: got %v", err)
	}
	// Without nulling joins nothing is checked.
	if got, err := p.flattenJoinAliasVars(q, &Var{RT: 3, Att: 1}); err != nil {
		t.Errorf("operator alias without joins: got %#v, %v", got, err)
	}
	// An alias carried into a sub-SELECT has the levels of the query it is in.
	sub := &SubLink{Subselect: &Query{TargetList: []*TargetEntry{{Expr: &Var{RT: 3, Att: 2, LevelsUp: 1}}}}}
	got, err = p.flattenJoinAliasVars(joinQuery(ax, ax, ax), sub)
	if v := got.(*SubLink).Subselect.TargetList[0].Expr; err != nil || v.(*Var).RT != 1 || v.(*Var).LevelsUp != 1 {
		t.Errorf("sub-SELECT: got %#v, %v", v, err)
	}
}

// TestGroupedSubLink: a sub-SELECT is checked for the columns of the query around it, which a group
// item covers or not; sub-SELECTs are not analyzed yet, so the tree is built here.
func TestGroupedSubLink(t *testing.T) {
	// pg_am: oid 1, amname 2, amhandler 3, amtype 4. GROUP BY amname.
	build := func(att int16) *Query {
		amname := &Var{RT: 1, Att: 2, Type: pgoid.NAMEOID, TypMod: -1, Coll: 950, Loc: 7}
		outer := &Var{RT: 1, Att: att, Type: pgoid.NAMEOID, TypMod: -1, Coll: 950, LevelsUp: 1, Loc: 30}
		return &Query{
			RTable: []*RangeTblEntry{{Kind: RTERelation, RelID: 2601, Eref: &Alias{Name: "pg_am", ColNames: []string{"oid", "amname", "amhandler", "amtype"}}}},
			TargetList: []*TargetEntry{
				{Expr: amname, ResNo: 1, ResName: "amname", SortGroupRef: 1},
				{Expr: &SubLink{Kind: SubLinkExpr, Subselect: &Query{TargetList: []*TargetEntry{{Expr: outer, ResNo: 1}}}}, ResNo: 2},
			},
			GroupClause: []*SortGroupClause{{TLESortGroupRef: 1}},
		}
	}
	p := testAnalyzer(t).state(context.Background(), "SELECT amname, (SELECT amname) FROM pg_am GROUP BY amname", &Scope{}, ExprKindSelectTarget)
	q := build(2)
	if err := p.parseCheckAggregates(q); err != nil {
		t.Fatal(err)
	}
	v := q.TargetList[1].Expr.(*SubLink).Subselect.TargetList[0].Expr.(*Var)
	if v.RT != 2 || v.Att != 1 || v.LevelsUp != 1 || v.Type != pgoid.NAMEOID || v.Coll != 950 || v.Loc != -1 {
		t.Errorf("grouped Var of the sub-SELECT: got %+v", *v)
	}
	if g := q.TargetList[0].Expr.(*Var); g.RT != 2 || g.Att != 1 || g.LevelsUp != 0 {
		t.Errorf("grouped Var: got %+v", *g)
	}
	if len(q.RTable) != 2 || q.RTable[1].Kind != RTEGroup || !q.HasGroupRTE {
		t.Errorf("range table: %+v", q.RTable)
	}

	q = build(4)
	err := p.parseCheckAggregates(q)
	pe, _ := err.(*pgerr.Error)
	if pe == nil || pe.Code != pgerr.GroupingError || pe.Message != `subquery uses ungrouped column "pg_am.amtype" from outer query` || pe.Position != 31 {
		t.Errorf("ungrouped Var of the sub-SELECT: got %#v", err)
	}
}

// TestQueryTreeRTELists: query_tree_walker and query_tree_mutator reach the join alias variables, the
// VALUES rows and the *GROUP* expressions of the range table; the mutator skips the first when it is
// told to, as flatten_join_alias_vars does.
func TestQueryTreeRTELists(t *testing.T) {
	v := func(att int16) *Var { return &Var{RT: 1, Att: att, LevelsUp: 1, Type: pgoid.INT4OID, TypMod: -1} }
	q := &Query{RTable: []*RangeTblEntry{
		{Kind: RTEJoin, JoinAliasVars: []Expr{v(1), nil}},
		{Kind: RTEValues, ValuesLists: [][]Expr{{v(2)}, {v(3)}}},
		{Kind: RTEGroup, GroupExprs: []Expr{v(4)}},
	}}
	var seen []int16
	walkQueryLevels(q, 1, func(n Expr, sub int) bool {
		if x, ok := n.(*Var); ok {
			seen = append(seen, x.Att)
		}
		return true
	})
	if !slices.Equal(seen, []int16{1, 2, 3, 4}) {
		t.Errorf("walked Vars %v, want [1 2 3 4]", seen)
	}
	bump := func(e Expr) Expr {
		if x, ok := e.(*Var); ok {
			c := *x
			c.Att += 10
			return &c
		}
		return e
	}
	atts := func(q *Query) (out []int16) {
		var all []Expr
		all = append(all, q.RTable[0].JoinAliasVars...)
		all = append(all, q.RTable[1].ValuesLists[0]...)
		all = append(all, q.RTable[1].ValuesLists[1]...)
		all = append(all, q.RTable[2].GroupExprs...)
		for _, e := range all {
			if x, ok := e.(*Var); ok {
				out = append(out, x.Att)
			}
		}
		return out
	}
	if got := atts(mapQuery(q, bump, nil, false)); !slices.Equal(got, []int16{11, 12, 13, 14}) {
		t.Errorf("mapped Vars %v, want [11 12 13 14]", got)
	}
	if got := atts(mapQuery(q, bump, nil, true)); !slices.Equal(got, []int16{1, 12, 13, 14}) {
		t.Errorf("mapped Vars without join aliases %v, want [1 12 13 14]", got)
	}
	if got := atts(q); !slices.Equal(got, []int16{1, 2, 3, 4}) {
		t.Errorf("the query changed: %v", got)
	}
}

// TestGroupPrimaryKey: a column of a user table depends functionally on the grouped columns only
// through a non-deferrable primary key, which is not supported in pqlite yet (0A000); else it is ungrouped (42803).
// The tables are emp(id, dept) with the primary key id, and empd(id, dept) with a deferrable one.
func TestGroupPrimaryKey(t *testing.T) {
	a := testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		ctx := context.Background()
		for i, tbl := range []struct {
			name     string
			deferred bool
		}{{"emp", false}, {"empd", true}} {
			rel := uint32(16600 + 10*i)
			if err := tx.InsertClass(ctx, &catalog.Class{OID: rel, Name: tbl.name, Namespace: 2200, Type: rel + 1, Owner: 10, AM: 2, Kind: 'r', Persistence: 'p', NAtts: 2}); err != nil {
				t.Fatal(err)
			}
			for n, col := range []string{"id", "dept"} {
				at := &catalog.Attribute{RelID: rel, Name: col, TypeID: pgoid.INT4OID, Len: 4, Num: int16(n + 1), TypMod: -1, IsLocal: true}
				if err := tx.InsertAttribute(ctx, at); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.InsertConstraint(ctx, &catalog.Constraint{OID: rel + 2, Name: tbl.name + "_pkey", Namespace: 2200, Type: 'p', Deferrable: tbl.deferred, RelID: rel, Key: []int16{1}}); err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, tc := range []struct {
		sql, code, msg string
		at             string
	}{
		{"SELECT id FROM emp GROUP BY dept", pgerr.GroupingError, `column "emp.id" must appear in the GROUP BY clause or be used in an aggregate function`, "id"},
		{"SELECT dept FROM emp GROUP BY id", pgerr.FeatureNotSupported, "functional dependency in GROUP BY is not supported in pqlite yet", "dept"},
		{"SELECT dept FROM empd GROUP BY id", pgerr.GroupingError, `column "empd.dept" must appear in the GROUP BY clause or be used in an aggregate function`, "dept"},
	} {
		stmts, err := parser.Parse(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		_, err = a.Statement(context.Background(), tc.sql, stmts[0].Node)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg {
			t.Errorf("%s: got %v, want %s %q", tc.sql, err, tc.code, tc.msg)
			continue
		}
		if want := strings.Index(tc.sql, tc.at) + 1; pe.Position != want {
			t.Errorf("%s: position %d, want %d", tc.sql, pe.Position, want)
		}
	}
}
