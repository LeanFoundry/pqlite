package rewrite_test

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestRelExprSQL: an expression over one relation is written with the bare column names c<attnum>,
// as a CHECK constraint of the table needs it; a plan step is 0A000.
func TestRelExprSQL(t *testing.T) {
	const oid = 16400
	snap := userRelation(t, oid)
	cl, err := snap.Class(context.Background(), oid)
	if err != nil || cl == nil {
		t.Fatalf("Class: %v, %v", cl, err)
	}
	c3 := &analyze.Var{RT: 1, Att: 3, Type: pgoid.INT4OID, TypMod: -1}
	gt := &analyze.OpExpr{OpNo: 521, OpFuncID: pgoid.F_INT4GT, ResultType: pgoid.BOOLOID, Args: []analyze.Expr{c3, i4(0)}, Vol: 'i'}
	isNull := &analyze.NullTest{Arg: c3, Test: analyze.IsNull}
	callGt := &analyze.FuncExpr{FuncID: pgoid.F_INT4GT, ResultType: pgoid.BOOLOID, Args: []analyze.Expr{c3, i4(5)}, Vol: 'i'}
	tests := []struct {
		name string
		e    analyze.Expr
		want string
	}{
		{"operator", gt, "(c3 > 0)"},
		{"null test", isNull, "(c3 IS NULL)"},
		{"function", callGt, "(c3 > 5)"},
	}
	for _, c := range tests {
		got, err := rewrite.RelExprSQL(context.Background(), snap, cl, c.e)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}

	// tableoid is the OID of the relation; no other system column is supported.
	if got, err := rewrite.RelExprSQL(context.Background(), snap, cl, &analyze.Var{RT: 1, Att: -6, Type: pgoid.OIDOID, TypMod: -1}); err != nil || got != "16400" {
		t.Errorf("tableoid: %q, %v, want 16400", got, err)
	}
	_, err = rewrite.RelExprSQL(context.Background(), snap, cl, &analyze.Var{RT: 1, Att: -1, Type: pgoid.TIDOID, TypMod: -1})
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
		t.Errorf("ctid: error %v, want 0A000", err)
	}

	// A parameter is a plan step.
	p := &analyze.OpExpr{OpNo: 521, OpFuncID: pgoid.F_INT4GT, ResultType: pgoid.BOOLOID, Args: []analyze.Expr{c3, &analyze.Param{ID: 1, Type: pgoid.INT4OID, TypMod: -1}}, Vol: 'i'}
	_, err = rewrite.RelExprSQL(context.Background(), snap, cl, p)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
		t.Errorf("parameter: error %v, want 0A000", err)
	}
	// A Var of another range table entry or level is a bug of the caller.
	_, err = rewrite.RelExprSQL(context.Background(), snap, cl, &analyze.Var{RT: 2, Att: 3, Type: pgoid.INT4OID, TypMod: -1})
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.InternalError {
		t.Errorf("Var of entry 2: error %v, want XX000", err)
	}
}
