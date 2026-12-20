package pgjsonpath

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestDepthLimits: where PostgreSQL 18.7 gives up on a deep path. The parser stack limit (YYMAXDEPTH 10000) gives
// "memory exhausted" at the token that needs the state that does not fit, which pg_input_is_valid answers false for;
// the recursion of flattenJsonPathParseItem hits max_stack_depth (default 2MB) for a chain of about 14,525 items on the
// reference build (pg_input_is_valid answers true up to 14,524 accessors and raises 54001 from 14,526; this port stops
// at 14522, the edge of an earlier reading, and the edge moves with the build). A cast that also prints the value
// fails earlier in PostgreSQL, at about 13,075 to 13,100 accessors, in printJsonPathItem when jsonpath_out runs (54001
// with no error position); pqlite does not print apart from input, so it accepts and prints those paths.
func TestDepthLimits(t *testing.T) {
	for _, c := range []struct {
		name, in string
		msg      string // "" if accepted
		soft     bool
		code     string
	}{
		{"parens ok", strings.Repeat("(", 9995) + "1" + strings.Repeat(")", 9995), "", false, ""},
		{"parens", strings.Repeat("(", 9996) + "1" + strings.Repeat(")", 9996), `memory exhausted at or near ")" of jsonpath input`, true, pgerr.SyntaxError},
		{"minus ok", strings.Repeat("-", 9996) + "1", "", false, ""},
		{"minus", strings.Repeat("-", 9997) + "1", `memory exhausted at or near "1" of jsonpath input`, true, pgerr.SyntaxError},
		{"chain ok", "$" + strings.Repeat(".a", 14521), "", false, ""},
		{"chain", "$" + strings.Repeat(".a", 14522), "stack depth limit exceeded", false, pgerr.StatementTooComplex},
	} {
		p, err := Parse(c.in)
		if c.msg == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			} else if p.String() == "" {
				t.Errorf("%s: no output", c.name)
			}
			continue
		}
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Message != c.msg || pe.Soft() != c.soft || pe.Code != c.code {
			t.Errorf("%s: %v, want %s (soft %v)", c.name, err, c.msg, c.soft)
		}
		if c.code == pgerr.StatementTooComplex && pe.Hint != pgerr.StackDepthHint {
			t.Errorf("%s: hint %q", c.name, pe.Hint)
		}
	}
}
