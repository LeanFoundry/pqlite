package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestParseTypeString: parseTypeString (parse_type.c:785) gives the type and typmod of a type name,
// and the errors that it reports through its escontext are not errors with soft set. Rows: the typmods
// are those of typenameTypeMod, numeric(5,2) is ((5 << 16) | 2) + VARHDRSZ.
func TestParseTypeString(t *testing.T) {
	a := testAnalyzer(t)
	for _, c := range []struct {
		str    string
		oid    uint32
		typmod int32
	}{
		{"int4", pgoid.INT4OID, -1},
		{"  INT4\n", pgoid.INT4OID, -1},
		{`"int4"`, pgoid.INT4OID, -1},
		{"pg_catalog.int4", pgoid.INT4OID, -1},
		{"integer[]", pgoid.INT4ARRAYOID, -1},
		{"double precision", pgoid.FLOAT8OID, -1},
		{"numeric(5,2)", pgoid.NUMERICOID, 327686},
		{"varchar(3)", pgoid.VARCHAROID, 7},
		{"timestamp(3) with time zone", pgoid.TIMESTAMPTZOID, 3},
	} {
		oid, typmod, ok, err := a.ParseTypeString(t.Context(), c.str, false)
		if err != nil || !ok || oid != c.oid || typmod != c.typmod {
			t.Errorf("%q: got %d, %d, %v, %v; want %d, %d", c.str, oid, typmod, ok, err, c.oid, c.typmod)
		}
	}
	for _, c := range []struct {
		str, code, msg string
		pos            int
		where          string
	}{
		{"nosuchtype", pgerr.UndefinedObject, `type "nosuchtype" does not exist`, 0, ""},
		{"", pgerr.SyntaxError, `invalid type name ""`, 0, ""},
		{"setof int4", pgerr.SyntaxError, `invalid type name "setof int4"`, 0, ""},
		{"int4(2)", pgerr.SyntaxError, `type modifier is not allowed for type "int4"`, 0, ""},
		{"int4(", pgerr.SyntaxError, "syntax error at end of input", 6, `invalid type name "int4("`},
		{"int4, int4", pgerr.SyntaxError, `syntax error at or near ","`, 5, `invalid type name "int4, int4"`},
	} {
		_, _, ok, err := a.ParseTypeString(t.Context(), c.str, false)
		pe, isPg := err.(*pgerr.Error)
		if ok || !isPg || pe.Code != c.code || pe.Message != c.msg || pe.Position != c.pos || pe.Where != c.where {
			t.Errorf("%q: got %v, %#v; want %s %q at %d in %q", c.str, ok, err, c.code, c.msg, c.pos, c.where)
		}
	}
	for _, str := range []string{"nosuchtype", "", " ", "setof int4"} {
		if _, _, ok, err := a.ParseTypeString(t.Context(), str, true); ok || err != nil {
			t.Errorf("soft %q: got %v, %v; want false and no error", str, ok, err)
		}
	}
	for _, str := range []string{"int4(", "int4(2)"} {
		if _, _, ok, err := a.ParseTypeString(t.Context(), str, true); ok || err == nil {
			t.Errorf("soft %q: got %v, %v; want an error", str, ok, err)
		}
	}
}
