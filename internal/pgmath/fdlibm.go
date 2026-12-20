package pgmath

import "math"

// The functions of this file are from Sun's fdlibm, as FreeBSD's /usr/src/lib/msun/src has them
// (s_expm1.c, s_log1p.c, e_sinh.c, e_cosh.c, s_tanh.c, s_asinh.c, e_acosh.c, e_atanh.c); glibc runs
// the same algorithms, and these functions give glibc's results bit for bit. The original C code
// and the constants come with this notice:
//
// ====================================================
// Copyright (C) 1993 by Sun Microsystems, Inc. All rights reserved.
//
// Developed at SunPro, a Sun Microsystems, Inc. business.
// Permission to use, copy, modify, and distribute this
// software is freely granted, provided that this notice
// is preserved.
// ====================================================
//
// Go's math package has the same algorithms in other forms (Horner instead of the split evaluation
// of the C code, Cephes for sinh, cosh and tanh), whose results differ in the last place. glibc
// compiles expm1 and log1p a second time for CPUs with FMA and uses that build when it can, so
// expm1 and log1p fuse the products that GCC fuses there (math.FMA); the others are built without
// FMA, and every product that is added to something is converted with float64() so that no Go
// compiler fuses it. sinh, cosh, tanh, asinh, acosh and atanh differ from the generic build only
// through the expm1, log1p and exp that they call.

func hiWord(x float64) int32  { return int32(math.Float64bits(x) >> 32) }
func loWord(x float64) uint32 { return uint32(math.Float64bits(x)) }

func setHiWord(x float64, hi uint32) float64 {
	return math.Float64frombits(uint64(hi)<<32 | math.Float64bits(x)&0xffffffff)
}

// Expm1 is exp(x)-1 of s_expm1.c in the FMA build of glibc.
func Expm1(x float64) float64 {
	const (
		huge       = 1.0e+300
		tiny       = 1.0e-300
		oThreshold = 7.09782712893383973096e+02
		ln2Hi      = 6.93147180369123816490e-01
		ln2Lo      = 1.90821492927058770002e-10
		invln2     = 1.44269504088896338700e+00
	)
	Q := [6]float64{1.0, -3.33333333333331316428e-02, 1.58730158725481460165e-03, -7.93650757867487942473e-05,
		4.00821782732936239552e-06, -2.01099218183624371326e-07}
	var hi, lo, c, t, y float64
	var k int32
	hx := uint32(hiWord(x))
	xsb := hx & 0x80000000
	hx &= 0x7fffffff
	if hx >= 0x4043687A { // |x| >= 56*ln2
		if hx >= 0x40862E42 { // |x| >= 709.78...
			if hx >= 0x7ff00000 {
				if (hx&0xfffff)|loWord(x) != 0 {
					return x + x // NaN
				}
				if xsb == 0 {
					return x
				}
				return -1.0 // exp(+-inf) = {inf, -1}
			}
			if x > oThreshold {
				return math.Inf(1) // overflow
			}
		}
		if xsb != 0 { // x < -56*ln2, return -1.0
			return tiny - 1.0
		}
	}
	// argument reduction
	if hx > 0x3fd62e42 { // |x| > 0.5 ln2
		if hx < 0x3FF0A2B2 { // and |x| < 1.5 ln2
			if xsb == 0 {
				hi = x - ln2Hi
				lo = ln2Lo
				k = 1
			} else {
				hi = x + ln2Hi
				lo = -ln2Lo
				k = -1
			}
		} else {
			half := 0.5
			if xsb != 0 {
				half = -0.5
			}
			k = int32(math.FMA(invln2, x, half))
			t = float64(k)
			hi = x - float64(t*ln2Hi) // t*ln2_hi is exact here
			lo = float64(t * ln2Lo)
		}
		x = hi - lo
		c = (hi - x) - lo
	} else if hx < 0x3c900000 { // |x| < 2**-54, return x
		return x
	} else {
		k = 0
	}

	// x is now in primary range
	hfx := 0.5 * x
	hxs := float64(x * hfx)
	R1 := math.FMA(hxs, Q[1], 1.0)
	h2 := float64(hxs * hxs)
	R2 := math.FMA(hxs, Q[3], Q[2])
	h4 := float64(h2 * h2)
	R3 := math.FMA(hxs, Q[5], Q[4])
	r1 := math.FMA(h4, R3, math.FMA(h2, R2, R1))
	t = math.FMA(-r1, hfx, 3.0)
	e := float64(hxs * ((r1 - t) / math.FMA(-x, t, 6.0)))
	if k == 0 {
		return x - math.FMA(x, e, -hxs) // c is 0
	}
	e = math.FMA(x, e-c, -c)
	e -= hxs
	if k == -1 {
		return 0.5*(x-e) - 0.5
	}
	if k == 1 {
		if x < -0.25 {
			return -2.0 * (e - (x + 0.5))
		}
		return 1.0 + 2.0*(x-e)
	}
	if k <= -2 || k > 56 { // suffice to return exp(x)-1
		y = 1.0 - (e - x)
		y = setHiWord(y, uint32(hiWord(y))+uint32(k<<20)) // add k to y's exponent
		return y - 1.0
	}
	t = 1.0
	if k < 20 {
		t = setHiWord(t, 0x3ff00000-(0x200000>>uint(k))) // t = 1-2^-k
		y = t - (e - x)
		y = setHiWord(y, uint32(hiWord(y))+uint32(k<<20)) // add k to y's exponent
	} else {
		t = setHiWord(t, uint32(0x3ff-k)<<20) // 2^-k
		y = x - (e + t)
		y += 1.0
		y = setHiWord(y, uint32(hiWord(y))+uint32(k<<20)) // add k to y's exponent
	}
	return y
}

// Log1p is log(1+x) of s_log1p.c in the FMA build of glibc.
func Log1p(x float64) float64 {
	const (
		ln2Hi = 6.93147180369123816490e-01
		ln2Lo = 1.90821492927058770002e-10
	)
	Lp := [8]float64{0.0, 6.666666666666735130e-01, 3.999999999940941908e-01, 2.857142874366239149e-01,
		2.222219843214978396e-01, 1.818357216161805012e-01, 1.531383769920937332e-01, 1.479819860511658591e-01}
	var f, c, u float64
	var k, hu int32
	hx := hiWord(x)
	ax := hx & 0x7fffffff
	k = 1
	if hx < 0x3FDA827A { // x < 0.41422
		if ax >= 0x3ff00000 { // x <= -1.0
			if x == -1.0 {
				return math.Inf(-1)
			}
			return math.NaN()
		}
		if ax < 0x3e200000 { // |x| < 2**-29
			if ax < 0x3c900000 { // |x| < 2**-54
				return x
			}
			return x - float64(float64(x*x)*0.5)
		}
		if hx > 0 || hx <= int32(-1076707645) { // 0xbfd2bec3: -0.2929<x<0.41422
			k = 0
			f = x
			hu = 1
		}
	} else if hx >= 0x7ff00000 {
		return x + x
	}
	if k != 0 {
		if hx < 0x43400000 {
			u = 1.0 + x
			hu = hiWord(u)
			k = hu>>20 - 1023
			if k > 0 { // correction term
				c = 1.0 - (u - x)
			} else {
				c = x - (u - 1.0)
			}
			c /= u
		} else {
			u = x
			hu = hiWord(u)
			k = hu>>20 - 1023
			c = 0
		}
		hu &= 0x000fffff
		if hu < 0x6a09e {
			u = setHiWord(u, uint32(hu|0x3ff00000)) // normalize u
		} else {
			k++
			u = setHiWord(u, uint32(hu|0x3fe00000)) // normalize u/2
			hu = (0x00100000 - hu) >> 2
		}
		f = u - 1.0
	}
	hfsq := float64(float64(0.5*f) * f)
	if hu == 0 { // |f| < 2**-20
		kd := float64(k)
		if f == 0 {
			if k == 0 {
				return 0
			}
			c = math.FMA(kd, ln2Lo, c)
			return math.FMA(kd, ln2Hi, c)
		}
		R := float64(hfsq * math.FMA(-0.66666666666666666, f, 1.0))
		if k == 0 {
			return f - R
		}
		return math.FMA(kd, ln2Hi, -((R - math.FMA(kd, ln2Lo, c)) - f))
	}
	s := f / (2.0 + f)
	z := float64(s * s)
	z2 := float64(z * z)
	R2 := math.FMA(z, Lp[3], Lp[2])
	z4 := float64(z2 * z2)
	R3 := math.FMA(z, Lp[5], Lp[4])
	z6 := float64(z4 * z2)
	R4 := math.FMA(z, Lp[7], Lp[6])
	R := math.FMA(z6, R4, math.FMA(z4, R3, math.FMA(z, Lp[1], float64(z2*R2))))
	if k == 0 {
		return f - (hfsq - float64(s*(hfsq+R)))
	}
	kd := float64(k)
	return math.FMA(kd, ln2Hi, -((hfsq - (float64(s*(hfsq+R)) + math.FMA(kd, ln2Lo, c))) - f))
}

// Sinh is glibc's sinh (e_sinh.c).
func Sinh(x float64) float64 {
	const shuge = 1.0e307
	jx := hiWord(x)
	ix := jx & 0x7fffffff
	if ix >= 0x7ff00000 { // x is INF or NaN
		return x + x
	}
	h := 0.5
	if jx < 0 {
		h = -h
	}
	if ix < 0x40360000 { // |x| < 22
		if ix < 0x3e300000 { // |x| < 2**-28
			return x
		}
		t := Expm1(math.Abs(x))
		if ix < 0x3ff00000 {
			return h * (float64(2.0*t) - t*t/(t+1.0))
		}
		return h * (t + t/(t+1.0))
	}
	// |x| in [22, log(maxdouble)] return 0.5*exp(|x|)
	if ix < 0x40862e42 {
		return h * Exp(math.Abs(x))
	}
	// |x| in [log(maxdouble), overflowthreshold]
	lx := loWord(x)
	if ix < 0x408633ce || (ix == 0x408633ce && lx <= 0x8fb9f87d) {
		w := Exp(0.5 * math.Abs(x))
		t := h * w
		return t * w
	}
	// |x| > overflowthreshold, sinh(x) overflows
	return x * shuge
}

// Cosh is glibc's cosh (e_cosh.c).
func Cosh(x float64) float64 {
	ix := hiWord(x) & 0x7fffffff
	if ix < 0x40360000 { // |x| in [0,22]
		if ix < 0x3fd62e43 { // |x| in [0,0.5*ln2], return 1+expm1(|x|)^2/(2*exp(|x|))
			if ix < 0x3c800000 { // cosh(tiny) = 1
				return 1.0
			}
			t := Expm1(math.Abs(x))
			w := 1.0 + t
			return 1.0 + (t*t)/(w+w)
		}
		// |x| in [0.5*ln2,22], return (exp(|x|)+1/exp(|x|)/2
		t := Exp(math.Abs(x))
		return 0.5*t + 0.5/t
	}
	// |x| in [22, log(maxdouble)] return half*exp(|x|)
	if ix < 0x40862e42 {
		return 0.5 * Exp(math.Abs(x))
	}
	// |x| in [log(maxdouble), overflowthreshold]
	if math.Float64bits(x)&0x7fffffffffffffff <= 0x408633ce8fb9f87d {
		w := Exp(0.5 * math.Abs(x))
		t := 0.5 * w
		return t * w
	}
	if ix >= 0x7ff00000 { // x is INF or NaN
		return x * x
	}
	return math.Inf(1) // |x| > overflowthreshold, cosh(x) overflows
}

// Tanh is glibc's tanh (s_tanh.c).
func Tanh(x float64) float64 {
	const tiny = 1.0e-300
	jx := hiWord(x)
	ix := jx & 0x7fffffff
	if ix >= 0x7ff00000 { // x is INF or NaN
		if jx >= 0 {
			return 1.0/x + 1.0 // tanh(+-inf) = +-1
		}
		return 1.0/x - 1.0 // tanh(NaN) = NaN
	}
	var z float64
	if ix < 0x40360000 { // |x| < 22
		if uint32(ix)|loWord(x) == 0 {
			return x // x == +-0
		}
		if ix < 0x3c800000 { // |x| < 2**-55
			return x * (1.0 + x) // tanh(small) = small
		}
		if ix >= 0x3ff00000 { // |x| >= 1
			t := Expm1(2.0 * math.Abs(x))
			z = 1.0 - 2.0/(t+2.0)
		} else {
			t := Expm1(-2.0 * math.Abs(x))
			z = -t / (t + 2.0)
		}
	} else { // |x| > 22, return +-1
		z = 1.0 - tiny
	}
	if jx >= 0 {
		return z
	}
	return -z
}

// Asinh is glibc's asinh (s_asinh.c).
func Asinh(x float64) float64 {
	const ln2 = 6.93147180559945286227e-01
	ix := hiWord(x) & 0x7fffffff
	if ix < 0x3e300000 { // |x| < 2**-28
		return x
	}
	var w float64
	if ix > 0x41b00000 { // |x| > 2**28
		if ix >= 0x7ff00000 {
			return x + x // x is inf or NaN
		}
		w = Log(math.Abs(x)) + ln2
	} else {
		xa := math.Abs(x)
		if ix > 0x40000000 { // 2**28 > |x| > 2.0
			w = Log(float64(2.0*xa) + 1.0/(math.Sqrt(float64(xa*xa)+1.0)+xa))
		} else { // 2.0 > |x| > 2**-28
			t := float64(xa * xa)
			w = Log1p(xa + t/(1.0+math.Sqrt(1.0+t)))
		}
	}
	return math.Copysign(w, x)
}

// Acosh is glibc's acosh (e_acosh.c); x < 1 gives NaN.
func Acosh(x float64) float64 {
	const ln2 = 6.93147180559945286227e-01
	hx := int64(math.Float64bits(x))
	switch {
	case hx > 0x4000000000000000:
		if hx >= 0x41b0000000000000 { // x > 2**28
			if hx >= 0x7ff0000000000000 {
				return x + x // x is inf or NaN
			}
			return Log(x) + ln2 // acosh(huge) = log(2x)
		}
		// 2**28 > x > 2
		t := float64(x * x)
		return Log(float64(2.0*x) - 1.0/(x+math.Sqrt(t-1.0)))
	case hx > 0x3ff0000000000000: // 1 < x < 2
		t := x - 1.0
		return Log1p(t + math.Sqrt(float64(2.0*t)+float64(t*t)))
	case hx == 0x3ff0000000000000:
		return 0.0 // acosh(1) = 0
	}
	return math.NaN() // x < 1
}

// Atanh is glibc's atanh (e_atanh.c), for x in [-1, 1] or NaN; +-1 gives +-Inf.
func Atanh(x float64) float64 {
	xa := math.Abs(x)
	var t float64
	switch {
	case xa < 0.5:
		if xa < 0x1.0p-28 {
			return x
		}
		t = xa + xa
		t = 0.5 * Log1p(t+float64(t*xa)/(1.0-xa))
	case xa < 1.0:
		t = 0.5 * Log1p((xa+xa)/(1.0-xa))
	case xa > 1.0, math.IsNaN(x):
		return math.NaN()
	default:
		return math.Copysign(math.Inf(1), x)
	}
	return math.Copysign(t, x)
}
