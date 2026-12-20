package pgfunc

import (
	"math"
	"sync"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgmath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The float8 rounding, trigonometric, hyperbolic, error and gamma functions of float.c. The libm
// calls of PostgreSQL are the ports of glibc's in pgmath (see there for which are bit for bit the
// same and which are correctly rounded); there are no float4 versions, a float4 argument is
// widened to float8 by the implicit cast.

// radiansPerDegree is RADIANS_PER_DEGREE of utils/float.h.
const radiansPerDegree float64 = 0.0174532925199432957692

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_DROUND, floatMath1(math.RoundToEven)}, // dround, float.c:1368: rint
		{pgoid.F_ROUND_FLOAT8, floatMath1(math.RoundToEven)},
		{pgoid.F_DTRUNC, floatMath1(dtrunc)}, // dtrunc, float.c:1428
		{pgoid.F_TRUNC_FLOAT8, floatMath1(dtrunc)},
		{pgoid.F_CEIL_FLOAT8, floatMath1(math.Ceil)}, // dceil, float.c:1380
		{pgoid.F_CEILING_FLOAT8, floatMath1(math.Ceil)},
		{pgoid.F_FLOOR_FLOAT8, floatMath1(math.Floor)}, // dfloor, float.c:1392
		{pgoid.F_SIGN_FLOAT8, floatMath1(dsign)},       // dsign, float.c:1405

		{pgoid.F_SIN, floatTrig(pgmath.Sin)},                                // dsin, float.c:1938
		{pgoid.F_COS, floatTrig(pgmath.Cos)},                                // dcos, float.c:1869
		{pgoid.F_TAN, floatTrig(pgmath.Tan)},                                // dtan, float.c:1965
		{pgoid.F_COT, floatTrig(dcot)},                                      // dcot, float.c:1910
		{pgoid.F_ASIN, floatInverseTrig(pgmath.Asin)},                       // dasin, float.c:1786
		{pgoid.F_ACOS, floatInverseTrig(pgmath.Acos)},                       // dacos, float.c:1755
		{pgoid.F_ATAN, floatMath1(pgmath.Atan)},                             // datan, float.c:1817
		{pgoid.F_ATAN2, datan2},                                             // datan2, float.c:1843
		{pgoid.F_SIND, floatDegrees(dsind)},                                 // dsind, float.c:2439
		{pgoid.F_COSD, floatDegrees(dcosd)},                                 // dcosd, float.c:2318
		{pgoid.F_TAND, floatDegrees(dtand)},                                 // dtand, float.c:2495
		{pgoid.F_COTD, floatDegrees(dcotd)},                                 // dcotd, float.c:2373
		{pgoid.F_ASIND, floatInverseDegrees(dasind)},                        // dasind, float.c:2145
		{pgoid.F_ACOSD, floatInverseDegrees(dacosd)},                        // dacosd, float.c:2108
		{pgoid.F_ATAND, floatMath1(datand)},                                 // datand, float.c:2182
		{pgoid.F_ATAN2D, datan2d},                                           // datan2d, float.c:2214
		{pgoid.F_DEGREES, floatScale('/')},                                  // degrees, float.c:2561
		{pgoid.F_RADIANS, floatScale('*')},                                  // radians, float.c:2583
		{pgoid.F_PI, dpi},                                                   // dpi, float.c:2573
		{pgoid.F_SINH, floatMath1(pgmath.Sinh)},                             // dsinh, float.c:2598: +-Inf on overflow
		{pgoid.F_COSH, floatMath1(pgmath.Cosh)},                             // dcosh, float.c:2627
		{pgoid.F_TANH, floatMath1(pgmath.Tanh)},                             // dtanh, float.c:2652
		{pgoid.F_ASINH, floatMath1(pgmath.Asinh)},                           // dasinh, float.c:2672
		{pgoid.F_ACOSH, dacosh},                                             // dacosh, float.c:2689
		{pgoid.F_ATANH, datanh},                                             // datanh, float.c:2714
		{pgoid.F_ERF, floatMath1(pgmath.Erf)},                               // derf, float.c:2752
		{pgoid.F_ERFC, floatMath1(pgmath.Erfc)},                             // derfc, float.c:2772
		{pgoid.F_GAMMA, dgamma},                                             // dgamma, float.c:2796
		{pgoid.F_LGAMMA, dlgamma},                                           // dlgamma, float.c:2850
		{pgoid.F_WIDTH_BUCKET_FLOAT8_FLOAT8_FLOAT8_INT4, widthBucketFloat8}, // width_bucket_float8, float.c:4074
	} {
		Register(r.oid, r.f)
	}
}

func errInputOutOfRange() error {
	return pgerr.New(pgerr.NumericValueOutOfRange, "input is out of range")
}

// floatMath1 is a float8 function of one argument that cannot fail; a NaN gives NaN.
func floatMath1(op func(a float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		return floatDatum(op(a)), nil
	}
}

func dtrunc(a float64) float64 {
	if a >= 0 {
		return math.Floor(a)
	}
	return -math.Floor(-a)
}

func dsign(a float64) float64 {
	switch {
	case a > 0:
		return 1
	case a < 0:
		return -1
	}
	return 0
}

// floatTrig is dsin, dcos, dtan and dcot: NaN gives NaN, and an infinite argument is out of range.
func floatTrig(op func(a float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		if math.IsInf(a, 0) {
			return nil, errInputOutOfRange()
		}
		return floatDatum(op(a)), nil
	}
}

// dcot is 1/tan; cot(0) is Infinity.
func dcot(a float64) float64 { return 1.0 / pgmath.Tan(a) }

// floatInverseTrig is dasin and dacos: an argument outside [-1, 1] is out of range.
func floatInverseTrig(op func(a float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		if a < -1.0 || a > 1.0 {
			return nil, errInputOutOfRange()
		}
		return floatDatum(op(a)), nil
	}
}

func datan2(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	y, x, err := floatArgs2(args)
	if err != nil {
		return nil, err
	}
	return floatDatum(pgmath.Atan2(y, x)), nil
}

// The degree-based functions scale their libm results by constants that are computed once at run
// time from the same functions, so that the results are exact at the special angles
// (init_degree_constants, float.c:2019).
var degreeConsts struct {
	once                                                       sync.Once
	sin30, oneMinusCos60, asin05, acos05, atan10, tan45, cot45 float64
}

func initDegreeConstants() {
	c := &degreeConsts
	c.once.Do(func() {
		c.sin30 = pgmath.Sin(float64(30.0 * radiansPerDegree))
		c.oneMinusCos60 = 1.0 - pgmath.Cos(float64(60.0*radiansPerDegree))
		c.asin05 = pgmath.Asin(0.5)
		c.acos05 = pgmath.Acos(0.5)
		c.atan10 = pgmath.Atan(1.0)
		c.tan45 = sindQ1(45.0) / cosdQ1(45.0)
		c.cot45 = cosdQ1(45.0) / sindQ1(45.0)
	})
}

// floatDegrees is dsind, dcosd, dtand and dcotd: NaN gives NaN, an infinite argument is out of
// range.
func floatDegrees(op func(a float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		if math.IsNaN(a) {
			return floatDatum(a), nil
		}
		if math.IsInf(a, 0) {
			return nil, errInputOutOfRange()
		}
		initDegreeConstants()
		return floatDatum(op(a)), nil
	}
}

// floatInverseDegrees is dasind and dacosd: an argument outside [-1, 1] is out of range.
func floatInverseDegrees(op func(a float64) float64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		if math.IsNaN(a) {
			return floatDatum(a), nil
		}
		initDegreeConstants()
		if a < -1.0 || a > 1.0 {
			return nil, errInputOutOfRange()
		}
		return floatDatum(op(a)), nil
	}
}

// asindQ1 is the inverse sine of x in [0, 1] in degrees, exact for 0, 0.5 and 1 (asind_q1).
func asindQ1(x float64) float64 {
	c := &degreeConsts
	if x <= 0.5 {
		return float64(pgmath.Asin(x)/c.asin05) * 30.0
	}
	return 90.0 - float64(float64(pgmath.Acos(x)/c.acos05)*60.0)
}

// acosdQ1 is the inverse cosine of x in [0, 1] in degrees, exact for 0, 0.5 and 1 (acosd_q1).
func acosdQ1(x float64) float64 {
	c := &degreeConsts
	if x <= 0.5 {
		return 90.0 - float64(float64(pgmath.Asin(x)/c.asin05)*30.0)
	}
	return float64(pgmath.Acos(x)/c.acos05) * 60.0
}

func dacosd(a float64) float64 {
	if a >= 0.0 {
		return acosdQ1(a)
	}
	return 90.0 + asindQ1(-a)
}

func dasind(a float64) float64 {
	if a >= 0.0 {
		return asindQ1(a)
	}
	return -asindQ1(-a)
}

func datand(a float64) float64 {
	initDegreeConstants()
	return float64(pgmath.Atan(a)/degreeConsts.atan10) * 45.0
}

func datan2d(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	y, x, err := floatArgs2(args)
	if err != nil {
		return nil, err
	}
	if math.IsNaN(y) || math.IsNaN(x) {
		return floatDatum(math.NaN()), nil
	}
	initDegreeConstants()
	return float64(pgmath.Atan2(y, x)/degreeConsts.atan10) * 45.0, nil
}

// sind0To30 is the sine of an angle in [0, 30] degrees, exactly 0.5 at 30 (sind_0_to_30).
func sind0To30(x float64) float64 {
	return float64(pgmath.Sin(float64(x*radiansPerDegree))/degreeConsts.sin30) / 2.0
}

// cosd0To60 is the cosine of an angle in [0, 60] degrees, exactly 0.5 at 60 (cosd_0_to_60).
func cosd0To60(x float64) float64 {
	oneMinusCosX := 1.0 - pgmath.Cos(float64(x*radiansPerDegree))
	return 1.0 - float64(oneMinusCosX/degreeConsts.oneMinusCos60)/2.0
}

// sindQ1 is the sine of an angle in the first quadrant, in degrees (sind_q1).
func sindQ1(x float64) float64 {
	if x <= 30.0 {
		return sind0To30(x)
	}
	return cosd0To60(90.0 - x)
}

// cosdQ1 is the cosine of an angle in the first quadrant, in degrees (cosd_q1).
func cosdQ1(x float64) float64 {
	if x <= 60.0 {
		return cosd0To60(x)
	}
	return sind0To30(90.0 - x)
}

// reduceDegrees reduces a finite angle in degrees to [0, 90]. neg1, neg2 and neg3 say whether the
// sign of the result flips for a negative angle, one above 180 and one above 90 (after those two
// reductions), which differ among the four functions.
func reduceDegrees(a float64, neg1, neg2, neg3 bool) (float64, int) {
	sign := 1
	a = math.Mod(a, 360.0)
	if a < 0.0 {
		a = -a
		if neg1 {
			sign = -sign
		}
	}
	if a > 180.0 {
		a = 360.0 - a
		if neg2 {
			sign = -sign
		}
	}
	if a > 90.0 {
		a = 180.0 - a
		if neg3 {
			sign = -sign
		}
	}
	return a, sign
}

func dsind(a float64) float64 {
	a, sign := reduceDegrees(a, true, true, false)
	return float64(sign) * sindQ1(a)
}

func dcosd(a float64) float64 {
	a, sign := reduceDegrees(a, false, false, true)
	return float64(sign) * cosdQ1(a)
}

// dtand is tand; 0 instead of -0, and Infinity at 90.
func dtand(a float64) float64 {
	a, sign := reduceDegrees(a, true, true, true)
	tan := sindQ1(a) / cosdQ1(a)
	if r := float64(sign) * (tan / degreeConsts.tan45); r != 0.0 {
		return r
	}
	return 0.0
}

// dcotd is cotd; 0 instead of -0, and Infinity at 0.
func dcotd(a float64) float64 {
	a, sign := reduceDegrees(a, true, true, true)
	cot := cosdQ1(a) / sindQ1(a)
	if r := float64(sign) * (cot / degreeConsts.cot45); r != 0.0 {
		return r
	}
	return 0.0
}

// floatScale is degrees (divide by RADIANS_PER_DEGREE) and radians (multiply by it), as float8_div
// and float8_mul.
func floatScale(op byte) Func {
	f := floatArith(false, op)
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		return f(c, []pgtypes.Datum{args[0], radiansPerDegree})
	}
}

func dpi(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return math.Pi, nil }

func dacosh(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	if a < 1.0 {
		return nil, errInputOutOfRange()
	}
	return floatDatum(pgmath.Acosh(a)), nil
}

func datanh(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	switch {
	case a < -1.0 || a > 1.0:
		return nil, errInputOutOfRange()
	case a == -1.0:
		return math.Inf(-1), nil
	case a == 1.0:
		return math.Inf(1), nil
	}
	return floatDatum(pgmath.Atanh(a)), nil
}

func dgamma(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	switch {
	case math.IsNaN(a):
		return floatDatum(a), nil
	case math.IsInf(a, -1):
		return nil, errFloatOverflow() // a domain error per POSIX
	case math.IsInf(a, 1):
		return a, nil
	}
	// tgamma reports 0 and the negative integers, overflow and underflow as Inf, NaN or 0.
	r := pgmath.Tgamma(a)
	if math.IsInf(r, 0) || math.IsNaN(r) {
		return nil, errFloatOverflow()
	}
	if r == 0 {
		return nil, errFloatUnderflow()
	}
	return r, nil
}

func dlgamma(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	r, _ := pgmath.Lgamma(a)
	// An infinite result for a finite argument is a pole (0 and the negative integers) or overflow.
	if math.IsInf(r, 0) && !math.IsInf(a, 0) {
		return nil, errFloatOverflow()
	}
	return floatDatum(r), nil
}

// widthBucketFloat8 is width_bucket_float8 (float.c:4074).
func widthBucketFloat8(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	operand, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	bound1, err := argFloat(args, 1)
	if err != nil {
		return nil, err
	}
	bound2, err := argFloat(args, 2)
	if err != nil {
		return nil, err
	}
	n, err := argInt(args, 3)
	if err != nil {
		return nil, err
	}
	count := int32(n)
	if count <= 0 {
		return nil, pgerr.New(pgerr.InvalidArgumentForWidthBucketFunction, "count must be greater than zero")
	}
	if math.IsNaN(operand) || math.IsNaN(bound1) || math.IsNaN(bound2) {
		return nil, pgerr.New(pgerr.InvalidArgumentForWidthBucketFunction, "operand, lower bound, and upper bound cannot be NaN")
	}
	// Note that we allow "operand" to be infinite.
	if math.IsInf(bound1, 0) || math.IsInf(bound2, 0) {
		return nil, pgerr.New(pgerr.InvalidArgumentForWidthBucketFunction, "lower and upper bounds must be finite")
	}
	if bound1 == bound2 {
		return nil, pgerr.New(pgerr.InvalidArgumentForWidthBucketFunction, "lower bound cannot equal upper bound")
	}
	// Both orders of the bounds, as seen from the bound that the buckets start at.
	lo, hi := bound1, bound2
	before, after := operand < lo, operand >= hi
	if bound1 > bound2 {
		before, after = operand > lo, operand <= hi
	}
	var result int32
	switch {
	case before:
		result = 0
	case after:
		if count == math.MaxInt32 {
			return nil, pgerr.New(pgerr.NumericValueOutOfRange, "integer out of range")
		}
		result = count + 1
	default:
		var q float64
		if !math.IsInf(hi-lo, 0) {
			// The quotient is surely in [0,1], so this can't overflow.
			q = (operand - lo) / (hi - lo)
		} else {
			// hi - lo overflows DBL_MAX: divide all the inputs by 2, which is exact except for a
			// very small operand that underflows to zero, of negligible impact given such bounds.
			q = (operand/2 - lo/2) / (hi/2 - lo/2)
		}
		result = int32(float64(count) * q)
		// The quotient could round to 1.0, which would be a lie.
		if result >= count {
			result = count - 1
		}
		result++
	}
	return int64(result), nil
}
