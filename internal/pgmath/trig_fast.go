package pgmath

import (
	"math"
	"math/big"
	"sync"
)

// The fast path of the trigonometric functions: the value as a double-double (hi + lo, about 100
// bits) from a table and a short series, with a bound on its relative error. When hi + lo rounds
// to the same double over the whole interval of that bound, the result is the correctly rounded
// one; otherwise (about 1 call in 1000) the math/big code of trig.go decides (Ziv's strategy).
// The series are cut and the doubles are rounded where the error stays near 2^-67 of the result
// (TestTrigFast measures 2^-66.8 at most over 10^6 inputs per function), and the bound allows 2^-62.

const trigRel = 0x1p-62

type dd struct{ h, l float64 }

func twoSum(a, b float64) dd {
	s := a + b
	bb := s - a
	return dd{s, (a - (s - bb)) + (b - bb)}
}

func fastTwoSum(a, b float64) dd { // |a| >= |b|
	s := a + b
	return dd{s, b - (s - a)}
}

func twoProd(a, b float64) dd {
	p := a * b
	return dd{p, math.FMA(a, b, -p)}
}

func ddAdd(a, b dd) dd {
	s := twoSum(a.h, b.h)
	return fastTwoSum(s.h, s.l+(a.l+b.l))
}

func ddAddD(a dd, b float64) dd {
	s := twoSum(a.h, b)
	return fastTwoSum(s.h, s.l+a.l)
}

func ddNeg(a dd) dd { return dd{-a.h, -a.l} }

func ddMul(a, b dd) dd {
	p := twoProd(a.h, b.h)
	return fastTwoSum(p.h, p.l+(a.h*b.l+a.l*b.h))
}

func ddDiv(a, b dd) dd {
	q := a.h / b.h
	p := twoProd(q, b.h)
	r := ((a.h - p.h) - p.l) + (a.l - q*b.l)
	return fastTwoSum(q, r/b.h)
}

// ddRound is the double that v rounds to, if it is the same for every value within rel*|v.h| of v.
func ddRound(v dd, rel float64, ok bool) (float64, bool) {
	if !ok || !(math.Abs(v.h) > 0x1p-900 && math.Abs(v.h) < 0x1p900) {
		return 0, false
	}
	err := rel * math.Abs(v.h)
	a, b := v.h+(v.l-err), v.h+(v.l+err)
	return a, a == b
}

// trigTab holds the constants of the fast path, computed with math/big on first use.
var trigTab struct {
	once           sync.Once
	sin, cos       [106]dd // sin and cos of j/128
	atan           [65]dd  // atan of j/64
	p1, p2, p3, p4 float64 // pi/2 = p1+p2+p3+p4 (+ 2^-152), p1, p2 and p3 of 33 bits
	pio2, pi       dd
}

func initTrigTab() {
	t := &trigTab
	toDD := func(v *big.Float) dd {
		h, _ := v.Float64()
		l, _ := newBig(400).Sub(v, newBig(400).SetFloat64(h)).Float64()
		return dd{h, l}
	}
	for j := range t.sin {
		s, c := sinCosBig(newBig(53).SetFloat64(float64(j)/128), 200)
		t.sin[j], t.cos[j] = toDD(s), toDD(c)
	}
	for j := range t.atan {
		t.atan[j] = toDD(atanBig(newBig(53).SetFloat64(float64(j)/64), 200))
	}
	half := newBig(400).Mul(bigPi(400), big.NewFloat(0.5))
	t.pio2, t.pi = toDD(half), toDD(bigPi(400))
	rem := newBig(400).Set(half)
	for i, p := range []*float64{&t.p1, &t.p2, &t.p3, &t.p4} {
		bits := uint(33)
		if i == 3 {
			bits = 53
		}
		part := newBig(bits).Set(rem)
		*p, _ = part.Float64()
		rem.Sub(rem, part)
	}
}

// trigDD returns sin(x) and cos(x) as double-doubles for 2^-27 <= |x| < 10^6, unless x is so close
// to a multiple of pi/2 that the reduced argument has fewer than 2^-30 left.
func trigDD(x float64) (s, c dd, ok bool) {
	if ax := math.Abs(x); !(ax >= 0x1p-27 && ax < 1e6) {
		return
	}
	trigTab.once.Do(initTrigTab)
	t := &trigTab
	// r = x - k*pi/2: the products k*p1, k*p2 and k*p3 are exact (|k| < 2^20), and so is x - k*p1.
	k := math.Round(x * (2 / math.Pi))
	r := twoSum(x-k*t.p1, -(k * t.p2))
	r = ddAddD(r, -(k * t.p3))
	r = ddAdd(r, ddNeg(twoProd(k, t.p4)))
	if math.Abs(r.h) < 0x1p-30 {
		return
	}
	neg := r.h < 0
	if neg {
		r = ddNeg(r)
	}
	// With r = j/128 + d, |d| <= 2^-8: sin r = S + C d + S q + C e and cos r = C - S d + C q - S e,
	// where q = cos d - 1 and e = sin d - d.
	j := int(r.h*128 + 0.5)
	d := twoSum(r.h-float64(j)/128, r.l)
	sq := d.h*d.h + 2*d.h*d.l
	e := d.h * sq * (-1.0/6 + sq*(1.0/120-sq/5040))
	q := sq * (-0.5 + sq*(1.0/24-sq/720))
	S, C := t.sin[j], t.cos[j]
	cd, sd := twoProd(C.h, d.h), twoProd(S.h, d.h)
	sr := ddAddD(ddAdd(S, dd{cd.h, 0}), S.h*q+C.h*e+(C.h*d.l+C.l*d.h+cd.l))
	cr := ddAddD(ddAdd(C, dd{-sd.h, 0}), C.h*q-S.h*e-(S.h*d.l+S.l*d.h+sd.l))
	if neg {
		sr = ddNeg(sr)
	}
	switch int(int64(k) & 3) {
	case 0:
		return sr, cr, true
	case 1:
		return cr, ddNeg(sr), true
	case 2:
		return ddNeg(sr), ddNeg(cr), true
	}
	return ddNeg(cr), sr, true
}

func sinDD(x float64) (dd, float64, bool) { s, _, ok := trigDD(x); return s, trigRel, ok }

func cosDD(x float64) (dd, float64, bool) { _, c, ok := trigDD(x); return c, trigRel, ok }

func tanDD(x float64) (dd, float64, bool) {
	s, c, ok := trigDD(x)
	if !ok {
		return dd{}, 0, false
	}
	return ddDiv(s, c), 2 * trigRel, true
}

// atanDD is atan(a) for 0 <= a <= 1: atan(a) = atan(c) + atan((a-c)/(1+a*c)) with c = j/64.
func atanDD(a dd) dd {
	trigTab.once.Do(initTrigTab)
	j := int(a.h*64 + 0.5)
	c := float64(j) / 64
	ac := twoProd(a.h, c)
	u := ddDiv(ddAddD(a, -c), ddAddD(dd{ac.h, ac.l + a.l*c}, 1))
	u2 := u.h * u.h
	e := u.h * u2 * (-1.0/3 + u2*(1.0/5+u2*(-1.0/7+u2*(1.0/9-u2/11))))
	return ddAddD(ddAdd(trigTab.atan[j], u), e)
}

// atanOf is atan(n/d) for n, d >= 0 with 2^-400 <= n/d <= 2^400.
func atanOf(n, d dd) (dd, bool) {
	if !(n.h/d.h >= 0x1p-400 && n.h/d.h <= 0x1p400 && n.h > 0x1p-500 && d.h > 0x1p-500 && n.h < 0x1p500 && d.h < 0x1p500) {
		return dd{}, false
	}
	if n.h <= d.h {
		return atanDD(ddDiv(n, d)), true
	}
	return ddAdd(trigTab.pio2, ddNeg(atanDD(ddDiv(d, n)))), true
}

func atanFastDD(x float64) (dd, float64, bool) {
	trigTab.once.Do(initTrigTab)
	v, ok := atanOf(dd{math.Abs(x), 0}, dd{1, 0})
	if x < 0 {
		v = ddNeg(v)
	}
	return v, trigRel, ok
}

func atan2DD(y, x float64) (dd, float64, bool) {
	trigTab.once.Do(initTrigTab)
	v, ok := atanOf(dd{math.Abs(y), 0}, dd{math.Abs(x), 0})
	if x < 0 {
		v = ddAdd(trigTab.pi, ddNeg(v))
	}
	if y < 0 {
		v = ddNeg(v)
	}
	return v, trigRel, ok
}

// sqrt1mx2 is sqrt(1-x^2) for 0 < x < 1.
func sqrt1mx2(x float64) dd {
	p := ddMul(twoSum(1, -x), twoSum(1, x))
	s := math.Sqrt(p.h)
	sq := twoProd(s, s)
	return fastTwoSum(s, (((p.h-sq.h)-sq.l)+p.l)/(2*s))
}

// asinAcosDD returns asin(|x|) or acos(|x|) for 2^-30 <= |x| < 1.
func asinAcosDD(x float64, cos bool) (dd, bool) {
	ax := math.Abs(x)
	if !(ax >= 0x1p-30 && ax < 1) {
		return dd{}, false
	}
	trigTab.once.Do(initTrigTab)
	s, a := sqrt1mx2(ax), dd{ax, 0}
	if cos {
		return atanOf(s, a)
	}
	return atanOf(a, s)
}

func asinDD(x float64) (dd, float64, bool) {
	v, ok := asinAcosDD(x, false)
	if x < 0 {
		v = ddNeg(v)
	}
	return v, trigRel, ok
}

func acosDD(x float64) (dd, float64, bool) {
	v, ok := asinAcosDD(x, true)
	if x < 0 {
		v = ddAdd(trigTab.pi, ddNeg(v))
	}
	return v, trigRel, ok
}

// Sin is the correctly rounded sine of a finite x.
func Sin(x float64) float64 {
	if f, ok := ddRound(sinDD(x)); ok {
		return f
	}
	return sinSlow(x)
}

// Cos is the correctly rounded cosine of a finite x.
func Cos(x float64) float64 {
	if f, ok := ddRound(cosDD(x)); ok {
		return f
	}
	return cosSlow(x)
}

// Tan is the correctly rounded tangent of a finite x.
func Tan(x float64) float64 {
	if f, ok := ddRound(tanDD(x)); ok {
		return f
	}
	return tanSlow(x)
}

// Atan is the correctly rounded arc tangent.
func Atan(x float64) float64 {
	if f, ok := ddRound(atanFastDD(x)); ok {
		return f
	}
	return atanSlow(x)
}

// Asin is the correctly rounded arc sine of x in [-1, 1]; other x give NaN.
func Asin(x float64) float64 {
	if f, ok := ddRound(asinDD(x)); ok {
		return f
	}
	return asinSlow(x)
}

// Acos is the correctly rounded arc cosine of x in [-1, 1]; other x give NaN.
func Acos(x float64) float64 {
	if f, ok := ddRound(acosDD(x)); ok {
		return f
	}
	return acosSlow(x)
}

// Atan2 is the correctly rounded arc tangent of y/x in the quadrant of the point (x, y).
func Atan2(y, x float64) float64 {
	if f, ok := ddRound(atan2DD(y, x)); ok {
		return f
	}
	return atan2Slow(y, x)
}
