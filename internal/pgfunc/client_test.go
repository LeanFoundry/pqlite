package pgfunc_test

import (
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// clientSession is a fakeSession with a catalog of a few named objects, for the functions that clients call.
type clientSession struct {
	fakeSession
	schemas []string
	regs    map[[2]any]uint32 // reg type, name -> OID
	names   map[uint32]string // OID -> name that the output function prints
	descs   map[[3]uint32]string
	serial  map[string]string
}

func (s *clientSession) CurrentSchemas(implicit bool) ([]string, error) {
	if implicit {
		return append([]string{"pg_catalog"}, s.schemas...), nil
	}
	return s.schemas, nil
}

func (s *clientSession) CatalogClass(name string) (uint32, error) {
	return map[string]uint32{"pg_class": 1259, "pg_namespace": 2615}[name], nil
}

func (s *clientSession) Description(obj, class uint32, sub int32) (string, bool, error) {
	d, ok := s.descs[[3]uint32{obj, class, uint32(sub)}]
	return d, ok, nil
}

func (s *clientSession) SharedDescription(obj, class uint32) (string, bool, error) {
	d, ok := s.descs[[3]uint32{obj, class, 0}]
	return d, ok, nil
}

func (s *clientSession) RoleName(oid uint32) (string, bool, error) {
	if oid == 10 {
		return "postgres", true, nil
	}
	return "", false, nil
}

func (s *clientSession) SerialSequence(table, column string) (string, bool, error) {
	if table == "nosuch" {
		return "", false, pgerr.New(pgerr.UndefinedTable, "relation %q does not exist", table)
	}
	q, ok := s.serial[table+"."+column]
	return q, ok, nil
}

func (s *clientSession) RegIn(typ uint32, text string, soft bool) (uint32, bool, error) {
	if oid, ok := s.regs[[2]any{typ, text}]; ok {
		return oid, true, nil
	}
	if soft {
		return 0, false, nil
	}
	return 0, false, pgerr.New(pgerr.UndefinedObject, "%q does not exist", text)
}

func (s *clientSession) RegOut(typ, oid uint32) (string, bool, error) {
	n, ok := s.names[oid]
	return n, ok, nil
}

func newClientSession() *clientSession {
	return &clientSession{
		fakeSession: fakeSession{settings: map[string]string{"server_version": "18.7 (pqlite 1.2.3)"}},
		schemas:     []string{"public"},
		regs: map[[2]any]uint32{
			{uint32(pgoid.REGCLASSOID), "pg_class"}: 1259, {uint32(pgoid.REGPROCOID), "now"}: 1299, {uint32(pgoid.REGPROCOID), "array_in"}: 750,
			{uint32(pgoid.REGPROCEDUREOID), "abs(int4)"}: 1397, {uint32(pgoid.REGNAMESPACEOID), "public"}: 2200, {uint32(pgoid.REGROLEOID), "postgres"}: 10,
		},
		names:  map[uint32]string{1259: "pg_class", 2200: "public"},
		descs:  map[[3]uint32]string{{16384, 1259, 0}: "a table", {16384, 1259, 2}: "a column", {2200, 2615, 0}: "standard public schema"},
		serial: map[string]string{"ss.id": "public.ss_id_seq"},
	}
}

func TestSchemaAndVersionFunctions(t *testing.T) {
	s := newClientSession()
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Session: s}
	call := func(oid int32, a ...pgtypes.Datum) pgtypes.Datum {
		t.Helper()
		d, ok, err := ctx.Call(uint32(oid), 0, a)
		if !ok || err != nil {
			t.Fatalf("function %d: ok %v, %v", oid, ok, err)
		}
		return d
	}
	array := func(d pgtypes.Datum) string {
		t.Helper()
		ty, ok := pgtypes.Lookup(1003) // name[]
		if !ok {
			t.Fatal("no name[] type")
		}
		out, err := ty.Out(d, ctx.Env)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := array(call(pgoid.F_CURRENT_SCHEMAS, int64(1))); got != "{pg_catalog,public}" {
		t.Errorf("current_schemas(true) = %s", got)
	}
	if got := array(call(pgoid.F_CURRENT_SCHEMAS, int64(0))); got != "{public}" {
		t.Errorf("current_schemas(false) = %s", got)
	}
	s.schemas = nil
	if got := array(call(pgoid.F_CURRENT_SCHEMAS, int64(0))); got != "{}" {
		t.Errorf("current_schemas(false) with no schema = %s", got)
	}
	if got := call(pgoid.F_CURRENT_SCHEMA); got != nil {
		t.Errorf("current_schema() = %v with no schema, want NULL", got)
	}
	pub := "public"
	s.schema = &pub
	if got := call(pgoid.F_CURRENT_SCHEMA); got != "public" {
		t.Errorf("current_schema() = %v", got)
	}
	// The platform has the form of PostgreSQL's (x86_64-pc-linux-gnu) and the word size is that of the build.
	got, _ := call(pgoid.F_VERSION).(string)
	if !strings.HasPrefix(got, "PostgreSQL 18.7 (pqlite 1.2.3) on ") || !strings.HasSuffix(got, ", "+strconv.Itoa(strconv.IntSize)+"-bit") {
		t.Errorf("version() = %q", got)
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" && !strings.HasPrefix(got, "PostgreSQL 18.7 (pqlite 1.2.3) on x86_64-pc-linux-gnu, compiled by ") {
		t.Errorf("version() = %q, want the platform x86_64-pc-linux-gnu", got)
	}
	if got := call(pgoid.F_PG_IS_IN_RECOVERY); got != int64(0) {
		t.Errorf("pg_is_in_recovery() = %v", got)
	}
}

func TestSplitPart(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_SPLIT_PART, args("a b c", " ", int64(2)), "b", ""},
		{pgoid.F_SPLIT_PART, args("a b c", " ", int64(4)), "", ""},
		{pgoid.F_SPLIT_PART, args("a b c", " ", int64(-1)), "c", ""},
		{pgoid.F_SPLIT_PART, args("a b c", " ", int64(-3)), "a", ""},
		{pgoid.F_SPLIT_PART, args("a b c", " ", int64(-4)), "", ""},
		{pgoid.F_SPLIT_PART, args("abc", "", int64(1)), "abc", ""},
		{pgoid.F_SPLIT_PART, args("abc", "", int64(2)), "", ""},
		{pgoid.F_SPLIT_PART, args("", ",", int64(1)), "", ""},
		{pgoid.F_SPLIT_PART, args("a,b", ",", int64(0)), nil, "22023 field position must not be zero"},
		{pgoid.F_SPLIT_PART, args("a,b", nil, int64(1)), nil, ""},
	})
}

func TestDescriptionFunctions(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Session: newClientSession()}
	for _, c := range []struct {
		oid  int32
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		{pgoid.F_OBJ_DESCRIPTION_OID_NAME, args(int64(16384), "pg_class"), "a table"},
		{pgoid.F_OBJ_DESCRIPTION_OID_NAME, args(int64(16384), "pg_type"), nil}, // no such relation
		{pgoid.F_OBJ_DESCRIPTION_OID_NAME, args(int64(16385), "pg_class"), nil},
		{pgoid.F_OBJ_DESCRIPTION_OID_NAME, args(int64(2200), "pg_namespace"), "standard public schema"},
		{pgoid.F_OBJ_DESCRIPTION_OID_NAME, args(nil, "pg_class"), nil},
		{pgoid.F_COL_DESCRIPTION, args(int64(16384), int64(2)), "a column"},
		{pgoid.F_COL_DESCRIPTION, args(int64(16384), int64(1)), nil},
		{pgoid.F_SHOBJ_DESCRIPTION, args(int64(2200), "pg_namespace"), "standard public schema"},
		{pgoid.F_SHOBJ_DESCRIPTION, args(int64(2200), "nosuch"), nil},
		{pgoid.F_PG_GET_SERIAL_SEQUENCE, args("ss", "id"), "public.ss_id_seq"},
		{pgoid.F_PG_GET_SERIAL_SEQUENCE, args("ss", "n"), nil},
		{pgoid.F_PG_GET_USERBYID, args(int64(10)), "postgres"},
		{pgoid.F_PG_GET_USERBYID, args(int64(99999)), "unknown (OID=99999)"},
		{pgoid.F_PG_GET_USERBYID, args(int64(4294967295)), "unknown (OID=4294967295)"},
		{pgoid.F_PG_GET_USERBYID, args(nil), nil},
	} {
		got, ok, err := ctx.Call(uint32(c.oid), 0, c.args)
		if !ok || err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("function %d(%v) = %#v, %v, %v; want %#v", c.oid, c.args, got, ok, err, c.want)
		}
	}
	if _, _, err := ctx.Call(pgoid.F_PG_GET_SERIAL_SEQUENCE, 0, args("nosuch", "id")); err == nil {
		t.Error("pg_get_serial_sequence of a missing table did not fail")
	}
}

func TestToRegFunctions(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Session: newClientSession()}
	for _, c := range []struct {
		oid  int32
		text string
		want pgtypes.Datum
	}{
		{pgoid.F_TO_REGCLASS, "pg_class", int64(1259)},
		{pgoid.F_TO_REGCLASS, "nosuch", nil},
		{pgoid.F_TO_REGCLASS, "1259", int64(1259)}, // a number is the value, whether or not the object exists
		{pgoid.F_TO_REGCLASS, "99999999999", nil},  // out of range
		{pgoid.F_TO_REGPROC, "now", int64(1299)},
		{pgoid.F_TO_REGPROC, "nosuch", nil},
		{pgoid.F_TO_REGPROC, "-", int64(0)},
		{pgoid.F_TO_REGPROCEDURE, "abs(int4)", int64(1397)},
		{pgoid.F_TO_REGNAMESPACE, "public", int64(2200)},
		{pgoid.F_TO_REGNAMESPACE, "nosuch", nil},
		{pgoid.F_TO_REGROLE, "postgres", int64(10)},
		{pgoid.F_TO_REGROLE, "nosuch", nil},
	} {
		got, ok, err := ctx.Call(uint32(c.oid), 0, args(c.text))
		if !ok || err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("function %d(%q) = %#v, %v, %v; want %#v", c.oid, c.text, got, ok, err, c.want)
		}
	}
	if got, _, err := ctx.Call(pgoid.F_TO_REGCLASS, 0, args(nil)); got != nil || err != nil {
		t.Errorf("to_regclass(NULL) = %v, %v", got, err)
	}
}

// The I/O cast of a reg* type goes through the session: its output function names the object, and its input
// function resolves a name, with the error that a name that does not exist gives (not softly).
func TestIOCastRegTypes(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Session: newClientSession()}
	runHelpers(t, ctx, []hcase{
		{-10, args(int64(pgoid.REGCLASSOID), int64(pgoid.TEXTOID), int64(1259)), "pg_class", ""},
		{-10, args(int64(pgoid.REGCLASSOID), int64(pgoid.TEXTOID), int64(77)), "77", ""}, // no name: the number
		{-10, args(int64(pgoid.REGCLASSOID), int64(pgoid.TEXTOID), int64(0)), "-", ""},
		{-10, args(int64(pgoid.TEXTOID), int64(pgoid.REGPROCOID), "now"), int64(1299), ""},
		{-10, args(int64(pgoid.TEXTOID), int64(pgoid.REGPROCOID), "nosuch"), nil, `42704 "nosuch" does not exist`},
		{-10, args(int64(pgoid.TEXTOID), int64(pgoid.REGPROCOID), "12"), int64(12), ""},
	})
}
