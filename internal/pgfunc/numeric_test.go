package pgfunc_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"reflect"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// The expected texts are rows of tests/golden/types/numeric/{arith,casts}.out, recorded from
// PostgreSQL 18.7.

// TestNumericFuncsRegistered: every pg_proc function row whose prosrc is a function of numeric.c
// (or int2/int4/int8/float4/float8_numeric), 1703 and the four SQL-language rows are registered and
// strict. The rows with an internal or cstring argument or result (I/O, typmod, sort and support
// functions, aggregates), the hash, in_range, generate_series and pg_lsn rows and the numeric
// functions of other files (cash, jsonb, random, size) are left out.
// TestStrictFlagsMatchCatalog compares each flag with pg_proc.
func TestNumericFuncsRegistered(t *testing.T) {
	db, snap, _ := testdb.Open(t)
	c, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Query(context.Background(), `SELECT oid FROM pg_proc WHERE prokind = 'f' AND (oid IN (1703, 1481, 1708, 1710, 1741)
		OR prolang = 12 AND (prosrc LIKE 'numeric%' OR prosrc LIKE '%\_numeric' ESCAPE '\' OR prosrc = 'numeric_trim_scale')
		AND prosrc NOT LIKE '%hash%' AND prosrc NOT LIKE 'generate_series%' AND prosrc NOT LIKE 'in_range%'
		AND prosrc NOT LIKE '%pg_lsn' AND prosrc NOT LIKE 'numerictypmod%'
		AND prosrc NOT IN ('cash_numeric', 'numeric_cash', 'numeric_random', 'jsonb_numeric', 'pg_size_pretty_numeric'))`)
	if err != nil {
		t.Fatal(err)
	}
	var oids []uint32
	for row := make([]driver.Value, 1); r.Next(row) == nil; {
		oids = append(oids, uint32(row[0].(int64)))
	}
	r.Close()
	n := 0
	for _, oid := range oids {
		p, err := snap.Proc(context.Background(), oid)
		if err != nil || p == nil {
			t.Fatalf("function %d: %v", oid, err)
		}
		if slices.ContainsFunc(append(p.ArgTypes, p.RetType), func(ty uint32) bool { return ty == pgoid.INTERNALOID || ty == pgoid.CSTRINGOID }) {
			continue
		}
		n++
		if _, strict, ok := pgfunc.Lookup(int32(oid)); !ok || !strict {
			t.Errorf("function %d %s (%s): registered %v, strict %v; want a strict function", oid, p.Name, p.Src, ok, strict)
		}
	}
	if n < 55 {
		t.Errorf("checked %d functions, want at least 55", n)
	}
}

func TestNumericFuncs(t *testing.T) {
	n := func(s string) pgtypes.Datum { return s }
	runCases(t, []fcase{
		// arith.out: result scale of each operator
		{pgoid.F_NUMERIC_ADD, args(n("1.5"), n("2.25")), "3.75", ""},
		{pgoid.F_NUMERIC_SUB, args(n("1.5"), n("2.25")), "-0.75", ""},
		{pgoid.F_NUMERIC_MUL, args(n("1.5"), n("2.25")), "3.375", ""},
		{pgoid.F_NUMERIC_DIV, args(n("1.5"), n("2.25")), "0.66666666666666666667", ""},
		{pgoid.F_NUMERIC_MOD, args(n("1.5"), n("2.25")), "1.50", ""},
		{pgoid.F_MOD_NUMERIC_NUMERIC, args(n("7.5"), n("2")), "1.5", ""},
		{pgoid.F_NUMERIC_UMINUS, args(n("1.50")), "-1.50", ""},
		{pgoid.F_NUMERIC_UPLUS, args(n("1.50")), "1.50", ""},
		{pgoid.F_NUMERIC_ADD, args(n("1.000"), n("2.5")), "3.500", ""},
		{pgoid.F_NUMERIC_ADD, args(n("99999999999999999999"), n("1")), "100000000000000000000", ""},
		{pgoid.F_NUMERIC_MUL, args(n("123456789.123456789"), n("987654321.987654321")), "121932631356500531.347203169112635269", ""},
		{pgoid.F_NUMERIC_DIV, args(n("1"), n("7.0000000000000000000000000001")), "0.1428571428571428571428571429", ""},
		{pgoid.F_NUMERIC_POWER, args(n("12.0"), n("2")), "144.00000000000000", ""},
		{pgoid.F_POW_NUMERIC_NUMERIC, args(n("2"), n("0.5")), "1.4142135623730950", ""},
		{pgoid.F_POWER_NUMERIC_NUMERIC, args(n("10.0"), n("-3")), "0.0010000000000000000", ""},
		{pgoid.F_NUMERIC_ABS, args(n("-1.50")), "1.50", ""},
		{pgoid.F_ABS_NUMERIC, args(n("-Infinity")), "Infinity", ""},
		// NaN and infinity
		{pgoid.F_NUMERIC_ADD, args(n("NaN"), n("1")), "NaN", ""},
		{pgoid.F_NUMERIC_MUL, args(n("Infinity"), n("-2")), "-Infinity", ""},
		{pgoid.F_NUMERIC_DIV, args(n("1"), n("Infinity")), "0", ""},
		{pgoid.F_NUMERIC_MOD, args(n("5"), n("Infinity")), "5", ""},
		{pgoid.F_NUMERIC_SUB, args(n("Infinity"), n("Infinity")), "NaN", ""},
		{pgoid.F_NUMERIC_MUL, args(n("Infinity"), n("0")), "NaN", ""},
		{pgoid.F_NUMERIC_DIV, args(n("Infinity"), n("0")), nil, "22012 division by zero"},
		{pgoid.F_NUMERIC_DIV, args(n("1"), n("0.0")), nil, "22012 division by zero"},
		{pgoid.F_NUMERIC_MOD, args(n("1"), n("0.00")), nil, "22012 division by zero"},
		{pgoid.F_NUMERIC_DIV_TRUNC, args(n("1"), n("0")), nil, "22012 division by zero"},
		{pgoid.F_NUMERIC_ADD, args(n("9999999999999999999999"), n("1")), "10000000000000000000000", ""},
		// round, trunc, ceil, floor, sign
		{pgoid.F_ROUND_NUMERIC, args(n("2.5")), "3", ""},
		{pgoid.F_ROUND_NUMERIC, args(n("-2.5")), "-3", ""},
		{pgoid.F_ROUND_NUMERIC, args(n("NaN")), "NaN", ""},
		{pgoid.F_ROUND_NUMERIC_INT4, args(n("1.995"), int64(2)), "2.00", ""},
		{pgoid.F_ROUND_NUMERIC_INT4, args(n("1234.5678"), int64(-2)), "1200", ""},
		{pgoid.F_ROUND_NUMERIC_INT4, args(n("1.5"), int64(5)), "1.50000", ""},
		{pgoid.F_ROUND_NUMERIC_INT4, args(n("1.5"), int64(-2147483648)), "0", ""},
		{pgoid.F_ROUND_NUMERIC_INT4, args(n("-Infinity"), int64(2)), "-Infinity", ""},
		{pgoid.F_TRUNC_NUMERIC, args(n("-1.99")), "-1", ""},
		{pgoid.F_TRUNC_NUMERIC_INT4, args(n("1.2345"), int64(2)), "1.23", ""},
		{pgoid.F_TRUNC_NUMERIC_INT4, args(n("1234.5"), int64(-2)), "1200", ""},
		{pgoid.F_TRUNC_NUMERIC_INT4, args(n("1.5"), int64(-5000)), "0", ""},
		{pgoid.F_CEIL_NUMERIC, args(n("-0.0001")), "0", ""},
		{pgoid.F_CEILING_NUMERIC, args(n("1.2")), "2", ""},
		{pgoid.F_FLOOR_NUMERIC, args(n("-1.2")), "-2", ""},
		{pgoid.F_FLOOR_NUMERIC, args(n("-1234.000")), "-1234", ""},
		{pgoid.F_SIGN_NUMERIC, args(n("-Infinity")), "-1", ""},
		{pgoid.F_SIGN_NUMERIC, args(n("0.0")), "0", ""},
		{pgoid.F_SIGN_NUMERIC, args(n("NaN")), "NaN", ""},
		// div, gcd, lcm, factorial, numeric_inc
		{pgoid.F_DIV, args(n("-7"), n("2")), "-3", ""},
		{pgoid.F_NUMERIC_DIV_TRUNC, args(n("Infinity"), n("2")), "Infinity", ""},
		{pgoid.F_GCD_NUMERIC_NUMERIC, args(n("1.5"), n("0.25")), "0.25", ""},
		{pgoid.F_GCD_NUMERIC_NUMERIC, args(n("Infinity"), n("1")), "NaN", ""},
		{pgoid.F_LCM_NUMERIC_NUMERIC, args(n("12.0"), n("18")), "36.0", ""},
		{pgoid.F_FACTORIAL, args(int64(20)), "2432902008176640000", ""},
		{pgoid.F_FACTORIAL, args(int64(-1)), nil, "22003 factorial of a negative number is undefined"},
		{pgoid.F_FACTORIAL, args(int64(32178)), nil, "22003 value overflows numeric format"},
		{pgoid.F_NUMERIC_INC, args(n("1.50")), "2.50", ""},
		{pgoid.F_NUMERIC_INC, args(n("-Infinity")), "-Infinity", ""},
		{pgoid.F_NUMERIC_INC, args(n("NaN")), "NaN", ""},
		// scale, min_scale, trim_scale, width_bucket
		{pgoid.F_SCALE, args(n("1.2345")), int64(4), ""},
		{pgoid.F_SCALE, args(n("-1.50")), int64(2), ""},
		{pgoid.F_SCALE, args(n("NaN")), nil, ""},
		{pgoid.F_MIN_SCALE, args(n("1.2300")), int64(2), ""},
		{pgoid.F_MIN_SCALE, args(n("Infinity")), nil, ""},
		{pgoid.F_TRIM_SCALE, args(n("100.00")), "100", ""},
		{pgoid.F_TRIM_SCALE, args(n("-5.500")), "-5.5", ""},
		{pgoid.F_WIDTH_BUCKET_NUMERIC_NUMERIC_NUMERIC_INT4, args(n("5.35"), n("0.024"), n("10.06"), int64(5)), int64(3), ""},
		{pgoid.F_WIDTH_BUCKET_NUMERIC_NUMERIC_NUMERIC_INT4, args(n("11"), n("10"), n("0"), int64(5)), int64(0), ""},
		{pgoid.F_WIDTH_BUCKET_NUMERIC_NUMERIC_NUMERIC_INT4, args(n("5"), n("0"), n("10"), int64(0)), nil, "2201G count must be greater than zero"},
		{pgoid.F_WIDTH_BUCKET_NUMERIC_NUMERIC_NUMERIC_INT4, args(n("NaN"), n("0"), n("10"), int64(5)), nil, "2201G operand, lower bound, and upper bound cannot be NaN"},
		// sqrt, exp, ln, log, power
		{pgoid.F_NUMERIC_SQRT, args(n("2")), "1.414213562373095", ""},
		{pgoid.F_SQRT_NUMERIC, args(n("123456789.123456789")), "11111.11106611111", ""},
		{pgoid.F_SQRT_NUMERIC, args(n("-1")), nil, "2201F cannot take square root of a negative number"},
		{pgoid.F_NUMERIC_EXP, args(n("1")), "2.7182818284590452", ""},
		{pgoid.F_EXP_NUMERIC, args(n("-Infinity")), "0", ""},
		{pgoid.F_EXP_NUMERIC, args(n("10000")), nil, "22003 value overflows numeric format"},
		{pgoid.F_NUMERIC_LN, args(n("2")), "0.6931471805599453", ""},
		{pgoid.F_LN_NUMERIC, args(n("1.0000001")), "0.00000009999999500000033", ""},
		{pgoid.F_LN_NUMERIC, args(n("0")), nil, "2201E cannot take logarithm of zero"},
		{pgoid.F_LN_NUMERIC, args(n("-1")), nil, "2201E cannot take logarithm of a negative number"},
		{pgoid.F_NUMERIC_LOG, args(n("2"), n("8")), "3.0000000000000000", ""},
		{pgoid.F_LOG_NUMERIC_NUMERIC, args(n("1.5"), n("3")), "2.7095112913514548", ""},
		{pgoid.F_LOG_NUMERIC_NUMERIC, args(n("1"), n("5")), nil, "22012 division by zero"},
		{pgoid.F_LOG_NUMERIC_NUMERIC, args(n("0"), n("5")), nil, "2201E cannot take logarithm of zero"},
		{pgoid.F_LOG_NUMERIC, args(n("100")), "2.0000000000000000", ""},
		{pgoid.F_LOG_NUMERIC, args(n("2.5")), "0.3979400086720376", ""},
		{pgoid.F_LOG_NUMERIC, args(n("Infinity")), "Infinity", ""},
		{pgoid.F_LOG10_NUMERIC, args(n("1000")), "3.0000000000000000", ""},
		{pgoid.F_LOG10_NUMERIC, args(n("0.001")), "-3.0000000000000000", ""},
		{pgoid.F_NUMERIC_POWER, args(n("1.1"), n("100")), "13780.612339822270", ""},
		{pgoid.F_NUMERIC_POWER, args(n("2"), n("100")), "1267650600228229401496703205376", ""},
		{pgoid.F_NUMERIC_POWER, args(n("-1"), n("Infinity")), "1", ""},
		{pgoid.F_NUMERIC_POWER, args(n("0"), n("-1")), nil, "2201F zero raised to a negative power is undefined"},
		{pgoid.F_NUMERIC_POWER, args(n("-8"), n("0.3333333333333333")), nil, "2201F a negative number raised to a non-integer power yields a complex result"},
		// comparisons: scale does not matter, NaN is the largest value
		{pgoid.F_NUMERIC_EQ, args(n("1.0"), n("1.00")), int64(1), ""},
		{pgoid.F_NUMERIC_EQ, args(n("NaN"), n("NaN")), int64(1), ""},
		{pgoid.F_NUMERIC_NE, args(n("1.5"), n("1.50")), int64(0), ""},
		{pgoid.F_NUMERIC_LT, args(n("Infinity"), n("NaN")), int64(1), ""},
		{pgoid.F_NUMERIC_LT, args(n("-1.5"), n("-1.4")), int64(1), ""},
		{pgoid.F_NUMERIC_LE, args(n("2"), n("2.0")), int64(1), ""},
		{pgoid.F_NUMERIC_GT, args(n("NaN"), n("Infinity")), int64(1), ""},
		{pgoid.F_NUMERIC_GE, args(n("1"), n("1.0001")), int64(0), ""},
		{pgoid.F_NUMERIC_CMP, args(n("1.5"), n("1.50")), int64(0), ""},
		{pgoid.F_NUMERIC_CMP, args(n("-Infinity"), n("-1e1000")), int64(-1), ""},
		{pgoid.F_NUMERIC_CMP, args(n("NaN"), n("Infinity")), int64(1), ""},
		// larger and smaller give the second argument on a tie (numeric.c:3617)
		{pgoid.F_NUMERIC_LARGER, args(n("1.0"), n("1.00")), "1.00", ""},
		{pgoid.F_NUMERIC_SMALLER, args(n("1.0"), n("1.00")), "1.00", ""},
		{pgoid.F_NUMERIC_LARGER, args(n("2"), n("1.5")), "2", ""},
		{pgoid.F_NUMERIC_SMALLER, args(n("2"), n("1.5")), "1.5", ""},
		{pgoid.F_NUMERIC_LARGER, args(n("NaN"), n("Infinity")), "NaN", ""},
		{pgoid.F_NUMERIC_SMALLER, args(n("NaN"), n("Infinity")), "Infinity", ""},
		// strict: a NULL argument gives NULL
		{pgoid.F_NUMERIC_ADD, args(n("1"), nil), nil, ""},
		{pgoid.F_LOG10_NUMERIC, args(nil), nil, ""},
		// a datum that is not a numeric is an internal error, not a panic
		{pgoid.F_NUMERIC_ADD, args(int64(1), n("1")), nil, "XX000 pgfunc: argument 1 is int64 1, not a numeric"},
		{pgoid.F_NUMERIC_ADD, args(n("abc"), n("1")), nil, "XX000 pgfunc: argument 1 is string abc, not a numeric"},
	})
}

// TestNumericLogNoContext: a call at run time is the inlined numeric_log, with no CONTEXT line
// (the analyzer adds one only when it folds the call; see analyze TestFoldSQLFunctionContext).
func TestNumericLogNoContext(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, oid := range []int32{pgoid.F_LOG_NUMERIC, pgoid.F_LOG10_NUMERIC} {
		_, _, err := ctx.Call(uint32(oid), 0, args("0"))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Message != "cannot take logarithm of zero" || pe.Where != "" {
			t.Errorf("function %d(0): %v, want an error without CONTEXT", oid, err)
		}
	}
}

func TestNumericCasts(t *testing.T) {
	n := func(s string) pgtypes.Datum { return s }
	runCases(t, []fcase{
		// casts.out: integer to numeric
		{pgoid.F_NUMERIC_INT2, args(int64(1)), "1", ""},
		{pgoid.F_NUMERIC_INT4, args(int64(-5)), "-5", ""},
		{pgoid.F_NUMERIC_INT8, args(int64(maxI8)), "9223372036854775807", ""},
		{pgoid.F_NUMERIC_INT8, args(int64(minI8)), "-9223372036854775808", ""},
		{pgoid.F_NUMERIC_INT4, args(int64(0)), "0", ""},
		// numeric to integer rounds half away from zero
		{pgoid.F_INT4_NUMERIC, args(n("1.5")), int64(2), ""},
		{pgoid.F_INT4_NUMERIC, args(n("2.5")), int64(3), ""},
		{pgoid.F_INT4_NUMERIC, args(n("-2.5")), int64(-3), ""},
		{pgoid.F_INT4_NUMERIC, args(n("-0.49")), int64(0), ""},
		{pgoid.F_INT2_NUMERIC, args(n("32767.4")), int64(maxI2), ""},
		{pgoid.F_INT2_NUMERIC, args(n("-32768.4")), int64(minI2), ""},
		{pgoid.F_INT4_NUMERIC, args(n("2147483647.4")), int64(maxI4), ""},
		{pgoid.F_INT4_NUMERIC, args(n("-2147483648.4")), int64(minI4), ""},
		{pgoid.F_INT8_NUMERIC, args(n("9223372036854775807.4")), int64(maxI8), ""},
		{pgoid.F_INT8_NUMERIC, args(n("-9223372036854775808.4")), int64(minI8), ""},
		{pgoid.F_INT4_NUMERIC, args(n("1000")), int64(1000), ""},
		{pgoid.F_INT2_NUMERIC, args(n("100.00")), int64(100), ""},
		{pgoid.F_INT2_NUMERIC, args(n("32767.5")), nil, errI2},
		{pgoid.F_INT2_NUMERIC, args(n("-32768.5")), nil, errI2},
		{pgoid.F_INT2_NUMERIC, args(n("32768")), nil, errI2},
		{pgoid.F_INT4_NUMERIC, args(n("2147483647.5")), nil, errI4},
		{pgoid.F_INT4_NUMERIC, args(n("-2147483648.5")), nil, errI4},
		{pgoid.F_INT8_NUMERIC, args(n("9223372036854775807.5")), nil, errI8},
		{pgoid.F_INT8_NUMERIC, args(n("-9223372036854775808.5")), nil, errI8},
		{pgoid.F_INT8_NUMERIC, args(n("1e30")), nil, errI8},
		{pgoid.F_INT8_NUMERIC, args(n("1000000000000000000000000000000")), nil, errI8},
		{pgoid.F_INT2_NUMERIC, args(n("NaN")), nil, "0A000 cannot convert NaN to smallint"},
		{pgoid.F_INT4_NUMERIC, args(n("NaN")), nil, "0A000 cannot convert NaN to integer"},
		{pgoid.F_INT8_NUMERIC, args(n("NaN")), nil, "0A000 cannot convert NaN to bigint"},
		{pgoid.F_INT2_NUMERIC, args(n("Infinity")), nil, "0A000 cannot convert infinity to smallint"},
		{pgoid.F_INT4_NUMERIC, args(n("Infinity")), nil, "0A000 cannot convert infinity to integer"},
		{pgoid.F_INT8_NUMERIC, args(n("-Infinity")), nil, "0A000 cannot convert infinity to bigint"},
		// float to numeric: 15 significant digits for float8, 6 for float4
		{pgoid.F_NUMERIC_FLOAT8, args(1.5), "1.5", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(0.1), "0.1", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(1e15), "1000000000000000", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(123456789.123456789), "123456789.123457", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(1e-5), "0.00001", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(1e20), "100000000000000000000", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(0.0), "0", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(negZero), "0", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(-2.5), "-2.5", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(100.0), "100", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(1e308), "1" + zeros(308), ""},
		{pgoid.F_NUMERIC_FLOAT4, args(f4(0.1)), "0.1", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(f4(16777216)), "16777200", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(f4(1.23456789)), "1.23457", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(f4(1e-5)), "0.00001", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(f4(-0.1)), "-0.1", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(f4(3.4028235e38)), "340282000000000000000000000000000000000", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(nan), "NaN", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(inf), "Infinity", ""},
		{pgoid.F_NUMERIC_FLOAT8, args(ninf), "-Infinity", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(nan), "NaN", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(inf), "Infinity", ""},
		{pgoid.F_NUMERIC_FLOAT4, args(ninf), "-Infinity", ""},
		// numeric to float
		{pgoid.F_FLOAT8_NUMERIC, args(n("1.5")), 1.5, ""},
		{pgoid.F_FLOAT8_NUMERIC, args(n("0.1")), 0.1, ""},
		{pgoid.F_FLOAT8_NUMERIC, args(n("100000000000000000000")), 1e20, ""},
		{pgoid.F_FLOAT8_NUMERIC, args(n("123456789.123456789")), 123456789.12345679, ""},
		{pgoid.F_FLOAT4_NUMERIC, args(n("0.1")), float64(float32(0.1)), ""},
		{pgoid.F_FLOAT4_NUMERIC, args(n("16777217")), 16777216.0, ""},
		{pgoid.F_FLOAT8_NUMERIC, args(n("NaN")), "NaN", ""},
		{pgoid.F_FLOAT8_NUMERIC, args(n("Infinity")), inf, ""},
		{pgoid.F_FLOAT8_NUMERIC, args(n("-Infinity")), ninf, ""},
		{pgoid.F_FLOAT4_NUMERIC, args(n("NaN")), "NaN", ""},
		{pgoid.F_FLOAT4_NUMERIC, args(n("Infinity")), inf, ""},
		{pgoid.F_FLOAT4_NUMERIC, args(n("-Infinity")), ninf, ""},
		// the error quotes the text of the numeric, not the literal
		{pgoid.F_FLOAT4_NUMERIC, args(n("1" + zeros(39))), nil, `22003 "1` + zeros(39) + `" is out of range for type real`},
		{pgoid.F_FLOAT4_NUMERIC, args(n("-1" + zeros(39))), nil, `22003 "-1` + zeros(39) + `" is out of range for type real`},
		{pgoid.F_FLOAT8_NUMERIC, args(n("1" + zeros(400))), nil, `22003 "1` + zeros(400) + `" is out of range for type double precision`},
		{pgoid.F_FLOAT8_NUMERIC, args(n("0." + zeros(399) + "1")), nil, `22003 "0.` + zeros(399) + `1" is out of range for type double precision`},
		// numeric(numeric, int4): typmod (10,2) is 10<<16|2 + 4
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("1.555"), int64(10<<16|2+4)), "1.56", ""},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("1.5"), int64(10<<16|2+4)), "1.50", ""},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("NaN"), int64(10<<16|2+4)), "NaN", ""},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("1234"), int64(5<<16|(-1&0x7ff)+4)), "1230", ""},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("1.5"), int64(-1)), "1.5", ""},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("100000000"), int64(10<<16|2+4)), nil, "22003 numeric field overflow"},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("Infinity"), int64(10<<16|2+4)), nil, "22003 numeric field overflow"},
		{pgoid.F_NUMERIC_NUMERIC_INT4, args(n("Infinity"), int64(-1)), "Infinity", ""},
	})

	// numeric_send is the binary form of the codec: ndigits 1, weight 0, sign 0, dscale 2, digit 150
	runCases(t, []fcase{
		{pgoid.F_NUMERIC_SEND, args(n("1.50")), []byte{0, 2, 0, 0, 0, 0, 0, 2, 0, 1, 0x13, 0x88}, ""},
	})
}

func zeros(n int) string { return string(bytes.Repeat([]byte{'0'}, n)) }

// TestNumericDetail: the DETAIL of numeric field overflow is the one of apply_typmod.
func TestNumericDetail(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		val    string
		typmod int64
		detail string
	}{
		{"100000000", 10<<16 | 2 + 4, "A field with precision 10, scale 2 must round to an absolute value less than 10^8."},
		{"1.5", 1<<16 | 1 + 4, "A field with precision 1, scale 1 must round to an absolute value less than 1."},
		{"Infinity", 5<<16 + 4, "A field with precision 5, scale 0 cannot hold an infinite value."},
	} {
		_, _, err := ctx.Call(pgoid.F_NUMERIC_NUMERIC_INT4, 0, args(c.val, c.typmod))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Detail != c.detail {
			t.Errorf("%s: %v, want DETAIL %q", c.val, err, c.detail)
		}
	}
}

// TestHelperNumericKey: helper -20 gives the sort key as a BLOB, NULL for NULL, and the byte order
// of the keys is the order of pgnum.Cmp.
func TestHelperNumericKey(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	key := func(s pgtypes.Datum) []byte {
		t.Helper()
		d, err := pgfunc.Helper(ctx, pgfunc.HelperNumericKey, args(s))
		b, ok := d.([]byte)
		if err != nil || !ok {
			t.Fatalf("key(%v) = %#v, %v", s, d, err)
		}
		return b
	}
	if d, err := pgfunc.Helper(ctx, -20, args(nil)); d != nil || err != nil {
		t.Errorf("key(NULL) = %v, %v", d, err)
	}
	if !bytes.Equal(key("1.0"), key("1.00")) || !bytes.Equal(key("0"), key("0.000")) {
		t.Error("values of different scale have different keys")
	}
	vals := []string{"-Infinity", "-1e100", "-1.5", "-1.0001", "-1", "-0.0001", "0", "1e-20", "1", "1.0001", "1.5", "9999.9999", "10000", "1e100", "Infinity", "NaN"}
	for i := range vals {
		for j := range vals {
			a, _ := pgnum.Parse(vals[i])
			b, _ := pgnum.Parse(vals[j])
			if got, want := bytes.Compare(key(vals[i]), key(vals[j])), pgnum.Cmp(a, b); got != want {
				t.Errorf("compare(key(%s), key(%s)) = %d, Cmp = %d", vals[i], vals[j], got, want)
			}
		}
	}
	for _, c := range []struct {
		a    []pgtypes.Datum
		want string
	}{
		{args(int64(1)), "XX000 pgfunc: argument 1 is int64 1, not a numeric"},
		{args("x"), "XX000 pgfunc: argument 1 is string x, not a numeric"},
		{args(), "XX000 helper -20 takes one numeric"},
	} {
		_, err := pgfunc.Helper(ctx, -20, c.a)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.want {
			t.Errorf("helper -20(%v) = %v, want %s", c.a, err, c.want)
		}
	}
}

// TestHelperGreatestLeastNumeric: GREATEST and LEAST compare numerics by key; of equal values the
// first stays.
func TestHelperGreatestLeastNumeric(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		id   int64
		vals []pgtypes.Datum
		want pgtypes.Datum
	}{
		{pgfunc.HelperGreatest, args("1.5", "10", "9.99"), "10"},
		{pgfunc.HelperLeast, args("1.5", "10", "-9.99"), "-9.99"},
		{pgfunc.HelperGreatest, args("1.0", "1.00", "0.5"), "1.0"},
		{pgfunc.HelperLeast, args("1.00", "1.0"), "1.00"},
		{pgfunc.HelperGreatest, args("Infinity", "NaN", "1"), "NaN"},
		{pgfunc.HelperLeast, args("NaN", "-Infinity", nil), "-Infinity"},
		{pgfunc.HelperGreatest, args(nil, nil), nil},
	} {
		got, err := pgfunc.Helper(ctx, c.id, append(args(int64(pgoid.NUMERICOID)), c.vals...))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("helper %d%v = %#v, %v; want %#v", c.id, c.vals, got, err, c.want)
		}
	}
}
