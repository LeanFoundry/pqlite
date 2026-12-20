package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestColumnRefSubscripts pins that the subscripts after a column reference are the one A_Indirection of
// gram.y's columnref: ColId indirection (makeColumnRef), and that a parenthesized expression keeps its own,
// which subscripts the element: a[1][2] is not (a[1])[2].
func TestColumnRefSubscripts(t *testing.T) {
	// shape is the indirection items of each A_Indirection from the outside in, then the base.
	shape := func(sql string) string {
		list, err := Parse("SELECT " + sql)
		if err != nil {
			t.Fatalf("Parse(%q): %v", sql, err)
		}
		n := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt).TargetList.Items[0].(*nodes.ResTarget).Val
		out := ""
		for {
			ind, ok := n.(*nodes.A_Indirection)
			if !ok {
				break
			}
			for _, it := range ind.Indirection.Items {
				switch it := it.(type) {
				case *nodes.A_Indices:
					if it.IsSlice {
						out += "[:]"
					} else {
						out += "[]"
					}
				case *nodes.String:
					out += "." + it.Str
				}
			}
			out += "|"
			n = ind.Arg
		}
		if cr, ok := n.(*nodes.ColumnRef); ok {
			for _, f := range cr.Fields.Items {
				out += "." + f.(*nodes.String).Str
			}
		}
		return out
	}
	for sql, want := range map[string]string{
		"a[1]":           "[]|.a",
		"a[1][2]":        "[][]|.a",
		"a[1:2][3]":      "[:][]|.a",
		"t.a[1][2]":      "[][]|.t.a",
		"a[1].b[2]":      "[].b[]|.a",
		"(a)[1][2]":      "[][]|.a",
		"(a[1])[2]":      "[]|[]|.a",
		"a[b[1]][2]":     "[][]|.a",
		"s.t.a[1][2][3]": "[][][]|.s.t.a",
	} {
		if got := shape(sql); got != want {
			t.Errorf("%s: %s, want %s", sql, got, want)
		}
	}
}

// TestColumnRefSubscriptLocation pins that the ColumnRef under the subscripts starts where the column name
// does, as gram.y's @1 of columnref: the error of an unknown column names that position.
func TestColumnRefSubscriptLocation(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want int
	}{
		{"SELECT 1, nosuch[1]", 10}, // byte offsets: PG reports them plus 1
		{"SELECT a[1]", 7},
		{"SELECT w.x[1]", 7},
		{"SELECT v.nosuch[1:2]", 7},
		{"SELECT 1 WHERE x[1] = 2", 15},
	} {
		list, err := Parse(c.sql)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.sql, err)
		}
		sel := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
		var n nodes.Node
		if sel.WhereClause != nil {
			n = sel.WhereClause.(*nodes.A_Expr).Lexpr
		} else {
			items := sel.TargetList.Items
			n = items[len(items)-1].(*nodes.ResTarget).Val
		}
		ind := n.(*nodes.A_Indirection)
		if got := ind.Arg.(*nodes.ColumnRef).Loc.Start; got != c.want {
			t.Errorf("%s: ColumnRef at %d, want %d", c.sql, got, c.want)
		}
	}
}
