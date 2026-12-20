package analyze

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestRegclassInOut: a string constant cast to regclass is looked up as regclassin (regproc.c:882)
// does, in the search path or in the named schema, and the number goes into the Const. A name that
// is not found is 42P01 at the constant, as the position callback of stringTypeDatum gives it.
// Rows: the pg_class and pg_proc OIDs are fixed by the bootstrap catalog.
func TestRegclassInOut(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	for _, c := range []struct{ sql, want string }{
		{"SELECT 'pg_class'::regclass::oid", "1259"},
		{"SELECT 'pg_catalog.pg_class'::regclass::oid", "1259"},
		{`SELECT '"pg_class"'::regclass::oid`, "1259"},
		{"SELECT '  PG_CLASS '::regclass::oid", "1259"},
		{`SELECT 'pg_catalog . "pg_class"'::regclass::oid`, "1259"},
		{"SELECT 'postgres.pg_catalog.pg_class'::regclass::oid", "1259"},
		{"SELECT '1259'::regclass::oid", "1259"},
		{"SELECT '-'::regclass::oid", "0"},
		{"SELECT 'pg_proc'::regclass::oid", "1255"},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		f, err := a.Fold(t.Context(), e)
		if err != nil {
			t.Errorf("%s: fold: %v", c.sql, err)
			continue
		}
		if _, ok := f.(*Const); !ok || constText(t, a, f) != c.want {
			t.Errorf("%s: got %s, want %s", c.sql, dumpString(f, true), c.want)
		}
	}
	e, err := analyzeSQL(t, a, "SELECT 'pg_class'::regclass")
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := e.(*Const); !ok || c.Type != pgoid.REGCLASSOID || c.Val != int64(1259) {
		t.Errorf("'pg_class'::regclass is %s, want a regclass Const 1259", dumpString(e, true))
	}
	for _, c := range []struct {
		sql, code, msg string
		pos            int
	}{
		{"SELECT 'nosuch'::regclass", pgerr.UndefinedTable, `relation "nosuch" does not exist`, 8},
		{"SELECT 'nosuch_s.x'::regclass", pgerr.UndefinedTable, `relation "nosuch_s.x" does not exist`, 8},
		{`SELECT 'NoSuch."X"'::regclass`, pgerr.UndefinedTable, `relation "nosuch.X" does not exist`, 8},
		{"SELECT ''::regclass", pgerr.InvalidName, "invalid name syntax", 8},
		{"SELECT 'a..b'::regclass", pgerr.InvalidName, "invalid name syntax", 8},
		{`SELECT '"a'::regclass`, pgerr.InvalidName, "invalid name syntax", 8},
		{"SELECT 'a b'::regclass", pgerr.InvalidName, "invalid name syntax", 8},
		{"SELECT 'a.b.c.d'::regclass", pgerr.SyntaxError, "improper relation name (too many dotted names): a.b.c.d", 8},
		{"SELECT 'other.public.x'::regclass", pgerr.FeatureNotSupported, `cross-database references are not implemented: "other.public.x"`, 8},
	} {
		_, err := analyzeSQL(t, a, c.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Errorf("%s: error %v, want %s", c.sql, err, c.code)
			continue
		}
		if pe.Code != c.code || pe.Message != c.msg || pe.Position != c.pos {
			t.Errorf("%s: error %s %q at %d, want %s %q at %d", c.sql, pe.Code, pe.Message, pe.Position, c.code, c.msg, c.pos)
		}
	}
}

// TestTextRegclass: text_regclass (regproc.c:1774), the run-time cast of text to regclass, finds a
// relation as regclassin does but, as RangeVarGetRelid without missing_ok, fails for a schema that
// does not exist and for a relation that is not found, and has no OID or "-" form.
func TestTextRegclass(t *testing.T) {
	a := testAnalyzer(t)
	for _, c := range []struct {
		text string
		want uint32
	}{
		{"pg_class", 1259}, {"pg_catalog.pg_class", 1259}, {`"pg_class"`, 1259}, {"  PG_CLASS ", 1259},
		{`pg_catalog . "pg_class"`, 1259}, {"postgres.pg_catalog.pg_class", 1259}, {"pg_proc", 1255},
	} {
		if got, err := a.TextRegclass(t.Context(), c.text); err != nil || got != c.want {
			t.Errorf("text_regclass(%q) = %d, %v; want %d", c.text, got, err, c.want)
		}
	}
	for _, c := range []struct{ text, code, msg string }{
		{"nosuch", pgerr.UndefinedTable, `relation "nosuch" does not exist`},
		{"nosuch_s.x", pgerr.UndefinedSchema, `schema "nosuch_s" does not exist`},
		{"pg_catalog.nosuch", pgerr.UndefinedTable, `relation "pg_catalog.nosuch" does not exist`},
		{"postgres.pg_catalog.nosuch", pgerr.UndefinedTable, `relation "pg_catalog.nosuch" does not exist`},
		{"1259", pgerr.UndefinedTable, `relation "1259" does not exist`},
		{"-", pgerr.UndefinedTable, `relation "-" does not exist`},
		{"", pgerr.InvalidName, "invalid name syntax"},
		{"a..b", pgerr.InvalidName, "invalid name syntax"},
		{`"a`, pgerr.InvalidName, "invalid name syntax"},
		{"a b", pgerr.InvalidName, "invalid name syntax"},
		{"a.b.c.d", pgerr.SyntaxError, "improper relation name (too many dotted names): a.b.c.d"},
		{"other.public.x", pgerr.FeatureNotSupported, `cross-database references are not implemented: "other.public.x"`},
	} {
		_, err := a.TextRegclass(t.Context(), c.text)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || pe.Message != c.msg || pe.Position != 0 {
			t.Errorf("text_regclass(%q): error %v, want %s %q without a position", c.text, err, c.code, c.msg)
		}
	}
}

// TestSplitIdentifierString: SplitIdentifierString (varlena.c:3588) for the separators "," and ".". The
// spaces are those of the SQL scanner, so a vertical tab is part of a name.
func TestSplitIdentifierString(t *testing.T) {
	for _, tc := range []struct {
		in   string
		sep  byte
		want string
		ok   bool
	}{
		{"", ',', "", true},
		{"  ", ',', "", true},
		{"a", ',', "a", true},
		{"A, B ,c", ',', "a|b|c", true},
		{`"A b", c`, ',', "A b|c", true},
		{`"a""b"`, ',', `a"b`, true},
		{"iso,,dmy", ',', "", false},
		{"iso,", ',', "", false},
		{`"iso`, ',', "", false},
		{"a b", ',', "", false},
		{",a", ',', "", false},
		{"a\vb", ',', "a\vb", true},
		{"a.b,c", ',', "a.b|c", true},
		{" pg_catalog . \"My Rel\" ", '.', "pg_catalog|My Rel", true},
		{"a,b.c", '.', "a,b|c", true},
		{strings.Repeat("x", 70), ',', strings.Repeat("x", 63), true},
	} {
		got, ok := SplitIdentifierString(tc.in, tc.sep)
		if ok != tc.ok || (ok && strings.Join(got, "|") != tc.want) {
			t.Errorf("SplitIdentifierString(%q, %q) = %q, %v; want %q, %v", tc.in, tc.sep, got, ok, tc.want, tc.ok)
		}
	}
}
