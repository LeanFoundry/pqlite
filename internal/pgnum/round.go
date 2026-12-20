package pgnum

// round is round_var: it rounds v to at most rscale decimals (rscale < 0 rounds before the
// decimal point) and sets dscale to rscale. It changes the digits of v in place.
func (v *Var) round(rscale int) {
	digits := v.digits
	v.dscale = rscale

	// decimal digits wanted
	di := (v.weight+1)*decDigits + rscale

	// If di = 0 the value loses all digits but could round up to 1 if its first extra digit is
	// >= 5. If di < 0 the result must be 0.
	if di < 0 {
		v.digits = nil
		v.weight = 0
		v.sign = signPos
		return
	}
	// NBASE digits wanted
	ndigits := (di + decDigits - 1) / decDigits
	// 0, or the number of decimal digits to keep in the last NBASE digit
	di %= decDigits

	if ndigits < len(digits) || (ndigits == len(digits) && di > 0) {
		n := ndigits // the new number of digits
		var carry int
		if di == 0 {
			if digits[ndigits] >= halfNBase {
				carry = 1
			}
		} else {
			// Must round within the last NBASE digit.
			pow10 := int(roundPowers[di])
			ndigits--
			extra := int(digits[ndigits]) % pow10
			digits[ndigits] -= int16(extra)
			if extra >= pow10/2 {
				pow10 += int(digits[ndigits])
				if pow10 >= nbase {
					pow10 -= nbase
					carry = 1
				}
				digits[ndigits] = int16(pow10)
			}
		}
		digits = digits[:n]

		// Propagate the carry if needed.
		for i := ndigits - 1; carry != 0; i-- {
			if i < 0 {
				// The carry made a new leading digit.
				digits = append([]int16{1}, digits...)
				v.weight++
				break
			}
			carry += int(digits[i])
			if carry >= nbase {
				digits[i] = int16(carry - nbase)
				carry = 1
			} else {
				digits[i] = int16(carry)
				carry = 0
			}
		}
		v.digits = digits
	}
}

// roundPowers is round_powers.
var roundPowers = [4]int16{0, 1000, 100, 10}

// trunc is trunc_var: it truncates v towards zero at rscale decimals and sets dscale to rscale.
// It changes the digits of v in place.
func (v *Var) trunc(rscale int) {
	v.dscale = rscale
	di := (v.weight+1)*decDigits + rscale

	// If di <= 0 the value loses all digits.
	if di <= 0 {
		v.digits = nil
		v.weight = 0
		v.sign = signPos
		return
	}
	ndigits := (di + decDigits - 1) / decDigits
	if ndigits <= len(v.digits) {
		v.digits = v.digits[:ndigits]
		di %= decDigits
		if di > 0 {
			// Must truncate within the last NBASE digit.
			pow10 := int(roundPowers[di])
			ndigits--
			v.digits[ndigits] -= int16(int(v.digits[ndigits]) % pow10)
		}
	}
}

// clampScale limits a scale argument as numeric_round and numeric_trunc do, so the calculations
// cannot overflow.
func clampScale(scale int32, minScale int) int {
	s := int(scale)
	return min(max(s, minScale), maxDscale)
}

// Round is numeric_round: v rounded to scale decimals; a negative scale rounds before the decimal
// point.
func Round(v Var, scale int32) (Var, error) {
	if v.special() {
		return v, nil
	}
	s := clampScale(scale, -(maxWeight+1)*decDigits-1)
	r := v.clone()
	r.round(s)
	if s < 0 { // no negative output dscale
		r.dscale = 0
	}
	return r.finish()
}

// Trunc is numeric_trunc: v truncated to scale decimals; a negative scale truncates before the
// decimal point.
func Trunc(v Var, scale int32) (Var, error) {
	if v.special() {
		return v, nil
	}
	s := clampScale(scale, -(maxWeight+1)*decDigits)
	r := v.clone()
	r.trunc(s)
	if s < 0 {
		r.dscale = 0
	}
	return r.finish()
}
