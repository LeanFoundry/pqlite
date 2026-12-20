package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

// TestJsonExprNumbersPinned: helper -69 reads the operations, behaviors and wrapper modes of JsonExpr by number.
func TestJsonExprNumbersPinned(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want int
	}{
		{"JsonOpExists", pgfunc.JsonOpExists, int(JsonOpExists)},
		{"JsonOpQuery", pgfunc.JsonOpQuery, int(JsonOpQuery)},
		{"JsonOpValue", pgfunc.JsonOpValue, int(JsonOpValue)},
		{"JsonBehNull", pgfunc.JsonBehNull, int(JsonBehNull)},
		{"JsonBehError", pgfunc.JsonBehError, int(JsonBehError)},
		{"JsonBehEmpty", pgfunc.JsonBehEmpty, int(JsonBehEmpty)},
		{"JsonBehTrue", pgfunc.JsonBehTrue, int(JsonBehTrue)},
		{"JsonBehFalse", pgfunc.JsonBehFalse, int(JsonBehFalse)},
		{"JsonBehUnknown", pgfunc.JsonBehUnknown, int(JsonBehUnknown)},
		{"JsonBehEmptyArray", pgfunc.JsonBehEmptyArray, int(JsonBehEmptyArray)},
		{"JsonBehEmptyObject", pgfunc.JsonBehEmptyObject, int(JsonBehEmptyObject)},
		{"JsonBehDefault", pgfunc.JsonBehDefault, int(JsonBehDefault)},
		{"JsonWrapUnspec", pgfunc.JsonWrapUnspec, int(JsonWrapUnspec)},
		{"JsonWrapNone", pgfunc.JsonWrapNone, int(JsonWrapNone)},
		{"JsonWrapConditional", pgfunc.JsonWrapConditional, int(JsonWrapConditional)},
		{"JsonWrapUnconditional", pgfunc.JsonWrapUnconditional, int(JsonWrapUnconditional)},
	} {
		if c.got != c.want {
			t.Errorf("%s: pgfunc has %d, analyze %d", c.name, c.got, c.want)
		}
	}
}
