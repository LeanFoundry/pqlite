package pgnum

// Tests of mul.go, div.go and misc.go. The properties compare with math/big (allowed in tests
// only); the tables are numeric.c's logic and rows of tests/golden/types/numeric/arith.out
// (recorded from PostgreSQL 18.7), marked "arith.out".

import (
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
)

// bigOf returns the scaled integer of finite numeric text: 12.50 is 1250 with scale 2.
func bigOf(s string) (*big.Int, int) {
	scale := 0
	if i := strings.IndexByte(s, '.'); i >= 0 {
		scale = len(s) - i - 1
		s = s[:i] + s[i+1:]
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic("bad numeric text " + s)
	}
	return n, scale
}

// bigText is the numeric text of n / 10^scale with exactly scale decimals.
func bigText(n *big.Int, scale int) string {
	digits := new(big.Int).Abs(n).String()
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale-len(digits)+1) + digits
	}
	s := digits
	if scale > 0 {
		s = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	}
	if n.Sign() < 0 {
		s = "-" + s
	}
	return s
}

func pow10(n int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }

// randDec returns random numeric text of at most maxDigits significant digits. A quarter of the
// values draw their digits from {0, 9}, which gives carries across many base-10,000 digits.
func randDec(rng *rand.Rand, maxDigits int) string {
	n := 1 + rng.IntN(maxDigits)
	b := make([]byte, n)
	boundary := rng.IntN(4) == 0
	for i := range b {
		b[i] = byte('0' + rng.IntN(10))
		if boundary {
			b[i] = "09"[rng.IntN(2)]
		}
	}
	if b[0] == '0' {
		b[0] = '1'
	}
	num, _ := bigOf(string(b))
	if rng.IntN(2) == 0 {
		num.Neg(num)
	}
	return bigText(num, rng.IntN(n+6))
}

func randNonZero(rng *rand.Rand, maxDigits int) string {
	for {
		s := randDec(rng, maxDigits)
		if v, _ := bigOf(s); v.Sign() != 0 {
			return s
		}
	}
}

// roundDiv is n / d rounded half away from zero.
func roundDiv(n, d *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(n, d, new(big.Int))
	r.Abs(r).Lsh(r, 1)
	if r.CmpAbs(d) >= 0 {
		if (n.Sign() < 0) != (d.Sign() < 0) {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	return q
}

func TestMulFullScale(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 1))
	for i := 0; i < 3000; i++ {
		maxDigits := [...]int{6, 30, 80, 400}[i%4]
		a, b := randDec(rng, maxDigits), randDec(rng, maxDigits)
		got, err := Mul(mustParse(t, a), mustParse(t, b))
		if err != nil {
			t.Fatalf("%s * %s: %v", a, b, err)
		}
		ia, sa := bigOf(a)
		ib, sb := bigOf(b)
		if want := bigText(ia.Mul(ia, ib), sa+sb); got.String() != want {
			t.Fatalf("%s * %s = %s, want %s", a, b, got.String(), want)
		}
	}
}

// TestMulNormalize multiplies operands long enough that the accumulators of mulVar must be
// normalized (more than about 1,800 nonzero digit pairs).
func TestMulNormalize(t *testing.T) {
	for _, tt := range []struct{ a, b string }{
		{strings.Repeat("9", 20000), strings.Repeat("9", 20000)},
		{strings.Repeat("9", 20001) + ".5", strings.Repeat("9", 15000) + "." + strings.Repeat("9", 5000)},
		{strings.Repeat("9999", 9000), strings.Repeat("9", 30000)},
	} {
		got, err := Mul(mustParse(t, tt.a), mustParse(t, tt.b))
		if err != nil {
			t.Fatal(err)
		}
		ia, sa := bigOf(tt.a)
		ib, sb := bigOf(tt.b)
		if want := bigText(ia.Mul(ia, ib), sa+sb); got.String() != want {
			t.Errorf("%.20s... * %.20s...: product differs from the schoolbook product", tt.a, tt.b)
		}
	}
}

// TestMulTruncated: mulVar below full scale computes a truncated product with MUL_GUARD_DIGITS guard
// digits, so it is the exact product rounded to rscale up to one unit in the last place; at or
// above full scale it is exact.
func TestMulTruncated(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 2))
	nines := func() string { // mostly 9s with scattered other digits: the carries the guard digits must absorb
		n := 20 + rng.IntN(60)
		b := make([]byte, n)
		for j := range b {
			b[j] = '9'
			if rng.IntN(12) == 0 {
				b[j] = byte('0' + rng.IntN(10))
			}
		}
		num, _ := bigOf(string(b))
		return bigText(num, n-rng.IntN(5))
	}
	differ := 0
	for i := 0; i < 12000; i++ {
		a, b := randDec(rng, [...]int{10, 60, 200}[i%3]), randDec(rng, [...]int{10, 60, 200}[i%3])
		if i >= 6000 {
			a, b = nines(), nines()
		}
		ia, sa := bigOf(a)
		ib, sb := bigOf(b)
		full := sa + sb
		prod := ia.Mul(ia, ib)
		rscale := rng.IntN(full + 4)
		got := mulVar(mustParse(t, a), mustParse(t, b), rscale)
		if got.dscale != rscale {
			t.Fatalf("%s * %s at %d: dscale %d", a, b, rscale, got.dscale)
		}
		gn, gs := bigOf(got.String())
		if gs != rscale {
			t.Fatalf("%s * %s at %d: text %s", a, b, rscale, got.String())
		}
		var want *big.Int
		if rscale >= full {
			want = prod.Mul(prod, pow10(rscale-full))
		} else {
			want = roundDiv(prod, pow10(full-rscale))
		}
		diff := new(big.Int).Sub(gn, want)
		if diff.CmpAbs(big.NewInt(1)) > 0 || (rscale >= full && diff.Sign() != 0) {
			t.Fatalf("%s * %s at %d = %s, want %s", a, b, rscale, got.String(), bigText(want, rscale))
		}
		if diff.Sign() != 0 {
			differ++
		}
	}
	if differ == 0 {
		t.Error("no truncated product differs from the rounded exact product: the truncation is not exercised")
	}
	t.Logf("%d of 12000 truncated products differ from the rounded exact product by one unit", differ)
}

func TestMulOverflow(t *testing.T) {
	// The exact product 125e-16384 has scale 16384, more than can be displayed: it is rounded
	// to 16383, 12.5 units of the last place, which gives 13.
	got, err := Mul(mustParse(t, "0."+strings.Repeat("0", 8191)+"5"), mustParse(t, "0."+strings.Repeat("0", 8190)+"25"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "0." + strings.Repeat("0", 16381) + "13"; got.String() != want {
		t.Errorf("rounded product %.40s... has %d decimals", got.String(), got.dscale)
	}
	_, err = Mul(mustParse(t, strings.Repeat("9", 131072)), mustParse(t, "10")) // arith.out
	if got, want := errText(err), "22003: value overflows numeric format"; got != want {
		t.Errorf("overflow error %q, want %q", got, want)
	}
}

// checkDivision compares Div, DivTrunc, Mod and divModVar of a and b with math/big.
func checkDivision(t *testing.T, a, b string) {
	t.Helper()
	va, vb := mustParse(t, a), mustParse(t, b)
	ia, sa := bigOf(a)
	ib, sb := bigOf(b)

	// Div: rounded at the scale selectDivScale chose
	got, err := Div(va, vb)
	if err != nil {
		t.Fatalf("%s / %s: %v", a, b, err)
	}
	rscale := selectDivScale(va, vb)
	if got.dscale != rscale {
		t.Fatalf("%s / %s: dscale %d, want %d", a, b, got.dscale, rscale)
	}
	n := new(big.Int).Mul(ia, pow10(sb+rscale))
	d := new(big.Int).Mul(ib, pow10(sa))
	if want := bigText(roundDiv(n, d), rscale); got.String() != want {
		t.Fatalf("%s / %s = %s, want %s", a, b, got.String(), want)
	}

	// DivTrunc
	got, err = DivTrunc(va, vb)
	if err != nil {
		t.Fatal(err)
	}
	n = new(big.Int).Mul(ia, pow10(sb))
	trunc := new(big.Int).Quo(n, d)
	if want := bigText(trunc, 0); got.String() != want {
		t.Fatalf("div(%s, %s) = %s, want %s", a, b, got.String(), want)
	}

	// Mod: x - trunc(x / y) * y at the larger scale
	got, err = Mod(va, vb)
	if err != nil {
		t.Fatal(err)
	}
	s := max(sa, sb)
	ra := new(big.Int).Mul(ia, pow10(s-sa))
	rb := new(big.Int).Mul(ib, pow10(s-sb))
	if want := bigText(ra.Rem(ra, rb), s); got.String() != want {
		t.Fatalf("mod(%s, %s) = %s, want %s", a, b, got.String(), want)
	}

	// divModVar, which starts from an approximate quotient and corrects it
	q, r, err := divModVar(va, vb)
	if err != nil {
		t.Fatal(err)
	}
	if q.String() != bigText(trunc, q.dscale) || r.String() != got.String() {
		t.Fatalf("div_mod_var(%s, %s) = %s, %s; want %s, %s", a, b, q.String(), r.String(), bigText(trunc, 0), got.String())
	}
}

func TestDivProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 3))
	for i := 0; i < 6000; i++ {
		// divisors of 1-2 digits, 3-4 digits and long ones
		checkDivision(t, randDec(rng, 150), randNonZero(rng, [...]int{7, 15, 16, 30, 70, 160}[i%6]))
	}
	// long dividends, where the dividend entries must be normalized in the middle of the division
	for _, b := range []string{"7" + strings.Repeat("3", 99), strings.Repeat("9", 200) + ".5", "1" + strings.Repeat("0", 60) + "1"} {
		checkDivision(t, strings.Repeat("9", 30000), b)
		checkDivision(t, "-"+strings.Repeat("98765", 5000)+".123", b)
	}
	// 1-2 digit divisors (1234567 is two base-10,000 digits), 3-4 digit divisors (div_var_int64): below 2^64 / NBASE and above it, which needs the 128-bit carry
	for _, b := range []string{"1234567", "123456789012345", "1844674407370955", "1844674407370956", "9999999999999999", "-9999999999999999", "0.9999999999999999"} {
		for _, a := range []string{"1", "99999999999999999999999999999999", "0.0000000001", "-123456789012345678901234567890.123456789"} {
			checkDivision(t, a, b)
		}
	}
}

// TestDivApproximate: with exact = false the quotient digits are approximated, which can be off by
// one in the last digit.
func TestDivApproximate(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 4))
	differ := 0
	for i := 0; i < 3000; i++ {
		// divisors of more than 2 * (DIV_GUARD_DIGITS + 2) base-10,000 digits take the approximate path
		a, b := randDec(rng, 200), randNonZero(rng, 400)
		for len(mustParse(t, b).digits) < 13 {
			b = randNonZero(rng, 400)
		}
		ia, sa := bigOf(a)
		ib, sb := bigOf(b)
		rscale := rng.IntN(60)
		round := rng.IntN(2) == 0
		got, err := divVar(mustParse(t, a), mustParse(t, b), rscale, round, false)
		if err != nil {
			t.Fatal(err)
		}
		n := new(big.Int).Mul(ia, pow10(sb+rscale))
		d := new(big.Int).Mul(ib, pow10(sa))
		want := new(big.Int).Quo(n, d)
		if round {
			want = roundDiv(n, d)
		}
		gn, gs := bigOf(got.String())
		if gs != rscale {
			t.Fatalf("%s / %s at %d: text %s", a, b, rscale, got.String())
		}
		diff := new(big.Int).Sub(gn, want)
		if diff.CmpAbs(big.NewInt(1)) > 0 {
			t.Fatalf("%s / %s at %d = %s, want %s", a, b, rscale, got.String(), bigText(want, rscale))
		}
		if diff.Sign() != 0 {
			differ++
		}
	}
	t.Logf("%d of 3000 approximate quotients differ from the exact one", differ)
}

func TestSelectDivScale(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{
		{"1.5", "2.25", 20}, {"1", "3.0", 20}, {"1.0", "3", 20}, {"2", "3.00000", 20}, // arith.out
		{"10", "3.0", 16}, {"100", "3.0", 16}, {"1e10", "7", 8}, // arith.out
		{"1", "7.0000000000000000000000000001", 28},
		{"0", "5", 20}, {"7", "2", 16}, {"1", "10000", 24}, {"0.0001", "1", 24}, {"1e100", "1", 0}, {"1", "1e100", 120}, {"1", "3.5", 20},
	} {
		if got := selectDivScale(mustParse(t, tt.a), mustParse(t, tt.b)); got != tt.want {
			t.Errorf("selectDivScale(%s, %s) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

// binaryTable runs f over rows of {a, b, want}, where want is numeric text or "ERR code: message".
func binaryTable(t *testing.T, name string, f func(a, b Var) (Var, error), rows [][3]string) {
	t.Helper()
	for _, r := range rows {
		got, err := f(mustParse(t, r[0]), mustParse(t, r[1]))
		text := ""
		if err != nil {
			text = "ERR " + errText(err)
		} else {
			text = got.String()
		}
		if text != r[2] {
			t.Errorf("%s(%s, %s) = %s, want %s", name, r[0], r[1], text, r[2])
		}
	}
}

func TestMulDivModTable(t *testing.T) {
	const divZero = "ERR 22012: division by zero"
	binaryTable(t, "mul", Mul, [][3]string{
		{"1.5", "2.25", "3.375"}, {"100", "0.001", "0.100"}, {"0.1", "0.1", "0.01"}, {"0.000001", "0.000001", "0.000000000001"},
		{"123456789.123456789", "987654321.987654321", "121932631356500531.347203169112635269"}, // arith.out
		{"15000000000", "15000000000", "225000000000000000000"}, {"0", "5.50", "0.00"}, {"-0.5", "0", "0.0"},
		{"-3", "4", "-12"}, {"-3", "-4", "12"}, {"10000", "10000", "100000000"}, {"9999.9999", "9999.9999", "99999998.00000001"},
		{"NaN", "0", "NaN"}, {"0", "NaN", "NaN"}, {"NaN", "Infinity", "NaN"},
		{"Infinity", "2", "Infinity"}, {"Infinity", "-2", "-Infinity"}, {"-2", "Infinity", "-Infinity"}, {"-Infinity", "-2", "Infinity"},
		{"Infinity", "Infinity", "Infinity"}, {"Infinity", "-Infinity", "-Infinity"}, {"-Infinity", "-Infinity", "Infinity"},
		{"Infinity", "0", "NaN"}, {"0.00", "Infinity", "NaN"}, {"-Infinity", "0", "NaN"}, {"0", "-Infinity", "NaN"},
	})
	binaryTable(t, "div", Div, [][3]string{
		{"1.5", "2.25", "0.66666666666666666667"}, {"1", "3.0", "0.33333333333333333333"}, {"10", "3.0", "3.3333333333333333"}, // arith.out
		{"2", "3.00000", "0.66666666666666666667"}, {"100", "3.0", "33.3333333333333333"}, {"1e10", "7", "1428571428.57142857"},
		{"1", "7.0000000000000000000000000001", "0.1428571428571428571428571429"},
		{"7", "2", "3.5000000000000000"}, {"-7", "2", "-3.5000000000000000"}, {"6", "-3", "-2.0000000000000000"},
		{"0", "5", "0.00000000000000000000"}, {"1", "0.5", "2.0000000000000000"},
		{"1", "0", divZero}, {"0", "0.0", divZero}, {"1.5", "0", divZero}, {"Infinity", "0", divZero}, {"-Infinity", "0.0", divZero},
		{"NaN", "0", "NaN"}, {"NaN", "1", "NaN"}, {"1", "NaN", "NaN"}, {"Infinity", "2", "Infinity"}, {"Infinity", "-2", "-Infinity"},
		{"-Infinity", "2", "-Infinity"}, {"-Infinity", "-2", "Infinity"}, {"1", "Infinity", "0"}, {"-5", "-Infinity", "0"}, {"0", "Infinity", "0"},
		{"Infinity", "Infinity", "NaN"}, {"Infinity", "-Infinity", "NaN"}, {"-Infinity", "Infinity", "NaN"},
	})
	binaryTable(t, "div_trunc", DivTrunc, [][3]string{
		{"7", "2", "3"}, {"-7", "2", "-3"}, {"7.5", "2", "3"}, {"7", "-2", "-3"}, {"7.5", "2.5", "3"}, {"0", "5", "0"}, // arith.out
		{"1", "3", "0"}, {"-1", "3", "0"}, {"0.5", "0.25", "2"}, {"100000000000000000000", "3", "33333333333333333333"},
		{"NaN", "1", "NaN"}, {"Infinity", "2", "Infinity"}, {"1", "Infinity", "0"},
		{"1", "0", divZero}, {"Infinity", "0", divZero}, {"Infinity", "Infinity", "NaN"},
	})
	binaryTable(t, "mod", Mod, [][3]string{
		{"7", "2", "1"}, {"-7", "2", "-1"}, {"7.5", "2", "1.5"}, {"7", "-2", "1"}, {"0", "5", "0"}, {"5.00", "2", "1.00"}, // arith.out
		{"1.5", "2.25", "1.50"}, {"7", "2.5", "2.0"}, {"-7", "3.0", "-1.0"}, {"7", "-3.0", "1.0"}, {"7.50", "2.5", "0.00"}, {"0.3", "0.1", "0.0"},
		{"NaN", "1", "NaN"}, {"1", "NaN", "NaN"}, {"1", "Infinity", "1"}, {"-5", "Infinity", "-5"}, {"5.00", "-Infinity", "5.00"},
		{"Infinity", "5", "NaN"}, {"-Infinity", "5", "NaN"}, {"Infinity", "Infinity", "NaN"},
		{"1", "0.0", divZero}, {"1", "0.00", divZero}, {"Infinity", "0", divZero}, {"0", "0", divZero},
	})
}

func TestUnaryTable(t *testing.T) {
	unary := func(name string, f func(Var) (Var, error), rows [][2]string) {
		for _, r := range rows {
			got, err := f(mustParse(t, r[0]))
			text := ""
			if err != nil {
				text = "ERR " + errText(err)
			} else {
				text = got.String()
			}
			if text != r[1] {
				t.Errorf("%s(%s) = %s, want %s", name, r[0], text, r[1])
			}
		}
	}
	unary("ceil", Ceil, [][2]string{
		{"1.2", "2"}, {"-1.2", "-1"}, {"1.0", "1"}, {"0.0001", "1"}, {"-0.0001", "0"}, {"NaN", "NaN"}, {"Infinity", "Infinity"}, {"1234.000", "1234"}, // arith.out
		{"-0.05", "0"}, {"0.05", "1"}, {"0", "0"}, {"0.00", "0"}, {"-1234.5678", "-1234"}, {"99999999.9999", "100000000"}, {"-Infinity", "-Infinity"},
		{"10000", "10000"}, {"10000.0001", "10001"}, {"-10000.0001", "-10000"}, {"0.00000000000000000000001", "1"},
	})
	unary("floor", Floor, [][2]string{
		{"1.2", "1"}, {"-1.2", "-2"}, {"1.0", "1"}, {"0.0001", "0"}, {"-0.0001", "-1"}, {"NaN", "NaN"}, {"-Infinity", "-Infinity"}, {"-1234.000", "-1234"}, // arith.out
		{"-0.05", "-1"}, {"0.05", "0"}, {"0", "0"}, {"0.00", "0"}, {"1234.5678", "1234"}, {"-99999999.9999", "-100000000"}, {"Infinity", "Infinity"},
		{"-10000", "-10000"}, {"-10000.0001", "-10001"},
	})
	unary("abs", func(v Var) (Var, error) { return Abs(v), nil }, [][2]string{
		{"-1.50", "1.50"}, {"1.50", "1.50"}, {"0.00", "0.00"}, {"NaN", "NaN"}, {"-Infinity", "Infinity"}, {"-2.5", "2.5"}, {"Infinity", "Infinity"}, // arith.out
	})
	unary("neg", func(v Var) (Var, error) { return Neg(v), nil }, [][2]string{
		{"1.50", "-1.50"}, {"-1.50", "1.50"}, {"0.00", "0.00"}, {"NaN", "NaN"}, {"Infinity", "-Infinity"}, {"-Infinity", "Infinity"}, // arith.out
		{"10000", "-10000"},
	})
	unary("sign", func(v Var) (Var, error) { return Sign(v), nil }, [][2]string{
		{"-2.5", "-1"}, {"2.5", "1"}, {"0.0", "0"}, {"NaN", "NaN"}, {"-Infinity", "-1"}, {"Infinity", "1"}, // arith.out
	})
	unary("trim_scale", TrimScale, [][2]string{
		{"1.2300", "1.23"}, {"100.00", "100"}, {"0.000", "0"}, {"0.0000000001", "0.0000000001"}, {"NaN", "NaN"}, {"-5.500", "-5.5"}, {"10", "10"}, // arith.out
		{"-Infinity", "-Infinity"}, {"1.0000", "1"}, {"0.10000000", "0.1"}, {"12345.67890000", "12345.6789"}, {"0.00010000", "0.0001"}, {"10000.00", "10000"},
	})
}

func TestScaleFuncs(t *testing.T) {
	// arith.out: scale(1.2345), scale(100), scale(0.00), scale(1e-10), NaN, Infinity, scale(-1.50)
	for _, tt := range []struct {
		in         string
		scale, min int32
		ok         bool
	}{
		{"1.2345", 4, 4, true}, {"100", 0, 0, true}, {"0.00", 2, 0, true}, {"1e-10", 10, 10, true},
		{"-1.50", 2, 1, true}, {"1.2300", 4, 2, true}, {"0.000", 3, 0, true}, {"12.3456", 4, 4, true},
		{"100.00", 2, 0, true}, {"0.0001", 4, 4, true}, {"0.00010000", 8, 4, true}, {"10000.5", 1, 1, true},
		{"10000.0100", 4, 2, true}, {"0.00000001", 8, 8, true}, {"123.0000000000001", 13, 13, true},
		{"NaN", 0, 0, false}, {"Infinity", 0, 0, false}, {"-Infinity", 0, 0, false},
	} {
		v := mustParse(t, tt.in)
		if s, ok := Scale(v); s != tt.scale || ok != tt.ok {
			t.Errorf("scale(%s) = %d, %v; want %d, %v", tt.in, s, ok, tt.scale, tt.ok)
		}
		if s, ok := MinScaleOf(v); s != tt.min || ok != tt.ok {
			t.Errorf("min_scale(%s) = %d, %v; want %d, %v", tt.in, s, ok, tt.min, tt.ok)
		}
	}
	// get_min_scale does not rely on a stripped value.
	if got := getMinScale(Var{digits: []int16{1, 2500, 0, 0}, weight: 0, dscale: 8}); got != 2 {
		t.Errorf("min scale of an unstripped value = %d, want 2", got)
	}
	if got := getMinScale(Var{digits: []int16{0, 0}, dscale: 4}); got != 0 {
		t.Errorf("min scale of an all-zero value = %d, want 0", got)
	}
}

func TestFac(t *testing.T) {
	for _, n := range []int64{0, 1, 2, 3, 5, 20, 21, 25, 33, 70, 100, 170, 1000, 5000, 32177} {
		want := new(big.Int).MulRange(1, max(n, 1))
		got, err := Fac(n)
		if err != nil {
			t.Fatalf("%d!: %v", n, err)
		}
		if got.String() != want.String() {
			t.Fatalf("%d! differs from the big.Int product (%d digits)", n, len(got.String()))
		}
	}
	// arith.out
	if got, _ := Fac(25); got.String() != "15511210043330985984000000" {
		t.Errorf("25! = %s", got.String())
	}
	for _, tt := range []struct {
		n    int64
		want string
	}{
		{-1, "22003: factorial of a negative number is undefined"},
		{-9223372036854775808, "22003: factorial of a negative number is undefined"},
		{32178, "22003: value overflows numeric format"},
		{9223372036854775807, "22003: value overflows numeric format"},
	} {
		if _, err := Fac(tt.n); errText(err) != tt.want {
			t.Errorf("Fac(%d) error %q, want %q", tt.n, errText(err), tt.want)
		}
	}
}

func TestGcdLcm(t *testing.T) {
	binaryTable(t, "gcd", Gcd, [][3]string{
		{"12", "18", "6"}, {"-12", "18", "6"}, {"0", "0", "0"}, {"0", "5", "5"}, {"1.5", "0.25", "0.25"}, {"12.0", "18", "6.0"}, // arith.out
		{"NaN", "1", "NaN"}, {"Infinity", "1", "NaN"}, {"1", "-Infinity", "NaN"}, {"NaN", "Infinity", "NaN"},
		{"-12", "-18", "6"}, {"18", "12", "6"}, {"7", "7", "7"}, {"-7", "7.00", "7.00"}, {"5", "0.00", "5.00"}, {"0.00", "-5", "5.00"},
		{"100000000000000000000", "30", "10"}, {"17", "5", "1"}, {"0.1", "0.15", "0.05"}, {"1e20", "1e-20", "0.00000000000000000001"},
	})
	binaryTable(t, "lcm", Lcm, [][3]string{
		{"12", "18", "36"}, {"-12", "18", "36"}, {"0", "5", "0"}, {"1.5", "0.25", "1.50"}, {"12.0", "18", "36.0"}, // arith.out
		{"NaN", "1", "NaN"}, {"Infinity", "1", "NaN"}, {"1", "-Infinity", "NaN"},
		{"0", "0", "0"}, {"5", "0.00", "0.00"}, {"-4", "-6", "12"}, {"7", "7", "7"}, {"3", "4.0", "12.0"}, {"0.1", "0.15", "0.30"},
	})

	rng := rand.New(rand.NewPCG(31, 5))
	for i := 0; i < 1500; i++ {
		a, b := randDec(rng, [...]int{8, 30, 120}[i%3]), randDec(rng, [...]int{8, 30, 120}[i%3])
		if i%5 == 0 { // a common factor, so the gcd is not almost always 1
			f, _ := bigOf(randNonZero(rng, 12))
			ia, sa := bigOf(a)
			ib, sb := bigOf(b)
			f.Abs(f)
			a, b = bigText(ia.Mul(ia, f), sa), bigText(ib.Mul(ib, f), sb)
		}
		ia, sa := bigOf(a)
		ib, sb := bigOf(b)
		s := max(sa, sb)
		ia.Mul(ia, pow10(s-sa))
		ib.Mul(ib, pow10(s-sb))
		g := new(big.Int).GCD(nil, nil, new(big.Int).Abs(ia), new(big.Int).Abs(ib))
		l := new(big.Int)
		if g.Sign() != 0 {
			l.Mul(new(big.Int).Quo(new(big.Int).Abs(ia), g), new(big.Int).Abs(ib))
		}
		got, err := Gcd(mustParse(t, a), mustParse(t, b))
		if err != nil || got.String() != bigText(g, s) {
			t.Fatalf("gcd(%s, %s) = %s, %v; want %s", a, b, got.String(), err, bigText(g, s))
		}
		got, err = Lcm(mustParse(t, a), mustParse(t, b))
		if err != nil || got.String() != bigText(l, s) {
			t.Fatalf("lcm(%s, %s) = %s, %v; want %s", a, b, got.String(), err, bigText(l, s))
		}
	}
}

func TestWidthBucket(t *testing.T) {
	type wb struct {
		operand, b1, b2 string
		count           int32
		want            string // a bucket, or an error as "22xxx: message"
	}
	for _, tt := range []wb{
		// arith.out
		{"5.35", "0.024", "10.06", 5, "3"}, {"-1", "0", "10", 5, "0"}, {"11", "0", "10", 5, "6"}, {"0", "0", "10", 5, "1"},
		{"10", "0", "10", 5, "6"}, {"9.99", "0", "10", 5, "5"},
		{"5", "10", "0", 5, "3"}, {"11", "10", "0", 5, "0"}, {"-1", "10", "0", 5, "6"}, {"10", "10", "0", 5, "1"},
		{"0", "10", "0", 5, "6"}, {"5.5", "10", "0", 100, "46"},
		{"Infinity", "0", "10", 5, "6"}, {"5", "0", "10", 2147483647, "1073741824"},
		{"NaN", "0", "10", 5, "2201G: operand, lower bound, and upper bound cannot be NaN"},
		{"5", "NaN", "10", 5, "2201G: operand, lower bound, and upper bound cannot be NaN"},
		{"5", "0", "NaN", 5, "2201G: operand, lower bound, and upper bound cannot be NaN"},
		{"5", "0", "Infinity", 5, "2201G: lower and upper bounds must be finite"},
		{"5", "-Infinity", "10", 5, "2201G: lower and upper bounds must be finite"},
		{"5", "0", "10", 0, "2201G: count must be greater than zero"},
		{"5", "0", "10", -1, "2201G: count must be greater than zero"},
		{"NaN", "0", "10", 0, "2201G: count must be greater than zero"},
		{"5", "3", "3", 5, "2201G: lower bound cannot equal upper bound"},
		// numeric.c's logic
		{"-Infinity", "0", "10", 5, "0"}, {"Infinity", "10", "0", 5, "0"}, {"-Infinity", "10", "0", 5, "6"},
		{"10", "0", "10", 2147483647, "22003: integer out of range"},
		{"2.5", "0", "10", 10, "3"}, {"0.4999999999999999999", "0", "10", 20, "1"}, {"-0.5", "0", "-10", 4, "1"},
		{"1e10", "0", "1e11", 1000, "101"}, {"3", "1", "2", 7, "8"}, {"1.5", "1", "2", 1, "1"},
	} {
		got, err := WidthBucket(mustParse(t, tt.operand), mustParse(t, tt.b1), mustParse(t, tt.b2), tt.count)
		text := ""
		if err != nil {
			text = errText(err)
		} else {
			text = bigText(big.NewInt(int64(got)), 0)
		}
		if text != tt.want {
			t.Errorf("width_bucket(%s, %s, %s, %d) = %s, want %s", tt.operand, tt.b1, tt.b2, tt.count, text, tt.want)
		}
	}
}

// TestOpsDoNotAlias checks that no operation changes an argument or returns a value that shares a
// digit slice with an argument.
func TestOpsDoNotAlias(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 6))
	unary := map[string]func(Var) (Var, error){
		"abs": func(v Var) (Var, error) { return Abs(v), nil }, "neg": func(v Var) (Var, error) { return Neg(v), nil },
		"sign": func(v Var) (Var, error) { return Sign(v), nil }, "ceil": Ceil, "floor": Floor, "trim_scale": TrimScale,
	}
	binary := map[string]func(a, b Var) (Var, error){
		"mul": Mul, "div": Div, "div_trunc": DivTrunc, "mod": Mod, "gcd": Gcd, "lcm": Lcm,
	}
	shares := func(x, y []int16) bool { return len(x) > 0 && len(y) > 0 && &x[0] == &y[0] }
	snapshot := func(v Var) Var { return v.clone() }
	same := func(x, y Var) bool {
		if x.weight != y.weight || x.dscale != y.dscale || x.sign != y.sign || len(x.digits) != len(y.digits) {
			return false
		}
		for i := range x.digits {
			if x.digits[i] != y.digits[i] {
				return false
			}
		}
		return true
	}
	for i := 0; i < 400; i++ {
		texts := []string{randDec(rng, 40), randNonZero(rng, 40), "NaN", "Infinity", "0.00", "1"}
		a, b := mustParse(t, texts[rng.IntN(len(texts))]), mustParse(t, texts[rng.IntN(len(texts))])
		for name, f := range unary {
			sa := snapshot(a)
			r, err := f(a)
			if err == nil && shares(r.digits, a.digits) || !same(a, sa) {
				t.Fatalf("%s(%s) aliases or changes its argument", name, a.String())
			}
		}
		for name, f := range binary {
			sa, sb := snapshot(a), snapshot(b)
			r, err := f(a, b)
			if err == nil && (shares(r.digits, a.digits) || shares(r.digits, b.digits)) || !same(a, sa) || !same(b, sb) {
				t.Fatalf("%s(%s, %s) aliases or changes an argument", name, a.String(), b.String())
			}
		}
		for _, n := range []int32{-3, 0, 2, 50} {
			sa := snapshot(a)
			for name, f := range map[string]func(Var, int32) (Var, error){"round": Round, "trunc": Trunc} {
				r, err := f(a, n)
				if err == nil && shares(r.digits, a.digits) || !same(a, sa) {
					t.Fatalf("%s(%s, %d) aliases or changes its argument", name, a.String(), n)
				}
			}
		}
	}
}

// TestTruncatedVectors pins cases where PostgreSQL's truncated mul_var (rscale below full) and
// approximate div_var (exact = false) differ by one unit in the last place from the exactly rounded
// result. The results are the output of numeric.c's mul_var and div_var, PostgreSQL 18.7, compiled
// into a C harness and run on these operands (found by random search over stored-form operands
// with long runs of 9999 digits); a Go function that returned the exact result would fail.
func TestTruncatedVectors(t *testing.T) {
	for _, tt := range []struct {
		a, b, want, exact string
		rscale            int
	}{
		{"9999.49990001", "-49994999.000100005000999950005000", "-499924987502", "-499924987503", 0},
		{"-0.99999999999999999999999988405443999999999999", "9999.500099999999", "-9999", "-10000", 0},
		{"-5000.00004999999950000001", "0.24690000000000005730", "-1234.50001234", "-1234.50001235", 8},
		{"-0.0000000049994999", "1.000199994999999949999999000100010001", "0.00000000", "-0.00000001", 8},
		{"-999999999999.9999", "-1353.9999999999999999", "1353999999999999.864", "1353999999999999.865", 3},
		{"199995000.9999999950009999", "-9999.999999999999", "-1999950009999.9997", "-1999950009999.9998", 4},
	} {
		got := mulVar(mustParse(t, tt.a), mustParse(t, tt.b), tt.rscale)
		if got.String() != tt.want {
			t.Errorf("mul_var(%s, %s, %d) = %s, want %s (the exact result is %s)", tt.a, tt.b, tt.rscale, got.String(), tt.want, tt.exact)
		}
	}
	for _, tt := range []struct {
		a, b, want, exact string
		rscale            int
		round             bool
	}{
		{"9999999974309999.4349999999999999999999992161", "-99999999.999999999999999999999999999999992381999999999999", "-99999999.7430999944", "-99999999.7430999943", 10, true},
		{"9999.9999999999999999999999999999", "9999.999999999999999999999999999999999999147099999999", "1.000", "0.999", 3, false},
		{"9999999999999999.9999999999999999", "-9999999999999999.999999999999999999999999999999999999", "-1.00", "-0.99", 2, false},
		{"999971859999.9999999999999999", "99999999.99999999999999999999999999999999999999999999", "9999.7186", "9999.7185", 4, false},
		{"-99999999.999999999999999999999999", "-9999.9999999999999999999999999999999999999185999999999999", "10000", "9999", 0, false},
		{"99999999.9999999999999999999926635791", "-999999999999.9999999999999999999999999999999999991411", "-0.0001", "0.0000", 4, false},
		{"-999999999999.99999999999999999999", "-99999999.99999999999999999999999999999999999999999999", "10000.000", "9999.999", 3, false},
	} {
		got, err := divVar(mustParse(t, tt.a), mustParse(t, tt.b), tt.rscale, tt.round, false)
		if err != nil || got.String() != tt.want {
			t.Errorf("div_var(%s, %s, %d, round=%v, exact=false) = %s, %v; want %s (the exact result is %s)", tt.a, tt.b, tt.rscale, tt.round, got.String(), err, tt.want, tt.exact)
		}
		// the exact computation gives the exactly rounded result
		ex, err := divVar(mustParse(t, tt.a), mustParse(t, tt.b), tt.rscale, tt.round, true)
		if err != nil || ex.String() != tt.exact {
			t.Errorf("div_var(%s, %s, %d, round=%v, exact=true) = %s, %v; want %s", tt.a, tt.b, tt.rscale, tt.round, ex.String(), err, tt.exact)
		}
	}
}
