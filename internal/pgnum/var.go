// Package pgnum is a port of PostgreSQL's numeric type (src/backend/utils/adt/numeric.c): the
// base-10,000 variable-length arithmetic, its text and binary forms and PostgreSQL's errors. It
// imports pgerr and pgmath only.
//
// A Var is an immutable value: functions return new values and never alias digit slices between
// arguments and results. Every Var an exported function returns is in stored form, as make_result
// leaves it: no leading or trailing zero digits, zero has weight 0 and a positive sign, and the
// weight and display scale fit the stored format.
package pgnum

import "github.com/LeanFoundry/pqlite/internal/pgerr"

const (
	nbase     = 10000 // NBASE
	decDigits = 4     // DEC_DIGITS
	halfNBase = 5000  // HALF_NBASE

	maxWeight = 32767 // NUMERIC_WEIGHT_MAX
	maxDscale = 16383 // NUMERIC_DSCALE_MAX

	// MaxPrecision, MinScale and MaxScale are NUMERIC_MAX_PRECISION, NUMERIC_MIN_SCALE and
	// NUMERIC_MAX_SCALE: the limits of a typmod.
	MaxPrecision = 1000
	MinScale     = -1000
	MaxScale     = 1000
)

// sign holds the NUMERIC_POS, NUMERIC_NEG, NUMERIC_NAN, NUMERIC_PINF and NUMERIC_NINF values,
// which are also the sign field of the binary format.
type sign uint16

const (
	signPos  sign = 0x0000
	signNeg  sign = 0x4000
	signNaN  sign = 0xC000
	signPInf sign = 0xD000
	signNInf sign = 0xF000

	signSpecialMask = 0xC000 // NUMERIC_SIGN_MASK == NUMERIC_SPECIAL
)

// Var is a numeric value: NumericVar of numeric.c. The value is
// sign * sum(digits[i] * NBASE^(weight - i)); dscale is the display scale. A non-finite value
// has no digits and only its sign set.
type Var struct {
	digits []int16
	weight int
	dscale int
	sign   sign
}

var (
	constNaN  = Var{sign: signNaN}
	constPInf = Var{sign: signPInf}
	constNInf = Var{sign: signNInf}
)

func (v Var) special() bool { return uint16(v.sign)&signSpecialMask == signSpecialMask }

// IsNaN reports whether v is NaN.
func (v Var) IsNaN() bool { return v.sign == signNaN }

// IsInf reports whether v is Infinity or -Infinity.
func (v Var) IsInf() bool { return v.sign == signPInf || v.sign == signNInf }

// IsSpecial reports whether v is NaN or an infinity.
func (v Var) IsSpecial() bool { return v.special() }

// clone returns a copy that owns its digits, for the functions that change digits in place.
func (v Var) clone() Var {
	v.digits = append([]int16(nil), v.digits...)
	return v
}

// strip is strip_var: it removes leading and trailing zero digits and normalizes a zero.
func (v *Var) strip() {
	d := v.digits
	for len(d) > 0 && d[0] == 0 {
		d = d[1:]
		v.weight--
	}
	for len(d) > 0 && d[len(d)-1] == 0 {
		d = d[:len(d)-1]
	}
	if len(d) == 0 {
		v.sign = signPos
		v.weight = 0
	}
	v.digits = d
}

func errOverflow() error {
	return pgerr.New(pgerr.NumericValueOutOfRange, "value overflows numeric format")
}

// finish is make_result for a finite or special value: it checks that weight and display scale
// fit the stored format and returns the value in stored form.
func (v Var) finish() (Var, error) {
	if v.special() {
		return Var{sign: v.sign}, nil
	}
	d := v.digits
	w := v.weight
	for len(d) > 0 && d[0] == 0 {
		d = d[1:]
		w--
	}
	for len(d) > 0 && d[len(d)-1] == 0 {
		d = d[:len(d)-1]
	}
	s := v.sign
	if len(d) == 0 {
		w = 0
		s = signPos
	}
	if w < -(maxWeight+1) || w > maxWeight || v.dscale < 0 || v.dscale > maxDscale {
		return Var{}, errOverflow()
	}
	return Var{digits: d, weight: w, dscale: v.dscale, sign: s}, nil
}

// Size is the bytes that the digits of v take.
func (v Var) Size() int { return 2 * len(v.digits) }

// StoredSize is VARSIZE of the numeric that make_result builds for v: the bytes that jsonb copies into its binary
// form. A special value is the 6 bytes of a short header, a finite one a short header (6 bytes) or the long one
// (8 bytes) if its display scale or weight is over the limits of the short form (NUMERIC_CAN_BE_SHORT), and 2 bytes for
// each digit.
func (v Var) StoredSize() int {
	if v.special() || (v.dscale <= 63 && v.weight <= 63 && v.weight >= -64) {
		return 6 + v.Size()
	}
	return 8 + v.Size()
}
