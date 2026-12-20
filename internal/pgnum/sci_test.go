package pgnum

import "testing"

// TestOutSci: numeric_out_sci. The rows are the cells of the n column of the EEEE statements of
// tests/golden/types/formatting/num_tochar.out (recorded from PostgreSQL 18.7) and the one-row statements with
// 1e100, 1e-100, 9.99e99 and 0.0004859, without the blank that to_char puts before a positive number.
func TestOutSci(t *testing.T) {
	for _, c := range []struct {
		in    string
		scale int
		want  string
	}{
		{"0", 2, "0.00e+00"},
		{"1", 2, "1.00e+00"},
		{"-1", 2, "-1.00e+00"},
		{"0.5", 2, "5.00e-01"},
		{"-0.5", 2, "-5.00e-01"},
		{"12.345", 2, "1.23e+01"},
		{"-34338492.215397047", 2, "-3.43e+07"},
		{"4.31", 2, "4.31e+00"},
		{"0.00001", 2, "1.00e-05"},
		{"1234567890.0987654321", 2, "1.23e+09"},
		{"-99.995", 2, "-10.00e+01"},
		{"3999", 2, "4.00e+03"},
		{"99.995", 2, "10.00e+01"},
		{"0", 12, "0.000000000000e+00"},
		{"4.31", 12, "4.310000000000e+00"},
		{"0.00001", 12, "1.000000000000e-05"},
		{"1234567890.0987654321", 12, "1.234567890099e+09"},
		{"-34338492.215397047", 12, "-3.433849221540e+07"},
		{"1e100", 1, "1.0e+100"},
		{"1e-100", 1, "1.0e-100"},
		{"9.99e99", 0, "10e+99"},
		{"0.0004859", 2, "4.86e-04"},
		{"NaN", 2, "NaN"},
		{"Infinity", 2, "Infinity"},
		{"-Infinity", 2, "-Infinity"},
	} {
		got, err := OutSci(mustParse(t, c.in), c.scale)
		if err != nil {
			t.Errorf("OutSci(%s, %d): %v", c.in, c.scale, err)
		} else if got != c.want {
			t.Errorf("OutSci(%s, %d) = %q, want %q", c.in, c.scale, got, c.want)
		}
	}
}
