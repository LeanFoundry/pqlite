package pgnum

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgmath"
)

func errPowerZeroNeg() error {
	return pgerr.New(pgerr.InvalidArgumentForPowerFunction, "zero raised to a negative power is undefined")
}

func errPowerComplex() error {
	return pgerr.New(pgerr.InvalidArgumentForPowerFunction,
		"a negative number raised to a non-integer power yields a complex result")
}

// one returns a new 1, so that a result never shares the digits of constOne.
func one() Var { return constOne.clone() }

// isIntegral reports whether the finite v has no digits to the right of the decimal point.
func isIntegral(v Var) bool { return len(v.digits) == 0 || len(v.digits) <= v.weight+1 }

// isOdd reports whether the finite v is an odd integer.
func isOdd(v Var) bool {
	n := len(v.digits)
	return n > 0 && n == v.weight+1 && v.digits[n-1]&1 != 0
}

// powerVar is power_var: base raised to the power of exp. It chooses the dscale of the result.
func powerVar(base, exp Var) (Var, error) {
	// If exp can be represented as an integer, use powerVarInt
	if isIntegral(exp) {
		if expval64, ok := exp.Int64(); ok && expval64 >= math.MinInt32 && expval64 <= math.MaxInt32 {
			return powerVarInt(base, int(expval64), exp.dscale)
		}
	}

	// This avoids log(0) for cases of 0 raised to a non-integer. 0 ^ 0 is handled by powerVarInt.
	if cmpVar(base, Var{}) == 0 {
		return zeroScaled(minSigDigits), nil // no need to round
	}

	// If base is negative, insist that exp be an integer. The result is then positive if exp is
	// even and negative if exp is odd.
	resSign := signPos
	if base.sign == signNeg {
		if !isIntegral(exp) {
			return Var{}, errPowerComplex()
		}
		if isOdd(exp) {
			resSign = signNeg
		}
		// Then work with abs(base) below
		base.sign = signPos
	}

	// Decide on the scale for the ln() calculation. For this we need an estimate of the weight of
	// the result, which we obtain by doing an initial low-precision calculation of exp * ln(base).
	//
	// result = e ^ (exp * ln(base)), so result dweight = log10(result) = exp * ln(base) * log10(e).
	//
	// We also perform a crude overflow test here so that we can exit early if the full-precision
	// result is sure to overflow, and to guard against integer overflow when determining the
	// scale for the real calculation. expVar supports inputs up to NUMERIC_MAX_RESULT_SCALE * 3,
	// so the result will overflow if exp * ln(base) >= NUMERIC_MAX_RESULT_SCALE * 3. Since the
	// values here are only approximations, a small fuzz factor is applied and expVar determines
	// the exact overflow threshold.
	lnDweight := estimateLnDweight(base)

	// Compute ln(base) to around 8 significant digits. ln_dweight may be as small as
	// -NUMERIC_DSCALE_MAX, so the scale may exceed NUMERIC_MAX_DISPLAY_SCALE here.
	localRscale := 8 - lnDweight
	localRscale = max(localRscale, 0) // NUMERIC_MIN_DISPLAY_SCALE

	lnBase, err := lnVar(base, localRscale)
	if err != nil {
		return Var{}, err
	}
	lnNum := mulVar(lnBase, exp, localRscale)

	val := toDouble(lnNum)

	// initial overflow/underflow test with fuzz factor
	if math.Abs(val) > fuzzLimit {
		if val > 0 {
			return Var{}, errOverflow()
		}
		return zeroScaled(maxDisplayScale), nil
	}

	val *= logE10 // approximate decimal result weight

	// choose the result scale
	rscale := minSigDigits - int(val)
	rscale = max(rscale, base.dscale)
	rscale = max(rscale, exp.dscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)

	// significant digits required in the result
	sigDigits := rscale + int(val)
	sigDigits = max(sigDigits, 0)

	// set the scale for the real exp * ln(base) calculation
	localRscale = sigDigits - lnDweight + 8
	localRscale = max(localRscale, 0) // NUMERIC_MIN_DISPLAY_SCALE

	// and do the real calculation
	lnBase, err = lnVar(base, localRscale)
	if err != nil {
		return Var{}, err
	}
	lnNum = mulVar(lnBase, exp, localRscale)

	result, err := expVar(lnNum, rscale)
	if err != nil {
		return Var{}, err
	}
	if resSign == signNeg && len(result.digits) > 0 {
		result.sign = signNeg
	}
	return result, nil
}

// powerVarInt is power_var_int: base raised to the integer power exp (an int32 in C). It chooses
// the dscale of the result.
func powerVarInt(base Var, exp, expDscale int) (Var, error) {
	// Choose the result scale. For this we need an estimate of the decimal weight of the result,
	// which we obtain by approximating using double precision arithmetic.
	//
	// We also perform crude overflow/underflow tests here so that we can exit early if the result
	// is sure to overflow/underflow, and to guard against integer overflow when choosing the
	// result scale.
	var f float64
	if len(base.digits) != 0 {
		// Choose f (double) and p (int) such that base ~= f * 10^p. Then
		// log10(result) = log10(base^exp) ~= exp * (log10(f) + p).
		f = float64(base.digits[0])
		p := base.weight * decDigits

		for i := 1; i < len(base.digits) && i*decDigits < 16; i++ {
			f = float64(f*nbase) + float64(base.digits[i])
			p -= decDigits
		}

		f = float64(float64(exp) * (pgmath.Log10(f) + float64(p))) // approximate decimal result weight
	} // else f = 0: the result is 0 or 1 (weight 0), or an error

	// overflow/underflow tests with fuzz factors
	if f > (maxWeight+1)*decDigits {
		return Var{}, errOverflow()
	}
	if f+1 < -maxDisplayScale {
		return zeroScaled(maxDisplayScale), nil
	}

	// Choose the result scale in the same way as powerVar, so it has at least
	// NUMERIC_MIN_SIG_DIGITS significant digits and is not less than either input's display scale.
	rscale := minSigDigits - int(f)
	rscale = max(rscale, base.dscale)
	rscale = max(rscale, expDscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)

	// Handle some common special cases, as well as corner cases
	switch exp {
	case 0:
		// While 0 ^ 0 can be either 1 or indeterminate (error), we treat it as 1 because most
		// programming languages do this. SQL:2003 also requires a return value of 1.
		r := one()
		r.dscale = rscale // no need to round
		return r, nil
	case 1:
		r := base.clone()
		r.round(rscale)
		return r, nil
	case -1:
		return divVar(constOne, base, rscale, true, true)
	case 2:
		return mulVar(base, base, rscale), nil
	}

	// Handle the special case where the base is zero
	if len(base.digits) == 0 {
		if exp < 0 {
			return Var{}, errDivZero()
		}
		return zeroScaled(rscale), nil
	}

	// The general case repeatedly multiplies base according to the bit pattern of exp.
	//
	// The local rscale used for each multiplication is varied to keep a fixed number of
	// significant digits, sufficient to give the required result scale.

	// Approximate number of significant digits in the result. The underflow test above, together
	// with the choice of rscale, ensures that this approximation is necessarily > 0.
	sigDigits := 1 + rscale + int(f)

	// The multiplications to produce the result may introduce an error of up to around
	// log10(abs(exp)) digits, so work with this many extra digits of precision (plus a few more).
	sigDigits += int(pgmath.Log(math.Abs(float64(exp)))) + 8

	// Now we can proceed with the multiplications.
	neg := exp < 0
	mask := uint32(int32(exp)) // pg_abs_s32
	if neg {
		mask = -mask
	}

	baseProd := base
	result := constOne
	if mask&1 != 0 {
		result = base
	}

	for mask >>= 1; mask > 0; mask >>= 1 {
		// Do the multiplications using rscales large enough to hold the results to the required
		// number of significant digits, but don't waste time by exceeding the scales of the
		// numbers themselves.
		localRscale := sigDigits - 2*baseProd.weight*decDigits
		localRscale = min(localRscale, 2*baseProd.dscale)
		localRscale = max(localRscale, 0) // NUMERIC_MIN_DISPLAY_SCALE

		baseProd = mulVar(baseProd, baseProd, localRscale)

		if mask&1 != 0 {
			localRscale = sigDigits - (baseProd.weight+result.weight)*decDigits
			localRscale = min(localRscale, baseProd.dscale+result.dscale)
			localRscale = max(localRscale, 0) // NUMERIC_MIN_DISPLAY_SCALE

			result = mulVar(baseProd, result, localRscale)
		}

		// When abs(base) > 1, the number of digits to the left of the decimal point in baseProd
		// doubles at each iteration, so if exp is large we could spend large amounts of time and
		// memory doing the multiplications. But once the weight exceeds what will fit in int16,
		// the final result is guaranteed to overflow (or underflow, if exp < 0), so we can give
		// up before wasting too many cycles.
		if baseProd.weight > maxWeight || result.weight > maxWeight {
			// overflow, unless neg, in which case result should be 0
			if !neg {
				return Var{}, errOverflow()
			}
			result = Var{}
			neg = false
			break
		}
	}

	// Compensate for input sign, and round to requested rscale
	if neg {
		return divVar(constOne, result, rscale, true, false)
	}
	result = result.clone()
	result.round(rscale)
	return result, nil
}

// Power is numeric_power: a raised to the power of b, with the POSIX rules for NaN and the
// infinities. The result scale is chosen by powerVar.
func Power(a, b Var) (Var, error) {
	if a.special() || b.special() {
		// We follow the POSIX spec for pow(3), which says that NaN ^ 0 = 1, and 1 ^ NaN = 1, while
		// all other cases with NaN inputs yield NaN (with no error).
		if a.IsNaN() {
			if !b.special() && cmpVar(b, Var{}) == 0 {
				return one(), nil
			}
			return constNaN, nil
		}
		if b.IsNaN() {
			if !a.special() && cmpVar(a, constOne) == 0 {
				return one(), nil
			}
			return constNaN, nil
		}
		// At least one input is infinite, but error rules still apply
		sign1 := signInternal(a)
		sign2 := signInternal(b)
		if sign1 == 0 && sign2 < 0 {
			return Var{}, errPowerZeroNeg()
		}
		// numeric_is_integral: infinities are integral
		if sign1 < 0 && !(b.IsInf() || isIntegral(b)) {
			return Var{}, errPowerComplex()
		}

		// POSIX gives this series of rules for pow(3) with infinite inputs:
		//
		// For any value of y, if x is +1, 1.0 shall be returned.
		if !a.special() && cmpVar(a, constOne) == 0 {
			return one(), nil
		}

		// For any value of x, if y is [-]0, 1.0 shall be returned.
		if sign2 == 0 {
			return one(), nil
		}

		// For any odd integer value of y > 0, if x is [-]0, [-]0 shall be returned. For y > 0 and
		// not an odd integer, if x is [-]0, +0 shall be returned. (There is no minus zero, so
		// there is no need to distinguish these two cases.)
		if sign1 == 0 && sign2 > 0 {
			return Var{}, nil
		}

		// If x is -1, and y is [-]Inf, 1.0 shall be returned.
		// For |x| < 1, if y is -Inf, +Inf shall be returned.
		// For |x| > 1, if y is -Inf, +0 shall be returned.
		// For |x| < 1, if y is +Inf, +0 shall be returned.
		// For |x| > 1, if y is +Inf, +Inf shall be returned.
		if b.IsInf() {
			var absXGtOne bool
			if a.special() {
				absXGtOne = true // x is either Inf or -Inf
			} else {
				if cmpVar(a, constMinusOne) == 0 {
					return one(), nil
				}
				abs := a
				abs.sign = signPos // now abs = abs(x)
				absXGtOne = cmpVar(abs, constOne) > 0
			}
			if absXGtOne == (sign2 > 0) {
				return constPInf, nil
			}
			return Var{}, nil
		}

		// For y < 0, if x is +Inf, +0 shall be returned.
		// For y > 0, if x is +Inf, +Inf shall be returned.
		if a.sign == signPInf {
			if sign2 > 0 {
				return constPInf, nil
			}
			return Var{}, nil
		}

		// For y an odd integer < 0, if x is -Inf, -0 shall be returned. For y < 0 and not an odd
		// integer, if x is -Inf, +0 shall be returned. (Again, no need to distinguish.)
		if sign2 < 0 {
			return Var{}, nil
		}

		// For y an odd integer > 0, if x is -Inf, -Inf shall be returned. For y > 0 and not an
		// odd integer, if x is -Inf, +Inf shall be returned.
		if isOdd(b) {
			return constNInf, nil
		}
		return constPInf, nil
	}

	// The SQL spec requires a particular SQLSTATE for certain error conditions. Specifically, 0 ^
	// -1 is not a division by zero error. Raising a negative number to a non-integer power must
	// produce the same error code, but that case is handled in powerVar.
	if signInternal(a) == 0 && signInternal(b) < 0 {
		return Var{}, errPowerZeroNeg()
	}

	r, err := powerVar(a, b)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}
