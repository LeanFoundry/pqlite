package pgnum

import (
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

const varHdrSz = 4 // VARHDRSZ, which a numeric typmod adds for historical reasons

// MakeTypmod is make_numeric_typmod_safe: it checks precision and scale and packs them.
func MakeTypmod(precision, scale int) (int32, error) {
	if precision < 1 || precision > MaxPrecision {
		return -1, pgerr.New(pgerr.InvalidParameterValue, "NUMERIC precision %d must be between 1 and %d", precision, MaxPrecision)
	}
	if scale < MinScale || scale > MaxScale {
		return -1, pgerr.New(pgerr.InvalidParameterValue, "NUMERIC scale %d must be between %d and %d", scale, MinScale, MaxScale)
	}
	return int32(precision<<16|scale&0x7ff) + varHdrSz, nil
}

// ValidTypmod is is_valid_numeric_typmod: any typmod below VARHDRSZ means "no restriction".
func ValidTypmod(typmod int32) bool { return typmod >= varHdrSz }

// TypmodPrecision is numeric_typmod_precision.
func TypmodPrecision(typmod int32) int { return int(((typmod - varHdrSz) >> 16) & 0xffff) }

// TypmodScale is numeric_typmod_scale: the scale is sign-extended from 11 bits.
func TypmodScale(typmod int32) int { return int((((typmod - varHdrSz) & 0x7ff) ^ 1024) - 1024) }

func errFieldOverflow(detailFormat string, args ...any) error {
	e := pgerr.New(pgerr.NumericValueOutOfRange, "numeric field overflow")
	e.Detail = fmt.Sprintf(detailFormat, args...)
	return e
}

// ApplyTypmod is apply_typmod and apply_typmod_special, then make_result: it rounds v to the scale
// of the typmod and checks its precision. NaN always fits; an infinity fits only without a typmod.
func ApplyTypmod(v Var, typmod int32) (Var, error) {
	if v.special() {
		if v.IsNaN() || !ValidTypmod(typmod) {
			return v, nil
		}
		return Var{}, errFieldOverflow("A field with precision %d, scale %d cannot hold an infinite value.", TypmodPrecision(typmod), TypmodScale(typmod))
	}
	r := v.clone()
	if err := applyTypmod(&r, typmod); err != nil {
		return Var{}, err
	}
	return r.finish()
}

// applyTypmod is apply_typmod for a finite value; it changes the digits of v in place.
func applyTypmod(v *Var, typmod int32) error {
	if !ValidTypmod(typmod) {
		return nil
	}
	precision := TypmodPrecision(typmod)
	scale := TypmodScale(typmod)
	maxdigits := precision - scale

	// Round to the target scale (and set dscale), but do not allow a negative dscale.
	v.round(scale)
	if v.dscale < 0 {
		v.dscale = 0
	}

	// Check for overflow after rounding, which can raise the weight. The weight may be inflated
	// by leading zero digits, so find the true weight; a true zero always fits.
	ddigits := (v.weight + 1) * decDigits
	if ddigits > maxdigits {
		for _, dig := range v.digits {
			if dig != 0 {
				// Adjust for any high-order decimal zero digits.
				switch {
				case dig < 10:
					ddigits -= 3
				case dig < 100:
					ddigits -= 2
				case dig < 1000:
					ddigits--
				}
				if ddigits > maxdigits {
					limit, exp := "10^", maxdigits
					if maxdigits == 0 { // display 10^0 as 1
						limit, exp = "", 1
					}
					return errFieldOverflow("A field with precision %d, scale %d must round to an absolute value less than %s%d.", precision, scale, limit, exp)
				}
				break
			}
			ddigits -= decDigits
		}
	}
	return nil
}
