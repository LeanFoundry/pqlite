package pgfunc_test

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// arrLB is an int4 array with the given dimensions and lower bounds.
func arrLB(t *testing.T, dims, lbounds []int32, elems ...pgtypes.Datum) []byte {
	t.Helper()
	b := pgtypes.NewArrayBuilder(pgoid.INT4OID, pgtypes.ClassInteger)
	for _, e := range elems {
		if err := b.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	out, err := b.Finish(dims, lbounds)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestArrayElemAndSlice: helpers -53 and -54 (array_get_element, arrayfuncs.c:1820, and array_get_slice,
// arrayfuncs.c:2030): the table has the cases of the golden and the edges, the sweep compares the slice
// of a 2x3 array that has lower bounds 0 and 5 with a reading of it element by element.
func TestArrayElemAndSlice(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	i := func(v int64) pgtypes.Datum { return v }
	one := []int32{1}
	three := arrLB(t, []int32{3}, one, i(10), i(20), i(30))
	nulls := arrLB(t, []int32{3}, one, i(10), nil, i(30))
	grid := arrLB(t, []int32{2, 3}, []int32{1, 1}, i(1), i(2), i(3), i(4), i(5), i(6))
	from0 := arrLB(t, []int32{3}, []int32{0}, i(1), i(2), i(3))
	empty := arrLB(t, nil, nil)
	text := func(s ...pgtypes.Datum) []byte {
		b := pgtypes.NewArrayBuilder(pgoid.TEXTOID, pgtypes.ClassText)
		for _, e := range s {
			if err := b.Append(e); err != nil {
				t.Fatal(err)
			}
		}
		out, err := b.Finish([]int32{int32(len(s))}, one)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// Bits of the mask of -54: 2*i is the lower bound of dimension i omitted, 2*i+1 the upper.
	const noLower, noUpper = 1, 2
	for _, c := range []struct {
		name string
		id   int64
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		{"element", pgfunc.HelperArrayElem, args(three, i(2)), i(20)},
		{"element below", pgfunc.HelperArrayElem, args(three, i(0)), nil},
		{"element above", pgfunc.HelperArrayElem, args(three, i(4)), nil},
		{"element NULL subscript", pgfunc.HelperArrayElem, args(three, nil), nil},
		{"element NULL array", pgfunc.HelperArrayElem, args(nil, i(1)), nil},
		{"element NULL element", pgfunc.HelperArrayElem, args(nulls, i(2)), nil},
		{"element too many subscripts", pgfunc.HelperArrayElem, args(three, i(1), i(1)), nil},
		{"element too few subscripts", pgfunc.HelperArrayElem, args(grid, i(2)), nil},
		{"element 2-D", pgfunc.HelperArrayElem, args(grid, i(2), i(3)), i(6)},
		{"element lower bound 0", pgfunc.HelperArrayElem, args(from0, i(0)), i(1)},
		{"element of empty", pgfunc.HelperArrayElem, args(empty, i(1)), nil},
		{"element text", pgfunc.HelperArrayElem, args(text("a", "b c"), i(2)), "b c"},
		{"slice", pgfunc.HelperArraySlice, args(i(0), three, i(1), i(2)), arrLB(t, []int32{2}, one, i(10), i(20))},
		{"slice no lower", pgfunc.HelperArraySlice, args(i(noLower), three, i(0), i(2)), arrLB(t, []int32{2}, one, i(10), i(20))},
		{"slice no upper", pgfunc.HelperArraySlice, args(i(noUpper), three, i(2), i(0)), arrLB(t, []int32{2}, one, i(20), i(30))},
		{"slice no bounds", pgfunc.HelperArraySlice, args(i(noLower|noUpper), three, i(0), i(0)), three},
		{"slice cut to the array", pgfunc.HelperArraySlice, args(i(0), three, i(-5), i(9)), three},
		{"slice lower above upper", pgfunc.HelperArraySlice, args(i(0), three, i(3), i(2)), empty},
		{"slice outside", pgfunc.HelperArraySlice, args(i(0), three, i(5), i(9)), empty},
		{"slice NULL bound", pgfunc.HelperArraySlice, args(i(0), three, i(1), nil), nil},
		{"slice NULL array", pgfunc.HelperArraySlice, args(i(0), nil, i(1), i(2)), nil},
		{"slice ignores the argument of an omitted bound", pgfunc.HelperArraySlice, args(i(noLower), three, nil, i(2)), arrLB(t, []int32{2}, one, i(10), i(20))},
		{"slice keeps NULL", pgfunc.HelperArraySlice, args(i(0), nulls, i(2), i(3)), arrLB(t, []int32{2}, one, nil, i(30))},
		{"slice 2-D", pgfunc.HelperArraySlice, args(i(0), grid, i(1), i(2), i(2), i(3)), arrLB(t, []int32{2, 2}, []int32{1, 1}, i(2), i(3), i(5), i(6))},
		{"slice 2-D, one subscript", pgfunc.HelperArraySlice, args(i(0), grid, i(2), i(2)), arrLB(t, []int32{1, 3}, []int32{1, 1}, i(4), i(5), i(6))},
		{"slice lower bound 0 becomes 1", pgfunc.HelperArraySlice, args(i(0), from0, i(0), i(1)), arrLB(t, []int32{2}, one, i(1), i(2))},
		{"slice of empty", pgfunc.HelperArraySlice, args(i(0), empty, i(1), i(2)), empty},
		{"slice with more subscripts than dimensions", pgfunc.HelperArraySlice, args(i(0), three, i(1), i(2), i(1), i(2)), empty},
		{"slice text", pgfunc.HelperArraySlice, args(i(0), text("a", "b", "c"), i(2), i(3)), text("b", "c")},
	} {
		got, err := pgfunc.Helper(ctx, c.id, c.args)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}

	// The sweep: every pair of bounds on each dimension of a 2x3 array whose lower bounds are 0 and 5,
	// the first dimension also with a bound omitted.
	g := arrLB(t, []int32{2, 3}, []int32{0, 5}, i(1), i(2), i(3), i(4), i(5), i(6))
	value := func(r, c int64) int64 { return 1 + r*3 + (c - 5) }
	for l0 := int64(-1); l0 <= 2; l0++ {
		for u0 := int64(-1); u0 <= 2; u0++ {
			for l1 := int64(4); l1 <= 8; l1++ {
				for u1 := int64(4); u1 <= 8; u1++ {
					got, err := pgfunc.Helper(ctx, pgfunc.HelperArraySlice, args(i(0), g, i(l0), i(u0), i(l1), i(u1)))
					if err != nil {
						t.Fatal(err)
					}
					lo0, hi0, lo1, hi1 := max(l0, 0), min(u0, 1), max(l1, 5), min(u1, 7)
					var want []pgtypes.Datum
					for r := lo0; r <= hi0; r++ {
						for c := lo1; c <= hi1; c++ {
							want = append(want, value(r, c))
						}
					}
					var wantArr []byte
					if lo0 > hi0 || lo1 > hi1 {
						wantArr = empty
					} else {
						wantArr = arrLB(t, []int32{int32(hi0 - lo0 + 1), int32(hi1 - lo1 + 1)}, []int32{1, 1}, want...)
					}
					if !reflect.DeepEqual(got, wantArr) {
						t.Errorf("[%d:%d][%d:%d]: %#v, want %#v", l0, u0, l1, u1, got, wantArr)
					}
				}
			}
		}
	}
}
