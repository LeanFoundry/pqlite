package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// A typed literal is makeStringConstCast($2, @2, ...) in gram.y: the string constant carries the
// location of the string, where an input error points.
func TestTypedLiteralConstLocation(t *testing.T) {
	for _, tt := range []struct {
		sql     string
		wantLoc int
	}{
		{`SELECT date '1/8/1999'`, 12},
		{`SELECT interval '1 2' day to minute`, 16},
		{`SELECT interval(2) '1 2'`, 19},
		{`SELECT timestamp(3) with time zone 'x'`, 35},
		{`SELECT int4 'x'`, 12},
		{`SELECT pg_catalog.int4 'x'`, 23},
	} {
		stmts, err := Parse(tt.sql)
		if err != nil {
			t.Fatalf("%s: %v", tt.sql, err)
		}
		sel := stmts.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
		tc, ok := sel.TargetList.Items[0].(*nodes.ResTarget).Val.(*nodes.TypeCast)
		if !ok {
			t.Fatalf("%s: target is not a TypeCast", tt.sql)
		}
		if got := tc.Arg.(*nodes.A_Const).Loc.Start; got != tt.wantLoc {
			t.Fatalf("%s: A_Const Loc.Start %d, want %d", tt.sql, got, tt.wantLoc)
		}
	}
}
