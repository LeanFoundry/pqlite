package pgfunc_test

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The values come from tests/golden/types/float/math.out (marked "golden"), which a PostgreSQL 18.7
// on Debian 12 (glibc 2.36) wrote, and from the C code of float.c that each group names.

const (
	errRange  = "22003 input is out of range"
	errWidthN = "2201G count must be greater than zero"
)

func TestFloatRounding(t *testing.T) {
	negZero := math.Copysign(0, -1)
	runCases(t, []fcase{
		{pgoid.F_ROUND_FLOAT8, args(2.5), 2.0, ""}, // golden: round(2.5), round(-2.5), round(0.5) are 2, -2, 0
		{pgoid.F_ROUND_FLOAT8, args(-2.5), -2.0, ""},
		{pgoid.F_ROUND_FLOAT8, args(0.5), 0.0, ""},
		{pgoid.F_DROUND, args(3.5), 4.0, ""},
		{pgoid.F_ROUND_FLOAT8, args(inf), inf, ""},
		{pgoid.F_TRUNC_FLOAT8, args(-2.7), -2.0, ""}, // golden
		{pgoid.F_DTRUNC, args(2.7), 2.0, ""},
		{pgoid.F_TRUNC_FLOAT8, args(nan), nan, ""}, // golden
		{pgoid.F_FLOOR_FLOAT8, args(-2.5), -3.0, ""},
		{pgoid.F_FLOOR_FLOAT8, args(ninf), ninf, ""}, // golden
		{pgoid.F_CEIL_FLOAT8, args(-2.5), -2.0, ""},
		{pgoid.F_CEILING_FLOAT8, args(2.1), 3.0, ""},
		{pgoid.F_SIGN_FLOAT8, args(-3.0), -1.0, ""},
		{pgoid.F_SIGN_FLOAT8, args(0.0), 0.0, ""},
		{pgoid.F_SIGN_FLOAT8, args(nan), 0.0, ""}, // golden: sign('NaN') is 0
		{pgoid.F_SIGN_FLOAT8, args(ninf), -1.0, ""},
	})
	// A result of -0 keeps its sign (golden: round(-0.4) and ceil(-0.4) print -0), and sign(-0) is +0.
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		oid  int32
		a    float64
		want float64
	}{{pgoid.F_ROUND_FLOAT8, -0.4, negZero}, {pgoid.F_CEIL_FLOAT8, -0.4, negZero}, {pgoid.F_TRUNC_FLOAT8, -0.4, negZero}, {pgoid.F_SIGN_FLOAT8, negZero, 0}} {
		got, _, err := ctx.Call(uint32(c.oid), 0, args(c.a))
		if err != nil || math.Float64bits(got.(float64)) != math.Float64bits(c.want) {
			t.Errorf("function %d(%v) = %v, %v; want %v", c.oid, c.a, got, err, c.want)
		}
	}
}

func TestFloatTrigonometry(t *testing.T) {
	runCases(t, []fcase{
		// golden: sin, cos, tan, cot of 1
		{pgoid.F_SIN, args(1.0), 0.8414709848078965, ""},
		{pgoid.F_COS, args(1.0), 0.5403023058681398, ""},
		{pgoid.F_TAN, args(1.0), 1.5574077246549023, ""},
		{pgoid.F_COT, args(1.0), 0.6420926159343306, ""},
		// golden: asin(0.5), acos(0.5), atan(1), atan2(1, -1)
		{pgoid.F_ASIN, args(0.5), 0.5235987755982989, ""},
		{pgoid.F_ACOS, args(0.5), 1.0471975511965979, ""},
		{pgoid.F_ATAN, args(1.0), 0.7853981633974483, ""},
		{pgoid.F_ATAN2, args(1.0, -1.0), 2.356194490192345, ""},
		{pgoid.F_ATAN, args(inf), 1.5707963267948966, ""}, // golden
		{pgoid.F_ASIN, args(1.0), math.Pi / 2, ""},
		{pgoid.F_ACOS, args(-1.0), math.Pi, ""},
		{pgoid.F_ATAN2, args(0.0, -1.0), math.Pi, ""},
		{pgoid.F_ATAN2, args(inf, ninf), 3 * math.Pi / 4, ""},
		{pgoid.F_COS, args(0.0), 1.0, ""},
		{pgoid.F_TAN, args(0.0), 0.0, ""},
		{pgoid.F_COT, args(0.0), inf, ""}, // cot(0) is Infinity, not an error (float.c:1927)
		// NaN gives NaN (golden: acos('NaN'), atan2('NaN', 1))
		{pgoid.F_SIN, args(nan), nan, ""},
		{pgoid.F_COT, args(nan), nan, ""},
		{pgoid.F_ACOS, args(nan), nan, ""},
		{pgoid.F_ATAN2, args(nan, 1.0), nan, ""},
		{pgoid.F_ATAN2, args(1.0, nan), nan, ""},
		// An infinite argument of sin, cos, tan and cot is out of range (golden: sin('Infinity')),
		// and so is one outside [-1, 1] of asin and acos (golden: asin(2)).
		{pgoid.F_SIN, args(inf), nil, errRange},
		{pgoid.F_COS, args(ninf), nil, errRange},
		{pgoid.F_TAN, args(inf), nil, errRange},
		{pgoid.F_COT, args(inf), nil, errRange},
		{pgoid.F_ASIN, args(2.0), nil, errRange},
		{pgoid.F_ACOS, args(-1.5), nil, errRange},
		// pi, degrees, radians (golden)
		{pgoid.F_PI, args(), math.Pi, ""},
		{pgoid.F_DEGREES, args(math.Pi), 180.0, ""},
		{pgoid.F_RADIANS, args(180.0), math.Pi, ""},
		{pgoid.F_DEGREES, args(1.25), 71.6197243913529, ""}, // golden: degrees(x) of the m table
		{pgoid.F_DEGREES, args(-7.5), -429.7183463481174, ""},
		{pgoid.F_DEGREES, args(math.MaxFloat64), nil, errOvf},
		{pgoid.F_RADIANS, args(inf), inf, ""},
	})
}

func TestFloatDegrees(t *testing.T) {
	// golden: x, sind(x), cosd(x), tand(x), cotd(x) at the special angles
	for _, r := range []struct{ x, sin, cos, tan, cot float64 }{
		{-45, -0.7071067811865475, 0.7071067811865475, -1, -1},
		{0, 0, 1, 0, inf},
		{30, 0.5, 0.8660254037844387, 0.5773502691896257, 1.7320508075688774},
		{45, 0.7071067811865475, 0.7071067811865475, 1, 1},
		{60, 0.8660254037844387, 0.5, 1.7320508075688774, 0.5773502691896257},
		{90, 1, 0, inf, 0},
		{135, 0.7071067811865475, -0.7071067811865475, -1, -1},
		{180, 0, -1, 0, ninf},
		{210, -0.5, -0.8660254037844387, 0.5773502691896257, 1.7320508075688774},
		{270, -1, 0, ninf, 0},
		{300, -0.8660254037844387, 0.5, -1.7320508075688774, -0.5773502691896257},
		{360, 0, 1, 0, inf},
		{720, 0, 1, 0, inf},
	} {
		runCases(t, []fcase{
			{pgoid.F_SIND, args(r.x), r.sin, ""},
			{pgoid.F_COSD, args(r.x), r.cos, ""},
			{pgoid.F_TAND, args(r.x), r.tan, ""},
			{pgoid.F_COTD, args(r.x), r.cot, ""},
		})
	}
	// tand and cotd return +0, never -0, where the result is zero (float.c:2401, 2539); the
	// others return what the formula gives.
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		oid int32
		x   float64
	}{{pgoid.F_TAND, 180}, {pgoid.F_TAND, -180}, {pgoid.F_COTD, 270}, {pgoid.F_COTD, -90}} {
		got, _, err := ctx.Call(uint32(c.oid), 0, args(c.x))
		if err != nil || math.Signbit(got.(float64)) {
			t.Errorf("function %d(%v) = %v, %v; want +0", c.oid, c.x, got, err)
		}
	}
	runCases(t, []fcase{
		// golden: asind, acosd, atand at -1, -0.5, 0, 0.5, 1
		{pgoid.F_ASIND, args(-1.0), -90.0, ""},
		{pgoid.F_ASIND, args(-0.5), -30.0, ""},
		{pgoid.F_ASIND, args(0.5), 30.0, ""},
		{pgoid.F_ASIND, args(1.0), 90.0, ""},
		{pgoid.F_ACOSD, args(-1.0), 180.0, ""},
		{pgoid.F_ACOSD, args(-0.5), 120.0, ""},
		{pgoid.F_ACOSD, args(0.0), 90.0, ""},
		{pgoid.F_ACOSD, args(0.5), 60.0, ""},
		{pgoid.F_ACOSD, args(1.0), 0.0, ""},
		{pgoid.F_ATAND, args(-1.0), -45.0, ""},
		{pgoid.F_ATAND, args(-0.5), -26.565051177077986, ""},
		{pgoid.F_ATAND, args(0.5), 26.565051177077986, ""},
		{pgoid.F_ATAND, args(1.0), 45.0, ""},
		// golden: atan2d(1, 1), atan2d(-1, 0), atan2d(0, -1), atand('Infinity')
		{pgoid.F_ATAN2D, args(1.0, 1.0), 45.0, ""},
		{pgoid.F_ATAN2D, args(-1.0, 0.0), -90.0, ""},
		{pgoid.F_ATAN2D, args(0.0, -1.0), 180.0, ""},
		{pgoid.F_ATAND, args(inf), 90.0, ""},
		{pgoid.F_ATAN2D, args(nan, 1.0), nan, ""},
		{pgoid.F_SIND, args(nan), nan, ""},
		{pgoid.F_ASIND, args(nan), nan, ""},
		{pgoid.F_ATAND, args(nan), nan, ""},
		// golden: sind('Infinity') and acosd(1.5) are out of range
		{pgoid.F_SIND, args(inf), nil, errRange},
		{pgoid.F_COSD, args(ninf), nil, errRange},
		{pgoid.F_TAND, args(inf), nil, errRange},
		{pgoid.F_COTD, args(inf), nil, errRange},
		{pgoid.F_ACOSD, args(1.5), nil, errRange},
		{pgoid.F_ASIND, args(-1.5), nil, errRange},
	})
}

func TestFloatHyperbolicErfGamma(t *testing.T) {
	runCases(t, []fcase{
		// golden: sinh, cosh, tanh, asinh, acosh, atanh
		{pgoid.F_SINH, args(1.0), 1.1752011936438014, ""},
		{pgoid.F_COSH, args(1.0), 1.5430806348152437, ""},
		{pgoid.F_TANH, args(1.0), 0.7615941559557649, ""},
		{pgoid.F_ASINH, args(1.0), 0.881373587019543, ""},
		{pgoid.F_ACOSH, args(2.0), 1.3169578969248166, ""},
		{pgoid.F_ATANH, args(0.5), 0.5493061443340548, ""},
		{pgoid.F_SINH, args(inf), inf, ""}, // golden
		{pgoid.F_COSH, args(ninf), inf, ""},
		{pgoid.F_TANH, args(inf), 1.0, ""},
		{pgoid.F_ASINH, args(ninf), ninf, ""},
		{pgoid.F_ACOSH, args(inf), inf, ""},
		{pgoid.F_COSH, args(1000.0), inf, ""}, // golden: overflow is Infinity, no error
		{pgoid.F_SINH, args(-1000.0), ninf, ""},
		{pgoid.F_SINH, args(nan), nan, ""},
		{pgoid.F_ACOSH, args(nan), nan, ""},
		{pgoid.F_ATANH, args(nan), nan, ""},
		{pgoid.F_ACOSH, args(0.5), nil, errRange}, // golden
		{pgoid.F_ATANH, args(1.0), inf, ""},       // golden
		{pgoid.F_ATANH, args(-1.0), ninf, ""},
		{pgoid.F_ATANH, args(2.0), nil, errRange}, // golden
		// golden: erf, erfc
		{pgoid.F_ERF, args(0.5), 0.5204998778130465, ""},
		{pgoid.F_ERFC, args(0.5), 0.4795001221869535, ""},
		{pgoid.F_ERF, args(inf), 1.0, ""},
		{pgoid.F_ERFC, args(ninf), 2.0, ""},
		{pgoid.F_ERF, args(nan), nan, ""},
		// golden: gamma(5), gamma(0.5), lgamma(100), lgamma(-0.5)
		{pgoid.F_GAMMA, args(5.0), 24.0, ""},
		{pgoid.F_GAMMA, args(0.5), 1.772453850905516, ""},
		{pgoid.F_LGAMMA, args(100.0), 359.13420536957545, ""},
		{pgoid.F_LGAMMA, args(-0.5), 1.2655121234846454, ""},
		{pgoid.F_GAMMA, args(inf), inf, ""},
		{pgoid.F_GAMMA, args(nan), nan, ""},
		{pgoid.F_LGAMMA, args(inf), inf, ""},
		{pgoid.F_LGAMMA, args(ninf), inf, ""},
		{pgoid.F_LGAMMA, args(1.0), 0.0, ""},
		{pgoid.F_LGAMMA, args(2.0), 0.0, ""},
		// golden: gamma(-Infinity), gamma(0), gamma(-1), gamma(200) and lgamma(1e308) overflow; so
		// do lgamma(0) and lgamma(-1), the poles
		{pgoid.F_GAMMA, args(ninf), nil, errOvf},
		{pgoid.F_GAMMA, args(0.0), nil, errOvf},
		{pgoid.F_GAMMA, args(-1.0), nil, errOvf},
		{pgoid.F_GAMMA, args(200.0), nil, errOvf},
		{pgoid.F_GAMMA, args(-200.5), nil, errUdf},
		{pgoid.F_LGAMMA, args(1e308), nil, errOvf},
		{pgoid.F_LGAMMA, args(0.0), nil, errOvf},
		{pgoid.F_LGAMMA, args(-1.0), nil, errOvf},
	})
}

func TestFloatWidthBucket(t *testing.T) {
	const oid = pgoid.F_WIDTH_BUCKET_FLOAT8_FLOAT8_FLOAT8_INT4
	runCases(t, []fcase{
		// golden: 5.5, -1, 10 over (0, 10) in 5 buckets, and 5 over (10, 0) in 4
		{oid, args(5.5, 0.0, 10.0, int64(5)), int64(3), ""},
		{oid, args(-1.0, 0.0, 10.0, int64(5)), int64(0), ""},
		{oid, args(10.0, 0.0, 10.0, int64(5)), int64(6), ""},
		{oid, args(5.0, 10.0, 0.0, int64(4)), int64(3), ""},
		{oid, args(11.0, 10.0, 0.0, int64(4)), int64(0), ""},
		{oid, args(0.0, 10.0, 0.0, int64(4)), int64(5), ""},
		{oid, args(inf, 0.0, 10.0, int64(5)), int64(6), ""}, // the operand may be infinite
		{oid, args(ninf, 0.0, 10.0, int64(5)), int64(0), ""},
		{oid, args(0.0, 0.0, 10.0, int64(5)), int64(1), ""},
		{oid, args(math.Nextafter(10, 0), 0.0, 10.0, int64(5)), int64(5), ""},
		// The span of the bounds overflows: 0 is in the middle.
		{oid, args(0.0, -math.MaxFloat64, math.MaxFloat64, int64(4)), int64(3), ""},
		{oid, args(1.0, 0.0, 10.0, int64(math.MaxInt32)), int64(214748365), ""},
		{oid, args(10.0, 0.0, 10.0, int64(math.MaxInt32)), nil, "22003 integer out of range"},
		{oid, args(1.0, 0.0, 10.0, int64(0)), nil, errWidthN}, // golden
		{oid, args(1.0, 0.0, 10.0, int64(-1)), nil, errWidthN},
		{oid, args(nan, 0.0, 10.0, int64(5)), nil, "2201G operand, lower bound, and upper bound cannot be NaN"}, // golden
		{oid, args(1.0, nan, 10.0, int64(5)), nil, "2201G operand, lower bound, and upper bound cannot be NaN"},
		{oid, args(1.0, 0.0, inf, int64(5)), nil, "2201G lower and upper bounds must be finite"},
		{oid, args(1.0, 2.0, 2.0, int64(5)), nil, "2201G lower bound cannot equal upper bound"},
		{oid, args(nil, 0.0, 10.0, int64(5)), nil, ""},
	})
}
