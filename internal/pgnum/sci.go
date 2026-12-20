package pgnum

import "fmt"

// powerTenInt is power_ten_int (numeric.c:11688): 10^exp, exactly.
func powerTenInt(exp int) Var {
	r := Var{digits: []int16{1}}
	if exp < 0 {
		r.dscale = -exp
		r.weight = (exp+1)/decDigits - 1
	} else {
		r.weight = exp / decDigits
	}
	for e := exp - r.weight*decDigits; e > 0; e-- {
		r.digits[0] *= 10
	}
	return r
}

// OutSci is numeric_out_sci (numeric.c:992) with get_str_from_var_sci (numeric.c:7804): v in scientific
// notation with scale decimals in the significand, such as "1.23e+04". A positive value has no sign.
func OutSci(v Var, scale int) (string, error) {
	switch v.sign {
	case signNaN:
		return "NaN", nil
	case signPInf:
		return "Infinity", nil
	case signNInf:
		return "-Infinity", nil
	}
	if scale < 0 {
		scale = 0
	}

	// The exponent that leaves one significant digit before the decimal point; zero has exponent 0.
	exponent := 0
	if len(v.digits) > 0 {
		exponent = (v.weight + 1) * decDigits
		// Compensate for the leading decimal zeroes of the first NBASE digit: DEC_DIGITS less
		// (int) log10(digits[0]), which is the number of its digits less one.
		l := 0
		for d := int(v.digits[0]); d >= 10; d /= 10 {
			l++
		}
		exponent -= decDigits - l
	}

	// Divide v by 10^exponent, rounding to scale decimals.
	sig, err := divVar(v, powerTenInt(exponent), scale, true, true)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%se%+03d", sig.String(), exponent), nil
}
