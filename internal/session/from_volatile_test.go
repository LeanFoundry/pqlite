package session

import (
	"strings"
	"testing"
)

// TestFromFunctionVolatileOnce: a function in FROM that is volatile, or has a volatile argument, and uses no column of
// the query runs once for the statement as in PostgreSQL (FunctionScan), not once for each row of the other items; a
// LATERAL one that uses a column runs for each row.
func TestFromFunctionVolatileOnce(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE fvs")
	mustRun(t, s, "CREATE SEQUENCE fvl")
	for _, c := range [][2]string{
		{"SELECT count(DISTINCT r) FROM generate_series(1, 10) g, random() r", "1"},
		{"SELECT count(DISTINCT r) FROM generate_series(1, 10) g, unnest(ARRAY[random()]) r", "1"},
		{"SELECT g, n FROM generate_series(1, 3) g, nextval('fvs') n ORDER BY g", "1|1,2|1,3|1"},
		{"SELECT g, n FROM generate_series(1, 5) g, LATERAL nextval('fvl') n ORDER BY g", "1|1,2|1,3|1,4|1,5|1"},
		{"SELECT count(DISTINCT t) FROM generate_series(1, 3) g, clock_timestamp() t", "1"},
		{"SELECT count(DISTINCT h) FROM generate_series(1, 20) g, generate_series(1, 2) h", "2"},
		// A column of the query makes it per row.
		{"SELECT count(DISTINCT r) FROM generate_series(1, 10) g, LATERAL (SELECT random() + g) AS q(r)", "10"},
		{"SELECT count(DISTINCT r) FROM generate_series(1, 10) g, LATERAL unnest(ARRAY[random() + g]) r", "10"},
		// A call that is not volatile still streams: LIMIT stops it.
		{"SELECT * FROM generate_series(1, 1000000000) LIMIT 2", "1,2"},
	} {
		got := strings.Join(rowsOf(t, s, c[0]), ",")
		if got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	// One k for all rows: the number of rows is a multiple of 200.
	for i := 0; i < 5; i++ {
		got := rowsOf(t, s, "SELECT count(*) FROM generate_series(1, 200) g, generate_series(1, (random() * 3)::int + 1) h")
		if len(got) != 1 || got[0] != "200" && got[0] != "400" && got[0] != "600" && got[0] != "800" {
			t.Errorf("count(*) = %v, want a multiple of 200", got)
		}
	}
}
