package pgfunc_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

const (
	jqExists, jqQuery, jqValue                                                                   = pgfunc.JsonOpExists, pgfunc.JsonOpQuery, pgfunc.JsonOpValue
	jqNull, jqError, jqEmpty, jqTrue, jqFalse, jqUnknown, jqEmptyArray, jqEmptyObject, jqDefault = pgfunc.JsonBehNull, pgfunc.JsonBehError, pgfunc.JsonBehEmpty, pgfunc.JsonBehTrue, pgfunc.JsonBehFalse, pgfunc.JsonBehUnknown, pgfunc.JsonBehEmptyArray, pgfunc.JsonBehEmptyObject, pgfunc.JsonBehDefault
	jqWrapUnspec, jqWrapNone, jqWrapConditional, jqWrapUnconditional                             = pgfunc.JsonWrapUnspec, pgfunc.JsonWrapNone, pgfunc.JsonWrapConditional, pgfunc.JsonWrapUnconditional
	jqCoerceNone, jqCoerceIO, jqCoerceJSON                                                       = pgfunc.JsonCoerceNone, pgfunc.JsonCoerceIO, pgfunc.JsonCoerceJSON
	jqLazy, jqCoerce                                                                             = pgfunc.JsonBehLazy, pgfunc.JsonBehCoerce
)

// jqBeh is a behavior of helper -69: its type, its flags and its value, NULL if it has none.
func jqBeh(typ, flags int64, val pgtypes.Datum) []pgtypes.Datum {
	return []pgtypes.Datum{typ, flags, val}
}

var jqNoBeh = jqBeh(-1, 0, nil)

// jqCall is a call of helper -69 with the arguments in the order that the rewriter emits.
type jqCall struct {
	op, wrapper, omit, coercion, ret, typmod int64
	column                                   pgtypes.Datum
	doc, path                                pgtypes.Datum
	onError, onEmpty                         []pgtypes.Datum
	passing                                  []pgtypes.Datum // name, type OID and value of each variable
}

func (q jqCall) args() []pgtypes.Datum {
	a := []pgtypes.Datum{q.op, q.wrapper, q.omit, q.coercion, q.ret, q.typmod, q.column, q.doc, q.path}
	a = append(a, q.onError...)
	a = append(a, q.onEmpty...)
	return append(a, q.passing...)
}

func jqRun(t *testing.T, q jqCall) (pgtypes.Datum, int64, error) {
	t.Helper()
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20), Session: &typeNames{}}
	got, err := pgfunc.Helper(ctx, pgfunc.HelperJsonExpr, q.args())
	if err != nil {
		return nil, 0, err
	}
	st, err := pgfunc.Helper(ctx, pgfunc.HelperJsonStatus, nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return got, st.(int64), nil
}

// typeNames is a session that knows the name of a type that format_type is asked for.
type typeNames struct{ fakeSession }

func (*typeNames) FormatType(oid uint32, _ int32, _ bool) (string, error) {
	return map[uint32]string{pgoid.NAMEOID: "name"}[oid], nil
}

func jqErr(err error) string {
	if err == nil {
		return ""
	}
	pe, ok := err.(*pgerr.Error)
	if !ok {
		return err.Error()
	}
	s := pe.Code + " " + pe.Message
	if pe.Detail != "" {
		s += " | " + pe.Detail
	}
	return s
}

// TestJsonExprHelper: helper -69 gives what ExecEvalJsonExprPath gives (execExprInterp.c:4913) and the status that
// helper -70 reads, 0 for a value, 1 for an error and 2 for an empty result that a lazy behavior has to answer.
// The expected values are those of PostgreSQL 18.7.
func TestJsonExprHelper(t *testing.T) {
	txt, i4, jb, js, num := int64(pgoid.TEXTOID), int64(pgoid.INT4OID), int64(pgoid.JSONBOID), int64(pgoid.JSONOID), int64(pgoid.NUMERICOID)
	nullB, errB := jqBeh(jqNull, 0, nil), jqBeh(jqError, 0, nil)
	falseB, trueB := jqBeh(jqFalse, 0, int64(0)), jqBeh(jqTrue, 0, int64(1))
	exists := func(doc, path string, onError []pgtypes.Datum, passing ...pgtypes.Datum) jqCall {
		return jqCall{op: jqExists, ret: int64(pgoid.BOOLOID), typmod: -1, doc: doc, path: path, onError: onError, onEmpty: jqNoBeh, passing: passing}
	}
	value := func(doc, path string, coercion, ret, typmod int64, onError, onEmpty []pgtypes.Datum, passing ...pgtypes.Datum) jqCall {
		return jqCall{op: jqValue, omit: 1, coercion: coercion, ret: ret, typmod: typmod, doc: doc, path: path, onError: onError, onEmpty: onEmpty, passing: passing}
	}
	query := func(doc, path string, wrapper, omit, coercion, ret int64, onError, onEmpty []pgtypes.Datum) jqCall {
		return jqCall{op: jqQuery, wrapper: wrapper, omit: omit, coercion: coercion, ret: ret, typmod: -1, doc: doc, path: path, onError: onError, onEmpty: onEmpty}
	}
	for _, c := range []struct {
		name   string
		q      jqCall
		want   pgtypes.Datum
		status int64
		err    string
	}{
		// JSON_EXISTS
		{"exists true", exists(`{"a": 1}`, `$.a`, falseB), int64(1), 0, ""},
		{"exists false", exists(`{"a": 1}`, `$.b`, falseB), int64(0), 0, ""},
		{"exists error is the behavior", exists(`1`, `strict $.a`, falseB), int64(0), 0, ""},
		{"exists error true", exists(`1`, `strict $.a`, trueB), int64(1), 0, ""},
		{"exists error unknown", exists(`1`, `strict $.a`, jqBeh(jqUnknown, 0, nil)), nil, 0, ""},
		{"exists error raised", exists(`1`, `strict $.a`, errB), nil, 0, "2203A jsonpath member accessor can only be applied to an object"},
		{"exists lazy error", exists(`1`, `strict $.a`, jqBeh(jqFalse, jqLazy, nil)), nil, 1, ""},
		{"exists NULL document", jqCall{op: jqExists, ret: int64(pgoid.BOOLOID), typmod: -1, doc: nil, path: `$`, onError: errB, onEmpty: jqNoBeh}, nil, 0, ""},
		{"exists NULL path", jqCall{op: jqExists, ret: int64(pgoid.BOOLOID), typmod: -1, doc: `1`, path: nil, onError: errB, onEmpty: jqNoBeh}, nil, 0, ""},
		{"exists passing", exists(`{"a": 1}`, `$.a ? (@ == $x)`, errB, "x", i4, int64(1)), int64(1), 0, ""},
		{"exists passing no match", exists(`{"a": 1}`, `$.a ? (@ == $x)`, errB, "x", i4, int64(2)), int64(0), 0, ""},
		{"exists passing first wins", exists(`{"a": 1}`, `$.a ? (@ == $x)`, errB, "x", i4, int64(1), "x", i4, int64(2)), int64(1), 0, ""},
		{"exists passing out of order", exists(`2`, `$ ? (@ == $x)`, errB, "y", i4, int64(1), "x", i4, int64(2)), int64(1), 0, ""},
		{"exists passing long name before short", exists(`3`, `$ ? (@ == $x)`, errB, "z1", i4, int64(1), "x y", i4, int64(2), "x", i4, int64(3)), int64(1), 0, ""},
		{"exists passing json out of order", exists(`4`, `$ ? (@ == $x.b)`, errB, "z", js, `{"b": 1}`, "x", js, `{"b": 4, "a": 1}`), int64(1), 0, ""},
		// The id of .keyvalue() of an object in PASSING is its offset plus 10^10 times its place in PASSING (PostgreSQL 18.7).
		{"value keyvalue of a PASSING object", value(`1`, `$x.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "x", jb, `{"a": 1}`), "10000000000", 0, ""},
		{"value keyvalue of a nested PASSING object", value(`1`, `$x.a.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "x", jb, `{"a": {"b": 1}}`), "10000000016", 0, ""},
		{"value keyvalue of the second PASSING variable", value(`1`, `$y.a.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "x", i4, int64(1), "y", jb, `{"a": {"b": 1}}`), "20000000016", 0, ""},
		{"value keyvalue after a NULL and a text variable", value(`1`, `$z.a.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "x", i4, int64(1), "y", i4, nil, "w", txt, "text", "z", jb, `{"a": {"b": 1}}`), "40000000016", 0, ""},
		{"value keyvalue of the first of two variables of a name", value(`1`, `$x.a.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "x", jb, `{"a": {"b": 1}}`, "x", jb, `{"c": {"d": 1}}`), "10000000016", 0, ""},
		{"value keyvalue of a keyvalue of PASSING", value(`1`, `$x.keyvalue().value.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "n", i4, int64(1), "x", jb, `{"a": {"b": 1}}`), "30000000052", 0, ""},
		{"value keyvalue of the document", value(`{"a": {"b": 1}}`, `$.a.keyvalue().id`, jqCoerceNone, txt, -1, errB, nullB, "x", jb, `{"a": {"b": 1}}`), "16", 0, ""},
		{"exists passing NULL is null", exists(`{"a": null}`, `$.a ? (@ == $x)`, errB, "x", i4, nil), int64(1), 0, ""},
		{"exists passing text", exists(`{"a": "q"}`, `$.a ? (@ == $x)`, errB, "x", txt, "q"), int64(1), 0, ""},
		{"exists passing bool", exists(`{"a": true}`, `$.a ? (@ == $x)`, errB, "x", int64(pgoid.BOOLOID), int64(1)), int64(1), 0, ""},
		{"exists passing numeric", exists(`{"a": 1.5}`, `$.a ? (@ == $x)`, errB, "x", num, "1.50"), int64(1), 0, ""},
		{"exists passing jsonb", exists(`{"a": [1]}`, `$.a ? (@ == $x)`, errB, "x", jb, `[1]`), int64(1), 0, ""},
		{"exists passing json", exists(`{"a": 5}`, `$.a ? (@ == $x)`, errB, "x", js, ` 5 `), int64(1), 0, ""},
		{"exists passing missing", exists(`1`, `$ ? (@ == $x)`, errB), nil, 0, `42704 could not find jsonpath variable "x"`},
		{"exists passing missing is not an ON ERROR", exists(`1`, `$ ? (@ == $x)`, falseB), nil, 0, `42704 could not find jsonpath variable "x"`},
		{"exists passing unreferenced bad type", exists(`1`, `$`, errB, "x", int64(pgoid.NAMEOID), "q"), int64(1), 0, ""},
		{"exists passing bad type", exists(`1`, `$ ? (@ == $x)`, errB, "x", int64(pgoid.NAMEOID), "q"), nil, 0, "22023 could not convert value of type name to jsonpath"},
		{"exists passing bad type NULL", exists(`1`, `$ ? (@ == $x)`, errB, "x", int64(pgoid.NAMEOID), nil), int64(0), 0, ""},

		// A JSON_TABLE EXISTS column of another type than boolean: the integer takes the cast of the boolean, the other types
		// json_populate_type of the jsonb true or false, whose failure is a soft error that ON ERROR takes.
		{"exists as int", jqCall{op: jqExists, coercion: jqCoerceJSON, ret: i4, typmod: -1, doc: `{"a": 1}`, path: `$.a`, onError: falseB, onEmpty: jqNoBeh}, int64(1), 0, ""},
		{"exists as text", jqCall{op: jqExists, coercion: jqCoerceJSON, ret: txt, typmod: -1, doc: `{"a": 1}`, path: `$.b`, onError: falseB, onEmpty: jqNoBeh}, "false", 0, ""},
		{"exists as jsonb", jqCall{op: jqExists, coercion: jqCoerceJSON, ret: jb, typmod: -1, doc: `{"a": 1}`, path: `$.a`, onError: falseB, onEmpty: jqNoBeh}, "true", 0, ""},
		{"exists as numeric fails with ERROR ON ERROR", jqCall{op: jqExists, coercion: jqCoerceJSON, ret: num, typmod: -1, doc: `{"a": 1}`, path: `$.a`, onError: errB, onEmpty: jqNoBeh}, nil, 0, `22P02 invalid input syntax for type numeric: "true"`},

		{"exists as int[] is not an array", jqCall{op: jqExists, coercion: jqCoerceJSON, ret: int64(pgoid.INT4ARRAYOID), typmod: -1, doc: `{"a": 1}`, path: `$.a`, onError: errB, onEmpty: jqNoBeh}, nil, 0, "22P02 expected JSON array"},

		// JSON_VALUE
		{"value text", value(`{"a": "x"}`, `$.a`, jqCoerceNone, txt, -1, nullB, nullB), "x", 0, ""},
		{"value number", value(`{"a": 12.30}`, `$.a`, jqCoerceNone, txt, -1, nullB, nullB), "12.30", 0, ""},
		{"value bool is boolout", value(`true`, `$`, jqCoerceNone, txt, -1, nullB, nullB), "t", 0, ""},
		{"value JSON null", value(`{"a": null}`, `$.a`, jqCoerceNone, txt, -1, nullB, nullB), nil, 0, ""},
		{"value int", value(`{"a": "12"}`, `$.a`, jqCoerceIO, i4, -1, nullB, nullB), int64(12), 0, ""},
		{"value int of a bool is an error", value(`true`, `$`, jqCoerceIO, i4, -1, nullB, nullB), nil, 0, ""},
		{"value int of a bool, ERROR ON ERROR", value(`true`, `$`, jqCoerceIO, i4, -1, errB, nullB), nil, 0, `22P02 invalid input syntax for type integer: "t"`},
		{"value numeric typmod", value(`5`, `$`, jqCoerceIO, num, (3<<16|1)+4, nullB, nullB), "5.0", 0, ""},
		{"value numeric overflow, ERROR ON ERROR", value(`55`, `$`, jqCoerceIO, num, (1<<16)+4, errB, nullB), nil, 0, "22003 numeric field overflow | A field with precision 1, scale 0 must round to an absolute value less than 10^1."},
		{"value varchar too long is NULL", value(`55`, `$`, jqCoerceIO, int64(pgoid.VARCHAROID), 1+4, nullB, nullB), nil, 0, ""},
		{"value varchar too long, ERROR ON ERROR", value(`55`, `$`, jqCoerceIO, int64(pgoid.VARCHAROID), 1+4, errB, nullB), nil, 0, "22001 value too long for type character varying(1)"},
		{"value bool of 1", value(`1`, `$`, jqCoerceIO, int64(pgoid.BOOLOID), -1, nullB, nullB), int64(1), 0, ""},
		{"value bool of yes", value(`"yes"`, `$`, jqCoerceIO, int64(pgoid.BOOLOID), -1, nullB, nullB), int64(1), 0, ""},
		{"value bool of 12 is NULL", value(`12`, `$`, jqCoerceIO, int64(pgoid.BOOLOID), -1, nullB, nullB), nil, 0, ""},
		{"value json keeps quotes", value(`"x"`, `$`, jqCoerceIO, js, -1, nullB, nullB), `"x"`, 0, ""},
		{"value jsonb", value(`1.50`, `$`, jqCoerceIO, jb, -1, nullB, nullB), `1.50`, 0, ""},
		{"value empty is NULL", value(`{"a": 1}`, `$.b`, jqCoerceNone, txt, -1, nullB, nullB), nil, 0, ""},
		{"value empty, ON EMPTY value", value(`{"a": 1}`, `$.b`, jqCoerceNone, txt, -1, nullB, jqBeh(jqDefault, 0, "z")), "z", 0, ""},
		{"value empty, ON EMPTY lazy", value(`{"a": 1}`, `$.b`, jqCoerceNone, txt, -1, nullB, jqBeh(jqDefault, jqLazy, nil)), nil, 2, ""},
		{"value empty, ON EMPTY error", value(`{"a": 1}`, `$.b`, jqCoerceNone, txt, -1, nullB, errB), nil, 0, "22035 no SQL/JSON item found for specified path"},
		{"value empty, ON EMPTY error of a column", func() jqCall {
			q := value(`{"a": 1}`, `$.b`, jqCoerceNone, txt, -1, nullB, errB)
			q.column = "c"
			return q
		}(), nil, 0, `22035 no SQL/JSON item found for specified path of column "c"`},
		{"value many items, NULL ON ERROR", value(`[1, 2]`, `$[*]`, jqCoerceNone, txt, -1, nullB, nullB), nil, 0, ""},
		{"value many items, lazy ON ERROR", value(`[1, 2]`, `$[*]`, jqCoerceNone, txt, -1, jqBeh(jqDefault, jqLazy, nil), nullB), nil, 1, ""},
		{"value many items, ERROR ON ERROR", value(`[1, 2]`, `$[*]`, jqCoerceNone, txt, -1, errB, nullB), nil, 0, "22034 JSON path expression in JSON_VALUE must return single scalar item"},
		{"value many items of a column", func() jqCall {
			q := value(`[1, 2]`, `$[*]`, jqCoerceNone, txt, -1, errB, nullB)
			q.column = "c"
			return q
		}(), nil, 0, `22034 JSON path expression for column "c" must return single scalar item`},
		{"value not a scalar, ERROR ON ERROR", value(`{"a": [1]}`, `strict $.a`, jqCoerceNone, txt, -1, errB, nullB), nil, 0, "2203F JSON path expression in JSON_VALUE must return single scalar item"},
		{"value not a scalar, NULL ON ERROR", value(`{"a": [1]}`, `strict $.a`, jqCoerceNone, txt, -1, nullB, nullB), nil, 0, ""},
		{"value path error, DEFAULT ON ERROR", value(`1`, `strict $.a`, jqCoerceNone, txt, -1, jqBeh(jqDefault, 0, "d"), nullB), "d", 0, ""},
		{"value path error, ERROR ON ERROR", value(`1`, `strict $.a`, jqCoerceNone, txt, -1, errB, nullB), nil, 0, "2203A jsonpath member accessor can only be applied to an object"},
		{"value coercion error, DEFAULT ON ERROR", value(`"x"`, `$`, jqCoerceIO, i4, -1, jqBeh(jqDefault, 0, int64(7)), nullB), int64(7), 0, ""},
		{"value passing", value(`{"a": 1}`, `$.a + $y`, jqCoerceNone, txt, -1, errB, nullB, "y", int64(pgoid.FLOAT4OID), 1.5), "2.5", 0, ""},
		{"value passing int8", value(`{"a": 1}`, `$.a + $y`, jqCoerceIO, int64(pgoid.INT8OID), -1, errB, nullB, "y", int64(pgoid.INT8OID), int64(2)), int64(3), 0, ""},

		// JSON_QUERY
		{"query singleton", query(`{"a": [1]}`, `$.a[0]`, jqWrapUnspec, 0, jqCoerceNone, jb, nullB, nullB), "1", 0, ""},
		{"query object", query(`{"a": {"b": 1}}`, `$.a`, jqWrapUnspec, 0, jqCoerceNone, jb, nullB, nullB), `{"b": 1}`, 0, ""},
		{"query conditional wraps two", query(`[1, 2]`, `$[*]`, jqWrapConditional, 0, jqCoerceNone, jb, nullB, nullB), "[1, 2]", 0, ""},
		{"query conditional does not wrap one", query(`[1]`, `$[*]`, jqWrapConditional, 0, jqCoerceNone, jb, nullB, nullB), "1", 0, ""},
		{"query unconditional wraps one", query(`[1]`, `$[*]`, jqWrapUnconditional, 0, jqCoerceNone, jb, nullB, nullB), "[1]", 0, ""},
		{"query unconditional of nothing is empty", query(`[]`, `$[*]`, jqWrapUnconditional, 0, jqCoerceNone, jb, nullB, nullB), nil, 0, ""},
		{"query without wrapper, many items", query(`[1, 2]`, `$[*]`, jqWrapNone, 0, jqCoerceNone, jb, nullB, nullB), nil, 0, ""},
		{"query without wrapper, ERROR ON ERROR", query(`[1, 2]`, `$[*]`, jqWrapUnspec, 0, jqCoerceNone, jb, errB, nullB), nil, 0,
			"22034 JSON path expression in JSON_QUERY must return single item when no wrapper is requested"},
		{"query without wrapper of a column", func() jqCall {
			q := query(`[1, 2]`, `$[*]`, jqWrapUnspec, 0, jqCoerceNone, jb, errB, nullB)
			q.column = "c"
			return q
		}(), nil, 0, `22034 JSON path expression for column "c" must return single item when no wrapper is requested`},
		{"query empty array ON ERROR", query(`1`, `strict $.a`, jqWrapUnspec, 0, jqCoerceNone, jb, jqBeh(jqEmptyArray, jqCoerce, `[]`), nullB), "[]", 0, ""},
		{"query empty object ON EMPTY", query(`{}`, `$.a`, jqWrapUnspec, 0, jqCoerceNone, jb, nullB, jqBeh(jqEmptyObject, jqCoerce, `{}`)), "{}", 0, ""},
		{"query empty array ON ERROR as text", query(`1`, `strict $.a`, jqWrapUnspec, 0, jqCoerceJSON, txt, jqBeh(jqEmptyArray, jqCoerce, `[]`), nullB), "[]", 0, ""},
		{"query default ON EMPTY as int", query(`{"a": 1}`, `$.b`, jqWrapUnspec, 0, jqCoerceJSON, i4, nullB, jqBeh(jqDefault, 0, int64(7))), int64(7), 0, ""},
		{"query ON EMPTY coercion error is wrapped", query(`{"a": 1}`, `$.b`, jqWrapUnspec, 0, jqCoerceJSON, i4, nullB, jqBeh(jqEmptyArray, jqCoerce, `[]`)), nil, 0,
			"42804 could not coerce ON EMPTY expression (EMPTY ARRAY) to the RETURNING type | invalid input syntax for type integer: \"[]\""},
		{"query ON ERROR coercion error is wrapped", query(`1`, `strict $.a`, jqWrapUnspec, 0, jqCoerceJSON, i4, jqBeh(jqEmptyObject, jqCoerce, `{}`), nullB), nil, 0,
			"42804 could not coerce ON ERROR expression (EMPTY OBJECT) to the RETURNING type | invalid input syntax for type integer: \"{}\""},
		{"query ON EMPTY coercion error with ERROR ON ERROR is not wrapped", query(`{"a": 1}`, `$.b`, jqWrapUnspec, 0, jqCoerceJSON, i4, errB, jqBeh(jqEmptyArray, jqCoerce, `[]`)), nil, 0,
			"22P02 invalid input syntax for type integer: \"[]\""},
		{"query NULL behavior is coerced to NULL", query(`{}`, `$.a`, jqWrapUnspec, 0, jqCoerceJSON, i4, nullB, jqBeh(jqNull, jqCoerce, nil)), nil, 0, ""},
		{"query omit quotes of a string as text", query(`"a"`, `$`, jqWrapUnspec, 1, jqCoerceJSON, txt, nullB, nullB), "a", 0, ""},
		{"query keep quotes as text", query(`"a"`, `$`, jqWrapUnspec, 0, jqCoerceJSON, txt, nullB, nullB), `"a"`, 0, ""},
		{"query omit quotes as jsonb is NULL", query(`"a"`, `$`, jqWrapUnspec, 1, jqCoerceJSON, jb, nullB, nullB), nil, 0, ""},
		{"query omit quotes as jsonb, ERROR ON ERROR", query(`"a"`, `$`, jqWrapUnspec, 1, jqCoerceJSON, jb, errB, nullB), nil, 0,
			"22P02 invalid input syntax for type json | Token \"a\" is invalid."},
		{"query JSON null as text", query(`null`, `$`, jqWrapUnspec, 0, jqCoerceJSON, txt, nullB, nullB), "null", 0, ""},
		{"query JSON null as int is NULL", query(`null`, `$`, jqWrapUnspec, 0, jqCoerceJSON, i4, nullB, nullB), nil, 0, ""},
		{"query JSON null as json", query(`null`, `$`, jqWrapUnspec, 0, jqCoerceJSON, js, nullB, nullB), "null", 0, ""},
		{"query number as text", query(`12.30`, `$`, jqWrapUnspec, 0, jqCoerceJSON, txt, nullB, nullB), "12.30", 0, ""},
		{"query string as bytea", query(`"x"`, `$`, jqWrapUnspec, 0, jqCoerceJSON, int64(pgoid.BYTEAOID), nullB, nullB), []byte(`"x"`), 0, ""},
		{"query omit quotes as bytea", query(`"x"`, `$`, jqWrapUnspec, 1, jqCoerceJSON, int64(pgoid.BYTEAOID), nullB, nullB), []byte(`x`), 0, ""},
		{"query lazy ON EMPTY", query(`{}`, `$.a`, jqWrapUnspec, 0, jqCoerceNone, jb, nullB, jqBeh(jqDefault, jqLazy, nil)), nil, 2, ""},
		{"query ERROR ON EMPTY with a lazy ON ERROR", query(`{}`, `$.a`, jqWrapUnspec, 0, jqCoerceNone, jb, jqBeh(jqDefault, jqLazy, nil), errB), nil, 0, "22035 no SQL/JSON item found for specified path"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, status, err := jqRun(t, c.q)
			if e := jqErr(err); e != c.err {
				t.Fatalf("error %q, want %q", e, c.err)
			}
			if err != nil {
				return
			}
			if g, w := stringify(got), stringify(c.want); g != w {
				t.Errorf("got %s, want %s", g, w)
			}
			if status != c.status {
				t.Errorf("status %d, want %d", status, c.status)
			}
		})
	}
}

func stringify(d pgtypes.Datum) string {
	if d == nil {
		return "NULL"
	}
	return fmt.Sprintf("%T:%v", d, d)
}

// TestJsonBehaviorHelper: helper -71 coerces the value of a lazy ON ERROR or ON EMPTY expression as helper -69 does a
// constant one.
func TestJsonBehaviorHelper(t *testing.T) {
	i4, txt := int64(pgoid.INT4OID), int64(pgoid.TEXTOID)
	for _, c := range []struct {
		name string
		args []pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{"as text", []pgtypes.Datum{int64(1), int64(jqDefault), int64(1), txt, int64(-1), int64(0), `{"a": 1}`}, `{"a": 1}`, ""},
		{"a string omits its quotes", []pgtypes.Datum{int64(1), int64(jqDefault), int64(1), txt, int64(-1), int64(1), `"x"`}, "x", ""},
		{"NULL", []pgtypes.Datum{int64(1), int64(jqDefault), int64(1), i4, int64(-1), int64(0), nil}, nil, ""},
		{"ON ERROR", []pgtypes.Datum{int64(1), int64(jqDefault), int64(1), i4, int64(-1), int64(0), `[]`}, nil,
			`42804 could not coerce ON ERROR expression (DEFAULT) to the RETURNING type | invalid input syntax for type integer: "[]"`},
		{"ON EMPTY", []pgtypes.Datum{int64(2), int64(jqDefault), int64(1), i4, int64(-1), int64(0), `[]`}, nil,
			`42804 could not coerce ON EMPTY expression (DEFAULT) to the RETURNING type | invalid input syntax for type integer: "[]"`},
		{"ON EMPTY with ERROR ON ERROR", []pgtypes.Datum{int64(2), int64(jqDefault), int64(0), i4, int64(-1), int64(0), `[]`}, nil,
			`22P02 invalid input syntax for type integer: "[]"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := runHelper(t, pgfunc.HelperJsonBehavior, c.args)
			if e := jqErr(err); e != c.err {
				t.Fatalf("error %q, want %q", e, c.err)
			}
			if err == nil && stringify(got) != stringify(c.want) {
				t.Errorf("got %s, want %s", stringify(got), stringify(c.want))
			}
		})
	}
}

// TestJsonExprMemory: the items that JSON_QUERY wraps and the text that it makes count against the memory limit, and
// what the call reserved is given back.
func TestJsonExprMemory(t *testing.T) {
	doc := "[" + strings.Repeat(`"`+strings.Repeat("x", 100)+`", `, 99) + `"x"]`
	q := jqCall{op: jqQuery, wrapper: jqWrapUnconditional, ret: int64(pgoid.JSONBOID), typmod: -1, doc: doc, path: "$[*]", onError: jqBeh(jqError, 0, nil), onEmpty: jqNoBeh}
	mem := pgfunc.NewAccountant(1 << 10)
	if _, err := pgfunc.Helper(&pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}, pgfunc.HelperJsonExpr, q.args()); jqErr(err) != "53200 out of memory" {
		t.Fatalf("error %v, want out of memory", err)
	}
	mem = pgfunc.NewAccountant(1 << 20)
	if _, err := pgfunc.Helper(&pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}, pgfunc.HelperJsonExpr, q.args()); err != nil {
		t.Fatal(err)
	}
	if err := mem.Reserve(1 << 20); err != nil {
		t.Errorf("the call still holds memory: %v", err)
	}
}
