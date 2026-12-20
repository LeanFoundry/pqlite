package pgfunc_test

import (
	"bytes"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// aggArray feeds the values to array_agg of the given element type, the way pga does: the element type first.
func aggArray(t *testing.T, ctx *pgfunc.Ctx, elem uint32, vals ...pgtypes.Datum) []byte {
	t.Helper()
	mk, _ := pgfunc.LookupAgg(int64(pgoid.F_ARRAY_AGG_ANYNONARRAY))
	a := mk()
	for _, v := range vals {
		if err := a.Step(ctx, args(int64(elem), v)); err != nil {
			t.Fatalf("Step(%v): %v", v, err)
		}
	}
	got, err := a.Value(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.Final(ctx)
	b, _ := got.([]byte)
	return b
}

// TestArrayAgg: array_agg keeps NULL elements, takes the elements of any class, and an integer that
// stands for a float is a float.
func TestArrayAgg(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	for _, c := range []struct {
		elem uint32
		vals []pgtypes.Datum
		want string
	}{
		{pgoid.INT4OID, []pgtypes.Datum{int64(3), nil, int64(1)}, "{3,NULL,1}"},
		{pgoid.TEXTOID, []pgtypes.Datum{"b", "a b", nil}, `{b,"a b",NULL}`},
		{pgoid.FLOAT8OID, []pgtypes.Datum{int64(2), 1.5, "NaN"}, "{2,1.5,NaN}"},
		{pgoid.NUMERICOID, []pgtypes.Datum{"1.50", "7"}, "{1.50,7}"},
		{pgoid.BOOLOID, []pgtypes.Datum{int64(1), int64(0)}, "{t,f}"},
		{pgoid.INT4OID, []pgtypes.Datum{nil}, "{NULL}"},
	} {
		b := aggArray(t, ctx, c.elem, c.vals...)
		ty, _ := pgtypes.Lookup(arrayOf(t, c.elem))
		got, err := ty.Out(b, pgtypes.DefaultEnv())
		if err != nil || got != c.want {
			t.Errorf("array_agg of %v: %q, %v; want %q", c.vals, got, err, c.want)
		}
	}
	// No row never reaches Value: pga gives NULL. The aggregate has no Inverse, so a moving window is refused.
	mk, _ := pgfunc.LookupAgg(int64(pgoid.F_ARRAY_AGG_ANYNONARRAY))
	if a := mk(); a.Inverse != nil {
		t.Error("array_agg has an Inverse")
	}
	// Value does not consume the state: a window calls it after each row.
	a := mk()
	a.Step(ctx, args(int64(pgoid.INT4OID), int64(1)))
	first, _ := a.Value(ctx)
	a.Step(ctx, args(int64(pgoid.INT4OID), int64(2)))
	second, _ := a.Value(ctx)
	if bytes.Equal(first.([]byte), second.([]byte)) {
		t.Error("Value after a second row gives the first array")
	}
	a.Final(ctx)
}

func arrayOf(t *testing.T, elem uint32) uint32 {
	t.Helper()
	for _, p := range [][2]uint32{{pgoid.INT4OID, pgoid.INT4ARRAYOID}, {pgoid.TEXTOID, pgoid.TEXTARRAYOID}, {pgoid.FLOAT8OID, pgoid.FLOAT8ARRAYOID},
		{pgoid.NUMERICOID, pgoid.NUMERICARRAYOID}, {pgoid.BOOLOID, pgoid.BOOLARRAYOID}} {
		if p[0] == elem {
			return p[1]
		}
	}
	t.Fatalf("no array type of %d in the test", elem)
	return 0
}

// TestArrayMemory: array_agg reserves what it holds from the statement's memory, fails with 53200 when the
// rows pass the limit, and gives everything back at Final, whether Value ran or not.
func TestArrayMemory(t *testing.T) {
	const limit = 64 << 10
	elem := string(bytes.Repeat([]byte("x"), 100))
	for _, withValue := range []bool{false, true} {
		mem := pgfunc.NewAccountant(limit)
		ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
		mk, _ := pgfunc.LookupAgg(int64(pgoid.F_ARRAY_AGG_ANYNONARRAY))
		a := mk()
		var err error
		rows := 0
		for ; err == nil && rows < 10000; rows++ {
			err = a.Step(ctx, args(int64(pgoid.TEXTOID), elem))
		}
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
			t.Fatalf("after %d rows of 100 bytes: %v, want 53200", rows, err)
		}
		if rows < limit/200 || rows > limit/100+1 {
			t.Errorf("failed after %d rows, a reservation of about %d was expected", rows, limit/(100+3))
		}
		if withValue {
			a.Value(ctx) // fails or not: the cleanup after an error calls it
		}
		a.Final(ctx)
		if err := mem.Reserve(limit); err != nil {
			t.Errorf("withValue=%v: memory is still reserved after Final: %v", withValue, err)
		}
	}
}
