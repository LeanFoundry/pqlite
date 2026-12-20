package pgmath

import "math"

// Log10 is log10 of Sun's fdlibm (e_log10.c, see fdlibm.go for the notice) built on Log: exact
// powers of ten give exactly the exponent (math.Log10(1000) is 2.9999999999999996).
//
// x must be positive and finite; 0, negative, infinite and NaN inputs are not handled (no caller
// passes them).
func Log10(x float64) float64 {
	const (
		ivln10  = 4.34294481903251816668e-01
		log102h = 3.01029995663611771306e-01
		log102l = 3.69423907715893078616e-13
	)
	bits := math.Float64bits(x)
	var k int32
	if bits < 1<<52 {
		// Subnormal x: scale up as e_log10.c does.
		k = -54
		x *= 0x1p54
		bits = math.Float64bits(x)
	}
	hx := uint32(bits >> 32)
	k += int32(hx>>20) - 1023
	i := int32(uint32(k) >> 31)
	hx = hx&0x000fffff | uint32(0x3ff-i)<<20
	y := float64(k + i)
	x = math.Float64frombits(uint64(hx)<<32 | bits&0xffffffff)
	z := float64(y*log102l) + float64(ivln10*Log(x))
	return z + float64(y*log102h)
}
