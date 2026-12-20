package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The errors are those of jsonb.c cannotCastJsonbValue (jsonb.c:1936) and of the casts from numeric, which the number
// casts call (numeric_int2, numeric_int4, numeric_int8, numeric_float4, numeric_float8).
func TestJSONBCasts(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_BOOL_JSONB, args(`true`), int64(1), ""},
		{pgoid.F_BOOL_JSONB, args(`false`), int64(0), ""},
		{pgoid.F_BOOL_JSONB, args(`1`), nil, "22023 cannot cast jsonb numeric to type boolean"},
		{pgoid.F_BOOL_JSONB, args(`null`), nil, ""},
		{pgoid.F_BOOL_JSONB, args(`"true"`), nil, "22023 cannot cast jsonb string to type boolean"},
		{pgoid.F_BOOL_JSONB, args(`[true]`), nil, "22023 cannot cast jsonb array to type boolean"},

		{pgoid.F_NUMERIC_JSONB, args(`-1.50`), "-1.50", ""},
		{pgoid.F_NUMERIC_JSONB, args(`12345678901234567890.5`), "12345678901234567890.5", ""},
		{pgoid.F_NUMERIC_JSONB, args(`true`), nil, "22023 cannot cast jsonb boolean to type numeric"},
		{pgoid.F_NUMERIC_JSONB, args(`{"a": 1}`), nil, "22023 cannot cast jsonb object to type numeric"},

		{pgoid.F_INT2_JSONB, args(`1.5`), int64(2), ""},
		{pgoid.F_INT2_JSONB, args(`-2.5`), int64(-3), ""},
		{pgoid.F_INT2_JSONB, args(`40000`), nil, errI2},
		{pgoid.F_INT2_JSONB, args(`"1"`), nil, "22023 cannot cast jsonb string to type smallint"},
		{pgoid.F_INT4_JSONB, args(`42`), int64(42), ""},
		{pgoid.F_INT4_JSONB, args(`1e2`), int64(100), ""},
		{pgoid.F_INT4_JSONB, args(`3000000000`), nil, errI4},
		{pgoid.F_INT4_JSONB, args(`null`), nil, ""},
		{pgoid.F_INT4_JSONB, args(`[1]`), nil, "22023 cannot cast jsonb array to type integer"},
		{pgoid.F_INT4_JSONB, args(`{}`), nil, "22023 cannot cast jsonb object to type integer"},
		{pgoid.F_INT8_JSONB, args(`9223372036854775807`), int64(9223372036854775807), ""},
		{pgoid.F_INT8_JSONB, args(`9223372036854775808`), nil, errI8},
		{pgoid.F_INT8_JSONB, args(`false`), nil, "22023 cannot cast jsonb boolean to type bigint"},

		{pgoid.F_FLOAT8_JSONB, args(`1e3`), float64(1000), ""},
		{pgoid.F_FLOAT8_JSONB, args(`"x"`), nil, "22023 cannot cast jsonb string to type double precision"},
		{pgoid.F_FLOAT4_JSONB, args(`0.5`), float64(0.5), ""},
		{pgoid.F_FLOAT4_JSONB, args(`[]`), nil, "22023 cannot cast jsonb array to type real"},
	})
}
