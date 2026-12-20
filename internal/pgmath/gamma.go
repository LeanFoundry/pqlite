package pgmath

import (
	"math"
	"math/big"
	"sync"
)

// Tgamma is the gamma function, correctly rounded (to within 2^-130 of a tie). glibc 2.36's tgamma
// is not correctly rounded (it is off by up to 6 ulp from the exact value, and differs from the
// result here for about half of the arguments) and its code is LGPL, so this computes the value
// with math/big instead (Stirling's series after shifting the argument to 40 or more, and the
// reflection formula for a negative argument). It returns +Inf or -Inf for 0, +Inf for +Inf and
// for overflow, NaN for -Inf and the negative integers, and 0 for an underflow. A call takes about
// 40 microseconds.
func Tgamma(x float64) float64 {
	switch {
	case math.IsNaN(x), math.IsInf(x, -1):
		return math.NaN()
	case math.IsInf(x, 1), x > 200:
		return math.Inf(1)
	case x == 0:
		return math.Copysign(math.Inf(1), x)
	case x < 0 && x == math.Floor(x):
		return math.NaN()
	case x < -200:
		return 0
	}
	const w = 256
	bx := newBig(53).SetFloat64(x)
	var g *big.Float
	if x > 0 {
		g = gammaPos(bx, w)
	} else {
		// Gamma(x) = pi / (sin(pi x) Gamma(1 - x)).
		k := math.Floor(x + 0.5)
		s, _ := sinCosBig(newBig(w).Mul(bigPi(w), newBig(w).Sub(bx, newBig(53).SetFloat64(k))), w)
		if math.Mod(k, 2) != 0 {
			s.Neg(s)
		}
		g = gammaPos(newBig(w).Sub(newBig(53).SetInt64(1), bx), w)
		g.Mul(g, s)
		g.Quo(bigPi(w), g)
	}
	f, _ := g.Float64()
	return f
}

// stirling holds the numerators and denominators of the Bernoulli numbers B2 to B30.
var stirling = [...][2]int64{
	{1, 6}, {-1, 30}, {1, 42}, {-1, 30}, {5, 66}, {-691, 2730}, {7, 6}, {-3617, 510},
	{43867, 798}, {-174611, 330}, {854513, 138}, {-236364091, 2730}, {8553103, 6},
	{-23749461029, 870}, {8615841276005, 14322},
}

// gammaPos returns Gamma(x) for x > 0 at w bits plus a margin.
func gammaPos(x *big.Float, w uint) *big.Float {
	w += 32
	z := newBig(w).Set(x)
	prod := newBig(w).SetInt64(1)
	one := newBig(w).SetInt64(1)
	forty := newBig(w).SetInt64(40)
	for z.Cmp(forty) < 0 {
		prod.Mul(prod, z)
		z.Add(z, one)
	}
	// ln Gamma(z) = (z - 1/2) ln z - z + ln(2 pi) / 2 + sum B2k / (2k (2k - 1) z^(2k-1)).
	lz := bigLog(z, w)
	sum := newBig(w).Sub(z, newBig(w).SetFloat64(0.5))
	sum.Mul(sum, lz)
	sum.Sub(sum, z)
	sum.Add(sum, newBig(w).Quo(bigLog(newBig(w).Mul(bigPi(w), newBig(w).SetInt64(2)), w), newBig(w).SetInt64(2)))
	z2 := newBig(w).Mul(z, z)
	zp := newBig(w).Set(z) // z^(2k-1)
	for i, b := range stirling {
		k := int64(i + 1)
		t := newBig(w).Quo(newBig(w).SetInt64(b[0]), newBig(w).SetInt64(b[1]*2*k*(2*k-1)))
		sum.Add(sum, t.Quo(t, zp))
		zp.Mul(zp, z2)
	}
	g := bigExp(sum, w)
	return g.Quo(g, prod)
}

var (
	ln2Once sync.Once
	ln2Val  *big.Float
)

// bigLn2 returns ln 2 at 512 bits, as 2 atanh(1/3).
func bigLn2() *big.Float {
	ln2Once.Do(func() {
		const w = 512
		third := newBig(w).Quo(newBig(w).SetInt64(1), newBig(w).SetInt64(3))
		ln2Val = atanhSeries(third, w)
		ln2Val.Mul(ln2Val, newBig(w).SetInt64(2))
	})
	return ln2Val
}

// atanhSeries returns atanh(z) for small |z| (up to 0.2) at w bits.
func atanhSeries(z *big.Float, w uint) *big.Float {
	z2 := newBig(w).Mul(z, z)
	p := newBig(w).Set(z)
	sum := newBig(w).Set(z)
	for k := int64(1); ; k++ {
		p.Mul(p, z2)
		t := newBig(w).Quo(p, newBig(w).SetInt64(2*k+1))
		sum.Add(sum, t)
		if t.Sign() == 0 || t.MantExp(nil) < sum.MantExp(nil)-int(w)-8 {
			return sum
		}
	}
}

// bigLog returns ln x for x > 0 at w bits.
func bigLog(x *big.Float, w uint) *big.Float {
	m := newBig(w)
	e := x.MantExp(m) // x = m 2^e, 0.5 <= m < 1
	if m.Cmp(newBig(w).SetFloat64(math.Sqrt2/2)) < 0 {
		m.Mul(m, newBig(w).SetInt64(2))
		e--
	}
	one := newBig(w).SetInt64(1)
	z := newBig(w).Quo(newBig(w).Sub(m, one), newBig(w).Add(m, one))
	r := atanhSeries(z, w)
	r.Mul(r, newBig(w).SetInt64(2))
	return r.Add(r, newBig(w).Mul(bigLn2(), newBig(w).SetInt64(int64(e))))
}

// bigExp returns e^a at w bits for |a| below about 1000.
func bigExp(a *big.Float, w uint) *big.Float {
	ln2 := bigLn2()
	q, _ := newBig(w).Quo(a, ln2).Float64()
	k := int64(math.Floor(q + 0.5))
	r := newBig(w).Sub(a, newBig(w).Mul(ln2, newBig(w).SetInt64(k)))
	sum := newBig(w).SetInt64(1)
	t := newBig(w).SetInt64(1)
	for i := int64(1); ; i++ {
		t.Mul(t, r)
		t.Quo(t, newBig(w).SetInt64(i))
		sum.Add(sum, t)
		if t.Sign() == 0 || t.MantExp(nil) < -int(w)-8 {
			break
		}
	}
	return sum.SetMantExp(sum, int(k))
}
