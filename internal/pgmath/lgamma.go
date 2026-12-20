package pgmath

import "math"

// Coefficients of lgamma of Sun's fdlibm (e_lgamma_r.c of FreeBSD's msun, which glibc runs too; see
// fdlibm.go for the notice). The sums and products are written with explicit float64 conversions so
// that no fused multiply-add is formed: glibc builds this file without one.
const (
	lgTwo52 float64 = 4.50359962737049600000e+15
	lgPi    float64 = 3.14159265358979311600e+00
	lgA0    float64 = 7.72156649015328655494e-02
	lgA1    float64 = 3.22467033424113591611e-01
	lgA2    float64 = 6.73523010531292681824e-02
	lgA3    float64 = 2.05808084325167332806e-02
	lgA4    float64 = 7.38555086081402883957e-03
	lgA5    float64 = 2.89051383673415629091e-03
	lgA6    float64 = 1.19270763183362067845e-03
	lgA7    float64 = 5.10069792153511336608e-04
	lgA8    float64 = 2.20862790713908385557e-04
	lgA9    float64 = 1.08011567247583939954e-04
	lgA10   float64 = 2.52144565451257326939e-05
	lgA11   float64 = 4.48640949618915160150e-05
	lgTc    float64 = 1.46163214496836224576e+00
	lgTf    float64 = -1.21486290535849611461e-01
	lgTt    float64 = -3.63867699703950536541e-18 // -(tail of tf)
	lgT0    float64 = 4.83836122723810047042e-01
	lgT1    float64 = -1.47587722994593911752e-01
	lgT2    float64 = 6.46249402391333854778e-02
	lgT3    float64 = -3.27885410759859649565e-02
	lgT4    float64 = 1.79706750811820387126e-02
	lgT5    float64 = -1.03142241298341437450e-02
	lgT6    float64 = 6.10053870246291332635e-03
	lgT7    float64 = -3.68452016781138256760e-03
	lgT8    float64 = 2.25964780900612472250e-03
	lgT9    float64 = -1.40346469989232843813e-03
	lgT10   float64 = 8.81081882437654011382e-04
	lgT11   float64 = -5.38595305356740546715e-04
	lgT12   float64 = 3.15632070903625950361e-04
	lgT13   float64 = -3.12754168375120860518e-04
	lgT14   float64 = 3.35529192635519073543e-04
	lgU0    float64 = -7.72156649015328655494e-02
	lgU1    float64 = 6.32827064025093366517e-01
	lgU2    float64 = 1.45492250137234768737e+00
	lgU3    float64 = 9.77717527963372745603e-01
	lgU4    float64 = 2.28963728064692451092e-01
	lgU5    float64 = 1.33810918536787660377e-02
	lgV1    float64 = 2.45597793713041134822e+00
	lgV2    float64 = 2.12848976379893395361e+00
	lgV3    float64 = 7.69285150456672783825e-01
	lgV4    float64 = 1.04222645593369134254e-01
	lgV5    float64 = 3.21709242282423911810e-03
	lgS0    float64 = -7.72156649015328655494e-02
	lgS1    float64 = 2.14982415960608852501e-01
	lgS2    float64 = 3.25778796408930981787e-01
	lgS3    float64 = 1.46350472652464452805e-01
	lgS4    float64 = 2.66422703033638609560e-02
	lgS5    float64 = 1.84028451407337715652e-03
	lgS6    float64 = 3.19475326584100867617e-05
	lgR1    float64 = 1.39200533467621045958e+00
	lgR2    float64 = 7.21935547567138069525e-01
	lgR3    float64 = 1.71933865632803078993e-01
	lgR4    float64 = 1.86459191715652901344e-02
	lgR5    float64 = 7.77942496381893596434e-04
	lgR6    float64 = 7.32668430744625636189e-06
	lgW0    float64 = 4.18938533204672725052e-01
	lgW1    float64 = 8.33333333333329678849e-02
	lgW2    float64 = -2.77777777728775536470e-03
	lgW3    float64 = 7.93650558643019558500e-04
	lgW4    float64 = -5.95187557450339963135e-04
	lgW5    float64 = 8.36339918996282139126e-04
	lgW6    float64 = -1.63092934096575273989e-03
)

// lgSinPi is sin_pi of e_lgamma_r.c: sin(pi*x) for negative x, without inexact flags.
func lgSinPi(x float64) float64 {
	ix := hiWord(x) & 0x7fffffff
	if ix < 0x3fd00000 {
		return Sin(float64(lgPi * x))
	}
	y := -x // x is assumed negative
	z := math.Floor(y)
	var n int
	if z != y { // inexact anyway
		y *= 0.5
		y = 2.0 * (y - math.Floor(y)) // y = |x| mod 2.0
		n = int(float64(y * 4.0))
	} else {
		if ix >= 0x43400000 {
			y, n = 0, 0 // y must be even
		} else {
			if ix < 0x43300000 {
				z = y + lgTwo52 // exact
			}
			n = int(loWord(z)) & 1
			y = float64(n)
			n <<= 2
		}
	}
	switch n {
	case 0:
		y = Sin(float64(lgPi * y))
	case 1, 2:
		y = Cos(float64(lgPi * (0.5 - y)))
	case 3, 4:
		y = Sin(float64(lgPi * (1 - y)))
	case 5, 6:
		y = -Cos(float64(lgPi * (y - 1.5)))
	default:
		y = Sin(float64(lgPi * (y - 2.0)))
	}
	return -y
}

// Lgamma is fdlibm's lgamma (e_lgamma_r.c) and the sign of gamma(x): +1 or -1. The result is
// +Inf for 0 and the negative integers and for overflow. It is glibc 2.36's result for x > 0. For
// -2 < x < 0 the reflection formula calls the correctly rounded Sin and Cos, where glibc's are not,
// so 0.06% of the results differ by 1 or 2 ulp; for x < -2 glibc has its own LGPL code and the
// results differ for about half of the arguments (see docs/differences.md).
func Lgamma(x float64) (float64, int) {
	hx := hiWord(x)
	lx := loWord(x)
	sign := 1
	ix := hx & 0x7fffffff
	if ix >= 0x7ff00000 {
		return x * x, sign
	}
	if uint32(ix)|lx == 0 {
		if hx < 0 {
			sign = -1
		}
		return 1 / math.Abs(x), sign
	}
	if ix < 0x3b900000 { // |x| < 2**-70, return -log(|x|)
		if hx < 0 {
			return -Log(-x), -1
		}
		return -Log(x), sign
	}
	var nadj float64
	if hx < 0 {
		if ix >= 0x43300000 { // |x| >= 2**52, must be -integer
			return math.Inf(1), sign
		}
		t := lgSinPi(x)
		if t == 0 { // -integer
			return math.Inf(1), sign
		}
		nadj = Log(lgPi / math.Abs(float64(t*x)))
		if t < 0 {
			sign = -1
		}
		x = -x
	}

	var r float64
	// purge off 1 and 2
	if (uint32(ix-0x3ff00000)|lx) == 0 || (uint32(ix-0x40000000)|lx) == 0 {
		r = 0
	} else if ix < 0x40000000 { // for x < 2.0
		var y float64
		var i int
		if ix <= 0x3feccccc { // lgamma(x) = lgamma(x+1)-log(x)
			r = -Log(x)
			if ix >= 0x3FE76944 {
				y, i = 1-x, 0
			} else if ix >= 0x3FCDA661 {
				y, i = x-(lgTc-1), 1
			} else {
				y, i = x, 2
			}
		} else {
			r = 0
			if ix >= 0x3FFBB4C3 { // [1.7316,2]
				y, i = 2.0-x, 0
			} else if ix >= 0x3FF3B4C4 { // [1.23,1.73]
				y, i = x-lgTc, 1
			} else {
				y, i = x-1, 2
			}
		}
		switch i {
		case 0:
			z := float64(y * y)
			p1 := lgA0 + float64(z*(lgA2+float64(z*(lgA4+float64(z*(lgA6+float64(z*(lgA8+float64(z*lgA10)))))))))
			p2 := float64(z * (lgA1 + float64(z*(lgA3+float64(z*(lgA5+float64(z*(lgA7+float64(z*(lgA9+float64(z*lgA11)))))))))))
			p := float64(y*p1) + p2
			r += p - float64(0.5*y)
		case 1:
			z := float64(y * y)
			w := float64(z * y)
			p1 := lgT0 + float64(w*(lgT3+float64(w*(lgT6+float64(w*(lgT9+float64(w*lgT12)))))))
			p2 := lgT1 + float64(w*(lgT4+float64(w*(lgT7+float64(w*(lgT10+float64(w*lgT13)))))))
			p3 := lgT2 + float64(w*(lgT5+float64(w*(lgT8+float64(w*(lgT11+float64(w*lgT14)))))))
			p := float64(z*p1) - (lgTt - float64(w*(p2+float64(y*p3))))
			r += lgTf + p
		case 2:
			p1 := float64(y * (lgU0 + float64(y*(lgU1+float64(y*(lgU2+float64(y*(lgU3+float64(y*(lgU4+float64(y*lgU5)))))))))))
			p2 := 1 + float64(y*(lgV1+float64(y*(lgV2+float64(y*(lgV3+float64(y*(lgV4+float64(y*lgV5)))))))))
			r += -float64(0.5*y) + p1/p2
		}
	} else if ix < 0x40200000 { // x < 8.0
		i := int(x)
		y := x - float64(i)
		p := float64(y * (lgS0 + float64(y*(lgS1+float64(y*(lgS2+float64(y*(lgS3+float64(y*(lgS4+float64(y*(lgS5+float64(y*lgS6)))))))))))))
		q := 1 + float64(y*(lgR1+float64(y*(lgR2+float64(y*(lgR3+float64(y*(lgR4+float64(y*(lgR5+float64(y*lgR6)))))))))))
		r = float64(0.5*y) + p/q
		z := 1.0 // lgamma(1+s) = log(s) + lgamma(s)
		switch i {
		case 7:
			z *= y + 6.0
			fallthrough
		case 6:
			z *= y + 5.0
			fallthrough
		case 5:
			z *= y + 4.0
			fallthrough
		case 4:
			z *= y + 3.0
			fallthrough
		case 3:
			z *= y + 2.0
			r += Log(z)
		}
	} else if ix < 0x43900000 { // 8.0 <= x < 2**58
		t := Log(x)
		z := 1 / x
		y := float64(z * z)
		w := lgW0 + float64(z*(lgW1+float64(y*(lgW2+float64(y*(lgW3+float64(y*(lgW4+float64(y*(lgW5+float64(y*lgW6)))))))))))
		r = float64((x-0.5)*(t-1)) + w
	} else { // 2**58 <= x <= inf
		r = float64(x * (Log(x) - 1))
	}
	if hx < 0 {
		r = nadj - r
	}
	return r, sign
}
