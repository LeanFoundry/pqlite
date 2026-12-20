package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestUnsupportedNodeNames: an expression that pqlite does not analyze is named in SQL words, not by its Go type; the
// forms at position 0 are those that the parser gives no location.
func TestUnsupportedNodeNames(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql, msg string
		pos      int
	}{
		{"SELECT xmlconcat('<a/>', '<b/>')", "XMLCONCAT", 8},
		{"SELECT xmlelement(name a)", "XMLELEMENT", 8},
		{"SELECT xmlparse(document '<a/>')", "XMLPARSE", 8},
		{"SELECT '<a/>' IS DOCUMENT", "IS DOCUMENT", 8},
		{"SELECT xmlserialize(content 'a' AS text)", "XMLSERIALIZE", 0},
	} {
		_, err := analyzeSQL(t, a, tc.sql)
		want := tc.msg + pgerr.UnsupportedSuffix
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != want || pe.Position != tc.pos {
			t.Errorf("%s: got %#v, want 0A000 %q at %d", tc.sql, err, want, tc.pos)
		}
	}
}

// TestUnsupportedExpandedExpression: (expression).* in a VALUES list or a row constructor is named in SQL words, not by
// its Go type; the position is the dot of ".*".
func TestUnsupportedExpandedExpression(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql string
		pos int
	}{
		{"VALUES ((ROW(1, 2)).*)", 20},
		{"SELECT ROW((ROW(1, 2)).*)", 23},
		{"SELECT 1 FROM (VALUES ((ROW(1, 2)).*)) v", 35},
	} {
		_, err := qrefStatement(a, tc.sql)
		want := "(expression).* in a VALUES list or a row constructor" + pgerr.UnsupportedSuffix
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != want || pe.Position != tc.pos {
			t.Errorf("%s: got %#v, want 0A000 %q at %d", tc.sql, err, want, tc.pos)
		}
	}
}
