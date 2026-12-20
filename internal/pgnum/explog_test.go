package pgnum

// Tests of sqrt.go, explog.go and power.go. The recorded corpus (TestCorpus) covers the
// computations; these tables cover the special values and error messages (numeric.c 3801-4245)
// and the helper behaviour that the corpus reaches only by chance. Rows marked "corpus" are rows
// of testdata/corpus (PostgreSQL 18.7); the Log rows are not in the corpus and were computed by
// the Go port, which a C harness built from numeric.c's log_var matched on 45,000 random inputs.

import (
	"strings"
	"testing"
)

func unaryTable(t *testing.T, name string, f func(Var) (Var, error), rows [][2]string) {
	t.Helper()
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

func TestSqrtTable(t *testing.T) {
	const neg = "ERR 2201F: cannot take square root of a negative number"
	unaryTable(t, "sqrt", Sqrt, [][2]string{
		{"NaN", "NaN"}, {"Infinity", "Infinity"}, {"-Infinity", neg}, {"-1", neg}, {"-0.0001", neg},
		{"0", "0.000000000000000"}, {"0.00", "0.000000000000000"}, {"1", "1.000000000000000"},
		{"2", "1.414213562373095"}, {"100", "10.000000000000000"}, {"0.5", "0.70710678118654752"},
		{"-96962514.7", neg},                                      // corpus
		{"0.000000077", "0.0002774887385102322"},                  // corpus
		{"4857648553.46855690", "69696.83316671251"},              // corpus
		{"9999.99999999999999999999", "100.00000000000000000000"}, // corpus
		{"1000000000001", "1000000.000000500"},                    // corpus
	})
}

func TestExpTable(t *testing.T) {
	const overflow = "ERR 22003: value overflows numeric format"
	zeros1000 := "0." + strings.Repeat("0", 1000) // rscale is capped at NUMERIC_MAX_DISPLAY_SCALE
	unaryTable(t, "exp", Exp, [][2]string{
		{"NaN", "NaN"}, {"Infinity", "Infinity"}, {"-Infinity", "0"},
		{"0", "1.0000000000000000"}, {"0.00", "1.0000000000000000"}, {"1", "2.7182818284590452"},
		{"-1", "0.3678794411714423"}, {"1e-20", "1.00000000000000000001"},
		{"6000", overflow}, {"6000.5", overflow}, {"-6000", zeros1000}, {"-7000.123", zeros1000},
		{"-27.3200404265193358343931200", "0.000000000001364762866554462"}, // corpus
		{"5.85480712527", "348.90759810499201"},                            // corpus
		{"41.5582735", "1118224127098976196.9249941"},                      // corpus
	})
}

func TestLnTable(t *testing.T) {
	const zero = "ERR 2201E: cannot take logarithm of zero"
	const neg = "ERR 2201E: cannot take logarithm of a negative number"
	unaryTable(t, "ln", Ln, [][2]string{
		{"NaN", "NaN"}, {"Infinity", "Infinity"}, {"-Infinity", neg}, {"0", zero}, {"0.00", zero}, {"-1", neg},
		{"1", "0.0000000000000000"}, {"2", "0.6931471805599453"}, {"0.5", "-0.6931471805599453"},
		{"1e-20", "-46.05170185988091368036"},
		{"1.000000000000000000000000001", "0.0000000000000000000000000010000000000000000"}, // corpus
		{"0.000000408163181779839013", "-14.711598787160325077677161"},                     // corpus
		{"80415200000000", "32.018224328971244"},                                           // corpus
	})
}

func TestLog10Table(t *testing.T) {
	const zero = "ERR 2201E: cannot take logarithm of zero"
	const neg = "ERR 2201E: cannot take logarithm of a negative number"
	unaryTable(t, "log10", Log10, [][2]string{
		{"NaN", "NaN"}, {"Infinity", "Infinity"}, {"-Infinity", neg}, {"0", zero}, {"-1", neg},
		{"1", "0.0000000000000000"}, {"2", "0.3010299956639812"}, {"100", "2.0000000000000000"},
		{"1000", "3.0000000000000000"}, {"0.5", "-0.3010299956639812"}, {"1e-20", "-20.00000000000000000000"},
	})
}

func TestLogTable(t *testing.T) {
	const zero = "ERR 2201E: cannot take logarithm of zero"
	const neg = "ERR 2201E: cannot take logarithm of a negative number"
	binaryTable(t, "log", Log, [][3]string{
		{"10", "100", "2.0000000000000000"}, {"2", "8", "3.0000000000000000"}, {"0.5", "0.25", "2.0000000000000000"},
		{"NaN", "1", "NaN"}, {"1", "NaN", "NaN"}, {"NaN", "-1", "NaN"}, {"NaN", "0", "NaN"},
		{"Infinity", "Infinity", "NaN"}, {"Infinity", "10", "0"}, {"10", "Infinity", "Infinity"},
		{"-Infinity", "10", neg}, {"10", "-Infinity", neg}, {"-Infinity", "Infinity", neg}, {"-1", "Infinity", neg},
		{"0", "10", zero}, {"10", "0", zero}, {"0", "Infinity", zero}, {"Infinity", "0.00", zero},
		{"10", "-1", neg}, {"-10", "10", neg}, {"-1", "0", neg},
		{"1", "10", "ERR 22012: division by zero"}, // ln(1) = 0 as the divisor
	})
}

func TestPowerTable(t *testing.T) {
	const zeroNeg = "ERR 2201F: zero raised to a negative power is undefined"
	const complex = "ERR 2201F: a negative number raised to a non-integer power yields a complex result"
	const overflow = "ERR 22003: value overflows numeric format"
	binaryTable(t, "power", Power, [][3]string{
		// finite
		{"0", "0", "1.0000000000000000"}, {"0", "0.5", "0.0000000000000000"}, {"0", "-1", zeroNeg}, {"0.00", "-0.5", zeroNeg},
		{"2", "-1", "0.5000000000000000"}, {"2", "3", "8.0000000000000000"}, {"-2", "3", "-8.0000000000000000"},
		{"-2", "2", "4.0000000000000000"}, {"-2", "0.5", complex}, {"-2", "1e-5", complex},
		{"2", "0.5", "1.4142135623730950"}, {"1e10", "1e5", overflow},
		{"0.0001", "-2147483648", overflow},
		// glibc's log differs from Go's math.Log by an ulp for these bases, which moves the
		// estimate of the result weight and so the result scale (PostgreSQL 18.7, glibc 2.36)
		{"1.000000004126", "558066869", "9.9999880375043925"},
		{"1.000000004628", "497533283", "9.9999893540234156"},
		{"1.000000005130", "448846811", "9.9999904153028535"},
		{"0.9767", "10", "0.7899723253896182"},                                                // corpus
		{"-86058.89", "-16.814992", complex},                                                  // corpus
		{"0.00", "-3", zeroNeg},                                                               // corpus
		{"2.8995268", "-57", "0.000000000000000000000000004439701252728346"},                  // corpus
		{"0.000000005", "-6", "64000000000000000000000000000000000000000000000000.000000000"}, // corpus
		// NaN: NaN ^ 0 = 1 and 1 ^ NaN = 1, everything else with NaN is NaN
		{"NaN", "0", "1"}, {"NaN", "0.00", "1"}, {"NaN", "1", "NaN"}, {"NaN", "Infinity", "NaN"}, {"NaN", "NaN", "NaN"},
		{"1", "NaN", "1"}, {"1.0", "NaN", "1"}, {"2", "NaN", "NaN"}, {"Infinity", "NaN", "NaN"}, {"0", "NaN", "NaN"},
		// infinities
		{"Infinity", "0", "1"}, {"Infinity", "-1", "0"}, {"Infinity", "2", "Infinity"}, {"Infinity", "Infinity", "Infinity"},
		{"Infinity", "-Infinity", "0"}, {"-Infinity", "3", "-Infinity"}, {"-Infinity", "2", "Infinity"},
		{"-Infinity", "-3", "0"}, {"-Infinity", "-2", "0"}, {"-Infinity", "0.5", complex}, {"-Infinity", "0", "1"},
		{"-Infinity", "Infinity", "Infinity"}, {"-Infinity", "-Infinity", "0"},
		{"2", "Infinity", "Infinity"}, {"0.5", "Infinity", "0"}, {"0.5", "-Infinity", "Infinity"}, {"2", "-Infinity", "0"},
		{"-2", "Infinity", "Infinity"}, {"-1", "Infinity", "1"}, {"-1", "-Infinity", "1"}, {"1", "Infinity", "1"},
		{"1", "-Infinity", "1"}, {"0", "Infinity", "0"}, {"0", "-Infinity", zeroNeg},
	})

	// 10^3000 is 1 followed by 3000 zeros with scale 0
	r, err := Power(mustParse(t, "10"), mustParse(t, "3000"))
	if err != nil {
		t.Fatal(err)
	}
	if r.String() != "1"+strings.Repeat("0", 3000) {
		t.Errorf("10^3000 = %.20s... (%d chars)", r.String(), len(r.String()))
	}
}

func TestEstimateLnDweight(t *testing.T) {
	for _, r := range []struct {
		in   string
		want int
	}{
		{"1", 0}, {"-1", 0}, {"0", 0}, {"2", 0}, {"10", 0}, {"100", 0}, {"1e100", 2}, {"1e-100", 2},
		{"1.1", -1}, {"1.01", -2}, {"1.0001", -4}, {"1.00000001", -8}, {"0.9", -1}, {"0.99999999", -8},
		{"1.1000001", -1}, {"0.89999", 0},
	} {
		if got := estimateLnDweight(mustParse(t, r.in)); got != r.want {
			t.Errorf("estimateLnDweight(%s) = %d, want %d", r.in, got, r.want)
		}
	}
}

// TestKernelsDoNotAlias: the functions never change an argument or the shared constants, and a
// result never shares digits with an argument.
func TestKernelsDoNotAlias(t *testing.T) {
	consts := []*Var{&constOne, &constMinusOne, &constTwo, &constZeroPtNin, &constOnePtOne}
	var saved []Var
	for _, c := range consts {
		saved = append(saved, c.clone())
	}
	shares := func(x, y []int16) bool { return len(x) > 0 && len(y) > 0 && &x[0] == &y[0] }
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
	texts := []string{"0", "1", "1.00", "2", "0.5", "0.0001", "1.0001", "100", "123.456", "12345678.12345678",
		"-3", "-0.5", "NaN", "Infinity", "-Infinity", "10", "2.5"}
	unary := map[string]func(Var) (Var, error){"sqrt": Sqrt, "exp": Exp, "ln": Ln, "log10": Log10}
	binary := map[string]func(a, b Var) (Var, error){"log": Log, "power": Power}
	for _, ta := range texts {
		a := mustParse(t, ta)
		sa := a.clone()
		for name, f := range unary {
			r, err := f(a)
			if err == nil && shares(r.digits, a.digits) || !same(a, sa) {
				t.Errorf("%s(%s) aliases or changes its argument", name, ta)
			}
		}
		for _, tb := range texts {
			b := mustParse(t, tb)
			sb := b.clone()
			for name, f := range binary {
				r, err := f(a, b)
				if err == nil && (shares(r.digits, a.digits) || shares(r.digits, b.digits)) || !same(a, sa) || !same(b, sb) {
					t.Errorf("%s(%s, %s) aliases or changes an argument", name, ta, tb)
				}
				for _, c := range consts {
					if err == nil && shares(r.digits, c.digits) {
						t.Errorf("%s(%s, %s) shares the digits of a constant", name, ta, tb)
					}
				}
			}
		}
	}
	for i, c := range consts {
		if !same(*c, saved[i]) {
			t.Errorf("constant %d changed", i)
		}
	}
}
