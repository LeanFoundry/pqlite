package rewrite

import (
	"context"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// TestNativeTable: the allowlist is sorted by function OID without repeats, and each entry is the
// function behind an operator of pg_operator that has the entry's SQLite operator as its name.
func TestNativeTable(t *testing.T) {
	_, snap, _ := testdb.Open(t)
	ctx := context.Background()
	if !slices.IsSortedFunc(natives, func(a, b nativeOp) int { return int(a.Proc) - int(b.Proc) }) {
		t.Fatal("natives is not sorted by Proc")
	}
	for i := 1; i < len(natives); i++ {
		if natives[i].Proc == natives[i-1].Proc {
			t.Errorf("function %d is listed twice", natives[i].Proc)
		}
	}
	for _, n := range natives {
		ops, err := snap.OperatorsByName(ctx, n.Op)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, o := range ops {
			if o.Code == n.Proc {
				found = true
			}
		}
		if !found {
			t.Errorf("function %d is not the code of an operator %s", n.Proc, n.Op)
		}
		if got, ok := native(n.Proc); !ok || got != n {
			t.Errorf("native(%d) = %v, %v", n.Proc, got, ok)
		}
	}
	if _, ok := native(1); ok {
		t.Error("native(1) found a function")
	}
}

// TestNativeCrossTypes: the six comparisons of int2, int4 and int8 with each other, of float4 with
// float8, and of name with text, in both directions, are native.
func TestNativeCrossTypes(t *testing.T) {
	_, snap, _ := testdb.Open(t)
	ctx := context.Background()
	const int2, int4, int8, float4, float8, name, text = 21, 23, 20, 700, 701, 19, 25
	pairs := [][2]uint32{{int2, int4}, {int4, int2}, {int2, int8}, {int8, int2}, {int4, int8}, {int8, int4},
		{float4, float8}, {float8, float4}, {name, text}, {text, name}}
	for _, op := range []string{"=", "<>", "<", "<=", ">", ">="} {
		ops, err := snap.OperatorsByName(ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pairs {
			found := false
			for _, o := range ops {
				if o.Left == p[0] && o.Right == p[1] {
					found = true
					if n, ok := native(o.Code); !ok || n.Op != op || n.Kind != nativeCmp {
						t.Errorf("operator %d %s %d (function %d) is not a native comparison: %v, %v", p[0], op, p[1], o.Code, n, ok)
					}
				}
			}
			if !found {
				t.Errorf("no operator %d %s %d", p[0], op, p[1])
			}
		}
	}
}

// TestIsNativeComparison: the comparisons of the allowlist (numeric's, over its key, too) are native
// comparisons, its arithmetic and concatenation are not, and a function that is not on it is not.
func TestIsNativeComparison(t *testing.T) {
	for _, c := range []struct {
		fn   uint32
		want bool
	}{{pgoid.F_INT4GT, true}, {pgoid.F_BPCHAREQ, true}, {pgoid.F_INT4PL, false}, {pgoid.F_TEXTCAT, false}, {pgoid.F_NUMERIC_EQ, true}, {pgoid.F_NUMERIC_ADD, false}} {
		if got := IsNativeComparison(&analyze.OpExpr{OpFuncID: c.fn}); got != c.want {
			t.Errorf("function %d: %v, want %v", c.fn, got, c.want)
		}
	}
}
