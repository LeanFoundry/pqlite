package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestOpAnyAll: "x op ANY (array)" and "x op ALL (array)" are a ScalarArrayOpExpr whose array is
// the right operand coerced to the array type of the operator's right argument (transformAExprOpAny
// and transformAExprOpAll, parse_expr.c:1003, 1017, then make_scalar_array_op).
func TestOpAnyAll(t *testing.T) {
	a := testAnalyzer(t)
	for _, c := range []struct {
		sql   string
		useOr bool
		op    uint32 // OpFuncID
		array string // the text of the array Const
	}{
		{"SELECT 1 = ANY ('{1,2}')", true, pgoid.F_INT4EQ, "{1,2}"},
		{"SELECT 1 = ALL ('{1,2}')", false, pgoid.F_INT4EQ, "{1,2}"},
		{"SELECT 3 < ANY ('{1,NULL,5}')", true, pgoid.F_INT4LT, "{1,NULL,5}"},
		{"SELECT 3 >= ALL ('{}')", false, pgoid.F_INT4GE, "{}"},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		sa, ok := e.(*ScalarArrayOpExpr)
		if !ok {
			t.Errorf("%s: got %s", c.sql, dumpString(e, true))
			continue
		}
		if sa.UseOr != c.useOr || sa.OpFuncID != c.op || sa.Loc != 9 || sa.Vol != 'i' || ExprType(sa) != pgoid.BOOLOID {
			t.Errorf("%s: UseOr %v, function %d, loc %d, volatility %c; want %v, %d, 9, i", c.sql, sa.UseOr, sa.OpFuncID, sa.Loc, sa.Vol, c.useOr, c.op)
		}
		arr, ok := sa.Args[1].(*Const)
		if !ok || arr.Type != pgoid.INT4ARRAYOID {
			t.Errorf("%s: the array is %s, want a Const of type integer[]", c.sql, dumpString(sa.Args[1], true))
			continue
		}
		if got := constText(t, a, arr); got != c.array {
			t.Errorf("%s: the array is %s, want %s", c.sql, got, c.array)
		}
	}

	for _, c := range []struct {
		sql, code, msg string
		pos            int // 0: not checked
	}{
		{"SELECT 1 = ANY (1)", pgerr.WrongObjectType, "op ANY/ALL (array) requires array on right side", 10},
		{"SELECT 1 = ALL (1)", pgerr.WrongObjectType, "op ANY/ALL (array) requires array on right side", 10},
		{"SELECT 1 = ANY ('{a}')", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "a"`, 17},
		{"SELECT 1 + ANY ('{1}')", pgerr.WrongObjectType, "op ANY/ALL (array) requires operator to yield boolean", 10},
	} {
		_, err := analyzeSQL(t, a, c.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || pe.Message != c.msg || c.pos != 0 && pe.Position != c.pos {
			t.Errorf("%s: got %#v, want %s %q at %d", c.sql, err, c.code, c.msg, c.pos)
		}
	}
}
