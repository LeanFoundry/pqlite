package session

import (
	"strings"
	"testing"
)

// TestStringToTable: string_to_table in FROM and in the select list gives the elements of string_to_array
// (golden select/srf_string_to_table).
func TestStringToTable(t *testing.T) {
	s := open(t, nil)
	for _, c := range [][2]string{
		{"SELECT * FROM string_to_table('a,b,c', ',')", "a,b,c"},
		{"SELECT * FROM string_to_table('a,b', NULL)", "a,,,b"},
		{"SELECT * FROM string_to_table('a,,c', ',', '')", "a,<null>,c"},
		{"SELECT * FROM string_to_table('', ',')", ""},
		{"SELECT * FROM string_to_table(NULL, ',')", ""},
		{"SELECT * FROM string_to_table('a,b', '')", "a,b"},
		{"SELECT s, n, pg_typeof(s) FROM string_to_table('x;y', ';') WITH ORDINALITY AS t(s, n)", "x|1|text,y|2|text"},
		{"SELECT string_to_table('a,b', ','), generate_series(1, 3)", "a|1,b|2,<null>|3"},
		{"SELECT v, t FROM (VALUES ('a b'), ('c')) x(v), string_to_table(v, ' ') t ORDER BY 1, 2", "a b|a,a b|b,c|c"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
}
