package pgnum

import (
	"math"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgmath"
)

const (
	maxResultScale = 2000 // NUMERIC_MAX_RESULT_SCALE
	logE10         = 0.434294481903252
	log10Of2       = 0.301029995663981 // log10(2)
	ln10           = 2.302585092994046
)

// fuzzLimit is power_var's initial overflow test limit, NUMERIC_MAX_RESULT_SCALE * 3.01; the C
// compiler folds the product to the double 6020.0, as Go folds this constant.
const fuzzLimit = maxResultScale * 3.01

var (
	constTwo       = Var{digits: []int16{2}}
	constZeroPtNin = Var{digits: []int16{9000}, weight: -1, dscale: 1}
	constOnePtOne  = Var{digits: []int16{1, 1000}, dscale: 1}
)

func errLogZero() error {
	return pgerr.New(pgerr.InvalidArgumentForLog, "cannot take logarithm of zero")
}

func errLogNeg() error {
	return pgerr.New(pgerr.InvalidArgumentForLog, "cannot take logarithm of a negative number")
}

// toDouble is numericvar_to_double_no_overflow: v as a double through its text; out of range is
// +/-Inf (or zero).
func toDouble(v Var) float64 {
	f, _ := strconv.ParseFloat(string(v.appendText(nil)), 64) // like strtod, ignore ERANGE
	return f
}

// divInt is div_var_int with rounding and a zero ival_weight; ival is nonzero, so it cannot fail.
func divInt(v Var, ival, rscale int) Var {
	r, _ := divVarInt(v, ival, 0, rscale, true)
	return r
}

// expVar is exp_var: e to the power of arg, computed to rscale fractional digits.
func expVar(arg Var, rscale int) (Var, error) {
	x := arg

	// Estimate the dweight of the result using floating point arithmetic, so that we can choose an
	// appropriate local rscale for the calculation.
	val := toDouble(x)

	// Guard against overflow/underflow. If you change this limit, see also power_var's limit.
	if math.Abs(val) >= maxResultScale*3 {
		if val > 0 {
			return Var{}, errOverflow()
		}
		return zeroScaled(rscale), nil
	}

	// decimal weight = log10(e^x) = x * log10(e)
	dweight := int(float64(val * logE10))

	// Reduce x to the range -0.01 <= x <= 0.01 (approximately) by dividing by 2^ndiv2, to improve
	// the convergence rate of the Taylor series. As fabs(x) < 6000, ndiv2 <= 20.
	ndiv2 := 0
	if math.Abs(val) > 0.01 {
		ndiv2 = 1
		val /= 2
		for math.Abs(val) > 0.01 {
			ndiv2++
			val /= 2
		}
		x = divInt(x, 1<<ndiv2, x.dscale+ndiv2)
	}

	// Set the scale for the Taylor series expansion. The final result has (dweight + rscale + 1)
	// significant digits; raising the series result to the power 2^ndiv2 introduces an error of
	// up to around log10(2^ndiv2) digits, so work with this many extra digits (plus a few more).
	sigDigits := 1 + dweight + rscale + int(float64(float64(ndiv2)*log10Of2))
	sigDigits = max(sigDigits, 0) + 8

	localRscale := sigDigits - 1

	// Use the Taylor series exp(x) = 1 + x + x^2/2! + x^3/3! + ... until the terms fall below the
	// local_rscale limit.
	result := addVar(constOne, x)

	elem := mulVar(x, x, localRscale)
	ni := 2
	elem = divInt(elem, ni, localRscale)

	for len(elem.digits) != 0 {
		result = addVar(result, elem)

		elem = mulVar(elem, x, localRscale)
		ni++
		elem = divInt(elem, ni, localRscale)
	}

	// Compensate for the argument range reduction. Since the weight of the result doubles with
	// each multiplication, the local rscale can be reduced as we proceed.
	for ; ndiv2 > 0; ndiv2-- {
		localRscale = sigDigits - result.weight*2*decDigits
		localRscale = max(localRscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
		result = mulVar(result, result, localRscale)
	}

	// Round to requested rscale
	result.round(rscale)
	return result, nil
}

// estimateLnDweight is estimate_ln_dweight: an estimate of the dweight of the most significant
// decimal digit of ln(v), that is of log10(abs(ln(v))). It returns zero for values ln() rejects.
func estimateLnDweight(v Var) int {
	if v.sign != signPos {
		return 0
	}

	if cmpVar(v, constZeroPtNin) >= 0 && cmpVar(v, constOnePtOne) <= 0 {
		// 0.9 <= v <= 1.1: ln(v) has a negative weight (possibly very large); estimate it using
		// ln(1+x) ~= x.
		x := subVar(v, constOne)
		if len(x.digits) > 0 {
			// Use weight of most significant decimal digit of x
			return x.weight*decDigits + int(pgmath.Log10(float64(x.digits[0])))
		}
		// x = 0. Since ln(1) = 0 exactly, we don't need extra digits
		return 0
	}

	// Estimate the logarithm using the first couple of digits from the input number.
	if len(v.digits) == 0 {
		return 0 // the caller should fail on ln(0), but for the moment return zero
	}
	digits := int(v.digits[0])
	dweight := v.weight * decDigits
	if len(v.digits) > 1 {
		digits = digits*nbase + int(v.digits[1])
		dweight -= decDigits
	}
	// v ~= digits * 10^dweight, so ln(v) ~= ln(digits) + dweight * ln(10)
	lnv := pgmath.Log(float64(digits)) + float64(float64(dweight)*ln10)
	// lnv is not zero: digits * 10^dweight is not within 0.9 .. 1.1 here, so ln(v) is not near 0
	return int(pgmath.Log10(math.Abs(lnv)))
}

// lnVar is ln_var: the natural logarithm of arg to rscale decimals.
func lnVar(arg Var, rscale int) (Var, error) {
	cmp := cmpVar(arg, Var{})
	if cmp == 0 {
		return Var{}, errLogZero()
	} else if cmp < 0 {
		return Var{}, errLogNeg()
	}

	x := arg
	fact := constTwo

	// Reduce input into range 0.9 < x < 1.1 with repeated sqrt() operations. Each sqrt() roughly
	// halves the weight of x, so adjust the local rscale as we work to keep the final logarithm's
	// rscale+6 significant digits (plus a few more). The local rscale may be negative, which
	// rounds before the decimal point; once the reduction is complete, x.weight is 0.
	nsqrt := 0
	for cmpVar(x, constZeroPtNin) <= 0 {
		localRscale := rscale - x.weight*decDigits/2 + 8
		var err error
		if x, err = sqrtVar(x, localRscale); err != nil {
			return Var{}, err
		}
		fact = mulVar(fact, constTwo, 0)
		nsqrt++
	}
	for cmpVar(x, constOnePtOne) >= 0 {
		localRscale := rscale - x.weight*decDigits/2 + 8
		var err error
		if x, err = sqrtVar(x, localRscale); err != nil {
			return Var{}, err
		}
		fact = mulVar(fact, constTwo, 0)
		nsqrt++
	}

	// Use the Taylor series for 0.5 * ln((1+z)/(1-z)) = z + z^3/3 + z^5/5 + ..., where
	// z = (x-1)/(x+1) is in the range (approximately) -0.053 .. 0.048. The result is multiplied
	// by 2^(nsqrt+1), which has a decimal weight of (nsqrt+1) * log10(2), so work with this many
	// extra digits of precision (plus a few more).
	localRscale := rscale + int(float64(float64(nsqrt+1)*log10Of2)) + 8

	result := subVar(x, constOne)
	elem := addVar(x, constOne)
	result, err := divVar(result, elem, localRscale, true, false)
	if err != nil {
		return Var{}, err
	}
	xx := result
	x = mulVar(result, result, localRscale)

	ni := 1
	for {
		ni += 2
		xx = mulVar(xx, x, localRscale)
		elem = divInt(xx, ni, localRscale)

		if len(elem.digits) == 0 {
			break
		}

		result = addVar(result, elem)

		if elem.weight < result.weight-localRscale*2/decDigits {
			break
		}
	}

	// Compensate for argument range reduction, round to requested rscale
	return mulVar(result, fact, rscale), nil
}

// logVar is log_var: the logarithm of num in the given base. It chooses the dscale of the result.
func logVar(base, num Var) (Var, error) {
	// Estimated dweights of ln(base), ln(num) and the final result
	lnBaseDweight := estimateLnDweight(base)
	lnNumDweight := estimateLnDweight(num)
	resultDweight := lnNumDweight - lnBaseDweight

	// Select the scale of the result so that it will have at least NUMERIC_MIN_SIG_DIGITS
	// significant digits and is not less than either input's display scale.
	rscale := minSigDigits - resultDweight
	rscale = max(rscale, base.dscale)
	rscale = max(rscale, num.dscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)

	// Set the scales for ln(base) and ln(num) so that they each have more significant digits than
	// the final result.
	lnBaseRscale := rscale + resultDweight - lnBaseDweight + 8
	lnBaseRscale = max(lnBaseRscale, 0)

	lnNumRscale := rscale + resultDweight - lnNumDweight + 8
	lnNumRscale = max(lnNumRscale, 0)

	// Form natural logarithms
	lnBase, err := lnVar(base, lnBaseRscale)
	if err != nil {
		return Var{}, err
	}
	lnNum, err := lnVar(num, lnNumRscale)
	if err != nil {
		return Var{}, err
	}

	// Divide and round to the required scale
	return divVar(lnNum, lnBase, rscale, true, false)
}

// Exp is numeric_exp: e to the power of a. The result has at least NUMERIC_MIN_SIG_DIGITS
// significant digits and not less than the input's display scale.
func Exp(a Var) (Var, error) {
	if a.special() {
		// Per POSIX, exp(-Inf) is zero
		if a.sign == signNInf {
			return Var{}, nil
		}
		return a, nil // NaN or Infinity
	}

	// log10(result) = num * log10(e), so this is approximately the decimal weight of the result
	val := toDouble(a)
	val *= logE10

	// limit to something that won't cause integer overflow
	val = max(val, -maxResultScale)
	val = min(val, maxResultScale)

	rscale := minSigDigits - int(val)
	rscale = max(rscale, a.dscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)

	r, err := expVar(a, rscale)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}

// Ln is numeric_ln: the natural logarithm of a.
func Ln(a Var) (Var, error) {
	if a.special() {
		if a.sign == signNInf {
			return Var{}, errLogNeg()
		}
		return a, nil // NaN or Infinity
	}

	lnDweight := estimateLnDweight(a)

	rscale := minSigDigits - lnDweight
	rscale = max(rscale, a.dscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)

	r, err := lnVar(a, rscale)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}

// Log is numeric_log: the logarithm of num in the given base. The result scale is chosen by
// logVar.
func Log(base, num Var) (Var, error) {
	if base.special() || num.special() {
		if base.IsNaN() || num.IsNaN() {
			return constNaN, nil
		}
		// fail on negative inputs including -Inf, as logVar would
		sign1 := signInternal(base)
		sign2 := signInternal(num)
		if sign1 < 0 || sign2 < 0 {
			return Var{}, errLogNeg()
		}
		// fail on zero inputs, as logVar would
		if sign1 == 0 || sign2 == 0 {
			return Var{}, errLogZero()
		}
		if base.sign == signPInf {
			// log(Inf, Inf) reduces to Inf/Inf, so it's NaN
			if num.sign == signPInf {
				return constNaN, nil
			}
			// log(Inf, finite-positive) is zero (there is no underflow error)
			return Var{}, nil
		}
		// log(finite-positive, Inf) is Inf
		return constPInf, nil
	}

	r, err := logVar(base, num)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}

// Log10 is log(numeric) and log10(numeric), the SQL-language functions of system_functions.sql
// whose body is log(10, $1).
func Log10(a Var) (Var, error) {
	return Log(fromInt64(10), a)
}
