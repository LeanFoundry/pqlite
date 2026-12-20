package parser

import (
	"strings"
	"testing"
)

// pqlite: the errors that FETCH FIRST ... WITH TIES gives point at WITH, as the server's do
// (gram.y: SelectLimit.optionLoc).
func TestWithTiesErrorPosition(t *testing.T) {
	for _, tc := range []struct{ sql, msg string }{
		{"SELECT 1 FETCH FIRST 1 ROWS WITH TIES", "WITH TIES cannot be specified without ORDER BY clause"},
		{"SELECT 1 FETCH FIRST ROW WITH TIES", "WITH TIES cannot be specified without ORDER BY clause"},
		{"SELECT 1 OFFSET 1 FETCH NEXT 2 ROWS WITH TIES", "WITH TIES cannot be specified without ORDER BY clause"},
		{"SELECT 1 FROM pg_am ORDER BY 1 FETCH FIRST 1 ROWS WITH TIES FOR UPDATE SKIP LOCKED", "SKIP LOCKED and WITH TIES options cannot be used together"},
	} {
		pe := pg18Err(t, tc.sql)
		if want := strings.Index(tc.sql, "WITH TIES"); pe.Message != tc.msg || pe.Position != want {
			t.Errorf("%s: got %q at %d, want %q at %d", tc.sql, pe.Message, pe.Position, tc.msg, want)
		}
	}
}
