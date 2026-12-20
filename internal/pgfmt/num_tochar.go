package pgfmt

import (
	"math"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// numToCharPrepare is the parsing half of the macro NUM_TOCHAR_prepare (formatting.c:6425): the nodes and the
// description of the template. An empty template gives no nodes, and the result of to_char is then the empty
// string.
func numToCharPrepare(format string) ([]FormatNode, NUMDesc, error) {
	var num NUMDesc
	if len(format) == 0 {
		return nil, num, nil
	}
	nodes, err := parse_format(format, NUM_keywords, nil, NUM_index, NUM_FLAG, &num)
	return nodes, num, err
}

// powTen is pow(10, n) of libm, which is exact up to 10^22 and otherwise correctly rounded (Infinity from
// 10^309).
func powTen(n int) float64 {
	f, _ := strconv.ParseFloat("1e"+strconv.Itoa(n), 64)
	return f
}

func errIntRange(what string) error {
	return pgerr.New(pgerr.NumericValueOutOfRange, "%s out of range", what)
}

// numFit is the end of each plain branch of the to_char functions: the number of blanks before the first
// digit, and numstr (the digits without a sign) replaced by '#' fill if it has more digits before the decimal
// point than the template.
func numFit(numstr string, num *NUMDesc) (string, int) {
	preLen := strings.IndexByte(numstr, '.')
	if preLen < 0 {
		preLen = len(numstr)
	}
	switch {
	case preLen < num.Pre: // needs padding?
		return numstr, num.Pre - preLen
	case preLen > num.Pre: // overflowed prefix digit format?
		b := []byte(fill_str('#', num.Pre+num.Post+1))
		b[num.Pre] = '.'
		return string(b), 0
	}
	return numstr, 0
}

// numSplitSign is the "*orgnum == '-'" test of the plain branches: the sign and the digits.
func numSplitSign(orgnum string) (byte, string) {
	if orgnum != "" && orgnum[0] == '-' {
		return '-', orgnum[1:]
	}
	return '+', orgnum
}

// intNumstr is the plain branch of int4_to_char and int8_to_char after int4out/int8out: the digits, padded
// with zeros after the decimal point, and the values for NUM_processor.
func intNumstr(orgnum string, num *NUMDesc) (numstr string, outPreSpaces int, sign byte) {
	sign, orgnum = numSplitSign(orgnum)

	// post-decimal digits? Pad out with zeros.
	numstr = orgnum
	if num.Post != 0 {
		numstr = orgnum + "." + strings.Repeat("0", num.Post)
	}
	numstr, outPreSpaces = numFit(numstr, num)
	return numstr, outPreSpaces, sign
}

// eeeeFloat is psprintf("%+.*e", post, val) with a leading '+' swapped for a space, for the EEEE of int4_to_char
// and the float functions. port/snprintf.c limits the precision to 350 digits and puts the rest as zeroes
// before the exponent.
func eeeeFloat(val float64, post int) string {
	s := strconv.FormatFloat(val, 'e', min(post, 350), 64)
	if post > 350 {
		e := strings.LastIndexByte(s, 'e')
		s = s[:e] + strings.Repeat("0", post-350) + s[e:]
	}
	if s[0] != '-' {
		return " " + s
	}
	return s
}

// numSci is the EEEE of int8_to_char and numeric_to_char after numeric_out_sci: numeric_out_sci emits no sign
// for a positive number, so a space is added to align positive and negative numbers.
func numSci(orgnum string) string {
	if orgnum[0] != '-' {
		return " " + orgnum
	}
	return orgnum
}

// Int4ToChar is int4_to_char (formatting.c:6650). currency is the currency symbol of lc_monetary, "" in C.
func Int4ToChar(value int32, format, currency string) (string, error) {
	nodes, num, err := numToCharPrepare(format)
	num.currency = currency
	if err != nil || nodes == nil {
		return "", err
	}
	var numstr string
	var outPreSpaces int
	var sign byte

	// On DateType depend part (int32)
	switch {
	case num.IS_ROMAN():
		numstr = int_to_roman(int(value))
	case num.IS_EEEE():
		// we can do it easily because float8 won't lose any precision
		numstr = eeeeFloat(float64(value), num.Post)
	default:
		if num.IS_MULTI() {
			// int4mul(value, dtoi4(pow(10, multi)))
			multi := math.RoundToEven(powTen(num.Multi))
			if multi >= 1<<31 {
				return "", errIntRange("integer")
			}
			p := int64(value) * int64(multi)
			if p < math.MinInt32 || p > math.MaxInt32 {
				return "", errIntRange("integer")
			}
			value = int32(p)
			num.Pre += num.Multi
		}
		numstr, outPreSpaces, sign = intNumstr(strconv.FormatInt(int64(value), 10), &num)
	}

	return NUM_processor(nodes, &num, nil, []byte(numstr), outPreSpaces, sign, true)
}

// Int8ToChar is int8_to_char (formatting.c:6746).
func Int8ToChar(value int64, format, currency string) (string, error) {
	nodes, num, err := numToCharPrepare(format)
	num.currency = currency
	if err != nil || nodes == nil {
		return "", err
	}
	var numstr string
	var outPreSpaces int
	var sign byte

	// On DateType depend part (int64)
	switch {
	case num.IS_ROMAN():
		// On overflow, just use PG_INT32_MAX; int_to_roman will cope
		intvalue := int64(math.MaxInt32)
		if value <= math.MaxInt32 && value >= math.MinInt32 {
			intvalue = value
		}
		numstr = int_to_roman(int(intvalue))
	case num.IS_EEEE():
		// to avoid loss of precision, must go via numeric not float8
		orgnum, err := pgnum.OutSci(pgnum.FromInt64(value), num.Post)
		if err != nil {
			return "", err
		}
		numstr = numSci(orgnum)
	default:
		if num.IS_MULTI() {
			// int8mul(value, dtoi8(pow(10, multi)))
			multi := math.RoundToEven(powTen(num.Multi))
			if multi >= 1<<63 {
				return "", errIntRange("bigint")
			}
			m := int64(multi)
			p := value * m
			if value != 0 && p/value != m {
				return "", errIntRange("bigint")
			}
			value = p
			num.Pre += num.Multi
		}
		numstr, outPreSpaces, sign = intNumstr(strconv.FormatInt(value, 10), &num)
	}

	return NUM_processor(nodes, &num, nil, []byte(numstr), outPreSpaces, sign, true)
}

// numToCharSpecial is the '#' fill that the EEEE branch makes for NaN and the infinities: a blank, the
// decimal point after pre digits, and room for the exponent (formatting.c:6568).
func numToCharSpecial(num *NUMDesc) string {
	// Allow 6 characters for the leading sign, the decimal point, "e", the exponent's sign and two exponent
	// digits.
	b := []byte(fill_str('#', num.Pre+num.Post+6))
	b[0] = ' '
	b[num.Pre+1] = '.'
	return string(b)
}

// NumericToChar is numeric_to_char (formatting.c:6522).
func NumericToChar(value pgnum.Var, format, currency string) (string, error) {
	nodes, num, err := numToCharPrepare(format)
	num.currency = currency
	if err != nil || nodes == nil {
		return "", err
	}
	var numstr string

	// On DateType depend part (numeric)
	switch {
	case num.IS_ROMAN():
		// Round and convert to int. On overflow, just use PG_INT32_MAX; int_to_roman will cope.
		intvalue := int64(math.MaxInt32)
		if n, ok := value.Int64(); ok && n >= math.MinInt32 && n <= math.MaxInt32 {
			intvalue = n
		}
		numstr = int_to_roman(int(intvalue))
	case num.IS_EEEE():
		orgnum, err := pgnum.OutSci(value, num.Post)
		if err != nil {
			return "", err
		}

		// numeric_out_sci() does not emit a sign for positive numbers. We need to add a space in this case so
		// that positive and negative numbers are aligned. Also must check for NaN/infinity cases, which we
		// handle the same way as in float8_to_char.
		if orgnum == "NaN" || orgnum == "Infinity" || orgnum == "-Infinity" {
			numstr = numToCharSpecial(&num)
		} else {
			numstr = numSci(orgnum)
		}
	default:
		val := value
		if num.IS_MULTI() {
			x, err := pgnum.Power(pgnum.FromInt64(10), pgnum.FromInt64(int64(num.Multi)))
			if err != nil {
				return "", err
			}
			if val, err = pgnum.Mul(value, x); err != nil {
				return "", err
			}
			num.Pre += num.Multi
		}

		x, err := pgnum.Round(val, int32(num.Post))
		if err != nil {
			return "", err
		}
		sign, orgnum := numSplitSign(x.String())
		numstr, outPreSpaces := numFit(orgnum, &num)
		return NUM_processor(nodes, &num, nil, []byte(numstr), outPreSpaces, sign, true)
	}

	return NUM_processor(nodes, &num, nil, []byte(numstr), 0, 0, true)
}

// cFormatF is psprintf("%.*f", prec, v), which is the fmtfloat of port/snprintf.c: Go rounds the exact binary
// value correctly, as glibc does; NaN and the infinities print as "NaN", "Infinity" and "-Infinity". The
// callers keep prec within DBL_DIG, so snprintf.c's limit of 350 digits does not apply.
func cFormatF(v float64, prec int) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "Infinity"
	case math.IsInf(v, -1):
		return "-Infinity"
	}
	return strconv.FormatFloat(v, 'f', prec, 64)
}

// floatToChar is the part of float4_to_char and float8_to_char after the multiplication of V: val is the
// value as a double, and dig is FLT_DIG or DBL_DIG.
func floatToChar(nodes []FormatNode, num NUMDesc, val float64, dig int) (string, error) {
	switch {
	case num.IS_ROMAN():
		// See notes in dtoi4()
		r := math.RoundToEven(val)
		// On overflow, just use PG_INT32_MAX; int_to_roman will cope
		intvalue := math.MaxInt32
		if !math.IsNaN(r) && r >= math.MinInt32 && r < -float64(math.MinInt32) {
			intvalue = int(r)
		}
		return NUM_processor(nodes, &num, nil, []byte(int_to_roman(intvalue)), 0, 0, true)
	case num.IS_EEEE():
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return NUM_processor(nodes, &num, nil, []byte(numToCharSpecial(&num)), 0, 0, true)
		}
		return NUM_processor(nodes, &num, nil, []byte(eeeeFloat(val, num.Post)), 0, 0, true)
	}

	numstrPreLen := len(cFormatF(math.Abs(val), 0))

	// adjust post digits to fit max float digits
	if numstrPreLen >= dig {
		num.Post = 0
	} else if numstrPreLen+num.Post > dig {
		num.Post = dig - numstrPreLen
	}
	sign, orgnum := numSplitSign(cFormatF(val, num.Post))
	numstr, outPreSpaces := numFit(orgnum, &num)
	return NUM_processor(nodes, &num, nil, []byte(numstr), outPreSpaces, sign, true)
}

// Float4ToChar is float4_to_char (formatting.c:6858). C promotes the float to a double for printf, so val is
// the float64 of the value; the multiplication of V is in float.
func Float4ToChar(value float32, format, currency string) (string, error) {
	nodes, num, err := numToCharPrepare(format)
	num.currency = currency
	if err != nil || nodes == nil {
		return "", err
	}
	val := float64(value)
	if !num.IS_ROMAN() && !num.IS_EEEE() && num.IS_MULTI() {
		val = float64(value * float32(powTen(num.Multi)))
		num.Pre += num.Multi
	}
	return floatToChar(nodes, num, val, 6) // FLT_DIG
}

// Float8ToChar is float8_to_char (formatting.c:6971).
func Float8ToChar(value float64, format, currency string) (string, error) {
	nodes, num, err := numToCharPrepare(format)
	num.currency = currency
	if err != nil || nodes == nil {
		return "", err
	}
	val := value
	if !num.IS_ROMAN() && !num.IS_EEEE() && num.IS_MULTI() {
		val = value * powTen(num.Multi)
		num.Pre += num.Multi
	}
	return floatToChar(nodes, num, val, 15) // DBL_DIG
}
