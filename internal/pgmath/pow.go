package pgmath

import "math"

// Pow is pow of ARM's optimized-routines (math/pow.c, Copyright (c) 2018, Arm Limited, MIT OR
// Apache-2.0 WITH LLVM-exception), the algorithm of glibc 2.28 and later, in the FMA build that glibc selects on x86_64 CPUs with FMA, with
// the contractions that GCC makes (math.FMA). Go's math.Pow is not correctly rounded and differs from
// it in the last place often. Results that overflow or underflow are +-Inf and +-0, and a negative x
// with a non-integer y is NaN; the caller reads errno from the result.
func Pow(x, y float64) float64 {
	const signBias = 0x800 << expTableBits
	var sb uint32
	ix, iy := math.Float64bits(x), math.Float64bits(y)
	topx, topy := uint32(ix>>52), uint32(iy>>52)
	if topx-0x001 >= 0x7ff-0x001 || (topy&0x7ff)-0x3be >= 0x43e-0x3be {
		// Special cases: (x < 0x1p-126 or inf or nan) or (|y| < 0x1p-65 or |y| >= 0x1p63 or nan).
		if powZeroInfNaN(iy) {
			if 2*iy == 0 {
				return 1.0
			}
			if ix == 0x3ff0000000000000 {
				return 1.0
			}
			if 2*ix > 2*0x7ff0000000000000 || 2*iy > 2*0x7ff0000000000000 {
				return x + y
			}
			if 2*ix == 2*0x3ff0000000000000 {
				return 1.0
			}
			if (2*ix < 2*0x3ff0000000000000) == (iy>>63 == 0) {
				return 0.0 // |x|<1 && y==inf or |x|>1 && y==-inf.
			}
			return y * y
		}
		if powZeroInfNaN(ix) {
			x2 := x * x
			if ix>>63 != 0 && powCheckInt(iy) == 1 {
				x2 = -x2
				sb = 1
			}
			if 2*ix == 0 && iy>>63 != 0 {
				// Division by zero.
				if sb != 0 {
					return math.Inf(-1)
				}
				return math.Inf(1)
			}
			if iy>>63 != 0 {
				return 1 / x2
			}
			return x2
		}
		// Here x and y are non-zero finite.
		if ix>>63 != 0 {
			// Finite x < 0.
			switch powCheckInt(iy) {
			case 0:
				return (x - x) / (x - x)
			case 1:
				sb = signBias
			}
			ix &= 0x7fffffffffffffff
			topx &= 0x7ff
		}
		if (topy&0x7ff)-0x3be >= 0x43e-0x3be {
			// sb is 0 here because y is not odd.
			if ix == 0x3ff0000000000000 {
				return 1.0
			}
			if topy&0x7ff < 0x3be {
				// |y| < 2^-65, x^y ~= 1 + y*log(x).
				if ix > 0x3ff0000000000000 {
					return 1.0 + y
				}
				return 1.0 - y
			}
			if (ix > 0x3ff0000000000000) == (topy < 0x800) {
				return math.Inf(1)
			}
			return 0
		}
		if topx == 0 {
			// Normalize subnormal x so exponent becomes negative.
			ix = math.Float64bits(x*0x1p52) & 0x7fffffffffffffff
			ix -= 52 << 52
		}
	}

	hi, lo := powLog(ix)
	// y*hi + y*lo, exactly: ehi + elo.
	ehi := float64(y * hi)
	elo := math.FMA(y, lo, math.FMA(y, hi, -ehi))
	return powExp(ehi, elo, sb)
}

// powLog is log_inline of e_pow.c: y+tail = log(x) where the rounded result is y and tail has about
// 15 additional bits of precision. ix is the bit representation of x, normalized in the subnormal
// range using the sign bit for the exponent.
func powLog(ix uint64) (y, tail float64) {
	const off = 0x3fe6955500000000
	// x = 2^k z; where z is in range [off,2*off) and exact.
	tmp := ix - off
	i := (tmp >> (52 - powLogTableBits)) % (1 << powLogTableBits)
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	z := math.Float64frombits(iz)
	kd := float64(k)

	// log(x) = k*Ln2 + log(c) + log1p(z/c-1).
	t := &powLogTab[i]
	r := math.FMA(z, t.invc, -1.0)

	// k*Ln2 + log(c) + r.
	t1 := math.FMA(kd, powLn2hi, t.logc)
	t2 := t1 + r
	lo1 := math.FMA(kd, powLn2lo, t.logctail)
	lo2 := t1 - t2 + r

	A := &powLogPoly
	ar := float64(A[0] * r) // A[0] = -0.5.
	ar2 := float64(r * ar)
	ar3 := float64(r * ar2)
	// k*Ln2 + log(c) + r + A[0]*r*r.
	hi := t2 + ar2
	lo3 := math.FMA(ar, r, -ar2)
	lo4 := t2 - hi + ar2
	// p = log1p(r) - r - A[0]*r*r.
	poly := math.FMA(ar2, math.FMA(ar2, math.FMA(r, A[6], A[5]), math.FMA(r, A[4], A[3])), math.FMA(r, A[2], A[1]))
	lo := math.FMA(ar3, poly, lo1+lo2+lo3+lo4)
	y = hi + lo
	tail = hi - y + lo
	return y, tail
}

// powExp is exp_inline of e_pow.c: sign*exp(x+xtail) with |xtail| < 2^-8/N and |xtail| <= |x|. The
// sign bias is signBias or 0 and sets the sign to -1 or 1.
func powExp(x, xtail float64, signBias uint32) float64 {
	const top12tiny = 0x3c9 // top12(0x1p-54)
	abstop := uint32(math.Float64bits(x)>>52) & 0x7ff
	if abstop-top12tiny >= 0x408-top12tiny {
		if abstop-top12tiny >= 0x80000000 {
			// Tiny x.
			one := 1.0 + x
			if signBias != 0 {
				return -one
			}
			return one
		}
		if abstop >= 0x409 {
			// inf and nan are already handled.
			if math.Float64bits(x)>>63 != 0 {
				return math.Copysign(0, signf(signBias))
			}
			return math.Copysign(math.Inf(1), signf(signBias))
		}
		// Large x is special cased below.
		abstop = 0
	}

	z := float64(expInvLn2N * x)
	kd := z + expShift
	ki := math.Float64bits(kd)
	kd -= expShift
	r := math.FMA(kd, expNegLn2loN, math.FMA(kd, expNegLn2hiN, x))
	r += xtail
	idx := 2 * (ki % (1 << expTableBits))
	top := (ki + uint64(signBias)) << (52 - expTableBits)
	tail := math.Float64frombits(expTab[idx])
	sbits := expTab[idx+1] + top
	r2 := float64(r * r)
	p := &expPoly
	tmp := math.FMA(float64(r2*r2), math.FMA(r, p[3], p[2]), math.FMA(r2, math.FMA(r, p[1], p[0]), tail+r))
	if abstop == 0 {
		return powSpecialCase(tmp, sbits, ki)
	}
	scale := math.Float64frombits(sbits)
	return math.FMA(scale, tmp, scale)
}

// signf is -1 for a non-zero sign bias and 1 for 0.
func signf(signBias uint32) float64 {
	if signBias != 0 {
		return -1
	}
	return 1
}

// powSpecialCase is specialcase of e_pow.c, as expSpecialCase with the sign of scale kept.
func powSpecialCase(tmp float64, sbits, ki uint64) float64 {
	if ki&0x80000000 == 0 {
		// k > 0, the exponent of scale might have overflowed by <= 460.
		sbits -= 1009 << 52
		scale := math.Float64frombits(sbits)
		return 0x1p1009 * math.FMA(scale, tmp, scale)
	}
	// k < 0, need special care in the subnormal range.
	sbits += 1022 << 52
	scale := math.Float64frombits(sbits) // sbits is the signed scale
	st := float64(scale * tmp)
	y := scale + st
	if math.Abs(y) < 1.0 {
		one := 1.0
		if y < 0 {
			one = -1.0
		}
		lo := scale - y + st
		hi := one + y
		lo = one - hi + y + lo
		y = float64(hi+lo) - one
		if y == 0 {
			// Fix the sign of 0.
			y = math.Float64frombits(sbits & 0x8000000000000000)
		}
	}
	return 0x1p-1022 * y
}

// powCheckInt returns 0 if the non-zero finite float with bits iy is not an integer, 1 if odd, 2
// if even.
func powCheckInt(iy uint64) int {
	e := int(iy >> 52 & 0x7ff)
	if e < 0x3ff {
		return 0
	}
	if e > 0x3ff+52 {
		return 2
	}
	if iy&(1<<(0x3ff+52-e)-1) != 0 {
		return 0
	}
	if iy&(1<<(0x3ff+52-e)) != 0 {
		return 1
	}
	return 2
}

// powZeroInfNaN reports whether the bit representation i is that of 0, an infinity or a NaN.
func powZeroInfNaN(i uint64) bool { return 2*i-1 >= 2*0x7ff0000000000000-1 }
