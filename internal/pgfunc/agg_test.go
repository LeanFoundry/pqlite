package pgfunc_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// aggValue feeds one group of rows to the aggregate with the given OID and returns its Value.
func aggValue(t *testing.T, oid int32, rows ...pgtypes.Datum) pgtypes.Datum {
	t.Helper()
	mk, ok := pgfunc.LookupAgg(int64(oid))
	if !ok {
		t.Fatalf("aggregate %d: not registered", oid)
	}
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	a := mk()
	for _, r := range rows {
		if err := a.Step(ctx, args(r)); err != nil {
			t.Fatalf("aggregate %d Step(%v): %v", oid, r, err)
		}
	}
	got, err := a.Value(ctx)
	if err != nil {
		t.Fatalf("aggregate %d Value: %v", oid, err)
	}
	return got
}

func TestIntAggs(t *testing.T) {
	// sum(int4) is int4_sum (numeric.c:6714) into an int8: the first non-NULL value starts the
	// sum, later NULL values leave it, and no non-NULL value gives NULL.
	i := func(v int64) pgtypes.Datum { return v }
	for _, c := range []struct {
		rows []pgtypes.Datum
		want pgtypes.Datum
	}{
		{[]pgtypes.Datum{i(1), i(2), i(5)}, int64(8)},
		{[]pgtypes.Datum{nil, i(1), nil, i(2)}, int64(3)},
		{[]pgtypes.Datum{i(0)}, int64(0)},
		{[]pgtypes.Datum{nil, nil}, nil},
		{[]pgtypes.Datum{i(maxI4), i(maxI4)}, int64(2 * maxI4)}, // int8: no int4 overflow
		{[]pgtypes.Datum{i(minI4), i(minI4), i(-1)}, int64(2*minI4 - 1)},
		{[]pgtypes.Datum{i(5), i(-5)}, int64(0)},
	} {
		if got := aggValue(t, pgoid.F_SUM_INT4, c.rows...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("sum(int4) over %v = %#v; want %#v", c.rows, got, c.want)
		}
	}
}

func TestBoolAggs(t *testing.T) {
	// bool_and and bool_or run booland_statefunc and boolor_statefunc (bool.c:300, 312) from a NULL
	// state: the first non-NULL value is the state, NULL values are skipped, and no non-NULL value
	// gives NULL.
	t1, f0 := pgtypes.Datum(int64(1)), pgtypes.Datum(int64(0))
	for _, c := range []struct {
		rows     []pgtypes.Datum
		and, or_ pgtypes.Datum
	}{
		{[]pgtypes.Datum{t1}, int64(1), int64(1)},
		{[]pgtypes.Datum{f0}, int64(0), int64(0)},
		{[]pgtypes.Datum{t1, f0}, int64(0), int64(1)},
		{[]pgtypes.Datum{f0, t1}, int64(0), int64(1)},
		{[]pgtypes.Datum{t1, t1}, int64(1), int64(1)},
		{[]pgtypes.Datum{f0, f0}, int64(0), int64(0)},
		{[]pgtypes.Datum{t1, f0, nil}, int64(0), int64(1)}, // golden: select/values.sql
		{[]pgtypes.Datum{nil, t1}, int64(1), int64(1)},
		{[]pgtypes.Datum{nil, f0}, int64(0), int64(0)},
		{[]pgtypes.Datum{nil, nil}, nil, nil},
	} {
		if got := aggValue(t, pgoid.F_BOOL_AND, c.rows...); !reflect.DeepEqual(got, c.and) {
			t.Errorf("bool_and over %v = %#v; want %#v", c.rows, got, c.and)
		}
		if got := aggValue(t, pgoid.F_BOOL_OR, c.rows...); !reflect.DeepEqual(got, c.or_) {
			t.Errorf("bool_or over %v = %#v; want %#v", c.rows, got, c.or_)
		}
	}
}

// TestStringAggMemory: string_agg keeps its text in Go, so the text and the copy that Value returns count
// against the statement budget (53200 when it is passed) and Final gives all of it back.
func TestStringAggMemory(t *testing.T) {
	const limit = 1 << 20
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	mk, ok := pgfunc.LookupAgg(int64(pgoid.F_STRING_AGG_TEXT_TEXT))
	if !ok {
		t.Fatal("string_agg not registered")
	}
	a := mk()
	chunk := strings.Repeat("x", 100000)
	var err error
	for i := 0; i < 20 && err == nil; i++ {
		err = a.Step(ctx, args(chunk, ","))
	}
	if pe, isPg := err.(*pgerr.Error); !isPg || pe.Code != pgerr.OutOfMemory {
		t.Fatalf("string_agg of 2 MB over a 1 MB budget = %v; want out of memory", err)
	}
	a.Final(ctx)
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("Final did not give the reservation back: %v", err)
	}
	mem.Release(limit)

	b := mk()
	for _, s := range []string{"a", "b"} {
		if err := b.Step(ctx, args(s, ",")); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := b.Value(ctx); err != nil || got != "a,b" {
		t.Errorf("string_agg Value = %v, %v; want a,b", got, err)
	}
	b.Final(ctx)
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("Final did not give the reservation back after Value: %v", err)
	}
}
