package pgnum

import (
	"strings"
	"testing"
)

var compareTexts = []string{"NaN", "Infinity", "-Infinity", "0", "0.00", "-0", "1", "1.0", "1.0001", "1.00000001", "10000", "9999.9999", "0.0001",
	"0.00009999", "1e-16383", strings.Repeat("9", 400), "-1", "-1.000", "-1.0001", "-9999", " 7 ", "+7"}

// TestCompareText: CompareText is Cmp of the parsed numerals, so the numerals of one value, whatever their scale, are
// equal; a text that is no number is after every number and ordered as bytes among those.
func TestCompareText(t *testing.T) {
	for _, a := range compareTexts {
		for _, b := range compareTexts {
			va, _ := Parse(a)
			vb, _ := Parse(b)
			if got, want := CompareText(a, b), Cmp(va, vb); got != want {
				t.Errorf("CompareText(%q, %q) = %d, want %d", a, b, got, want)
			}
		}
	}
	for _, p := range [][2]string{{"1", "1.00"}, {"0", "-0.0"}, {"-1", "-1.000"}, {"NaN", "nan"}, {"Infinity", "inf"}} {
		if CompareText(p[0], p[1]) != 0 {
			t.Errorf("CompareText(%q, %q) != 0", p[0], p[1])
		}
	}
	for _, c := range []struct {
		a, b string
		want int
	}{{"x", "1", 1}, {"1", "x", -1}, {"NaN", "x", -1}, {"a", "b", -1}, {"b", "a", 1}, {"a", "a", 0}} {
		if got := CompareText(c.a, c.b); got != c.want {
			t.Errorf("CompareText(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// BenchmarkCompareText is the cost of one call of the PGNUM collation (KU4); BenchmarkKeyText is that of one pgi(-20, x)
// without the SQLite function call around it.
func BenchmarkCompareText(b *testing.B) {
	for _, c := range [][2]string{{"1.0", "1.00"}, {"12345.678", "12345.679"}, {"123456789012345678901234567890.123456", "123456789012345678901234567890.123457"}} {
		b.Run(c[0], func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				CompareText(c[0], c[1])
			}
		})
	}
}

func BenchmarkKeyText(b *testing.B) {
	for _, s := range []string{"1.0", "12345.678", "123456789012345678901234567890.123456"} {
		b.Run(s, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				v, _ := Parse(s)
				v.Key()
			}
		})
	}
}
