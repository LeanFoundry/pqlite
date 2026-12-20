package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// ctor and is are the arguments of helpers -67 and -68.
func ctor(kind, absent, unique, jsonb int64, typesAndValues ...pgtypes.Datum) []pgtypes.Datum {
	return append([]pgtypes.Datum{kind, absent, unique, jsonb}, typesAndValues...)
}

func runHelper(t *testing.T, id int64, a []pgtypes.Datum) (pgtypes.Datum, error) {
	t.Helper()
	return pgfunc.Helper(&pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}, id, a)
}

// TestJsonCtorHelper: helper -67 gives what json_build_object_worker and the others give (json.c:1371, jsonb.c:1136):
// the text of json as written, the canonical text of jsonb, and the skipped pairs and the keys that are checked.
func TestJsonCtorHelper(t *testing.T) {
	const object, array, parse, scalar = 1, 2, 5, 6
	txt, i4, jb := int64(pgoid.TEXTOID), int64(pgoid.INT4OID), int64(pgoid.JSONBOID)
	for _, c := range []struct {
		name string
		args []pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{"object", ctor(object, 0, 0, 0, txt, "a", i4, int64(1), txt, "b", txt, nil), `{"a" : 1, "b" : null}`, ""},
		{"object absent", ctor(object, 1, 0, 0, txt, "a", i4, int64(1), txt, "b", txt, nil), `{"a" : 1}`, ""},
		{"object empty", ctor(object, 0, 0, 0), `{}`, ""},
		{"object unique", ctor(object, 0, 1, 0, txt, "a", i4, int64(1), txt, "b", i4, int64(2)), `{"a" : 1, "b" : 2}`, ""},
		{"object not unique", ctor(object, 0, 0, 0, txt, "a", i4, int64(1), txt, "a", i4, int64(2)), `{"a" : 1, "a" : 2}`, ""},
		{"object duplicate", ctor(object, 0, 1, 0, txt, "a", i4, int64(1), txt, "a", i4, int64(2)), nil, `22030 duplicate JSON object key value: "a"`},
		{"object duplicate of a skipped pair", ctor(object, 1, 1, 0, txt, "a", txt, nil, txt, "a", i4, int64(2)), nil, `22030 duplicate JSON object key value: "a"`},
		{"object skipped pair, no duplicate", ctor(object, 1, 1, 0, txt, "a", txt, nil, txt, "b", i4, int64(2)), `{"b" : 2}`, ""},
		{"object null key", ctor(object, 0, 0, 0, txt, nil, i4, int64(1)), nil, "22004 null value not allowed for object key"},
		{"object number key", ctor(object, 0, 0, 0, i4, int64(1), i4, int64(2)), `{"1" : 2}`, ""},
		{"jsonb object", ctor(object, 0, 0, 1, txt, "b", i4, int64(1), txt, "a", i4, int64(2)), `{"a": 2, "b": 1}`, ""},
		{"jsonb object absent", ctor(object, 1, 0, 1, txt, "b", txt, nil, txt, "a", i4, int64(2)), `{"a": 2}`, ""},
		{"jsonb object last wins", ctor(object, 0, 0, 1, txt, "a", i4, int64(1), txt, "a", i4, int64(2)), `{"a": 2}`, ""},
		{"jsonb object duplicate", ctor(object, 0, 1, 1, txt, "a", i4, int64(1), txt, "a", i4, int64(2)), nil, "22030 duplicate JSON object key value"},
		{"jsonb object duplicate of a skipped pair", ctor(object, 1, 1, 1, txt, "a", txt, nil, txt, "a", i4, int64(2)), nil, "22030 duplicate JSON object key value"},
		{"jsonb object null key", ctor(object, 0, 0, 1, i4, int64(1), i4, int64(1), txt, nil, i4, int64(1)), nil, "22023 argument 3: key must not be null"},
		{"jsonb object absent drops a JSON null", ctor(object, 1, 0, 1, txt, "a", jb, `null`, txt, "b", i4, int64(1)), `{"b": 1}`, ""},
		{"jsonb object absent drops a JSON null of text FORMAT JSON", ctor(object, 1, 0, 1, txt, "a", int64(pgoid.JSONOID), `null`), `{}`, ""},
		{"jsonb object absent drops a JSON null, unique", ctor(object, 1, 1, 1, txt, "a", jb, `null`, txt, "b", i4, int64(1)), `{"b": 1}`, ""},
		{"jsonb object absent keeps a JSON null below the top", ctor(object, 1, 0, 1, txt, "a", jb, `{"x": null}`), `{"a": {"x": null}}`, ""},
		{"jsonb object keeps a JSON null", ctor(object, 0, 0, 1, txt, "a", jb, `null`), `{"a": null}`, ""},
		{"jsonb object absent, a later null of a repeated key goes first", ctor(object, 1, 0, 1, txt, "a", i4, int64(1), txt, "b", i4, int64(2), txt, "b", jb, `null`), `{"a": 1, "b": 2}`, ""},
		{"jsonb object absent, a later value of a repeated key wins", ctor(object, 1, 0, 1, txt, "b", jb, `null`, txt, "b", i4, int64(2)), `{"b": 2}`, ""},
		{"jsonb object null key after a duplicate", ctor(object, 0, 1, 1, txt, "a", i4, int64(1), txt, "a", i4, int64(2), txt, nil, i4, int64(3)), nil, "22023 argument 5: key must not be null"},
		{"jsonb object nested keeps duplicates", ctor(object, 0, 1, 1, txt, "a", jb, `{"x": 1}`), `{"a": {"x": 1}}`, ""},
		{"array", ctor(array, 0, 0, 0, i4, int64(1), txt, nil, txt, "x"), `[1, null, "x"]`, ""},
		{"array absent", ctor(array, 1, 0, 0, i4, int64(1), txt, nil, txt, "x"), `[1, "x"]`, ""},
		{"array empty", ctor(array, 0, 0, 0), `[]`, ""},
		{"jsonb array", ctor(array, 0, 0, 1, jb, `{"b": 1, "a": 2}`, txt, nil), `[{"a": 2, "b": 1}, null]`, ""},
		{"jsonb array absent", ctor(array, 1, 0, 1, i4, int64(1), txt, nil), `[1]`, ""},
		{"scalar", ctor(scalar, 0, 0, 0, i4, int64(5)), `5`, ""},
		{"scalar text", ctor(scalar, 0, 0, 0, txt, `a"b`), `"a\"b"`, ""},
		{"scalar null", ctor(scalar, 0, 0, 0, i4, nil), nil, ""},
		{"jsonb scalar", ctor(scalar, 0, 0, 1, txt, "x"), `"x"`, ""},
		{"parse unique", ctor(parse, 0, 1, 0, txt, ` {"a": 1, "b": {"a": 2}} `), ` {"a": 1, "b": {"a": 2}} `, ""},
		{"parse duplicate", ctor(parse, 0, 1, 0, txt, `{"a": 1, "a": 2}`), nil, "22030 duplicate JSON object key value"},
		{"parse nested duplicate", ctor(parse, 0, 1, 0, txt, `[{"a": 1, "a": 2}]`), nil, "22030 duplicate JSON object key value"},
		{"parse invalid", ctor(parse, 0, 1, 0, txt, `{"a": `), nil, "22P02 invalid input syntax for type json"},
		{"jsonb parse unique", ctor(parse, 0, 1, 1, txt, `{"b": 1, "a": 2}`), `{"a": 2, "b": 1}`, ""},
		{"jsonb parse duplicate", ctor(parse, 0, 1, 1, txt, `{"a": 1, "a": 2}`), nil, "22030 duplicate JSON object key value"},
		{"parse null", ctor(parse, 0, 1, 0, txt, nil), nil, ""},
	} {
		got, err := runHelper(t, pgfunc.HelperJsonCtor, c.args)
		if c.err != "" {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
				t.Errorf("%s: %v, %v; want error %q", c.name, got, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}
}

// TestJsonIsHelper: helper -68 is ExecEvalJsonIsPredicate (execExprInterp.c:4806): the first token for the kind, a full
// read for a text and for unique keys, the root for a jsonb, and NULL for NULL.
func TestJsonIsHelper(t *testing.T) {
	const any, object, array, scalar = 0, 1, 2, 3
	txt, js, jb := int64(pgoid.TEXTOID), int64(pgoid.JSONOID), int64(pgoid.JSONBOID)
	for _, c := range []struct {
		item, unique, typ int64
		val               pgtypes.Datum
		want              pgtypes.Datum
	}{
		{any, 0, txt, `{"a": 1}`, int64(1)},
		{any, 0, txt, `{"a": `, int64(0)},
		{any, 0, txt, ``, int64(0)},
		{object, 0, txt, ` {"a": 1}`, int64(1)},
		{object, 0, txt, `[1]`, int64(0)},
		{array, 0, txt, `[1]`, int64(1)},
		{array, 0, txt, `[1`, int64(0)},
		{scalar, 0, txt, `"x"`, int64(1)},
		{scalar, 0, txt, `1`, int64(1)},
		{scalar, 0, txt, `null`, int64(1)},
		{scalar, 0, txt, `{}`, int64(0)},
		{scalar, 0, txt, `nul`, int64(0)},
		{any, 1, txt, `{"a": 1, "a": 2}`, int64(0)},
		{any, 1, txt, `{"a": {"a": 1}}`, int64(1)},
		{object, 1, txt, `{"a": 1, "a": 2}`, int64(0)},
		{any, 0, txt, `{"a": 1, "a": 2}`, int64(1)},
		{any, 0, js, `{"a": 1, "a": 2}`, int64(1)},
		{any, 1, js, `{"a": 1, "a": 2}`, int64(0)},
		{object, 0, js, `[1]`, int64(0)},
		{any, 0, jb, `[1]`, int64(1)},
		{object, 0, jb, `{"a": 1}`, int64(1)},
		{object, 0, jb, `[1]`, int64(0)},
		{array, 0, jb, `[1]`, int64(1)},
		{array, 0, jb, `1`, int64(0)},
		{scalar, 0, jb, `1`, int64(1)},
		{scalar, 0, jb, `{}`, int64(0)},
		{object, 1, jb, `{"a": 1}`, int64(1)},
		{any, 0, txt, nil, nil},
		{any, 0, jb, nil, nil},
	} {
		got, err := runHelper(t, pgfunc.HelperJsonIs, args(c.item, c.unique, c.typ, c.val))
		if err != nil || got != c.want {
			t.Errorf("item %d unique %d type %d %q: %#v, %v; want %#v", c.item, c.unique, c.typ, c.val, got, err, c.want)
		}
	}
}

// TestJSONBStrictAggs: jsonb_agg_strict leaves NULL out, and the strict and unique variants of jsonb_object_agg do what
// those of json_object_agg do (jsonb.c:1512, :1696); a repeated key is an error also for a pair that is left out.
func TestJSONBStrictAggs(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	txt, jb := int64(pgoid.TEXTOID), int64(pgoid.JSONBOID)
	for _, c := range []struct {
		name string
		id   int
		rows [][]pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{"agg strict", pgoid.F_JSONB_AGG_STRICT, [][]pgtypes.Datum{args(txt, "a"), args(txt, nil), args(txt, "b")}, `["a", "b"]`, ""},
		{"agg strict of nulls", pgoid.F_JSONB_AGG_STRICT, [][]pgtypes.Datum{args(txt, nil)}, `[]`, ""},
		{"object strict", pgoid.F_JSONB_OBJECT_AGG_STRICT, [][]pgtypes.Datum{args(txt, txt, "a", "1"), args(txt, txt, "b", nil), args(txt, txt, "a", "2")}, `{"a": "2"}`, ""},
		{"object strict of nulls", pgoid.F_JSONB_OBJECT_AGG_STRICT, [][]pgtypes.Datum{args(txt, txt, "a", nil)}, `{}`, ""},
		{"object strict null key", pgoid.F_JSONB_OBJECT_AGG_STRICT, [][]pgtypes.Datum{args(txt, txt, nil, nil)}, nil, "22023 field name must not be null"},
		{"object unique", pgoid.F_JSONB_OBJECT_AGG_UNIQUE, [][]pgtypes.Datum{args(txt, txt, "b", "1"), args(txt, txt, "a", nil)}, `{"a": null, "b": "1"}`, ""},
		{"object unique duplicate", pgoid.F_JSONB_OBJECT_AGG_UNIQUE, [][]pgtypes.Datum{args(txt, txt, "a", "1"), args(txt, txt, "a", "2")}, nil, "22030 duplicate JSON object key value"},
		{"object unique strict", pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT, [][]pgtypes.Datum{args(txt, txt, "a", "1"), args(txt, txt, "b", nil)}, `{"a": "1"}`, ""},
		{"object strict drops a JSON null", pgoid.F_JSONB_OBJECT_AGG_STRICT, [][]pgtypes.Datum{args(txt, jb, "a", "null"), args(txt, jb, "b", "1")}, `{"b": 1}`, ""},
		{"object unique strict drops a JSON null", pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT, [][]pgtypes.Datum{args(txt, jb, "a", "null"), args(txt, jb, "b", "1")}, `{"b": 1}`, ""},
		{"object keeps a JSON null", pgoid.F_JSONB_OBJECT_AGG, [][]pgtypes.Datum{args(txt, jb, "a", "null"), args(txt, jb, "b", "1")}, `{"a": null, "b": 1}`, ""},
		{"object unique null key after a duplicate", pgoid.F_JSONB_OBJECT_AGG_UNIQUE, [][]pgtypes.Datum{args(txt, txt, "a", "1"), args(txt, txt, "a", "2"), args(txt, txt, nil, "3")}, nil, "22023 field name must not be null"},
		{"object unique strict duplicate of a skipped pair", pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT, [][]pgtypes.Datum{args(txt, txt, "a", nil), args(txt, txt, "a", "2")}, nil, "22030 duplicate JSON object key value"},
	} {
		got, err := aggJSON(t, ctx, c.id, c.rows...)
		if c.err != "" {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
				t.Errorf("%s: %v, %v; want error %q", c.name, got, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}
}

// TestConvertToFrom: convert_to and convert_from for the encoding of the database, with PostgreSQL's errors for a name
// it does not know (mbutils.c:570).
func TestConvertToFrom(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_CONVERT_TO, args("é{}", "UTF8"), []byte("é{}"), ""},
		{pgoid.F_CONVERT_TO, args("x", "utf-8"), []byte("x"), ""},
		{pgoid.F_CONVERT_TO, args("x", "UNICODE"), []byte("x"), ""},
		{pgoid.F_CONVERT_TO, args("x", "UTF16"), nil, `22023 invalid destination encoding name "UTF16"`},
		{pgoid.F_CONVERT_TO, args("x", "LATIN1"), nil, `0A000 conversion with encoding "LATIN1" is not supported in pqlite yet`},
		{pgoid.F_CONVERT_FROM, args([]byte("é{}"), "UTF8"), "é{}", ""},
		{pgoid.F_CONVERT_FROM, args([]byte("x"), "UTF16"), nil, `22023 invalid source encoding name "UTF16"`},
		{pgoid.F_CONVERT_FROM, args([]byte{0xff}, "UTF8"), nil, `22021 invalid byte sequence for encoding "UTF8": 0xff`},
	})
}
