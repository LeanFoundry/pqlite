package pgtypes

import (
	"encoding/binary"
	"math"
	"math/big"
	mathbits "math/bits"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	register(floatType(pgoid.FLOAT4OID, "real", 32))
	register(floatType(pgoid.FLOAT8OID, "double precision", 64))
}

// floatType stores a float4 or float8 as a float64, or as the string "NaN": SQLite has no NaN, and
// TEXT sorts after every number, which is where PostgreSQL puts NaN. A float4 is rounded to single
// precision when it is read, so a stored float4 is always a float32 value.
func floatType(oid uint32, name string, bits int) *typ {
	toFloat := func(d Datum) (float64, error) {
		switch v := d.(type) {
		case float64:
			if bits == 32 {
				return float64(float32(v)), nil
			}
			return v, nil
		case string:
			if v == "NaN" {
				return math.NaN(), nil
			}
		}
		return 0, badDatum(name, d)
	}
	fromFloat := func(f float64) Datum {
		if math.IsNaN(f) {
			return "NaN"
		}
		return f
	}
	return &typ{
		oid: oid, name: name, storage: "", cmp: Native,
		in: func(s string, _ int32, _ *Env) (Datum, error) {
			f, err := strtod(s, bits, name)
			return fromFloat(f), err
		},
		out: func(d Datum, e *Env) (string, error) {
			f, err := toFloat(d)
			if err != nil {
				return "", err
			}
			return formatFloat(f, bits, e.extraFloatDigits()), nil
		},
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			if bits == 32 {
				v, err := m.u32()
				return fromFloat(float64(math.Float32frombits(v))), err
			}
			v, err := m.u64()
			return fromFloat(math.Float64frombits(v)), err
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			f, err := toFloat(d)
			if err != nil {
				return nil, err
			}
			// A NaN is sent as the canonical quiet NaN; the sign of a NaN is not kept.
			if bits == 32 {
				if math.IsNaN(f) {
					return binary.BigEndian.AppendUint32(nil, 0x7fc00000), nil
				}
				return binary.BigEndian.AppendUint32(nil, math.Float32bits(float32(f))), nil
			}
			if math.IsNaN(f) {
				return binary.BigEndian.AppendUint64(nil, nanBits), nil
			}
			return binary.BigEndian.AppendUint64(nil, math.Float64bits(f)), nil
		},
	}
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) && isASCII(s[:len(prefix)])
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// strtod is float8in_internal and float4in_internal (float.c) on glibc: the longest number that C's
// strtod or strtof takes after white space (decimal, hexadecimal, inf, infinity, nan, nan(chars),
// each with an optional sign), then only white space. Out-of-range input is an error: the
// result is infinite, or zero while the digits are not.
func strtod(s string, bits int, typ string) (float64, error) {
	start := 0
	for start < len(s) && isSpace(s[start]) {
		start++
	}
	if start == len(s) {
		return 0, invalidSyntax(typ, s)
	}
	num := s[start:]
	end, kind := scanFloat(num)
	if kind == floatNone {
		return 0, invalidSyntax(typ, s)
	}
	for p := end; p < len(num); p++ {
		if !isSpace(num[p]) {
			return 0, invalidSyntax(typ, s)
		}
	}
	text := num[:end]
	neg := text[0] == '-'
	switch kind {
	case floatInf:
		if neg {
			return math.Inf(-1), nil
		}
		return math.Inf(1), nil
	case floatNaN:
		return math.NaN(), nil
	case floatHex:
		if !strings.ContainsAny(text, "pP") {
			text += "p0"
		}
	}
	f, err := strconv.ParseFloat(text, bits)
	if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
		return 0, pgerr.New(pgerr.NumericValueOutOfRange, "\"%s\" is out of range for type %s", num[:end], typ)
	} else if err != nil {
		return 0, invalidSyntax(typ, s)
	}
	if f == 0 && nonZeroMantissa(text[:end], kind == floatHex) {
		return 0, pgerr.New(pgerr.NumericValueOutOfRange, "\"%s\" is out of range for type %s", num[:end], typ)
	}
	return f, nil
}

const (
	floatNone = iota
	floatDec
	floatHex
	floatInf
	floatNaN
)

// scanFloat returns the length of the number at the start of s that glibc's strtod takes, and what
// kind it is.
func scanFloat(s string) (end, kind int) {
	p := 0
	if s[0] == '+' || s[0] == '-' {
		p++
	}
	rest := s[p:]
	switch {
	case hasPrefixFold(rest, "infinity"):
		return p + 8, floatInf
	case hasPrefixFold(rest, "inf"):
		return p + 3, floatInf
	case hasPrefixFold(rest, "nan"):
		end = p + 3
		if len(rest) > 3 && rest[3] == '(' {
			j := 4
			for j < len(rest) && (isAlnum(rest[j]) || rest[j] == '_') {
				j++
			}
			if j < len(rest) && rest[j] == ')' {
				end = p + j + 1
			}
		}
		return end, floatNaN
	}
	hexdigit := func(c byte) bool { _, ok := digitVal(c, 16); return ok }
	if len(rest) >= 2 && rest[0] == '0' && (rest[1] == 'x' || rest[1] == 'X') {
		j, nd := 2, 0
		for j < len(rest) && hexdigit(rest[j]) {
			j++
			nd++
		}
		if j < len(rest) && rest[j] == '.' {
			j++
			for j < len(rest) && hexdigit(rest[j]) {
				j++
				nd++
			}
		}
		if nd > 0 {
			return p + scanExponent(rest, j, 'p'), floatHex
		}
	}
	j, nd := 0, 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
		nd++
	}
	if j < len(rest) && rest[j] == '.' {
		j++
		for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
			j++
			nd++
		}
	}
	if nd == 0 {
		return 0, floatNone
	}
	return p + scanExponent(rest, j, 'e'), floatDec
}

// scanExponent returns the end of an optional exponent (e or p, a sign and digits) at s[j:]; an
// incomplete exponent is not part of the number.
func scanExponent(s string, j int, letter byte) int {
	if j >= len(s) || s[j]|0x20 != letter {
		return j
	}
	k := j + 1
	if k < len(s) && (s[k] == '+' || s[k] == '-') {
		k++
	}
	if k >= len(s) || s[k] < '0' || s[k] > '9' {
		return j
	}
	for k < len(s) && s[k] >= '0' && s[k] <= '9' {
		k++
	}
	return k
}

// nonZeroMantissa reports whether the digits of the number text (before the exponent) are not all zero.
func nonZeroMantissa(text string, hex bool) bool {
	if hex {
		text = strings.TrimLeft(text, "+-")[2:]
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if hex && (c == 'p' || c == 'P') || !hex && (c == 'e' || c == 'E') {
			break
		}
		if c != '0' && c != '.' && c != '+' && c != '-' {
			return true
		}
	}
	return false
}

// formatFloat is float8out_internal and float4out: with extra_float_digits above 0 the shortest
// digits that read back as the same number, otherwise %.*g with DBL_DIG (15) or FLT_DIG (6) plus
// extra_float_digits significant digits. bits is 32 for a float4 (f is then a float32 value).
func formatFloat(f float64, bits, efd int) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	if efd <= 0 {
		dig := 15
		if bits == 32 {
			dig = 6
		}
		return strconv.FormatFloat(f, 'g', max(1, dig+efd), 64)
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0"
		}
		return "0"
	}
	// d.ddde+XX, the shortest digits: lay them out as d2s.c and f2s.c do.
	sci := shortestSci(math.Abs(f), bits)
	i := strings.IndexByte(sci, 'e')
	digits := strings.Replace(sci[:i], ".", "", 1)
	exp, _ := strconv.Atoi(sci[i+1:])
	limit := 15
	if bits == 32 {
		limit = 6
	}
	var sb strings.Builder
	if f < 0 {
		sb.WriteByte('-')
	}
	switch {
	case exp >= -4 && exp < limit:
		switch {
		case exp < 0:
			sb.WriteString("0.")
			sb.WriteString(strings.Repeat("0", -exp-1))
			sb.WriteString(digits)
		case len(digits) <= exp+1:
			sb.WriteString(digits)
			sb.WriteString(strings.Repeat("0", exp+1-len(digits)))
		default:
			sb.WriteString(digits[:exp+1])
			sb.WriteByte('.')
			sb.WriteString(digits[exp+1:])
		}
	default:
		sb.WriteByte(digits[0])
		if len(digits) > 1 {
			sb.WriteByte('.')
			sb.WriteString(digits[1:])
		}
		sb.WriteByte('e')
		if exp < 0 {
			sb.WriteByte('-')
			exp = -exp
		} else {
			sb.WriteByte('+')
		}
		if exp < 10 {
			sb.WriteByte('0')
		}
		sb.WriteString(strconv.Itoa(exp))
	}
	return sb.String()
}

// shortestSci is strconv.FormatFloat(f, 'e', -1, bits) as PostgreSQL's Ryu (d2s.c, f2s.c) prints it.
// Ryu excludes the ends of the interval of numbers that read back as f; strconv includes them when
// the mantissa is even, so a shortest decimal that is exactly an end is wrong, e.g. 1e23 is
// 9.999999999999999e+22 for PostgreSQL. In that case the shortest decimal strictly inside is
// found by trying more digits.
func shortestSci(f float64, bits int) string {
	sci := strconv.FormatFloat(f, 'e', -1, bits)
	i := strings.IndexByte(sci, 'e')
	nd := len(sci[:i]) - strings.Count(sci[:i], ".")
	exp, _ := strconv.Atoi(sci[i+1:])
	// The candidate is n*10^q. It is a binary fraction only if q >= 0 or 5^-q divides n, and it is
	// then m*2^e with m odd. If m has no more bits than the mantissa and e is in range, the
	// candidate is exactly f. A boundary is half a step from f, so it needs one more bit and can't
	// be exactly f: there is nothing to check.
	q := exp - (nd - 1)
	n, _ := strconv.ParseUint(strings.Replace(sci[:i], ".", "", 1), 10, 64)
	m, fits := n, true
	if q >= 0 {
		for j := 0; j < q && fits; j++ {
			m, fits = m*5, m <= math.MaxUint64/5
		}
	} else {
		p5 := uint64(1)
		for j := 0; j < -q; j++ {
			if p5 > math.MaxUint64/5 {
				return sci
			}
			p5 *= 5
		}
		if n%p5 != 0 {
			return sci
		}
		m = n / p5
	}
	if fits {
		mantBits, minExp := 53, -1074
		if bits == 32 {
			mantBits, minExp = 24, -149
		}
		tz := mathbits.TrailingZeros64(m)
		if mathbits.Len64(m>>tz) <= mantBits && q+tz >= minExp {
			return sci
		}
	}
	lo, hi, even := floatBounds(f, bits)
	if !even {
		return sci
	}
	for k := nd; k <= 17; k++ {
		c := sci
		if k > nd {
			c = strconv.FormatFloat(f, 'e', k-1, bits)
		}
		d, _ := new(big.Rat).SetString(c)
		if lo.Cmp(d) < 0 && d.Cmp(hi) < 0 {
			return c
		}
	}
	return sci
}

// floatBounds returns the ends of the interval of reals that round to f (a positive finite float
// of the given size), and whether f has an even mantissa.
func floatBounds(f float64, bits int) (lo, hi *big.Rat, even bool) {
	var m uint64
	var e2 int
	var power2 bool
	if bits == 32 {
		b := math.Float32bits(float32(f))
		exp, mant := int(b>>23&0xff), uint64(b&(1<<23-1))
		m, e2 = mant, -149
		if exp != 0 {
			m, e2 = mant|1<<23, exp-150
		}
		power2 = mant == 0 && exp > 1
	} else {
		b := math.Float64bits(f)
		exp, mant := int(b>>52&0x7ff), b&(1<<52-1)
		m, e2 = mant, -1074
		if exp != 0 {
			m, e2 = mant|1<<52, exp-1075
		}
		power2 = mant == 0 && exp > 1
	}
	rat := func(n uint64, shift int) *big.Rat {
		num, den := new(big.Int).SetUint64(n), big.NewInt(1)
		if shift >= 0 {
			num.Lsh(num, uint(shift))
		} else {
			den.Lsh(den, uint(-shift))
		}
		return new(big.Rat).SetFrac(num, den)
	}
	hi = rat(2*m+1, e2-1)
	lo = rat(2*m-1, e2-1)
	if power2 {
		// The number below is closer: the interval is half as wide on that side.
		lo = rat(4*m-1, e2-2)
	}
	return lo, hi, m&1 == 0
}
