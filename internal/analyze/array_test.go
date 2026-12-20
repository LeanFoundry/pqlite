package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestArrayExpr: transformArrayExpr (parse_expr.c:2025): the element type, Multidims, the cast form
// that pushes the target element type into the elements, and the errors, with the positions of
// tests/golden/types/array/arrays_basic.
func TestArrayExpr(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql       string
		array     uint32
		elem      uint32
		multidims bool
		elems     int
	}{
		{"SELECT ARRAY[1, 2, 3]", pgoid.INT4ARRAYOID, pgoid.INT4OID, false, 3},
		{"SELECT ARRAY['a', 'b']", pgoid.TEXTARRAYOID, pgoid.TEXTOID, false, 2},
		{"SELECT ARRAY[1.5, 2]", pgoid.NUMERICARRAYOID, pgoid.NUMERICOID, false, 2},
		{"SELECT ARRAY[1, 2::bigint]", pgoid.INT8ARRAYOID, pgoid.INT8OID, false, 2},
		{"SELECT ARRAY[true, NULL]", pgoid.BOOLARRAYOID, pgoid.BOOLOID, false, 2},
		{"SELECT ARRAY[[1, 2], [3, 4]]", pgoid.INT4ARRAYOID, pgoid.INT4OID, true, 2},
		{"SELECT ARRAY[ARRAY[1, 2], ARRAY[3, 4]]", pgoid.INT4ARRAYOID, pgoid.INT4OID, true, 2},
		{"SELECT ARRAY[]::text[]", pgoid.TEXTARRAYOID, pgoid.TEXTOID, false, 0},
		{"SELECT ARRAY[NULL]::int[]", pgoid.INT4ARRAYOID, pgoid.INT4OID, false, 1},
		{"SELECT ARRAY[1, 2]::bigint[]", pgoid.INT8ARRAYOID, pgoid.INT8OID, false, 2},
		{"SELECT ARRAY['1', '2']::int[]", pgoid.INT4ARRAYOID, pgoid.INT4OID, false, 2},
		{"SELECT ARRAY[[1, 2], [3, 4]]::text[]", pgoid.TEXTARRAYOID, pgoid.TEXTOID, true, 2},
	} {
		e, err := analyzeSQL(t, a, tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		x, ok := e.(*ArrayExpr)
		if !ok || x.ArrayType != tc.array || x.ElemType != tc.elem || x.Multidims != tc.multidims || len(x.Elems) != tc.elems {
			t.Errorf("%s: %#v", tc.sql, e)
		}
	}

	// The cast pushes the element type down: a Const of the element type, not a cast of the array.
	e, err := analyzeSQL(t, a, "SELECT ARRAY['1', '2']::int[]")
	if x, ok := e.(*ArrayExpr); err != nil || !ok {
		t.Fatalf("%v, %#v", err, e)
	} else if c, ok := x.Elems[0].(*Const); !ok || c.Type != pgoid.INT4OID || c.Val != int64(1) {
		t.Errorf("first element %#v, want the int4 1", x.Elems[0])
	}

	for _, tc := range []struct {
		sql, code, msg, hint string
		pos                  int
	}{
		{"SELECT ARRAY[]", pgerr.IndeterminateDatatype, "cannot determine type of empty array", "Explicitly cast to the desired type, for example ARRAY[]::integer[].", 8},
		{"SELECT ARRAY[1, 'a']", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "a"`, "", 17},
		{"SELECT ARRAY['abc']::int[]", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "abc"`, "", 14},
	} {
		_, err := analyzeSQL(t, a, tc.sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Hint != tc.hint || pe.Position != tc.pos {
			t.Errorf("%s: got %#v, want %s %q hint %q at %d", tc.sql, err, tc.code, tc.msg, tc.hint, tc.pos)
		}
	}
}

// TestArrayCoerceExpr: a cast between array types is an ArrayCoerceExpr over the element
// conversion (build_coercion_expression, parse_coerce.c:922), and an element pair without a cast
// gives the error of the array types, at the position of the golden.
func TestArrayCoerceExpr(t *testing.T) {
	a := testAnalyzer(t)
	e, err := analyzeSQL(t, a, "SELECT '{1,2}'::int[]::bigint[]")
	if err != nil {
		t.Fatal(err)
	}
	x, ok := e.(*ArrayCoerceExpr)
	if !ok || x.ResultType != pgoid.INT8ARRAYOID {
		t.Fatalf("%#v", e)
	}
	if _, ok := x.ElemExpr.(*FuncExpr); !ok {
		t.Errorf("element conversion %#v, want a FuncExpr", x.ElemExpr)
	}
	_, err = analyzeSQL(t, a, "SELECT '{1,2}'::int[]::date[]")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.CannotCoerce || pe.Message != "cannot cast type integer[] to date[]" || pe.Position != 22 {
		t.Errorf("got %#v", err)
	}
}

// TestSubscriptingRef: transformContainerSubscripts (parse_node.c:243) and array_subscript_transform
// (arraysubs.c:56): the result type, which bounds a slice has, the lower bound 1 that one slice
// gives the other subscripts, int2vector and oidvector as int2[] and oid[], and the errors, with the
// positions of tests/golden/types/array/arrays_basic.
func TestSubscriptingRef(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql        string
		result     uint32
		container  uint32
		upper      int
		lower      []bool // for each lower bound, whether it is given
		lowerIsOne int    // the index of a lower bound that is the constant 1 of loc -1, or -1
		upperGiven []bool
	}{
		{"SELECT (ARRAY[1, 2, 3])[2]", pgoid.INT4OID, pgoid.INT4ARRAYOID, 1, nil, -1, []bool{true}},
		{"SELECT (ARRAY[1, 2, 3])[1:2]", pgoid.INT4ARRAYOID, pgoid.INT4ARRAYOID, 1, []bool{true}, -1, []bool{true}},
		{"SELECT (ARRAY[1, 2, 3])[:2]", pgoid.INT4ARRAYOID, pgoid.INT4ARRAYOID, 1, []bool{false}, -1, []bool{true}},
		{"SELECT (ARRAY[1, 2, 3])[2:]", pgoid.INT4ARRAYOID, pgoid.INT4ARRAYOID, 1, []bool{true}, -1, []bool{false}},
		{"SELECT (ARRAY[1, 2, 3])[:]", pgoid.INT4ARRAYOID, pgoid.INT4ARRAYOID, 1, []bool{false}, -1, []bool{false}},
		{"SELECT (ARRAY[[1, 2], [3, 4]])[1:2][2]", pgoid.INT4ARRAYOID, pgoid.INT4ARRAYOID, 2, []bool{true, true}, 1, []bool{true, true}},
		{"SELECT ('{a}'::text[])[1]", pgoid.TEXTOID, pgoid.TEXTARRAYOID, 1, nil, -1, []bool{true}},
		{"SELECT ('1 2'::int2vector)[0]", pgoid.INT2OID, pgoid.INT2ARRAYOID, 1, nil, -1, []bool{true}},
		{"SELECT ('1 2'::oidvector)[0:1]", pgoid.OIDARRAYOID, pgoid.OIDARRAYOID, 1, []bool{true}, -1, []bool{true}},
		{"SELECT (ARRAY[1])[1.5::numeric]", pgoid.INT4OID, pgoid.INT4ARRAYOID, 1, nil, -1, []bool{true}},
	} {
		e, err := analyzeSQL(t, a, tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		x, ok := e.(*SubscriptingRef)
		if !ok || x.ResultType != tc.result || x.ContainerType != tc.container || len(x.Upper) != tc.upper || len(x.Lower) != len(tc.lower) {
			t.Errorf("%s: %#v", tc.sql, e)
			continue
		}
		for i, given := range tc.upperGiven {
			if (x.Upper[i] != nil) != given {
				t.Errorf("%s: upper bound %d is %#v", tc.sql, i, x.Upper[i])
			}
		}
		for i, given := range tc.lower {
			if (x.Lower[i] != nil) != given {
				t.Errorf("%s: lower bound %d is %#v", tc.sql, i, x.Lower[i])
			}
		}
		if i := tc.lowerIsOne; i >= 0 {
			if c, ok := x.Lower[i].(*Const); !ok || c.Type != pgoid.INT4OID || c.Val != int64(1) || c.Loc != -1 {
				t.Errorf("%s: lower bound %d is %#v, want the int4 1 that the parser supplies", tc.sql, i, x.Lower[i])
			}
		}
	}

	for _, tc := range []struct {
		sql, code, msg string
		pos            int
	}{
		{"SELECT (5)[1]", pgerr.DatatypeMismatch, "cannot subscript type integer because it does not support subscripting", 9},
		{"SELECT (ARRAY[1, 2])['a']", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "a"`, 22},
		{"SELECT (ARRAY[1, 2])[true]", pgerr.DatatypeMismatch, "array subscript must have type integer", 22},
		{"SELECT (ARRAY[1, 2])[1:'x']", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "x"`, 24},
		{"SELECT (ARRAY[1])[1][1][1][1][1][1][1]", pgerr.ProgramLimitExceeded, "number of array dimensions (7) exceeds the maximum allowed (6)", 0},
		{"SELECT (ARRAY[1, 2])[1].f", pgerr.WrongObjectType, "column notation .f applied to type integer, which is not a composite type", 9},
		{"SELECT (ARRAY[1])[1].x[1]", pgerr.WrongObjectType, "column notation .x applied to type integer, which is not a composite type", 9},
		{"SELECT (ARRAY[1, 2])[1].abs", pgerr.FeatureNotSupported, "the function notation .abs of a value is not supported in pqlite yet", 9},
		{"SELECT 1 + nosuch[1] FROM pg_class", pgerr.UndefinedColumn, `column "nosuch" does not exist`, 12},
		{"SELECT relpages[1] FROM pg_class", pgerr.DatatypeMismatch, "cannot subscript type integer because it does not support subscripting", 8},
		{"SELECT pg_class.nosuch[1:2] FROM pg_class", pgerr.UndefinedColumn, `column pg_class.nosuch does not exist`, 8},
	} {
		_, err := analyzeSQL(t, a, tc.sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Position != tc.pos {
			t.Errorf("%s: got %#v, want %s %q at %d", tc.sql, err, tc.code, tc.msg, tc.pos)
		}
	}
}
