package analyze

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestExprEqual: equal() of equalfuncs.c. Locations, varnosyn/varattnosyn, coercion forms and a
// zero opfuncid do not count; varnullingrels and everything else does.
func TestExprEqual(t *testing.T) {
	v := func(rt int, att int16) *Var { return &Var{RT: rt, Att: att, Type: pgoid.INT4OID, TypMod: -1, Loc: -1} }
	k := func(n int64) *Const { return &Const{Type: pgoid.INT4OID, TypMod: -1, Val: n, Loc: -1} }
	op := func(funcid uint32, args ...Expr) *OpExpr {
		return &OpExpr{OpNo: 551, OpFuncID: funcid, ResultType: pgoid.INT4OID, Args: args, Vol: 'i', Loc: -1}
	}
	fn := func(format CoercionForm, args ...Expr) *FuncExpr {
		return &FuncExpr{FuncID: 481, ResultType: pgoid.INT8OID, Format: format, Args: args, Vol: 'i', Loc: -1}
	}
	sub := func(n int64) *Query {
		return &Query{CommandType: 1, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{{Expr: k(n), ResNo: 1, ResName: "?column?"}}}
	}
	agg := func(star bool, args ...*TargetEntry) *Aggref {
		return &Aggref{FnOID: 2803, Type: pgoid.INT8OID, Star: star, Kind: 'n', Args: args, Loc: -1}
	}
	cases := []struct {
		name string
		a, b Expr
		want bool
	}{
		{"nil and nil", nil, nil, true},
		{"nil and a node", nil, k(1), false},
		{"node and nil", k(1), nil, false},
		{"same var", v(1, 2), v(1, 2), true},
		{"var location", &Var{RT: 1, Att: 2, Loc: 3}, &Var{RT: 1, Att: 2, Loc: 40}, true},
		{"var varno", v(1, 2), v(2, 2), false},
		{"var varattno", v(1, 2), v(1, 3), false},
		{"var levelsup", &Var{RT: 1, Att: 2, LevelsUp: 1}, &Var{RT: 1, Att: 2}, false},
		{"var type", &Var{RT: 1, Att: 2, Type: 23}, &Var{RT: 1, Att: 2, Type: 20}, false},
		{"var syn ignored", &Var{RT: 3, Att: 2, RTSyn: 1, AttSyn: 5}, &Var{RT: 3, Att: 2, RTSyn: 2, AttSyn: 2}, true},
		{"var syn set and unset", &Var{RT: 3, Att: 2, RTSyn: 1, AttSyn: 5}, &Var{RT: 3, Att: 2}, true},
		{"var nullingrels differ", &Var{RT: 1, Att: 2, NullingRels: []int{3}}, &Var{RT: 1, Att: 2}, false},
		{"var nullingrels equal", &Var{RT: 1, Att: 2, NullingRels: []int{3, 4}}, &Var{RT: 1, Att: 2, NullingRels: []int{3, 4}}, true},
		{"var nullingrels nil and empty", &Var{RT: 1, Att: 2, NullingRels: []int{}}, &Var{RT: 1, Att: 2}, true},
		{"var and const", v(1, 1), k(1), false},
		{"const", k(1), k(1), true},
		{"const value", k(1), k(2), false},
		{"const location", &Const{Type: 23, TypMod: -1, Val: int64(1), Loc: 1}, &Const{Type: 23, TypMod: -1, Val: int64(1), Loc: 9}, true},
		{"const type", &Const{Type: 23, Val: int64(1)}, &Const{Type: 20, Val: int64(1)}, false},
		{"const null", &Const{Type: 23, IsNull: true}, &Const{Type: 23, IsNull: true}, true},
		{"const null and value", &Const{Type: 23, IsNull: true}, &Const{Type: 23, Val: int64(0)}, false},
		{"const text", &Const{Type: 25, Val: "a"}, &Const{Type: 25, Val: "a"}, true},
		{"const text differ", &Const{Type: 25, Val: "a"}, &Const{Type: 25, Val: "b"}, false},
		{"const bytes", &Const{Type: 17, Val: []byte{1, 2}}, &Const{Type: 17, Val: []byte{1, 2}}, true},
		{"const bytes differ", &Const{Type: 17, Val: []byte{1, 2}}, &Const{Type: 17, Val: []byte{1, 3}}, false},
		{"const NaN", &Const{Type: 701, Val: math.NaN()}, &Const{Type: 701, Val: math.NaN()}, true},
		{"const 0 and -0", &Const{Type: 701, Val: 0.0}, &Const{Type: 701, Val: math.Copysign(0, -1)}, false},
		{"op", op(177, v(1, 1), k(1)), op(177, v(1, 1), k(1)), true},
		{"op args", op(177, v(1, 1), k(1)), op(177, v(1, 1), k(2)), false},
		{"op arg count", op(177, v(1, 1)), op(177, v(1, 1), k(1)), false},
		{"op opfuncid zero", op(0, v(1, 1), k(1)), op(177, v(1, 1), k(1)), true},
		{"op opfuncid differ", op(178, v(1, 1), k(1)), op(177, v(1, 1), k(1)), false},
		{"op opno", &OpExpr{OpNo: 551}, &OpExpr{OpNo: 552}, false},
		{"op and distinct", &OpExpr{OpNo: 96}, &DistinctExpr{OpExpr{OpNo: 96}}, false},
		{"distinct opfuncid zero", &DistinctExpr{OpExpr{OpNo: 96, OpFuncID: 65}}, &DistinctExpr{OpExpr{OpNo: 96}}, true},
		{"saop opfuncid zero", &ScalarArrayOpExpr{OpNo: 96, UseOr: true}, &ScalarArrayOpExpr{OpNo: 96, OpFuncID: 65, UseOr: true}, true},
		{"saop useor", &ScalarArrayOpExpr{OpNo: 96, UseOr: true}, &ScalarArrayOpExpr{OpNo: 96}, false},
		{"func format ignored", fn(CoerceExplicitCast, k(1)), fn(CoerceImplicitCast, k(1)), true},
		{"func location", &FuncExpr{FuncID: 1, Loc: 1}, &FuncExpr{FuncID: 1, Loc: 8}, true},
		{"func args", fn(CoerceImplicitCast, k(1)), fn(CoerceImplicitCast, k(2)), false},
		{"func variadic", &FuncExpr{FuncID: 1, Variadic: true}, &FuncExpr{FuncID: 1}, false},
		{"relabel format ignored", &RelabelType{Arg: k(1), ResultType: 25, Format: CoerceImplicitCast}, &RelabelType{Arg: k(1), ResultType: 25, Format: CoerceExplicitCast}, true},
		{"relabel type", &RelabelType{Arg: k(1), ResultType: 25}, &RelabelType{Arg: k(1), ResultType: 1043}, false},
		{"param", &Param{ID: 1, Type: 25}, &Param{ID: 1, Type: 25, Loc: 4}, true},
		{"param kind", &Param{ID: 1, Type: 25, Kind: 2}, &Param{ID: 1, Type: 25}, false},
		{"bool order", &BoolExpr{Op: AndExpr, Args: []Expr{k(1), k(2)}}, &BoolExpr{Op: AndExpr, Args: []Expr{k(2), k(1)}}, false},
		{"bool op", &BoolExpr{Op: AndExpr, Args: []Expr{k(1)}}, &BoolExpr{Op: OrExpr, Args: []Expr{k(1)}}, false},
		{"case",
			&CaseExpr{Type: 23, Whens: []*CaseWhen{{Cond: k(1), Result: k(2), Loc: 3}}, Default: k(5), Loc: 0},
			&CaseExpr{Type: 23, Whens: []*CaseWhen{{Cond: k(1), Result: k(2), Loc: 30}}, Default: k(5), Loc: 9}, true},
		{"case default",
			&CaseExpr{Type: 23, Whens: []*CaseWhen{{Cond: k(1), Result: k(2)}}, Default: k(5)},
			&CaseExpr{Type: 23, Whens: []*CaseWhen{{Cond: k(1), Result: k(2)}}}, false},
		{"case test", &CaseTestExpr{Type: 23, TypMod: -1}, &CaseTestExpr{Type: 23, TypMod: -1}, true},
		{"coalesce", &CoalesceExpr{Type: 23, Args: []Expr{k(1), k(2)}}, &CoalesceExpr{Type: 23, Args: []Expr{k(1), k(2)}}, true},
		{"minmax op", &MinMaxExpr{Type: 23, Op: IsGreatest, Args: []Expr{k(1)}}, &MinMaxExpr{Type: 23, Op: IsLeast, Args: []Expr{k(1)}}, false},
		{"nulltest", &NullTest{Arg: k(1), Test: IsNull}, &NullTest{Arg: k(1), Test: IsNotNull}, false},
		{"svf", &SQLValueFunction{Op: SVFCurrentUser, Type: 19, TypMod: -1, Loc: 1}, &SQLValueFunction{Op: SVFCurrentUser, Type: 19, TypMod: -1, Loc: 7}, true},
		{"collate", &CollateExpr{Arg: k(1), CollOID: 950}, &CollateExpr{Arg: k(1), CollOID: 951}, false},
		{"array", &ArrayExpr{ArrayType: 1007, ElemType: 23, Elems: []Expr{k(1)}}, &ArrayExpr{ArrayType: 1007, ElemType: 23, Elems: []Expr{k(1)}}, true},
		{"aggref", agg(true), agg(true), true},
		{"aggref star", agg(true), agg(false), false},
		{"aggref args",
			agg(false, &TargetEntry{Expr: v(1, 1), ResNo: 1}),
			agg(false, &TargetEntry{Expr: v(1, 2), ResNo: 1}), false},
		{"aggref location", &Aggref{FnOID: 2803, Loc: 1}, &Aggref{FnOID: 2803, Loc: 20}, true},
		{"aggref filter", &Aggref{FnOID: 2803, Filter: k(1)}, &Aggref{FnOID: 2803}, false},
		{"aggref order",
			&Aggref{FnOID: 2803, Order: []*SortGroupClause{{TLESortGroupRef: 1, EqOp: 96, SortOp: 97}}},
			&Aggref{FnOID: 2803, Order: []*SortGroupClause{{TLESortGroupRef: 1, EqOp: 96, SortOp: 521}}}, false},
		{"sublink", &SubLink{Kind: SubLinkExpr, Subselect: sub(1), Loc: 1}, &SubLink{Kind: SubLinkExpr, Subselect: sub(1), Loc: 5}, true},
		{"sublink kind", &SubLink{Kind: SubLinkExpr, Subselect: sub(1)}, &SubLink{Kind: SubLinkExists, Subselect: sub(1)}, false},
		{"sublink subselect", &SubLink{Kind: SubLinkExpr, Subselect: sub(1)}, &SubLink{Kind: SubLinkExpr, Subselect: sub(2)}, false},
		{"sublink testexpr",
			&SubLink{Kind: SubLinkAny, TestExpr: v(1, 1), OperName: []string{"="}, Subselect: sub(1)},
			&SubLink{Kind: SubLinkAny, TestExpr: v(1, 2), OperName: []string{"="}, Subselect: sub(1)}, false},
		{"sublink opername",
			&SubLink{Kind: SubLinkAny, OperName: []string{"="}, Subselect: sub(1)},
			&SubLink{Kind: SubLinkAny, OperName: []string{"<"}, Subselect: sub(1)}, false},
	}
	for _, tc := range cases {
		if got := exprEqual(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: exprEqual = %t, want %t", tc.name, got, tc.want)
		}
		if got := exprEqual(tc.b, tc.a); got != tc.want {
			t.Errorf("%s (swapped): exprEqual = %t, want %t", tc.name, got, tc.want)
		}
	}
}
