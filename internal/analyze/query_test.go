package analyze

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// qbuild builds the Query values of the recorded samples by hand; the columns of a relation come
// from the catalog.
type qbuild struct {
	t *testing.T
	a *Analyzer
}

func (b qbuild) relid(name string) uint32 {
	b.t.Helper()
	oid, err := b.a.Cat.RelationID(context.Background(), b.a.Path, "", name)
	if err != nil || oid == 0 {
		b.t.Fatalf("relation %s: %d, %v", name, oid, err)
	}
	return oid
}

// colNames is the eref column list of a relation.
func (b qbuild) colNames(rel string) []string {
	b.t.Helper()
	attrs, err := b.a.Cat.Attributes(context.Background(), b.relid(rel))
	if err != nil {
		b.t.Fatal(err)
	}
	var out []string
	for _, at := range attrs {
		out = append(out, at.Name)
	}
	return out
}

// rel is the range table entry of a relation, with an alias if alias is not "".
func (b qbuild) rel(name, alias string) *RangeTblEntry {
	rte := &RangeTblEntry{Kind: RTERelation, Eref: &Alias{Name: name, ColNames: b.colNames(name)}, RelID: b.relid(name), RelKind: 'r', Inh: true, InFromCl: true}
	if alias != "" {
		rte.Alias, rte.Eref.Name = &Alias{Name: alias}, alias
	}
	return rte
}

// vars is a Var for every column of a relation that is range table entry rt.
func (b qbuild) vars(rel string, rt int, nullingRels []int) []Expr {
	b.t.Helper()
	attrs, err := b.a.Cat.Attributes(context.Background(), b.relid(rel))
	if err != nil {
		b.t.Fatal(err)
	}
	var out []Expr
	for _, at := range attrs {
		out = append(out, &Var{RT: rt, Att: at.Num, Type: at.TypeID, TypMod: at.TypMod, Coll: at.Collation, NullingRels: nullingRels, Loc: -1})
	}
	return out
}

func seq(n int) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(i + 1)
	}
	return out
}

func vr(rt int, att int16, typ uint32, coll uint32) *Var {
	return &Var{RT: rt, Att: att, Type: typ, TypMod: -1, Coll: coll, Loc: -1}
}

func int4Const(n int64) *Const { return &Const{Type: pgoid.INT4OID, TypMod: -1, Val: n, Loc: -1} }

func samples(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range []string{"query0", "query1", "query2", "query3", "query4", "dml0", "dml1", "dml2", "dml3", "dml4"} {
		b, err := os.ReadFile(filepath.Join("testdata", "pgnode", f+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		out[f] = string(b)
	}
	return out
}

// TestDumpQuery: the Query values of five statements dump to the shape of the ev_action that
// the reference server stored for them (testdata/pgnode/query0.txt to query4.txt).
func TestDumpQuery(t *testing.T) {
	b := qbuild{t, testAnalyzer(t)}
	const nameColl = 950
	sg := func(ref int, eq, sort uint32) *SortGroupClause {
		return &SortGroupClause{TLESortGroupRef: ref, EqOp: eq, SortOp: sort, Hashable: true}
	}
	idEq := func(l, r Expr) Expr {
		return &OpExpr{OpNo: 607, OpFuncID: 184, ResultType: pgoid.BOOLOID, Args: []Expr{l, r}, Vol: 'i', Loc: -1}
	}
	oneRef := &FromExpr{FromList: []JoinNode{&RangeTblRef{RTIndex: 1}}}

	// SELECT c.relname, t.typname FROM pg_class c LEFT JOIN pg_type t ON c.reltype = t.oid
	classCols, typeCols := b.colNames("pg_class"), b.colNames("pg_type")
	join := &RangeTblEntry{Kind: RTEJoin, Eref: &Alias{Name: "unnamed_join", ColNames: append(append([]string{}, classCols...), typeCols...)},
		JoinType: JoinLeft, JoinAliasVars: append(b.vars("pg_class", 1, nil), b.vars("pg_type", 2, []int{3})...),
		JoinLeftCols: seq(len(classCols)), JoinRightCols: seq(len(typeCols)), InFromCl: true}
	q0 := &Query{CommandType: CmdSelect,
		RTable: []*RangeTblEntry{b.rel("pg_class", "c"), b.rel("pg_type", "t"), join},
		JoinTree: &FromExpr{FromList: []JoinNode{&JoinExpr{JoinType: JoinLeft, Larg: &RangeTblRef{RTIndex: 1}, Rarg: &RangeTblRef{RTIndex: 2},
			Quals: idEq(vr(1, 4, pgoid.OIDOID, 0), vr(2, 1, pgoid.OIDOID, 0)), RTIndex: 3}}},
		TargetList: []*TargetEntry{
			{Expr: vr(1, 2, pgoid.NAMEOID, nameColl), ResNo: 1, ResName: "relname", ResOrigTbl: 1259, ResOrigCol: 2},
			{Expr: &Var{RT: 2, Att: 2, Type: pgoid.NAMEOID, TypMod: -1, Coll: nameColl, NullingRels: []int{3}, Loc: -1}, ResNo: 2, ResName: "typname", ResOrigTbl: 1247, ResOrigCol: 2},
		}}

	// SELECT relkind, count(*) FROM pg_class GROUP BY relkind HAVING count(*) > 1 ORDER BY 1
	count := func() *Aggref { return &Aggref{FnOID: 2803, Type: pgoid.INT8OID, Star: true, Kind: 'n', Loc: -1} }
	q1 := &Query{CommandType: CmdSelect, HasAggs: true, HasGroupRTE: true,
		RTable: []*RangeTblEntry{
			func() *RangeTblEntry { r := b.rel("pg_class", ""); return r }(),
			{Kind: RTEGroup, Eref: &Alias{Name: "*GROUP*", ColNames: []string{"relkind"}}, GroupExprs: []Expr{vr(1, 18, pgoid.CHAROID, 0)}},
		},
		JoinTree: oneRef,
		TargetList: []*TargetEntry{
			{Expr: vr(2, 1, pgoid.CHAROID, 0), ResNo: 1, ResName: "relkind", SortGroupRef: 1, ResOrigTbl: 1259, ResOrigCol: 18},
			{Expr: count(), ResNo: 2, ResName: "count"},
		},
		GroupClause: []*SortGroupClause{sg(1, 92, 631)},
		HavingQual:  &OpExpr{OpNo: 419, OpFuncID: 477, ResultType: pgoid.BOOLOID, Args: []Expr{count(), int4Const(1)}, Vol: 'i', Loc: -1},
		SortClause:  []*SortGroupClause{sg(1, 92, 631)}}

	// SELECT relname FROM pg_class UNION SELECT typname FROM pg_type ORDER BY 1 LIMIT 3
	leaf := func(n int, rel string, resOrig uint32) *RangeTblEntry {
		name := "*SELECT* " + string(rune('0'+n))
		return &RangeTblEntry{Kind: RTESubquery, Alias: &Alias{Name: name}, Eref: &Alias{Name: name, ColNames: []string{map[string]string{"pg_class": "relname", "pg_type": "typname"}[rel]}},
			Subquery: &Query{CommandType: CmdSelect, RTable: []*RangeTblEntry{b.rel(rel, "")}, JoinTree: oneRef,
				TargetList: []*TargetEntry{{Expr: vr(1, 2, pgoid.NAMEOID, nameColl), ResNo: 1, ResName: map[string]string{"pg_class": "relname", "pg_type": "typname"}[rel], ResOrigTbl: resOrig, ResOrigCol: 2}}}}
	}
	q2 := &Query{CommandType: CmdSelect,
		RTable:     []*RangeTblEntry{leaf(1, "pg_class", 1259), leaf(2, "pg_type", 1247)},
		JoinTree:   &FromExpr{},
		TargetList: []*TargetEntry{{Expr: vr(1, 1, pgoid.NAMEOID, nameColl), ResNo: 1, ResName: "relname", SortGroupRef: 1}},
		SortClause: []*SortGroupClause{sg(1, 93, 660)},
		LimitCount: &FuncExpr{FuncID: 481, ResultType: pgoid.INT8OID, Format: CoerceImplicitCast, Args: []Expr{int4Const(3)}, Vol: 'i', Loc: -1},
		SetOperations: &SetOperationStmt{Op: 1, Larg: &RangeTblRef{RTIndex: 1}, Rarg: &RangeTblRef{RTIndex: 2},
			ColTypes: []uint32{pgoid.NAMEOID}, ColTypMods: []int32{-1}, ColCollations: []uint32{nameColl}, GroupClauses: []*SortGroupClause{sg(0, 93, 660)}}}

	// SELECT relname FROM pg_class c WHERE EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid)
	//   AND relnamespace IN (SELECT oid FROM pg_namespace)
	exists := &Query{CommandType: CmdSelect, RTable: []*RangeTblEntry{b.rel("pg_attribute", "a")},
		JoinTree: &FromExpr{FromList: []JoinNode{&RangeTblRef{RTIndex: 1}},
			Quals: idEq(vr(1, 1, pgoid.OIDOID, 0), &Var{RT: 1, Att: 1, Type: pgoid.OIDOID, TypMod: -1, LevelsUp: 1, Loc: -1})},
		TargetList: []*TargetEntry{{Expr: int4Const(1), ResNo: 1, ResName: "?column?"}}}
	in := &Query{CommandType: CmdSelect, RTable: []*RangeTblEntry{b.rel("pg_namespace", "")}, JoinTree: oneRef,
		TargetList: []*TargetEntry{{Expr: vr(1, 1, pgoid.OIDOID, 0), ResNo: 1, ResName: "oid", ResOrigTbl: 2615, ResOrigCol: 1}}}
	q3 := &Query{CommandType: CmdSelect, HasSubLinks: true, RTable: []*RangeTblEntry{b.rel("pg_class", "c")},
		JoinTree: &FromExpr{FromList: []JoinNode{&RangeTblRef{RTIndex: 1}}, Quals: &BoolExpr{Op: AndExpr, Loc: -1, Args: []Expr{
			&SubLink{Kind: SubLinkExists, Subselect: exists, Loc: -1},
			&SubLink{Kind: SubLinkAny, OperName: []string{"="}, Subselect: in, Loc: -1,
				TestExpr: idEq(vr(1, 3, pgoid.OIDOID, 0), &Param{Kind: 2, ID: 1, Type: pgoid.OIDOID, TypMod: -1, Loc: -1})},
		}}},
		TargetList: []*TargetEntry{{Expr: vr(1, 2, pgoid.NAMEOID, nameColl), ResNo: 1, ResName: "relname", ResOrigTbl: 1259, ResOrigCol: 2}}}

	// SELECT * FROM (SELECT 1 AS a)
	q4 := &Query{CommandType: CmdSelect,
		RTable: []*RangeTblEntry{{Kind: RTESubquery, Eref: &Alias{Name: "unnamed_subquery", ColNames: []string{"a"}}, InFromCl: true,
			Subquery: &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{{Expr: int4Const(1), ResNo: 1, ResName: "a"}}}}},
		JoinTree:   oneRef,
		TargetList: []*TargetEntry{{Expr: vr(1, 1, pgoid.INT4OID, 0), ResNo: 1, ResName: "a"}}}

	s := samples(t)
	for i, q := range []*Query{q0, q1, q2, q3, q4} {
		file := "query" + string(rune('0'+i))
		want, err := evActionQueryShape(s[file], false)
		if err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		if err := DumpQuery(&got, q, false); err != nil {
			t.Fatal(err)
		}
		if got.String() != want {
			t.Errorf("%s: the dump differs from the stored tree\n got:\n%s\nwant:\n%s", file, got.String(), want)
		}
		var full strings.Builder
		if err := DumpQuery(&full, q, true); err != nil || !strings.HasPrefix(full.String(), strings.SplitN(want, "\n", 2)[0]) {
			t.Errorf("%s: full dump %v:\n%s", file, err, full.String())
		}
	}
}

// TestDumpQueryDML: the Query values of an INSERT and an UPDATE dump to the shape that the reference
// server stored for the same statement in a function body (testdata/pgnode/dml0.txt, dml1.txt).
func TestDumpQueryDML(t *testing.T) {
	b := qbuild{t, testAnalyzer(t)}
	const cColl, textColl = 950, 100
	oidConst := func(n int64) Expr {
		return &RelabelType{Arg: int4Const(n), ResultType: pgoid.OIDOID, ResultTypMod: -1, Format: CoerceImplicitCast, Loc: -1}
	}

	// INSERT INTO pg_namespace (oid, nspname, nspowner) VALUES (1, 'x', 10) RETURNING oid, nspname
	ns := b.rel("pg_namespace", "")
	ns.Inh, ns.InFromCl = false, false
	q0 := &Query{CommandType: CmdInsert, ResultRelation: 1, ReturningOldAlias: "old", ReturningNewAlias: "new",
		RTable: []*RangeTblEntry{ns}, JoinTree: &FromExpr{},
		TargetList: []*TargetEntry{
			{Expr: oidConst(1), ResNo: 1, ResName: "oid"},
			{Expr: &Const{Type: pgoid.NAMEOID, TypMod: -1, Coll: cColl, Val: "x", Loc: -1}, ResNo: 2, ResName: "nspname"},
			{Expr: oidConst(10), ResNo: 3, ResName: "nspowner"},
		},
		ReturningList: []*TargetEntry{
			{Expr: vr(1, 1, pgoid.OIDOID, 0), ResNo: 1, ResName: "oid", ResOrigTbl: 2615, ResOrigCol: 1},
			{Expr: vr(1, 2, pgoid.NAMEOID, cColl), ResNo: 2, ResName: "nspname", ResOrigTbl: 2615, ResOrigCol: 2},
		}}

	// UPDATE pg_description d SET description = 'a', objsubid = DEFAULT FROM pg_am a WHERE d.objoid = a.oid
	//   RETURNING old.description, new.*
	d, a := b.rel("pg_description", "d"), b.rel("pg_am", "a")
	d.InFromCl = false
	returning := func(typ byte, att int16, ty, coll uint32) Expr {
		return &Var{RT: 1, Att: att, Type: ty, TypMod: -1, Coll: coll, ReturningType: typ, Loc: -1}
	}
	q1 := &Query{CommandType: CmdUpdate, ResultRelation: 1, ReturningOldAlias: "old", ReturningNewAlias: "new",
		RTable: []*RangeTblEntry{d, a},
		JoinTree: &FromExpr{FromList: []JoinNode{&RangeTblRef{RTIndex: 1}, &RangeTblRef{RTIndex: 2}},
			Quals: &OpExpr{OpNo: 607, OpFuncID: 184, ResultType: pgoid.BOOLOID, Vol: 'i', Loc: -1,
				Args: []Expr{vr(1, 1, pgoid.OIDOID, 0), vr(2, 1, pgoid.OIDOID, 0)}}},
		TargetList: []*TargetEntry{
			{Expr: &Const{Type: pgoid.TEXTOID, TypMod: -1, Coll: textColl, Val: "a", Loc: -1}, ResNo: 4, ResName: "description"},
			{Expr: &SetToDefault{Type: pgoid.INT4OID, TypMod: -1, Loc: -1}, ResNo: 3, ResName: "objsubid"},
		},
		ReturningList: []*TargetEntry{
			{Expr: returning(1, 4, pgoid.TEXTOID, cColl), ResNo: 1, ResName: "description", ResOrigTbl: 2609, ResOrigCol: 4},
			{Expr: returning(2, 1, pgoid.OIDOID, 0), ResNo: 2, ResName: "objoid", ResOrigTbl: 2609, ResOrigCol: 1},
			{Expr: returning(2, 2, pgoid.OIDOID, 0), ResNo: 3, ResName: "classoid", ResOrigTbl: 2609, ResOrigCol: 2},
			{Expr: returning(2, 3, pgoid.INT4OID, 0), ResNo: 4, ResName: "objsubid", ResOrigTbl: 2609, ResOrigCol: 3},
			{Expr: returning(2, 4, pgoid.TEXTOID, cColl), ResNo: 5, ResName: "description", ResOrigTbl: 2609, ResOrigCol: 4},
		}}

	s := samples(t)
	for i, q := range []*Query{q0, q1} {
		file := "dml" + string(rune('0'+i))
		want, err := sqlBodyQueryShape(s[file])
		if err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		if err := DumpQuery(&got, q, false); err != nil {
			t.Fatal(err)
		}
		if got.String() != want {
			t.Errorf("%s: the dump differs from the stored tree\n got:\n%s\nwant:\n%s", file, got.String(), want)
		}
	}
}

// TestDumpQueryNodes: the lines of the nodes that no sample has, and the full-mode fields.
func TestDumpQueryNodes(t *testing.T) {
	k := int4Const(1)
	cases := []struct {
		name string
		e    Expr
		full bool
		want string
	}{
		{"var nullingrels", &Var{RT: 3, Att: 2, Type: pgoid.INT4OID, TypMod: -1, NullingRels: []int{1, 2}, Loc: 7}, false,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 varnullingrels=[1 2]\n"},
		{"var syn", &Var{RT: 3, Att: 2, RTSyn: 1, AttSyn: 5, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}, true,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 varnosyn=1 varattnosyn=5 | loc=7\n"},
		{"var syn equal", &Var{RT: 3, Att: 2, RTSyn: 3, AttSyn: 2, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}, false,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0\n"},
		{"var attnosyn only", &Var{RT: 3, Att: 2, AttSyn: 4, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}, false,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 varattnosyn=4\n"},
		{"param sublink", &Param{Kind: 2, ID: 1, Type: pgoid.OIDOID, TypMod: -1, Loc: 3}, true,
			"Param paramid=1 paramtype=26 paramtypmod=-1 paramcollid=0 paramkind=2 | loc=3\n"},
		{"aggref", &Aggref{FnOID: 2108, Type: pgoid.INT8OID, ArgTypes: []uint32{pgoid.INT4OID}, Kind: 'n', Loc: 7,
			Args:   []*TargetEntry{{Expr: k, ResNo: 1}},
			Order:  []*SortGroupClause{{TLESortGroupRef: 1, EqOp: 96, SortOp: 97, Hashable: true}},
			Filter: &Const{Type: pgoid.BOOLOID, TypMod: -1, Val: int64(1), Loc: -1}}, true,
			"Aggref aggfnoid=2108 aggtype=20 aggcollid=0 inputcollid=0 aggargtypes=[23] aggstar=false aggvariadic=false aggkind=n agglevelsup=0 | loc=7\n" +
				"  args:\n    TargetEntry resno=1 resname=\"\" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false\n" +
				"      Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n" +
				"  aggorder:\n    SortGroupClause tlesortgroupref=1 eqop=96 sortop=97 reverse_sort=false nulls_first=false hashable=true\n" +
				"  aggfilter:\n    Const consttype=16 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"sublink", &SubLink{Kind: SubLinkExpr, Loc: 4, Subselect: &Query{CommandType: CmdSelect, JoinTree: &FromExpr{},
			TargetList: []*TargetEntry{{Expr: k, ResNo: 1, ResName: "?column?"}}}}, false,
			"SubLink sublinktype=4 opername=[]\n  subselect:\n" +
				"    Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0\n" +
				"      jointree:\n        FromExpr\n      targetlist:\n" +
				"        TargetEntry resno=1 resname=\"?column?\" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false\n" +
				"          Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n"},
	}
	for _, tc := range cases {
		if got := dumpString(tc.e, tc.full); got != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, got, tc.want)
		}
	}

	// The remaining Query nodes: a values list, a USING join with its aliases, a row mark,
	// DISTINCT ON, and the full-mode line of a join RTE.
	q := &Query{CommandType: CmdSelect, HasDistinctOn: true, HasForUpdate: true,
		RTable: []*RangeTblEntry{
			{Kind: RTEValues, Eref: &Alias{Name: "*VALUES*", ColNames: []string{"column1"}}, ColTypes: []uint32{pgoid.INT4OID}, ColTypMods: []int32{-1}, ColCollations: []uint32{0},
				ValuesLists: [][]Expr{{k}, {k}}, Lateral: true, InFromCl: true},
			{Kind: RTEJoin, Alias: &Alias{Name: "j"}, Eref: &Alias{Name: "j", ColNames: []string{"a"}}, JoinUsingAlias: &Alias{Name: "u", ColNames: []string{"a"}},
				JoinType: JoinFull, JoinMergedCols: 1, JoinAliasVars: []Expr{k}, JoinLeftCols: []int16{1}, JoinRightCols: []int16{1}, InFromCl: true},
		},
		JoinTree: &FromExpr{FromList: []JoinNode{&JoinExpr{JoinType: JoinFull, IsNatural: true, Larg: &RangeTblRef{RTIndex: 1}, Rarg: &RangeTblRef{RTIndex: 1},
			UsingClause: []string{"a"}, JoinUsingAlias: &Alias{Name: "u"}, Alias: &Alias{Name: "j"}, RTIndex: 2}}},
		RowMarks: []*RowMarkClause{{RTI: 1, Strength: 4, WaitPolicy: 2, PushedDown: true}}}
	const want = "Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=true hasgrouprte=false hasforupdate=true limitoption=0\n" +
		"  rtable:\n" +
		"    RangeTblEntry eref=\"*VALUES*\" erefcols=[\"column1\"] rtekind=5 coltypes=[23] coltypmods=[-1] colcollations=[0] lateral=true infromcl=true\n" +
		"      values_lists:\n" +
		"        list:\n" +
		"          Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n" +
		"        list:\n" +
		"          Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n" +
		"    RangeTblEntry alias=\"j\" eref=\"j\" erefcols=[\"a\"] rtekind=2 jointype=2 joinmergedcols=1 joinleftcols=[1] joinrightcols=[1] join_using_alias=\"u\" join_using_aliascols=[\"a\"] lateral=false infromcl=true\n" +
		"      joinaliasvars:\n" +
		"        Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n" +
		"  jointree:\n" +
		"    FromExpr\n" +
		"      fromlist:\n" +
		"        JoinExpr jointype=2 isnatural=true usingclause=[\"a\"] rtindex=2 join_using_alias=\"u\" alias=\"j\"\n" +
		"          larg:\n            RangeTblRef rtindex=1\n" +
		"          rarg:\n            RangeTblRef rtindex=1\n" +
		"  rowmarks:\n" +
		"    RowMarkClause rti=1 strength=4 waitpolicy=2 pusheddown=true\n"
	var got strings.Builder
	if err := DumpQuery(&got, q, false); err != nil || got.String() != want {
		t.Errorf("DumpQuery:\n%s\nwant:\n%s", got.String(), want)
	}
}

// TestQueryNodeFuncs: exprType, exprTypmod, exprCollation, exprLocation and the subexpressions
// of an Aggref and a SubLink.
func TestQueryNodeFuncs(t *testing.T) {
	v := &Var{RT: 1, Att: 1, Type: pgoid.VARCHAROID, TypMod: 14, Coll: 100, Loc: 7}
	sub := &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{{Expr: v, ResNo: 1}}}
	agg := &Aggref{FnOID: 2108, Type: pgoid.INT8OID, Coll: 0, Kind: 'n', Loc: 20,
		DirectArgs: []Expr{int4Const(1)}, Args: []*TargetEntry{{Expr: v, ResNo: 1}}, Filter: &BoolExpr{Op: NotExpr, Args: []Expr{v}, Loc: -1}}
	cases := []struct {
		name      string
		e         Expr
		typ       uint32
		typmod    int32
		coll      uint32
		loc       int
		nchildren int
	}{
		{"aggref", agg, pgoid.INT8OID, -1, 0, 20, 3},
		{"exists", &SubLink{Kind: SubLinkExists, Subselect: sub, Loc: 3}, pgoid.BOOLOID, -1, 0, 3, 0},
		{"any", &SubLink{Kind: SubLinkAny, TestExpr: v, Subselect: sub, Loc: 12}, pgoid.BOOLOID, -1, 0, 7, 1},
		{"all", &SubLink{Kind: SubLinkAll, TestExpr: v, Subselect: sub, Loc: 2}, pgoid.BOOLOID, -1, 0, 2, 1},
		{"expr", &SubLink{Kind: SubLinkExpr, Subselect: sub, Loc: 5}, pgoid.VARCHAROID, 14, 100, 5, 0},
	}
	for _, tc := range cases {
		if got := ExprType(tc.e); got != tc.typ {
			t.Errorf("%s: ExprType = %d, want %d", tc.name, got, tc.typ)
		}
		if got := ExprTypMod(tc.e); got != tc.typmod {
			t.Errorf("%s: ExprTypMod = %d, want %d", tc.name, got, tc.typmod)
		}
		if got := ExprCollation(tc.e); got != tc.coll {
			t.Errorf("%s: ExprCollation = %d, want %d", tc.name, got, tc.coll)
		}
		if got := ExprLocation(tc.e); got != tc.loc {
			t.Errorf("%s: ExprLocation = %d, want %d", tc.name, got, tc.loc)
		}
		if got := len(children(tc.e)); got != tc.nchildren {
			t.Errorf("%s: %d children, want %d", tc.name, got, tc.nchildren)
		}
	}
	// The children of an Aggref: the direct arguments, the arguments, then the filter.
	kids := children(agg)
	if _, ok := kids[0].(*Const); !ok || kids[1] != Expr(v) {
		t.Errorf("children of the Aggref: %T %T", kids[0], kids[1])
	}
	if _, ok := kids[2].(*BoolExpr); !ok {
		t.Errorf("the filter is not the last child: %T", kids[2])
	}
}
