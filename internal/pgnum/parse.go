package pgnum

import (
	"math"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Parse is numeric_in with the default typmod.
func Parse(s string) (Var, error) { return ParseTypmod(s, -1) }

func errSyntax(str string) error {
	return pgerr.New(pgerr.InvalidTextRepresentation, "invalid input syntax for type numeric: \"%s\"", str)
}

func isSpace(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isXDigit(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// hasPrefixFold is pg_strncasecmp(s, prefix, len(prefix)) == 0 for an ASCII lower-case prefix.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// ParseTypmod is numeric_in: it parses str, applies the typmod and returns the stored value. A C
// string ends at its first NUL, so a NUL in str ends the number as in PostgreSQL.
func ParseTypmod(str string, typmod int32) (Var, error) {
	at := func(i int) byte {
		if i < len(str) {
			return str[i]
		}
		return 0
	}
	cp := 0
	for at(cp) != 0 && isSpace(at(cp)) {
		cp++
	}
	numstart := cp
	sg := signPos
	if at(cp) == '+' {
		cp++
	} else if at(cp) == '-' {
		sg = signNeg
		cp++
	}

	if !isDigit(at(cp)) && at(cp) != '.' {
		var res Var
		switch {
		case hasPrefixFold(str[numstart:], "nan"):
			res = constNaN
			cp = numstart + 3
		case hasPrefixFold(str[cp:], "infinity"):
			res = infOf(sg)
			cp += 8
		case hasPrefixFold(str[cp:], "inf"):
			res = infOf(sg)
			cp += 3
		default:
			return Var{}, errSyntax(str)
		}
		if !onlySpaces(str, cp) {
			return Var{}, errSyntax(str)
		}
		return ApplyTypmod(res, typmod)
	}

	base := 10
	if at(cp) == '0' {
		switch at(cp + 1) {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
	}
	var value Var
	var err error
	if base == 10 {
		if value, cp, err = setVarFromStr(str, cp); err != nil {
			return Var{}, err
		}
		value.sign = sg
	} else if value, cp, err = setVarFromNonDecimalIntegerStr(str, cp+2, sg, base); err != nil {
		return Var{}, err
	}
	if !onlySpaces(str, cp) {
		return Var{}, errSyntax(str)
	}
	if err := applyTypmod(&value, typmod); err != nil {
		return Var{}, err
	}
	return value.finish()
}

func infOf(sg sign) Var {
	if sg == signPos {
		return constPInf
	}
	return constNInf
}

// onlySpaces reports whether nothing but white space follows position cp.
func onlySpaces(str string, cp int) bool {
	for ; cp < len(str) && str[cp] != 0; cp++ {
		if !isSpace(str[cp]) {
			return false
		}
	}
	return true
}

// setVarFromStr is set_var_from_str: it parses a decimal number at cp and returns the position
// after it.
func setVarFromStr(str string, cp int) (Var, int, error) {
	at := func(i int) byte {
		if i < len(str) {
			return str[i]
		}
		return 0
	}
	haveDP := false
	sg := signPos
	dweight := -1
	dscale := 0

	switch at(cp) {
	case '+':
		cp++
	case '-':
		sg = signNeg
		cp++
	}
	if at(cp) == '.' {
		haveDP = true
		cp++
	}
	if !isDigit(at(cp)) {
		return Var{}, 0, errSyntax(str)
	}

	decdigits := make([]byte, len(str)-cp+decDigits*2)
	i := decDigits // leading padding for digit alignment later
	for at(cp) != 0 {
		c := at(cp)
		if isDigit(c) {
			decdigits[i] = c - '0'
			i++
			cp++
			if !haveDP {
				dweight++
			} else {
				dscale++
			}
		} else if c == '.' {
			if haveDP {
				return Var{}, 0, errSyntax(str)
			}
			haveDP = true
			cp++
			if at(cp) == '_' { // a decimal point must not be followed by an underscore
				return Var{}, 0, errSyntax(str)
			}
		} else if c == '_' {
			cp++ // an underscore must be followed by more digits
			if !isDigit(at(cp)) {
				return Var{}, 0, errSyntax(str)
			}
		} else {
			break
		}
	}
	ddigits := i - decDigits
	// the trailing padding is already zero

	if at(cp) == 'e' || at(cp) == 'E' {
		var exponent int64
		neg := false
		cp++
		if at(cp) == '+' {
			cp++
		} else if at(cp) == '-' {
			neg = true
			cp++
		}
		if !isDigit(at(cp)) {
			return Var{}, 0, errSyntax(str)
		}
		for at(cp) != 0 {
			c := at(cp)
			if isDigit(c) {
				exponent = exponent*10 + int64(c-'0')
				cp++
				if exponent > math.MaxInt32/2 {
					return Var{}, 0, errOverflow()
				}
			} else if c == '_' {
				cp++
				if !isDigit(at(cp)) {
					return Var{}, 0, errSyntax(str)
				}
			} else {
				break
			}
		}
		if neg {
			exponent = -exponent
		}
		dweight += int(exponent)
		dscale -= int(exponent)
		if dscale < 0 {
			dscale = 0
		}
	}

	// Convert the pure-decimal representation to base NBASE: offset is the number of decimal
	// zeroes to insert before the first given digit to align the first NBASE digit.
	var weight int
	if dweight >= 0 {
		weight = (dweight+1+decDigits-1)/decDigits - 1
	} else {
		weight = -((-dweight-1)/decDigits + 1)
	}
	offset := (weight+1)*decDigits - (dweight + 1)
	ndigits := (ddigits + offset + decDigits - 1) / decDigits

	digits := make([]int16, ndigits)
	i = decDigits - offset
	for k := range digits {
		digits[k] = int16(((int(decdigits[i])*10+int(decdigits[i+1]))*10+int(decdigits[i+2]))*10 + int(decdigits[i+3]))
		i += decDigits
	}
	v := Var{digits: digits, weight: weight, dscale: dscale, sign: sg}
	v.strip()
	return v, cp, nil
}

func xdigitValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	}
	return int(c-'A') + 10
}

// setVarFromNonDecimalIntegerStr is set_var_from_non_decimal_integer_str: cp is after the sign and
// the 0x, 0o or 0b prefix.
func setVarFromNonDecimalIntegerStr(str string, cp int, sg sign, base int) (Var, int, error) {
	at := func(i int) byte {
		if i < len(str) {
			return str[i]
		}
		return 0
	}
	validDigit := func(c byte) bool {
		switch base {
		case 16:
			return isXDigit(c)
		case 8:
			return c >= '0' && c <= '7'
		}
		return c == '0' || c == '1'
	}
	firstdigit := cp
	var dest Var

	// Digits are processed in groups that fit in int64: tmp is the value of the group, mul is
	// base^n for the n digits of the group.
	var tmp, mul int64 = 0, 1
	flush := func() bool {
		dest = addVar(mulVar(dest, fromInt64(mul), 0), fromInt64(tmp))
		return dest.weight <= maxWeight
	}
	for at(cp) != 0 {
		c := at(cp)
		if validDigit(c) {
			if mul > math.MaxInt64/int64(base) {
				if !flush() {
					return Var{}, 0, errOverflow()
				}
				tmp, mul = 0, 1
			}
			tmp = tmp*int64(base) + int64(xdigitValue(c))
			mul *= int64(base)
			cp++
		} else if c == '_' {
			cp++ // an underscore must be followed by more digits
			if !validDigit(at(cp)) {
				return Var{}, 0, errSyntax(str)
			}
		} else {
			break
		}
	}
	if cp == firstdigit {
		return Var{}, 0, errSyntax(str)
	}
	if !flush() {
		return Var{}, 0, errOverflow()
	}
	dest.sign = sg
	return dest, cp, nil
}
