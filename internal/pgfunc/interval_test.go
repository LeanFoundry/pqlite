package pgfunc_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func ivBytes(month, day int32, time int64) []byte {
	return pgdt.IntervalSend(pgdt.Interval{Month: month, Day: day, Time: time})
}

// The values follow from interval_cmp_internal (timestamp.c:2568): months count 30 days and days 24 hours.
func TestIntervalFunctions(t *testing.T) {
	b := func(v bool) pgtypes.Datum { return boolInt(v) }
	mon, days30, days29 := ivBytes(1, 0, 0), ivBytes(0, 30, 0), ivBytes(0, 29, 0)
	day, hours24 := ivBytes(0, 1, 0), ivBytes(0, 0, pgdt.UsecsPerDay)
	inf, minf := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	huge := ivBytes(math.MaxInt32-1, math.MaxInt32, math.MaxInt64)
	runCases(t, []fcase{
		{pgoid.F_INTERVAL_EQ, args(mon, days30), b(true), ""},
		{pgoid.F_INTERVAL_EQ, args(day, hours24), b(true), ""},
		{pgoid.F_INTERVAL_EQ, args(mon, days29), b(false), ""},
		{pgoid.F_INTERVAL_NE, args(mon, days29), b(true), ""},
		{pgoid.F_INTERVAL_NE, args(mon, days30), b(false), ""},
		{pgoid.F_ISFINITE_INTERVAL, args(huge), b(true), ""},
		{pgoid.F_ISFINITE_INTERVAL, args(inf), b(false), ""},
		{pgoid.F_ISFINITE_INTERVAL, args(minf), b(false), ""},
		{pgoid.F_INTERVAL_LT, args(days29, mon), b(true), ""},
		{pgoid.F_INTERVAL_LT, args(mon, days30), b(false), ""},
		{pgoid.F_INTERVAL_LE, args(mon, days30), b(true), ""},
		{pgoid.F_INTERVAL_GT, args(mon, days29), b(true), ""},
		{pgoid.F_INTERVAL_GT, args(mon, days30), b(false), ""},
		{pgoid.F_INTERVAL_GE, args(mon, days30), b(true), ""},
		{pgoid.F_INTERVAL_GE, args(days29, mon), b(false), ""},
		{pgoid.F_INTERVAL_CMP, args(mon, days29), int64(1), ""},
		{pgoid.F_INTERVAL_CMP, args(days29, mon), int64(-1), ""},
		{pgoid.F_INTERVAL_CMP, args(mon, days30), int64(0), ""},
		// infinity is the largest span, but the largest finite one stays below it
		{pgoid.F_INTERVAL_LT, args(huge, inf), b(true), ""},
		{pgoid.F_INTERVAL_GT, args(minf, ivBytes(math.MinInt32, math.MinInt32, math.MinInt64+1)), b(false), ""},
		{pgoid.F_INTERVAL_CMP, args(inf, inf), int64(0), ""},
		{pgoid.F_INTERVAL_CMP, args(minf, inf), int64(-1), ""},
		// larger and smaller give the first argument only when it is strictly larger (smaller)
		{pgoid.F_INTERVAL_LARGER, args(mon, days29), mon, ""},
		{pgoid.F_INTERVAL_LARGER, args(days29, mon), mon, ""},
		{pgoid.F_INTERVAL_LARGER, args(mon, days30), days30, ""},
		{pgoid.F_INTERVAL_SMALLER, args(mon, days29), days29, ""},
		{pgoid.F_INTERVAL_SMALLER, args(days29, mon), days29, ""},
		{pgoid.F_INTERVAL_SMALLER, args(mon, days30), days30, ""},
		{pgoid.F_INTERVAL_LT, args(mon, int64(1)), nil, "XX000 pgfunc: argument 2 is int64 1, not an interval"},
	})
}

// interval_scale (timestamp.c:1328) rounds to the precision and truncates to the range.
func TestIntervalScale(t *testing.T) {
	typmod := func(rng, precision int) int64 { return int64(rng<<16 | precision) }
	runCases(t, []fcase{
		{pgoid.F_INTERVAL_INTERVAL_INT4, args(ivBytes(0, 0, 1500000), int64(-1)), ivBytes(0, 0, 1500000), ""},
		{pgoid.F_INTERVAL_INTERVAL_INT4, args(ivBytes(0, 0, 1234567), typmod(pgdt.IntervalFullRange, 2)), ivBytes(0, 0, 1230000), ""},
		{pgoid.F_INTERVAL_INTERVAL_INT4, args(ivBytes(14, 3, 0), typmod(pgdt.IntervalMask(pgdt.Year), pgdt.IntervalFullPrecision)), ivBytes(12, 0, 0), ""},
		{pgoid.F_INTERVAL_INTERVAL_INT4, args(ivBytes(0, 2, 5*pgdt.UsecsPerHour), typmod(pgdt.IntervalMask(pgdt.Day), pgdt.IntervalFullPrecision)), ivBytes(0, 2, 0), ""},
	})
}

// min and max over interval compare as spans; a NULL is skipped and a tie gives the later value.
func TestIntervalMinMax(t *testing.T) {
	mon, days30, days29 := ivBytes(1, 0, 0), ivBytes(0, 30, 0), ivBytes(0, 29, 0)
	for _, c := range []struct {
		rows     []pgtypes.Datum
		min, max pgtypes.Datum
	}{
		{[]pgtypes.Datum{mon, days29, nil}, days29, mon},
		{[]pgtypes.Datum{nil, days30}, days30, days30},
		{[]pgtypes.Datum{mon, days30}, days30, days30},
		{[]pgtypes.Datum{days30, mon}, mon, mon},
		{[]pgtypes.Datum{nil, nil}, nil, nil},
		{nil, nil, nil},
	} {
		if got := aggValue(t, pgoid.F_MIN_INTERVAL, c.rows...); !reflect.DeepEqual(got, c.min) {
			t.Errorf("min(interval) over %v = %#v; want %#v", c.rows, got, c.min)
		}
		if got := aggValue(t, pgoid.F_MAX_INTERVAL, c.rows...); !reflect.DeepEqual(got, c.max) {
			t.Errorf("max(interval) over %v = %#v; want %#v", c.rows, got, c.max)
		}
	}
}

// Helper -21 is the sort key: equal for 1 mon and 30 days, in span order, NULL for NULL.
func TestHelperIntervalKey(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	key := func(d pgtypes.Datum) pgtypes.Datum {
		t.Helper()
		got, err := pgfunc.Helper(ctx, pgfunc.HelperIntervalKey, args(d))
		if err != nil {
			t.Fatalf("Helper(-21, %v): %v", d, err)
		}
		return got
	}
	if a, b := key(ivBytes(1, 0, 0)), key(ivBytes(0, 30, 0)); !reflect.DeepEqual(a, b) {
		t.Errorf("key(1 mon) = %x, key(30 days) = %x; want equal", a, b)
	}
	if a, b := key(ivBytes(0, 29, 0)).([]byte), key(ivBytes(1, 0, 0)).([]byte); string(a) >= string(b) {
		t.Errorf("key(29 days) = %x not below key(1 mon) = %x", a, b)
	}
	if got := key(nil); got != nil {
		t.Errorf("key(NULL) = %v; want NULL", got)
	}
	runHelpers(t, ctx, []hcase{
		{pgfunc.HelperIntervalKey, args(), nil, "XX000 helper -21 takes one interval"},
	})
}
