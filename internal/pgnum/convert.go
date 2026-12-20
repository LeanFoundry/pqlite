package pgnum

import "math"

// FromInt64 is int64_to_numericvar.
func FromInt64(n int64) Var { return fromInt64(n) }

func fromInt64(n int64) Var {
	var v Var
	var uval uint64
	if n < 0 {
		v.sign = signNeg
		uval = -uint64(n) // pg_abs_s64
	} else {
		uval = uint64(n)
	}
	if n == 0 {
		return v
	}
	var digits [5]int16 // an int64 has at most 19 decimal digits
	i := len(digits)
	for uval != 0 {
		i--
		digits[i] = int16(uval % nbase)
		uval /= nbase
	}
	v.digits = append([]int16(nil), digits[i:]...)
	v.weight = len(v.digits) - 1
	v.strip() // stored form, as int8_numeric sends it: 10000 is the digit 1 at weight 1
	return v
}

// Int64 is numericvar_to_int64: v rounded to the nearest integer (halves away from zero), and
// false if the result does not fit an int64 or v is NaN or an infinity.
func (v Var) Int64() (int64, bool) {
	if v.special() {
		return 0, false
	}
	r := v.clone()
	r.round(0)
	r.strip()
	ndigits := len(r.digits)
	if ndigits == 0 {
		return 0, true
	}

	// The loop assumes there are weight+1 digits before the decimal point, as stripped trailing
	// zero digits are real: 10000000000 is the digit 100 and weight 2.
	weight := r.weight

	// Accumulate as a negative number, so that INT64_MIN needs no special case.
	val := -int64(r.digits[0])
	for i := 1; i <= weight; i++ {
		if val < math.MinInt64/nbase { // pg_mul_s64_overflow(val, NBASE)
			return 0, false
		}
		val *= nbase
		if i < ndigits {
			if val < math.MinInt64+int64(r.digits[i]) { // pg_sub_s64_overflow
				return 0, false
			}
			val -= int64(r.digits[i])
		}
	}
	if r.sign != signNeg {
		if val == math.MinInt64 {
			return 0, false
		}
		val = -val
	}
	return val, true
}

// ValidSign reports whether s is a sign field numeric_recv accepts.
func ValidSign(s uint16) bool {
	switch sign(s) {
	case signPos, signNeg, signNaN, signPInf, signNInf:
		return true
	}
	return false
}

// FromWire is the end of numeric_recv: the value of the binary fields, which the caller has
// checked (ValidSign, dscale <= 0x3FFF, digits < 10000). Digits that dscale would hide are
// truncated away. The result is not in stored form: the caller must pass it through ApplyTypmod,
// which applies the typmod and finishes it.
func FromWire(weight int, s uint16, dscale int, digits []int16) Var {
	v := Var{sign: sign(s)}
	if v.special() {
		return v
	}
	v.digits = append([]int16(nil), digits...)
	v.weight = weight
	v.dscale = dscale
	v.trunc(dscale)
	return v
}

// AppendWire is numeric_send: ndigits, weight, sign, dscale and the digits, all 16 bits big-endian.
func (v Var) AppendWire(b []byte) []byte {
	put := func(x uint16) { b = append(b, byte(x>>8), byte(x)) }
	if v.special() {
		// PostgreSQL sends the dscale field read from the short header of a special value:
		// the flag bits of an infinity give a scale of 32, NaN 0.
		var dscale uint16
		if v.sign != signNaN {
			dscale = 32
		}
		put(0)
		put(0)
		put(uint16(v.sign))
		put(dscale)
		return b
	}
	put(uint16(len(v.digits)))
	put(uint16(int16(v.weight)))
	put(uint16(v.sign))
	put(uint16(v.dscale))
	for _, d := range v.digits {
		put(uint16(d))
	}
	return b
}
