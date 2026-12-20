package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestArrayFuncs: the array functions of arrayfuncs.c, array_userfuncs.c and varlena.c, with the edges
// that the golden arrays_funcs has and those it has not: lower bounds other than 1, NULL elements, the
// NULL search value, bpchar and numeric equality, and the errors.
func TestArrayFuncs(t *testing.T) {
	i := func(v int64) pgtypes.Datum { return v }
	three := i4arr(t, []int32{3}, i(1), i(2), i(3))
	nulls := i4arr(t, []int32{3}, i(1), nil, i(1))
	grid := i4arr(t, []int32{2, 2}, i(1), i(2), i(3), i(4))
	empty := i4arr(t, nil)
	from5 := arrLB(t, []int32{3}, []int32{5}, i(1), i(2), i(1))
	text := func(s ...pgtypes.Datum) []byte {
		return arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{int32(len(s))}, s...)
	}
	numeric := func(s ...pgtypes.Datum) []byte {
		return arr(t, pgoid.NUMERICOID, pgtypes.ClassText, []int32{int32(len(s))}, s...)
	}
	bpchar := func(s ...pgtypes.Datum) []byte {
		return arr(t, pgoid.BPCHAROID, pgtypes.ClassText, []int32{int32(len(s))}, s...)
	}
	runCases(t, []fcase{
		{pgoid.F_ARRAY_LENGTH, args(grid, i(1)), i(2), ""},
		{pgoid.F_ARRAY_LENGTH, args(grid, i(3)), nil, ""},
		{pgoid.F_ARRAY_LENGTH, args(grid, i(0)), nil, ""},
		{pgoid.F_ARRAY_LENGTH, args(empty, i(1)), nil, ""},
		{pgoid.F_ARRAY_LOWER, args(from5, i(1)), i(5), ""},
		{pgoid.F_ARRAY_UPPER, args(from5, i(1)), i(7), ""},
		{pgoid.F_ARRAY_UPPER, args(empty, i(1)), nil, ""},
		{pgoid.F_CARDINALITY, args(grid), i(4), ""},
		{pgoid.F_CARDINALITY, args(empty), i(0), ""},
		{pgoid.F_ARRAY_NDIMS, args(grid), i(2), ""},
		{pgoid.F_ARRAY_NDIMS, args(empty), nil, ""},
		{pgoid.F_ARRAY_DIMS, args(grid), "[1:2][1:2]", ""},
		{pgoid.F_ARRAY_DIMS, args(from5), "[5:7]", ""},
		{pgoid.F_ARRAY_DIMS, args(empty), nil, ""},

		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(nulls, i(1)), i(1), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(nulls, nil), i(2), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(three, nil), nil, ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(three, i(9)), nil, ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(nil, i(1)), nil, ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(empty, i(1)), nil, ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(from5, i(1)), i(5), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, args(from5, i(1), i(6)), i(7), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, args(three, i(1), i(-3)), i(1), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, args(nulls, nil, i(3)), nil, ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, args(three, i(1), nil), nil, "22004 initial position must not be null"},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, args(three, i(9), nil), nil, "22004 initial position must not be null"},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, args(empty, i(1), nil), nil, ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(grid, i(1)), nil, "0A000 searching for elements in multidimensional arrays is not supported"},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(numeric("1.0", "2.50"), "2.5"), i(2), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(bpchar("a ", "b"), "a"), i(1), ""},
		{pgoid.F_ARRAY_POSITIONS, args(nulls, i(1)), i4arr(t, []int32{2}, i(1), i(3)), ""},
		{pgoid.F_ARRAY_POSITIONS, args(nulls, nil), i4arr(t, []int32{1}, i(2)), ""},
		{pgoid.F_ARRAY_POSITIONS, args(three, i(9)), empty, ""},
		{pgoid.F_ARRAY_POSITIONS, args(three, nil), empty, ""},
		{pgoid.F_ARRAY_POSITIONS, args(empty, i(1)), empty, ""},
		{pgoid.F_ARRAY_POSITIONS, args(nil, i(1)), nil, ""},
		{pgoid.F_ARRAY_POSITIONS, args(from5, i(1)), i4arr(t, []int32{2}, i(5), i(7)), ""},
		{pgoid.F_ARRAY_POSITIONS, args(grid, i(1)), nil, "0A000 searching for elements in multidimensional arrays is not supported"},

		{pgoid.F_ARRAY_APPEND, args(three, i(4)), i4arr(t, []int32{4}, i(1), i(2), i(3), i(4)), ""},
		{pgoid.F_ARRAY_APPEND, args(three, nil), i4arr(t, []int32{4}, i(1), i(2), i(3), nil), ""},
		{pgoid.F_ARRAY_APPEND, args(empty, i(7)), i4arr(t, []int32{1}, i(7)), ""},
		{pgoid.F_ARRAY_APPEND, args(from5, i(9)), arrLB(t, []int32{4}, []int32{5}, i(1), i(2), i(1), i(9)), ""},
		{pgoid.F_ARRAY_APPEND, args(grid, i(5)), nil, "22000 argument must be empty or one-dimensional array"},
		{pgoid.F_ARRAY_PREPEND, args(i(0), three), i4arr(t, []int32{4}, i(0), i(1), i(2), i(3)), ""},
		{pgoid.F_ARRAY_PREPEND, args(nil, three), i4arr(t, []int32{4}, nil, i(1), i(2), i(3)), ""},
		{pgoid.F_ARRAY_PREPEND, args(i(7), empty), i4arr(t, []int32{1}, i(7)), ""},
		{pgoid.F_ARRAY_PREPEND, args(i(0), from5), arrLB(t, []int32{4}, []int32{5}, i(0), i(1), i(2), i(1)), ""},
		{pgoid.F_ARRAY_PREPEND, args(i(0), arrLB(t, []int32{1}, []int32{-2147483648}, i(1))), nil, "22003 integer out of range"},
		{pgoid.F_ARRAY_PREPEND, args(i(5), grid), nil, "22000 argument must be empty or one-dimensional array"},

		{pgoid.F_ARRAY_REMOVE, args(nulls, i(1)), i4arr(t, []int32{1}, nil), ""},
		{pgoid.F_ARRAY_REMOVE, args(nulls, nil), i4arr(t, []int32{2}, i(1), i(1)), ""},
		{pgoid.F_ARRAY_REMOVE, args(three, i(9)), three, ""},
		{pgoid.F_ARRAY_REMOVE, args(i4arr(t, []int32{2}, i(1), i(1)), i(1)), empty, ""},
		{pgoid.F_ARRAY_REMOVE, args(from5, i(2)), arrLB(t, []int32{2}, []int32{5}, i(1), i(1)), ""},
		{pgoid.F_ARRAY_REMOVE, args(empty, i(1)), empty, ""},
		{pgoid.F_ARRAY_REMOVE, args(nil, i(1)), nil, ""},
		{pgoid.F_ARRAY_REMOVE, args(grid, i(1)), nil, "0A000 removing elements from multidimensional arrays is not supported"},
		{pgoid.F_ARRAY_REMOVE, args(numeric("1.0", "2"), "1.00"), numeric("2"), ""},

		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(three, ","), "1,2,3", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(nulls, "-"), "1-1", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(grid, ""), "1234", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(empty, ","), "", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(three, nil), nil, ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(text("a b", ""), "|"), "a b|", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT, args(nulls, "-", "*"), "1-*-1", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT, args(arr(t, pgoid.INT4OID, pgtypes.ClassInteger, []int32{2}, nil, i(1)), "-", "*"), "*-1", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT, args(nulls, "-", nil), "1-1", ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT, args(nil, "-", "*"), nil, ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT, args(nulls, nil, "*"), nil, ""},
		{pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, args(numeric("1.50", "2"), "|"), "1.50|2", ""},

		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("a,b,,c", ","), text("a", "b", "", "c"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("a,b", nil), text("a", ",", "b"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("hé\U0001F600", nil), text("h", "é", "\U0001F600"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("abc", ""), text("abc"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("", ","), arr(t, pgoid.TEXTOID, pgtypes.ClassText, nil), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("", nil), arr(t, pgoid.TEXTOID, pgtypes.ClassText, nil), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args(nil, ","), nil, ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args(",a,", ","), text("", "a", ""), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, args("a--b", "--"), text("a", "b"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT_TEXT, args("a,NULL,b", ",", "NULL"), text("a", nil, "b"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT_TEXT, args("x", "", "x"), text(nil), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT_TEXT, args("ab", nil, "a"), text(nil, "b"), ""},
		{pgoid.F_STRING_TO_ARRAY_TEXT_TEXT_TEXT, args("a,b", ",", nil), text("a", "b"), ""},

		{pgoid.F_ARRAYOVERLAP, args(three, i4arr(t, []int32{2}, i(3), i(9))), boolDatum(true), ""},
		{pgoid.F_ARRAYOVERLAP, args(three, i4arr(t, []int32{1}, i(9))), boolDatum(false), ""},
		{pgoid.F_ARRAYOVERLAP, args(nulls, i4arr(t, []int32{1}, nil)), boolDatum(false), ""},
		{pgoid.F_ARRAYOVERLAP, args(empty, three), boolDatum(false), ""},
		{pgoid.F_ARRAYCONTAINS, args(three, i4arr(t, []int32{2}, i(3), i(2))), boolDatum(true), ""},
		{pgoid.F_ARRAYCONTAINS, args(three, i4arr(t, []int32{2}, i(3), i(9))), boolDatum(false), ""},
		{pgoid.F_ARRAYCONTAINS, args(three, empty), boolDatum(true), ""},
		{pgoid.F_ARRAYCONTAINS, args(empty, three), boolDatum(false), ""},
		{pgoid.F_ARRAYCONTAINS, args(nulls, i4arr(t, []int32{1}, nil)), boolDatum(false), ""},
		{pgoid.F_ARRAYCONTAINS, args(grid, i4arr(t, []int32{2}, i(4), i(1))), boolDatum(true), ""},
		{pgoid.F_ARRAYCONTAINED, args(i4arr(t, []int32{2}, i(3), i(2)), three), boolDatum(true), ""},
		{pgoid.F_ARRAYCONTAINED, args(three, i4arr(t, []int32{2}, i(3), i(2))), boolDatum(false), ""},
		{pgoid.F_ARRAYCONTAINED, args(empty, three), boolDatum(true), ""},
		{pgoid.F_ARRAYCONTAINS, args(numeric("1.00", "2"), numeric("1.0")), boolDatum(true), ""},
		{pgoid.F_ARRAYCONTAINS, args(three, text("a")), nil, "42804 cannot compare arrays of different element types"},
	})
}
