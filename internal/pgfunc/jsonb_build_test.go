package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestJSONBAggMemory: jsonb_agg and jsonb_object_agg reserve what they collect, 53200 comes over the limit, and the
// accountant is back at 0 after Final.
func TestJSONBAggMemory(t *testing.T) {
	const limit = 1 << 16
	elem := strings.Repeat("x", 100)
	txt := int64(pgoid.TEXTOID)
	for _, c := range []struct {
		id   int
		step func(i int) []pgtypes.Datum
	}{
		{pgoid.F_JSONB_AGG, func(int) []pgtypes.Datum { return args(txt, elem) }},
		{pgoid.F_JSONB_OBJECT_AGG, func(i int) []pgtypes.Datum {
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

// TestJSONBBuildMemory: a scalar function that builds a tree reserves for it, 53200 comes when the document is too
// big for the limit, and nothing stays reserved after a call that fits.
func TestJSONBBuildMemory(t *testing.T) {
	const limit = 1 << 16
	txt := int64(pgoid.TEXTOID)
	f, _, ok := pgfunc.Lookup(pgoid.F_TO_JSONB)
	if !ok {
		t.Fatal("to_jsonb is not registered")
	}
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	if _, err := f(ctx, args(txt, strings.Repeat("x", 1000))); err != nil {
		t.Fatal(err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after the call: %v", err)
	}
	mem.Release(limit)
	_, err := f(ctx, args(txt, strings.Repeat("x", limit/2)))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
		t.Fatalf("a document of %d bytes: %v, want 53200", limit/2, err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after the failed call: %v", err)
	}
}

// TestJSONBAggValues: the text of the aggregates is canonical, with the last of equal keys kept.
func TestJSONBAggValues(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	txt := int64(pgoid.TEXTOID)
	for _, c := range []struct {
		id   int
		rows [][]pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{pgoid.F_JSONB_AGG, nil, nil, ""},
		{pgoid.F_JSONB_AGG, [][]pgtypes.Datum{args(txt, nil), args(txt, "a\"b")}, `[null, "a\"b"]`, ""},
		{pgoid.F_JSONB_AGG, [][]pgtypes.Datum{args(int64(pgoid.JSONBOID), `{"b": 1, "a": 2}`), args(int64(pgoid.JSONBOID), "1.50")}, `[{"a": 2, "b": 1}, 1.50]`, ""},
		{pgoid.F_JSONB_OBJECT_AGG, [][]pgtypes.Datum{args(txt, txt, "b", "1"), args(txt, txt, "a", "2"), args(txt, txt, "b", "3"), args(txt, txt, "aa", nil)},
			`{"a": "2", "b": "3", "aa": null}`, ""},
		{pgoid.F_JSONB_OBJECT_AGG, [][]pgtypes.Datum{args(txt, txt, nil, "x")}, nil, "22023 field name must not be null"},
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

// A NULL key is 22023 in jsonb_build_object (jsonb.c:1162), where json_build_object has 22004.
func TestJSONBBuildObjectNullKey(t *testing.T) {
	I := func(oid int) int64 { return int64(oid) }
	runCases(t, []fcase{
		{pgoid.F_JSONB_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), nil, I(pgoid.INT4OID), int64(1)), nil, "22023 argument 1: key must not be null"},
		{pgoid.F_JSONB_BUILD_OBJECT_ANY, args(I(pgoid.TEXTOID), "a", I(pgoid.INT4OID), int64(1), I(pgoid.TEXTOID), nil, I(pgoid.INT4OID), int64(2)), nil, "22023 argument 3: key must not be null"},
	})
}
