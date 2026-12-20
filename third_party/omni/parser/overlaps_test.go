package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// OVERLAPS carries the location of its token, which is the location of the overlaps(...) call that
// gram.y builds from it.
func TestParseOverlapsOperatorLocation(t *testing.T) {
	const sql = `SELECT (a, b) OVERLAPS (c, d)`
	stmts, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	sel := stmts.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
	a, ok := sel.TargetList.Items[0].(*nodes.ResTarget).Val.(*nodes.A_Expr)
	if !ok || a.Kind != nodes.AEXPR_OVERLAPS {
		t.Fatalf("target is %T, not an OVERLAPS A_Expr", sel.TargetList.Items[0].(*nodes.ResTarget).Val)
	}
	if a.OpLoc != 14 {
		t.Fatalf("OpLoc %d, want 14", a.OpLoc)
	}
}
