package pgnum

import "testing"

// StoredSize is VARSIZE of the numeric that make_result builds, which jsonb copies into its binary form: the
// sizes are pg_column_size of numeric constants of PostgreSQL 18.7, with weights and display scales on both sides of
// the limits of the short header (weight 63, display scale 63).
func TestStoredSize(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"0", 6},
		{"1", 8},
		{"-1", 8},
		{"1.5", 10},
		{"0.0", 6},
		{"12345", 10},
		{"123456789", 12},
		{"0.0001", 8},
		{"0.00001", 8},
		{"100000000", 8},
		{"1e252", 8},
		{"1e255", 8},
		{"1e256", 10},
		{"1e-256", 10},
		{"1e300", 10},
		{"NaN", 6},
		{"Infinity", 6},
		{"-Infinity", 6},
		{"0.000000000000000000000000000000000000000000000000000000000000000", 6},
		{"0.0000000000000000000000000000000000000000000000000000000000000000", 8},
		{"0.00000000000000000000000000000000000000000000000000000000000000001", 10},
		{"123456789012345678901234567890.123456789", 28},
		{"1e-252", 10},
		{"1e-255", 10},
		{"12345678.0000000000000000000000000000000000000000000000000000000000000000", 12},
	} {
		v, err := Parse(c.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", c.in, err)
			continue
		}
		if got := v.StoredSize(); got != c.want {
			t.Errorf("StoredSize(%s) = %d, want %d", c.in, got, c.want)
		}
	}
}
