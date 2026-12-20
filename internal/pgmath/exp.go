package pgmath

import "math"

// Exp is exp of ARM's optimized-routines (math/exp.c, Copyright (c) 2018, Arm Limited, MIT OR
// Apache-2.0 WITH LLVM-exception), the algorithm of glibc 2.28 and later, in the FMA build that glibc
// selects on x86_64 CPUs with FMA (the contractions are the ones GCC makes there, written with
// math.FMA). Go's math.Exp differs from
// it in the last place for about 13% of the inputs. NaN, the infinities, and results that overflow
// (+Inf) or underflow (0) are as glibc returns them; the caller reads errno from the result.
func Exp(x float64) float64 {
	const top12tiny = 0x3c9 // top12(0x1p-54)
	abstop := uint32(math.Float64bits(x)>>52) & 0x7ff
	if abstop-top12tiny >= 0x408-top12tiny { // 0x408 is top12(512.0)
		if abstop-top12tiny >= 0x80000000 {
			// Tiny x, or 0.
			return 1.0 + x
		}
		if abstop >= 0x409 { // top12(1024.0)
			if math.Float64bits(x) == math.Float64bits(math.Inf(-1)) {
				return 0
			}
			if abstop >= 0x7ff {
				return 1.0 + x
			}
			if math.Float64bits(x)>>63 != 0 {
				return 0 // underflow
			}
			return math.Inf(1) // overflow
		}
		// Large x is special cased below.
		abstop = 0
	}

	// exp(x) = 2^(k/N) * exp(r), with exp(r) in [2^(-1/2N),2^(1/2N)].
	z := float64(expInvLn2N * x)
	kd := z + expShift
	ki := math.Float64bits(kd)
	kd -= expShift
	r := math.FMA(kd, expNegLn2loN, math.FMA(kd, expNegLn2hiN, x))
	// 2^(k/N) ~= scale * (1 + tail).
	idx := 2 * (ki % (1 << expTableBits))
	top := ki << (52 - expTableBits)
	tail := math.Float64frombits(expTab[idx])
	sbits := expTab[idx+1] + top
	r2 := float64(r * r)
	p := &expPoly
	tmp := math.FMA(float64(r2*r2), math.FMA(r, p[3], p[2]), math.FMA(r2, math.FMA(r, p[1], p[0]), tail+r))
	if abstop == 0 {
		return expSpecialCase(tmp, sbits, ki)
	}
	scale := math.Float64frombits(sbits)
	return math.FMA(scale, tmp, scale)
}

// expSpecialCase is specialcase of e_exp.c: scale*(1+tmp) where the result may overflow or be
// subnormal. ki is the k of the argument reduction, positive when the result may overflow.
func expSpecialCase(tmp float64, sbits, ki uint64) float64 {
	if ki&0x80000000 == 0 {
		// k > 0, the exponent of scale might have overflowed by <= 460.
		sbits -= 1009 << 52
		scale := math.Float64frombits(sbits)
		return 0x1p1009 * math.FMA(scale, tmp, scale)
	}
	// k < 0, need special care in the subnormal range.
	sbits += 1022 << 52
	scale := math.Float64frombits(sbits)
	// scale*tmp is used twice, so GCC computes it once and does not contract it.
	st := float64(scale * tmp)
	y := scale + st
	if y < 1.0 {
		// Round y to the right precision before scaling it into the subnormal range.
		lo := scale - y + st
		hi := 1.0 + y
		lo = 1.0 - hi + y + lo
		y = float64(hi+lo) - 1.0
		if y == 0 {
			y = 0
		}
	}
	return 0x1p-1022 * y
}
