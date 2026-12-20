package pgfunc_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// fakeSession is a SessionInfo with the settings of the golden file guc/functions.sql.
type fakeSession struct {
	testdb.NoSequences
	settings map[string]string
	set      []string // "name=value/local" of each SetConfig, "name=NULL/local" for a nil value
	schema   *string
}

func (s *fakeSession) CurrentSetting(name string, missingOK bool) (string, bool, error) {
	if v, ok := s.settings[name]; ok {
		return v, true, nil
	}
	if missingOK {
		return "", false, nil
	}
	return "", false, pgerr.New(pgerr.UndefinedObject, "unrecognized configuration parameter %q", name)
}

func (s *fakeSession) SetConfig(name string, value *string, local bool) (string, error) {
	v, l := "NULL", "/session"
	if value != nil {
		v = *value
	}
	if local {
		l = "/local"
	}
	s.set = append(s.set, name+"="+v+l)
	if value == nil {
		return "reset", nil
	}
	return *value, nil
}

func (s *fakeSession) User() string     { return "alice" }
func (s *fakeSession) Database() string { return "postgres" }
func (s *fakeSession) CurrentSchema() (string, bool, error) {
	if s.schema == nil {
		return "", false, nil
	}
	return *s.schema, true, nil
}

// hcase is one call of a helper, with the same want and err as fcase.
type hcase struct {
	id   int64
	args []pgtypes.Datum
	want pgtypes.Datum
	err  string
}

func runHelpers(t *testing.T, ctx *pgfunc.Ctx, cases []hcase) {
	t.Helper()
	for _, c := range cases {
		got, err := pgfunc.Helper(ctx, c.id, c.args)
		if c.err != "" {
			if pe, isPg := err.(*pgerr.Error); !isPg || pe.Code+" "+pe.Message != c.err {
				t.Errorf("Helper(%d, %v) = %v, %v; want error %q", c.id, c.args, got, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("Helper(%d, %v) = %#v, %v; want %#v", c.id, c.args, got, err, c.want)
		}
	}
}

func i64(v uint32) pgtypes.Datum { return int64(v) }

func TestHelperTypeOf(t *testing.T) {
	// -3 returns its first argument, the type OID, and ignores the value that SQLite evaluated.
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		{-3, args(i64(pgoid.INT4OID), int64(5)), int64(pgoid.INT4OID), ""},
		{-3, args(i64(pgoid.TEXTOID), nil), int64(pgoid.TEXTOID), ""},
		{-3, args(i64(pgoid.TEXTOID)), nil, "XX000 helper -3 takes two arguments"},
	})
}

func TestHelperIOCast(t *testing.T) {
	// -10: the output function of the source type, then the input function of the target
	// (ExecEvalCoerceViaIO, execExprInterp.c:3143), which always passes the typmod -1 to the input
	// function (execExpr.c:1674). The arguments are the source OID, the target OID and the value.
	io := func(src, dst uint32, v pgtypes.Datum) []pgtypes.Datum {
		return args(i64(src), i64(dst), v)
	}
	runHelpers(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}, []hcase{
		// golden: types/text/casts.out
		{-10, io(pgoid.INT4OID, pgoid.TEXTOID, int64(12)), "12", ""},
		{-10, io(pgoid.INT4OID, pgoid.VARCHAROID, int64(12)), "12", ""},
		{-10, io(pgoid.INT4OID, pgoid.BPCHAROID, int64(12)), "12", ""},
		{-10, io(pgoid.BOOLOID, pgoid.TEXTOID, int64(1)), "t", ""}, // boolout, bool.c; true::text itself is booltext
		{-10, io(pgoid.TEXTOID, pgoid.INT4OID, "12"), int64(12), ""},
		{-10, io(pgoid.VARCHAROID, pgoid.INT8OID, "12"), int64(12), ""},
		{-10, io(pgoid.BPCHAROID, pgoid.INT2OID, "12"), int64(12), ""},
		{-10, io(pgoid.NAMEOID, pgoid.INT4OID, "12"), int64(12), ""},
		{-10, io(pgoid.TEXTOID, pgoid.INT4OID, "x"), nil, `22P02 invalid input syntax for type integer: "x"`},
		{-10, io(pgoid.TEXTOID, pgoid.OIDOID, "a"), nil, `22P02 invalid input syntax for type oid: "a"`},
		{-10, io(pgoid.TEXTOID, pgoid.OIDOID, "4294967295"), int64(4294967295), ""},
		{-10, io(pgoid.TEXTOID, pgoid.FLOAT8OID, "x"), nil, `22P02 invalid input syntax for type double precision: "x"`},
		{-10, io(pgoid.TEXTOID, pgoid.FLOAT4OID, " 1.5 "), 1.5, ""},
		{-10, io(pgoid.VARCHAROID, pgoid.BOOLOID, "true"), int64(1), ""},
		{-10, io(pgoid.NAMEOID, pgoid.BOOLOID, "t"), int64(1), ""},
		// golden: types/bytea/casts.out. bytea prints as hex, so bytea to text is not the bytes.
		{-10, io(pgoid.BYTEAOID, pgoid.TEXTOID, []byte("abc")), `\x616263`, ""},
		{-10, io(pgoid.BYTEAOID, pgoid.VARCHAROID, []byte{0xff}), `\xff`, ""},
		{-10, io(pgoid.BYTEAOID, pgoid.BPCHAROID, []byte("abc")), `\x616263`, ""},
		{-10, io(pgoid.BYTEAOID, pgoid.NAMEOID, []byte("ab")), `\x6162`, ""},
		{-10, io(pgoid.TEXTOID, pgoid.BYTEAOID, "a"), []byte{0x61}, ""},
		{-10, io(pgoid.VARCHAROID, pgoid.BYTEAOID, "é"), []byte{0xc3, 0xa9}, ""},
		{-10, io(pgoid.NAMEOID, pgoid.BYTEAOID, "x"), []byte{0x78}, ""},
		// the input function gets no typmod: a long value passes through unchanged
		{-10, io(pgoid.TEXTOID, pgoid.VARCHAROID, "abcdef"), "abcdef", ""},
		{-10, io(pgoid.TEXTOID, pgoid.BPCHAROID, "abcdef"), "abcdef", ""},
		{-10, io(pgoid.INT4OID, pgoid.TEXTOID, nil), nil, ""},
		// a name that only the catalog can resolve
		{-10, io(pgoid.TEXTOID, pgoid.REGCLASSOID, "pg_class"), nil, "0A000 conversion of the name \"pg_class\" to type 2205 is not supported in pqlite yet"},
		{-10, io(999999, pgoid.TEXTOID, int64(1)), nil, "XX000 pgfunc: type 999999 is not known"},
		{-10, args(i64(pgoid.INT4OID)), nil, "XX000 helper -10 takes three arguments"},
		// the output function of text stops at the first NUL (a C string), so the bytea is empty;
		// golden fact of the reference server: (''::"char"::bpchar)::text::bytea is \x
		{-10, io(pgoid.TEXTOID, pgoid.BYTEAOID, "\x00"), []byte{}, ""},
		{-10, io(pgoid.TEXTOID, pgoid.BYTEAOID, "a\x00b"), []byte{0x61}, ""},
		{-10, io(pgoid.BPCHAROID, pgoid.TEXTOID, "a\x00b"), "a", ""},
	})
}

func TestHelperIOCastEnv(t *testing.T) {
	// The output function reads the session settings: bytea_output (byteaout, bytea.c:272) and
	// extra_float_digits (float8out_internal, float.c:482: DBL_DIG + extra_float_digits digits
	// when the setting is 0 or less).
	cast := func(src, dst uint32, v pgtypes.Datum) []pgtypes.Datum { return args(i64(src), i64(dst), v) }
	third := 1.0 / 3
	for _, c := range []struct {
		name string
		env  pgtypes.Env
		in   hcase
	}{
		{"bytea hex", pgtypes.Env{ByteaOutput: "hex"}, hcase{-10, cast(pgoid.BYTEAOID, pgoid.TEXTOID, []byte{0, 'a', 0xff, '\\'}), `\x0061ff5c`, ""}},
		{"bytea escape", pgtypes.Env{ByteaOutput: "escape"}, hcase{-10, cast(pgoid.BYTEAOID, pgoid.TEXTOID, []byte{0, 'a', 0xff, '\\'}), `\000a\377\\`, ""}},
		{"float8 shortest", pgtypes.Env{ExtraFloatDigits: 1}, hcase{-10, cast(pgoid.FLOAT8OID, pgoid.TEXTOID, third), "0.3333333333333333", ""}},
		{"float8 digits 0", pgtypes.Env{ExtraFloatDigits: 0}, hcase{-10, cast(pgoid.FLOAT8OID, pgoid.TEXTOID, third), "0.333333333333333", ""}},
		{"float8 digits -4", pgtypes.Env{ExtraFloatDigits: -4}, hcase{-10, cast(pgoid.FLOAT8OID, pgoid.TEXTOID, third), "0.33333333333", ""}},
	} {
		env := c.env
		runHelpers(t, &pgfunc.Ctx{Env: &env}, []hcase{c.in})
	}
}

func TestHelperSQLValueFunction(t *testing.T) {
	// -11: the numbering is that of analyze.SVFOp, which follows SQLValueFunctionOp (primnodes.h).
	pub := "public"
	ctx := &pgfunc.Ctx{Session: &fakeSession{schema: &pub}}
	runHelpers(t, ctx, []hcase{
		{-11, args(int64(9)), "alice", ""},     // CURRENT_ROLE
		{-11, args(int64(10)), "alice", ""},    // CURRENT_USER
		{-11, args(int64(11)), "alice", ""},    // USER
		{-11, args(int64(12)), "alice", ""},    // SESSION_USER
		{-11, args(int64(13)), "postgres", ""}, // CURRENT_CATALOG
		{-11, args(int64(14)), "public", ""},   // CURRENT_SCHEMA
		{-11, args(int64(15)), nil, "XX000 helper -11: unknown operation 15"},
	})
	// current_schema() is NULL when the search path has no schema that exists (name.c:279).
	runHelpers(t, &pgfunc.Ctx{Session: &fakeSession{}}, []hcase{{-11, args(int64(14)), nil, ""}})
}

// intArray is the stored int4[] with the given elements, nil for NULL.
// vector is the stored oidvector or int2vector (oid) that the text s gives.
func vector(t *testing.T, oid uint32, s string) []byte {
	t.Helper()
	ty, _ := pgtypes.Lookup(oid)
	d, err := ty.In(s, -1, pgtypes.DefaultEnv())
	if err != nil {
		t.Fatal(err)
	}
	return d.([]byte)
}

func intArray(t *testing.T, elems ...pgtypes.Datum) []byte {
	t.Helper()
	a := &pgtypes.Array{ElemOID: pgoid.INT4OID, Class: pgtypes.ClassInteger}
	if len(elems) > 0 {
		a.Dims, a.Lbounds, a.Elems = []int32{int32(len(elems))}, []int32{1}, elems
	}
	b, err := pgtypes.EncodeArray(a)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHelperScalarArrayOp(t *testing.T) {
	// -40: ExecEvalScalarArrayOp and ExecEvalArrayCompareInternal (execExprInterp.c:4031, 4109).
	// The arguments are the OID of the operator function, useOr, the left side and the array.
	eq := int64(pgoid.F_INT4EQ)
	or, and := int64(1), int64(0)
	sao := func(useOr int64, lhs, arr pgtypes.Datum) []pgtypes.Datum { return args(eq, useOr, lhs, arr) }
	var null pgtypes.Datum
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		// ANY
		{-40, sao(or, int64(1), intArray(t, int64(1), int64(2))), int64(1), ""}, // golden: analyze/unknown.sql:29, 1 = ANY ('{1,2}') is t
		{-40, sao(or, int64(3), intArray(t, int64(1), int64(2))), int64(0), ""},
		{-40, sao(or, int64(3), intArray(t, int64(1), nil)), nil, ""},
		{-40, sao(or, int64(1), intArray(t, nil, int64(1))), int64(1), ""},
		// ALL
		{-40, sao(and, int64(1), intArray(t, int64(1), int64(1))), int64(1), ""},
		{-40, sao(and, int64(1), intArray(t, int64(1), int64(2))), int64(0), ""},
		{-40, sao(and, int64(1), intArray(t, int64(1), nil)), nil, ""},
		{-40, sao(and, int64(2), intArray(t, int64(1), nil)), int64(0), ""},
		// a NULL result does not stop the scan: a later false (ALL) or true (ANY) decides
		{-40, sao(and, int64(1), intArray(t, nil, int64(2))), int64(0), ""},
		{-40, sao(or, int64(3), intArray(t, nil, int64(3))), int64(1), ""},
		// an empty array: false for ANY, true for ALL, even with a NULL on the left
		{-40, sao(or, int64(1), intArray(t)), int64(0), ""},
		{-40, sao(and, int64(1), intArray(t)), int64(1), ""},
		{-40, sao(or, nil, intArray(t)), int64(0), ""},
		{-40, sao(and, nil, intArray(t)), int64(1), ""},
		// a strict operator with a NULL on the left; a NULL array
		{-40, sao(or, nil, intArray(t, int64(1))), nil, ""},
		{-40, sao(and, nil, intArray(t, int64(1))), nil, ""},
		{-40, sao(or, int64(1), null), nil, ""},
		{-40, sao(and, int64(1), null), nil, ""},
		// an operator that pgfunc does not have
		{-40, args(int64(999999), or, int64(1), intArray(t, int64(1))), nil, "0A000 function 999999 is not supported in pqlite yet"},
		{-40, args(eq, or, int64(1)), nil, "XX000 helper -40 takes four arguments"},
	})
}

// textArray is the stored text[] with the given elements, nil for NULL.
func textArray(t *testing.T, elems ...pgtypes.Datum) []byte {
	t.Helper()
	b, err := pgtypes.EncodeArray(&pgtypes.Array{ElemOID: pgoid.TEXTOID, Class: pgtypes.ClassText,
		Dims: []int32{int32(len(elems))}, Lbounds: []int32{1}, Elems: elems})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHelperScalarArrayOpText(t *testing.T) {
	// the same rules over text elements and the text equality function
	eq := int64(pgoid.F_TEXTEQ)
	or, and := int64(1), int64(0)
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		{-40, args(eq, or, "b", textArray(t, "a", "b")), int64(1), ""},
		{-40, args(eq, or, "c", textArray(t, "a", "b")), int64(0), ""},
		{-40, args(eq, or, "c", textArray(t, "a", nil)), nil, ""},
		{-40, args(eq, or, "a", textArray(t, nil, "a")), int64(1), ""},
		{-40, args(eq, and, "a", textArray(t, "a", "a")), int64(1), ""},
		{-40, args(eq, and, "a", textArray(t, "a", "b")), int64(0), ""},
		{-40, args(eq, and, "a", textArray(t, "a", nil)), nil, ""},
		{-40, args(eq, or, "a ", textArray(t, "a")), int64(0), ""}, // text keeps its blanks
		{-40, args(eq, or, nil, textArray(t, "a")), nil, ""},
		{-40, args(eq, or, nil, textArray(t)), int64(0), ""},
	})
}

func TestHelperScalarArrayOpNonStrict(t *testing.T) {
	// A non-strict operator is called with the NULL on the left and with NULL elements
	// (ExecEvalScalarArrayOp, execExprInterp.c:4031, calls the function unless it is strict and an
	// argument is NULL). The fake operator is true when either side is NULL, an error on 99, else
	// equality.
	defer pgfunc.SwapRegistry()()
	const op = 900001
	pgfunc.RegisterNonStrict(op, func(_ *pgfunc.Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) {
		switch {
		case a[0] == nil || a[1] == nil:
			return int64(1), nil
		case a[1] == int64(99):
			return nil, pgerr.New(pgerr.InternalError, "boom")
		}
		return boolDatum(a[0] == a[1]), nil
	})
	o := int64(op)
	or, and := int64(1), int64(0)
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		{-40, args(o, or, nil, intArray(t, int64(1))), int64(1), ""},                 // a strict operator gives NULL here
		{-40, args(o, and, nil, intArray(t, int64(1), int64(2))), int64(1), ""},      // ALL: true for each
		{-40, args(o, or, int64(5), intArray(t, int64(1), nil)), int64(1), ""},       // the NULL element reaches the function
		{-40, args(o, and, int64(5), intArray(t, nil, int64(1))), int64(0), ""},      // true for the NULL, then 5 = 1 is false
		{-40, args(o, or, int64(1), intArray(t, int64(1), int64(99))), int64(1), ""}, // ANY stops at the first true: 99 is not reached
		{-40, args(o, and, int64(1), intArray(t, int64(2), int64(99))), int64(0), ""},
		{-40, args(o, or, int64(1), intArray(t, int64(2), int64(99))), nil, "XX000 boom"},
	})
}

func TestHelperGreatestLeast(t *testing.T) {
	// -41 GREATEST and -42 LEAST (ExecEvalMinMax, execExprInterp.c:3691): NULLs are ignored, the
	// first of equal values stays, and the order is that of SQLite's storage (plan, R6). The
	// arguments are the type OID and the values.
	v := func(typ uint32, vals ...pgtypes.Datum) []pgtypes.Datum { return append(args(i64(typ)), vals...) }
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		{-41, v(pgoid.INT4OID, int64(1), int64(2)), int64(2), ""}, // golden: analyze/case_fold.sql:28, GREATEST(1, 2) is 2
		{-42, v(pgoid.INT4OID, int64(1), int64(2)), int64(1), ""},
		{-42, v(pgoid.INT4OID, int64(1), nil), int64(1), ""}, // golden: analyze/case_fold.sql:29, LEAST(1, NULL) is 1
		{-41, v(pgoid.INT4OID, nil, int64(1)), int64(1), ""},
		{-41, v(pgoid.INT4OID, int64(3), int64(-7), int64(5), nil), int64(5), ""},
		{-42, v(pgoid.INT4OID, int64(3), int64(-7), int64(5), nil), int64(-7), ""},
		{-41, v(pgoid.INT4OID, nil, nil), nil, ""},
		{-42, v(pgoid.INT4OID), nil, ""},
		{-41, v(pgoid.INT8OID, int64(minI8), int64(maxI8)), int64(maxI8), ""},
		{-41, v(pgoid.BOOLOID, int64(0), int64(1)), int64(1), ""},
		// text compares bytewise
		{-41, v(pgoid.TEXTOID, "a", "b"), "b", ""}, // golden: analyze/unknown.sql:21, GREATEST('a', 'b') is b
		{-41, v(pgoid.TEXTOID, "a", "B"), "a", ""},
		{-42, v(pgoid.TEXTOID, "a", "B"), "B", ""},
		{-41, v(pgoid.TEXTOID, "é", "z"), "é", ""},
		{-42, v(pgoid.NAMEOID, "b", "a"), "a", ""},
		{-41, v(pgoid.CHAROID, "\xff", "a"), "\xff", ""},
		// bpchar ignores the trailing blanks and keeps the first of equal values
		{-41, v(pgoid.BPCHAROID, "ab ", "ab"), "ab ", ""},
		{-41, v(pgoid.BPCHAROID, "ab", "ab  "), "ab", ""},
		{-41, v(pgoid.BPCHAROID, "a", "ab "), "ab ", ""},
		{-42, v(pgoid.BPCHAROID, "a  ", "ab "), "a  ", ""},
		// text keeps its blanks
		{-41, v(pgoid.TEXTOID, "ab", "ab "), "ab ", ""},
		// floats: NaN is above every number and equal to itself
		{-41, v(pgoid.FLOAT8OID, 1.5, "NaN"), "NaN", ""},
		{-42, v(pgoid.FLOAT8OID, 1.5, "NaN"), 1.5, ""},
		{-41, v(pgoid.FLOAT8OID, "NaN", 1.5), "NaN", ""},
		{-42, v(pgoid.FLOAT4OID, "NaN", "NaN"), "NaN", ""},
		{-42, v(pgoid.FLOAT4OID, 2.5, -1.0), -1.0, ""},
		{-41, v(pgoid.FLOAT8OID, posInf, 1e308), posInf, ""},
		// bytea compares by bytes, then by length
		{-41, v(pgoid.BYTEAOID, []byte{1}, []byte{1, 0}), []byte{1, 0}, ""},
		{-42, v(pgoid.BYTEAOID, []byte{0xff}, []byte{0x7f, 9}), []byte{0x7f, 9}, ""},
		// an array compares as array_cmp does
		{-41, v(pgoid.INT4ARRAYOID, intArray(t, int64(1), int64(2)), intArray(t, int64(1))), intArray(t, int64(1), int64(2)), ""},
		{-42, v(pgoid.INT4ARRAYOID, intArray(t, int64(1), nil), intArray(t, int64(1), int64(5))), intArray(t, int64(1), int64(5)), ""},
		// an oidvector compares its length first, an int2vector as an array
		{-41, v(pgoid.OIDVECTOROID, vector(t, pgoid.OIDVECTOROID, "1 2"), vector(t, pgoid.OIDVECTOROID, "3")), vector(t, pgoid.OIDVECTOROID, "1 2"), ""},
		{-42, v(pgoid.INT2VECTOROID, vector(t, pgoid.INT2VECTOROID, "1 2"), vector(t, pgoid.INT2VECTOROID, "1")), vector(t, pgoid.INT2VECTOROID, "1"), ""},
		// a type without a native order is refused (the rewriter refuses it first)
		{-41, v(pgoid.ACLITEMOID, "a", "b"), nil, "0A000 GREATEST and LEAST of type 1033 are not supported in pqlite yet"},
		{-41, args(), nil, "XX000 helper -41 takes a type and values"},
	})
}

func TestHelperGreatestLeastNegZero(t *testing.T) {
	// -0 and 0 are equal, so the first of them stays (ExecEvalMinMax keeps the current result unless
	// the comparison is strictly greater or less).
	for _, c := range []struct {
		id    int64
		a, b  float64
		wantN bool // the result is -0
	}{
		{-41, negZero, 0, true},
		{-41, 0, negZero, false},
		{-42, negZero, 0, true},
		{-42, 0, negZero, false},
	} {
		got, err := pgfunc.Helper(&pgfunc.Ctx{}, c.id, args(i64(pgoid.FLOAT8OID), c.a, c.b))
		f, ok := got.(float64)
		if err != nil || !ok || f != 0 || math.Signbit(f) != c.wantN {
			t.Errorf("Helper(%d, %v, %v) = %#v, %v; want a zero with the sign bit %v", c.id, c.a, c.b, got, err, c.wantN)
		}
	}
}

func TestHelperConcat(t *testing.T) {
	// -43: text_concat (varlena.c:5770), concat_internal: NULLs are skipped; no value gives "".
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		{-43, args("a", "b"), "ab", ""},
		{-43, args("a", nil, "b"), "ab", ""},
		{-43, args(nil, nil), "", ""},
		{-43, args(), "", ""},
		{-43, args("é", "€", ""), "é€", ""},
		{-43, args(int64(1)), nil, "XX000 pgfunc: argument 1 is int64, not a string"},
	})
}

func TestSessionFunctions(t *testing.T) {
	sess := &fakeSession{settings: map[string]string{"application_name": "pg_regress", "statement_timeout": "0"}}
	ctx := &pgfunc.Ctx{Session: sess}
	call := func(oid int32, a ...pgtypes.Datum) (pgtypes.Datum, error) {
		d, ok, err := ctx.Call(uint32(oid), 0, a)
		if !ok {
			t.Fatalf("function %d is not registered", oid)
		}
		return d, err
	}
	// current_setting(text), show_config_by_name (guc_funcs.c:807); golden: guc/functions.out
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT, "application_name"); d != "pg_regress" || err != nil {
		t.Errorf("current_setting: %v, %v", d, err)
	}
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT, "nonexistent_setting"); d != nil || err == nil || err.(*pgerr.Error).Message != `unrecognized configuration parameter "nonexistent_setting"` {
		t.Errorf("current_setting of an unknown name: %v, %v", d, err)
	}
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT, nil); d != nil || err != nil {
		t.Errorf("current_setting(NULL): %v, %v", d, err)
	}
	// current_setting(text, bool), show_config_by_name_missing_ok (guc_funcs.c:825)
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT_BOOL, "statement_timeout", int64(1)); d != "0" || err != nil {
		t.Errorf("current_setting(name, true): %v, %v", d, err)
	}
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT_BOOL, "nonexistent_setting", int64(1)); d != nil || err != nil {
		t.Errorf("current_setting(unknown, true): %v, %v", d, err)
	}
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT_BOOL, "nonexistent_setting", int64(0)); d != nil || err == nil {
		t.Errorf("current_setting(unknown, false): %v, %v", d, err)
	}
	if d, err := call(pgoid.F_CURRENT_SETTING_TEXT_BOOL, "foo.bar", nil); d != nil || err != nil {
		t.Errorf("current_setting(name, NULL): %v, %v", d, err)
	}

	// set_config(text, text, bool), set_config_by_name (guc_funcs.c:332): not strict.
	for _, c := range []struct {
		args []pgtypes.Datum
		want string
	}{
		{args("application_name", "via_set_config", int64(0)), "application_name=via_set_config/session"},
		{args("application_name", "x", int64(1)), "application_name=x/local"},
		{args("application_name", "null_is_local", nil), "application_name=null_is_local/session"}, // golden: set_config(.., NULL) is session
		{args("application_name", nil, int64(0)), "application_name=NULL/session"},                 // a NULL value is RESET
	} {
		sess.set = nil
		d, err := call(pgoid.F_SET_CONFIG, c.args...)
		if err != nil || len(sess.set) != 1 || sess.set[0] != c.want {
			t.Errorf("set_config%v: %v, %v, %v; want %s", c.args, d, err, sess.set, c.want)
		}
		if c.args[1] != nil && d != c.args[1] {
			t.Errorf("set_config%v returned %v", c.args, d)
		}
	}
	if d, err := call(pgoid.F_SET_CONFIG, nil, "x", int64(0)); d != nil || err == nil || err.(*pgerr.Error).Code != "22004" || err.(*pgerr.Error).Message != "SET requires parameter name" {
		t.Errorf("set_config(NULL, ...): %v, %v", d, err) // golden: guc/functions.out
	}
}

// TestPgNumaAvailable: pqlite is built without libnuma, so pg_numa_available is false.
func TestPgNumaAvailable(t *testing.T) {
	d, ok, err := (&pgfunc.Ctx{}).Call(pgoid.F_PG_NUMA_AVAILABLE, 0, nil)
	if d != int64(0) || !ok || err != nil {
		t.Errorf("pg_numa_available() = %v, %v, %v; want 0, true, nil", d, ok, err)
	}
}
