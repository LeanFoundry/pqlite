package pgfunc

import (
	"math"
	"math/rand/v2"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgmath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// float4 and float8 are float64 Datums, or the string "NaN"; a float4 is a float64 that holds a
// float32 value. Every result goes through floatDatum or float4Datum.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_FLOAT8PL, floatPlus(false)},                                          // float8pl, float.c:770
		{pgoid.F_FLOAT4PL, floatPlus(true)},                                           // float4pl, float.c:728
		{pgoid.F_FLOAT48PL, floatPlus(false)},                                         // float48pl, float.c:3862: float8_pl of the widened float4
		{pgoid.F_FLOAT84PL, floatPlus(false)},                                         // float84pl, float.c:3904
		{pgoid.F_FLOAT8UM, floatUn(false, func(a float64) float64 { return -a })},     // float8um, float.c:669
		{pgoid.F_FLOAT4UM, floatUn(true, func(a float64) float64 { return -a })},      // float4um, float.c:602
		{pgoid.F_FLOAT8ABS, floatUn(false, math.Abs)},                                 // float8abs, float.c:657
		{pgoid.F_ABS_FLOAT8, floatUn(false, math.Abs)},                                // abs(float8) is float8abs
		{pgoid.F_FLOAT4ABS, floatUn(true, math.Abs)},                                  // float4abs, float.c:591
		{pgoid.F_ABS_FLOAT4, floatUn(true, math.Abs)},                                 // abs(float4) is float4abs
		{pgoid.F_DPOW, dpow},                                                          // dpow, float.c:1489
		{pgoid.F_POW_FLOAT8_FLOAT8, dpow},                                             // pow(float8, float8) is dpow
		{pgoid.F_POWER_FLOAT8_FLOAT8, dpow},                                           // power(float8, float8) is dpow
		{pgoid.F_FLOAT8_FLOAT4, floatUn(false, func(a float64) float64 { return a })}, // ftod, float.c:1183
		{pgoid.F_FLOAT4_FLOAT8, dtof},                                                 // dtof, float.c:1195
		{pgoid.F_FLOAT8_INT4, intToFloat(false)},                                      // i4tod, float.c:1264
		{pgoid.F_FLOAT8_INT2, intToFloat(false)},                                      // i2tod, float.c:1276
		{pgoid.F_FLOAT8_INT8, intToFloat(false)},                                      // i8tod, int8.c:1313
		{pgoid.F_FLOAT4_INT4, intToFloat(true)},                                       // i4tof, float.c:1338
		{pgoid.F_FLOAT4_INT2, intToFloat(true)},                                       // i2tof, float.c:1350
		{pgoid.F_FLOAT4_INT8, intToFloat(true)},                                       // i8tof, int8.c:1348
		{pgoid.F_INT4_FLOAT8, floatToInt(32)},                                         // dtoi4, float.c:1214
		{pgoid.F_INT4_FLOAT4, floatToInt(32)},                                         // ftoi4, float.c:1288
		{pgoid.F_INT2_FLOAT8, floatToInt(16)},                                         // dtoi2, float.c:1239
		{pgoid.F_INT2_FLOAT4, floatToInt(16)},                                         // ftoi2, float.c:1313
		{pgoid.F_INT8_FLOAT8, floatToInt(64)},                                         // dtoi8, int8.c:1327
		{pgoid.F_INT8_FLOAT4, floatToInt(64)},                                         // ftoi8, int8.c:1362
		{pgoid.F_FLOAT8MI, floatArith(false, '-')},                                    // float8mi, float.c:779: float8_mi
		{pgoid.F_FLOAT8MUL, floatArith(false, '*')},                                   // float8mul, float.c:788: float8_mul
		{pgoid.F_FLOAT8DIV, floatArith(false, '/')},                                   // float8div, float.c:797: float8_div
		{pgoid.F_FLOAT4MI, floatArith(true, '-')},                                     // float4mi, float.c:737: float4_mi
		{pgoid.F_FLOAT4MUL, floatArith(true, '*')},                                    // float4mul, float.c:746: float4_mul
		{pgoid.F_FLOAT4DIV, floatArith(true, '/')},                                    // float4div, float.c:755: float4_div
		{pgoid.F_FLOAT48MI, floatArith(false, '-')},                                   // float48mi, float.c:3871: float8_mi of the widened float4
		{pgoid.F_FLOAT48MUL, floatArith(false, '*')},                                  // float48mul, float.c:3880
		{pgoid.F_FLOAT48DIV, floatArith(false, '/')},                                  // float48div, float.c:3889
		{pgoid.F_FLOAT84MI, floatArith(false, '-')},                                   // float84mi, float.c:3913
		{pgoid.F_FLOAT84MUL, floatArith(false, '*')},                                  // float84mul, float.c:3922
		{pgoid.F_FLOAT84DIV, floatArith(false, '/')},                                  // float84div, float.c:3931
		{pgoid.F_FLOAT8UP, floatUn(false, func(a float64) float64 { return a })},      // float8up, float.c:679
		{pgoid.F_FLOAT4UP, floatUn(true, func(a float64) float64 { return a })},       // float4up, float.c:612
		{pgoid.F_DSQRT, dsqrt},                                                        // dsqrt, float.c:1446
		{pgoid.F_SQRT_FLOAT8, dsqrt},                                                  // sqrt(float8) is dsqrt too
		{pgoid.F_DCBRT, dcbrt},                                                        // dcbrt, float.c:1470
		{pgoid.F_CBRT, dcbrt},                                                         // cbrt(float8) is dcbrt too
		{pgoid.F_DEXP, dexp},                                                          // dexp, float.c:1644
		{pgoid.F_EXP_FLOAT8, dexp},                                                    // exp(float8) is dexp
		{pgoid.F_DLOG1, dlog(pgmath.Log, math.Log)},                                   // dlog1, float.c:1690
		{pgoid.F_LN_FLOAT8, dlog(pgmath.Log, math.Log)},                               // ln(float8) is dlog1
		{pgoid.F_DLOG10, dlog(pgmath.Log10, math.Log10)},                              // dlog10, float.c:1722
		{pgoid.F_LOG_FLOAT8, dlog(pgmath.Log10, math.Log10)},                          // log(float8) is dlog10
		{pgoid.F_LOG10_FLOAT8, dlog(pgmath.Log10, math.Log10)},                        // log10(float8) is dlog10
	} {
		Register(r.oid, r.f)
	}

	// The six comparisons of float4 and float8 (float.c:826-1010; float4eq is the first) and of
	// float4 with float8 and back (float48eq and float84eq, float.c:3949-4090). A float4 is widened to
	// float8 for the cross-type ones, so all of them compare float64.
	registerFloatCompare([6]int32{pgoid.F_FLOAT4EQ, pgoid.F_FLOAT4NE, pgoid.F_FLOAT4LT, pgoid.F_FLOAT4LE, pgoid.F_FLOAT4GT, pgoid.F_FLOAT4GE})
	registerFloatCompare([6]int32{pgoid.F_FLOAT8EQ, pgoid.F_FLOAT8NE, pgoid.F_FLOAT8LT, pgoid.F_FLOAT8LE, pgoid.F_FLOAT8GT, pgoid.F_FLOAT8GE})
	registerFloatCompare([6]int32{pgoid.F_FLOAT48EQ, pgoid.F_FLOAT48NE, pgoid.F_FLOAT48LT, pgoid.F_FLOAT48LE, pgoid.F_FLOAT48GT, pgoid.F_FLOAT48GE})
	registerFloatCompare([6]int32{pgoid.F_FLOAT84EQ, pgoid.F_FLOAT84NE, pgoid.F_FLOAT84LT, pgoid.F_FLOAT84LE, pgoid.F_FLOAT84GT, pgoid.F_FLOAT84GE})

	// random, drandom (pseudorandomfuncs.c:84): uniform in [0, 1), like pg_prng_double. Volatile: the
	// rewriter evaluates it for each row. The generator is the global one of math/rand/v2, seeded
	// at random, as initialize_prng seeds from pg_prng_strong_seed.
	Register(pgoid.F_RANDOM_, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return rand.Float64(), nil })
}

// floatDatum is the stored form of a float8: the string "NaN" for a NaN.
func floatDatum(f float64) pgtypes.Datum {
	if math.IsNaN(f) {
		return "NaN"
	}
	return f
}

// float4Datum is floatDatum of f rounded to single precision.
func float4Datum(f float64) pgtypes.Datum { return floatDatum(float64(float32(f))) }

// argFloat returns args[i] as a float64; NaN is the string "NaN".
func argFloat(args []pgtypes.Datum, i int) (float64, error) {
	switch v := args[i].(type) {
	case float64:
		return v, nil
	case string:
		if v == "NaN" {
			return math.NaN(), nil
		}
	}
	return 0, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T %v, not a float", i+1, args[i], args[i])
}

func floatArgs2(args []pgtypes.Datum) (a, b float64, err error) {
	if a, err = argFloat(args, 0); err != nil {
		return 0, 0, err
	}
	b, err = argFloat(args, 1)
	return a, b, err
}

// floatPlus is float8_pl and float4_pl (float.h:146, 158): the sum of two finite numbers must be
// finite. single rounds the sum to float4 first.
func floatPlus(single bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := floatArgs2(args)
		if err != nil {
			return nil, err
		}
		r := a + b
		if single {
			r = float64(float32(r))
		}
		if math.IsInf(r, 0) && !math.IsInf(a, 0) && !math.IsInf(b, 0) {
			return nil, errFloatOverflow()
		}
		return floatDatum(r), nil
	}
}

// floatArith is float8_mi, float8_mul and float8_div (float.h:176-257) for op '-', '*' and '/', or the
// float4 twins when single. The result of a float4 operation is rounded to float4 before the checks:
// float8 rounding of the exact result of an operation on two float4 values, then float4 rounding,
// gives the float4 result, as float8 has more than twice the 24 bits of a float4. The checks are
// those of the C: a finite result that is infinite is an overflow when the operands are finite (for
// '/', when the dividend is finite), a zero result is an underflow when neither operand is zero (for
// '/', when the dividend is not zero and the divisor is finite), and a zero divisor is 22012 unless
// the dividend is NaN.
func floatArith(single bool, op byte) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := floatArgs2(args)
		if err != nil {
			return nil, err
		}
		var r float64
		switch op {
		case '-':
			r = a - b
		case '*':
			r = a * b
		default:
			if b == 0 && !math.IsNaN(a) {
				return nil, errDivByZero()
			}
			r = a / b
		}
		if single {
			r = float64(float32(r))
		}
		if math.IsInf(r, 0) && !math.IsInf(a, 0) && (op == '/' || !math.IsInf(b, 0)) {
			return nil, errFloatOverflow()
		}
		if r == 0 && (op == '*' && a != 0 && b != 0 || op == '/' && a != 0 && !math.IsInf(b, 0)) {
			return nil, errFloatUnderflow()
		}
		return floatDatum(r), nil
	}
}

// dsqrt is the function of float.c:1446: a negative argument is 2201F; -0 is not negative. The C
// overflow and underflow checks are ported, though sqrt cannot trigger them.
func dsqrt(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	if a < 0 {
		return nil, pgerr.New(pgerr.InvalidArgumentForPowerFunction, "cannot take square root of a negative number")
	}
	return rootResult(a, math.Sqrt(a))
}

// dcbrt is the function of float.c:1470. Go's math.Cbrt is not the cbrt of glibc and may differ in
// the last digit (a known gap, like dpow, for phase 3).
func dcbrt(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	return rootResult(a, math.Cbrt(a))
}

// dexp is the function of float.c:1644; pgmath.Exp is glibc's exp.
func dexp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	switch {
	case math.IsNaN(a):
		return floatDatum(a), nil
	case math.IsInf(a, 1):
		return floatDatum(a), nil
	case math.IsInf(a, -1):
		return 0.0, nil
	}
	r := pgmath.Exp(a)
	if math.IsInf(r, 0) {
		return nil, errFloatOverflow()
	}
	if r == 0 {
		return nil, errFloatUnderflow()
	}
	return floatDatum(r), nil
}

// dlog is dlog1 (float.c:1690) or dlog10 (float.c:1722) with the logarithm glibc gives: pgmath's
// for positive finite numbers, Go's for NaN and Infinity, which pgmath does not take.
func dlog(glibc, other func(float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		if a == 0 {
			return nil, pgerr.New(pgerr.InvalidArgumentForLog, "cannot take logarithm of zero")
		}
		if a < 0 {
			return nil, pgerr.New(pgerr.InvalidArgumentForLog, "cannot take logarithm of a negative number")
		}
		var r float64
		if !math.IsInf(a, 0) && !math.IsNaN(a) {
			r = glibc(a)
		} else {
			r = other(a)
		}
		if math.IsInf(r, 0) && !math.IsInf(a, 0) {
			return nil, errFloatOverflow()
		}
		if r == 0 && a != 1 {
			return nil, errFloatUnderflow()
		}
		return floatDatum(r), nil
	}
}

// rootResult is the end of dsqrt and dcbrt: the result r of the argument a, or an overflow or
// underflow error.
func rootResult(a, r float64) (pgtypes.Datum, error) {
	if math.IsInf(r, 0) && !math.IsInf(a, 0) {
		return nil, errFloatOverflow()
	}
	if r == 0 && a != 0 {
		return nil, errFloatUnderflow()
	}
	return floatDatum(r), nil
}

// floatUn is a unary function of one float; single rounds the result to float4.
func floatUn(single bool, op func(a float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		if single {
			return float4Datum(op(a)), nil
		}
		return floatDatum(op(a)), nil
	}
}

// floatOps are the NaN-aware comparisons of float.h:262-328 in the order eq, ne, lt, le, gt, ge:
// all NaNs are equal and above every number.
var floatOps = [6]func(a, b float64) bool{
	func(a, b float64) bool {
		if math.IsNaN(a) {
			return math.IsNaN(b)
		}
		return !math.IsNaN(b) && a == b
	},
	func(a, b float64) bool {
		if math.IsNaN(a) {
			return !math.IsNaN(b)
		}
		return math.IsNaN(b) || a != b
	},
	func(a, b float64) bool { return !math.IsNaN(a) && (math.IsNaN(b) || a < b) },
	func(a, b float64) bool { return math.IsNaN(b) || (!math.IsNaN(a) && a <= b) },
	func(a, b float64) bool { return !math.IsNaN(b) && (math.IsNaN(a) || a > b) },
	func(a, b float64) bool { return math.IsNaN(a) || (!math.IsNaN(b) && a >= b) },
}

func floatCompare(op func(a, b float64) bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := floatArgs2(args)
		if err != nil {
			return nil, err
		}
		return boolDatum(op(a, b)), nil
	}
}

func registerFloatCompare(oids [6]int32) {
	for i, oid := range oids {
		Register(oid, floatCompare(floatOps[i]))
	}
}

// dpow is the function of float.c:1489. NaN and infinite arguments are decided before pow is asked,
// as there; the errno of the C pow is read from the result: an infinite result is an overflow and a
// zero one an underflow. pgmath.Pow is glibc's pow.
func dpow(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	x, y, err := floatArgs2(args)
	if err != nil {
		return nil, err
	}
	switch {
	case math.IsNaN(x):
		if math.IsNaN(y) || y != 0 {
			return floatDatum(math.NaN()), nil
		}
		return 1.0, nil
	case math.IsNaN(y):
		if x != 1 {
			return floatDatum(math.NaN()), nil
		}
		return 1.0, nil
	}
	if x == 0 && y < 0 {
		return nil, pgerr.New(pgerr.InvalidArgumentForPowerFunction, "zero raised to a negative power is undefined")
	}
	if x < 0 && math.Floor(y) != y {
		return nil, pgerr.New(pgerr.InvalidArgumentForPowerFunction, "a negative number raised to a non-integer power yields a complex result")
	}
	var r float64
	switch {
	case math.IsInf(y, 0):
		absx := math.Abs(x)
		switch {
		case absx == 1:
			r = 1
		case y > 0 && absx > 1:
			r = y
		case y > 0:
			r = 0
		case absx > 1:
			r = 0
		default:
			r = -y
		}
	case math.IsInf(x, 0):
		switch {
		case y == 0:
			r = 1
		case x > 0 && y > 0:
			r = x
		case x > 0:
			r = 0
		default:
			// The sign depends on whether y, an integer here, is odd.
			odd := math.Floor(y/2) != y/2
			switch {
			case y > 0 && odd:
				r = x
			case y > 0:
				r = -x
			case odd:
				r = math.Copysign(0, -1)
			default:
				r = 0
			}
		}
	default:
		r = pgmath.Pow(x, y)
		if math.IsInf(r, 0) {
			return nil, errFloatOverflow()
		}
		if r == 0 && x != 0 {
			return nil, errFloatUnderflow()
		}
	}
	return floatDatum(r), nil
}

// dtof is float8 to float4: a finite number that rounds to an infinity overflows, and a non-zero
// one that rounds to zero underflows (float.c:1195).
func dtof(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	r := float64(float32(a))
	if math.IsInf(r, 0) && !math.IsInf(a, 0) {
		return nil, errFloatOverflow()
	}
	if r == 0 && a != 0 {
		return nil, errFloatUnderflow()
	}
	return floatDatum(r), nil
}

// intToFloat is the cast of an integer to float8, or to float4 when single: the C conversion rounds
// to nearest, ties to even.
func intToFloat(single bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		v, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		if single {
			return float64(float32(v)), nil
		}
		return float64(v), nil
	}
}

// floatToInt is dtoi4, dtoi2, dtoi8 and the float4 versions: rint, then the range check of
// FLOAT8_FITS_IN_INT32 and its relatives (c.h:1071), which is the same for a float4 value, as the
// limits are powers of two. bits is 16, 32 or 64.
func floatToInt(bits int) Func {
	limit := math.Ldexp(1, bits-1)
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		r := math.RoundToEven(a)
		if math.IsNaN(r) || r < -limit || r >= limit {
			switch bits {
			case 16:
				return nil, errInt2Range()
			case 32:
				return nil, errInt4Range()
			}
			return nil, errInt8Range()
		}
		return int64(r), nil
	}
}
