package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// AT LOCAL is the one-argument timezone(x) with location -1, as in gram.y; AT TIME ZONE keeps both
// arguments and takes the location of the AT keyword.
func TestParseAtLocalIsOneArgumentTimezone(t *testing.T) {
	for _, tt := range []struct {
		sql      string
		wantArgs int
		wantLoc  int
	}{
		{`SELECT a AT LOCAL`, 1, -1},
		{`SELECT a AT TIME ZONE 'UTC'`, 2, 9},
	} {
		stmts, err := Parse(tt.sql)
		if err != nil {
			t.Fatalf("%s: %v", tt.sql, err)
		}
		sel := stmts.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
		fc, ok := sel.TargetList.Items[0].(*nodes.ResTarget).Val.(*nodes.FuncCall)
		if !ok {
			t.Fatalf("%s: target is not a FuncCall", tt.sql)
		}
		if len(fc.Funcname.Items) != 2 || firstString(fc.Funcname) != "pg_catalog" || fc.Funcname.Items[1].(*nodes.String).Str != "timezone" {
			t.Fatalf("%s: function name %v", tt.sql, fc.Funcname.Items)
		}
		if len(fc.Args.Items) != tt.wantArgs {
			t.Fatalf("%s: %d arguments, want %d", tt.sql, len(fc.Args.Items), tt.wantArgs)
		}
		if fc.Loc.Start != tt.wantLoc {
			t.Fatalf("%s: Loc.Start %d, want %d", tt.sql, fc.Loc.Start, tt.wantLoc)
		}
		if fc.FuncFormat != int(nodes.COERCE_SQL_SYNTAX) {
			t.Fatalf("%s: FuncFormat %d", tt.sql, fc.FuncFormat)
		}
	}
}
