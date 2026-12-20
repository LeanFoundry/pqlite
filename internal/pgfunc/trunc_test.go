package pgfunc_test

import (
	"math"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values are the answers of PostgreSQL 18.7: those of tests/golden/types/datetime/trunc_zone.out,
// or recorded from the reference server in the environment of the golden tests (America/Los_Angeles,
// IntervalStyle postgres_verbose) for the cases that file does not hold. The timestamps are given as
// the fields of the local time, with the astronomical year (1 BC is 0).

// truncTs is the timestamp (or timestamptz) of the fields of a UTC time.
func truncTs(year, mon, day, hour, min, sec int, usec int64) int64 {
	return int64(pgdt.Date2J(year, mon, day)-pgdt.PostgresEpochJDate)*pgdt.UsecsPerDay +
		pgdt.Time2T(hour, min, sec, usec)
}

func truncCtx(t *testing.T, zone string) *pgfunc.Ctx {
	t.Helper()
	z, ok := pgdt.LookupZone(zone)
	if !ok {
		t.Fatalf("no zone %s", zone)
	}
	return &pgfunc.Ctx{Env: &pgtypes.Env{Zone: z, IntervalStyle: "postgres_verbose"}}
}

func TestDateTruncTimestamp(t *testing.T) {
	const tsOID = pgoid.F_DATE_TRUNC_TEXT_TIMESTAMP
	in := truncTs(2024, 8, 15, 13, 45, 1, 123456)
	day := func(y, m, d int) int64 { return truncTs(y, m, d, 0, 0, 0, 0) }
	inf, minf := int64(math.MaxInt64), int64(math.MinInt64)
	runCasesIn(t, truncCtx(t, "America/Los_Angeles"), []fcase{
		{tsOID, args("year", in), day(2024, 1, 1), ""},
		{tsOID, args("quarter", in), day(2024, 7, 1), ""},
		{tsOID, args("month", in), day(2024, 8, 1), ""},
		{tsOID, args("week", in), day(2024, 8, 12), ""},
		{tsOID, args("day", in), day(2024, 8, 15), ""},
		{tsOID, args("hour", in), truncTs(2024, 8, 15, 13, 0, 0, 0), ""},
		{tsOID, args("minute", in), truncTs(2024, 8, 15, 13, 45, 0, 0), ""},
		{tsOID, args("second", in), truncTs(2024, 8, 15, 13, 45, 1, 0), ""},
		{tsOID, args("milliseconds", in), truncTs(2024, 8, 15, 13, 45, 1, 123000), ""},
		{tsOID, args("microseconds", in), in, ""},
		{tsOID, args("decade", in), day(2020, 1, 1), ""},
		{tsOID, args("century", in), day(2001, 1, 1), ""},
		{tsOID, args("millennium", in), day(2001, 1, 1), ""},
		// the spellings of deltatktbl, in any case
		{tsOID, args("YEAR", in), day(2024, 1, 1), ""},
		{tsOID, args("Seconds", in), truncTs(2024, 8, 15, 13, 45, 1, 0), ""},
		{tsOID, args("qtr", in), day(2024, 7, 1), ""},
		{tsOID, args("mon", in), day(2024, 8, 1), ""},
		{tsOID, args("yrs", in), day(2024, 1, 1), ""},
		{tsOID, args("d", in), day(2024, 8, 15), ""},
		{tsOID, args("w", in), day(2024, 8, 12), ""},
		{tsOID, args("h", in), truncTs(2024, 8, 15, 13, 0, 0, 0), ""},
		{tsOID, args("usecs", in), in, ""},
		// the week: ISO weeks that belong to the neighbouring year, and the ends of the range
		{tsOID, args("week", day(2021, 1, 3)), day(2020, 12, 28), ""},
		{tsOID, args("week", day(2024, 12, 30)), day(2024, 12, 30), ""},
		{tsOID, args("week", day(2026, 1, 1)), day(2025, 12, 29), ""},
		{tsOID, args("week", day(294276, 12, 31)), day(294276, 12, 25), ""},
		{tsOID, args("week", day(1, 1, 1)), day(1, 1, 1), ""},
		{tsOID, args("week", day(-4713, 11, 24)), day(-4713, 11, 24), ""},
		{tsOID, args("week", day(-4713, 11, 25)), day(-4713, 11, 24), ""},
		// BC: the first year of the century (-99 is 100 BC), the decade (-50 is 51 BC) and the millennium
		{tsOID, args("century", day(-43, 3, 15)), day(-99, 1, 1), ""},
		{tsOID, args("decade", day(-43, 3, 15)), day(-50, 1, 1), ""},
		{tsOID, args("millennium", day(0, 1, 1)), day(-999, 1, 1), ""},
		{tsOID, args("century", day(1, 6, 1)), day(1, 1, 1), ""},
		{tsOID, args("decade", day(0, 6, 1)), day(0, 1, 1), ""},
		{tsOID, args("millennium", day(294276, 12, 31)), day(294001, 1, 1), ""},
		// a result outside the range of timestamps
		{tsOID, args("millennium", day(-4712, 1, 1)), nil, errTsRange},
		{tsOID, args("year", day(-4713, 11, 25)), nil, errTsRange},
		// infinities come back for every unit the type has, and the errors for the others are those of a finite value
		{tsOID, args("YEAR", inf), inf, ""},
		{tsOID, args("Hour", minf), minf, ""},
		{tsOID, args("week", inf), inf, ""},
		{tsOID, args("microseconds", minf), minf, ""},
		{tsOID, args("timezone", day(2024, 8, 15)), nil, `0A000 unit "timezone" not supported for type timestamp without time zone`},
		{tsOID, args("timezone", inf), nil, `0A000 unit "timezone" not supported for type timestamp without time zone`},
		{tsOID, args("dow", inf), nil, `22023 unit "dow" not recognized for type timestamp without time zone`},
		{tsOID, args("fortnight", day(2024, 8, 15)), nil, `22023 unit "fortnight" not recognized for type timestamp without time zone`},
		{tsOID, args("", day(2024, 8, 15)), nil, `22023 unit "" not recognized for type timestamp without time zone`},
		// the unit is cut to NAMEDATALEN-1 bytes, as downcase_truncate_identifier does
		{tsOID, args(strings.Repeat("X", 100), in), nil, `22023 unit "` + strings.Repeat("x", 63) + `" not recognized for type timestamp without time zone`},
	})
}

func TestDateTruncTimestamptz(t *testing.T) {
	const tzOID, zoneOID = pgoid.F_DATE_TRUNC_TEXT_TIMESTAMPTZ, pgoid.F_DATE_TRUNC_TEXT_TIMESTAMPTZ_TEXT
	u := func(y, mon, d, h, mi int) int64 { return truncTs(y, mon, d, h, mi, 0, 0) }
	inf, minf := int64(math.MaxInt64), int64(math.MinInt64)
	// Los_Angeles changes at 02:00 PST on 2024-03-10 and at 02:00 PDT on 2024-11-03
	runCasesIn(t, truncCtx(t, "America/Los_Angeles"), []fcase{
		{tzOID, args("day", u(2024, 3, 10, 20, 0)), u(2024, 3, 10, 8, 0), ""},    // 2024-03-10 12:00 PDT: midnight was PST
		{tzOID, args("day", u(2024, 11, 3, 19, 0)), u(2024, 11, 3, 7, 0), ""},    // 2024-11-03 12:00 PST: midnight was PDT
		{tzOID, args("day", u(2024, 11, 3, 9, 30)), u(2024, 11, 3, 7, 0), ""},    // the second 01:30
		{tzOID, args("hour", u(2024, 11, 3, 9, 30)), u(2024, 11, 3, 9, 0), ""},   // the second 01:30 is PST
		{tzOID, args("hour", u(2024, 11, 3, 8, 30)), u(2024, 11, 3, 8, 0), ""},   // the first 01:30 is PDT
		{tzOID, args("hour", u(2024, 3, 10, 10, 30)), u(2024, 3, 10, 10, 0), ""}, // 03:30 PDT
		{tzOID, args("hour", u(2024, 3, 10, 9, 30)), u(2024, 3, 10, 9, 0), ""},   // 01:30 PST
		{tzOID, args("month", u(2024, 7, 1, 2, 0)), u(2024, 6, 1, 7, 0), ""},
		{tzOID, args("week", u(2024, 7, 1, 12, 0)), u(2024, 7, 1, 7, 0), ""},
		{tzOID, args("week", u(2024, 3, 11, 8, 0)), u(2024, 3, 11, 7, 0), ""},
		{tzOID, args("quarter", u(2024, 5, 17, 5, 0)), u(2024, 4, 1, 7, 0), ""},
		{tzOID, args("year", u(2024, 8, 15, 5, 0)), u(2024, 1, 1, 8, 0), ""},
		{tzOID, args("us", truncTs(2024, 1, 1, 0, 0, 0, 123456)), truncTs(2024, 1, 1, 0, 0, 0, 123456), ""},
		{tzOID, args("ms", truncTs(2024, 1, 1, 8, 0, 0, 123456)), truncTs(2024, 1, 1, 8, 0, 0, 123000), ""},
		{tzOID, args("Seconds", truncTs(2024, 1, 1, 8, 0, 0, 123456)), u(2024, 1, 1, 8, 0), ""},
		// after the last transition that the zone data lists: the rule of the footer
		{tzOID, args("day", u(2045, 3, 12, 19, 0)), u(2045, 3, 12, 8, 0), ""},
		{tzOID, args("day", u(2045, 11, 5, 19, 0)), u(2045, 11, 5, 7, 0), ""},
		{tzOID, args("hour", u(2045, 11, 5, 9, 30)), u(2045, 11, 5, 9, 0), ""},
		// the end of the range: the day starts before it
		{tzOID, args("day", u(294276, 12, 31, 23, 0)), u(294276, 12, 31, 8, 0), ""},
		{tzOID, args("year", inf), inf, ""},
		{tzOID, args("week", minf), minf, ""},
		{tzOID, args("timezone", inf), nil, `0A000 unit "timezone" not supported for type timestamp with time zone`},
		{tzOID, args("foo", inf), nil, `22023 unit "foo" not recognized for type timestamp with time zone`},
		{tzOID, args("foo", u(2024, 1, 1, 0, 0)), nil, `22023 unit "foo" not recognized for type timestamp with time zone`},

		// a zone argument: a full name, an abbreviation, a POSIX offset
		{zoneOID, args("day", u(2024, 7, 1, 2, 0), "Asia/Tokyo"), u(2024, 6, 30, 15, 0), ""},
		{zoneOID, args("month", u(2024, 7, 1, 2, 0), "UTC"), u(2024, 7, 1, 0, 0), ""},
		{zoneOID, args("day", u(2024, 7, 1, 2, 0), "MSK"), u(2024, 6, 30, 21, 0), ""}, // a dynamic abbreviation is its zone, Europe/Moscow
		{zoneOID, args("day", u(2024, 3, 31, 12, 0), "Europe/London"), u(2024, 3, 31, 0, 0), ""},
		{zoneOID, args("day", u(2024, 3, 10, 10, 30), "Europe/London"), u(2024, 3, 10, 0, 0), ""},
		{zoneOID, args("day", u(2024, 3, 31, 1, 30), "Europe/London"), u(2024, 3, 31, 0, 0), ""},
		{zoneOID, args("day", u(2024, 10, 27, 0, 30), "Europe/London"), u(2024, 10, 26, 23, 0), ""}, // 01:30 BST, the midnight was BST
		{zoneOID, args("day", u(2024, 10, 27, 12, 30), "Europe/London"), u(2024, 10, 26, 23, 0), ""},
		{zoneOID, args("day", u(2024, 10, 27, 23, 30), "Europe/London"), u(2024, 10, 26, 23, 0), ""},
		{zoneOID, args("hour", u(2024, 10, 27, 1, 30), "Europe/London"), u(2024, 10, 27, 1, 0), ""},   // the second 01:30, GMT
		{zoneOID, args("hour", u(2024, 10, 27, 0, 30), "Europe/London"), u(2024, 10, 27, 0, 0), ""},   // the first 01:30, BST
		{zoneOID, args("week", u(2024, 10, 28, 0, 30), "Europe/London"), u(2024, 10, 28, 0, 0), ""},   // Monday
		{zoneOID, args("week", u(2024, 10, 27, 23, 30), "Europe/London"), u(2024, 10, 20, 23, 0), ""}, // Sunday: the Monday before, in BST
		{zoneOID, args("day", u(2024, 3, 10, 8, 0), "America/New_York"), u(2024, 3, 10, 5, 0), ""},
		{zoneOID, args("day", u(2024, 7, 1, 12, 0), "EST"), u(2024, 7, 1, 5, 0), ""},
		{zoneOID, args("day", u(2024, 7, 1, 12, 0), "BST"), u(2024, 6, 30, 23, 0), ""},
		{zoneOID, args("day", u(2024, 7, 1, 12, 0), "+05:30"), u(2024, 7, 1, 5, 30), ""}, // a POSIX name: five and a half hours west
		{zoneOID, args("hour", inf, "UTC"), inf, ""},
		// the zone is looked up first, then the unit
		{zoneOID, args("day", inf, "Mars"), nil, `22023 time zone "Mars" not recognized`},
		{zoneOID, args("foo", inf, "UTC"), nil, `22023 unit "foo" not recognized for type timestamp with time zone`},
		{zoneOID, args("foo", inf, "Mars"), nil, `22023 time zone "Mars" not recognized`},
		{zoneOID, args("day", u(2024, 7, 1, 0, 0), "Mars/Olympus"), nil, `22023 time zone "Mars/Olympus" not recognized`},
		{zoneOID, args("day", u(2024, 7, 1, 0, 0), ""), nil, `22023 time zone "" not recognized`},
		// the zone name is cut to TZ_STRLEN_MAX bytes before it is looked up
		{zoneOID, args("day", u(2024, 7, 1, 0, 0), strings.Repeat("x", 300)), nil, `22023 time zone "` + strings.Repeat("x", 255) + `" not recognized`},
		// the range
		{zoneOID, args("day", u(-4713, 11, 24, 1, 0), "Asia/Tokyo"), nil, errTsRange},
		{zoneOID, args("year", u(-4713, 11, 25, 0, 0), "UTC"), nil, errTsRange},
		{zoneOID, args("day", u(294276, 12, 31, 23, 0), "Asia/Tokyo"), u(294276, 12, 31, 15, 0), ""},
	})
	// in UTC, the abbreviation sets and session zone do not change what a full name means
	runCasesIn(t, truncCtx(t, "UTC"), []fcase{
		{tzOID, args("day", u(2024, 3, 10, 20, 0)), u(2024, 3, 10, 0, 0), ""},
		{zoneOID, args("day", u(2024, 3, 10, 20, 0), "America/Los_Angeles"), u(2024, 3, 10, 8, 0), ""},
	})
}

func TestDateTruncInterval(t *testing.T) {
	const oid = pgoid.F_DATE_TRUNC_TEXT_INTERVAL
	const h = pgdt.UsecsPerHour
	iv := ivBytes
	inf, minf := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	runCases(t, []fcase{
		// 3 years 14 mons 40 days 25:59:59.5
		{oid, args("year", iv(3*12+14, 40, 25*h+59*pgdt.UsecsPerMinute+59500000)), iv(4*12, 0, 0), ""},
		{oid, args("month", iv(3*12+14, 40, 0)), iv(4*12+2, 0, 0), ""},
		{oid, args("quarter", iv(3*12+14, 40, 0)), iv(4*12, 0, 0), ""},
		{oid, args("day", iv(0, 40, 25*h)), iv(0, 40, 0), ""},
		{oid, args("hour", iv(0, 0, 25*h+59*pgdt.UsecsPerMinute+59500000)), iv(0, 0, 25*h), ""},
		{oid, args("minute", iv(0, 0, -(25*h+59*pgdt.UsecsPerMinute+59500000))), iv(0, 0, -(25*h + 59*pgdt.UsecsPerMinute)), ""},
		{oid, args("second", iv(0, 0, 1500000)), iv(0, 0, 1000000), ""},
		{oid, args("decade", iv(25*12, 0, 0)), iv(20*12, 0, 0), ""},
		{oid, args("century", iv(-1234*12+5, 0, 0)), iv(-1200*12, 0, 0), ""},
		{oid, args("millennium", iv(-3*12+14, 0, 0)), iv(0, 0, 0), ""},
		{oid, args("millennium", iv(2500*12, 7, 0)), iv(2000*12, 0, 0), ""},
		{oid, args("mil", iv(0, 5, 0)), iv(0, 0, 0), ""},
		{oid, args("quarter", iv(-12-5, 0, 0)), iv(-12-3, 0, 0), ""}, // C division truncates toward zero
		{oid, args("millisecond", iv(0, 0, -1234500)), iv(0, 0, -1234000), ""},
		{oid, args("us", iv(1, 2, 3)), iv(1, 2, 3), ""},
		// infinite intervals, for every unit the type has
		{oid, args("hour", inf), inf, ""},
		{oid, args("YEAR", minf), minf, ""},
		{oid, args("microsecond", inf), inf, ""},
		{oid, args("foo", inf), nil, `22023 unit "foo" not recognized for type interval`},
		{oid, args("timezone", iv(0, 1, 0)), nil, `0A000 unit "timezone" not supported for type interval`},
		{oid, args("timezone", inf), nil, `0A000 unit "timezone" not supported for type interval`},
		{oid, args("week", iv(0, 15, 0)), nil, `0A000 unit "week" not supported for type interval`},
		{oid, args("week", inf), nil, `0A000 unit "week" not supported for type interval`},
		{oid, args("dow", iv(0, 15, 0)), nil, `22023 unit "dow" not recognized for type interval`},
	})

	// only the week has the detail
	for _, sp := range [][]byte{iv(0, 15, 0), inf} {
		_, _, err := (&pgfunc.Ctx{Env: pgtypes.DefaultEnv()}).Call(pgoid.F_DATE_TRUNC_TEXT_INTERVAL, 0, args("week", sp))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Detail != "Months usually have fractional weeks." {
			t.Errorf("date_trunc('week', interval) = %v, want the detail about fractional weeks", err)
		}
	}
	_, _, err := (&pgfunc.Ctx{Env: pgtypes.DefaultEnv()}).Call(pgoid.F_DATE_TRUNC_TEXT_INTERVAL, 0, args("timezone", iv(0, 15, 0)))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Detail != "" {
		t.Errorf("date_trunc('timezone', interval) = %v, want no detail", err)
	}
}

func TestDateBin(t *testing.T) {
	const tsOID, tzOID = pgoid.F_DATE_BIN_INTERVAL_TIMESTAMP_TIMESTAMP, pgoid.F_DATE_BIN_INTERVAL_TIMESTAMPTZ_TIMESTAMPTZ
	const h, min = pgdt.UsecsPerHour, pgdt.UsecsPerMinute
	iv := ivBytes
	u := func(y, mon, d, hh, mi int) int64 { return truncTs(y, mon, d, hh, mi, 0, 0) }
	inf, minf := int64(math.MaxInt64), int64(math.MinInt64)
	infIv, minfIv := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	lo, hi := int64(pgdt.MinTimestamp), int64(pgdt.EndTimestamp-1)
	// timestamp_bin and timestamptz_bin are the same code
	for _, oid := range []int32{tsOID, tzOID} {
		runCases(t, []fcase{
			{oid, args(iv(0, 0, 15*min), truncTs(2024, 8, 15, 13, 47, 11, 0), u(2024, 1, 1, 0, 0)), u(2024, 8, 15, 13, 45), ""},
			{oid, args(iv(0, 0, h), u(2024, 8, 15, 13, 47), u(2024, 1, 1, 0, 30)), u(2024, 8, 15, 13, 30), ""},
			{oid, args(iv(0, 1, h), u(2024, 5, 5, 3, 0), u(2024, 1, 1, 0, 0)), u(2024, 5, 5, 0, 0), ""}, // 25-hour bins
			// the origin is after the timestamp: round toward -infinity
			{oid, args(iv(0, 1, 0), u(2024, 8, 15, 13, 47), u(2030, 1, 1, 0, 0)), u(2024, 8, 15, 0, 0), ""},
			{oid, args(iv(0, 0, 10*pgdt.UsecsPerSec), truncTs(1999, 12, 31, 23, 59, 59, 500000), u(2000, 1, 1, 0, 0)), truncTs(1999, 12, 31, 23, 59, 50, 0), ""},
			{oid, args(iv(0, 1, 0), u(2000, 1, 1, 0, 0), u(2024, 1, 1, 5, 0)), u(1999, 12, 31, 5, 0), ""},
			{oid, args(iv(0, 0, 1), truncTs(2024, 1, 1, 0, 0, 0, 3), u(2024, 1, 1, 0, 0)), truncTs(2024, 1, 1, 0, 0, 0, 3), ""},
			{oid, args(iv(0, 1, 0), u(2024, 8, 15, 0, 0), u(2024, 8, 15, 0, 0)), u(2024, 8, 15, 0, 0), ""},
			{oid, args(iv(0, 1, 0), lo, lo), lo, ""},
			// the stride
			{oid, args(iv(0, 0, 0), u(2024, 8, 15, 0, 0), u(2024, 1, 1, 0, 0)), nil, "22008 stride must be greater than zero"},
			{oid, args(iv(0, 0, -h), u(2024, 8, 15, 0, 0), u(2024, 1, 1, 0, 0)), nil, "22008 stride must be greater than zero"},
			{oid, args(iv(0, -1, h), u(2024, 8, 15, 0, 0), u(2024, 1, 1, 0, 0)), nil, "22008 stride must be greater than zero"}, // 23 hours less than nothing
			{oid, args(iv(1, 0, 0), u(2024, 8, 15, 0, 0), u(2024, 1, 1, 0, 0)), nil, "0A000 timestamps cannot be binned into intervals containing months or years"},
			{oid, args(infIv, u(2024, 8, 15, 0, 0), u(2024, 1, 1, 0, 0)), nil, "22008 timestamps cannot be binned into infinite intervals"},
			{oid, args(minfIv, u(2024, 8, 15, 0, 0), u(2024, 1, 1, 0, 0)), nil, "22008 timestamps cannot be binned into infinite intervals"},
			{oid, args(iv(0, 1, 0), u(2024, 8, 15, 0, 0), inf), nil, "22008 origin out of range"},
			{oid, args(iv(0, 1, 0), u(2024, 8, 15, 0, 0), minf), nil, "22008 origin out of range"},
			// an infinite timestamp comes back before anything else is looked at
			{oid, args(iv(0, 1, 0), inf, u(2024, 1, 1, 0, 0)), inf, ""},
			{oid, args(iv(0, 1, 0), minf, inf), minf, ""},
			{oid, args(infIv, inf, u(2024, 1, 1, 0, 0)), inf, ""},
			{oid, args(iv(1, 0, 0), minf, u(2024, 1, 1, 0, 0)), minf, ""},
			// overflow of the stride, of the difference, and of the result
			{oid, args(iv(0, math.MaxInt32, math.MaxInt64), u(2024, 1, 1, 0, 0), u(2024, 1, 1, 0, 0)), nil, errIvRange},
			{oid, args(iv(0, math.MaxInt32, 0), u(2024, 1, 1, 0, 0), u(2024, 1, 1, 0, 0)), nil, errIvRange},
			{oid, args(iv(0, 1, 0), lo, hi), nil, errIvRange},
			{oid, args(iv(0, 1, 0), lo, lo+1), nil, errTsRange},
		})
	}
	// the bins of a timestamptz are of absolute time, in any session zone
	runCasesIn(t, truncCtx(t, "America/Los_Angeles"), []fcase{
		{tzOID, args(iv(0, 1, 0), u(2024, 7, 1, 2, 0), u(2024, 1, 1, 0, 0)), u(2024, 7, 1, 0, 0), ""},
		{tzOID, args(iv(0, 0, 6*h), u(2024, 3, 10, 19, 30), u(2001, 1, 1, 8, 0)), u(2024, 3, 10, 14, 0), ""},
	})
}

func TestTimeZoneFunctions(t *testing.T) {
	const (
		tsZone  = pgoid.F_TIMEZONE_TEXT_TIMESTAMP       // timezone(text, timestamp) is a timestamptz
		tzZone  = pgoid.F_TIMEZONE_TEXT_TIMESTAMPTZ     // timezone(text, timestamptz) is a timestamp
		tsIzone = pgoid.F_TIMEZONE_INTERVAL_TIMESTAMP   // timezone(interval, timestamp)
		tzIzone = pgoid.F_TIMEZONE_INTERVAL_TIMESTAMPTZ // timezone(interval, timestamptz)
	)
	const h = pgdt.UsecsPerHour
	u := func(y, mon, d, hh, mi int) int64 { return truncTs(y, mon, d, hh, mi, 0, 0) }
	jul := u(2024, 7, 1, 12, 0)
	inf, minf := int64(math.MaxInt64), int64(math.MinInt64)
	lo, hi := int64(pgdt.MinTimestamp), int64(pgdt.EndTimestamp-1)
	iv := ivBytes
	runCasesIn(t, truncCtx(t, "America/Los_Angeles"), []fcase{
		// timestamp AT TIME ZONE: the timestamp is a local time of the zone, the result an instant
		{tsZone, args("UTC", jul), jul, ""},
		{tsZone, args("Asia/Tokyo", jul), u(2024, 7, 1, 3, 0), ""},
		{tsZone, args("america/los_angeles", jul), u(2024, 7, 1, 19, 0), ""},
		{tsZone, args("EST5EDT", jul), u(2024, 7, 1, 16, 0), ""},
		{tsZone, args(":posixrules", jul), u(2024, 7, 1, 16, 0), ""},
		{tsZone, args("posix/europe/berlin", jul), u(2024, 7, 1, 10, 0), ""},
		{tsZone, args("é5ü,M3.2.0,M11.1.0", jul), u(2024, 7, 1, 16, 0), ""},
		{tsZone, args("PST8PDT", jul), u(2024, 7, 1, 19, 0), ""},
		// a gap takes the offset before it, an overlap the offset after it
		{tsZone, args("America/New_York", u(2024, 3, 10, 2, 30)), u(2024, 3, 10, 7, 30), ""},
		{tsZone, args("America/New_York", u(2024, 11, 3, 1, 30)), u(2024, 11, 3, 6, 30), ""},
		{tsZone, args("America/Los_Angeles", u(2024, 3, 10, 2, 30)), u(2024, 3, 10, 10, 30), ""},
		{tsZone, args("America/Los_Angeles", u(2024, 3, 10, 3, 0)), u(2024, 3, 10, 10, 0), ""},
		{tsZone, args("America/Los_Angeles", u(2024, 11, 3, 1, 30)), u(2024, 11, 3, 9, 30), ""},
		{tsZone, args("America/Los_Angeles", u(2024, 11, 3, 2, 0)), u(2024, 11, 3, 10, 0), ""},
		{tsZone, args("Europe/London", u(2024, 3, 10, 2, 30)), u(2024, 3, 10, 2, 30), ""},
		{tsZone, args("Europe/London", u(2024, 3, 31, 1, 30)), u(2024, 3, 31, 1, 30), ""},
		{tsZone, args("Europe/London", u(2024, 10, 27, 1, 30)), u(2024, 10, 27, 1, 30), ""},
		{tsZone, args("Europe/London", u(2024, 7, 1, 12, 0)), u(2024, 7, 1, 11, 0), ""},
		// after the last transition that the zone data lists, and before the first
		{tsZone, args("America/Los_Angeles", u(2045, 3, 12, 2, 30)), u(2045, 3, 12, 10, 30), ""},
		{tsZone, args("America/Los_Angeles", u(2045, 11, 5, 1, 30)), u(2045, 11, 5, 9, 30), ""},
		{tsZone, args("America/Los_Angeles", u(1901, 6, 1, 12, 0)), u(1901, 6, 1, 20, 0), ""},
		{tsZone, args("Europe/London", u(1850, 6, 1, 12, 0)), u(1850, 6, 1, 12, 0), ""},
		// abbreviations come before zone names, in any case
		{tsZone, args("PST", jul), u(2024, 7, 1, 20, 0), ""},
		{tsZone, args("pdt", jul), u(2024, 7, 1, 19, 0), ""},
		{tsZone, args("MST", jul), u(2024, 7, 1, 19, 0), ""},
		{tsZone, args("GMT", jul), jul, ""},
		{tsZone, args("utc", jul), jul, ""},
		{tsZone, args("Z", jul), jul, ""},
		{tsZone, args("BST", jul), u(2024, 7, 1, 11, 0), ""},
		{tsZone, args("cest", jul), u(2024, 7, 1, 10, 0), ""},
		// POSIX specifications: the sign counts hours west of Greenwich
		{tsZone, args("+05", jul), u(2024, 7, 1, 17, 0), ""},
		{tsZone, args("5", jul), u(2024, 7, 1, 17, 0), ""},
		{tsZone, args("+25", jul), u(2024, 7, 2, 13, 0), ""},
		{tsZone, args("<+0330>-03:30", jul), u(2024, 7, 1, 8, 30), ""},
		{tsZone, args("-07:30:15", jul), truncTs(2024, 7, 1, 4, 29, 45, 0), ""},
		{tsZone, args("UTC+3", jul), u(2024, 7, 1, 15, 0), ""},
		{tsZone, args("XYZ-3", jul), u(2024, 7, 1, 9, 0), ""},
		{tsZone, args("", jul), nil, `22023 time zone "" not recognized`},
		{tsZone, args("Mars/Olympus", jul), nil, `22023 time zone "Mars/Olympus" not recognized`},
		{tsZone, args("foo", jul), nil, `22023 time zone "foo" not recognized`},
		{tsZone, args(strings.Repeat("x", 300), jul), nil, `22023 time zone "` + strings.Repeat("x", 255) + `" not recognized`},
		// an infinity comes back unread, even for a zone that does not exist
		{tsZone, args("UTC", inf), inf, ""},
		{tsZone, args("Mars", minf), minf, ""},
		// the range
		{tsZone, args("-05", lo), nil, errTsRange},
		{tsZone, args("Asia/Tokyo", lo), nil, errTsRange},
		{tsZone, args("+05", lo), lo + 5*h, ""},
		{tsZone, args("-05", u(294276, 12, 31, 23, 0)), u(294276, 12, 31, 18, 0), ""},
		{tsZone, args("+05", hi), nil, errTsRange},

		// timestamptz AT TIME ZONE: the result is the local time of the zone
		{tzZone, args("UTC", jul), jul, ""},
		{tzZone, args("Asia/Tokyo", jul), u(2024, 7, 1, 21, 0), ""},
		{tzZone, args("EST", jul), u(2024, 7, 1, 7, 0), ""},
		{tzZone, args("ist", jul), u(2024, 7, 1, 14, 0), ""},
		{tzZone, args("WET", u(2024, 7, 1, 19, 0)), u(2024, 7, 1, 19, 0), ""},
		{tzZone, args("AEST", u(2024, 7, 1, 19, 0)), u(2024, 7, 2, 5, 0), ""},
		{tzZone, args("Europe/London", u(2024, 3, 31, 1, 30)), u(2024, 3, 31, 2, 30), ""},
		{tzZone, args("Europe/London", u(2024, 3, 31, 0, 59)), u(2024, 3, 31, 0, 59), ""},
		{tzZone, args("Europe/London", u(2024, 10, 27, 0, 30)), u(2024, 10, 27, 1, 30), ""},
		{tzZone, args("Europe/London", u(2024, 10, 27, 1, 30)), u(2024, 10, 27, 1, 30), ""},
		{tzZone, args("America/Los_Angeles", u(2024, 3, 10, 9, 30)), u(2024, 3, 10, 1, 30), ""},
		{tzZone, args("America/Los_Angeles", u(2024, 3, 10, 10, 0)), u(2024, 3, 10, 3, 0), ""},
		{tzZone, args("America/Los_Angeles", u(2024, 11, 3, 8, 59)), u(2024, 11, 3, 1, 59), ""},
		{tzZone, args("America/Los_Angeles", u(2024, 11, 3, 9, 0)), u(2024, 11, 3, 1, 0), ""},
		{tzZone, args("America/Los_Angeles", u(1901, 6, 1, 12, 0)), u(1901, 6, 1, 4, 0), ""},
		{tzZone, args("-07:30:15", u(2024, 7, 1, 19, 0)), truncTs(2024, 7, 2, 2, 30, 15, 0), ""},
		{tzZone, args("UTC+3", u(2024, 7, 1, 19, 0)), u(2024, 7, 1, 16, 0), ""},
		{tzZone, args("XYZ-3", u(2024, 7, 1, 19, 0)), u(2024, 7, 1, 22, 0), ""},
		{tzZone, args("Mars/Olympus", jul), nil, `22023 time zone "Mars/Olympus" not recognized`},
		// timezone(text, ...) cannot resolve a dynamic abbreviation yet
		{tsZone, args("MSK", jul), u(2024, 7, 1, 9, 0), ""}, // a dynamic abbreviation: MSK is Europe/Moscow in 2024
		{tzZone, args("MSK", jul), u(2024, 7, 1, 15, 0), ""},
		{tzZone, args("UTC", inf), inf, ""},
		{tzZone, args("UTC", minf), minf, ""},
		{tzZone, args("Mars", inf), inf, ""},
		{tzZone, args("-05", hi), nil, errTsRange},
		{tzZone, args("Asia/Tokyo", lo), lo + 33539*pgdt.UsecsPerSec, ""}, // Tokyo is 9:18:59 ahead of UTC in 4714 BC
		{tzZone, args("+05", lo), nil, errTsRange},

		// an interval as the zone
		{tsIzone, args(iv(0, 0, 5*h+30*pgdt.UsecsPerMinute), jul), u(2024, 7, 1, 6, 30), ""},
		{tsIzone, args(iv(0, 0, h+5*pgdt.UsecsPerSec), jul), truncTs(2024, 7, 1, 10, 59, 55, 0), ""},
		{tsIzone, args(iv(0, 0, 4000*h), jul), jul - 4000*h, ""},
		// the whole seconds are an int in C: these wrap
		{tsIzone, args(iv(0, 0, 2000000*h), jul), truncTs(2068, 7, 17, 16, 56, 32, 0), ""},
		{tsIzone, args(iv(0, 0, 2400000000*h), jul), truncTs(2071, 3, 19, 23, 52, 32, 0), ""},
		{tsIzone, args(iv(0, 0, 2562047788*h), jul), truncTs(1958, 9, 4, 5, 28, 32, 0), ""},
		{tsIzone, args(iv(0, 0, 2562047788*h+pgdt.UsecsPerSec), jul), truncTs(1958, 9, 4, 5, 28, 31, 0), ""},
		{tzIzone, args(iv(0, 0, 2562047788*h), jul), truncTs(2090, 4, 28, 18, 31, 28, 0), ""},
		{tzIzone, args(iv(0, 0, 2562047788*h+pgdt.UsecsPerSec), jul), truncTs(2090, 4, 28, 18, 31, 29, 0), ""},
		{tsIzone, args(iv(0, 0, -30*pgdt.UsecsPerMinute-500000), jul), u(2024, 7, 1, 12, 30), ""},
		{tsIzone, args(iv(0, 0, -500000), jul), jul, ""},
		{tsIzone, args(iv(0, 0, 0), inf), inf, ""},
		{tsIzone, args(iv(0, 0, 5*h), lo), nil, errTsRange},
		{tzIzone, args(iv(0, 0, -8*h), jul), u(2024, 7, 1, 4, 0), ""},
		{tzIzone, args(iv(0, 0, h), jul), u(2024, 7, 1, 13, 0), ""},
		{tzIzone, args(iv(0, 0, -30*pgdt.UsecsPerMinute-500000), u(2024, 7, 1, 19, 0)), u(2024, 7, 1, 18, 30), ""},
		{tzIzone, args(iv(0, 0, -500000), u(2024, 7, 1, 19, 0)), u(2024, 7, 1, 19, 0), ""},
		{tzIzone, args(iv(0, 0, 0), minf), minf, ""},
		{tzIzone, args(iv(0, 0, 5*h), hi), nil, errTsRange},
		// the interval is checked after the timestamp, and printed in the IntervalStyle of the session
		{tsIzone, args(iv(0, 1, 0), jul), nil, `22023 interval time zone "@ 1 day" must not include months or days`},
		{tsIzone, args(iv(1, 0, 0), jul), nil, `22023 interval time zone "@ 1 mon" must not include months or days`},
		{tzIzone, args(iv(0, 1, h), jul), nil, `22023 interval time zone "@ 1 day 1 hour" must not include months or days`},
		{tsIzone, args(pgdt.IntervalSend(pgdt.IntervalNoBegin), jul), nil, `22023 interval time zone "-infinity" must be finite`},
		{tzIzone, args(pgdt.IntervalSend(pgdt.IntervalNoEnd), jul), nil, `22023 interval time zone "infinity" must be finite`},
		{tsIzone, args(pgdt.IntervalSend(pgdt.IntervalNoBegin), inf), inf, ""},
		{tzIzone, args(iv(1, 1, 0), minf), minf, ""},
	})

	for _, c := range []struct {
		style string
		oid   int32
		args  []pgtypes.Datum
		err   string
	}{
		{"iso_8601", tsIzone, args(iv(0, 1, 0), jul), `22023 interval time zone "P1D" must not include months or days`},
		{"sql_standard", tsIzone, args(iv(0, 1, 2*h), jul), `22023 interval time zone "1 2:00:00" must not include months or days`},
		{"sql_standard", tzIzone, args(pgdt.IntervalSend(pgdt.IntervalNoEnd), jul), `22023 interval time zone "infinity" must be finite`},
		{"postgres", tzIzone, args(iv(12, 0, 2*h), jul), `22023 interval time zone "1 year 02:00:00" must not include months or days`},
		{"", tzIzone, args(iv(0, 1, 0), jul), `22023 interval time zone "1 day" must not include months or days`},
	} {
		ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: pgdt.UTC, IntervalStyle: c.style}}
		runCasesIn(t, ctx, []fcase{{c.oid, c.args, nil, c.err}})
	}

	// the abbreviation set of the session decides what EST means
	au := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: pgdt.UTC, Abbrevs: "Australia"}}
	runCasesIn(t, au, []fcase{
		{tzZone, args("EST", u(2024, 7, 1, 19, 0)), u(2024, 7, 2, 5, 0), ""},
		{tzZone, args("AEST", u(2024, 7, 1, 19, 0)), u(2024, 7, 2, 5, 0), ""},
	})
}

func TestAtLocal(t *testing.T) {
	const atLocalTs, atLocalTz = pgoid.F_TIMEZONE_TIMESTAMP, pgoid.F_TIMEZONE_TIMESTAMPTZ
	u := func(y, mon, d, hh, mi int) int64 { return truncTs(y, mon, d, hh, mi, 0, 0) }
	inf, minf := int64(math.MaxInt64), int64(math.MinInt64)
	runCasesIn(t, truncCtx(t, "America/Los_Angeles"), []fcase{
		{atLocalTs, args(u(2024, 7, 1, 12, 0)), u(2024, 7, 1, 19, 0), ""},
		{atLocalTz, args(u(2024, 7, 1, 12, 0)), u(2024, 7, 1, 5, 0), ""},
		{atLocalTs, args(u(2024, 3, 10, 2, 30)), u(2024, 3, 10, 10, 30), ""}, // in the gap
		{atLocalTs, args(inf), inf, ""},
		{atLocalTz, args(minf), minf, ""},
	})
	runCasesIn(t, truncCtx(t, "Asia/Kolkata"), []fcase{
		{atLocalTs, args(u(2024, 7, 1, 12, 0)), u(2024, 7, 1, 6, 30), ""},
		{atLocalTz, args(u(2024, 7, 1, 12, 0)), u(2024, 7, 1, 17, 30), ""},
	})
}

func TestDateAddSubtract(t *testing.T) {
	const (
		add, addZone = pgoid.F_DATE_ADD_TIMESTAMPTZ_INTERVAL, pgoid.F_DATE_ADD_TIMESTAMPTZ_INTERVAL_TEXT
		sub, subZone = pgoid.F_DATE_SUBTRACT_TIMESTAMPTZ_INTERVAL, pgoid.F_DATE_SUBTRACT_TIMESTAMPTZ_INTERVAL_TEXT
	)
	u := func(y, mon, d, hh, mi int) int64 { return truncTs(y, mon, d, hh, mi, 0, 0) }
	iv := ivBytes
	day := iv(0, 1, 0)
	runCasesIn(t, truncCtx(t, "America/Los_Angeles"), []fcase{
		// without a zone they are timestamptz + interval and timestamptz - interval in the session zone
		{add, args(u(2024, 3, 9, 12, 0), day), u(2024, 3, 10, 11, 0), ""},
		{sub, args(u(2024, 3, 10, 20, 0), day), u(2024, 3, 9, 21, 0), ""},
		// in the zone of the third argument
		{addZone, args(u(2024, 3, 9, 12, 0), day, "Europe/London"), u(2024, 3, 10, 12, 0), ""},
		{subZone, args(u(2024, 3, 31, 12, 0), day, "Europe/London"), u(2024, 3, 30, 13, 0), ""},
		{addZone, args(u(2024, 3, 30, 1, 30), day, "Europe/London"), u(2024, 3, 31, 1, 30), ""}, // 01:30 of the 31st does not exist
		{addZone, args(u(2024, 3, 30, 1, 30), day, "EST"), u(2024, 3, 31, 1, 30), ""},
		// a dynamic abbreviation is its underlying zone (Europe/Moscow, UTC+3 in 2024)
		{addZone, args(u(2024, 1, 31, 12, 0), iv(1, 0, 0), "MSK"), u(2024, 2, 29, 12, 0), ""},
		{subZone, args(u(2024, 3, 31, 12, 0), iv(1, 0, 0), "MSK"), u(2024, 2, 29, 12, 0), ""},
		{addZone, args(u(2024, 3, 9, 12, 0), day, "Mars/Base"), nil, `22023 time zone "Mars/Base" not recognized`},
		{subZone, args(u(2024, 3, 9, 12, 0), day, "Mars/Base"), nil, `22023 time zone "Mars/Base" not recognized`},
		{subZone, args(u(2024, 3, 9, 12, 0), pgdt.IntervalSend(pgdt.IntervalNoEnd), "UTC"), int64(math.MinInt64), ""},
		{subZone, args(u(2024, 3, 9, 12, 0), iv(math.MinInt32, math.MinInt32, 0), "UTC"), nil, errIvRange},
		{addZone, args(u(294276, 12, 31, 12, 0), day, "UTC"), nil, errTsRange},
	})
}
