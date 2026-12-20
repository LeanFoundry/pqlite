// Package pgmath reproduces the libm results of glibc 2.36 on a CPU with FMA, which PostgreSQL 18.7
// on the reference server returns. It is bit for bit the same for log, log10, exp, pow, expm1,
// log1p, the hyperbolic functions and their inverses, erf, erfc and lgamma of x > 0. It is correctly
// rounded, and so differs from glibc on some inputs, for sine, cosine, tangent and their inverses
// (glibc is within 0.55 ulp, and differs on about 1 input in 1000) and for tgamma (glibc is off by up
// to 6 ulp from the exact value, and differs on about half of the inputs); lgamma of x < 0 differs
// on some inputs too, see docs/differences.md for the rates. Go's math.Log and math.Log10 differ
// from glibc's in the last place for about 0.8% of the inputs, which changes the result scale
// chosen by numeric power().
package pgmath

import "math"

// Log is log of ARM's optimized-routines (math/log.c, Copyright (c) 2018, Arm Limited, MIT OR
// Apache-2.0 WITH LLVM-exception), the algorithm of glibc 2.28 and later, for a positive finite x;
// it is correctly rounded in all but about one in 100,000 cases and returns
// exactly what glibc returns.
//
// glibc on x86_64 selects at run time between a generic build and one compiled with -mfma
// -mavx2, which the compiler contracts to fused multiply-adds. This is the fused build, written
// with the contractions GCC makes (math.FMA); on the 1.5 million inputs of log_test.go's oracle it
// agrees with the host's glibc, which selects that build. The generic build differs from it in
// about 1 in 20,000 inputs, in the last place.
//
// x must be positive and finite; 0, negative, infinite and NaN inputs are not handled (no caller
// passes them).
func Log(x float64) float64 {
	const (
		off = 0x3fe6000000000000
		lo1 = 0x3fee000000000000 // asuint64(1.0 - 0x1p-4)
		hi1 = 0x3ff1090000000000 // asuint64(1.0 + 0x1.09p-4)
	)
	ix := math.Float64bits(x)
	if ix-lo1 < hi1-lo1 {
		// Close to 1.0.
		if ix == 0x3ff0000000000000 {
			return 0
		}
		B := &logPoly1
		r := x - 1.0
		r2 := r * r
		r3 := r * r2
		t := math.FMA(r3, B[10], math.FMA(r2, B[9], math.FMA(r, B[8], B[7])))
		t = math.FMA(r3, t, math.FMA(r2, B[6], math.FMA(r, B[5], B[4])))
		s := math.FMA(r3, t, math.FMA(r2, B[3], math.FMA(r, B[2], B[1])))
		w := float64(r * 0x1p27)
		rhi := float64(r+w) - w
		rlo := r - rhi
		w = float64(float64(rhi*rhi) * B[0]) // B[0] == -0.5
		hi := r + w
		lo := r - hi + w
		lo = math.FMA(float64(B[0]*rlo), rhi+r, lo)
		y := math.FMA(r3, s, lo)
		y += hi
		return y
	}

	if ix < 0x0010000000000000 {
		// Subnormal x: normalize as glibc does.
		ix = math.Float64bits(x*0x1p52) - 52<<52
	}

	// x = 2^k z; where z is in range [off,2*off) and exact.
	tmp := ix - off
	i := (tmp >> (52 - logTableBits)) % (1 << logTableBits)
	k := int64(tmp) >> 52
	iz := ix - (tmp & (0xfff << 52))
	invc := logTab[i].invc
	logc := logTab[i].logc
	z := math.Float64frombits(iz)

	// log(x) = log1p(z/c-1) + log(c) + k*Ln2; r ~= z/c - 1, |r| < 1/(2*N).
	r := math.FMA(z, invc, -1.0)
	kd := float64(k)

	// hi + lo = r + log(c) + k*Ln2.
	w := math.FMA(kd, ln2hi, logc)
	hi := w + r
	lo := math.FMA(kd, ln2lo, w-hi+r)

	// log(x) = lo + (log1p(r) - r) + hi.
	A := &logPoly
	r2 := r * r
	p := math.FMA(r2, math.FMA(r, A[4], A[3]), math.FMA(r, A[2], A[1]))
	y := math.FMA(float64(r*r2), p, math.FMA(r2, A[0], lo))
	return y + hi
}
