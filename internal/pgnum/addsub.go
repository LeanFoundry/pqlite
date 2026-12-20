package pgnum

// cmpAbs is cmp_abs_common on the digits of two values: -1, 0 or 1 for |a| < |b|, |a| == |b|,
// |a| > |b|.
func cmpAbs(d1 []int16, w1 int, d2 []int16, w2 int) int {
	i1, i2 := 0, 0

	// Check any digits before the first common digit.
	for w1 > w2 && i1 < len(d1) {
		if d1[i1] != 0 {
			return 1
		}
		i1++
		w1--
	}
	for w2 > w1 && i2 < len(d2) {
		if d2[i2] != 0 {
			return -1
		}
		i2++
		w2--
	}

	// Now either w1 == w2 or we have run out of digits.
	if w1 == w2 {
		for i1 < len(d1) && i2 < len(d2) {
			if stat := int(d1[i1]) - int(d2[i2]); stat != 0 {
				if stat > 0 {
					return 1
				}
				return -1
			}
			i1++
			i2++
		}
	}

	// One side has run out of digits; a remaining nonzero digit makes that side larger.
	for ; i1 < len(d1); i1++ {
		if d1[i1] != 0 {
			return 1
		}
	}
	for ; i2 < len(d2); i2++ {
		if d2[i2] != 0 {
			return -1
		}
	}
	return 0
}

func cmpAbsVar(a, b Var) int { return cmpAbs(a.digits, a.weight, b.digits, b.weight) }

// cmpVar is cmp_var for two finite values in stored form.
func cmpVar(a, b Var) int {
	if len(a.digits) == 0 {
		if len(b.digits) == 0 {
			return 0
		}
		if b.sign == signNeg {
			return 1
		}
		return -1
	}
	if len(b.digits) == 0 {
		if a.sign == signPos {
			return 1
		}
		return -1
	}
	if a.sign == signPos {
		if b.sign == signNeg {
			return 1
		}
		return cmpAbsVar(a, b)
	}
	if b.sign == signPos {
		return -1
	}
	return cmpAbsVar(b, a)
}

// addAbs is add_abs: |a| + |b| with the larger display scale. The sign of the result is unset.
func addAbs(a, b Var) Var {
	resWeight := max(a.weight, b.weight) + 1
	resDscale := max(a.dscale, b.dscale)

	// rscale in base-NBASE digits
	rscale1 := len(a.digits) - a.weight - 1
	rscale2 := len(b.digits) - b.weight - 1
	resRscale := max(rscale1, rscale2)

	resNdigits := resRscale + resWeight + 1
	if resNdigits <= 0 {
		resNdigits = 1
	}
	res := make([]int16, resNdigits)

	i1 := resRscale + a.weight + 1
	i2 := resRscale + b.weight + 1
	carry := 0
	for i := resNdigits - 1; i >= 0; i-- {
		i1--
		i2--
		if i1 >= 0 && i1 < len(a.digits) {
			carry += int(a.digits[i1])
		}
		if i2 >= 0 && i2 < len(b.digits) {
			carry += int(b.digits[i2])
		}
		if carry >= nbase {
			res[i] = int16(carry - nbase)
			carry = 1
		} else {
			res[i] = int16(carry)
			carry = 0
		}
	}

	r := Var{digits: res, weight: resWeight, dscale: resDscale}
	r.strip()
	return r
}

// subAbs is sub_abs: |a| - |b| for |a| >= |b|, with the larger display scale. The sign of the
// result is unset.
func subAbs(a, b Var) Var {
	resWeight := a.weight
	resDscale := max(a.dscale, b.dscale)

	rscale1 := len(a.digits) - a.weight - 1
	rscale2 := len(b.digits) - b.weight - 1
	resRscale := max(rscale1, rscale2)

	resNdigits := resRscale + resWeight + 1
	if resNdigits <= 0 {
		resNdigits = 1
	}
	res := make([]int16, resNdigits)

	i1 := resRscale + a.weight + 1
	i2 := resRscale + b.weight + 1
	borrow := 0
	for i := resNdigits - 1; i >= 0; i-- {
		i1--
		i2--
		if i1 >= 0 && i1 < len(a.digits) {
			borrow += int(a.digits[i1])
		}
		if i2 >= 0 && i2 < len(b.digits) {
			borrow -= int(b.digits[i2])
		}
		if borrow < 0 {
			res[i] = int16(borrow + nbase)
			borrow = -1
		} else {
			res[i] = int16(borrow)
			borrow = 0
		}
	}

	r := Var{digits: res, weight: resWeight, dscale: resDscale}
	r.strip()
	return r
}

// zeroScaled is zero_var with a display scale.
func zeroScaled(dscale int) Var { return Var{dscale: dscale} }

func signed(v Var, s sign) Var {
	v.sign = s
	return v
}

// addVar is add_var for two finite values.
func addVar(a, b Var) Var {
	if a.sign == signPos {
		if b.sign == signPos {
			return signed(addAbs(a, b), signPos)
		}
		// a is positive, b is negative: compare the absolute values.
		switch cmpAbsVar(a, b) {
		case 0:
			return zeroScaled(max(a.dscale, b.dscale))
		case 1:
			return signed(subAbs(a, b), signPos)
		}
		return signed(subAbs(b, a), signNeg)
	}
	if b.sign == signPos {
		switch cmpAbsVar(a, b) {
		case 0:
			return zeroScaled(max(a.dscale, b.dscale))
		case 1:
			return signed(subAbs(a, b), signNeg)
		}
		return signed(subAbs(b, a), signPos)
	}
	return signed(addAbs(a, b), signNeg) // both negative
}

// subVar is sub_var for two finite values.
func subVar(a, b Var) Var {
	if a.sign == signPos {
		if b.sign == signNeg {
			return signed(addAbs(a, b), signPos)
		}
		// both positive
		switch cmpAbsVar(a, b) {
		case 0:
			return zeroScaled(max(a.dscale, b.dscale))
		case 1:
			return signed(subAbs(a, b), signPos)
		}
		return signed(subAbs(b, a), signNeg)
	}
	if b.sign == signNeg {
		// both negative
		switch cmpAbsVar(a, b) {
		case 0:
			return zeroScaled(max(a.dscale, b.dscale))
		case 1:
			return signed(subAbs(a, b), signNeg)
		}
		return signed(subAbs(b, a), signPos)
	}
	return signed(addAbs(a, b), signNeg) // a is negative, b is positive
}

// Add is numeric_add, including the rules for NaN and the infinities.
func Add(a, b Var) (Var, error) {
	if a.special() || b.special() {
		switch {
		case a.IsNaN() || b.IsNaN():
			return constNaN, nil
		case a.sign == signPInf:
			if b.sign == signNInf {
				return constNaN, nil // Inf + -Inf
			}
			return constPInf, nil
		case a.sign == signNInf:
			if b.sign == signPInf {
				return constNaN, nil // -Inf + Inf
			}
			return constNInf, nil
		case b.sign == signPInf: // a is finite, so b is not
			return constPInf, nil
		}
		return constNInf, nil
	}
	return addVar(a, b).finish()
}

// Sub is numeric_sub, including the rules for NaN and the infinities.
func Sub(a, b Var) (Var, error) {
	if a.special() || b.special() {
		switch {
		case a.IsNaN() || b.IsNaN():
			return constNaN, nil
		case a.sign == signPInf:
			if b.sign == signPInf {
				return constNaN, nil // Inf - Inf
			}
			return constPInf, nil
		case a.sign == signNInf:
			if b.sign == signNInf {
				return constNaN, nil // -Inf - -Inf
			}
			return constNInf, nil
		case b.sign == signPInf: // a is finite, so b is not
			return constNInf, nil
		}
		return constPInf, nil
	}
	return subVar(a, b).finish()
}

// Cmp is cmp_numerics, the btree comparison: NaN equals NaN and is larger than everything else,
// including Infinity. It returns -1, 0 or 1.
func Cmp(a, b Var) int {
	if a.special() {
		switch a.sign {
		case signNaN:
			if b.IsNaN() {
				return 0
			}
			return 1
		case signPInf:
			if b.IsNaN() {
				return -1
			}
			if b.sign == signPInf {
				return 0
			}
			return 1
		}
		if b.sign == signNInf { // a is -Infinity
			return 0
		}
		return -1
	}
	if b.special() {
		if b.sign == signNInf {
			return 1
		}
		return -1
	}
	return cmpVar(a, b)
}
