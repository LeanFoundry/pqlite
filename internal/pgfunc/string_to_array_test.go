package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestStringToArrayLarge: string_to_array walks the input field by field and gives every field.
func TestStringToArrayLarge(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	got, ok, err := ctx.Call(uint32(pgoid.F_STRING_TO_ARRAY_TEXT_TEXT), 0, args(strings.Repeat(",", 99999), ","))
	if !ok || err != nil {
		t.Fatalf("string_to_array = %v, %v", ok, err)
	}
	r, err := pgtypes.NewArrayReader(got.([]byte))
	if err != nil {
		t.Fatal(err)
	}
	if r.N != 100000 {
		t.Errorf("string_to_array of 99999 delimiters has %d elements; want 100000", r.N)
	}
}
