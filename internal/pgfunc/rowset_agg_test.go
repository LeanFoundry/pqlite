package pgfunc_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestRowSetAgg: helper -32 keeps the rows in the order they are stepped, NULL included, gives NULL for no row, and
// reserves what it holds from the statement's memory until Final.
func TestRowSetAgg(t *testing.T) {
	const limit = 64 << 10
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	mk, ok := pgfunc.LookupAgg(pgfunc.HelperRowSet)
	if !ok {
		t.Fatal("helper -32 is not registered")
	}
	a := mk()
	if v, err := a.Value(ctx); err != nil || v != nil {
		t.Fatalf("no row: %v, %v; want NULL", v, err)
	}
	for _, r := range [][]pgtypes.Datum{{int64(2), "b", nil}, {nil, "", []byte{1}}} {
		if err := a.Step(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	v, err := a.Value(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := pgtypes.NewRowSetReader(v.([]byte))
	if err != nil {
		t.Fatal(err)
	}
	var got [][]any
	for row, ok := r.Next(); ok; row, ok = r.Next() {
		got = append(got, []any{row[0], row[1], row[2]})
	}
	if want := [][]any{{int64(2), "b", nil}, {nil, "", []byte{1}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("rows %v, want %v", got, want)
	}
	a.Final(ctx)
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after Final: %v", err)
	}

	mem = pgfunc.NewAccountant(limit)
	ctx = &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	a = mk()
	rows := 0
	for err = nil; err == nil && rows < 10000; rows++ {
		err = a.Step(ctx, args("0123456789012345678901234567890123456789"))
	}
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
		t.Fatalf("after %d rows: %v, want 53200", rows, err)
	}
	a.Final(ctx)
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after Final of a failed run: %v", err)
	}
}

// TestRowSetAggTooBig: the rows of one outer row that pass the longest value of SQLite fail with 54000 and a message
// that names the LATERAL sub-select, and what was held is given back.
func TestRowSetAggTooBig(t *testing.T) {
	const limit = 64 << 20
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	mk, _ := pgfunc.LookupAgg(pgfunc.HelperRowSet)
	a := mk()
	row := args(strings.Repeat("x", 1<<20))
	rows := 0
	var err error
	for ; err == nil && rows < 100; rows++ {
		err = a.Step(ctx, row)
	}
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.ProgramLimitExceeded || !strings.Contains(pe.Message, "LATERAL") || !strings.Contains(pe.Message, "one outer row") || !strings.Contains(pe.Message, "8388608") {
		t.Fatalf("after %d rows: %v, want 54000 that names the LATERAL sub-select and the limit", rows, err)
	}
	if rows != 8 {
		t.Errorf("failed at row %d, want 8: 8 MiB of text and its length bytes pass the limit", rows)
	}
	a.Final(ctx)
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("memory is still reserved after Final of a failed run: %v", err)
	}
}
