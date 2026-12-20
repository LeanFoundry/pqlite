package pgnum

import (
	"math"
	"math/bits"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

const (
	divGuard = 4 // DIV_GUARD_DIGITS

	// signedLimit is the value of maxdiv above which the dividend[] entries could overflow int64.
	signedLimit = (math.MaxInt64 - math.MaxInt64/nbaseSqr - 1) / (nbaseSqr - 1)

	minSigDigits    = 16           // NUMERIC_MIN_SIG_DIGITS
	maxDisplayScale = MaxPrecision // NUMERIC_MAX_DISPLAY_SCALE
)

func errDivZero() error { return pgerr.New(pgerr.DivisionByZero, "division by zero") }

// normDigit is the carry step of div_var: it brings newdig into 0..NBASE^2-1 and returns the carry.
func normDigit(newdig int64) (int64, int64) {
	var carry int64
	if newdig < 0 {
		carry = -((-newdig - 1) / nbaseSqr) - 1
		newdig -= carry * nbaseSqr
	} else if newdig >= nbaseSqr {
		carry = newdig / nbaseSqr
		newdig -= carry * nbaseSqr
	}
	return newdig, carry
}

// divVar is div_var: var1 / var2 to rscale decimals, rounded if round is set and truncated towards
// zero otherwise. With exact the result is exact to rscale; without it the quotient digits are
// approximated to rscale plus DIV_GUARD_DIGITS digits, which can be off by one in the last digit.
func divVar(var1, var2 Var, rscale int, round, exact bool) (Var, error) {
	var1ndigits := len(var1.digits)
	var2ndigits := len(var2.digits)

	// Division by zero check; we must not be handed an unnormalized divisor.
	if var2ndigits == 0 || var2.digits[0] == 0 {
		return Var{}, errDivZero()
	}

	// If the divisor has just one or two digits, use fast short division.
	if var2ndigits <= 2 {
		idivisor := int(var2.digits[0])
		idivisorWeight := var2.weight
		if var2ndigits == 2 {
			idivisor = idivisor*nbase + int(var2.digits[1])
			idivisorWeight--
		}
		if var2.sign == signNeg {
			idivisor = -idivisor
		}
		return divVarInt(var1, idivisor, idivisorWeight, rscale, round)
	}
	// Three or four digits fit an int64 (the C code does this where it has 128-bit integers).
	if var2ndigits <= 4 {
		idivisor := int64(var2.digits[0])
		idivisorWeight := var2.weight
		for i := 1; i < var2ndigits; i++ {
			idivisor = idivisor*nbase + int64(var2.digits[i])
			idivisorWeight--
		}
		if var2.sign == signNeg {
			idivisor = -idivisor
		}
		return divVarInt64(var1, idivisor, idivisorWeight, rscale, round)
	}

	// Otherwise, perform full long division.

	// Result zero check
	if var1ndigits == 0 {
		return zeroScaled(rscale), nil
	}

	// The approximate computation is only faster when var2 is long enough.
	if var2ndigits <= 2*(divGuard+2) {
		exact = true
	}

	// Determine the result sign, weight and number of digits to calculate. The weight figured here
	// is correct if the emitted quotient has no leading zero digits; otherwise strip fixes it.
	resSign := signNeg
	if var1.sign == var2.sign {
		resSign = signPos
	}
	resWeight := var1.weight - var2.weight + 1
	// The number of accurate result digits we need to produce:
	resNdigits := resWeight + 1 + (rscale+decDigits-1)/decDigits
	// ... but always at least 1
	resNdigits = max(resNdigits, 1)
	// If rounding needed, figure one more digit to ensure correct result
	if round {
		resNdigits++
	}
	// Add guard digits for roundoff error when producing approx result
	if !exact {
		resNdigits += divGuard
	}

	// The computation is done in base NBASE^2, so the input digits are processed in pairs.
	var1ndigitpairs := (var1ndigits + 1) / 2
	var2ndigitpairs := (var2ndigits + 1) / 2
	resNdigitpairs := (resNdigits + 1) / 2
	resNdigits = 2 * resNdigitpairs

	var divNdigitpairs int
	if exact {
		divNdigitpairs = resNdigitpairs + var2ndigitpairs
		var1ndigitpairs = min(var1ndigitpairs, divNdigitpairs)
	} else {
		divNdigitpairs = resNdigitpairs
		var1ndigitpairs = min(var1ndigitpairs, divNdigitpairs)
		var2ndigitpairs = min(var2ndigitpairs, divNdigitpairs)
	}

	// The working dividend has one extra entry, zero and not counted in divNdigitpairs, so that
	// the main loop can read and write the (qi+1)'th digit in the approximate case.
	dividend := make([]int64, divNdigitpairs+1)
	divisor := make([]int32, var2ndigitpairs)

	// load var1 into dividend[0 .. var1ndigitpairs-1], the rest stays zero
	var i int
	for i = 0; i < var1ndigitpairs-1; i++ {
		dividend[i] = int64(int(var1.digits[2*i])*nbase + int(var1.digits[2*i+1]))
	}
	if 2*i+1 < var1ndigits {
		dividend[i] = int64(int(var1.digits[2*i])*nbase + int(var1.digits[2*i+1]))
	} else {
		dividend[i] = int64(int(var1.digits[2*i]) * nbase)
	}

	// load var2 into divisor[0 .. var2ndigitpairs-1]
	for i = 0; i < var2ndigitpairs-1; i++ {
		divisor[i] = int32(int(var2.digits[2*i])*nbase + int(var2.digits[2*i+1]))
	}
	if 2*i+1 < var2ndigits {
		divisor[i] = int32(int(var2.digits[2*i])*nbase + int(var2.digits[2*i+1]))
	} else {
		divisor[i] = int32(int(var2.digits[2*i]) * nbase)
	}

	// Each quotient digit is estimated in floating point from the first 2 base-NBASE^2 digits of
	// the (current) dividend and divisor. The conversions are explicit so that no fused
	// multiply-add changes the rounding.
	fdivisor := float64(float64(divisor[0]) * nbaseSqr)
	if var2ndigitpairs > 1 {
		fdivisor += float64(divisor[1])
	}
	fdivisorinverse := 1.0 / fdivisor

	// maxdiv tracks the maximum possible absolute value of any dividend[] entry divided by
	// NBASE^2-1; when it threatens to overflow int64 the carries are propagated.
	maxdiv := int64(1)

	quotientDigit := func(qi int) int32 {
		fdividend := float64(float64(dividend[qi]) * nbaseSqr)
		fdividend += float64(dividend[qi+1])
		fquotient := float64(fdividend * fdivisorinverse)
		if fquotient >= 0.0 {
			return int32(fquotient)
		}
		return int32(fquotient) - 1 // truncate towards -infinity
	}
	abs64 := func(q int32) int64 {
		if q < 0 {
			return -int64(q)
		}
		return int64(q)
	}

	// Outer loop computes next quotient digit, which goes in dividend[qi].
	var qi int
	for qi = 0; qi < resNdigitpairs; qi++ {
		qdigit := quotientDigit(qi)

		if qdigit != 0 {
			// Do we need to normalize now?
			maxdiv += abs64(qdigit)
			if maxdiv > signedLimit {
				// Yes, do it. Only the entries that earlier iterations touched need it.
				var carry int64
				for i = min(qi+var2ndigitpairs-2, divNdigitpairs-1); i > qi; i-- {
					dividend[i], carry = normDigit(dividend[i] + carry)
				}
				dividend[qi] += carry

				// All the dividend[] digits except possibly dividend[qi] are now in range.
				maxdiv = 1

				// Recompute the quotient digit since new info may have propagated into the top
				// two dividend digits.
				qdigit = quotientDigit(qi)
				maxdiv += abs64(qdigit)
			}

			// Subtract off the appropriate multiple of the divisor.
			if qdigit != 0 {
				istop := min(var2ndigitpairs, divNdigitpairs-qi)
				dividendQi := dividend[qi:]
				for i = 0; i < istop; i++ {
					dividendQi[i] -= int64(qdigit) * int64(divisor[i])
				}
			}
		}

		// The dividend digit we are about to replace might still be nonzero. Fold it into the next
		// digit position. dividend[qi] * NBASE^2 can overflow int64; the canceling overflow of the
		// sum keeps the result right, as in C.
		dividend[qi+1] += dividend[qi] * nbaseSqr

		dividend[qi] = int64(qdigit)
	}

	// If an exact result was requested, use the remainder to correct the approximate quotient. The
	// remainder is in dividend[], immediately after the quotient digits; it occupies
	// var2ndigitpairs - 1 digits, and is expanded down by one digit when normalized, so that it
	// fills the last var2ndigitpairs digits of the dividend array.
	if exact {
		remainder := dividend[qi:]
		var carry int64
		for i = var2ndigitpairs - 2; i >= 0; i-- {
			remainder[i+1], carry = normDigit(remainder[i] + carry)
		}
		remainder[0] = carry

		if remainder[0] < 0 {
			// The remainder is negative, so the approximate quotient is too large. Reduce the
			// quotient by one and add the divisor to the remainder until the remainder is
			// positive.
			for {
				// Add the divisor to the remainder
				carry = 0
				for i = var2ndigitpairs - 1; i > 0; i-- {
					newdig := remainder[i] + int64(divisor[i]) + carry
					if newdig >= nbaseSqr {
						remainder[i] = newdig - nbaseSqr
						carry = 1
					} else {
						remainder[i] = newdig
						carry = 0
					}
				}
				remainder[0] += int64(divisor[0]) + carry

				// Subtract 1 from the quotient (propagating carries later)
				dividend[qi-1]--

				if remainder[0] >= 0 {
					break
				}
			}
		} else {
			// The remainder is nonnegative. If it is greater than or equal to the divisor, the
			// approximate quotient is too small and must be corrected.
			for {
				less := false

				// Is remainder < divisor?
				for i = 0; i < var2ndigitpairs; i++ {
					if remainder[i] < int64(divisor[i]) {
						less = true
						break
					}
					if remainder[i] > int64(divisor[i]) {
						break // remainder > divisor
					}
				}
				if less {
					break // quotient is correct
				}

				// Subtract the divisor from the remainder
				carry = 0
				for i = var2ndigitpairs - 1; i > 0; i-- {
					newdig := remainder[i] - int64(divisor[i]) + carry
					if newdig < 0 {
						remainder[i] = newdig + nbaseSqr
						carry = -1
					} else {
						remainder[i] = newdig
						carry = 0
					}
				}
				remainder[0] = remainder[0] - int64(divisor[0]) + carry

				// Add 1 to the quotient (propagating carries later)
				dividend[qi-1]++
			}
		}
	}

	// The quotient digits were estimates that might have been off by one, so some may be out of
	// range: a final carry propagation pass normalizes back to base NBASE^2 and constructs the
	// base-NBASE result digits, still at full precision with guard digits.
	resDigits := make([]int16, resNdigits)
	var carry int64
	for i = resNdigitpairs - 1; i >= 0; i-- {
		var newdig int64
		newdig, carry = normDigit(dividend[i] + carry)
		resDigits[2*i+1] = int16(uint32(newdig) % nbase)
		resDigits[2*i] = int16(uint32(newdig) / nbase)
	}

	result := Var{digits: resDigits, weight: resWeight, sign: resSign}

	// Round or truncate to target rscale (and set dscale), then strip leading and trailing zeroes.
	if round {
		result.round(rscale)
	} else {
		result.trunc(rscale)
	}
	result.strip()
	return result, nil
}

// divVarInt is div_var_int: var / (ival * NBASE^ival_weight) by short division.
func divVarInt(v Var, ival, ivalWeight, rscale int, round bool) (Var, error) {
	if ival == 0 {
		return Var{}, errDivZero()
	}
	varNdigits := len(v.digits)

	// Result zero check
	if varNdigits == 0 {
		return zeroScaled(rscale), nil
	}

	var resSign sign
	if v.sign == signPos {
		resSign = signNeg
		if ival > 0 {
			resSign = signPos
		}
	} else {
		resSign = signPos
		if ival > 0 {
			resSign = signNeg
		}
	}
	resWeight := v.weight - ivalWeight
	resNdigits := resWeight + 1 + (rscale+decDigits-1)/decDigits
	resNdigits = max(resNdigits, 1)
	if round {
		resNdigits++
	}
	resDigits := make([]int16, resNdigits)

	digit := func(i int) uint32 {
		if i < varNdigits {
			return uint32(v.digits[i])
		}
		return 0
	}

	// Short division as in Knuth volume 2, section 4.3.1 exercise 16, except that the divisor may
	// exceed the internal base. The carry is at most divisor - 1, so it needs 64 bits if
	// divisor * NBASE exceeds UINT_MAX.
	if ival < 0 {
		ival = -ival
	}
	divisor := uint32(ival)

	if divisor <= math.MaxUint32/nbase {
		var carry uint32
		for i := range resDigits {
			carry = carry*nbase + digit(i)
			resDigits[i] = int16(carry / divisor)
			carry %= divisor
		}
	} else {
		var carry uint64
		for i := range resDigits {
			carry = carry*nbase + uint64(digit(i))
			resDigits[i] = int16(carry / uint64(divisor))
			carry %= uint64(divisor)
		}
	}

	result := Var{digits: resDigits, weight: resWeight, sign: resSign}
	if round {
		result.round(rscale)
	} else {
		result.trunc(rscale)
	}
	result.strip()
	return result, nil
}

// divVarInt64 is div_var_int64: divVarInt for a divisor of up to 16 decimal digits.
func divVarInt64(v Var, ival int64, ivalWeight, rscale int, round bool) (Var, error) {
	if ival == 0 {
		return Var{}, errDivZero()
	}
	varNdigits := len(v.digits)

	if varNdigits == 0 {
		return zeroScaled(rscale), nil
	}

	var resSign sign
	if v.sign == signPos {
		resSign = signNeg
		if ival > 0 {
			resSign = signPos
		}
	} else {
		resSign = signPos
		if ival > 0 {
			resSign = signNeg
		}
	}
	resWeight := v.weight - ivalWeight
	resNdigits := resWeight + 1 + (rscale+decDigits-1)/decDigits
	resNdigits = max(resNdigits, 1)
	if round {
		resNdigits++
	}
	resDigits := make([]int16, resNdigits)

	digit := func(i int) uint64 {
		if i < varNdigits {
			return uint64(v.digits[i])
		}
		return 0
	}

	// As in divVarInt, but the carry may need 128 bits if divisor * NBASE exceeds UINT64_MAX.
	var divisor uint64
	if ival < 0 {
		divisor = -uint64(ival) // i64abs
	} else {
		divisor = uint64(ival)
	}

	if divisor <= math.MaxUint64/nbase {
		var carry uint64
		for i := range resDigits {
			carry = carry*nbase + digit(i)
			resDigits[i] = int16(carry / divisor)
			carry %= divisor
		}
	} else {
		// carry < divisor, so carry * NBASE + digit / divisor is below NBASE + 1 and bits.Div64
		// cannot overflow.
		var carry uint64
		for i := range resDigits {
			hi, lo := bits.Mul64(carry, nbase)
			var c uint64
			lo, c = bits.Add64(lo, digit(i), 0)
			hi += c
			q, r := bits.Div64(hi, lo, divisor)
			resDigits[i] = int16(q)
			carry = r
		}
	}

	result := Var{digits: resDigits, weight: resWeight, sign: resSign}
	if round {
		result.round(rscale)
	} else {
		result.trunc(rscale)
	}
	result.strip()
	return result, nil
}

// selectDivScale is select_div_scale: the default result scale of a division, which gives at least
// NUMERIC_MIN_SIG_DIGITS significant digits but is not less than either input's display scale.
func selectDivScale(var1, var2 Var) int {
	// Get the actual (normalized) weight and first digit of each input.
	weight1 := 0 // values to use if var1 is zero
	var firstdigit1 int16
	for i, d := range var1.digits {
		firstdigit1 = d
		if d != 0 {
			weight1 = var1.weight - i
			break
		}
	}

	weight2 := 0 // values to use if var2 is zero
	var firstdigit2 int16
	for i, d := range var2.digits {
		firstdigit2 = d
		if d != 0 {
			weight2 = var2.weight - i
			break
		}
	}

	// Estimate weight of quotient. If the two first digits are equal, we can't be sure, but assume
	// that var1 is less than var2.
	qweight := weight1 - weight2
	if firstdigit1 <= firstdigit2 {
		qweight--
	}

	// Select result scale
	rscale := minSigDigits - qweight*decDigits
	rscale = max(rscale, var1.dscale)
	rscale = max(rscale, var2.dscale)
	rscale = max(rscale, 0) // NUMERIC_MIN_DISPLAY_SCALE
	rscale = min(rscale, maxDisplayScale)
	return rscale
}

// modVar is mod_var: var1 - trunc(var1 / var2) * var2.
func modVar(var1, var2 Var) (Var, error) {
	tmp, err := divVar(var1, var2, 0, false, true)
	if err != nil {
		return Var{}, err
	}
	tmp = mulVar(var2, tmp, var2.dscale)
	return subVar(var1, tmp), nil
}

// divModVar is div_mod_var: the truncated integer quotient and the remainder of var1 / var2. The
// remainder is precise to var2's dscale.
func divModVar(var1, var2 Var) (quot, rem Var, err error) {
	// Use divVar with exact = false to get an initial estimate for the integer quotient
	// (truncated towards zero). It might be slightly inaccurate, but it is corrected below.
	q, err := divVar(var1, var2, 0, false, false)
	if err != nil {
		return Var{}, Var{}, err
	}

	// Compute initial estimate of remainder using the quotient estimate.
	r := subVar(var1, mulVar(var2, q, var2.dscale))

	// Adjust the results if necessary: the remainder should have the same sign as var1, and its
	// absolute value should be less than the absolute value of var2.
	for len(r.digits) != 0 && r.sign != var1.sign {
		// The absolute value of the quotient is too large
		if var1.sign == var2.sign {
			q = subVar(q, constOne)
			r = addVar(r, var2)
		} else {
			q = addVar(q, constOne)
			r = subVar(r, var2)
		}
	}

	for cmpAbsVar(r, var2) >= 0 {
		// The absolute value of the quotient is too small
		if var1.sign == var2.sign {
			q = addVar(q, constOne)
			r = subVar(r, var2)
		} else {
			q = subVar(q, constOne)
			r = addVar(r, var2)
		}
	}
	return q, r, nil
}

// Div is numeric_div, including the rules for NaN and the infinities. The result scale comes from
// selectDivScale and the quotient is rounded.
func Div(a, b Var) (Var, error) {
	if a.special() || b.special() {
		return divSpecial(a, b)
	}
	rscale := selectDivScale(a, b)
	r, err := divVar(a, b, rscale, true, true)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}

// divSpecial is the NaN and infinity rules shared by numeric_div and numeric_div_trunc, for
// operands of which at least one is special. A finite value over an infinity is zero.
func divSpecial(a, b Var) (Var, error) {
	if a.IsNaN() || b.IsNaN() {
		return constNaN, nil
	}
	if a.IsInf() {
		if b.special() {
			return constNaN, nil // [-]Inf / [-]Inf
		}
		sb := signInternal(b)
		if sb == 0 {
			return Var{}, errDivZero()
		}
		if sb == signInternal(a) {
			return constPInf, nil
		}
		return constNInf, nil
	}
	// by here, a is finite, so b is not: POSIX would have us return zero or minus zero if a is
	// zero, and otherwise throw an underflow error; numeric has no underflow, so return zero.
	return Var{}, nil
}

// DivTrunc is numeric_div_trunc: the quotient truncated to an integer.
func DivTrunc(a, b Var) (Var, error) {
	if a.special() || b.special() {
		return divSpecial(a, b)
	}
	r, err := divVar(a, b, 0, false, true)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}

// Mod is numeric_mod. Following POSIX fmod, Infinity % x is NaN, except that only a zero divisor
// is an error, and x % Infinity is x.
func Mod(a, b Var) (Var, error) {
	if a.special() || b.special() {
		if a.IsNaN() || b.IsNaN() {
			return constNaN, nil
		}
		if a.IsInf() {
			if signInternal(b) == 0 {
				return Var{}, errDivZero()
			}
			return constNaN, nil // Inf % any nonzero = NaN
		}
		// b must be [-]Inf; the result is a regardless of the sign of b
		return a.clone(), nil
	}
	r, err := modVar(a, b)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}
