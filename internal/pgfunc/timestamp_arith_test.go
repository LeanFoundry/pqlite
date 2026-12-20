package pgfunc_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// runCasesIn is runCases in the session zone of ctx.
func runCasesIn(t *testing.T, ctx *pgfunc.Ctx, cases []fcase) {
	t.Helper()
	for _, c := range cases {
		got, ok, err := ctx.Call(uint32(c.oid), 0, c.args)
		if !ok {
			t.Errorf("function %d(%v): not registered", c.oid, c.args)
			continue
		}
		if c.err != "" {
			if pe, isPg := err.(*pgerr.Error); !isPg || pe.Code+" "+pe.Message != c.err {
				t.Errorf("function %d(%v) = %v, %v; want error %q", c.oid, c.args, got, err, c.err)
			}
			continue
		}
		if err != nil || !deepEqual(got, c.want) {
			t.Errorf("function %d(%v) = %#v, %v; want %#v", c.oid, c.args, got, err, c.want)
		}
	}
}

func deepEqual(a, b pgtypes.Datum) bool {
	ab, aok := a.([]byte)
	bb, bok := b.([]byte)
	if aok || bok {
		return aok && bok && string(ab) == string(bb)
	}
	return a == b
}

const (
	errTsRange = "22008 timestamp out of range"
	errIvRange = "22008 interval out of range"
)

// The expected values are the answers of PostgreSQL 18.7 as recorded in
// tests/golden/types/datetime/arith.out, or follow from the C code of timestamp.c and date.c.
func TestTimestampIntervalArithmetic(t *testing.T) {
	const h = pgdt.UsecsPerHour
	ts := func(y int, m time.Month, d, hh, mi int) int64 { return utc(y, m, d, hh, mi) }
	date := func(y int, m time.Month, d int) int64 { return utc(y, m, d, 0, 0) / pgdt.UsecsPerDay }
	lastTs := int64(pgdt.EndTimestamp - 1)
	firstTs := int64(pgdt.MinTimestamp)
	iv := ivBytes
	noEnd, noBegin := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)

	runCases(t, []fcase{
		// timestamp +- interval: months first (clamped to the end of the month), then days, then time
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 1, 31, 10, 0), iv(1, 0, 0)), ts(2024, 2, 29, 10, 0), ""},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 2, 29, 0, 0), iv(12, 0, 0)), ts(2025, 2, 28, 0, 0), ""},
		{pgoid.F_TIMESTAMP_MI_INTERVAL, args(ts(2024, 3, 31, 0, 0), iv(1, 0, 0)), ts(2024, 2, 29, 0, 0), ""},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 1, 1, 0, 0), iv(1, 1, h)), ts(2024, 2, 2, 1, 0), ""},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 3, 31, 0, 0), iv(-1, -1, 0)), ts(2024, 2, 28, 0, 0), ""},
		{pgoid.F_TIMESTAMP_MI_INTERVAL, args(ts(2024, 1, 31, 0, 0), iv(-1, 0, 0)), ts(2024, 2, 29, 0, 0), ""},
		// infinities: an infinite interval or timestamp gives an infinity, unless they are opposite
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(int64(math.MaxInt64), iv(0, 1, 0)), int64(math.MaxInt64), ""},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 1, 1, 0, 0), noEnd), int64(math.MaxInt64), ""},
		{pgoid.F_TIMESTAMP_MI_INTERVAL, args(int64(math.MinInt64), iv(0, 1, 0)), int64(math.MinInt64), ""},
		{pgoid.F_TIMESTAMP_MI_INTERVAL, args(ts(2024, 1, 1, 0, 0), noEnd), int64(math.MinInt64), ""},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(int64(math.MaxInt64), noBegin), nil, errTsRange},
		{pgoid.F_TIMESTAMP_MI_INTERVAL, args(int64(math.MaxInt64), noEnd), nil, errTsRange},
		// overflow
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(lastTs, iv(0, 1, 0)), nil, errTsRange},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(firstTs, iv(0, 0, -1)), nil, errTsRange},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 1, 1, 0, 0), iv(-178000000*12, 0, 0)), nil, errTsRange},
		{pgoid.F_TIMESTAMP_PL_INTERVAL, args(ts(2024, 1, 1, 0, 0), iv(0, math.MaxInt32, 0)), nil, errTsRange},

		// date +- interval is a timestamp; the interval first is the commutator
		{pgoid.F_DATE_PL_INTERVAL, args(date(2024, 1, 1), iv(0, 1, 2*h)), ts(2024, 1, 2, 2, 0), ""},
		{pgoid.F_DATE_MI_INTERVAL, args(date(2024, 1, 1), iv(1, 0, 0)), ts(2023, 12, 1, 0, 0), ""},
		{pgoid.F_INTERVAL_PL_DATE, args(iv(0, 0, h), date(2024, 1, 1)), ts(2024, 1, 1, 1, 0), ""},
		{pgoid.F_INTERVAL_PL_TIMESTAMP, args(iv(0, 1, 0), ts(2024, 1, 1, 0, 0)), ts(2024, 1, 2, 0, 0), ""},
		{pgoid.F_INTERVAL_PL_TIMESTAMPTZ, args(iv(0, 0, h), ts(2024, 1, 1, 0, 0)), ts(2024, 1, 1, 1, 0), ""},
		{pgoid.F_DATE_PL_INTERVAL, args(int64(math.MaxInt32), iv(0, 1, 0)), int64(math.MaxInt64), ""},
		{pgoid.F_DATE_MI_INTERVAL, args(int64(math.MinInt32), iv(0, 1, 0)), int64(math.MinInt64), ""},

		// differences: timestamp_mi justifies the hours, so 48 hours are 2 days
		{pgoid.F_TIMESTAMP_MI, args(ts(2024, 3, 1, 0, 0), ts(2024, 2, 28, 0, 0)), iv(0, 2, 0), ""},
		{pgoid.F_TIMESTAMP_MI, args(ts(2024, 3, 1, 12, 0), ts(2023, 1, 1, 0, 0)), iv(0, 425, 12*h), ""},
		{pgoid.F_TIMESTAMP_MI, args(ts(2024, 1, 1, 0, 0), ts(2024, 1, 1, 0, 0)+500000), iv(0, 0, -500000), ""},
		{pgoid.F_TIMESTAMP_MI, args(int64(math.MaxInt64), ts(2024, 1, 1, 0, 0)), noEnd, ""},
		{pgoid.F_TIMESTAMPTZ_MI, args(ts(2024, 1, 1, 0, 0), int64(math.MaxInt64)), noBegin, ""},
		{pgoid.F_TIMESTAMP_MI, args(int64(math.MaxInt64), int64(math.MaxInt64)), nil, errIvRange},
		{pgoid.F_TIMESTAMP_MI, args(int64(math.MinInt64), int64(math.MinInt64)), nil, errIvRange},
		{pgoid.F_TIMESTAMP_MI, args(lastTs, firstTs), nil, errIvRange},
	})
}

// A timestamptz moves by days and months in the session zone, and by hours in absolute time. The
// expected instants follow from America/Los_Angeles: PST is UTC-8 and PDT UTC-7, the change on
// 2024-03-10 is at 02:00 local and the one on 2024-11-03 at 02:00 PDT; a local time in the gap takes the
// offset before it and one in the overlap the offset after it (DetermineTimeZoneOffset).
func TestTimestamptzIntervalDST(t *testing.T) {
	const h = pgdt.UsecsPerHour
	la, ok := pgdt.LookupZone("America/Los_Angeles")
	if !ok {
		t.Fatal("no America/Los_Angeles")
	}
	iv := ivBytes
	ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: la}}
	runCasesIn(t, ctx, []fcase{
		// 2024-03-09 12:00 PST plus a day is 2024-03-10 12:00 PDT, 23 hours later; plus 24 hours is 13:00 PDT
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 3, 9, 20, 0), iv(0, 1, 0)), utc(2024, 3, 10, 19, 0), ""},
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 3, 9, 20, 0), iv(0, 0, 24*h)), utc(2024, 3, 10, 20, 0), ""},
		// 2024-11-02 12:00 PDT plus a day is 2024-11-03 12:00 PST, 25 hours later
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 11, 2, 19, 0), iv(0, 1, 0)), utc(2024, 11, 3, 20, 0), ""},
		{pgoid.F_TIMESTAMPTZ_MI_INTERVAL, args(utc(2024, 11, 3, 20, 0), iv(0, 1, 0)), utc(2024, 11, 2, 19, 0), ""},
		// 01:30 PST plus an hour is 03:30 PDT
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 3, 10, 9, 30), iv(0, 0, h)), utc(2024, 3, 10, 10, 30), ""},
		// 02:30 PST of 2024-03-09 plus a day is 02:30 of 2024-03-10, which does not exist: PST, so 03:30 PDT
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 3, 9, 10, 30), iv(0, 1, 0)), utc(2024, 3, 10, 10, 30), ""},
		// 01:30 PDT of 2024-11-02 plus a day is 01:30 of 2024-11-03, which happens twice: the second, PST
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 11, 2, 8, 30), iv(0, 1, 0)), utc(2024, 11, 3, 9, 30), ""},
		// months: 2024-01-31 04:00 PST plus a month is 2024-02-29 04:00 PST; 2024-07-01 05:00 PDT less 6 months is
		// 2024-01-01 05:00 PST
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(utc(2024, 1, 31, 12, 0), iv(1, 0, 0)), utc(2024, 2, 29, 12, 0), ""},
		{pgoid.F_TIMESTAMPTZ_MI_INTERVAL, args(utc(2024, 7, 1, 12, 0), iv(6, 0, 0)), utc(2024, 1, 1, 13, 0), ""},
		// the differences count absolute time: 2024-03-10 00:00 PST to 2024-03-11 00:00 PDT is 23 hours
		{pgoid.F_TIMESTAMPTZ_MI, args(utc(2024, 3, 11, 7, 0), utc(2024, 3, 10, 8, 0)), iv(0, 0, 23*h), ""},
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(int64(math.MaxInt64), iv(0, 1, 0)), int64(math.MaxInt64), ""},
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(int64(math.MaxInt64), pgdt.IntervalSend(pgdt.IntervalNoBegin)), nil, errTsRange},
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, args(int64(pgdt.EndTimestamp-1), iv(0, 0, h)), nil, errTsRange},
	})
}

// interval_mul and interval_div keep the whole part of the month and day products and cascade the
// fractions (timestamp.c:3630, :3760): months to days at 30 days, days to time, rounded as TSROUND.
func TestIntervalArithmetic(t *testing.T) {
	const h = pgdt.UsecsPerHour
	iv := ivBytes
	noEnd, noBegin := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	runCases(t, []fcase{
		{pgoid.F_INTERVAL_UM, args(iv(12, 2, 3*h)), iv(-12, -2, -3*h), ""},
		{pgoid.F_INTERVAL_UM, args(noEnd), noBegin, ""},
		{pgoid.F_INTERVAL_UM, args(iv(0, math.MinInt32, 0)), nil, errIvRange},
		{pgoid.F_INTERVAL_UM, args(iv(math.MinInt32, 0, 0)), nil, errIvRange},
		{pgoid.F_INTERVAL_UM, args(iv(0, 0, math.MinInt64)), nil, errIvRange},

		{pgoid.F_INTERVAL_PL, args(iv(0, 1, 0), iv(0, 0, 2*h)), iv(0, 1, 2*h), ""},
		{pgoid.F_INTERVAL_MI, args(iv(1, 0, 0), iv(0, 1, 0)), iv(1, -1, 0), ""},
		{pgoid.F_INTERVAL_PL, args(noEnd, iv(1, 1, 1)), noEnd, ""},
		{pgoid.F_INTERVAL_PL, args(iv(1, 1, 1), noBegin), noBegin, ""},
		{pgoid.F_INTERVAL_PL, args(noEnd, noEnd), noEnd, ""},
		{pgoid.F_INTERVAL_PL, args(noEnd, noBegin), nil, errIvRange},
		{pgoid.F_INTERVAL_MI, args(noEnd, noEnd), nil, errIvRange},
		{pgoid.F_INTERVAL_MI, args(noEnd, noBegin), noEnd, ""},
		{pgoid.F_INTERVAL_PL, args(iv(178000000*12, 0, 0), iv(1000000*12, 0, 0)), nil, errIvRange},
		{pgoid.F_INTERVAL_PL, args(iv(0, math.MaxInt32, 0), iv(0, 1, 0)), nil, errIvRange},
		{pgoid.F_INTERVAL_PL, args(iv(0, 0, math.MaxInt64), iv(0, 0, 1)), nil, errIvRange},
		{pgoid.F_INTERVAL_MI, args(iv(0, 0, math.MinInt64+1), iv(0, 0, 2)), nil, errIvRange},

		// multiplication and division by a float8
		{pgoid.F_INTERVAL_MUL, args(iv(0, 1, 12*h), 1.5), iv(0, 1, 30*h), ""},
		{pgoid.F_INTERVAL_MUL, args(iv(1, 0, 0), 0.5), iv(0, 15, 0), ""},
		{pgoid.F_MUL_D_INTERVAL, args(2.0, iv(1, 1, 0)), iv(2, 2, 0), ""},
		{pgoid.F_INTERVAL_MUL, args(iv(0, 1, 0), 1e-6), iv(0, 0, 86400), ""},
		{pgoid.F_INTERVAL_DIV, args(iv(1, 0, 0), 3.0), iv(0, 10, 0), ""},
		{pgoid.F_INTERVAL_DIV, args(iv(12, 0, 0), 7.0), iv(1, 21, 10*h+17*pgdt.UsecsPerMinute+8534400), ""},
		{pgoid.F_INTERVAL_DIV, args(iv(0, 10, 0), 0.5), iv(0, 20, 0), ""},
		{pgoid.F_INTERVAL_DIV, args(iv(0, 3, 0), 2.0), iv(0, 1, 12*h), ""},
		{pgoid.F_INTERVAL_DIV, args(iv(0, 1, 0), -1.0), iv(0, -1, 0), ""},
		{pgoid.F_INTERVAL_DIV, args(iv(0, 1, 0), 0.0), nil, errDiv},
		{pgoid.F_INTERVAL_DIV, args(iv(0, 1, 0), "NaN"), nil, errIvRange},
		{pgoid.F_INTERVAL_MUL, args(iv(0, 1, 0), "NaN"), nil, errIvRange},
		{pgoid.F_INTERVAL_MUL, args(iv(0, 0, 1), 1e30), nil, errIvRange},
		{pgoid.F_INTERVAL_MUL, args(iv(1, 0, 0), 1e30), nil, errIvRange},
		{pgoid.F_INTERVAL_MUL, args(iv(0, 1, 0), 1e30), nil, errIvRange},
		{pgoid.F_INTERVAL_MUL, args(noEnd, 2.0), noEnd, ""},
		{pgoid.F_INTERVAL_MUL, args(noEnd, -1.0), noBegin, ""},
		{pgoid.F_INTERVAL_MUL, args(noEnd, 0.0), nil, errIvRange},
		{pgoid.F_INTERVAL_MUL, args(iv(0, 1, 0), math.Inf(1)), noEnd, ""},
		{pgoid.F_INTERVAL_MUL, args(iv(0, -1, 0), math.Inf(1)), noBegin, ""},
		{pgoid.F_INTERVAL_MUL, args(iv(0, 0, 0), math.Inf(1)), nil, errIvRange},
		{pgoid.F_INTERVAL_DIV, args(noEnd, 2.0), noEnd, ""},
		{pgoid.F_INTERVAL_DIV, args(noEnd, -2.0), noBegin, ""},
		{pgoid.F_INTERVAL_DIV, args(noEnd, math.Inf(1)), nil, errIvRange},
		{pgoid.F_INTERVAL_DIV, args(iv(0, 1, 0), math.Inf(1)), iv(0, 0, 0), ""},
	})
}

func TestJustify(t *testing.T) {
	const h = pgdt.UsecsPerHour
	iv := ivBytes
	noEnd := pgdt.IntervalSend(pgdt.IntervalNoEnd)
	runCases(t, []fcase{
		{pgoid.F_JUSTIFY_HOURS, args(iv(0, 1, 50*h)), iv(0, 3, 2*h), ""},
		{pgoid.F_JUSTIFY_HOURS, args(iv(0, 0, -27*h)), iv(0, -1, -3*h), ""},
		{pgoid.F_JUSTIFY_HOURS, args(iv(0, 1, -1*h)), iv(0, 0, 23*h), ""},
		{pgoid.F_JUSTIFY_HOURS, args(iv(0, math.MaxInt32, 24*h)), nil, errIvRange},
		{pgoid.F_JUSTIFY_HOURS, args(noEnd), noEnd, ""},
		{pgoid.F_JUSTIFY_DAYS, args(iv(12, 65, 0)), iv(14, 5, 0), ""},
		{pgoid.F_JUSTIFY_DAYS, args(iv(0, -65, 0)), iv(-2, -5, 0), ""},
		{pgoid.F_JUSTIFY_DAYS, args(iv(math.MaxInt32, 30, 0)), nil, errIvRange},
		{pgoid.F_JUSTIFY_INTERVAL, args(iv(1, 0, -1*h)), iv(0, 29, 23*h), ""},
		{pgoid.F_JUSTIFY_INTERVAL, args(iv(-1, 31, 0)), iv(0, 1, 0), ""},
		{pgoid.F_JUSTIFY_INTERVAL, args(iv(0, 1, 50*h)), iv(0, 3, 2*h), ""},
		{pgoid.F_JUSTIFY_INTERVAL, args(iv(-1, 0, 1*h)), iv(0, -29, -23*h), ""},
		{pgoid.F_JUSTIFY_INTERVAL, args(iv(math.MaxInt32, 0, 30*24*h)), nil, errIvRange},
		{pgoid.F_JUSTIFY_INTERVAL, args(noEnd), noEnd, ""},
	})
}

func TestAge(t *testing.T) {
	const h = pgdt.UsecsPerHour
	iv := ivBytes
	noEnd, noBegin := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	la, _ := pgdt.LookupZone("America/Los_Angeles")
	// age borrows from the month of the earlier timestamp, so 2024-03-31 less 2024-02-29 is a month and 2 days
	runCases(t, []fcase{
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(utc(2024, 3, 31, 0, 0), utc(2024, 2, 29, 0, 0)), iv(1, 2, 0), ""},
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(utc(2024, 1, 1, 0, 0), utc(2024, 3, 31, 12, 0)), iv(-2, -30, -12*h), ""},
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(utc(2000, 2, 29, 0, 0), utc(1999, 12, 31, 23, 59)+59500000), iv(1, 28, 500000), ""},
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(int64(math.MaxInt64), utc(2024, 1, 1, 0, 0)), noEnd, ""},
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(utc(2024, 1, 1, 0, 0), int64(math.MaxInt64)), noBegin, ""},
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(int64(math.MaxInt64), int64(math.MaxInt64)), nil, errIvRange},
		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, args(int64(math.MinInt64), int64(math.MinInt64)), nil, errIvRange},
		{pgoid.F_AGE_TIMESTAMPTZ_TIMESTAMPTZ, args(int64(math.MaxInt64), int64(math.MinInt64)), noEnd, ""},
		{pgoid.F_AGE_TIMESTAMPTZ_TIMESTAMPTZ, args(int64(math.MaxInt64), int64(math.MaxInt64)), nil, errIvRange},
	})
	// age of timestamptz works on the local times of the session zone: 2024-03-10 12:00 PDT less
	// 2024-03-09 12:00 PST is a day, though 23 hours apart
	runCasesIn(t, &pgfunc.Ctx{Env: &pgtypes.Env{Zone: la}}, []fcase{
		{pgoid.F_AGE_TIMESTAMPTZ_TIMESTAMPTZ, args(utc(2024, 3, 10, 19, 0), utc(2024, 3, 9, 20, 0)), iv(0, 1, 0), ""},
	})
}

func TestMakeFunctions(t *testing.T) {
	const h = pgdt.UsecsPerHour
	i := func(v ...int) []pgtypes.Datum {
		out := make([]pgtypes.Datum, len(v))
		for k, x := range v {
			out[k] = int64(x)
		}
		return out
	}
	with := func(a []pgtypes.Datum, more ...pgtypes.Datum) []pgtypes.Datum { return append(a, more...) }
	date := func(y, m, d int) int64 { return int64(pgdt.Date2J(y, m, d) - pgdt.PostgresEpochJDate) }
	iv := ivBytes
	la, _ := pgdt.LookupZone("America/Los_Angeles")

	runCases(t, []fcase{
		{pgoid.F_MAKE_DATE, i(2024, 2, 29), date(2024, 2, 29), ""},
		{pgoid.F_MAKE_DATE, i(-44, 3, 15), date(-43, 3, 15), ""}, // 44 BC is year -43
		{pgoid.F_MAKE_DATE, i(2023, 2, 29), nil, "22008 date field value out of range: 2023-02-29"},
		{pgoid.F_MAKE_DATE, i(0, 1, 1), nil, "22008 date field value out of range: 0-01-01"},
		{pgoid.F_MAKE_DATE, i(2024, 13, 1), nil, "22008 date field value out of range: 2024-13-01"},
		{pgoid.F_MAKE_DATE, i(5874898, 1, 1), nil, "22008 date out of range: 5874898-01-01"},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 2, 29, 13, 45), 1.5), utc(2024, 2, 29, 13, 45) + 1500000, ""},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 24, 0), 0.0), utc(2024, 1, 2, 0, 0), ""},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 24, 0), 1.0), nil, "22008 time field value out of range: 24:00:01"},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 0, 60), 0.0), nil, "22008 time field value out of range: 0:60:00"},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 0, 0), 60.0), utc(2024, 1, 1, 0, 1), ""}, // sec = 60 is allowed
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 0, 0), 60.5), nil, "22008 time field value out of range: 0:00:60.5"},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 0, 0), math.Inf(-1)), nil, "22008 time field value out of range: 0:00:-Infinity"},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 1, 1, 0, 0), math.NaN()), nil, "22008 time field value out of range: 0:00:NaN"},
		{pgoid.F_MAKE_TIMESTAMP, with(i(2024, 2, 30, 0, 0), 0.0), nil, "22008 date field value out of range: 2024-02-30"},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, "Europe/Berlin"), utc(2024, 7, 1, 10, 0), ""},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, "+05:30"), utc(2024, 7, 1, 6, 30), ""},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, "Mars/Base"), nil, `22023 time zone "Mars/Base" not recognized`},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, "MSK"), utc(2024, 7, 1, 9, 0), ""}, // a dynamic abbreviation, as parse_sane_timezone resolves it
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, "XXX3YYY,M3.2.0,M11.1.0"), utc(2024, 7, 1, 14, 0), ""},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, strings.Repeat("A", 300)), nil, `22023 time zone "` + strings.Repeat("A", 255) + `" not recognized`}, // clipped to TZ_STRLEN_MAX

		// make_interval with all seven arguments; the defaults are the analyzer's
		{pgoid.F_MAKE_INTERVAL, with(i(1, 2, 3, 4, 5, 6), 7.5), iv(14, 25, 5*h+6*pgdt.UsecsPerMinute+7500000), ""},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, 0, 0, 0, 0), 0.0), iv(0, 0, 0), ""},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, 0, 0, 0, 0), 1.25), iv(0, 0, 1250000), ""},
		{pgoid.F_MAKE_INTERVAL, with(i(178956971, 0, 0, 0, 0, 0), 0.0), nil, errIvRange},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, math.MaxInt32, 0, 0, 0), 0.0), nil, errIvRange},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, 0, math.MaxInt32, 0, 0), 0.0), iv(0, math.MaxInt32, 0), ""},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, 1, math.MaxInt32, 0, 0), 0.0), nil, errIvRange},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, 0, 0, 0, 0), math.Inf(1)), nil, errIvRange},
		{pgoid.F_MAKE_INTERVAL, with(i(0, 0, 0, 0, 0, 0), "NaN"), nil, errIvRange},

		// to_timestamp(float8): seconds since 1970-01-01 UTC
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(0.0), utc(1970, 1, 1, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(1719835200.5), utc(2024, 7, 1, 12, 0) + 500000, ""},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(-1e9), utc(1938, 4, 24, 22, 13) + 20000000, ""},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(math.Inf(1)), int64(math.MaxInt64), ""},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(math.Inf(-1)), int64(math.MinInt64), ""},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args("NaN"), nil, "22008 timestamp cannot be NaN"},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(1e20), nil, `22008 timestamp out of range: "1e+20"`},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(-1.2345678e20), nil, `22008 timestamp out of range: "-1.23457e+20"`},
		{pgoid.F_TO_TIMESTAMP_FLOAT8, args(1e-7), utc(1970, 1, 1, 0, 0), ""}, // rounds to the microsecond
	})

	// make_timestamptz reads the fields in the session zone, in a gap and an overlap as timestamptz(timestamp)
	runCasesIn(t, &pgfunc.Ctx{Env: &pgtypes.Env{Zone: la}}, []fcase{
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8, with(i(2024, 7, 1, 12, 0), 0.0), utc(2024, 7, 1, 19, 0), ""},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8, with(i(2024, 3, 10, 2, 30), 0.0), utc(2024, 3, 10, 10, 30), ""},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8, with(i(2024, 11, 3, 1, 30), 0.0), utc(2024, 11, 3, 9, 30), ""},
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, with(i(2024, 7, 1, 12, 0), 0.0, "Europe/Berlin"), utc(2024, 7, 1, 10, 0), ""},
	})
}

// TestFormatG pins formatG to printf's %g with the precision of 6, and to snprintf's NaN and Infinity.
func TestFormatG(t *testing.T) {
	for _, c := range []struct {
		f    float64
		want string
	}{
		{0, "0"}, {math.Copysign(0, -1), "-0"}, {0.5, "0.5"}, {100000, "100000"}, {123456, "123456"}, {1234567, "1.23457e+06"},
		{999999.5, "1e+06"}, {0.0001, "0.0001"}, {0.00001, "1e-05"}, {1e20, "1e+20"}, {-1.2345678e20, "-1.23457e+20"},
		{1e100, "1e+100"}, {1.5e-300, "1.5e-300"}, {60.5, "60.5"}, {5, "5"},
		{math.NaN(), "NaN"}, {math.Inf(1), "Infinity"}, {math.Inf(-1), "-Infinity"},
	} {
		if got := pgfunc.FormatG(c.f); got != c.want {
			t.Errorf("formatG(%v) = %q, want %q", c.f, got, c.want)
		}
	}
}
