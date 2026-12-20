package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestFuncTableCallLocation pins that the call of a function in FROM starts where its name does, as gram.y's
// func_application gives it @1, for a name, a schema-qualified name and a three-part name.
func TestFuncTableCallLocation(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want int
	}{
		{"SELECT * FROM unnest(ARRAY[1])", 14},
		{"SELECT * FROM pg_catalog.unnest(ARRAY[1]) AS u", 14},
		{"SELECT * FROM db.pg_catalog.unnest(ARRAY[1]) WITH ORDINALITY", 14},
		{"SELECT * FROM t, unnest(ARRAY[1])", 17},
	} {
		list, err := Parse(c.sql)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.sql, err)
		}
		from := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt).FromClause.Items
		rf := from[len(from)-1].(*nodes.RangeFunction)
		fc := rf.Functions.Items[0].(*nodes.List).Items[0].(*nodes.FuncCall)
		if fc.Loc.Start != c.want {
			t.Errorf("%s: the call starts at %d, want %d", c.sql, fc.Loc.Start, c.want)
		}
	}
}
