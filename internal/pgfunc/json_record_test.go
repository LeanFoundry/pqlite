package pgfunc_test

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// recordDatum is a record of the given columns, with a header as the rewriter writes it.
func recordDatum(t *testing.T, names []string, oids []uint32, vals ...pgtypes.Datum) []byte {
	t.Helper()
	b, err := pgtypes.AppendRecord(pgtypes.RecordHeader(names, oids), vals)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// HelperRow gives the record of its header and values, NULL fields included, and refuses a wrong count.
func TestHelperRow(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	h := pgtypes.RecordHeader([]string{"a", "b"}, []uint32{pgoid.INT4OID, pgoid.TEXTOID})
	got, err := pgfunc.Helper(ctx, pgfunc.HelperRow, args(h, nil, "x"))
	want := recordDatum(t, []string{"a", "b"}, []uint32{pgoid.INT4OID, pgoid.TEXTOID}, nil, "x")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("HelperRow = %#v, %v; want %#v", got, err, want)
	}
	if _, err := pgfunc.Helper(ctx, pgfunc.HelperRow, args(h, int64(1))); err == nil {
		t.Error("one value for two fields: no error")
	} else if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.InternalError {
		t.Errorf("one value for two fields: %v", err)
	}
}

// The expected texts are those of tests/golden/types/json/json_rows.out and json_rows2.out (recorded from 18.7).
func TestJSONRecord(t *testing.T) {
	I := func(oid uint32) pgtypes.Datum { return int64(oid) }
	doc := recordDatum(t, []string{"id", "t", "arr"}, []uint32{pgoid.INT4OID, pgoid.TEXTOID, pgoid.INT4ARRAYOID},
		int64(1), `he said "hi"`, arrayDatum(t, pgoid.INT4ARRAYOID, "{1,2}"))
	const docText = `{"id":1,"t":"he said \"hi\"","arr":[1,2]}`
	flags := recordDatum(t, []string{"id", "b", "n", "x"}, []uint32{pgoid.INT4OID, pgoid.BOOLOID, pgoid.TEXTOID, pgoid.INT4OID},
		int64(2), int64(0), nil, nil)
	nested := recordDatum(t, []string{"id", "sub"}, []uint32{pgoid.INT4OID, pgoid.RECORDOID},
		int64(1), recordDatum(t, []string{"inner_t"}, []uint32{pgoid.TEXTOID}, "a"))
	pretty := recordDatum(t, []string{"id", "t"}, []uint32{pgoid.INT4OID, pgoid.TEXTOID}, int64(1), "a")
	runCases(t, []fcase{
		{pgoid.F_ROW_TO_JSON_RECORD, args(doc), docText, ""},
		{pgoid.F_TO_JSON, args(I(pgoid.RECORDOID), doc), docText, ""},
		{pgoid.F_ROW_TO_JSON_RECORD, args(flags), `{"id":2,"b":false,"n":null,"x":null}`, ""},
		{pgoid.F_ROW_TO_JSON_RECORD, args(nested), `{"id":1,"sub":{"inner_t":"a"}}`, ""},
		{pgoid.F_ROW_TO_JSON_RECORD, args(nil), nil, ""},
		{pgoid.F_ROW_TO_JSON_RECORD_BOOL, args(pretty, int64(1)), "{\"id\":1,\n \"t\":\"a\"}", ""},
		{pgoid.F_ROW_TO_JSON_RECORD_BOOL, args(pretty, int64(0)), `{"id":1,"t":"a"}`, ""},
		// the line feeds are the outermost record's only
		{pgoid.F_ROW_TO_JSON_RECORD_BOOL, args(nested, int64(1)), "{\"id\":1,\n \"sub\":{\"inner_t\":\"a\"}}", ""},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), "r", I(pgoid.RECORDOID), pretty, I(pgoid.TEXTOID), "k", I(pgoid.INT4OID), int64(1)),
			`{"r" : {"id":1,"t":"a"}, "k" : 1}`, ""},
		{pgoid.F_JSON_BUILD_ARRAY_ANY, args(I(pgoid.RECORDOID), pretty), `[{"id":1,"t":"a"}]`, ""},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(I(pgoid.RECORDOID), pretty, I(pgoid.INT4OID), int64(1)), nil,
			"22023 key value must be scalar, not array, composite, or json"},
	})
}

// json_agg over records puts a newline and a space after each comma (json_rows2.out).
func TestJSONAggRecord(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	rec := int64(pgoid.RECORDOID)
	cols, oids := []string{"id", "n"}, []uint32{pgoid.INT4OID, pgoid.NUMERICOID}
	r1 := recordDatum(t, cols, oids, int64(1), "1.50")
	r2 := recordDatum(t, cols, oids, int64(2), nil)
	got, err := aggJSON(t, ctx, pgoid.F_JSON_AGG, args(rec, r1), args(rec, r2))
	if want := "[{\"id\":1,\"n\":1.50}, \n {\"id\":2,\"n\":null}]"; err != nil || got != want {
		t.Errorf("json_agg of two records = %#v, %v; want %#v", got, err, want)
	}
	got, err = aggJSON(t, ctx, pgoid.F_JSON_AGG)
	if err != nil || got != nil {
		t.Errorf("json_agg of no rows = %#v, %v; want NULL", got, err)
	}
	got, err = aggJSON(t, ctx, pgoid.F_JSON_OBJECT_AGG, args(int64(pgoid.INT4OID), rec, int64(1), r1), args(int64(pgoid.INT4OID), rec, int64(2), r2))
	if want := `{ "1" : {"id":1,"n":1.50}, "2" : {"id":2,"n":null} }`; err != nil || got != want {
		t.Errorf("json_object_agg of records = %#v, %v; want %#v", got, err, want)
	}
}
