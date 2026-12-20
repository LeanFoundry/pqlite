package parser

import "testing"

// TestSubscriptNeedsIndirectionBase pins that gram.y takes subscripts only after a column reference, a
// parenthesized expression, a parameter or a subquery in parentheses: after the other c_exprs they are a
// syntax error, as in PostgreSQL.
func TestSubscriptNeedsIndirectionBase(t *testing.T) {
	for _, sql := range []string{
		"SELECT ARRAY[[1,2],[3,4]][2][1]",
		"SELECT ARRAY[1][1]",
		"SELECT f(x)[1]",
		"SELECT 1[1]",
		"SELECT 'a'[1]",
	} {
		if _, err := Parse(sql); err == nil {
			t.Errorf("Parse(%q): no error, want a syntax error", sql)
		}
	}
	for _, sql := range []string{
		"SELECT a[1][2]", "SELECT (a)[1][2]", "SELECT $1[1]", "SELECT (SELECT ARRAY[1])[1]",
		"SELECT (f(x))[1]", "SELECT (ARRAY[1])[1]", "SELECT x::int[]", "SELECT x::int[1]", "SELECT ARRAY[1]::int[]",
	} {
		if _, err := Parse(sql); err != nil {
			t.Errorf("Parse(%q): %v", sql, err)
		}
	}
}
