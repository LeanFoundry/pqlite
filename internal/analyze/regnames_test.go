package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestRegIn: the names that regtypein, regprocin, regprocedurein, regnamespacein and regrolein resolve, and
// the errors that each gives for a name that is wrong. The OIDs are those of the bootstrap catalog.
func TestRegIn(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	for _, c := range []struct {
		typ  uint32
		text string
		want uint32
	}{
		{pgoid.REGTYPEOID, "int4", pgoid.INT4OID},
		{pgoid.REGTYPEOID, "integer", pgoid.INT4OID},
		{pgoid.REGTYPEOID, "pg_catalog.text", pgoid.TEXTOID},
		{pgoid.REGTYPEOID, "int4[]", 1007},
		{pgoid.REGPROCOID, "now", 1299},
		{pgoid.REGPROCOID, "pg_catalog.now", 1299},
		{pgoid.REGPROCOID, `"now"`, 1299},
		{pgoid.REGPROCEDUREOID, "abs(int4)", 1397},
		{pgoid.REGPROCEDUREOID, " pg_catalog.abs ( integer ) ", 1397},
		{pgoid.REGPROCEDUREOID, "now()", 1299},
		{pgoid.REGPROCEDUREOID, "jsonb_set(jsonb,text[],jsonb,boolean)", 3305},
		{pgoid.REGNAMESPACEOID, "pg_catalog", 11},
		{pgoid.REGNAMESPACEOID, "public", 2200},
		{pgoid.REGROLEOID, "postgres", 10},
	} {
		oid, ok, err := a.RegIn(t.Context(), c.typ, c.text, false)
		if err != nil || !ok || oid != c.want {
			t.Errorf("RegIn(%d, %q) = %d, %v, %v; want %d", c.typ, c.text, oid, ok, err, c.want)
		}
	}
	for _, c := range []struct {
		typ        uint32
		text, code string
		msg        string
	}{
		{pgoid.REGTYPEOID, "nosuch", pgerr.UndefinedObject, `type "nosuch" does not exist`},
		{pgoid.REGPROCOID, "nosuch", pgerr.UndefinedFunction, `function "nosuch" does not exist`},
		{pgoid.REGPROCOID, "nosuch_s.now", pgerr.UndefinedFunction, `function "nosuch_s.now" does not exist`},
		{pgoid.REGPROCOID, "abs", pgerr.AmbiguousFunction, `more than one function named "abs"`},
		{pgoid.REGPROCOID, "a b", pgerr.InvalidName, "invalid name syntax"},
		{pgoid.REGPROCEDUREOID, "abs", pgerr.InvalidTextRepresentation, "expected a left parenthesis"},
		{pgoid.REGPROCEDUREOID, "abs(int4", pgerr.InvalidTextRepresentation, "expected a right parenthesis"},
		{pgoid.REGPROCEDUREOID, "abs(int4,)", pgerr.InvalidTextRepresentation, "expected a type name"},
		{pgoid.REGPROCEDUREOID, "abs(text)", pgerr.UndefinedFunction, `function "abs(text)" does not exist`},
		// A function with defaults for the missing arguments is not the one named: the list must be the whole one.
		{pgoid.REGPROCEDUREOID, "jsonb_set(jsonb,text[],jsonb)", pgerr.UndefinedFunction, `function "jsonb_set(jsonb,text[],jsonb)" does not exist`},
		{pgoid.REGPROCEDUREOID, "make_interval()", pgerr.UndefinedFunction, `function "make_interval()" does not exist`},
		{pgoid.REGPROCEDUREOID, "abs(nosuch)", pgerr.UndefinedObject, `type "nosuch" does not exist`},
		{pgoid.REGNAMESPACEOID, "nosuch", pgerr.UndefinedSchema, `schema "nosuch" does not exist`},
		{pgoid.REGNAMESPACEOID, "a.b", pgerr.InvalidName, "invalid name syntax"},
		{pgoid.REGROLEOID, "nosuch", pgerr.UndefinedObject, `role "nosuch" does not exist`},
		{pgoid.REGOPERATOROID, "+", pgerr.FeatureNotSupported, `conversion of the name "+" to type 2204 is not supported in pqlite yet`},
	} {
		oid, ok, err := a.RegIn(t.Context(), c.typ, c.text, false)
		pe, isPG := err.(*pgerr.Error)
		if ok || oid != 0 || !isPG || pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("RegIn(%d, %q) = %d, %v, %v; want %s %s", c.typ, c.text, oid, ok, err, c.code, c.msg)
			continue
		}
		// The errors of the input function are soft, the others are not.
		_, ok, err = a.RegIn(t.Context(), c.typ, c.text, true)
		if soft := c.code != pgerr.FeatureNotSupported; soft != (err == nil) || ok {
			t.Errorf("soft RegIn(%d, %q) = %v, %v", c.typ, c.text, ok, err)
		}
	}
}

// TestTypeNameType: the OID and typmod that a type name of a statement gives, and the error with its position.
func TestTypeNameType(t *testing.T) {
	a := testAnalyzer(t)
	for _, c := range []struct {
		sql    string
		oid    uint32
		typmod int32
	}{
		{"SELECT 1::int4", pgoid.INT4OID, -1},
		{"SELECT 1::numeric(10,2)", pgoid.NUMERICOID, (10<<16 | 2) + 4},
		{"SELECT 1::varchar(5)", pgoid.VARCHAROID, 9},
		{"SELECT 1::int4[]", 1007, -1},
	} {
		target, _ := parseTarget(t, c.sql)
		oid, typmod, err := a.TypeNameType(t.Context(), c.sql, target.(*nodes.TypeCast).TypeName)
		if err != nil || oid != c.oid || typmod != c.typmod {
			t.Errorf("%s: %d, %d, %v; want %d, %d", c.sql, oid, typmod, err, c.oid, c.typmod)
		}
	}
	sql := "SELECT 1::nosuch"
	target, _ := parseTarget(t, sql)
	_, _, err := a.TypeNameType(t.Context(), sql, target.(*nodes.TypeCast).TypeName)
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.UndefinedObject || pe.Message != `type "nosuch" does not exist` || pe.Position != 11 {
		t.Errorf("%s: %#v", sql, err)
	}
}
