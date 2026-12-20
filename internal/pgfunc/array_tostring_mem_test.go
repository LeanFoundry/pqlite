package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestArrayToStringMemory: array_to_string builds its text in memory, so the text counts against the
// statement budget as it grows (PG allows up to 1 GiB and then gives 54000) and the reservation is given
// back when the function returns.
func TestArrayToStringMemory(t *testing.T) {
	const limit = 1 << 20
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	nulls := make([]pgtypes.Datum, 20000)
	big := arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{int32(len(nulls))}, nulls...)
	_, ok, err := ctx.Call(uint32(pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT), 0,
		args(big, ",", strings.Repeat("x", 200)))
	if !ok {
		t.Fatal("array_to_string not registered")
	}
	if pe, isPg := err.(*pgerr.Error); !isPg || pe.Code != pgerr.OutOfMemory {
		t.Fatalf("array_to_string of 4 MB text over a 1 MB budget = %v; want out of memory", err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("the reservation was not given back after the error: %v", err)
	}
	mem.Release(limit)

	small := arr(t, pgoid.TEXTOID, pgtypes.ClassText, []int32{3}, "a", nil, "c")
	got, _, err := ctx.Call(uint32(pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT), 0, args(small, ",", "N"))
	if err != nil || got != "a,N,c" {
		t.Errorf("array_to_string of a small array = %v, %v; want a,N,c", got, err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("the reservation was not given back after success: %v", err)
	}
}
