package session

import (
	"strings"
	"testing"
)

// TestLimitFromItem: the LIMIT of a query in FROM takes its rows before the outer ORDER BY sorts them. SQLite
// merged such a query into an outer query that only sorts and so took the rows after the sort (PostgreSQL 18.7 gives
// 1,3 for the first query).
func TestLimitFromItem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE limf_t (x int)")
	mustRun(t, s, "INSERT INTO limf_t VALUES (3), (1), (2)")
	for _, c := range [][2]string{
		{"SELECT y FROM (SELECT x AS y FROM (VALUES (3),(1),(2)) v(x) LIMIT 2) s ORDER BY y", "1,3"},
		{"SELECT y FROM (SELECT x AS y FROM limf_t LIMIT 2) s ORDER BY y", "1,3"},
		{"SELECT y FROM (SELECT unnest(ARRAY[3,1,2]) AS y LIMIT 2) s ORDER BY y", "1,3"},
		{"SELECT y FROM (SELECT y FROM unnest(ARRAY[3,1,2]) AS y LIMIT 2) s ORDER BY y DESC", "3,1"},
		{"SELECT y FROM (SELECT x AS y FROM (VALUES (3),(1),(2)) v(x) LIMIT 2 OFFSET 0) s ORDER BY y", "1,3"},
		{"SELECT y FROM (SELECT x AS y FROM (VALUES (3),(1),(2)) v(x) LIMIT 1 + 1) s ORDER BY y", "1,3"},
		{"SELECT y FROM (SELECT x AS y FROM (VALUES (3),(1),(2)) v(x) LIMIT 2 OFFSET 1) s ORDER BY y", "1,2"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
}
