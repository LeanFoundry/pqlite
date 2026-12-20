package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestSubscriptsRange: helper -55, the range that generate_subscripts counts through (arrayfuncs.c:5958), is
// the lower and upper bound of the dimension and the reverse flag, and NULL where there are no rows.
func TestSubscriptsRange(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	i := func(v int64) pgtypes.Datum { return v }
	three := arrLB(t, []int32{3}, []int32{1}, i(10), i(20), i(30))
	from0 := arrLB(t, []int32{3}, []int32{0}, i(1), i(2), i(3))
	grid := arrLB(t, []int32{2, 3}, []int32{1, 5}, i(1), i(2), i(3), i(4), i(5), i(6))
	empty := arrLB(t, nil, nil)
	for _, c := range []struct {
		name string
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		{"one dimension", []pgtypes.Datum{three, i(1), i(0)}, "1,3,0"},
		{"reverse", []pgtypes.Datum{three, i(1), i(1)}, "1,3,1"},
		{"lower bound 0", []pgtypes.Datum{from0, i(1), i(0)}, "0,2,0"},
		{"first of two", []pgtypes.Datum{grid, i(1), i(0)}, "1,2,0"},
		{"second of two", []pgtypes.Datum{grid, i(2), i(0)}, "5,7,0"},
		{"beyond the dimensions", []pgtypes.Datum{three, i(2), i(0)}, nil},
		{"dimension 0", []pgtypes.Datum{three, i(0), i(0)}, nil},
		{"empty array", []pgtypes.Datum{empty, i(1), i(0)}, nil},
		{"NULL array", []pgtypes.Datum{nil, i(1), i(0)}, nil},
		{"NULL dimension", []pgtypes.Datum{three, nil, i(0)}, nil},
	} {
		got, err := pgfunc.Helper(ctx, pgfunc.HelperSubscripts, c.args)
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", c.name, got, err, c.want)
		}
	}
}
