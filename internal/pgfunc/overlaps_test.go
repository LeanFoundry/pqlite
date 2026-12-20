package pgfunc_test

import (
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// overlaps_timestamp, overlaps_time and overlaps_timetz (timestamp.c:2694, date.c:1848, :2760). The
// cases with NULLs follow the comments of the C code: a NULL end point decides the result only where
// the others do; the results of the first group are in tests/golden/types/datetime/agg_overlaps.out.
func TestOverlaps(t *testing.T) {
	b := func(v bool) pgtypes.Datum { return boolInt(v) }
	n := func(v int64) pgtypes.Datum { return v }
	var cases []fcase
	for _, oid := range []int32{pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_TIMESTAMP, pgoid.F_OVERLAPS_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ, pgoid.F_OVERLAPS_TIME_TIME_TIME_TIME} {
		cases = append(cases, []fcase{
			{oid, args(n(1), n(5), n(3), n(8)), b(true), ""},
			{oid, args(n(1), n(3), n(3), n(5)), b(false), ""}, // the end of one is the start of the other
			{oid, args(n(5), n(1), n(3), n(4)), b(true), ""},  // the end points are put in order
			{oid, args(n(1), n(1), n(1), n(2)), b(true), ""},  // equal starts overlap
			{oid, args(n(1), nil, n(1), n(2)), nil, ""},       // ts1 = ts2: NULL unless both ends are known
			{oid, args(n(1), nil, n(0), n(0)), nil, ""},       // ts1 > ts2, te1 NULL, ts1 >= te2
			{oid, args(n(1), nil, n(0), n(5)), b(true), ""},   // ts1 < te2 decides
			{oid, args(nil, n(2), n(1), n(3)), b(true), ""},   // the one known end point is the start
			{oid, args(n(0), n(4), n(5), nil), nil, ""},       // ts1 < ts2, te1 <= ts2, te2 NULL
			{oid, args(n(0), n(9), n(5), nil), b(true), ""},   // ts2 < te1 decides
			{oid, args(nil, nil, n(1), n(2)), nil, ""},
			{oid, args(n(1), n(2), nil, nil), nil, ""},
			{oid, args(nil, n(5), nil, n(5)), nil, ""},
		}...)
	}
	tz := func(t, zone int64) pgtypes.Datum { return pgdt.TimeTzPack(t, int32(zone)) }
	const h = pgdt.UsecsPerHour
	cases = append(cases, []fcase{
		// 10:00+00 to 12:00+00 and 11:00+00 to 13:00+00; timetz orders by the UTC time, then the zone
		{pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, args(tz(10*h, 0), tz(12*h, 0), tz(11*h, 0), tz(13*h, 0)), b(true), ""},
		{pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, args(tz(10*h, 0), tz(12*h, 0), tz(12*h, 0), tz(13*h, 0)), b(false), ""},
		// 01:00-08 to 02:00-08 is 09:00 to 10:00 UTC, which overlaps 09:30+00 to 11:00+00
		{pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, args(tz(1*h, 8*3600), tz(2*h, 8*3600), tz(9*h+30*60*1000000, 0), tz(11*h, 0)), b(true), ""},
		{pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, args(tz(10*h, 0), nil, tz(10*h, 0), tz(13*h, 0)), nil, ""},
		{pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, args(tz(10*h, 0), tz(12*h, 0), int64(5), nil), nil, "XX000 pgfunc: argument 3 is int64 5, not a timetz"},
	}...)
	runCases(t, cases)
}

// The SQL-language forms of system_functions.sql: ($1, ($1 + $2)) overlaps ($3, ($3 + $4)), where a NULL
// interval or start makes the end NULL.
func TestOverlapsInterval(t *testing.T) {
	b := func(v bool) pgtypes.Datum { return boolInt(v) }
	const h = pgdt.UsecsPerHour
	iv := func(hours int64) pgtypes.Datum { return ivBytes(0, 0, hours*h) }
	inf := pgtypes.Datum(pgdt.IntervalSend(pgdt.IntervalNoEnd))
	runCases(t, []fcase{
		{pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_INTERVAL, args(int64(10*h), int64(12*h), int64(11*h), iv(2)), b(true), ""},
		{pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_INTERVAL, args(int64(10*h), iv(1), int64(11*h), iv(1)), b(false), ""},
		{pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_TIMESTAMP, args(int64(10*h), iv(2), int64(11*h), int64(13*h)), b(true), ""},
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL, args(int64(10*h), int64(12*h), int64(11*h), iv(2)), b(true), ""},
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_INTERVAL_TIMESTAMPTZ_INTERVAL, args(int64(10*h), iv(1), int64(11*h), iv(1)), b(false), ""},
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_INTERVAL_TIMESTAMPTZ_TIMESTAMPTZ, args(int64(10*h), iv(2), int64(11*h), int64(13*h)), b(true), ""},
		{pgoid.F_OVERLAPS_TIME_TIME_TIME_INTERVAL, args(int64(10*h), int64(12*h), int64(11*h), iv(2)), b(true), ""},
		{pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_INTERVAL, args(int64(10*h), iv(1), int64(11*h), iv(1)), b(false), ""},
		{pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_TIME, args(int64(10*h), iv(2), int64(11*h), int64(13*h)), b(true), ""},
		// a NULL interval makes that end NULL: the start alone does not decide
		{pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_INTERVAL, args(int64(10*h), int64(12*h), int64(11*h), nil), b(true), ""},
		{pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_INTERVAL, args(int64(10*h), int64(11*h), int64(11*h), nil), nil, ""},
		{pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_INTERVAL, args(nil, iv(1), int64(11*h), iv(1)), nil, ""},
		// an infinite interval is infinity added to a timestamp, and an error added to a time
		{pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_TIMESTAMP, args(int64(10*h), inf, int64(11*h), int64(13*h)), b(true), ""},
		{pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_TIME, args(int64(10*h), inf, int64(11*h), int64(13*h)), nil, "22008 cannot add infinite interval to time"},
	})
}

func TestPgSleepForUntil(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	inf := pgdt.IntervalSend(pgdt.IntervalNoEnd)
	minf := pgdt.IntervalSend(pgdt.IntervalNoBegin)

	start := time.Now()
	got, ok, err := ctx.Call(pgoid.F_PG_SLEEP_FOR, 0, args(ivBytes(0, 0, 30000)))
	if !ok || err != nil || got != "" || time.Since(start) < 30*time.Millisecond {
		t.Errorf("pg_sleep_for(30 ms) = %#v, %v, %v after %v", got, ok, err, time.Since(start))
	}
	// a negative interval, an interval of minus infinity and a past time return at once
	for _, c := range []struct {
		oid int32
		arg pgtypes.Datum
	}{
		{pgoid.F_PG_SLEEP_FOR, ivBytes(0, 0, -1000000)},
		{pgoid.F_PG_SLEEP_FOR, minf},
		{pgoid.F_PG_SLEEP_UNTIL, int64(0)},
		{pgoid.F_PG_SLEEP_UNTIL, int64(pgdt.TimestampMinusInfinity)},
	} {
		if got, _, err := ctx.Call(uint32(c.oid), 0, args(c.arg)); err != nil || got != "" {
			t.Errorf("function %d(%v) = %#v, %v", c.oid, c.arg, got, err)
		}
	}
	// an infinite wait ends only with a cancel
	cancel := pgerr.New(pgerr.QueryCanceled, "canceling statement due to user request")
	ctx.Cancel = func() error { return cancel }
	for _, c := range []struct {
		oid int32
		arg pgtypes.Datum
	}{
		{pgoid.F_PG_SLEEP_FOR, inf},
		{pgoid.F_PG_SLEEP_FOR, ivBytes(0, 0, 60000000)},
		{pgoid.F_PG_SLEEP_UNTIL, int64(pgdt.TimestampInfinity)},
	} {
		if _, _, err := ctx.Call(uint32(c.oid), 0, args(c.arg)); err != cancel {
			t.Errorf("function %d(%v) with a pending cancel = %v", c.oid, c.arg, err)
		}
	}
	// an interval that takes the timestamp out of range
	ctx.Cancel = nil
	if _, _, err := ctx.Call(pgoid.F_PG_SLEEP_FOR, 0, args(ivBytes(2147483647, 0, 0))); err == nil {
		t.Error("pg_sleep_for of 178956970 years gave no error")
	} else if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "22008" {
		t.Errorf("pg_sleep_for of 178956970 years = %v", err)
	}
}
