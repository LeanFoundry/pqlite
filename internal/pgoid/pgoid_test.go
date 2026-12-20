package pgoid

import "testing"

func TestConstants(t *testing.T) {
	for name, c := range map[string][2]int{
		"F_TEXTCAT":     {F_TEXTCAT, 1258},
		"F_INT4PL":      {F_INT4PL, 177},
		"F_NUMERIC_MUL": {F_NUMERIC_MUL, 1726},
		"INT4OID":       {INT4OID, 23},
		"TEXTOID":       {TEXTOID, 25},
		"INT4ARRAYOID":  {INT4ARRAYOID, 1007},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %d, want %d", name, c[0], c[1])
		}
	}
}
