package pgfunc_test

import (
	"math"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

const (
	dInf, dMinf = int64(math.MaxInt32), int64(math.MinInt32)
	tInf, tMinf = int64(math.MaxInt64), int64(math.MinInt64)
)

// The expected values are the answers of PostgreSQL 18.7 as recorded in
// tests/golden/types/datetime/clock_cmp.out, or follow from the C code that each case names.
func TestDateTimeFunctions(t *testing.T) {
	lastDate := int64(pgdt.Date2J(5874897, 12, 31) - pgdt.PostgresEpochJDate) // the last valid date
	lastTs := int64(pgdt.EndTimestamp - 1)                                    // 294276-12-31 23:59:59.999999
	firstTs := int64(pgdt.MinTimestamp)                                       // 4714-11-24 00:00:00 BC
	firstDate := int64(pgdt.Date2J(-4713, 11, 24) - pgdt.PostgresEpochJDate)
	eq, ne, lt, le, gt, ge, cmp := 0, 1, 2, 3, 4, 5, 6
	sameDate := [7]int32{pgoid.F_DATE_EQ, pgoid.F_DATE_NE, pgoid.F_DATE_LT, pgoid.F_DATE_LE, pgoid.F_DATE_GT, pgoid.F_DATE_GE, pgoid.F_DATE_CMP}
	sameTs := [7]int32{pgoid.F_TIMESTAMP_EQ, pgoid.F_TIMESTAMP_NE, pgoid.F_TIMESTAMP_LT, pgoid.F_TIMESTAMP_LE, pgoid.F_TIMESTAMP_GT, pgoid.F_TIMESTAMP_GE, pgoid.F_TIMESTAMP_CMP}
	sameTz := [7]int32{pgoid.F_TIMESTAMPTZ_EQ, pgoid.F_TIMESTAMPTZ_NE, pgoid.F_TIMESTAMPTZ_LT, pgoid.F_TIMESTAMPTZ_LE, pgoid.F_TIMESTAMPTZ_GT, pgoid.F_TIMESTAMPTZ_GE, pgoid.F_TIMESTAMPTZ_CMP}
	dts := [7]int32{pgoid.F_DATE_EQ_TIMESTAMP, pgoid.F_DATE_NE_TIMESTAMP, pgoid.F_DATE_LT_TIMESTAMP, pgoid.F_DATE_LE_TIMESTAMP, pgoid.F_DATE_GT_TIMESTAMP, pgoid.F_DATE_GE_TIMESTAMP, pgoid.F_DATE_CMP_TIMESTAMP}
	tds := [7]int32{pgoid.F_TIMESTAMP_EQ_DATE, pgoid.F_TIMESTAMP_NE_DATE, pgoid.F_TIMESTAMP_LT_DATE, pgoid.F_TIMESTAMP_LE_DATE, pgoid.F_TIMESTAMP_GT_DATE, pgoid.F_TIMESTAMP_GE_DATE, pgoid.F_TIMESTAMP_CMP_DATE}
	dtz := [7]int32{pgoid.F_DATE_EQ_TIMESTAMPTZ, pgoid.F_DATE_NE_TIMESTAMPTZ, pgoid.F_DATE_LT_TIMESTAMPTZ, pgoid.F_DATE_LE_TIMESTAMPTZ, pgoid.F_DATE_GT_TIMESTAMPTZ, pgoid.F_DATE_GE_TIMESTAMPTZ, pgoid.F_DATE_CMP_TIMESTAMPTZ}
	tzd := [7]int32{pgoid.F_TIMESTAMPTZ_EQ_DATE, pgoid.F_TIMESTAMPTZ_NE_DATE, pgoid.F_TIMESTAMPTZ_LT_DATE, pgoid.F_TIMESTAMPTZ_LE_DATE, pgoid.F_TIMESTAMPTZ_GT_DATE, pgoid.F_TIMESTAMPTZ_GE_DATE, pgoid.F_TIMESTAMPTZ_CMP_DATE}
	ttz := [7]int32{pgoid.F_TIMESTAMP_EQ_TIMESTAMPTZ, pgoid.F_TIMESTAMP_NE_TIMESTAMPTZ, pgoid.F_TIMESTAMP_LT_TIMESTAMPTZ, pgoid.F_TIMESTAMP_LE_TIMESTAMPTZ, pgoid.F_TIMESTAMP_GT_TIMESTAMPTZ, pgoid.F_TIMESTAMP_GE_TIMESTAMPTZ, pgoid.F_TIMESTAMP_CMP_TIMESTAMPTZ}
	tzt := [7]int32{pgoid.F_TIMESTAMPTZ_EQ_TIMESTAMP, pgoid.F_TIMESTAMPTZ_NE_TIMESTAMP, pgoid.F_TIMESTAMPTZ_LT_TIMESTAMP, pgoid.F_TIMESTAMPTZ_LE_TIMESTAMP, pgoid.F_TIMESTAMPTZ_GT_TIMESTAMP, pgoid.F_TIMESTAMPTZ_GE_TIMESTAMP, pgoid.F_TIMESTAMPTZ_CMP_TIMESTAMP}
	b := func(v bool) pgtypes.Datum { return boolInt(v) }

	runCases(t, []fcase{
		// same type, over the infinities
		{sameDate[gt], args(dInf, lastDate), b(true), ""},
		{sameDate[lt], args(dMinf, firstDate), b(true), ""},
		{sameDate[eq], args(dInf, dInf), b(true), ""},
		{sameDate[cmp], args(dMinf, dInf), int64(-1), ""},
		{sameTs[ge], args(tInf, lastTs), b(true), ""},
		{sameTs[ne], args(tMinf, firstTs), b(true), ""},
		{sameTs[cmp], args(tInf, tInf), int64(0), ""},
		{sameTz[le], args(lastTs, tInf), b(true), ""},
		{sameTz[cmp], args(tInf, tMinf), int64(1), ""},

		// date against timestamp (date.c:808): the last date is past the finite timestamps
		{dts[gt], args(lastDate, lastTs), b(true), ""},
		{dts[lt], args(lastDate, tInf), b(true), ""},
		{dts[eq], args(dInf, tInf), b(true), ""},
		{dts[eq], args(dMinf, tMinf), b(true), ""},
		{dts[lt], args(dMinf, firstTs), b(true), ""},
		{dts[cmp], args(int64(8825), int64(8825)*pgdt.UsecsPerDay+1), int64(-1), ""},
		{tds[lt], args(tMinf, firstDate), b(true), ""},
		{tds[lt], args(lastTs, lastDate), b(true), ""},
		{tds[cmp], args(tInf, lastDate), int64(1), ""},
		{tds[eq], args(int64(8825)*pgdt.UsecsPerDay, int64(8825)), b(true), ""},

		// date against timestamptz, in UTC (the zone of DefaultEnv)
		{dtz[gt], args(lastDate, lastTs), b(true), ""},
		{dtz[lt], args(lastDate, tInf), b(true), ""},
		{dtz[eq], args(dMinf, tMinf), b(true), ""},
		{dtz[ne], args(dInf, tMinf), b(true), ""},
		{tzd[lt], args(lastTs, lastDate), b(true), ""},
		{tzd[gt], args(tInf, lastDate), b(true), ""},
		{tzd[cmp], args(int64(8825)*pgdt.UsecsPerDay, int64(8825)), int64(0), ""},

		// timestamp against timestamptz
		{ttz[eq], args(int64(100), int64(100)), b(true), ""},
		{ttz[eq], args(tInf, tInf), b(true), ""},
		{ttz[lt], args(tMinf, firstTs), b(true), ""},
		{tzt[gt], args(tInf, lastTs), b(true), ""},
		{tzt[cmp], args(int64(5), int64(7)), int64(-1), ""},

		// larger and smaller (date.c:532, timestamp.c:2819)
		{pgoid.F_DATE_LARGER, args(int64(1), int64(2)), int64(2), ""},
		{pgoid.F_DATE_SMALLER, args(int64(1), int64(2)), int64(1), ""},
		{pgoid.F_DATE_LARGER, args(dMinf, dInf), dInf, ""},
		{pgoid.F_TIMESTAMP_LARGER, args(int64(0), tInf), tInf, ""},
		{pgoid.F_TIMESTAMP_SMALLER, args(tMinf, int64(0)), tMinf, ""},
		{pgoid.F_TIMESTAMPTZ_SMALLER, args(int64(3), int64(2)), int64(2), ""},

		// isfinite (date.c:524, timestamp.c:2151)
		{pgoid.F_ISFINITE_DATE, args(lastDate), b(true), ""},
		{pgoid.F_ISFINITE_DATE, args(dInf), b(false), ""},
		{pgoid.F_ISFINITE_DATE, args(dMinf), b(false), ""},
		{pgoid.F_ISFINITE_TIMESTAMP, args(tMinf), b(false), ""},
		{pgoid.F_ISFINITE_TIMESTAMPTZ, args(lastTs), b(true), ""},

		// date arithmetic (date.c:552-593)
		{pgoid.F_DATE_PLI, args(int64(10), int64(5)), int64(15), ""},
		{pgoid.F_DATE_MII, args(int64(10), int64(5)), int64(5), ""},
		{pgoid.F_INTEGER_PL_DATE, args(int64(5), int64(10)), int64(15), ""},
		{pgoid.F_DATE_PLI, args(dInf, int64(1)), dInf, ""},
		{pgoid.F_DATE_MII, args(dMinf, int64(5)), dMinf, ""},
		{pgoid.F_DATE_PLI, args(lastDate, int64(1)), nil, "22008 date out of range"},
		{pgoid.F_DATE_MII, args(firstDate, int64(1)), nil, "22008 date out of range"},
		{pgoid.F_DATE_PLI, args(int64(math.MaxInt32-1), int64(math.MaxInt32)), nil, "22008 date out of range"},
		{pgoid.F_DATE_MII, args(int64(-5), int64(math.MinInt32)), nil, "22008 date out of range"},
		{pgoid.F_DATE_MI, args(int64(60), int64(0)), int64(60), ""},
		{pgoid.F_DATE_MI, args(dInf, int64(0)), nil, "22008 cannot subtract infinite dates"},
		{pgoid.F_DATE_MI, args(int64(0), dMinf), nil, "22008 cannot subtract infinite dates"},

		// casts (date.c:629, :1348, :1362; timestamp.c:6460, :6539)
		{pgoid.F_TIMESTAMP_DATE, args(int64(8825)), int64(8825) * pgdt.UsecsPerDay, ""},
		{pgoid.F_TIMESTAMP_DATE, args(dInf), tInf, ""},
		{pgoid.F_TIMESTAMP_DATE, args(dMinf), tMinf, ""},
		{pgoid.F_TIMESTAMP_DATE, args(lastDate), nil, "22008 date out of range for timestamp"},
		{pgoid.F_TIMESTAMPTZ_DATE, args(lastDate), nil, "22008 date out of range for timestamp"},
		{pgoid.F_DATE_TIMESTAMP, args(tInf), dInf, ""},
		{pgoid.F_DATE_TIMESTAMP, args(tMinf), dMinf, ""},
		{pgoid.F_DATE_TIMESTAMP, args(int64(8825)*pgdt.UsecsPerDay + 13*pgdt.UsecsPerHour), int64(8825), ""},
		{pgoid.F_DATE_TIMESTAMP, args(int64(-1)), int64(-1), ""},
		{pgoid.F_DATE_TIMESTAMPTZ, args(int64(8825)*pgdt.UsecsPerDay + 13*pgdt.UsecsPerHour), int64(8825), ""},
		{pgoid.F_TIMESTAMPTZ_TIMESTAMP, args(int64(77)), int64(77), ""},
		{pgoid.F_TIMESTAMPTZ_TIMESTAMP, args(tInf), tInf, ""},
		{pgoid.F_TIMESTAMP_TIMESTAMPTZ, args(int64(77)), int64(77), ""},
		{pgoid.F_TIMESTAMP_TIMESTAMPTZ, args(tMinf), tMinf, ""},

		// the scale casts (timestamp.c:347, :870)
		{pgoid.F_TIMESTAMP_TIMESTAMP_INT4, args(int64(1_123_456), int64(3)), int64(1_123_000), ""},
		{pgoid.F_TIMESTAMP_TIMESTAMP_INT4, args(int64(1_500_000), int64(0)), int64(2_000_000), ""},
		{pgoid.F_TIMESTAMP_TIMESTAMP_INT4, args(tInf, int64(2)), tInf, ""},
		{pgoid.F_TIMESTAMP_TIMESTAMP_INT4, args(int64(1_123_456), int64(-1)), int64(1_123_456), ""},
		{pgoid.F_TIMESTAMPTZ_TIMESTAMPTZ_INT4, args(int64(1_126_000), int64(2)), int64(1_130_000), ""},
		{pgoid.F_TIMESTAMP_TIMESTAMP_INT4, args(lastTs, int64(5)), int64(pgdt.EndTimestamp), ""}, // rounds up to 294277-01-01 without error (clock_cmp.out)
	})
}

func boolInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

// A timestamp and a timestamptz are compared at the instant of the session zone (timestamp.c:2388).
func TestDateTimeZoneComparisons(t *testing.T) {
	// UTC-7: 05:00 local is 12:00 UTC.
	ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: pgdt.FixedZone(7 * 3600)}}
	noon := int64(8825)*pgdt.UsecsPerDay + 12*pgdt.UsecsPerHour
	five := int64(8825)*pgdt.UsecsPerDay + 5*pgdt.UsecsPerHour
	day := int64(8825)
	for _, c := range []struct {
		oid  int32
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		{pgoid.F_TIMESTAMP_EQ_TIMESTAMPTZ, args(five, noon), int64(1)},
		{pgoid.F_TIMESTAMPTZ_EQ_TIMESTAMP, args(noon, five), int64(1)},
		{pgoid.F_TIMESTAMP_CMP_TIMESTAMPTZ, args(five, noon+1), int64(-1)},
		// the day starts at 07:00 UTC: 06:00 UTC is before it, 12:00 UTC after
		{pgoid.F_DATE_LT_TIMESTAMPTZ, args(day, int64(8825)*pgdt.UsecsPerDay+6*pgdt.UsecsPerHour), int64(0)},
		{pgoid.F_DATE_LT_TIMESTAMPTZ, args(day, noon), int64(1)},
		{pgoid.F_TIMESTAMPTZ_EQ_DATE, args(int64(8825)*pgdt.UsecsPerDay+7*pgdt.UsecsPerHour, day), int64(1)},
		// a timestamptz of 2024-02-29 23:00 UTC is 2024-02-29 16:00 local; 2024-03-01 03:00 UTC is still the 29th
		{pgoid.F_DATE_TIMESTAMPTZ, args(int64(8825)*pgdt.UsecsPerDay + 27*pgdt.UsecsPerHour), day},
		{pgoid.F_TIMESTAMP_TIMESTAMPTZ, args(noon), five}, // timestamp(timestamptz)
		{pgoid.F_TIMESTAMPTZ_TIMESTAMP, args(five), noon}, // timestamptz(timestamp)
		{pgoid.F_TIMESTAMPTZ_DATE, args(day), int64(8825)*pgdt.UsecsPerDay + 7*pgdt.UsecsPerHour},
	} {
		got, ok, err := ctx.Call(uint32(c.oid), 0, c.args)
		if !ok || err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("function %d(%v) = %#v, %v, %v; want %#v", c.oid, c.args, got, ok, err, c.want)
		}
	}
}

// A timestamp that the zone moves past the end of the range of timestamptz compares as larger than
// every finite timestamptz (timestamp.c:2388) and casts to an error (timestamp.c:6478).
func TestTimestampZoneOverflow(t *testing.T) {
	lastTs := int64(pgdt.EndTimestamp - 1)
	utcMinus1 := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: pgdt.FixedZone(3600)}} // local 23:00 is 00:00 UTC the next day
	_, _, err := utcMinus1.Call(pgoid.F_TIMESTAMPTZ_TIMESTAMP, 0, args(lastTs))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Message != "timestamp out of range" {
		t.Errorf("timestamptz(timestamp) at the end of the range = %v; want timestamp out of range", err)
	}
	for _, c := range []struct {
		oid  int32
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		{pgoid.F_TIMESTAMP_GT_TIMESTAMPTZ, args(lastTs, lastTs), int64(1)},
		{pgoid.F_TIMESTAMP_LT_TIMESTAMPTZ, args(lastTs, tInf), int64(1)},
		{pgoid.F_TIMESTAMPTZ_LT_TIMESTAMP, args(lastTs, lastTs), int64(1)},
	} {
		got, _, err := utcMinus1.Call(uint32(c.oid), 0, c.args)
		if err != nil || got != c.want {
			t.Errorf("function %d(%v) = %v, %v; want %v", c.oid, c.args, got, err, c.want)
		}
	}
}

func TestHelperSQLValueDateTime(t *testing.T) {
	// 2024-02-29 13:45:01.123456 UTC
	const xact = int64(762529501123456)
	ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Clock: &pgdt.Clock{Xact: xact, Stmt: xact}, Zone: pgdt.FixedZone(7 * 3600)}}
	local := xact - 7*pgdt.UsecsPerHour
	runHelpers(t, ctx, []hcase{
		{-11, args(int64(0)), int64(8825), ""},                                    // CURRENT_DATE
		{-11, args(int64(3)), xact, ""},                                           // CURRENT_TIMESTAMP
		{-11, args(int64(4), int64(0)), xact - 123456 + 0, ""},                    // CURRENT_TIMESTAMP(0)
		{-11, args(int64(4), int64(3)), xact - 456, ""},                           // CURRENT_TIMESTAMP(3)
		{-11, args(int64(7)), local, ""},                                          // LOCALTIMESTAMP
		{-11, args(int64(8), int64(1)), local - 23456, ""},                        // LOCALTIMESTAMP(1)
		{-11, args(int64(1)), pgdt.TimeTzPack(24301123456, 7*3600), ""},           // CURRENT_TIME: 06:45:01.123456 at 7 hours west
		{-11, args(int64(2), int64(0)), pgdt.TimeTzPack(24301000000, 7*3600), ""}, // CURRENT_TIME(0)
		{-11, args(int64(5)), int64(24301123456), ""},                             // LOCALTIME
		{-11, args(int64(6), int64(3)), int64(24301123000), ""},                   // LOCALTIME(3)
	})
	// CURRENT_DATE reads the zone: 20:00 UTC is already the next day at UTC+5
	late := int64(8825)*pgdt.UsecsPerDay + 20*pgdt.UsecsPerHour
	ahead := &pgfunc.Ctx{Env: &pgtypes.Env{Clock: &pgdt.Clock{Xact: late}, Zone: pgdt.FixedZone(-5 * 3600)}}
	runHelpers(t, ahead, []hcase{{-11, args(int64(0)), int64(8826), ""}})
}

func TestClockFunctions(t *testing.T) {
	clock := &pgdt.Clock{Xact: 1000, Stmt: 2000}
	ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Clock: clock}}
	for _, c := range []struct {
		oid  int32
		want int64
	}{{pgoid.F_NOW, 1000}, {pgoid.F_TRANSACTION_TIMESTAMP, 1000}, {pgoid.F_STATEMENT_TIMESTAMP, 2000}} {
		got, ok, err := ctx.Call(uint32(c.oid), 0, nil)
		if !ok || err != nil || got != c.want {
			t.Errorf("function %d() = %v, %v, %v; want %d", c.oid, got, ok, err, c.want)
		}
	}
	before := pgdt.Now()
	got, _, err := ctx.Call(pgoid.F_CLOCK_TIMESTAMP, 0, nil)
	if after := pgdt.Now(); err != nil || got.(int64) < before || got.(int64) > after {
		t.Errorf("clock_timestamp() = %v, %v; want between %d and %d", got, err, before, after)
	}
	// "%a %b %d %H:%M:%S", the microseconds, then "%Y %Z" (timestamp.c:1691), in the session zone.
	got, _, err = ctx.Call(pgoid.F_TIMEOFDAY, 0, nil)
	if s, _ := got.(string); err != nil || !regexp.MustCompile(`^(Sun|Mon|Tue|Wed|Thu|Fri|Sat) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d\d \d\d:\d\d:\d\d\.\d{6} \d{4} UTC$`).MatchString(s) {
		t.Errorf("timeofday() = %q, %v", s, err)
	}
	la, _ := pgdt.LookupZone("America/Los_Angeles")
	ctx.Env = &pgtypes.Env{Zone: la}
	got, _, _ = ctx.Call(pgoid.F_TIMEOFDAY, 0, nil)
	if s, _ := got.(string); !regexp.MustCompile(`^\w{3} \w{3} \d\d \d\d:\d\d:\d\d\.\d{6} \d{4} P[SD]T$`).MatchString(s) {
		t.Errorf("timeofday() in America/Los_Angeles = %q", s)
	}
}

func TestPgSleep(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	got, ok, err := ctx.Call(pgoid.F_PG_SLEEP, 0, args(0.01))
	if !ok || err != nil || got != "" {
		t.Errorf("pg_sleep(0.01) = %#v, %v, %v", got, ok, err)
	}
	cancel := pgerr.New(pgerr.QueryCanceled, "canceling statement due to user request")
	ctx.Cancel = func() error { return cancel }
	_, _, err = ctx.Call(pgoid.F_PG_SLEEP, 0, args(60.0))
	if err != cancel {
		t.Errorf("pg_sleep(60) with a pending cancel = %v; want the cancel error", err)
	}
}

// utc is the timestamp of a UTC time in microseconds since 2000-01-01.
func utc(y int, m time.Month, d, h, mi int) int64 {
	return time.Date(y, m, d, h, mi, 0, 0, time.UTC).Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).Microseconds()
}

// In a real zone, a local time in the gap of a spring-forward transition takes the offset before it, and one in
// the overlap of a fall-back transition the offset after it (DetermineTimeZoneOffset, datetime.c:1626). The
// expected instants follow from America/Los_Angeles: PST is UTC-8 and PDT UTC-7, the change on 2024-03-10 is
// at 02:00 local and the one on 2024-11-03 at 02:00 PDT.
func TestDateTimeDST(t *testing.T) {
	la, ok := pgdt.LookupZone("America/Los_Angeles")
	if !ok {
		t.Fatal("no America/Los_Angeles")
	}
	ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: la}}
	gap := utc(2024, 3, 10, 2, 30)     // local 02:30 does not exist
	overlap := utc(2024, 11, 3, 1, 30) // local 01:30 happens twice
	day := func(y int, m time.Month, d int) int64 { return utc(y, m, d, 0, 0) / pgdt.UsecsPerDay }
	for _, c := range []struct {
		name string
		oid  int32
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		{"timestamptz(gap)", pgoid.F_TIMESTAMPTZ_TIMESTAMP, args(gap), utc(2024, 3, 10, 10, 30)},        // 02:30 PST, shown as 03:30 PDT
		{"timestamptz(overlap)", pgoid.F_TIMESTAMPTZ_TIMESTAMP, args(overlap), utc(2024, 11, 3, 9, 30)}, // the second 01:30, PST
		{"timestamp(03:30 PDT)", pgoid.F_TIMESTAMP_TIMESTAMPTZ, args(utc(2024, 3, 10, 10, 30)), utc(2024, 3, 10, 3, 30)},
		{"timestamp(first 01:30)", pgoid.F_TIMESTAMP_TIMESTAMPTZ, args(utc(2024, 11, 3, 8, 30)), overlap},
		{"timestamp(second 01:30)", pgoid.F_TIMESTAMP_TIMESTAMPTZ, args(utc(2024, 11, 3, 9, 30)), overlap},
		{"timestamptz(date, spring)", pgoid.F_TIMESTAMPTZ_DATE, args(day(2024, 3, 10)), utc(2024, 3, 10, 8, 0)},
		{"timestamptz(date, fall)", pgoid.F_TIMESTAMPTZ_DATE, args(day(2024, 11, 3)), utc(2024, 11, 3, 7, 0)},
		{"date(timestamptz) before midnight PST", pgoid.F_DATE_TIMESTAMPTZ, args(utc(2024, 3, 10, 7, 59)), day(2024, 3, 9)},
		{"date(timestamptz) at midnight PST", pgoid.F_DATE_TIMESTAMPTZ, args(utc(2024, 3, 10, 8, 0)), day(2024, 3, 10)},
		// timestamp = timestamptz converts the timestamp: the gap time equals the instant 10:30 UTC, the
		// overlap time only the second 01:30
		{"gap = 10:30 UTC", pgoid.F_TIMESTAMP_EQ_TIMESTAMPTZ, args(gap, utc(2024, 3, 10, 10, 30)), int64(1)},
		{"gap = 09:30 UTC", pgoid.F_TIMESTAMP_EQ_TIMESTAMPTZ, args(gap, utc(2024, 3, 10, 9, 30)), int64(0)},
		{"overlap = second", pgoid.F_TIMESTAMPTZ_EQ_TIMESTAMP, args(utc(2024, 11, 3, 9, 30), overlap), int64(1)},
		{"overlap = first", pgoid.F_TIMESTAMPTZ_EQ_TIMESTAMP, args(utc(2024, 11, 3, 8, 30), overlap), int64(0)},
		{"overlap cmp first", pgoid.F_TIMESTAMP_CMP_TIMESTAMPTZ, args(overlap, utc(2024, 11, 3, 8, 30)), int64(1)},
		// a date is the start of its day in the zone
		{"date = midnight PST", pgoid.F_DATE_EQ_TIMESTAMPTZ, args(day(2024, 3, 10), utc(2024, 3, 10, 8, 0)), int64(1)},
		{"date < midnight PST + 1", pgoid.F_DATE_LT_TIMESTAMPTZ, args(day(2024, 3, 10), utc(2024, 3, 10, 8, 1)), int64(1)},
		{"midnight PDT = date", pgoid.F_TIMESTAMPTZ_EQ_DATE, args(utc(2024, 11, 3, 7, 0), day(2024, 11, 3)), int64(1)},
		{"midnight PST < date", pgoid.F_TIMESTAMPTZ_LT_DATE, args(utc(2024, 11, 3, 6, 59), day(2024, 11, 3)), int64(1)},
	} {
		got, _, err := ctx.Call(uint32(c.oid), 0, c.args)
		if err != nil || got != c.want {
			t.Errorf("%s: function %d(%v) = %v, %v; want %v", c.name, c.oid, c.args, got, err, c.want)
		}
	}
}
