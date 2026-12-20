package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestExprFuncs(t *testing.T) {
	v := &Var{RT: 1, Att: 1, Type: pgoid.VARCHAROID, TypMod: 14, Coll: 100, Loc: 7}
	c := &Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(3), Loc: 20}
	op := &OpExpr{ResultType: pgoid.BOOLOID, Vol: 'i', Loc: 12, Args: []Expr{v, c}}
	fn := &FuncExpr{FuncID: 669, ResultType: pgoid.VARCHAROID, Format: CoerceImplicitCast, Coll: 100, Vol: 'i', Loc: -1,
		Args: []Expr{v, &Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(14), Loc: -1}, &Const{Type: pgoid.BOOLOID, TypMod: -1, Val: int64(1), Loc: -1}}}
	cases := []struct {
		name         string
		e            Expr
		typ          uint32
		typmod       int32
		coll         uint32
		loc          int
		vol          byte
		lengthCoerce bool
	}{
		{"var", v, pgoid.VARCHAROID, 14, 100, 7, 'i', false},
		{"const", c, pgoid.INT4OID, -1, 0, 20, 'i', false},
		{"op", op, pgoid.BOOLOID, -1, 0, 7, 'i', false},
		{"length coercion", fn, pgoid.VARCHAROID, 14, 100, 7, 'i', true},
		{"relabel", &RelabelType{Arg: v, ResultType: pgoid.TEXTOID, ResultTypMod: -1, Coll: 100, Loc: -1}, pgoid.TEXTOID, -1, 100, 7, 'i', false},
		{"collate", &CollateExpr{Arg: v, CollOID: 950, Loc: 30}, pgoid.VARCHAROID, 14, 950, 7, 'i', false},
		{"bool", &BoolExpr{Op: AndExpr, Args: []Expr{op, &BooleanTest{Arg: c, Test: IsTrue, Loc: 1}}, Loc: -1}, pgoid.BOOLOID, -1, 0, 7, 'i', false},
		{"coalesce agree", &CoalesceExpr{Type: pgoid.VARCHAROID, Args: []Expr{v, v}, Loc: 0}, pgoid.VARCHAROID, 14, 0, 0, 'i', false},
		{"coalesce differ", &CoalesceExpr{Type: pgoid.VARCHAROID, Args: []Expr{v, &Var{Type: pgoid.VARCHAROID, TypMod: 9, Loc: 1}}, Loc: 0}, pgoid.VARCHAROID, -1, 0, 0, 'i', false},
		{"nullif", &NullIfExpr{OpExpr{ResultType: pgoid.VARCHAROID, Args: []Expr{v, c}, Loc: -1}}, pgoid.VARCHAROID, 14, 0, 7, 'i', false},
		{"case", &CaseExpr{Type: pgoid.VARCHAROID, Whens: []*CaseWhen{{Cond: c, Result: v, Loc: 5}}, Default: v, Loc: 3}, pgoid.VARCHAROID, 14, 0, 3, 'i', false},
		{"array", &ArrayExpr{ArrayType: pgoid.INT4ARRAYOID, ElemType: pgoid.INT4OID, Elems: []Expr{c, c}, Loc: 2}, pgoid.INT4ARRAYOID, -1, 0, 2, 'i', false},
		{"minmax", &MinMaxExpr{Type: pgoid.VARCHAROID, Coll: 100, Args: []Expr{v}, Loc: 4}, pgoid.VARCHAROID, 14, 100, 4, 'i', false},
		{"svf name", &SQLValueFunction{Op: SVFCurrentUser, Type: pgoid.NAMEOID, TypMod: -1, Loc: 9}, pgoid.NAMEOID, -1, pgoid.C_COLLATION_OID, 9, 's', false},
		{"svf date", &SQLValueFunction{Op: SVFCurrentDate, Type: pgoid.DATEOID, TypMod: -1, Loc: 9}, pgoid.DATEOID, -1, 0, 9, 's', false},
		{"param", &Param{ID: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: 100, Loc: 1}, pgoid.TEXTOID, -1, 100, 1, 's', false},
		{"volatile fn", &FuncExpr{FuncID: 1574, ResultType: pgoid.INT8OID, Vol: 'v', Loc: -1, Args: []Expr{c}}, pgoid.INT8OID, -1, 0, 20, 'v', false},
		{"viaio", &CoerceViaIO{Arg: c, ResultType: pgoid.TEXTOID, Coll: 100, Vol: 's', Loc: -1}, pgoid.TEXTOID, -1, 100, 20, 's', false},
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
		if got := Volatility(tc.e); got != tc.vol {
			t.Errorf("%s: Volatility = %c, want %c", tc.name, got, tc.vol)
		}
		if _, ok := exprIsLengthCoercion(tc.e); ok != tc.lengthCoerce {
			t.Errorf("%s: exprIsLengthCoercion = %v, want %v", tc.name, ok, tc.lengthCoerce)
		}
	}
	if ExprType(nil) != 0 || ExprTypMod(nil) != -1 || ExprCollation(nil) != 0 || ExprLocation(nil) != -1 || Volatility(nil) != 'i' {
		t.Error("nil expression: want type 0, typmod -1, collation 0, location -1, immutable")
	}
	// A volatile function below an immutable one makes the whole tree volatile; walk visits
	// every node once, parents first, and skips the children when fn says so.
	deep := &BoolExpr{Op: OrExpr, Loc: -1, Args: []Expr{op, &BooleanTest{Arg: &FuncExpr{Vol: 'v', Loc: -1}, Loc: -1}}}
	if got := Volatility(deep); got != 'v' {
		t.Errorf("Volatility(deep) = %c, want v", got)
	}
	var n int
	Walk(deep, func(Expr) bool { n++; return true })
	if n != 6 {
		t.Errorf("walk visited %d nodes, want 6", n)
	}
	n = 0
	Walk(deep, func(e Expr) bool { n++; _, isOp := e.(*OpExpr); return !isOp })
	if n != 4 {
		t.Errorf("walk with skip visited %d nodes, want 4", n)
	}
}
