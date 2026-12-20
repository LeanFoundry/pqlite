package pgtypes

import (
	"strconv"
	"testing"
)

// BenchmarkFloat8Out is float8 output with extra_float_digits 1 (shortest digits).
func BenchmarkFloat8Out(b *testing.B) {
	ty := typeOf(b, "float8")
	env := &Env{ExtraFloatDigits: 1}
	for _, f := range []float64{100, 1.5, 1e20} {
		b.Run(strconv.FormatFloat(f, 'g', -1, 64), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := ty.Out(f, env); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
