package pgnum

import "math"

const (
	nbaseSqr = nbase * nbase // NBASE_SQR
	mulGuard = 2             // MUL_GUARD_DIGITS

	// pairLimit is the value of maxdig above which the dig[] entries could overflow uint64.
	pairLimit = (math.MaxUint64 - math.MaxUint64/nbaseSqr) / (nbaseSqr - 1)
)

// mulVar is mul_var: var1 * var2 rounded to at most rscale decimals; it sets dscale to rscale. It
// works in base NBASE^2 on pairs of digits. With rscale below the full scale the product is
// truncated with MUL_GUARD_DIGITS guard digits, so it can differ from the rounded exact product
// when a carry crosses more than the guard digits.
func mulVar(var1, var2 Var, rscale int) Var {
	// Arrange for var1 to be the shorter of the two numbers.
	if len(var1.digits) > len(var2.digits) {
		var1, var2 = var2, var1
	}
	var1ndigits := len(var1.digits)
	var2ndigits := len(var2.digits)
	var1digits := var1.digits
	var2digits := var2.digits

	if var1ndigits == 0 {
		// one or both inputs is zero; so is result
		return zeroScaled(rscale)
	}

	// If var1 has 1-6 digits and the exact result was requested, use the direct algorithm.
	if var1ndigits <= 6 && rscale == var1.dscale+var2.dscale {
		return mulVarShort(var1, var2)
	}

	resSign := signNeg
	if var1.sign == var2.sign {
		resSign = signPos
	}

	// digit pairs in each input
	var1ndigitpairs := (var1ndigits + 1) / 2
	var2ndigitpairs := (var2ndigits + 1) / 2

	// digits in exact result
	resNdigits := var1ndigits + var2ndigits

	// digit pairs in exact result with at least one extra output digit
	resNdigitpairs := resNdigits/2 + 1

	// pair offset to align result to end of dig[]
	pairOffset := resNdigitpairs - var1ndigitpairs - var2ndigitpairs + 1

	// maximum possible result weight (odd-length inputs shifted up below)
	resWeight := var1.weight + var2.weight + 1 + 2*resNdigitpairs - resNdigits - (var1ndigits & 1) - (var2ndigits & 1)

	// rscale-based truncation with at least one extra output digit
	maxdigits := resWeight + 1 + (rscale+decDigits-1)/decDigits + mulGuard
	maxdigitpairs := maxdigits/2 + 1

	resNdigitpairs = min(resNdigitpairs, maxdigitpairs)
	resNdigits = 2 * resNdigitpairs

	// Input digit pairs with index >= resNdigitpairs - pairOffset don't contribute to the result.
	if resNdigitpairs <= pairOffset {
		// All input digits will be ignored; so result is zero
		return zeroScaled(rscale)
	}
	var1ndigitpairs = min(var1ndigitpairs, resNdigitpairs-pairOffset)
	var2ndigitpairs = min(var2ndigitpairs, resNdigitpairs-pairOffset)

	dig := make([]uint64, resNdigitpairs)

	// convert var2 to base NBASE^2, shifting up if its length is odd
	var2digitpairs := make([]uint32, var2ndigitpairs)
	var i2 int
	for i2 = 0; i2 < var2ndigitpairs-1; i2++ {
		var2digitpairs[i2] = uint32(int(var2digits[2*i2])*nbase + int(var2digits[2*i2+1]))
	}
	if 2*i2+1 < var2ndigits {
		var2digitpairs[i2] = uint32(int(var2digits[2*i2])*nbase + int(var2digits[2*i2+1]))
	} else {
		var2digitpairs[i2] = uint32(int(var2digits[2*i2]) * nbase)
	}

	// Start by multiplying var2 by the least significant contributing digit pair from var1.
	i1 := var1ndigitpairs - 1
	var var1digitpair uint32
	if 2*i1+1 < var1ndigits {
		var1digitpair = uint32(int(var1digits[2*i1])*nbase + int(var1digits[2*i1+1]))
	} else {
		var1digitpair = uint32(int(var1digits[2*i1]) * nbase)
	}
	maxdig := uint64(var1digitpair)

	i2limit := min(var2ndigitpairs, resNdigitpairs-i1-pairOffset)
	digOff := dig[i1+pairOffset:]
	for i2 = 0; i2 < i2limit; i2++ {
		digOff[i2] = uint64(var1digitpair) * uint64(var2digitpairs[i2])
	}

	// Next, multiply var2 by the remaining digit pairs from var1, adding the results to dig[] and
	// normalizing whenever there is a risk of any dig[] entry overflowing.
	for i1--; i1 >= 0; i1-- {
		var1digitpair = uint32(int(var1digits[2*i1])*nbase + int(var1digits[2*i1+1]))
		if var1digitpair == 0 {
			continue
		}

		// Time to normalize?
		maxdig += uint64(var1digitpair)
		if maxdig > pairLimit {
			// Yes, do it (to base NBASE^2)
			var carry uint64
			for i := resNdigitpairs - 1; i >= 0; i-- {
				newdig := dig[i] + carry
				if newdig >= nbaseSqr {
					carry = newdig / nbaseSqr
					newdig -= carry * nbaseSqr
				} else {
					carry = 0
				}
				dig[i] = newdig
			}
			// Reset maxdig to indicate new worst-case
			maxdig = 1 + uint64(var1digitpair)
		}

		// Multiply and add
		i2limit = min(var2ndigitpairs, resNdigitpairs-i1-pairOffset)
		digOff = dig[i1+pairOffset:]
		for i2 = 0; i2 < i2limit; i2++ {
			digOff[i2] += uint64(var1digitpair) * uint64(var2digitpairs[i2])
		}
	}

	// Final carry propagation pass: normalize back to base NBASE^2 and build the base-NBASE digits.
	resDigits := make([]int16, resNdigits)
	var carry uint64
	for i := resNdigitpairs - 1; i >= 0; i-- {
		newdig := dig[i] + carry
		if newdig >= nbaseSqr {
			carry = newdig / nbaseSqr
			newdig -= carry * nbaseSqr
		} else {
			carry = 0
		}
		resDigits[2*i+1] = int16(uint32(newdig) % nbase)
		resDigits[2*i] = int16(uint32(newdig) / nbase)
	}

	result := Var{digits: resDigits, weight: resWeight, sign: resSign}

	// Round to target rscale (and set dscale), then strip leading and trailing zeroes.
	result.round(rscale)
	result.strip()
	return result
}

// mulVarShort is mul_var_short: the exact product when var1 has 1-6 digits and var2 at least as
// many. The C code unrolls the column sums per length of var1; this loop adds the same products
// (at most 6 * 9999^2 plus a carry, which fits uint32) in the same order.
func mulVarShort(var1, var2 Var) Var {
	var1ndigits := len(var1.digits)
	var2ndigits := len(var2.digits)

	resSign := signNeg
	if var1.sign == var2.sign {
		resSign = signPos
	}
	resWeight := var1.weight + var2.weight + 1
	resNdigits := var1ndigits + var2ndigits
	res := make([]int16, resNdigits)

	// The k'th result digit consists of the sum of the products var1digits[i1] * var2digits[i2]
	// for which k = i1 + i2 + 1, plus the carry from digit k+1.
	var carry uint32
	for k := resNdigits - 1; k >= 0; k-- {
		term := carry
		for i1 := max(0, k-var2ndigits); i1 <= min(var1ndigits-1, k-1); i1++ {
			term += uint32(var1.digits[i1]) * uint32(var2.digits[k-1-i1])
		}
		res[k] = int16(term % nbase)
		carry = term / nbase
	}

	result := Var{digits: res, weight: resWeight, sign: resSign, dscale: var1.dscale + var2.dscale}
	result.strip()
	return result
}

// Mul is numeric_mul, including the rules for NaN and the infinities. The product is exact; if it
// has more decimals than a numeric can display it is rounded to 16383.
func Mul(a, b Var) (Var, error) {
	if a.special() || b.special() {
		if a.IsNaN() || b.IsNaN() {
			return constNaN, nil
		}
		// The sign of the result is the product of the signs; 0 * Inf is NaN.
		s := signInternal(a) * signInternal(b)
		switch s {
		case 0:
			return constNaN, nil
		case 1:
			return constPInf, nil
		}
		return constNInf, nil
	}
	r := mulVar(a, b, a.dscale+b.dscale)
	if r.dscale > maxDscale {
		r.round(maxDscale)
	}
	return r.finish()
}
