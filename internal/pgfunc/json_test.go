package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func arrayDatum(t *testing.T, oid uint32, text string) pgtypes.Datum {
	t.Helper()
	ty, ok := pgtypes.Lookup(oid)
	if !ok {
		t.Fatalf("type %d", oid)
	}
	d, err := ty.In(text, -1, pgtypes.DefaultEnv())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The expected texts are those of tests/golden/types/json/json_basic.out (recorded from 18.7) and of json.c.
func TestJSONFunctions(t *testing.T) {
	intArr := arrayDatum(t, pgoid.INT4ARRAYOID, "{1,2}")
	emptyArr := arrayDatum(t, pgoid.INT4ARRAYOID, "{}")
	textArr := arrayDatum(t, pgoid.TEXTARRAYOID, "{a,NULL}")
	pairs := arrayDatum(t, pgoid.TEXTARRAYOID, "{a,1,b,2}")
	ks, vs := arrayDatum(t, pgoid.TEXTARRAYOID, "{a,b}"), arrayDatum(t, pgoid.TEXTARRAYOID, "{1,2}")
	ragged := arrayDatum(t, pgoid.TEXTARRAYOID, "{a,1,b}")
	nullKey := arrayDatum(t, pgoid.TEXTARRAYOID, "{NULL,1}")
	I := func(oid uint32) pgtypes.Datum { return int64(oid) }
	runCases(t, []fcase{
		{pgoid.F_TO_JSON, args(I(pgoid.TEXTOID), `he said "hi"`), `"he said \"hi\""`, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.TEXTOID), "tab\there\u0001"), `"tab\there\u0001"`, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.INT4OID), int64(-7)), "-7", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.BOOLOID), int64(1)), "true", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.BOOLOID), int64(0)), "false", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.NUMERICOID), "1.50"), "1.50", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.NUMERICOID), "NaN"), `"NaN"`, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.FLOAT8OID), 1.5), "1.5", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.FLOAT8OID), int64(2)), "2", ""}, // an integer that stands for a float
		{pgoid.F_TO_JSON, args(I(pgoid.FLOAT8OID), "NaN"), `"NaN"`, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.JSONOID), `{"x":1}`), `{"x":1}`, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.JSONBOID), `{"a": 1, "b": [2.0]}`), `{"a": 1, "b": [2.0]}`, ""}, // jsonb_out as it is
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), "k", I(pgoid.JSONBOID), `{"a": 1}`), `{"k" : {"a": 1}}`, ""},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.JSONBOID), `{"a": 1}`, I(pgoid.INT4OID), int64(1)), nil, "22023 key value must be scalar, not array, composite, or json"},
		{pgoid.F_TO_JSON, args(I(pgoid.INT4ARRAYOID), intArr), "[1,2]", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.INT4ARRAYOID), emptyArr), "[]", ""},
		{pgoid.F_TO_JSON, args(I(pgoid.TEXTARRAYOID), textArr), `["a",null]`, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.TEXTOID), nil), nil, ""}, // strict: NULL in, NULL out

		{pgoid.F_JSON_BUILD_OBJECT_, nil, "{}", ""},
		{pgoid.F_JSON_BUILD_ARRAY_, nil, "[]", ""},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), "id", I(pgoid.INT4OID), int64(1), I(pgoid.TEXTOID), "n", I(pgoid.NUMERICOID), nil),
			`{"id" : 1, "n" : null}`, ""},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.INT4OID), int64(5), I(pgoid.BOOLOID), int64(1)), `{"5" : true}`, ""},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), nil, I(pgoid.INT4OID), int64(1)), nil, "22004 null value not allowed for object key"},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), "k"), nil, "22023 argument list must have even number of elements"},
		{pgoid.F_JSON_BUILD_ARRAY_ANY, args(I(pgoid.INT4OID), int64(1), I(pgoid.TEXTOID), "a\"", I(pgoid.TEXTOID), nil, I(pgoid.INT4ARRAYOID), intArr),
			`[1, "a\"", null, [1,2]]`, ""},

		{pgoid.F_JSON_OBJECT__TEXT, args(pairs), `{"a" : "1", "b" : "2"}`, ""},
		{pgoid.F_JSON_OBJECT__TEXT__TEXT, args(ks, vs), `{"a" : "1", "b" : "2"}`, ""},
		{pgoid.F_JSON_OBJECT__TEXT, args(ragged), nil, "2202E array must have even number of elements"},
		{pgoid.F_JSON_OBJECT__TEXT, args(nullKey), nil, "22004 null value not allowed for object key"},

		{pgoid.F_JSON_OBJECT_FIELD, args(`{"a": 1, "a": 2}`, "a"), "2", ""},
		{pgoid.F_JSON_OBJECT_FIELD_TEXT, args(`{"a": "x\ty"}`, "a"), "x\ty", ""},
		{pgoid.F_JSON_OBJECT_FIELD_TEXT, args(`{"a": null}`, "a"), nil, ""},
		{pgoid.F_JSON_OBJECT_FIELD, args(`[1]`, "a"), nil, ""},
		{pgoid.F_JSON_ARRAY_ELEMENT, args(`[1, [2]]`, int64(1)), "[2]", ""},
		{pgoid.F_JSON_ARRAY_ELEMENT_TEXT, args(`[1, "a"]`, int64(-1)), "a", ""},
		{pgoid.F_JSON_ARRAY_ELEMENT, args(`{"a":1}`, int64(0)), nil, ""},
		{pgoid.F_JSON_ARRAY_LENGTH, args(`[1,[2,3],{}]`), int64(3), ""},
		{pgoid.F_JSON_ARRAY_LENGTH, args(`{}`), nil, "22023 cannot get array length of a non-array"},
		{pgoid.F_JSON_TYPEOF, args(` {"a":1}`), "object", ""},
		{pgoid.F_JSON_TYPEOF, args(`null`), "null", ""},
		{pgoid.F_JSON_STRIP_NULLS, args(`{"a":null,"b":[null,{"c":null}]}`, int64(0)), `{"b":[null,{}]}`, ""},
		{pgoid.F_JSON_STRIP_NULLS, args(`{"a":null,"b":[null,{"c":null}]}`, int64(1)), `{"b":[{}]}`, ""},
	})
}

// aggJSON feeds the rows (each the arguments of one Step) to the aggregate and returns Value; nil for no row.
func aggJSON(t *testing.T, ctx *pgfunc.Ctx, id int, rows ...[]pgtypes.Datum) (pgtypes.Datum, error) {
	t.Helper()
	mk, ok := pgfunc.LookupAgg(int64(id))
	if !ok {
		t.Fatalf("aggregate %d is not registered", id)
	}
	a := mk()
	defer a.Final(ctx)
	for _, r := range rows {
		if err := a.Step(ctx, r); err != nil {
			return nil, err
		}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return a.Value(ctx)
}

func TestJSONAgg(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	txt, num, intArr := int64(pgoid.TEXTOID), int64(pgoid.NUMERICOID), int64(pgoid.INT4ARRAYOID)
	arr := func(s string) pgtypes.Datum { return arrayDatum(t, pgoid.INT4ARRAYOID, s) }
	for _, c := range []struct {
		id   int
		rows [][]pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{pgoid.F_JSON_AGG, nil, nil, ""},
		{pgoid.F_JSON_AGG, [][]pgtypes.Datum{args(txt, nil), args(txt, "a\"b"), args(txt, nil)}, `[null, "a\"b", null]`, ""},
		{pgoid.F_JSON_AGG_STRICT, [][]pgtypes.Datum{args(txt, nil), args(txt, "a"), args(txt, nil)}, `["a"]`, ""},
		{pgoid.F_JSON_AGG_STRICT, [][]pgtypes.Datum{args(txt, nil)}, "[]", ""},
		{pgoid.F_JSON_AGG, [][]pgtypes.Datum{args(num, "1.50"), args(num, "-2.00")}, "[1.50, -2.00]", ""},
		// a structured value that is not the first follows a newline and a space (json_agg_transfn_worker)
		{pgoid.F_JSON_AGG, [][]pgtypes.Datum{args(intArr, arr("{1,2}")), args(intArr, arr("{3}"))}, "[[1,2], \n [3]]", ""},
		{pgoid.F_JSON_OBJECT_AGG, nil, nil, ""},
		{pgoid.F_JSON_OBJECT_AGG, [][]pgtypes.Datum{args(int64(pgoid.INT4OID), txt, int64(3), nil), args(int64(pgoid.INT4OID), txt, int64(1), "x\ty")},
			"{ \"3\" : null, \"1\" : \"x\\ty\" }", ""},
		{pgoid.F_JSON_OBJECT_AGG_STRICT, [][]pgtypes.Datum{args(txt, txt, "a", nil), args(txt, txt, "b", "y")}, `{ "b" : "y" }`, ""},
		{pgoid.F_JSON_OBJECT_AGG, [][]pgtypes.Datum{args(txt, txt, "a", "x"), args(txt, txt, "a", "y")}, `{ "a" : "x", "a" : "y" }`, ""},
		{pgoid.F_JSON_OBJECT_AGG_UNIQUE, [][]pgtypes.Datum{args(txt, txt, "a", "x"), args(txt, txt, "a", "y")}, nil, `22030 duplicate JSON object key value: "a"`},
		{pgoid.F_JSON_OBJECT_AGG, [][]pgtypes.Datum{args(txt, txt, nil, "x")}, nil, "22004 null value not allowed for object key"},
	} {
		got, err := aggJSON(t, ctx, c.id, c.rows...)
		if c.err != "" {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
				t.Errorf("aggregate %d: %v, %v; want error %q", c.id, got, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("aggregate %d: %#v, %v; want %#v", c.id, got, err, c.want)
		}
	}
}

// TestJSONAggMemory: json_agg and json_object_agg reserve what they collect, as array_agg does, and give it back.
func TestJSONAggMemory(t *testing.T) {
	const limit = 1 << 16
	elem := strings.Repeat("x", 100)
	txt := int64(pgoid.TEXTOID)
	for _, c := range []struct {
		id   int
		step func(i int) []pgtypes.Datum
	}{
		{pgoid.F_JSON_AGG, func(int) []pgtypes.Datum { return args(txt, elem) }},
		{pgoid.F_JSON_OBJECT_AGG, func(i int) []pgtypes.Datum { return args(txt, txt, "k", elem) }},
		{pgoid.F_JSON_OBJECT_AGG_UNIQUE, func(i int) []pgtypes.Datum {
			return args(txt, txt, string(rune('A'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)), elem)
		}},
	} {
		mem := pgfunc.NewAccountant(limit)
		ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
		mk, _ := pgfunc.LookupAgg(int64(c.id))
		a := mk()
		var err error
		rows := 0
		for ; err == nil && rows < 10000; rows++ {
			err = a.Step(ctx, c.step(rows))
		}
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
			t.Fatalf("aggregate %d after %d rows of 100 bytes: %v, want 53200", c.id, rows, err)
		}
		a.Value(ctx) // the cleanup after an error calls it
		a.Final(ctx)
		if err := mem.Reserve(limit); err != nil {
			t.Errorf("aggregate %d: memory is still reserved after Final: %v", c.id, err)
		}
	}
}
