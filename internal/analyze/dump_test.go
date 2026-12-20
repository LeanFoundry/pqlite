package analyze

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func dumpString(e Expr, full bool) string {
	var b strings.Builder
	Dump(&b, e, full)
	return b.String()
}

// TestDumpFormat: the tree of "SELECT relpages + 1" dumps to the three lines of the plan's 4.4,
// with the operator offset as the OpExpr location.
func TestDumpFormat(t *testing.T) {
	e := &OpExpr{
		OpNo: 551, OpFuncID: 177, ResultType: pgoid.INT4OID, Vol: 'i', Loc: 16,
		Args: []Expr{
			&Var{RT: 1, Att: 17, Type: pgoid.INT4OID, TypMod: -1, Loc: 7},
			&Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(1), Loc: 18},
		},
	}
	const full = `OpExpr opno=551 opfuncid=177 opresulttype=23 opcollid=0 inputcollid=0 | vol=i loc=16
  Var varno=1 varattno=17 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=7
  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=18
`
	const shape = `OpExpr opno=551 opfuncid=177 opresulttype=23 opcollid=0 inputcollid=0
  Var varno=1 varattno=17 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0
  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false
`
	if got := dumpString(e, true); got != full {
		t.Errorf("full dump:\n%s\nwant:\n%s", got, full)
	}
	if got := dumpString(e, false); got != shape {
		t.Errorf("shape dump:\n%s\nwant:\n%s", got, shape)
	}
}

// TestDumpNodes: one line per node kind, children indented, CASE children labelled.
func TestDumpNodes(t *testing.T) {
	k := func(v any) *Const { return &Const{Type: pgoid.INT4OID, TypMod: -1, Val: v, IsNull: v == nil, Loc: -1} }
	cases := []struct {
		name string
		e    Expr
		want string
	}{
		{"param", &Param{ID: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: 100, Loc: 3},
			"Param paramid=1 paramtype=25 paramtypmod=-1 paramcollid=100 | loc=3\n"},
		{"func", &FuncExpr{FuncID: 1317, ResultType: pgoid.INT4OID, Format: CoerceImplicitCast, Vol: 'i', Loc: 7, Args: []Expr{k(int64(1))}},
			"FuncExpr funcid=1317 funcresulttype=23 funcretset=false funcvariadic=false funcformat=2 funccollid=0 inputcollid=0 | vol=i loc=7\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"distinct", &DistinctExpr{OpExpr{OpNo: 96, OpFuncID: 65, ResultType: pgoid.BOOLOID, Vol: 'i', Loc: 4}},
			"DistinctExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0 | vol=i loc=4\n"},
		{"nullif", &NullIfExpr{OpExpr{OpNo: 96, OpFuncID: 65, ResultType: pgoid.BOOLOID, Vol: 'i', Loc: 4}},
			"NullIfExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0 | vol=i loc=4\n"},
		{"saop", &ScalarArrayOpExpr{OpNo: 96, OpFuncID: 65, UseOr: true, Vol: 'i', Loc: 5},
			"ScalarArrayOpExpr opno=96 opfuncid=65 useor=true inputcollid=0 | vol=i loc=5\n"},
		{"array", &ArrayExpr{ArrayType: pgoid.INT4ARRAYOID, ElemType: pgoid.INT4OID, Multidims: true, Elems: []Expr{k(int64(1))}, Loc: 7},
			"ArrayExpr array_typeid=1007 array_collid=0 element_typeid=23 multidims=true | loc=7\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"bool", &BoolExpr{Op: NotExpr, Args: []Expr{&Param{ID: 1, Type: pgoid.BOOLOID, TypMod: -1, Loc: -1}}, Loc: 7},
			"BoolExpr boolop=not | loc=7\n  Param paramid=1 paramtype=16 paramtypmod=-1 paramcollid=0 | loc=-1\n"},
		{"relabel", &RelabelType{Arg: k(nil), ResultType: pgoid.TEXTOID, ResultTypMod: -1, Format: CoerceExplicitCast, Loc: 2},
			"RelabelType resulttype=25 resulttypmod=-1 resultcollid=0 relabelformat=1 | loc=2\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=true | val=null loc=-1\n"},
		{"viaio", &CoerceViaIO{Arg: k(int64(1)), ResultType: pgoid.TEXTOID, Coll: 100, Format: CoerceImplicitCast, Vol: 's', Loc: 2},
			"CoerceViaIO resulttype=25 resultcollid=100 coerceformat=2 | vol=s loc=2\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"collate", &CollateExpr{Arg: k(int64(1)), CollOID: 950, Loc: 2},
			"CollateExpr colloid=950 | loc=2\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"case", &CaseExpr{Type: pgoid.INT4OID, Arg: &CaseTestExpr{Type: pgoid.INT4OID, TypMod: -1},
			Whens:   []*CaseWhen{{Cond: k(int64(1)), Result: k(int64(2)), Loc: 9}, {Cond: k(int64(3)), Result: k(int64(4)), Loc: 20}},
			Default: k(int64(5)), Loc: 0},
			"CaseExpr casetype=23 casecollid=0 | loc=0\n" +
				"  arg:\n    CaseTestExpr typeid=23 typemod=-1 collation=0\n" +
				"  when:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n" +
				"  then:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=2 loc=-1\n" +
				"  when:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=3 loc=-1\n" +
				"  then:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=4 loc=-1\n" +
				"  else:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=5 loc=-1\n"},
		{"case without arg or else", &CaseExpr{Type: pgoid.INT4OID, Whens: []*CaseWhen{{Cond: k(int64(1)), Result: k(int64(2))}}, Loc: 0},
			"CaseExpr casetype=23 casecollid=0 | loc=0\n" +
				"  when:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n" +
				"  then:\n    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=2 loc=-1\n"},
		{"coalesce", &CoalesceExpr{Type: pgoid.INT4OID, Args: []Expr{k(nil), k(int64(1))}, Loc: 0},
			"CoalesceExpr coalescetype=23 coalescecollid=0 | loc=0\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=true | val=null loc=-1\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"minmax", &MinMaxExpr{Type: pgoid.INT4OID, Op: IsLeast, InputColl: 100, Args: []Expr{k(int64(1))}, Loc: 0},
			"MinMaxExpr minmaxtype=23 minmaxcollid=0 inputcollid=100 op=1 | loc=0\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=-1\n"},
		{"nulltest", &NullTest{Arg: k(nil), Test: IsNotNull, ArgIsRow: false, Loc: 3},
			"NullTest nulltesttype=1 argisrow=false | loc=3\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=true | val=null loc=-1\n"},
		{"booltest", &BooleanTest{Arg: k(nil), Test: IsNotUnknown, Loc: 3},
			"BooleanTest booltesttype=5 | loc=3\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=true | val=null loc=-1\n"},
		{"svf", &SQLValueFunction{Op: SVFCurrentUser, Type: pgoid.NAMEOID, TypMod: -1, Loc: 7},
			"SQLValueFunction op=10 type=19 typmod=-1 | loc=7\n"},
	}
	for _, tc := range cases {
		if got := dumpString(tc.e, true); got != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, got, tc.want)
		}
	}
	// The shape drops everything from " | " on, and keeps the labels.
	got := dumpString(cases[10].e, false)
	if strings.Contains(got, "|") || strings.Contains(got, "loc=") || !strings.Contains(got, "  else:\n") {
		t.Errorf("shape dump of CASE:\n%s", got)
	}
}

// TestDumpVal: the val field prints null, an int64, a float with 'g' and the shortest digits, a
// quoted string and hex bytes.
func TestDumpVal(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{nil, "val=null"},
		{int64(-7), "val=-7"},
		{float64(1.5), "val=1.5"},
		{float64(1e21), "val=1e+21"},
		{"a\"b\n", `val="a\"b\n"`},
		{[]byte{0xde, 0xad}, "val=x'dead'"},
	}
	for _, tc := range cases {
		c := &Const{Type: pgoid.TEXTOID, TypMod: -1, Val: tc.v, IsNull: tc.v == nil, Loc: 1}
		if got := dumpString(c, true); !strings.HasSuffix(got, "| "+tc.want+" loc=1\n") {
			t.Errorf("Val %#v: %q, want suffix %q", tc.v, got, tc.want)
		}
	}
}
