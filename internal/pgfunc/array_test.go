package pgfunc_test

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// arr is the stored form of an array of the element type, with the given dimensions (lower
// bounds 1) and elements; nil is NULL.
func arr(t *testing.T, elem uint32, class pgtypes.ElemClass, dims []int32, elems ...pgtypes.Datum) []byte {
	t.Helper()
	b := pgtypes.NewArrayBuilder(elem, class)
	for _, e := range elems {
		if err := b.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	lb := make([]int32, len(dims))
	for i := range lb {
		lb[i] = 1
	}
	out, err := b.Finish(dims, lb)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func i4arr(t *testing.T, dims []int32, elems ...pgtypes.Datum) []byte {
	return arr(t, pgoid.INT4OID, pgtypes.ClassInteger, dims, elems...)
}

// TestArrayHelpers: helpers -50 and -51 (ExecEvalArrayExpr, execExprInterp.c:3416) and array_cat
// (array_userfuncs.c:317), with the errors of PostgreSQL.
func TestArrayHelpers(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	i4 := int64(pgoid.INT4OID)
	one, two := i4arr(t, []int32{1}, int64(1)), i4arr(t, []int32{1}, int64(2))
	pair := i4arr(t, []int32{2}, int64(1), int64(2))
	empty := i4arr(t, nil)
	for _, c := range []struct {
		name string
		id   int64
		args []pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{"1-D", pgfunc.HelperArray, args(i4, int64(1), nil, int64(3)), i4arr(t, []int32{3}, int64(1), nil, int64(3)), ""},
		{"no elements", pgfunc.HelperArray, args(i4), empty, ""},
		{"float from integer", pgfunc.HelperArray, args(int64(pgoid.FLOAT8OID), int64(2), 1.5, "NaN"),
			arr(t, pgoid.FLOAT8OID, pgtypes.ClassFloat, []int32{3}, 2.0, 1.5, "NaN"), ""},
		{"2-D", pgfunc.HelperArrayMD, args(i4, pair, pair), i4arr(t, []int32{2, 2}, int64(1), int64(2), int64(1), int64(2)), ""},
		{"2-D of 1-element rows", pgfunc.HelperArrayMD, args(i4, one, two), i4arr(t, []int32{2, 1}, int64(1), int64(2)), ""},
		{"2-D with NULL element", pgfunc.HelperArrayMD, args(i4, i4arr(t, []int32{2}, int64(1), nil), pair),
			i4arr(t, []int32{2, 2}, int64(1), nil, int64(1), int64(2)), ""},
		{"all NULL or empty", pgfunc.HelperArrayMD, args(i4, nil, empty), empty, ""},
		{"NULL among arrays", pgfunc.HelperArrayMD, args(i4, pair, nil), nil, "2202E multidimensional arrays must have array expressions with matching dimensions"},
		{"different sizes", pgfunc.HelperArrayMD, args(i4, pair, one), nil, "2202E multidimensional arrays must have array expressions with matching dimensions"},
		{"seventh dimension", pgfunc.HelperArrayMD, args(i4, arr(t, pgoid.INT4OID, pgtypes.ClassInteger, []int32{1, 1, 1, 1, 1, 1}, int64(1))), nil,
			"54000 number of array dimensions (7) exceeds the maximum allowed (6)"},
		{"coerce by function", pgfunc.HelperArrayCoerce, args(int64(pgoid.INT8OID), pair, int64(pgfunc.ArrayStepFunc1), int64(pgoid.F_INT8_INT4), int64(0), int64(0)),
			arr(t, pgoid.INT8OID, pgtypes.ClassInteger, []int32{2}, int64(1), int64(2)), ""},
		{"coerce NULL element", pgfunc.HelperArrayCoerce, args(int64(pgoid.INT8OID), i4arr(t, []int32{2}, nil, int64(2)), int64(pgfunc.ArrayStepFunc1), int64(pgoid.F_INT8_INT4), int64(0), int64(0)),
			arr(t, pgoid.INT8OID, pgtypes.ClassInteger, []int32{2}, nil, int64(2)), ""},
		{"coerce by I/O", pgfunc.HelperArrayCoerce, args(int64(pgoid.TEXTOID), pair, int64(pgfunc.ArrayStepIO), int64(pgoid.INT4OID), int64(pgoid.TEXTOID), int64(0)),
			arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{2}, "1", "2"), ""},
		{"coerce NULL array", pgfunc.HelperArrayCoerce, args(int64(pgoid.INT8OID), nil), nil, ""},
		{"coerce empty array", pgfunc.HelperArrayCoerce, args(int64(pgoid.INT8OID), empty, int64(pgfunc.ArrayStepFunc1), int64(pgoid.F_INT8_INT4), int64(0), int64(0)),
			arr(t, pgoid.INT8OID, pgtypes.ClassInteger, nil), ""},
		{"coerce without steps", pgfunc.HelperArrayCoerce, args(int64(pgoid.VARCHAROID), arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{1}, "a")),
			arr(t, pgoid.VARCHAROID, pgtypes.ClassText, []int32{1}, "a"), ""},
		{"coerce by a function that fails", pgfunc.HelperArrayCoerce, args(int64(pgoid.INT4OID), arr(t, pgoid.INT8OID, pgtypes.ClassInteger, []int32{1}, int64(1)<<40), int64(pgfunc.ArrayStepFunc1), int64(pgoid.F_INT4_INT8), int64(0), int64(0)),
			nil, "22003 integer out of range"},
		{"other element type", pgfunc.HelperArrayMD, args(i4, arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{1}, "a")), nil, "42804 cannot merge incompatible arrays"},
	} {
		got, err := pgfunc.Helper(ctx, c.id, c.args)
		if c.err != "" {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
				t.Errorf("%s: %v, %v; want error %q", c.name, got, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}

	three := i4arr(t, []int32{3}, int64(1), int64(2), int64(3))
	grid := i4arr(t, []int32{2, 2}, int64(1), int64(2), int64(3), int64(4))
	row := i4arr(t, []int32{2}, int64(5), int64(6))
	text := arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{1}, "a")
	runCases(t, []fcase{
		{pgoid.F_ARRAY_CAT, args(nil, nil), nil, ""},
		{pgoid.F_ARRAY_CAT, args(nil, one), one, ""},
		{pgoid.F_ARRAY_CAT, args(one, nil), one, ""},
		{pgoid.F_ARRAY_CAT, args(one, empty), one, ""},
		{pgoid.F_ARRAY_CAT, args(empty, one), one, ""},
		{pgoid.F_ARRAY_CAT, args(one, two), i4arr(t, []int32{2}, int64(1), int64(2)), ""},
		{pgoid.F_ARRAY_CAT, args(pair, one), i4arr(t, []int32{3}, int64(1), int64(2), int64(1)), ""},
		{pgoid.F_ARRAY_CAT, args(grid, row), i4arr(t, []int32{3, 2}, int64(1), int64(2), int64(3), int64(4), int64(5), int64(6)), ""},
		{pgoid.F_ARRAY_CAT, args(row, grid), i4arr(t, []int32{3, 2}, int64(5), int64(6), int64(1), int64(2), int64(3), int64(4)), ""},
		{pgoid.F_ARRAY_CAT, args(one, text), nil, "42804 cannot concatenate incompatible arrays"},
		{pgoid.F_ARRAY_CAT, args(three, grid), nil, "2202E cannot concatenate incompatible arrays"},
		{pgoid.F_ARRAY_CAT, args(three, arr(t, pgoid.INT4OID, pgtypes.ClassInteger, []int32{1, 1, 1}, int64(1))), nil, "2202E cannot concatenate incompatible arrays"},
		{pgoid.F_ARRAY_CAT, args(grid, i4arr(t, []int32{3}, int64(1), int64(2), int64(3))), nil, "2202E cannot concatenate incompatible arrays"},
	})
}
