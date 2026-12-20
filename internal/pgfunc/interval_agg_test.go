package pgfunc_test

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// intervalAggRun feeds the rows to a new sum(interval) or avg(interval) and returns the Value, or the
// error of a Step or of Value.
func intervalAggRun(oid int32, rows ...pgtypes.Datum) (pgtypes.Datum, error) {
	mk, _ := pgfunc.LookupAgg(int64(oid))
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	a := mk()
	for _, r := range rows {
		if err := a.Step(ctx, args(r)); err != nil {
			return nil, err
		}
	}
	return a.Value(ctx)
}

// The expected values are those of tests/golden/types/datetime/agg_overlaps.out, recorded from
// PostgreSQL 18.7, and of interval_sum and interval_avg (timestamp.c:4278, 4238).
func TestIntervalSumAvg(t *testing.T) {
	const h = pgdt.UsecsPerHour
	inf, minf := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	g1 := []pgtypes.Datum{ivBytes(0, 1, 2*h), ivBytes(0, 0, 3*h), ivBytes(1, -1, 0)} // 1 day 02:00, 3 hours, 1 mon -1 day
	sec15 := ivBytes(0, 0, 1500000)
	huge := ivBytes(178000000*12, 0, 0)
	us := func(n int64) []byte { return ivBytes(0, 0, n) }
	for _, c := range []struct {
		name     string
		rows     []pgtypes.Datum
		sum, avg pgtypes.Datum
		err      string
	}{
		{"group", g1, ivBytes(1, 0, 5*h), ivBytes(0, 10, h+40*60*1000000), ""},
		{"NULLs skipped", []pgtypes.Datum{sec15, nil}, sec15, sec15, ""},
		{"only NULLs", []pgtypes.Datum{nil, nil}, nil, nil, ""},
		{"infinity and finite", []pgtypes.Datum{inf, ivBytes(0, 1, 0)}, inf, inf, ""},
		{"minus infinity and finite", []pgtypes.Datum{ivBytes(0, 1, 0), minf, minf}, minf, minf, ""},
		{"both infinities", []pgtypes.Datum{inf, minf}, nil, nil, "22008 interval out of range"},
		{"sum overflows", []pgtypes.Datum{huge, huge}, nil, nil, "22008 interval out of range"},
		{"avg rounds to microseconds", []pgtypes.Datum{us(1), us(2), us(2)}, us(5), us(2), ""},
		{"avg of thirds", []pgtypes.Datum{ivBytes(1, 0, 0), ivBytes(0, 1, 0), us(1000000)}, ivBytes(1, 1, 1000000), ivBytes(0, 10, 8*h+333333), ""},
	} {
		for _, f := range []struct {
			oid  int32
			want pgtypes.Datum
		}{{pgoid.F_SUM_INTERVAL, c.sum}, {pgoid.F_AVG_INTERVAL, c.avg}} {
			got, err := intervalAggRun(f.oid, c.rows...)
			if c.err != "" {
				if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
					t.Errorf("%s, aggregate %d: %v, %v; want error %q", c.name, f.oid, got, err, c.err)
				}
				continue
			}
			if err != nil || !reflect.DeepEqual(got, f.want) {
				t.Errorf("%s, aggregate %d = %#v, %v; want %#v", c.name, f.oid, got, err, f.want)
			}
		}
	}
}

// Inverse removes the oldest row of a moving frame (interval_avg_accum_inv, do_interval_discard,
// timestamp.c:4220, 4034). The frame of the golden statement is ROWS BETWEEN 1 PRECEDING AND CURRENT ROW
// over 3 hours, 1 day 2 hours, 1 mon -1 day, 1.5 secs and NULL.
func TestIntervalAggMovingFrame(t *testing.T) {
	const h = pgdt.UsecsPerHour
	rows := []pgtypes.Datum{ivBytes(0, 0, 3*h), ivBytes(0, 1, 2*h), ivBytes(1, -1, 0), ivBytes(0, 0, 1500000), nil}
	sums := []pgtypes.Datum{ivBytes(0, 0, 3*h), ivBytes(0, 1, 5*h), ivBytes(1, 0, 2*h), ivBytes(1, -1, 1500000), ivBytes(0, 0, 1500000)}
	for _, a := range []struct {
		oid  int32
		want []pgtypes.Datum
	}{
		{pgoid.F_SUM_INTERVAL, sums},
		{pgoid.F_AVG_INTERVAL, []pgtypes.Datum{ivBytes(0, 0, 3*h), ivBytes(0, 0, 14*h+30*60*1000000), ivBytes(0, 15, h), ivBytes(0, 15, -(11*h + 59*60*1000000 + 59250000)), ivBytes(0, 0, 1500000)}},
	} {
		mk, _ := pgfunc.LookupAgg(int64(a.oid))
		ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
		agg := mk()
		for i, r := range rows {
			if err := agg.Step(ctx, args(r)); err != nil {
				t.Fatal(err)
			}
			if i >= 2 { // the frame is the row and the one before it
				if err := agg.Inverse(ctx, args(rows[i-2])); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := agg.Value(ctx); err != nil || !reflect.DeepEqual(got, a.want[i]) {
				t.Errorf("aggregate %d, row %d: %#v, %v; want %#v", a.oid, i, got, err, a.want[i])
			}
		}
	}

	// A frame that drops every finite value is empty again, and the infinities are counted apart.
	mk, _ := pgfunc.LookupAgg(int64(pgoid.F_SUM_INTERVAL))
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	agg := mk()
	inf, day := pgtypes.Datum(pgdt.IntervalSend(pgdt.IntervalNoEnd)), pgtypes.Datum(ivBytes(0, 1, 0))
	for _, step := range []struct {
		inverse bool
		v       pgtypes.Datum
		want    pgtypes.Datum
	}{
		{false, day, day}, {false, inf, inf}, {true, day, inf}, {true, inf, nil}, {false, day, day},
	} {
		f := agg.Step
		if step.inverse {
			f = agg.Inverse
		}
		if err := f(ctx, args(step.v)); err != nil {
			t.Fatal(err)
		}
		if got, err := agg.Value(ctx); err != nil || !reflect.DeepEqual(got, step.want) {
			t.Errorf("after %v (inverse %v): %#v, %v; want %#v", step.v, step.inverse, got, err, step.want)
		}
	}
}

// DISTINCT: the rows arrive sorted by their keys, and a row with the keys of the row before it is
// skipped (process_ordered_aggregate_single, nodeAgg.c:847). The interval keys of 1 mon and 30 days
// are equal, so only one of them counts.
func TestDistinctAgg(t *testing.T) {
	mk, _ := pgfunc.LookupAgg(int64(pgoid.F_SUM_INTERVAL))
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	agg := pgfunc.DistinctAgg(mk())
	key := func(i int) []byte { return pgdt.IntervalKey(pgdt.Interval{Day: int32(i)}) }
	mon, days30 := ivBytes(1, 0, 0), ivBytes(0, 30, 0)
	for _, r := range []struct {
		key []byte
		v   []byte
	}{{key(1), ivBytes(0, 1, 0)}, {key(30), mon}, {key(30), days30}, {key(30), days30}, {key(31), ivBytes(0, 31, 0)}, {key(31), ivBytes(0, 31, 0)}} {
		if err := agg.Step(ctx, args(int64(1), r.key, r.v)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := agg.Value(ctx)
	if want := ivBytes(1, 32, 0); err != nil || !reflect.DeepEqual(got, pgtypes.Datum(want)) {
		t.Errorf("sum(DISTINCT) = %#v, %v; want %#v", got, err, want)
	}
	if agg.Inverse != nil {
		t.Error("a DISTINCT aggregate has an Inverse")
	}
	if err := agg.Step(ctx, args(int64(5), nil)); err == nil {
		t.Error("a key count past the arguments gave no error")
	}
}
