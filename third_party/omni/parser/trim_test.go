package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestParseTrimArgumentOrder checks that TRIM(BOTH chars FROM string) has the string first and the characters last,
// as gram.y's trim_list does (a_expr FROM expr_list is lappend($3, $1)): btrim(string, characters).
func TestParseTrimArgumentOrder(t *testing.T) {
	for _, tc := range []struct{ sql, fn string }{
		{`SELECT TRIM(BOTH 'x' FROM s)`, "btrim"},
		{`SELECT TRIM(LEADING 'x' FROM s)`, "ltrim"},
		{`SELECT TRIM(TRAILING 'x' FROM s)`, "rtrim"},
		{`SELECT TRIM('x' FROM s)`, "btrim"},
	} {
		stmts, err := Parse(tc.sql)
		if err != nil {
			t.Fatalf("%s: %v", tc.sql, err)
		}
		sel := stmts.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
		fc := sel.TargetList.Items[0].(*nodes.ResTarget).Val.(*nodes.FuncCall)
		if len(fc.Args.Items) != 2 {
			t.Fatalf("%s: %d arguments", tc.sql, len(fc.Args.Items))
		}
		if _, ok := fc.Args.Items[0].(*nodes.ColumnRef); !ok {
			t.Errorf("%s: the first argument is %T, want the string s", tc.sql, fc.Args.Items[0])
		}
		if _, ok := fc.Args.Items[1].(*nodes.A_Const); !ok {
			t.Errorf("%s: the second argument is %T, want the characters 'x'", tc.sql, fc.Args.Items[1])
		}
	}
}
