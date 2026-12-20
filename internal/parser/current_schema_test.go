package parser

import (
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// current_schema is a type_func_name_keyword: the bare keyword is the
// c_expr SQLValueFunction, and before '(' it is a func_name, so
// current_schema() is an ordinary FuncCall (gram.y c_expr, func_name).
func TestCurrentSchema(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want []string // function name parts; nil for the SQLValueFunction
	}{
		{"select current_schema", nil},
		{"select current_schema()", []string{"current_schema"}},
		{"SELECT CURRENT_SCHEMA ( )", []string{"current_schema"}},
		{"select pg_catalog.current_schema()", []string{"pg_catalog", "current_schema"}},
		{"select current_schema(1)", []string{"current_schema"}},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			stmts, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			sel := stmts[0].Node.(*nodes.SelectStmt)
			val := sel.TargetList.Items[0].(*nodes.ResTarget).Val
			if tc.want == nil {
				svf, ok := val.(*nodes.SQLValueFunction)
				if !ok || svf.Op != nodes.SVFOP_CURRENT_SCHEMA {
					t.Fatalf("got %T %+v, want SQLValueFunction CURRENT_SCHEMA", val, val)
				}
				return
			}
			fc, ok := val.(*nodes.FuncCall)
			if !ok {
				t.Fatalf("got %T, want *FuncCall", val)
			}
			if len(fc.Funcname.Items) != len(tc.want) {
				t.Fatalf("got funcname %+v, want %v", fc.Funcname.Items, tc.want)
			}
			for i, n := range fc.Funcname.Items {
				if got := n.(*nodes.String).Str; got != tc.want[i] {
					t.Errorf("funcname[%d] = %q, want %q", i, got, tc.want[i])
				}
			}
			if fc.FuncFormat != int(nodes.COERCE_EXPLICIT_CALL) {
				t.Errorf("FuncFormat = %d, want COERCE_EXPLICIT_CALL", fc.FuncFormat)
			}
		})
	}
}

// The same call in the other places a func_expr or func_table stands.
func TestCurrentSchemaPositions(t *testing.T) {
	for _, sql := range []string{
		"select * from t where s = current_schema()",
		"select lower(current_schema())",
		"select * from current_schema()",
		"select * from current_schema() as x",
		"create table t (s text default current_schema())",
		"select current_schema() over ()",
	} {
		if _, err := Parse(sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
}
