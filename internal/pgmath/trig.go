package pgmath

import (
	"math"
	"math/big"
	"sync"
)

// Sin, Cos, Tan, Asin, Acos, Atan and Atan2 return the correctly rounded value. glibc's versions
// (IBM Accurate Mathematical Library) are within 0.55 ULP, so they return the correctly rounded
// value except in a small fraction of the inputs (about 1 in 1000, see docs/differences.md); Go's
// math package is off by 1 ULP far more often. trig_fast.go computes the value in double-double
// arithmetic, which takes 25 to 110 nanoseconds. Where that does not decide the rounding (about 1
// call in 1000, and for arguments near a multiple of pi/2, above 10^6 or tiny), this file computes
// it with math/big at 192 bits, and again with more bits when the rounding is still not decided
// (Ziv's strategy); that takes about 10 microseconds.

const trigBits = 192

var (
	piMu    sync.Mutex
	piCache *big.Float
)

// bigPi returns pi with at least prec bits (a shared value that the caller must not modify).
func bigPi(prec uint) *big.Float {
	piMu.Lock()
	defer piMu.Unlock()
	if piCache != nil && piCache.Prec() >= prec {
		return piCache
	}
	if prec < 512 {
		prec = 512
	}
	bits := prec + 64
	// Machin's formula: pi = 16 atan(1/5) - 4 atan(1/239), in fixed point with `bits` fractional
	// bits.
	atanInv := func(n int64) *big.Int {
		one := new(big.Int).Lsh(big.NewInt(1), bits)
		nn := big.NewInt(n * n)
		term := new(big.Int).Quo(one, big.NewInt(n))
		sum := new(big.Int).Set(term)
		for k := int64(1); term.Sign() != 0; k++ {
			term.Quo(term, nn)
			t := new(big.Int).Quo(term, big.NewInt(2*k+1))
			if k&1 == 1 {
				sum.Sub(sum, t)
			} else {
				sum.Add(sum, t)
			}
		}
		return sum
	}
	p := new(big.Int).Mul(big.NewInt(16), atanInv(5))
	p.Sub(p, new(big.Int).Mul(big.NewInt(4), atanInv(239)))
	f := new(big.Float).SetPrec(prec).SetInt(p)
	f.SetMantExp(f, -int(bits))
	piCache = f
	return f
}

// zivRound computes the value with compute(prec), a result accurate to better than 2^-(prec-110)
// relative, with increasing precision until the rounding to float64 is decided.
func zivRound(compute func(prec uint) *big.Float) float64 {
	for prec := uint(trigBits); ; prec *= 3 {
		v := compute(prec)
		if v.Sign() == 0 {
			return 0
		}
		e := v.MantExp(nil)
		d := new(big.Float).SetMantExp(big.NewFloat(1), e-int(prec)+110)
		lo := new(big.Float).Sub(v, d)
		hi := new(big.Float).Add(v, d)
		flo, _ := lo.Float64()
		fhi, _ := hi.Float64()
		if flo == fhi || prec > 8000 {
			f, _ := v.Float64()
			return f
		}
	}
}

func newBig(prec uint) *big.Float { return new(big.Float).SetPrec(prec) }

// trigReduce returns r and the quadrant n so that x = r + n*pi/2 (mod 2*pi), |r| <= pi/4 (a
// little more), for a finite x with |x| > 2^-30, accurate to 2^-(prec+60) absolute.
func trigReduce(x float64, prec uint) (r *big.Float, n int) {
	bx := newBig(53).SetFloat64(x)
	e := bx.MantExp(nil)
	if e < 0 {
		e = 0
	}
	w := prec + uint(e) + 64
	halfPi := newBig(w+64).Mul(bigPi(w+64), big.NewFloat(0.5))
	q := newBig(w).Quo(bx, halfPi)
	q.Add(q, big.NewFloat(0.5))
	k, _ := q.Int(nil)
	if q.Sign() < 0 && !q.IsInt() {
		k.Sub(k, big.NewInt(1))
	}
	kf := newBig(uint(e) + 64).SetInt(k)
	r = newBig(w).Sub(bx, newBig(w).Mul(kf, halfPi))
	n = int(new(big.Int).And(k, big.NewInt(3)).Int64())
	return r, n
}

// sinCosBig returns sin(r) and cos(r) at prec+20 bits for small |r| by their Taylor series.
func sinCosBig(r *big.Float, prec uint) (s, c *big.Float) {
	w := prec + 20
	r2 := newBig(w).Mul(r, r)
	s = newBig(w).Set(r)
	c = newBig(w).SetInt64(1)
	ts := newBig(w).Set(r) // r^(2k+1)/(2k+1)!
	tc := newBig(w).SetInt64(1)
	stop := -int(w) - 8
	if r.Sign() == 0 {
		return s, c
	}
	stop += r.MantExp(nil)
	for k := int64(1); ; k++ {
		tc.Mul(tc, r2)
		tc.Quo(tc, big.NewFloat(float64((2*k-1)*(2*k))))
		ts.Mul(ts, r2)
		ts.Quo(ts, big.NewFloat(float64((2*k)*(2*k+1))))
		if k&1 == 1 {
			c.Sub(c, tc)
			s.Sub(s, ts)
		} else {
			c.Add(c, tc)
			s.Add(s, ts)
		}
		if ts.Sign() == 0 || ts.MantExp(nil) < stop {
			return s, c
		}
	}
}

// sinCosOf returns sin(x) and cos(x) at prec+20 bits.
func sinCosOf(x float64, prec uint) (s, c *big.Float) {
	if math.Abs(x) < 0x1p-30 {
		return sinCosBig(newBig(53).SetFloat64(x), prec)
	}
	r, n := trigReduce(x, prec)
	sr, cr := sinCosBig(r, prec)
	switch n {
	case 0:
		return sr, cr
	case 1:
		return cr, sr.Neg(sr)
	case 2:
		return sr.Neg(sr), cr.Neg(cr)
	}
	return cr.Neg(cr), sr
}

// sinSlow is Sin by math/big only.
func sinSlow(x float64) float64 {
	if x == 0 || math.IsNaN(x) || math.IsInf(x, 0) {
		return math.Sin(x)
	}
	return zivRound(func(prec uint) *big.Float {
		s, _ := sinCosOf(x, prec)
		return s
	})
}

// cosSlow is Cos by math/big only.
func cosSlow(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return math.Cos(x)
	}
	return zivRound(func(prec uint) *big.Float {
		_, c := sinCosOf(x, prec)
		return c
	})
}

// tanSlow is Tan by math/big only.
func tanSlow(x float64) float64 {
	if x == 0 || math.IsNaN(x) || math.IsInf(x, 0) {
		return math.Tan(x)
	}
	return zivRound(func(prec uint) *big.Float {
		s, c := sinCosOf(x, prec)
		return s.Quo(s, c)
	})
}

// atanBig returns atan(a) for a >= 0 at prec+20 bits.
func atanBig(a *big.Float, prec uint) *big.Float {
	w := prec + 20
	if a.Sign() == 0 {
		return newBig(w)
	}
	if a.Cmp(big.NewFloat(1)) > 0 {
		inv := newBig(w).Quo(big.NewFloat(1), a)
		res := atanBig(inv, prec)
		halfPi := newBig(w).Mul(bigPi(w), big.NewFloat(0.5))
		return res.Sub(halfPi, res)
	}
	// atan(t) = 2 atan(t / (1 + sqrt(1 + t^2))) until t is small.
	t := newBig(w).Set(a)
	halvings := 0
	one := big.NewFloat(1)
	for t.MantExp(nil) > -4 {
		t2 := newBig(w).Mul(t, t)
		t2.Add(t2, one)
		t2.Sqrt(t2)
		t2.Add(t2, one)
		t.Quo(t, t2)
		halvings++
	}
	t2 := newBig(w).Mul(t, t)
	sum := newBig(w).Set(t)
	pw := newBig(w).Set(t)
	stop := t.MantExp(nil) - int(w) - 8
	for k := int64(1); ; k++ {
		pw.Mul(pw, t2)
		term := newBig(w).Quo(pw, big.NewFloat(float64(2*k+1)))
		if k&1 == 1 {
			sum.Sub(sum, term)
		} else {
			sum.Add(sum, term)
		}
		if term.Sign() == 0 || term.MantExp(nil) < stop {
			break
		}
	}
	return sum.SetMantExp(sum, halvings)
}

// atanSlow is Atan by math/big only.
func atanSlow(x float64) float64 {
	if x == 0 || math.IsNaN(x) {
		return x
	}
	if math.IsInf(x, 0) {
		return math.Copysign(math.Pi/2, x)
	}
	neg := x < 0
	ax := math.Abs(x)
	f := zivRound(func(prec uint) *big.Float { return atanBig(newBig(53).SetFloat64(ax), prec) })
	if neg {
		return -f
	}
	return f
}

// asinRatio returns the argument of atan with asin(x) = atan(x / sqrt(1 - x^2)) for 0 < x < 1, and
// the same with the roles of sine and cosine exchanged if cos is true.
func asinRatio(x float64, prec uint, cos bool) *big.Float {
	w := prec + 20
	bx := newBig(53).SetFloat64(x)
	d := newBig(w+120).Mul(bx, bx)
	d.Sub(big.NewFloat(1), d)
	d.Sqrt(d)
	if cos {
		return newBig(w).Quo(d, bx)
	}
	return newBig(w).Quo(bx, d)
}

// asinSlow is Asin by math/big only.
func asinSlow(x float64) float64 {
	switch {
	case x == 0 || math.IsNaN(x):
		return x
	case math.Abs(x) > 1 || math.IsInf(x, 0):
		return math.NaN()
	case math.Abs(x) == 1:
		return math.Copysign(math.Pi/2, x)
	}
	ax := math.Abs(x)
	f := zivRound(func(prec uint) *big.Float { return atanBig(asinRatio(ax, prec, false), prec) })
	if x < 0 {
		return -f
	}
	return f
}

// acosSlow is Acos by math/big only.
func acosSlow(x float64) float64 {
	switch {
	case math.IsNaN(x) || math.Abs(x) > 1:
		return math.NaN()
	case x == 1:
		return 0
	case x == -1:
		return math.Pi
	case x == 0:
		return math.Pi / 2
	}
	ax := math.Abs(x)
	return zivRound(func(prec uint) *big.Float {
		res := atanBig(asinRatio(ax, prec, true), prec)
		if x < 0 {
			res.Sub(bigPi(prec+20), res)
		}
		return res
	})
}

// atan2Slow is Atan2 by math/big only.
func atan2Slow(y, x float64) float64 {
	switch {
	case math.IsNaN(x) || math.IsNaN(y):
		return math.NaN()
	case y == 0:
		if x > 0 || (x == 0 && !math.Signbit(x)) {
			return y
		}
		return math.Copysign(math.Pi, y)
	case x == 0:
		return math.Copysign(math.Pi/2, y)
	case math.IsInf(x, 0) && math.IsInf(y, 0):
		if x > 0 {
			return math.Copysign(math.Pi/4, y)
		}
		return math.Copysign(3*math.Pi/4, y)
	case math.IsInf(y, 0):
		return math.Copysign(math.Pi/2, y)
	case math.IsInf(x, 0):
		if x > 0 {
			return math.Copysign(0, y)
		}
		return math.Copysign(math.Pi, y)
	}
	by, bx := newBig(53).SetFloat64(math.Abs(y)), newBig(53).SetFloat64(math.Abs(x))
	f := zivRound(func(prec uint) *big.Float {
		a := newBig(prec+20).Quo(by, bx)
		res := atanBig(a, prec)
		if x < 0 {
			res.Sub(bigPi(prec+20), res)
		}
		return res
	})
	return math.Copysign(f, y)
}
