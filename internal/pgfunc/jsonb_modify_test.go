package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected texts and errors are those of tests/golden/types/json/jsonb_modify.out (recorded from 18.7).
func TestJSONBModify(t *testing.T) {
	text := func(s string) pgtypes.Datum { return arrayDatum(t, pgoid.TEXTARRAYOID, s) }
	runCases(t, []fcase{
		{pgoid.F_JSONB_CONCAT, args(`{"a": 1}`, `{"b": 2}`), `{"a": 1, "b": 2}`, ""},
		{pgoid.F_JSONB_CONCAT, args(`1`, `{"a": 1}`), `[1, {"a": 1}]`, ""},
		{pgoid.F_JSONB_DELETE_JSONB_TEXT, args(`{"a": 1, "b": 2}`, "b"), `{"a": 1}`, ""},
		{pgoid.F_JSONB_DELETE_JSONB_TEXT, args(`"a"`, "a"), nil, "22023 cannot delete from scalar"},
		// the NULL elements of the keys are skipped
		{pgoid.F_JSONB_DELETE_JSONB__TEXT, args(`{"a": 1, "b": 2}`, text("{a,NULL}")), `{"b": 2}`, ""},
		{pgoid.F_JSONB_DELETE_JSONB__TEXT, args(`{"a": 1}`, text("{}")), `{"a": 1}`, ""},
		{pgoid.F_JSONB_DELETE_JSONB__TEXT, args(`{"a": 1}`, text("{{a},{b}}")), nil, "2202E wrong number of array subscripts"},
		// the dimensions are checked before the document
		{pgoid.F_JSONB_DELETE_JSONB__TEXT, args(`"a"`, text("{{a},{b}}")), nil, "2202E wrong number of array subscripts"},
		{pgoid.F_JSONB_DELETE_JSONB__TEXT, args(`"a"`, text("{a}")), nil, "22023 cannot delete from scalar"},
		{pgoid.F_JSONB_DELETE_JSONB_INT4, args(`[1, 2, 3]`, int64(-1)), `[1, 2]`, ""},
		{pgoid.F_JSONB_DELETE_JSONB_INT4, args(`{"a": 1}`, int64(1)), nil, "22023 cannot delete from object using integer index"},
		{pgoid.F_JSONB_STRIP_NULLS, args(`{"a": null, "b": [null, 1]}`, int64(0)), `{"b": [null, 1]}`, ""},
		{pgoid.F_JSONB_STRIP_NULLS, args(`{"a": null, "b": [null, 1]}`, int64(1)), `{"b": [1]}`, ""},
		{pgoid.F_JSONB_PRETTY, args(`{"a": [1]}`), "{\n    \"a\": [\n        1\n    ]\n}", ""},
	})
}

// TestJSONBModifyMemory: a function that builds a tree reserves 4 bytes for each byte of the document, 53200 comes
// when that passes the limit, and nothing stays reserved after the call.
func TestJSONBModifyMemory(t *testing.T) {
	const limit = 1 << 16
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	small := `["` + strings.Repeat("x", 1000) + `"]`
	got, ok, err := ctx.Call(pgoid.F_JSONB_PRETTY, 0, args(small))
	if !ok || err != nil || got == nil {
		t.Fatalf("jsonb_pretty of %d bytes: %v, %v, %v", len(small), got, ok, err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after the call: %v", err)
	}
	mem.Release(limit)
	big := `["` + strings.Repeat("x", limit/2) + `"]`
	if _, _, err := ctx.Call(pgoid.F_JSONB_PRETTY, 0, args(big)); err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Errorf("jsonb_pretty of %d bytes: %v, want 53200", len(big), err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after the failed call: %v", err)
	}
}
