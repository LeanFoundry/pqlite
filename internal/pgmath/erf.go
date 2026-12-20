package pgmath

import "math"

// Coefficients of erf and erfc of Sun's fdlibm (s_erf.c of FreeBSD's msun, which glibc runs too; see
// fdlibm.go for the notice).
const (
	erx = 8.45062911510467529297e-01 // (float)0.84506291151
	efx = 1.28379167095512586316e-01
)

var (
	// erf on [0,0.84375]
	erfPP = [5]float64{1.28379167095512558561e-01, -3.25042107247001499370e-01, -2.84817495755985104766e-02,
		-5.77027029648944159157e-03, -2.37630166566501626084e-05}
	erfQQ = [6]float64{0.0, 3.97917223959155352819e-01, 6.50222499887672944485e-02, 5.08130628187576562776e-03,
		1.32494738004321644526e-04, -3.96022827877536812320e-06}
	// erf on [0.84375,1.25]
	erfPA = [7]float64{-2.36211856075265944077e-03, 4.14856118683748331666e-01, -3.72207876035701323847e-01,
		3.18346619901161753674e-01, -1.10894694282396677476e-01, 3.54783043256182359371e-02, -2.16637559486879084300e-03}
	erfQA = [7]float64{0.0, 1.06420880400844228286e-01, 5.40397917702171048937e-01, 7.18286544141962662868e-02,
		1.26171219808761642112e-01, 1.36370839120290507362e-02, 1.19844998467991074170e-02}
	// erfc on [1.25,1/0.35]
	erfRA = [8]float64{-9.86494403484714822705e-03, -6.93858572707181764372e-01, -1.05586262253232909814e+01,
		-6.23753324503260060396e+01, -1.62396669462573470355e+02, -1.84605092906711035994e+02,
		-8.12874355063065934246e+01, -9.81432934416914548592e+00}
	erfSA = [9]float64{0.0, 1.96512716674392571292e+01, 1.37657754143519042600e+02, 4.34565877475229228821e+02,
		6.45387271733267880336e+02, 4.29008140027567833386e+02, 1.08635005541779435134e+02, 6.57024977031928170135e+00,
		-6.04244152148580987438e-02}
	// erfc on [1/.35,28]
	erfRB = [7]float64{-9.86494292470009928597e-03, -7.99283237680523006574e-01, -1.77579549177547519889e+01,
		-1.60636384855821916062e+02, -6.37566443368389627722e+02, -1.02509513161107724954e+03, -4.83519191608651397019e+02}
	erfSB = [8]float64{0.0, 3.03380607434824582924e+01, 3.25792512996573918826e+02, 1.53672958608443695994e+03,
		3.19985821950859553908e+03, 2.55305040643316442583e+03, 4.74528541206955367215e+02, -2.24409524465858183362e+01}
)

// erfSmall is the quotient r/s of erf and erfc for |x| < 0.84375, z = x*x.
func erfSmall(z float64) float64 {
	pp, qq := &erfPP, &erfQQ
	r1 := pp[0] + float64(z*pp[1])
	z2 := float64(z * z)
	r2 := pp[2] + float64(z*pp[3])
	z4 := float64(z2 * z2)
	s1 := 1.0 + float64(z*qq[1])
	s2 := qq[2] + float64(z*qq[3])
	s3 := qq[4] + float64(z*qq[5])
	r := r1 + float64(z2*r2) + float64(z4*pp[4])
	s := s1 + float64(z2*s2) + float64(z4*s3)
	return r / s
}

// erfMid is P/Q of erf and erfc for 0.84375 <= |x| < 1.25, s = |x|-1.
func erfMid(s float64) float64 {
	pa, qa := &erfPA, &erfQA
	P1 := pa[0] + float64(s*pa[1])
	s2 := float64(s * s)
	Q1 := 1.0 + float64(s*qa[1])
	s4 := float64(s2 * s2)
	P2 := pa[2] + float64(s*pa[3])
	s6 := float64(s4 * s2)
	Q2 := qa[2] + float64(s*qa[3])
	P3 := pa[4] + float64(s*pa[5])
	Q3 := qa[4] + float64(s*qa[5])
	P4 := pa[6]
	Q4 := qa[6]
	P := P1 + float64(s2*P2) + float64(s4*P3) + float64(s6*P4)
	Q := Q1 + float64(s2*Q2) + float64(s4*Q3) + float64(s6*Q4)
	return P / Q
}

// erfTail is exp(-x*x-0.5625+R/S)/x of erf and erfc for x >= 1.25: x is |x|, and tail is true
// for |x| >= 1/0.35 (ix is the high word of x).
func erfTail(x float64, ix int32, tail bool) float64 {
	s := 1.0 / float64(x*x)
	var R, S float64
	if !tail { // |x| < 1/0.35
		ra, sa := &erfRA, &erfSA
		R1 := ra[0] + float64(s*ra[1])
		s2 := float64(s * s)
		S1 := 1.0 + float64(s*sa[1])
		s4 := float64(s2 * s2)
		R2 := ra[2] + float64(s*ra[3])
		s6 := float64(s4 * s2)
		S2 := sa[2] + float64(s*sa[3])
		s8 := float64(s4 * s4)
		R3 := ra[4] + float64(s*ra[5])
		S3 := sa[4] + float64(s*sa[5])
		R4 := ra[6] + float64(s*ra[7])
		S4 := sa[6] + float64(s*sa[7])
		R = R1 + float64(s2*R2) + float64(s4*R3) + float64(s6*R4)
		S = S1 + float64(s2*S2) + float64(s4*S3) + float64(s6*S4) + float64(s8*sa[8])
	} else { // |x| >= 1/0.35
		rb, sb := &erfRB, &erfSB
		R1 := rb[0] + float64(s*rb[1])
		s2 := float64(s * s)
		S1 := 1.0 + float64(s*sb[1])
		s4 := float64(s2 * s2)
		R2 := rb[2] + float64(s*rb[3])
		s6 := float64(s4 * s2)
		S2 := sb[2] + float64(s*sb[3])
		R3 := rb[4] + float64(s*rb[5])
		S3 := sb[4] + float64(s*sb[5])
		S4 := sb[6] + float64(s*sb[7])
		R = R1 + float64(s2*R2) + float64(s4*R3) + float64(s6*rb[6])
		S = S1 + float64(s2*S2) + float64(s4*S3) + float64(s6*S4)
	}
	z := math.Float64frombits(math.Float64bits(x) &^ 0xffffffff)
	r := Exp(float64(-z*z)-0.5625) * Exp(float64((z-x)*(z+x))+R/S)
	return r / x
}

// Erf is glibc's erf (s_erf.c).
func Erf(x float64) float64 {
	hx := hiWord(x)
	ix := hx & 0x7fffffff
	if ix >= 0x7ff00000 { // erf(nan) = nan
		i := int32(uint32(hx)>>31) << 1
		return float64(1-i) + 1.0/x // erf(+-inf) = +-1
	}
	if ix < 0x3feb0000 { // |x| < 0.84375
		if ix < 0x3e300000 { // |x| < 2**-28
			if ix < 0x00800000 {
				// Avoid spurious underflow.
				return 0.0625 * (16.0*x + float64((16.0*efx)*x))
			}
			return x + float64(efx*x)
		}
		return x + float64(x*erfSmall(float64(x*x)))
	}
	if ix < 0x3ff40000 { // 0.84375 <= |x| < 1.25
		s := math.Abs(x) - 1.0
		if hx >= 0 {
			return erx + erfMid(s)
		}
		return -erx - erfMid(s)
	}
	if ix >= 0x40180000 { // inf > |x| >= 6
		if hx >= 0 {
			return 1.0 - 1e-300
		}
		return 1e-300 - 1.0
	}
	x = math.Abs(x)
	r := erfTail(x, ix, ix >= 0x4006DB6E)
	if hx >= 0 {
		return 1.0 - r
	}
	return r - 1.0
}

// Erfc is glibc's erfc (s_erf.c).
func Erfc(x float64) float64 {
	hx := hiWord(x)
	ix := hx & 0x7fffffff
	if ix >= 0x7ff00000 { // erfc(nan) = nan; erfc(+-inf) = 0, 2
		ret := float64(int32(uint32(hx)>>31)<<1) + 1.0/x
		if ret == 0 {
			return 0
		}
		return ret
	}
	if ix < 0x3feb0000 { // |x| < 0.84375
		if ix < 0x3c700000 { // |x| < 2**-56
			return 1.0 - x
		}
		y := erfSmall(float64(x * x))
		if hx < 0x3fd00000 { // x < 1/4
			return 1.0 - (x + float64(x*y))
		}
		r := float64(x * y)
		r += x - 0.5
		return 0.5 - r
	}
	if ix < 0x3ff40000 { // 0.84375 <= |x| < 1.25
		s := math.Abs(x) - 1.0
		P := erfMid(s)
		if hx >= 0 {
			z := 1.0 - erx
			return z - P
		}
		z := erx + P
		return 1.0 + z
	}
	if ix < 0x403c0000 { // |x| < 28
		x = math.Abs(x)
		tail := ix >= 0x4006DB6D
		if tail && hx < 0 && ix >= 0x40180000 {
			return 2.0 - 1e-300 // x < -6
		}
		r := erfTail(x, ix, tail)
		if hx > 0 {
			return r
		}
		return 2.0 - r
	}
	if hx > 0 {
		return 0 // underflow, tiny*tiny
	}
	return 2.0 - 1e-300
}
