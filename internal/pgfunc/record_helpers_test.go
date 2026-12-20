package pgfunc_test

import (
	"bytes"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// recordOf is the record (int4, text) with the values given.
func recordOf(t *testing.T, a, b pgtypes.Datum) []byte {
	t.Helper()
	r, err := pgtypes.AppendRecord(pgtypes.RecordHeader([]string{"a", "b"}, []uint32{pgoid.INT4OID, pgoid.TEXTOID}), []pgtypes.Datum{a, b})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestRecordHelpers: helper -61 gives a field or NULL, -63 the two null tests of a row, and -62 a key that orders
// as record_cmp does, with a NULL field after every value.
func TestRecordHelpers(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	call := func(id int64, args ...pgtypes.Datum) pgtypes.Datum {
		t.Helper()
		d, err := pgfunc.Helper(ctx, id, args)
		if err != nil {
			t.Fatalf("helper %d: %v", id, err)
		}
		return d
	}
	r := recordOf(t, int64(1), "x")
	if got := call(pgfunc.HelperField, r, int64(1)); got != "x" {
		t.Errorf("field 1 is %v, want x", got)
	}
	if got := call(pgfunc.HelperField, recordOf(t, nil, "x"), int64(0)); got != nil {
		t.Errorf("a NULL field is %v", got)
	}
	if got := call(pgfunc.HelperField, nil, int64(0)); got != nil {
		t.Errorf("the field of a NULL record is %v", got)
	}
	for _, c := range []struct {
		rec  pgtypes.Datum
		mode int64
		want int64
	}{
		{nil, 0, 1}, {nil, 1, 0},
		{recordOf(t, nil, nil), 0, 1}, {recordOf(t, nil, nil), 1, 0},
		{recordOf(t, int64(1), nil), 0, 0}, {recordOf(t, int64(1), nil), 1, 0},
		{r, 0, 0}, {r, 1, 1},
	} {
		if got := call(pgfunc.HelperRowNull, c.rec, c.mode); got != c.want {
			t.Errorf("IS NULL mode %d of %v is %v, want %d", c.mode, c.rec, got, c.want)
		}
	}
	key := func(r pgtypes.Datum) []byte {
		k, _ := call(pgfunc.HelperRecordKey, r).([]byte)
		return k
	}
	if call(pgfunc.HelperRecordKey, nil) != nil {
		t.Error("the key of a NULL record is not NULL")
	}
	order := [][]byte{key(recordOf(t, int64(1), "a")), key(recordOf(t, int64(1), "b")), key(recordOf(t, int64(2), "a")),
		key(recordOf(t, int64(2), nil)), key(recordOf(t, nil, "a"))}
	for i := 1; i < len(order); i++ {
		if bytes.Compare(order[i-1], order[i]) >= 0 {
			t.Errorf("key %d is not below key %d", i-1, i)
		}
	}
	if !bytes.Equal(key(recordOf(t, nil, nil)), key(recordOf(t, nil, nil))) {
		t.Error("two records of NULLs have different keys")
	}
}
