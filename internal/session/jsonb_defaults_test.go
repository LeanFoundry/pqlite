package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestJsonbUnsupportedDefaults: jsonb_set_lax is refused with 0A000, as the docs say, also in the forms that leave an
// argument with a DEFAULT out. The error names the function.
func TestJsonbUnsupportedDefaults(t *testing.T) {
	s := open(t, nil)
	const lax = "function jsonb_set_lax is not supported in pqlite yet"
	for _, c := range []struct{ sql, msg string }{
		{`SELECT jsonb_set_lax('{}', '{a}', '1')`, lax},
		{`SELECT jsonb_set_lax('{}', '{a}', '1', true)`, lax},
		{`SELECT jsonb_set_lax('{}', '{a}', '1', true, 'delete_key')`, lax},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error", c.sql)
			continue
		}
		if pe := errOf(t, err); pe.Code != pgerr.FeatureNotSupported || pe.Message != c.msg {
			t.Errorf("%s: %s %q, want %s %q", c.sql, pe.Code, pe.Message, pgerr.FeatureNotSupported, c.msg)
		}
	}
}
