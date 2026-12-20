package pgjsonpath

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestIsMutable: the paths that PostgreSQL 18.7 refuses in an index expression ("functions in index expression must be
// marked IMMUTABLE") and those it takes, found with CREATE INDEX over JSON_VALUE(js, path PASSING ...). x is of the type
// the case names, and the date type when it names none.
func TestIsMutable(t *testing.T) {
	const (
		date   = pgoid.DATEOID
		tstz   = pgoid.TIMESTAMPTZOID
		integr = pgoid.INT4OID
	)
	for _, tc := range []struct {
		path    string
		xtype   uint32
		mutable bool
	}{
		{"$.a", 0, false},
		{"$.a.datetime()", 0, false},
		{`$.a.datetime("YYYY-MM-DD")`, 0, false},
		{`$.a.datetime("YYYY-MM-DD TZH")`, 0, false},
		{"$.a.date()", 0, true},
		{"$.a.time()", 0, true},
		{"$.a.timestamp_tz()", 0, true},
		{"$ ? (@.datetime() < $x)", date, true},
		{`$ ? (@.datetime("YYYY") < $x)`, date, false},
		{`$ ? (@.datetime("YYYY TZH") < $x)`, date, true},
		{`$ ? (@.datetime("YYYY TZH") < $x)`, tstz, false},
		{`$ ? (@.datetime("YYYY") < $x)`, tstz, true},
		{`$ ? (@.a.datetime("YYYY") < $x)`, integr, false},
		{"$ ? (@.a < $x)", date, false},
		{`$.a.datetime("YYYY") ? (@ == $x)`, date, false},
		{`$.a.datetime("YYYY") ? (@ == $x)`, tstz, true},
		{`$.a.datetime("YYYY")[*] ? (@ == $x)`, tstz, true},
		{`strict $.a.datetime("YYYY")[*] ? (@ == $x)`, tstz, false},
		{`strict $.a.datetime("YYYY")[0] ? (@ == $x)`, tstz, false},
		{`strict $.a.datetime("YYYY").**{1 to 2} ? (@ == $x)`, tstz, false},
		{`strict $.a.datetime("YYYY").**{0 to 2} ? (@ == $x)`, tstz, true},
		{"$ ? (@.datetime() < $x && @.b == 1)", date, true},
		{`$ ? (@.b like_regex "x" && @.c.datetime() == @.d.datetime("YYYY"))`, 0, true},
		{"$ ? (exists(@.c.datetime() ? (@ == $x)))", date, true},
		{"$.a + $.b.date()", 0, true},
		{"$ ? (@.a.timestamp() == @.b.date())", 0, true},
		{"$ ? (@.a.datetime() == @.b.datetime())", 0, true},
		{`$ ? (@.a.datetime("YYYY") == @.b.datetime("YYYY"))`, 0, false},
		{`$ ? (@.a.datetime("YYYY TZH") == @.b.datetime("YYYY"))`, 0, true},
		{`$ ? (@.a.datetime("YYYY TZH") == @.b.datetime("YYYY TZ"))`, 0, false},
		{`$.a ? (@.datetime("YYYY-MM-DD") < "2020-01-01".datetime("YYYY-MM-DD TZH"))`, 0, true},
		{`$.a ? (@.datetime("YYYY-MM-DD") < "2020-01-01".datetime("YYYY-MM-DD"))`, 0, false},
		{`$.a.datetime("YYYY-MM-DDX")`, 0, false},
		{"$ ? (@.a.datetime() == 5)", 0, false},
		{`$ ? (@.a.datetime() == "x")`, 0, false},
	} {
		p, err := Parse(tc.path)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		xt := tc.xtype
		if xt == 0 {
			xt = date
		}
		if got := IsMutable(p, []string{"x"}, []uint32{xt}); got != tc.mutable {
			t.Errorf("%s (x %d): IsMutable %t, want %t", tc.path, xt, got, tc.mutable)
		}
	}
}
