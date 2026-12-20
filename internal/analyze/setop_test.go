package analyze

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestSetOpCoercions: the arms of a set operation are left as written, and the coercion of an output
// column to the common type is kept in LCoerce and RCoerce (generate_setop_tlist, prepunion.c:1357):
// an expression for a different type, nothing for the same type or a typmod only (a relabel).
func TestSetOpCoercions(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql         string
		typ         uint32
		typmod      int32
		left, right []uint32 // the result type of each coercion; 0 for none
	}{
		{"SELECT 1 UNION SELECT 1.5", pgoid.NUMERICOID, -1, []uint32{pgoid.NUMERICOID}, []uint32{0}},
		{"SELECT 1.5 UNION ALL SELECT 2", pgoid.NUMERICOID, -1, []uint32{0}, []uint32{pgoid.NUMERICOID}},
		{"SELECT 1::int2 UNION ALL SELECT 2::int8", pgoid.INT8OID, -1, []uint32{pgoid.INT8OID}, []uint32{0}},
		{"SELECT 1 UNION SELECT 2", pgoid.INT4OID, -1, []uint32{0}, []uint32{0}},
		{"SELECT 1.5::numeric(10,2) UNION SELECT 2::numeric", pgoid.NUMERICOID, -1, []uint32{0}, []uint32{0}},
		// text is binary coercible to varchar, which comes first: a relabel of the right arm.
		{"SELECT 1, 'a'::varchar(3) UNION SELECT 2.5, 'b'::text", pgoid.NUMERICOID, -1, []uint32{pgoid.NUMERICOID, 0}, []uint32{0, pgoid.VARCHAROID}},
		// An unknown literal is replaced in the arm itself, and needs no coercion of the output.
		{"SELECT 1 UNION SELECT '2'", pgoid.INT4OID, -1, []uint32{0}, []uint32{0}},
	} {
		stmts, err := parser.Parse(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		q, err := a.Statement(context.Background(), tc.sql, stmts[0].Node)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		op := q.SetOperations.(*SetOperationStmt)
		if op.ColTypes[0] != tc.typ || op.ColTypMods[0] != tc.typmod {
			t.Errorf("%s: column type %d typmod %d, want %d %d", tc.sql, op.ColTypes[0], op.ColTypMods[0], tc.typ, tc.typmod)
		}
		for i, c := range []struct {
			got  []Expr
			want []uint32
		}{{op.LCoerce, tc.left}, {op.RCoerce, tc.right}} {
			if len(c.got) != len(c.want) {
				t.Errorf("%s: %d coercions for arm %d, want %d", tc.sql, len(c.got), i, len(c.want))
				continue
			}
			for j, x := range c.got {
				switch {
				case x == nil && c.want[j] != 0:
					t.Errorf("%s: no coercion of column %d of arm %d, want type %d", tc.sql, j+1, i, c.want[j])
				case x != nil && ExprType(x) != c.want[j]:
					t.Errorf("%s: coercion of column %d of arm %d has type %d, want %d", tc.sql, j+1, i, ExprType(x), c.want[j])
				}
			}
		}
		// The arms keep their own types: SELECT 1 stays an int4 Const.
		if got := ExprType(q.RTable[0].Subquery.TargetList[0].Expr); tc.sql[:8] == "SELECT 1" && tc.sql[8] == ' ' && got != pgoid.INT4OID {
			t.Errorf("%s: the left arm has type %d, want int4", tc.sql, got)
		}
	}
}
