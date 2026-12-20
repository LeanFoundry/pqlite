package pgnum

import "github.com/LeanFoundry/pqlite/internal/pgerr"

var (
	constOne      = Var{digits: []int16{1}}
	constMinusOne = Var{digits: []int16{1}, sign: signNeg}
)

// signInternal is numeric_sign_internal: -1, 0 or 1 for a value that is not NaN.
func signInternal(v Var) int {
	switch {
	case v.sign == signPInf:
		return 1
	case v.sign == signNInf:
		return -1
	case len(v.digits) == 0:
		return 0
	case v.sign == signNeg:
		return -1
	}
	return 1
}

// ceilVar is ceil_var: the smallest integer greater than or equal to v.
func ceilVar(v Var) Var {
	tmp := v.clone()
	tmp.trunc(0)
	if v.sign == signPos && cmpVar(v, tmp) != 0 {
		tmp = addVar(tmp, constOne)
	}
	return tmp
}

// floorVar is floor_var: the largest integer less than or equal to v.
func floorVar(v Var) Var {
	tmp := v.clone()
	tmp.trunc(0)
	if v.sign == signNeg && cmpVar(v, tmp) != 0 {
		tmp = subVar(tmp, constOne)
	}
	return tmp
}

// gcdVar is gcd_var: the greatest common divisor by the Euclidean algorithm, with the larger
// display scale of the two inputs.
func gcdVar(var1, var2 Var) (Var, error) {
	resDscale := max(var1.dscale, var2.dscale)

	// Arrange for var1 to be the number with the greater absolute value.
	cmp := cmpAbsVar(var1, var2)
	if cmp < 0 {
		var1, var2 = var2, var1
	}

	// Also avoid the modulo if the inputs have the same absolute value, or if the smaller input
	// is zero.
	if cmp == 0 || len(var2.digits) == 0 {
		result := var1.clone()
		result.sign = signPos
		result.dscale = resDscale
		return result, nil
	}

	tmpArg := var1
	result := var2
	for {
		mod, err := modVar(tmpArg, result)
		if err != nil {
			return Var{}, err
		}
		if len(mod.digits) == 0 {
			break
		}
		tmpArg = result
		result = mod
	}
	result = result.clone()
	result.sign = signPos
	result.dscale = resDscale
	return result, nil
}

// Abs is numeric_abs: the display scale is kept and -Infinity becomes Infinity.
func Abs(v Var) Var {
	switch v.sign {
	case signNInf:
		return constPInf
	case signNeg:
		v = v.clone()
		v.sign = signPos
		return v
	}
	return v.clone()
}

// Neg is numeric_uminus: the sign flips unless the value is zero or NaN.
func Neg(v Var) Var {
	switch {
	case v.sign == signPInf:
		return constNInf
	case v.sign == signNInf:
		return constPInf
	case v.special() || len(v.digits) == 0:
		return v.clone()
	}
	v = v.clone()
	if v.sign == signPos {
		v.sign = signNeg
	} else {
		v.sign = signPos
	}
	return v
}

// Sign is numeric_sign: -1, 0 or 1, and NaN for NaN. The infinities give -1 and 1.
func Sign(v Var) Var {
	if v.IsNaN() {
		return constNaN
	}
	switch signInternal(v) {
	case 0:
		return Var{}
	case 1:
		return constOne.clone()
	}
	return constMinusOne.clone()
}

// Ceil is numeric_ceil.
func Ceil(v Var) (Var, error) {
	if v.special() {
		return v, nil
	}
	return ceilVar(v).finish()
}

// Floor is numeric_floor.
func Floor(v Var) (Var, error) {
	if v.special() {
		return v, nil
	}
	return floorVar(v).finish()
}

// Gcd is numeric_gcd: NaN if either argument is NaN or an infinity.
func Gcd(a, b Var) (Var, error) {
	if a.special() || b.special() {
		return constNaN, nil
	}
	r, err := gcdVar(a, b)
	if err != nil {
		return Var{}, err
	}
	return r.finish()
}

// Lcm is numeric_lcm: abs(x / gcd(x, y) * y), zero if either input is zero, with a display scale no
// smaller than either input's.
func Lcm(a, b Var) (Var, error) {
	if a.special() || b.special() {
		return constNaN, nil
	}
	var result Var
	if len(a.digits) == 0 || len(b.digits) == 0 {
		result = Var{}
	} else {
		g, err := gcdVar(a, b)
		if err != nil {
			return Var{}, err
		}
		// The division is exact, so the LCM is an integral multiple of both x and y.
		q, err := divVar(a, g, 0, false, true)
		if err != nil {
			return Var{}, err
		}
		result = mulVar(b, q, b.dscale)
		result.sign = signPos
	}
	result.dscale = max(a.dscale, b.dscale)
	return result.finish()
}

// Fac is numeric_fac: n!, an error for a negative n or a result that overflows numeric.
func Fac(n int64) (Var, error) {
	if n < 0 {
		return Var{}, pgerr.New(pgerr.NumericValueOutOfRange, "factorial of a negative number is undefined")
	}
	if n <= 1 {
		return constOne.clone(), nil
	}
	// Fail immediately if the result would overflow
	if n > 32177 {
		return Var{}, errOverflow()
	}
	result := fromInt64(n)
	for n = n - 1; n > 1; n-- {
		result = mulVar(result, fromInt64(n), 0)
	}
	return result.finish()
}

// Scale is numeric_scale: the display scale, and false (NULL) for NaN and the infinities.
func Scale(v Var) (int32, bool) {
	if v.special() {
		return 0, false
	}
	return int32(v.dscale), true
}

// getMinScale is get_min_scale: the smallest scale that represents v without loss.
func getMinScale(v Var) int {
	// Ordinarily the value is stripped so that the last digit is nonzero, but do not rely on it.
	lastDigitPos := len(v.digits) - 1
	for lastDigitPos >= 0 && v.digits[lastDigitPos] == 0 {
		lastDigitPos--
	}
	if lastDigitPos < 0 {
		return 0 // result if input is zero
	}

	// compute minScale assuming that last digit has no zeroes
	minScale := (lastDigitPos - v.weight) * decDigits

	// We could get a negative result if there are no digits after the decimal point; then the
	// minimum scale is zero.
	if minScale <= 0 {
		return 0
	}
	// Reduce minScale if trailing digits in the last digit are zero.
	for lastDigit := v.digits[lastDigitPos]; lastDigit%10 == 0; lastDigit /= 10 {
		minScale--
	}
	return minScale
}

// MinScaleOf is numeric_min_scale (named so because MinScale is the typmod limit): the scale needed to represent v without loss, and false (NULL)
// for NaN and the infinities.
func MinScaleOf(v Var) (int32, bool) {
	if v.special() {
		return 0, false
	}
	return int32(getMinScale(v)), true
}

// TrimScale is numeric_trim_scale: v with its display scale reduced to its minimum scale.
func TrimScale(v Var) (Var, error) {
	if v.special() {
		return v, nil
	}
	r := v.clone()
	r.dscale = getMinScale(r)
	return r.finish()
}

func errBucket(msg string) error {
	return pgerr.New(pgerr.InvalidArgumentForWidthBucketFunction, "%s", msg)
}

// WidthBucket is width_bucket_numeric: the bucket of operand in an equiwidth histogram of count
// buckets between bound1 and bound2. Below the lower bound the bucket is 0; at or above the upper
// bound it is count+1.
func WidthBucket(operand, bound1, bound2 Var, count int32) (int32, error) {
	if count <= 0 {
		return 0, errBucket("count must be greater than zero")
	}
	if operand.special() || bound1.special() || bound2.special() {
		if operand.IsNaN() || bound1.IsNaN() || bound2.IsNaN() {
			return 0, errBucket("operand, lower bound, and upper bound cannot be NaN")
		}
		// "operand" may be infinite; Cmp copes
		if bound1.IsInf() || bound2.IsInf() {
			return 0, errBucket("lower and upper bounds must be finite")
		}
	}

	// Convert count to a numeric, for ease of use later
	countVar := fromInt64(int64(count))

	var result Var
	switch Cmp(bound1, bound2) {
	case 0:
		return 0, errBucket("lower bound cannot equal upper bound")
	case -1: // bound1 < bound2
		switch {
		case Cmp(operand, bound1) < 0:
			result = Var{}
		case Cmp(operand, bound2) >= 0:
			result = addVar(countVar, constOne)
		default:
			result = computeBucket(operand, bound1, bound2, countVar)
		}
	default: // bound1 > bound2
		switch {
		case Cmp(operand, bound1) > 0:
			result = Var{}
		case Cmp(operand, bound2) <= 0:
			result = addVar(countVar, constOne)
		default:
			result = computeBucket(operand, bound1, bound2, countVar)
		}
	}

	// if result exceeds the range of a legal int4, error (numericvar_to_int32)
	val, ok := result.Int64()
	if !ok || val < -(1<<31) || val > 1<<31-1 {
		return 0, pgerr.New(pgerr.NumericValueOutOfRange, "integer out of range")
	}
	return int32(val), nil
}

// computeBucket is compute_bucket: operand is inside the bucket range. Per the SQL spec the result
// is ((operand - bound1) * count) / (bound2 - bound1) + 1 with floor division, which keeps it in
// 1..count; multiplying by count before dividing avoids roundoff error.
func computeBucket(operand, bound1, bound2, countVar Var) Var {
	operandVar := subVar(operand, bound1)
	bound2Var := subVar(bound2, bound1)

	operandVar = mulVar(operandVar, countVar, operandVar.dscale+countVar.dscale)
	// bound2 != bound1, so the division cannot fail.
	result, _ := divVar(operandVar, bound2Var, 0, false, true)
	return addVar(result, constOne)
}
