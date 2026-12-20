package pgfunc_test

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values follow float.c and float.h of PostgreSQL 18.7: float4_mi, float4_mul,
// float4_div and their float8 twins (float.h:157-257), float4up and float8up (float.c:612, 679),
// dsqrt and dcbrt (float.c:1446, 1470), float48mi and the other mixed operators (float.c:3871-3938).

const (
	errFDiv  = "22012 division by zero"
	errSqrtN = "2201F cannot take square root of a negative number"
)

func TestFloat8Operators(t *testing.T) {
	const maxF8 = math.MaxFloat64
	runCases(t, []fcase{
		// float8mi
		{pgoid.F_FLOAT8MI, args(3.5, 1.5), 2.0, ""},
		{pgoid.F_FLOAT8MI, args(0.0, 1.0), -1.0, ""},
		{pgoid.F_FLOAT8MI, args(inf, inf), nan, ""}, // an infinite input is not an overflow
		{pgoid.F_FLOAT8MI, args(inf, 1.0), inf, ""},
		{pgoid.F_FLOAT8MI, args(1.0, inf), ninf, ""},
		{pgoid.F_FLOAT8MI, args(nan, 1.0), nan, ""},
		{pgoid.F_FLOAT8MI, args(1.0, nan), nan, ""},
		{pgoid.F_FLOAT8MI, args(maxF8, -maxF8), nil, errOvf},
		{pgoid.F_FLOAT8MI, args(-maxF8, maxF8), nil, errOvf},
		{pgoid.F_FLOAT8MI, args(maxF8, maxF8), 0.0, ""},
		// float8mul
		{pgoid.F_FLOAT8MUL, args(2.0, 3.0), 6.0, ""},
		{pgoid.F_FLOAT8MUL, args(0.0, 1e308), 0.0, ""},
		{pgoid.F_FLOAT8MUL, args(1e-200, 0.0), 0.0, ""}, // a zero operand: not an underflow
		{pgoid.F_FLOAT8MUL, args(inf, 0.0), nan, ""},
		{pgoid.F_FLOAT8MUL, args(inf, 2.0), inf, ""},
		{pgoid.F_FLOAT8MUL, args(inf, -2.0), ninf, ""},
		{pgoid.F_FLOAT8MUL, args(inf, inf), inf, ""},
		{pgoid.F_FLOAT8MUL, args(nan, 0.0), nan, ""},
		{pgoid.F_FLOAT8MUL, args(nan, 2.0), nan, ""},
		{pgoid.F_FLOAT8MUL, args(maxF8, 2.0), nil, errOvf},
		{pgoid.F_FLOAT8MUL, args(-maxF8, 2.0), nil, errOvf},
		{pgoid.F_FLOAT8MUL, args(1e-200, 1e-200), nil, errUdf},
		{pgoid.F_FLOAT8MUL, args(5e-324, 0.5), nil, errUdf}, // 2.5e-324 rounds to 0
		// float8div
		{pgoid.F_FLOAT8DIV, args(7.0, 2.0), 3.5, ""},
		{pgoid.F_FLOAT8DIV, args(0.0, 5.0), 0.0, ""},
		{pgoid.F_FLOAT8DIV, args(1.0, 0.0), nil, errFDiv},
		{pgoid.F_FLOAT8DIV, args(0.0, 0.0), nil, errFDiv},
		{pgoid.F_FLOAT8DIV, args(1.0, math.Copysign(0, -1)), nil, errFDiv}, // -0 == 0
		{pgoid.F_FLOAT8DIV, args(inf, 0.0), nil, errFDiv},                  // only a NaN dividend skips the check
		{pgoid.F_FLOAT8DIV, args(nan, 0.0), nan, ""},
		{pgoid.F_FLOAT8DIV, args(nan, 1.0), nan, ""},
		{pgoid.F_FLOAT8DIV, args(1.0, nan), nan, ""},
		{pgoid.F_FLOAT8DIV, args(5.0, inf), 0.0, ""}, // an infinite divisor: not an underflow
		{pgoid.F_FLOAT8DIV, args(inf, 2.0), inf, ""},
		{pgoid.F_FLOAT8DIV, args(inf, inf), nan, ""},
		{pgoid.F_FLOAT8DIV, args(maxF8, 0.5), nil, errOvf},
		{pgoid.F_FLOAT8DIV, args(1e308, 1e-10), nil, errOvf},
		{pgoid.F_FLOAT8DIV, args(1e-300, 1e300), nil, errUdf},
		// float8up
		{pgoid.F_FLOAT8UP, args(1.5), 1.5, ""},
		{pgoid.F_FLOAT8UP, args(inf), inf, ""},
		{pgoid.F_FLOAT8UP, args(ninf), ninf, ""},
		{pgoid.F_FLOAT8UP, args(nan), nan, ""},
		{pgoid.F_FLOAT8UP, args(maxF8), maxF8, ""},
		// dsqrt, and sqrt(float8) which is dsqrt too
		{pgoid.F_DSQRT, args(4.0), 2.0, ""},
		{pgoid.F_DSQRT, args(2.0), 1.4142135623730951, ""},
		{pgoid.F_DSQRT, args(0.0), 0.0, ""},
		{pgoid.F_DSQRT, args(1.0), 1.0, ""},
		{pgoid.F_DSQRT, args(inf), inf, ""},
		{pgoid.F_DSQRT, args(nan), nan, ""},
		{pgoid.F_DSQRT, args(-1.0), nil, errSqrtN},
		{pgoid.F_DSQRT, args(ninf), nil, errSqrtN},
		{pgoid.F_DSQRT, args(-5e-324), nil, errSqrtN},
		{pgoid.F_SQRT_FLOAT8, args(9.0), 3.0, ""},
		{pgoid.F_SQRT_FLOAT8, args(-1.0), nil, errSqrtN},
		// dcbrt, and cbrt(float8): a negative argument is fine
		{pgoid.F_DCBRT, args(27.0), 3.0, ""},
		{pgoid.F_DCBRT, args(-27.0), -3.0, ""},
		{pgoid.F_DCBRT, args(8.0), 2.0, ""},
		{pgoid.F_DCBRT, args(-8.0), -2.0, ""},
		{pgoid.F_DCBRT, args(1.0), 1.0, ""},
		{pgoid.F_DCBRT, args(-1.0), -1.0, ""},
		{pgoid.F_DCBRT, args(0.0), 0.0, ""},
		{pgoid.F_DCBRT, args(inf), inf, ""},
		{pgoid.F_DCBRT, args(ninf), ninf, ""},
		{pgoid.F_DCBRT, args(nan), nan, ""},
		{pgoid.F_CBRT, args(125.0), 5.0, ""},
		{pgoid.F_CBRT, args(-125.0), -5.0, ""},

		// NULL: strict
		{pgoid.F_FLOAT8MI, args(nil, 1.0), nil, ""},
		{pgoid.F_FLOAT8MUL, args(1.0, nil), nil, ""},
		{pgoid.F_FLOAT8DIV, args(nil, 0.0), nil, ""},
		{pgoid.F_FLOAT8UP, args(nil), nil, ""},
		{pgoid.F_DSQRT, args(nil), nil, ""},
		{pgoid.F_DCBRT, args(nil), nil, ""},
		{pgoid.F_SQRT_FLOAT8, args(nil), nil, ""},
		{pgoid.F_CBRT, args(nil), nil, ""},
	})
}

func TestFloat4Operators(t *testing.T) {
	const maxF4 = math.MaxFloat32
	runCases(t, []fcase{
		// float4mi
		{pgoid.F_FLOAT4MI, args(f4(5), f4(3)), 2.0, ""},
		{pgoid.F_FLOAT4MI, args(f4(16777216), f4(-1)), f4(16777216), ""}, // single precision: ties to even
		{pgoid.F_FLOAT4MI, args(inf, inf), nan, ""},
		{pgoid.F_FLOAT4MI, args(inf, f4(1)), inf, ""},
		{pgoid.F_FLOAT4MI, args(nan, f4(1)), nan, ""},
		{pgoid.F_FLOAT4MI, args(f4(maxF4), f4(-maxF4)), nil, errOvf},
		{pgoid.F_FLOAT4MI, args(f4(-maxF4), f4(maxF4)), nil, errOvf},
		// float4mul
		{pgoid.F_FLOAT4MUL, args(f4(2), f4(3)), 6.0, ""},
		{pgoid.F_FLOAT4MUL, args(f4(1.1), f4(1.1)), float64(float32(1.1) * float32(1.1)), ""},
		{pgoid.F_FLOAT4MUL, args(f4(maxF4), f4(0)), 0.0, ""},
		{pgoid.F_FLOAT4MUL, args(inf, f4(0)), nan, ""},
		{pgoid.F_FLOAT4MUL, args(inf, f4(2)), inf, ""},
		{pgoid.F_FLOAT4MUL, args(nan, f4(2)), nan, ""},
		{pgoid.F_FLOAT4MUL, args(f4(maxF4), f4(2)), nil, errOvf},
		{pgoid.F_FLOAT4MUL, args(f4(1e-30), f4(1e-30)), nil, errUdf}, // 1e-60 is 0 in float4
		// float4div
		{pgoid.F_FLOAT4DIV, args(f4(7), f4(2)), 3.5, ""},
		{pgoid.F_FLOAT4DIV, args(f4(1), f4(3)), f4(1.0 / 3), ""},
		{pgoid.F_FLOAT4DIV, args(f4(1), f4(0)), nil, errFDiv},
		{pgoid.F_FLOAT4DIV, args(f4(0), f4(0)), nil, errFDiv},
		{pgoid.F_FLOAT4DIV, args(nan, f4(0)), nan, ""},
		{pgoid.F_FLOAT4DIV, args(f4(5), inf), 0.0, ""},
		{pgoid.F_FLOAT4DIV, args(inf, f4(2)), inf, ""},
		{pgoid.F_FLOAT4DIV, args(f4(maxF4), f4(0.5)), nil, errOvf},
		{pgoid.F_FLOAT4DIV, args(f4(1e-30), f4(1e30)), nil, errUdf},
		// float4up
		{pgoid.F_FLOAT4UP, args(f4(1.5)), 1.5, ""},
		{pgoid.F_FLOAT4UP, args(f4(maxF4)), f4(maxF4), ""},
		{pgoid.F_FLOAT4UP, args(inf), inf, ""},
		{pgoid.F_FLOAT4UP, args(nan), nan, ""},

		// float48: float4 widened, float8 arithmetic, so no float4 overflow
		{pgoid.F_FLOAT48MI, args(f4(1.5), 0.25), 1.25, ""},
		{pgoid.F_FLOAT48MI, args(f4(1.1), 1.0), float64(float32(1.1)) - 1.0, ""},
		{pgoid.F_FLOAT48MI, args(f4(maxF4), -math.MaxFloat64), math.MaxFloat64, ""}, // the float4 is lost in the rounding
		{pgoid.F_FLOAT48MUL, args(f4(maxF4), 2.0), 2 * maxF4, ""},
		{pgoid.F_FLOAT48MUL, args(f4(1.5), 4.0), 6.0, ""},
		{pgoid.F_FLOAT48MUL, args(f4(maxF4), 1e300), nil, errOvf},
		{pgoid.F_FLOAT48MUL, args(f4(1e-30), 1e-300), nil, errUdf},
		{pgoid.F_FLOAT48MUL, args(inf, 0.0), nan, ""},
		{pgoid.F_FLOAT48DIV, args(f4(1.5), 0.5), 3.0, ""},
		{pgoid.F_FLOAT48DIV, args(f4(1.1), 3.0), float64(float32(1.1)) / 3.0, ""},
		{pgoid.F_FLOAT48DIV, args(f4(1), 0.0), nil, errFDiv},
		{pgoid.F_FLOAT48DIV, args(nan, 0.0), nan, ""},
		{pgoid.F_FLOAT48DIV, args(f4(maxF4), 1e-300), nil, errOvf},
		// float84
		{pgoid.F_FLOAT84MI, args(1.0, f4(0.5)), 0.5, ""},
		{pgoid.F_FLOAT84MI, args(1.0, f4(0.1)), 1.0 - float64(float32(0.1)), ""},
		{pgoid.F_FLOAT84MI, args(-math.MaxFloat64, f4(maxF4)), -math.MaxFloat64, ""},
		{pgoid.F_FLOAT84MUL, args(2.0, f4(1.5)), 3.0, ""},
		{pgoid.F_FLOAT84MUL, args(1e300, f4(maxF4)), nil, errOvf},
		{pgoid.F_FLOAT84MUL, args(1e-300, f4(1e-30)), nil, errUdf},
		{pgoid.F_FLOAT84MUL, args(0.0, inf), nan, ""},
		{pgoid.F_FLOAT84DIV, args(3.0, f4(1.5)), 2.0, ""},
		{pgoid.F_FLOAT84DIV, args(1.0, f4(0)), nil, errFDiv},
		{pgoid.F_FLOAT84DIV, args(1.0, nan), nan, ""},
		{pgoid.F_FLOAT84DIV, args(1e300, f4(1e-30)), nil, errOvf},
		{pgoid.F_FLOAT84DIV, args(5.0, inf), 0.0, ""},

		// NULL: strict
		{pgoid.F_FLOAT4MI, args(nil, f4(1)), nil, ""},
		{pgoid.F_FLOAT4MUL, args(f4(1), nil), nil, ""},
		{pgoid.F_FLOAT4DIV, args(nil, f4(0)), nil, ""},
		{pgoid.F_FLOAT4UP, args(nil), nil, ""},
		{pgoid.F_FLOAT48MI, args(nil, 1.0), nil, ""},
		{pgoid.F_FLOAT48MUL, args(f4(1), nil), nil, ""},
		{pgoid.F_FLOAT48DIV, args(nil, 0.0), nil, ""},
		{pgoid.F_FLOAT84MI, args(nil, f4(1)), nil, ""},
		{pgoid.F_FLOAT84MUL, args(1.0, nil), nil, ""},
		{pgoid.F_FLOAT84DIV, args(nil, f4(0)), nil, ""},
	})
}

// TestFloatOperatorsNegativeZero: the sign of a zero result, which a table of values cannot show
// since -0 == 0. The results are those of IEEE 754 in round-to-nearest.
func TestFloatOperatorsNegativeZero(t *testing.T) {
	negz := math.Copysign(0, -1)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		oid    int32
		args   []pgtypes.Datum
		signed bool
	}{
		{pgoid.F_FLOAT8MI, args(negz, 0.0), true},   // -0 - 0
		{pgoid.F_FLOAT8MI, args(0.0, 0.0), false},   // 0 - 0
		{pgoid.F_FLOAT8MI, args(negz, negz), false}, // -0 - -0
		{pgoid.F_FLOAT4MI, args(negz, 0.0), true},
		{pgoid.F_FLOAT8MUL, args(negz, 5.0), true},
		{pgoid.F_FLOAT8MUL, args(-5.0, 0.0), true},
		{pgoid.F_FLOAT8MUL, args(negz, -5.0), false},
		{pgoid.F_FLOAT4MUL, args(negz, f4(5)), true},
		{pgoid.F_FLOAT8DIV, args(negz, 5.0), true},
		{pgoid.F_FLOAT8DIV, args(-1.0, inf), true}, // -1 / Infinity
		{pgoid.F_FLOAT4DIV, args(negz, f4(5)), true},
		{pgoid.F_FLOAT48MUL, args(negz, 5.0), true},
		{pgoid.F_FLOAT84MUL, args(5.0, negz), true},
		{pgoid.F_FLOAT8UP, args(negz), true},
		{pgoid.F_FLOAT4UP, args(negz), true},
		{pgoid.F_DSQRT, args(negz), true}, // sqrt(-0) is -0 and is not an error: -0 < 0 is false
		{pgoid.F_DCBRT, args(negz), true},
	} {
		d, _, err := ctx.Call(uint32(c.oid), 0, c.args)
		if f, ok := d.(float64); err != nil || !ok || f != 0 || math.Signbit(f) != c.signed {
			t.Errorf("function %d(%v) = %#v, %v; want zero with sign %v", c.oid, c.args, d, err, c.signed)
		}
	}
}
