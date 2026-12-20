package pgnum

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func errNegSqrt() error {
	return pgerr.New(pgerr.InvalidArgumentForPowerFunction, "cannot take square root of a negative number")
}

// sqrtVar is sqrt_var: the square root of arg to rscale decimals, by the Karatsuba Square Root
// algorithm (Zimmermann, RR-3805). rscale may be negative, which rounds before the decimal point.
//
// The C code runs the iterations whose result fits in 128 bits on int128 variables. This port
// switches to Var arithmetic after the int64 iterations instead; every step is exact integer
// arithmetic, so the result is the same.
func sqrtVar(arg Var, rscale int) (Var, error) {
	stat := cmpVar(arg, Var{})
	if stat == 0 {
		return zeroScaled(rscale), nil
	}
	// SQL2003 defines sqrt() in terms of power, so the error code is that of power.
	if stat < 0 {
		return Var{}, errNegSqrt()
	}

	// The result weight is half the input weight, rounded towards minus infinity.
	var resWeight int
	if arg.weight >= 0 {
		resWeight = arg.weight / 2
	} else {
		resWeight = -((-arg.weight-1)/2 + 1)
	}

	// Number of NBASE digits to compute: at least 1 extra decimal digit for correct rounding, and
	// at least 1 NBASE digit even when rscale is negative.
	var resNdigits int
	if rscale+1 >= 0 {
		resNdigits = resWeight + 1 + (rscale+decDigits)/decDigits
	} else {
		resNdigits = resWeight + 1 - (-rscale-1)/decDigits
	}
	resNdigits = max(resNdigits, 1)

	// Number of source NBASE digits logically required to produce a result with this precision.
	srcNdigits := arg.weight + 1 + (resNdigits-resWeight-1)*2
	srcNdigits = max(srcNdigits, 1)

	// ndigits[step] is the number of input digits used at the end of each iteration, stored in
	// reverse order; fewer than 32 steps are ever needed.
	var ndigits [32]int
	step := 0
	for {
		ndigits[step] = srcNdigits
		if srcNdigits <= 4 {
			break
		}
		// Choose b = NBASE^blen so that a3 >= b/4.
		blen := srcNdigits / 4
		if blen*4 == srcNdigits && arg.digits[0] < nbase/4 {
			blen--
		}
		srcNdigits -= 2 * blen
		step++
	}

	// First iteration (innermost square root and remainder): srcNdigits <= 4, so the input fits in
	// an int64, and its square root is estimated with double precision arithmetic.
	argInt64 := int64(arg.digits[0])
	srcIdx := 1
	for ; srcIdx < srcNdigits; srcIdx++ {
		argInt64 *= nbase
		if srcIdx < len(arg.digits) {
			argInt64 += int64(arg.digits[srcIdx])
		}
	}

	sInt64 := int64(math.Sqrt(float64(argInt64)))
	rInt64 := argInt64 - sInt64*sInt64

	// Use Newton's method to correct the result, if necessary.
	for rInt64 < 0 || rInt64 > 2*sInt64 {
		sInt64 = (sInt64 + argInt64/sInt64) / 2
		rInt64 = argInt64 - sInt64*sInt64
	}

	// Iterations with srcNdigits <= 8 still fit in int64 variables.
	step--
	for step >= 0 {
		srcNdigits = ndigits[step]
		if srcNdigits > 8 {
			break
		}
		blen := (srcNdigits - srcIdx) / 2

		// Extract a1 and a0, and compute b
		var a0, a1 int64
		b := int64(1)
		for i := 0; i < blen; i, srcIdx = i+1, srcIdx+1 {
			b *= nbase
			a1 *= nbase
			if srcIdx < len(arg.digits) {
				a1 += int64(arg.digits[srcIdx])
			}
		}
		for i := 0; i < blen; i, srcIdx = i+1, srcIdx+1 {
			a0 *= nbase
			if srcIdx < len(arg.digits) {
				a0 += int64(arg.digits[srcIdx])
			}
		}

		// Compute (q,u) = DivRem(r*b + a1, 2*s)
		numer := rInt64*b + a1
		denom := 2 * sInt64
		q := numer / denom
		u := numer - q*denom

		// Compute s = s*b + q and r = u*b + a0 - q^2
		sInt64 = sInt64*b + q
		rInt64 = u*b + a0 - q*q

		if rInt64 < 0 {
			// s is too large by 1; set r += s, s--, r += s
			rInt64 += sInt64
			sInt64--
			rInt64 += sInt64
		}
		step--
	}

	// The remaining iterations use Var arithmetic.
	sVar := fromInt64(sInt64)
	var rVar Var
	if step >= 0 {
		rVar = fromInt64(rInt64)
	}

	for step >= 0 {
		srcNdigits = ndigits[step]
		blen := (srcNdigits - srcIdx) / 2

		// Extract a1 and a0
		a1Var := sqrtChunk(arg, srcIdx, blen)
		srcIdx += blen
		a0Var := sqrtChunk(arg, srcIdx, blen)
		srcIdx += blen

		// Compute (q,u) = DivRem(r*b + a1, 2*s)
		qVar := rVar
		qVar.weight += blen
		qVar = addVar(qVar, a1Var)
		uVar := addVar(sVar, sVar)
		qVar, uVar, err := divModVar(qVar, uVar)
		if err != nil {
			return Var{}, err
		}

		// Compute s = s*b + q
		sVar.weight += blen
		sVar = addVar(sVar, qVar)

		// Compute r = u*b + a0 - q^2. In the final iteration r is only needed to know whether it
		// is negative, so that s can be adjusted.
		uVar.weight += blen
		uVar = addVar(uVar, a0Var)
		qVar = mulVar(qVar, qVar, 0)

		if step > 0 {
			// Need r for later iterations
			rVar = subVar(uVar, qVar)
			if rVar.sign == signNeg {
				// s is too large by 1; set r += s, s--, r += s
				rVar = addVar(rVar, sVar)
				sVar = subVar(sVar, constOne)
				rVar = addVar(rVar, sVar)
			}
		} else if cmpVar(uVar, qVar) < 0 {
			sVar = subVar(sVar, constOne)
		}
		step--
	}

	// Construct the final result, rounding it to the requested precision.
	result := sVar.clone()
	result.weight = resWeight
	result.sign = signPos
	result.round(rscale)
	result.strip()
	return result, nil
}

// sqrtChunk extracts the blen digits of arg from idx on as a non-negative integer variable of
// weight blen-1 (stripped), or zero if idx is past the last digit.
func sqrtChunk(arg Var, idx, blen int) Var {
	if idx >= len(arg.digits) {
		return Var{}
	}
	n := min(blen, len(arg.digits)-idx)
	v := Var{digits: append([]int16(nil), arg.digits[idx:idx+n]...), weight: blen - 1}
	v.strip()
	return v
}

// Sqrt is numeric_sqrt, including the rules for NaN and the infinities. The result has at least
// NUMERIC_MIN_SIG_DIGITS significant digits and not less than the input's display scale.
func Sqrt(a Var) (Var, error) {
	if a.special() {
		// error should match that in sqrtVar
		if a.sign == signNInf {
			return Var{}, errNegSqrt()
		}
		return a, nil // NaN or Infinity
	}

	// The result has at least sweight = floor(weight * DEC_DIGITS / 2 + 1) digits before the
	// decimal point; DEC_DIGITS is even, so the division is exact.
	sweight := a.weight*decDigits/2 + 1

	rscale := minSigDigits - sweight
	rscale = max(rscale, a.dscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)

	r, err := sqrtVar(a, rscale)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}
