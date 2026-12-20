package pgmath

import (
	"math"
	"math/big"
	"math/rand"
	"os"
	"strconv"
	"testing"
)

// benchArgs are random arguments in [lo, hi), the same for every run.
func benchArgs(lo, hi float64) []float64 {
	r := rand.New(rand.NewSource(1))
	a := make([]float64, 1024)
	for i := range a {
		a[i] = lo + r.Float64()*(hi-lo)
	}
	return a
}

func BenchmarkTrig(b *testing.B) {
	wide, unit, pos := benchArgs(-10, 10), benchArgs(-1, 1), benchArgs(0.5, 30)
	for _, c := range []struct {
		name string
		f    func(float64) float64
		args []float64
	}{
		{"Sin", Sin, wide}, {"Cos", Cos, wide}, {"Tan", Tan, wide}, {"Atan", Atan, wide},
		{"Asin", Asin, unit}, {"Acos", Acos, unit}, {"Tgamma", Tgamma, pos},
	} {
		b.Run(c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				c.f(c.args[i&1023])
			}
		})
	}
	b.Run("Atan2", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			Atan2(wide[i&1023], wide[(i*7+3)&1023])
		}
	})
}

func uniform(lo, hi float64) func(r *rand.Rand) float64 {
	return func(r *rand.Rand) float64 { return lo + r.Float64()*(hi-lo) }
}

// logUniform is a random sign times 2^e with e in [lo, hi).
func logUniform(lo, hi float64) func(r *rand.Rand) float64 {
	return func(r *rand.Rand) float64 {
		return math.Copysign(math.Exp2(lo+r.Float64()*(hi-lo)), float64(r.Intn(2)*2-1))
	}
}

// nearMultiple is a double within a few ulp of k*pi/2 for a random k below 2^kbits.
func nearMultiple(kbits int) func(r *rand.Rand) float64 {
	return func(r *rand.Rand) float64 {
		x := float64(r.Int63n(1<<kbits)-1<<(kbits-1)) * (math.Pi / 2)
		for i := r.Intn(6); i > 0; i-- {
			x = math.Nextafter(x, math.Inf(1-2*r.Intn(2)))
		}
		return x
	}
}

// nearOne is 1 - 2^-u or -(1 - 2^-u) for u in [1, 53].
func nearOne(r *rand.Rand) float64 {
	return math.Copysign(1-math.Exp2(-1-52*r.Float64()), float64(r.Intn(2)*2-1))
}

// exactTrig is the value at 192 bits with the code of the slow path, for the check of the bound.
func exactTrig(name string, x, y float64) *big.Float {
	ax, w := newBig(53).SetFloat64(math.Abs(x)), uint(trigBits)
	var v *big.Float
	switch name {
	case "Sin":
		v, _ = sinCosOf(x, w)
	case "Cos":
		_, v = sinCosOf(x, w)
	case "Tan":
		s, c := sinCosOf(x, w)
		v = s.Quo(s, c)
	case "Atan":
		v = atanBig(ax, w)
		if x < 0 {
			v.Neg(v)
		}
	case "Asin":
		v = atanBig(asinRatio(math.Abs(x), w, false), w)
		if x < 0 {
			v.Neg(v)
		}
	case "Acos":
		v = atanBig(asinRatio(math.Abs(x), w, true), w)
		if x < 0 {
			v.Sub(bigPi(w+20), v)
		}
	case "Atan2": // the arguments of Atan2 in order: x is its y and y is its x
		v = atanBig(newBig(w+20).Quo(ax, newBig(53).SetFloat64(math.Abs(y))), w)
		if y < 0 {
			v.Sub(bigPi(w+20), v)
		}
		if x < 0 {
			v.Neg(v)
		}
	}
	return v
}

// TestTrigFast checks the fast path against the math/big path: the same result for every input,
// and a relative error of the double-double value that is far below the bound that it declares.
// PGMATH_FAST_N sets the number of inputs per function (default 100000; 1000000 was run too).
func TestTrigFast(t *testing.T) {
	n := 100000
	if s := os.Getenv("PGMATH_FAST_N"); s != "" {
		n, _ = strconv.Atoi(s)
	}
	wide := []func(*rand.Rand) float64{uniform(-10, 10), uniform(-1e5, 1e5), uniform(-1e6, 1e6), logUniform(-30, 20), nearMultiple(10), nearMultiple(19)}
	for _, c := range []struct {
		name string
		gens []func(*rand.Rand) float64
		dd   func(x, y float64) (dd, float64, bool)
		slow func(x, y float64) float64
	}{
		{"Sin", wide, func(x, _ float64) (dd, float64, bool) { return sinDD(x) }, func(x, _ float64) float64 { return sinSlow(x) }},
		{"Cos", wide, func(x, _ float64) (dd, float64, bool) { return cosDD(x) }, func(x, _ float64) float64 { return cosSlow(x) }},
		{"Tan", wide, func(x, _ float64) (dd, float64, bool) { return tanDD(x) }, func(x, _ float64) float64 { return tanSlow(x) }},
		{"Atan", []func(*rand.Rand) float64{uniform(-10, 10), uniform(-1, 1), logUniform(-30, 70)},
			func(x, _ float64) (dd, float64, bool) { return atanFastDD(x) }, func(x, _ float64) float64 { return atanSlow(x) }},
		{"Asin", []func(*rand.Rand) float64{uniform(-1, 1), logUniform(-30, 0), nearOne},
			func(x, _ float64) (dd, float64, bool) { return asinDD(x) }, func(x, _ float64) float64 { return asinSlow(x) }},
		{"Acos", []func(*rand.Rand) float64{uniform(-1, 1), logUniform(-30, 0), nearOne},
			func(x, _ float64) (dd, float64, bool) { return acosDD(x) }, func(x, _ float64) float64 { return acosSlow(x) }},
		{"Atan2", []func(*rand.Rand) float64{uniform(-10, 10), logUniform(-40, 40), logUniform(-5, 5)}, atan2DD, atan2Slow},
	} {
		r := rand.New(rand.NewSource(7))
		fast := map[string]func(x, y float64) float64{
			"Sin": func(x, _ float64) float64 { return Sin(x) }, "Cos": func(x, _ float64) float64 { return Cos(x) },
			"Tan": func(x, _ float64) float64 { return Tan(x) }, "Atan": func(x, _ float64) float64 { return Atan(x) },
			"Asin": func(x, _ float64) float64 { return Asin(x) }, "Acos": func(x, _ float64) float64 { return Acos(x) },
			"Atan2": Atan2,
		}[c.name]
		fallbacks, mainFallbacks, maxRel := 0, 0, 0.0
		for i := 0; i < n; i++ {
			g := c.gens[i%len(c.gens)]
			x, y := g(r), 0.0
			if c.name == "Atan2" {
				y = x
				x = c.gens[(i+1)%len(c.gens)](r)
			}
			v, rel, ok := c.dd(x, y)
			if _, ok := ddRound(v, rel, ok); !ok {
				fallbacks++
				if i%len(c.gens) == 0 {
					mainFallbacks++
				}
			}
			if got, want := fast(x, y), c.slow(x, y); math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("%s(%v, %v) = %v, the math/big path gives %v", c.name, x, y, got, want)
			}
			if ok && i%8 == 0 {
				ex := exactTrig(c.name, x, y)
				err := new(big.Float).SetPrec(300).Sub(ex, new(big.Float).SetPrec(300).SetFloat64(v.h))
				err.Sub(err, new(big.Float).SetPrec(300).SetFloat64(v.l))
				err.Quo(err, ex)
				f, _ := err.Float64()
				maxRel = math.Max(maxRel, math.Abs(f))
			}
		}
		t.Logf("%s: %d inputs, %d took the math/big path (the near multiples of pi/2 do by design), largest relative error %.3g (bound %.3g)", c.name, n, fallbacks, maxRel, rel(c.name))
		if maxRel > rel(c.name)/16 {
			t.Errorf("%s: relative error %.3g is not far below the bound %.3g", c.name, maxRel, rel(c.name))
		}
		if mainFallbacks > n/len(c.gens)/100 {
			t.Errorf("%s: %d of the %d ordinary inputs took the math/big path", c.name, mainFallbacks, n/len(c.gens))
		}
	}
}

func rel(name string) float64 {
	if name == "Tan" {
		return 2 * trigRel
	}
	return trigRel
}
