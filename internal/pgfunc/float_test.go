package pgfunc_test

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// f4 is a float4 Datum: a float64 that is a float32 value.
func f4(v float64) pgtypes.Datum { return float64(float32(v)) }

const (
	nan    = "NaN" // the stored NaN
	errOvf = "22003 value out of range: overflow"
	errUdf = "22003 value out of range: underflow"
)

var inf, ninf = math.Inf(1), math.Inf(-1)

// The expected values follow float.c and float.h of PostgreSQL 18.7: float4_pl, float8_eq and the
// other comparisons (float.h:260-), dpow (float.c:1489), dtof (float.c:1195), dtoi4 (float.c:1214);
// the cases of types/float/casts.out and types/int/casts.out are marked.

func TestFloatComparisons(t *testing.T) {
	// The operators in the order eq, ne, lt, le, gt, ge. NaN equals itself and is above every
	// number including Infinity; -0 equals 0.
	type row struct {
		a, b pgtypes.Datum
		want [6]int64
	}
	rows := []row{
		{1.0, 2.0, [6]int64{0, 1, 1, 1, 0, 0}},
		{2.0, 2.0, [6]int64{1, 0, 0, 1, 0, 1}},
		{2.0, 1.0, [6]int64{0, 1, 0, 0, 1, 1}},
		{nan, nan, [6]int64{1, 0, 0, 1, 0, 1}},
		{nan, 1.0, [6]int64{0, 1, 0, 0, 1, 1}},
		{1.0, nan, [6]int64{0, 1, 1, 1, 0, 0}},
		{math.Copysign(0, -1), 0.0, [6]int64{1, 0, 0, 1, 0, 1}}, // types/float/casts.out: '-0' = 0, not '-0' < 0
		{inf, nan, [6]int64{0, 1, 1, 1, 0, 0}},
		{nan, inf, [6]int64{0, 1, 0, 0, 1, 1}},
	}
	families := [][6]int32{
		{pgoid.F_FLOAT4EQ, pgoid.F_FLOAT4NE, pgoid.F_FLOAT4LT, pgoid.F_FLOAT4LE, pgoid.F_FLOAT4GT, pgoid.F_FLOAT4GE},
		{pgoid.F_FLOAT8EQ, pgoid.F_FLOAT8NE, pgoid.F_FLOAT8LT, pgoid.F_FLOAT8LE, pgoid.F_FLOAT8GT, pgoid.F_FLOAT8GE},
	}
	var cases []fcase
	for _, oids := range families {
		for op, oid := range oids {
			for _, r := range rows {
				cases = append(cases, fcase{oid, args(r.a, r.b), r.want[op], ""})
			}
			cases = append(cases, fcase{oid, args(nil, 1.0), nil, ""})
		}
	}
	cases = append(cases,
		// float48eq and float84eq widen the float4: 1.1::float4 = 1.1::float8 is false, 1.5 = 1.5 true
		// (types/float/casts.out)
		fcase{pgoid.F_FLOAT48EQ, args(f4(1.1), 1.1), int64(0), ""},
		fcase{pgoid.F_FLOAT48EQ, args(f4(1.5), 1.5), int64(1), ""},
		fcase{pgoid.F_FLOAT84EQ, args(1.1, f4(1.1)), int64(0), ""},
		fcase{pgoid.F_FLOAT84EQ, args(1.5, f4(1.5)), int64(1), ""},
		fcase{pgoid.F_FLOAT84LT, args(1.0, f4(2.0)), int64(1), ""},
		fcase{pgoid.F_FLOAT84LT, args(nan, f4(2.0)), int64(0), ""},
		fcase{pgoid.F_FLOAT84LT, args(2.0, nan), int64(1), ""},
	)
	runCases(t, cases)
}

func TestFloatArithmetic(t *testing.T) {
	const maxF4 = math.MaxFloat32
	runCases(t, []fcase{
		{pgoid.F_FLOAT8PL, args(1.5, 2.0), 3.5, ""},
		{pgoid.F_FLOAT8PL, args(inf, 1.0), inf, ""}, // an infinite input is not an overflow
		{pgoid.F_FLOAT8PL, args(inf, ninf), nan, ""},
		{pgoid.F_FLOAT8PL, args(nan, 1.0), nan, ""},
		{pgoid.F_FLOAT8PL, args(math.MaxFloat64, math.MaxFloat64), nil, errOvf},
		{pgoid.F_FLOAT4PL, args(f4(1.5), f4(2.5)), 4.0, ""},
		{pgoid.F_FLOAT4PL, args(f4(16777216), f4(1)), f4(16777216), ""}, // single precision: ties to even
		{pgoid.F_FLOAT4PL, args(f4(maxF4), f4(maxF4)), nil, errOvf},
		{pgoid.F_FLOAT4PL, args(inf, f4(1)), inf, ""},
		{pgoid.F_FLOAT4PL, args(nan, f4(1)), nan, ""},
		{pgoid.F_FLOAT48PL, args(f4(1.5), 2.5), 4.0, ""},
		{pgoid.F_FLOAT48PL, args(f4(maxF4), f4(maxF4)), 2 * maxF4, ""}, // float8 addition: no overflow
		{pgoid.F_FLOAT84PL, args(2.5, f4(1.5)), 4.0, ""},
		{pgoid.F_FLOAT84PL, args(math.MaxFloat64, math.MaxFloat64), nil, errOvf},
		{pgoid.F_FLOAT8PL, args(nil, 1.0), nil, ""},

		{pgoid.F_FLOAT8UM, args(1.5), -1.5, ""},
		{pgoid.F_FLOAT8UM, args(inf), ninf, ""},
		{pgoid.F_FLOAT8UM, args(nan), nan, ""},
		{pgoid.F_FLOAT4UM, args(f4(1.5)), -1.5, ""},
		{pgoid.F_FLOAT4UM, args(nan), nan, ""},
		{pgoid.F_FLOAT8ABS, args(-1.5), 1.5, ""},
		{pgoid.F_FLOAT8ABS, args(ninf), inf, ""},
		{pgoid.F_FLOAT8ABS, args(nan), nan, ""},
		{pgoid.F_FLOAT4ABS, args(f4(-1.5)), 1.5, ""},
		{pgoid.F_ABS_FLOAT8, args(-2.0), 2.0, ""},
		{pgoid.F_ABS_FLOAT4, args(f4(-2)), 2.0, ""},
	})
	// -0: the unary minus gives it and abs removes it, as -arg1 and fabs do.
	ctx := &pgfunc.Ctx{}
	for _, c := range []struct {
		oid    int32
		in     float64
		signed bool
	}{
		{pgoid.F_FLOAT8UM, 0, true}, {pgoid.F_FLOAT4UM, 0, true},
		{pgoid.F_FLOAT8ABS, math.Copysign(0, -1), false}, {pgoid.F_FLOAT4ABS, math.Copysign(0, -1), false},
	} {
		d, _, err := ctx.Call(uint32(c.oid), 0, args(c.in))
		if f, ok := d.(float64); err != nil || !ok || f != 0 || math.Signbit(f) != c.signed {
			t.Errorf("function %d(%v) = %#v, %v; want zero with sign %v", c.oid, c.in, d, err, c.signed)
		}
	}
}

func TestDpow(t *testing.T) {
	const (
		errZero = "2201F zero raised to a negative power is undefined"
		errCplx = "2201F a negative number raised to a non-integer power yields a complex result"
	)
	cases := []fcase{
		{pgoid.F_DPOW, args(2.0, 3.0), 8.0, ""},
		{pgoid.F_DPOW, args(2.0, -1.0), 0.5, ""},
		{pgoid.F_DPOW, args(0.0, 0.0), 1.0, ""},
		{pgoid.F_DPOW, args(-2.0, 3.0), -8.0, ""},
		{pgoid.F_POWER_FLOAT8_FLOAT8, args(2.0, 3.0), 8.0, ""},
		{pgoid.F_POW_FLOAT8_FLOAT8, args(2.0, 3.0), 8.0, ""},
		{pgoid.F_DPOW, args(0.0, -1.0), nil, errZero},
		{pgoid.F_DPOW, args(math.Copysign(0, -1), -1.0), nil, errZero}, // -0 == 0 in float.c:1489
		{pgoid.F_DPOW, args(-2.0, 0.5), nil, errCplx},
		// NaN: NaN ^ 0 = 1 and 1 ^ NaN = 1, every other case with a NaN is NaN
		{pgoid.F_DPOW, args(nan, 0.0), 1.0, ""},
		{pgoid.F_DPOW, args(nan, 1.0), nan, ""},
		{pgoid.F_DPOW, args(nan, nan), nan, ""},
		{pgoid.F_DPOW, args(1.0, nan), 1.0, ""},
		{pgoid.F_DPOW, args(2.0, nan), nan, ""},
		// infinite exponent
		{pgoid.F_DPOW, args(2.0, inf), inf, ""},
		{pgoid.F_DPOW, args(0.5, inf), 0.0, ""},
		{pgoid.F_DPOW, args(-1.0, inf), 1.0, ""},
		{pgoid.F_DPOW, args(2.0, ninf), 0.0, ""},
		{pgoid.F_DPOW, args(0.5, ninf), inf, ""},
		// infinite base
		{pgoid.F_DPOW, args(inf, 2.0), inf, ""},
		{pgoid.F_DPOW, args(inf, -2.0), 0.0, ""},
		{pgoid.F_DPOW, args(inf, 0.0), 1.0, ""},
		{pgoid.F_DPOW, args(ninf, 3.0), ninf, ""},
		{pgoid.F_DPOW, args(ninf, 2.0), inf, ""},
		{pgoid.F_DPOW, args(10.0, 400.0), nil, errOvf},
		{pgoid.F_DPOW, args(10.0, -400.0), nil, errUdf},
		{pgoid.F_DPOW, args(nil, 1.0), nil, ""},
	}
	runCases(t, cases)
	// -Inf ^ -3 is -0 and -Inf ^ -2 is +0.
	ctx := &pgfunc.Ctx{}
	for _, c := range []struct {
		y      float64
		signed bool
	}{{-3, true}, {-2, false}} {
		d, _, err := ctx.Call(pgoid.F_DPOW, 0, args(ninf, c.y))
		if f, ok := d.(float64); err != nil || !ok || f != 0 || math.Signbit(f) != c.signed {
			t.Errorf("dpow(-Infinity, %v) = %#v, %v; want zero with sign %v", c.y, d, err, c.signed)
		}
	}
}

// TestExpLog: results and errors recorded on PostgreSQL 18.7 (dexp float.c:1644, dlog1 1690,
// dlog10 1722).
func TestExpLog(t *testing.T) {
	const (
		errZero = "2201E cannot take logarithm of zero"
		errNeg  = "2201E cannot take logarithm of a negative number"
	)
	cases := []fcase{
		{pgoid.F_LN_FLOAT8, args(2.0), 0.6931471805599453, ""},
		{pgoid.F_DLOG1, args(10.0), 2.302585092994046, ""},
		{pgoid.F_LN_FLOAT8, args(1.0), 0.0, ""},
		{pgoid.F_LN_FLOAT8, args(5e-324), -744.4400719213812, ""},
		{pgoid.F_LN_FLOAT8, args(nan), nan, ""},
		{pgoid.F_LN_FLOAT8, args(inf), inf, ""},
		{pgoid.F_LN_FLOAT8, args(0.0), nil, errZero},
		{pgoid.F_LOG_FLOAT8, args(2.0), 0.3010299956639812, ""},
		{pgoid.F_LOG10_FLOAT8, args(1000.0), 3.0, ""},
		{pgoid.F_DLOG10, args(1e-300), -300.0, ""},
		{pgoid.F_LOG_FLOAT8, args(1e-310), -310.0, ""},
		{pgoid.F_LOG_FLOAT8, args(-1.0), nil, errNeg},
		{pgoid.F_EXP_FLOAT8, args(1.0), 2.718281828459045, ""},
		{pgoid.F_DEXP, args(0.5), 1.6487212707001282, ""},
		{pgoid.F_EXP_FLOAT8, args(inf), inf, ""},
		{pgoid.F_EXP_FLOAT8, args(ninf), 0.0, ""},
		{pgoid.F_EXP_FLOAT8, args(nan), nan, ""},
		{pgoid.F_EXP_FLOAT8, args(1000.0), nil, errOvf},
		{pgoid.F_EXP_FLOAT8, args(-1000.0), nil, errUdf},
		{pgoid.F_EXP_FLOAT8, args(nil), nil, ""},
	}
	runCases(t, cases)
}

// TestDtofNegativeZero: dtof keeps the sign of zero (float.c:1195); a table of values cannot show
// it, since -0 == 0.
func TestDtofNegativeZero(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	got, _, err := ctx.Call(pgoid.F_FLOAT4_FLOAT8, 0, args(math.Copysign(0, -1)))
	if f, ok := got.(float64); err != nil || !ok || f != 0 || !math.Signbit(f) {
		t.Errorf("float4(-0::float8) = %#v, %v; want -0", got, err)
	}
}

func TestFloatCasts(t *testing.T) {
	const (
		errI4 = "22003 integer out of range"
		errI2 = "22003 smallint out of range"
		errI8 = "22003 bigint out of range"
	)
	runCases(t, []fcase{
		// ftod: types/float/casts.out has 1.5::float4::float8, '-Infinity'::float4::float8
		{pgoid.F_FLOAT8_FLOAT4, args(1.5), 1.5, ""},
		{pgoid.F_FLOAT8_FLOAT4, args(ninf), ninf, ""},
		{pgoid.F_FLOAT8_FLOAT4, args(nan), nan, ""},
		{pgoid.F_FLOAT8_FLOAT4, args(f4(1.1)), float64(float32(1.1)), ""},
		// dtof: 1.5, NaN pass; 1e39::float8::float4 overflows, 1e-50 underflows, (-1e39) overflows
		{pgoid.F_FLOAT4_FLOAT8, args(1.5), 1.5, ""},
		{pgoid.F_FLOAT4_FLOAT8, args(nan), nan, ""},
		{pgoid.F_FLOAT4_FLOAT8, args(1e39), nil, errOvf},
		{pgoid.F_FLOAT4_FLOAT8, args(-1e39), nil, errOvf},
		{pgoid.F_FLOAT4_FLOAT8, args(1e-50), nil, errUdf},
		{pgoid.F_FLOAT4_FLOAT8, args(0.0), 0.0, ""},
		{pgoid.F_FLOAT4_FLOAT8, args(inf), inf, ""}, // infinity in, infinity out
		// float.c:1195: 1e-40 is a float4 subnormal, not an underflow; the largest float4 is not an overflow
		{pgoid.F_FLOAT4_FLOAT8, args(1e-40), float64(float32(1e-40)), ""},
		{pgoid.F_FLOAT4_FLOAT8, args(3.4028235e38), float64(math.MaxFloat32), ""},
		{pgoid.F_FLOAT4_FLOAT8, args(1.1), float64(float32(1.1)), ""},
		// i4tod, i2tod, i8tod, i4tof, i2tof, i8tof: 9007199254740993::int8::float8 is
		// 9.007199254740992e+15 and 16777217::int4::float4 is 1.6777216e+07 in casts.out
		{pgoid.F_FLOAT8_INT4, args(int64(7)), 7.0, ""},
		{pgoid.F_FLOAT8_INT2, args(int64(-7)), -7.0, ""},
		{pgoid.F_FLOAT8_INT8, args(int64(9007199254740993)), 9007199254740992.0, ""},
		{pgoid.F_FLOAT4_INT4, args(int64(16777217)), 16777216.0, ""},
		{pgoid.F_FLOAT4_INT2, args(int64(7)), 7.0, ""},
		{pgoid.F_FLOAT4_INT8, args(int64(16777217)), 16777216.0, ""},
		{pgoid.F_FLOAT4_INT8, args(int64(maxI8)), float64(float32(9.223372036854775807e18)), ""},
		// dtoi4 and ftoi4: round half to even (types/int/casts.out: 2.5 is 2, 3.5 is 4, -2.5 is -2),
		// then range
		{pgoid.F_INT4_FLOAT8, args(2.5), int64(2), ""},
		{pgoid.F_INT4_FLOAT8, args(3.5), int64(4), ""},
		{pgoid.F_INT4_FLOAT8, args(-2.5), int64(-2), ""},
		{pgoid.F_INT4_FLOAT8, args(2147483647.4), int64(maxI4), ""},
		{pgoid.F_INT4_FLOAT8, args(2147483647.5), nil, errI4}, // rounds to 2^31
		{pgoid.F_INT4_FLOAT8, args(-2147483648.5), int64(minI4), ""},
		{pgoid.F_INT4_FLOAT8, args(1e10), nil, errI4},
		{pgoid.F_INT4_FLOAT8, args(nan), nil, errI4},
		{pgoid.F_INT4_FLOAT8, args(inf), nil, errI4},
		{pgoid.F_INT4_FLOAT4, args(f4(2.5)), int64(2), ""},
		{pgoid.F_INT4_FLOAT4, args(nan), nil, errI4}, // 'NaN'::float4::int4
		{pgoid.F_INT4_FLOAT4, args(f4(2147483648)), nil, errI4},
		{pgoid.F_INT4_FLOAT4, args(f4(-2147483648)), int64(minI4), ""},
		// dtoi2 and ftoi2: 0.5::float4::int2 is 0, 40000::float4::int2 is out of range
		{pgoid.F_INT2_FLOAT8, args(32767.4), int64(maxI2), ""},
		{pgoid.F_INT2_FLOAT8, args(32768.0), nil, errI2},
		{pgoid.F_INT2_FLOAT8, args(-32768.5), int64(minI2), ""},
		{pgoid.F_INT2_FLOAT8, args(nan), nil, errI2},
		{pgoid.F_INT2_FLOAT4, args(f4(0.5)), int64(0), ""},
		{pgoid.F_INT2_FLOAT4, args(f4(40000)), nil, errI2},
		{pgoid.F_INT2_FLOAT4, args(f4(32767.5)), nil, errI2}, // rint rounds 32767.5 to 32768
		// dtoi8 and ftoi8: 'NaN', 'Infinity' and 1e19 are out of range (casts.out), 2.5::float8::int8 is 2
		{pgoid.F_INT8_FLOAT8, args(2.5), int64(2), ""},
		{pgoid.F_INT8_FLOAT8, args(nan), nil, errI8},
		{pgoid.F_INT8_FLOAT8, args(inf), nil, errI8},
		{pgoid.F_INT8_FLOAT8, args(1e19), nil, errI8},
		{pgoid.F_INT8_FLOAT8, args(9223372036854775807.0), nil, errI8}, // is 2^63
		{pgoid.F_INT8_FLOAT8, args(-9223372036854775808.0), int64(minI8), ""},
		{pgoid.F_INT8_FLOAT4, args(f4(2.5)), int64(2), ""},
		{pgoid.F_INT8_FLOAT4, args(f4(9.223372036854775807e18)), nil, errI8},
		{pgoid.F_INT8_FLOAT4, args(f4(-9.223372036854775808e18)), int64(minI8), ""},
		{pgoid.F_INT8_FLOAT4, args(nan), nil, errI8},
		{pgoid.F_FLOAT8_INT4, args(nil), nil, ""},
	})
}

func TestRandom(t *testing.T) {
	// drandom (pseudorandomfuncs.c:84): a float8 in [0, 1), a new one at each call.
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	seen := map[float64]bool{}
	for range 1000 {
		got, ok, err := ctx.Call(pgoid.F_RANDOM_, 0, nil)
		if !ok || err != nil {
			t.Fatalf("random() = %v, %v, %v", got, ok, err)
		}
		f, isFloat := got.(float64)
		if !isFloat || f < 0 || f >= 1 {
			t.Fatalf("random() = %#v; want a float8 in [0, 1)", got)
		}
		seen[f] = true
	}
	if len(seen) < 990 {
		t.Errorf("random() gave %d different values in 1000 calls", len(seen))
	}
}
