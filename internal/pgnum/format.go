package pgnum

// String is numeric_out: PostgreSQL's text for the value, with its display scale.
func (v Var) String() string {
	switch v.sign {
	case signNaN:
		return "NaN"
	case signPInf:
		return "Infinity"
	case signNInf:
		return "-Infinity"
	}
	return string(v.appendText(nil))
}

// appendText is get_str_from_var: the value to dscale decimals.
func (v Var) appendText(b []byte) []byte {
	dscale := v.dscale
	ndigits := len(v.digits)
	if v.sign == signNeg {
		b = append(b, '-')
	}

	// All digits before the decimal point.
	var d int
	if v.weight < 0 {
		d = v.weight + 1
		b = append(b, '0')
	} else {
		for d = 0; d <= v.weight; d++ {
			var dig int
			if d < ndigits {
				dig = int(v.digits[d])
			}
			// In the first digit, suppress extra leading decimal zeroes.
			putit := d > 0
			d1 := dig / 1000
			dig -= d1 * 1000
			putit = putit || d1 > 0
			if putit {
				b = append(b, byte(d1)+'0')
			}
			d1 = dig / 100
			dig -= d1 * 100
			putit = putit || d1 > 0
			if putit {
				b = append(b, byte(d1)+'0')
			}
			d1 = dig / 10
			dig -= d1 * 10
			putit = putit || d1 > 0
			if putit {
				b = append(b, byte(d1)+'0')
			}
			b = append(b, byte(dig)+'0')
		}
	}

	// The decimal point and the digits after it: a multiple of DEC_DIGITS of them, then cut.
	if dscale > 0 {
		b = append(b, '.')
		end := len(b) + dscale
		for i := 0; i < dscale; d, i = d+1, i+decDigits {
			var dig int
			if d >= 0 && d < ndigits {
				dig = int(v.digits[d])
			}
			d1 := dig / 1000
			dig -= d1 * 1000
			b = append(b, byte(d1)+'0')
			d1 = dig / 100
			dig -= d1 * 100
			b = append(b, byte(d1)+'0')
			d1 = dig / 10
			dig -= d1 * 10
			b = append(b, byte(d1)+'0', byte(dig)+'0')
		}
		b = b[:end]
	}
	return b
}
