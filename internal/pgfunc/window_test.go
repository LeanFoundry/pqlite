package pgfunc_test

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestHelperWindowArg: -47 gives the argument of ntile and nth_value, 1 for NULL, and the error of
// windowfuncs.c:440 and :704 for a value below 1.
func TestHelperWindowArg(t *testing.T) {
	for _, c := range []struct {
		what, v pgtypes.Datum
		want    pgtypes.Datum
		code    string
		msg     string
	}{
		{int64(pgfunc.WindowNtile), int64(3), int64(3), "", ""},
		{int64(pgfunc.WindowNtile), nil, int64(1), "", ""},
		{int64(pgfunc.WindowNtile), int64(0), nil, pgerr.InvalidArgumentForNtile, "argument of ntile must be greater than zero"},
		{int64(pgfunc.WindowNtile), int64(-2), nil, pgerr.InvalidArgumentForNtile, "argument of ntile must be greater than zero"},
		{int64(pgfunc.WindowNthValue), int64(2), int64(2), "", ""},
		{int64(pgfunc.WindowNthValue), nil, int64(1), "", ""},
		{int64(pgfunc.WindowNthValue), int64(0), nil, pgerr.InvalidArgumentForNthValue, "argument of nth_value must be greater than zero"},
		{int64(7), int64(0), nil, pgerr.InternalError, ""},
		{"x", int64(1), nil, pgerr.InternalError, ""},
	} {
		got, err := pgfunc.Helper(&pgfunc.Ctx{}, pgfunc.HelperWindowArg, []pgtypes.Datum{c.what, c.v})
		if c.code == "" {
			if err != nil || got != c.want {
				t.Errorf("windowArg(%v, %v) = %v, %v; want %v", c.what, c.v, got, err, c.want)
			}
			continue
		}
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || (c.msg != "" && pe.Message != c.msg) {
			t.Errorf("windowArg(%v, %v) = %v, %v; want %s %q", c.what, c.v, got, err, c.code, c.msg)
		}
	}
	if _, err := pgfunc.Helper(&pgfunc.Ctx{}, pgfunc.HelperWindowArg, []pgtypes.Datum{int64(0)}); err == nil {
		t.Error("windowArg with one argument: no error")
	}
}

// movingValues steps rows into a MovingAgg of the aggregate with the given OID and returns Value after
// each action: a row is added by Step, and nil removes the oldest by Inverse.
func movingValues(t *testing.T, oid int32, ctx *pgfunc.Ctx, actions ...[]pgtypes.Datum) []pgtypes.Datum {
	t.Helper()
	mk, ok := pgfunc.LookupAgg(int64(oid))
	if !ok {
		t.Fatalf("aggregate %d: not registered", oid)
	}
	a := pgfunc.MovingAgg(mk)
	defer a.Final(ctx)
	var out []pgtypes.Datum
	for _, act := range actions {
		var err error
		if act == nil {
			err = a.Inverse(ctx, nil)
		} else {
			err = a.Step(ctx, act)
		}
		if err != nil {
			t.Fatalf("action %v: %v", act, err)
		}
		v, err := a.Value(ctx)
		if err != nil {
			t.Fatalf("Value: %v", err)
		}
		out = append(out, v)
	}
	return out
}

// TestMovingAgg: string_agg and sum(int4) have no Inverse, and MovingAgg gives the same results as
// an aggregate over the rows that are left in the frame, for a frame that slides, one that only
// shrinks, and one that empties.
func TestMovingAgg(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	s := func(v pgtypes.Datum) []pgtypes.Datum { return args(v, "-") }
	i := func(v int64) []pgtypes.Datum { return args(v) }
	for _, c := range []struct {
		name string
		oid  int32
		acts [][]pgtypes.Datum
		want []pgtypes.Datum
	}{
		{"string_agg slides", pgoid.F_STRING_AGG_TEXT_TEXT,
			[][]pgtypes.Datum{s("a"), s("b"), nil, s("c"), nil, s(nil), nil, nil},
			[]pgtypes.Datum{"a", "a-b", "b", "b-c", "c", "c", nil, nil}},
		{"string_agg shrinks", pgoid.F_STRING_AGG_TEXT_TEXT,
			[][]pgtypes.Datum{s("a"), s("b"), s("c"), nil, nil, nil},
			[]pgtypes.Datum{"a", "a-b", "a-b-c", "b-c", "c", nil}},
		{"sum slides", pgoid.F_SUM_INT4,
			[][]pgtypes.Datum{i(1), i(2), nil, i(4), nil, nil},
			[]pgtypes.Datum{int64(1), int64(3), int64(2), int64(6), int64(4), nil}},
		{"sum of NULL rows", pgoid.F_SUM_INT4,
			[][]pgtypes.Datum{args(nil), i(5), nil, nil},
			[]pgtypes.Datum{nil, int64(5), int64(5), nil}},
	} {
		if got := movingValues(t, c.oid, ctx, c.acts...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v; want %#v", c.name, got, c.want)
		}
	}
	// Inverse with no row in the queue is a bug of the caller
	a := pgfunc.MovingAgg(func() pgfunc.Agg { return pgfunc.Agg{} })
	if err := a.Inverse(ctx, nil); err == nil {
		t.Error("Inverse of an empty queue: no error")
	}
}

// TestMovingAggMemory: the queue is reserved from Ctx.Mem, a row that leaves gives its bytes back, and
// Final gives back the rest. The live aggregate holds nothing here, so the bytes are the queue's alone.
func TestMovingAggMemory(t *testing.T) {
	mk := func() pgfunc.Agg {
		return pgfunc.Agg{Step: func(*pgfunc.Ctx, []pgtypes.Datum) error { return nil }}
	}
	const limit = 1000
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	a := pgfunc.MovingAgg(mk)
	big := string(make([]byte, 300))
	var err error
	steps := 0
	for err == nil && steps < 100 {
		if err = a.Step(ctx, args(big, ",")); err == nil {
			steps++
		}
	}
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
		t.Fatalf("after %d rows: %v; want %s", steps, err, pgerr.OutOfMemory)
	}
	if steps < 2 || steps > 3 {
		t.Errorf("%d rows of 300 bytes fit in %d bytes; want 2 or 3", steps, limit)
	}
	// a row that leaves makes room for another
	if err := a.Inverse(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Step(ctx, args(big, ",")); err != nil {
		t.Errorf("Step after Inverse: %v", err)
	}
	a.Final(ctx)
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("after Final the whole limit is not free: %v", err)
	}
}
