package pgfunc_test

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values are the answers of PostgreSQL 18.7 as recorded in
// tests/golden/types/datetime/extract.out, or follow from the C code of timestamp.c and date.c that each
// case names. Each case runs extract (numeric, the text of the number) and date_part (float8).

// mk is the timestamp of a date and time of day, in microseconds since 2000-01-01. The year is
// astronomical: 1 BC is 0.
func mk(y, mo, d, h, mi, s int, us int64) int64 {
	return int64(pgdt.Date2J(y, mo, d)-pgdt.PostgresEpochJDate)*pgdt.UsecsPerDay + pgdt.Time2T(h, mi, s, us)
}

// dayOf is the date Datum of a date.
func dayOf(y, mo, d int) int64 { return int64(pgdt.Date2J(y, mo, d) - pgdt.PostgresEpochJDate) }

// partType is the extract and date_part functions of one type.
type partType struct{ extract, part int32 }

var (
	tsPart   = partType{pgoid.F_EXTRACT_TEXT_TIMESTAMP, pgoid.F_DATE_PART_TEXT_TIMESTAMP}
	tzPart   = partType{pgoid.F_EXTRACT_TEXT_TIMESTAMPTZ, pgoid.F_DATE_PART_TEXT_TIMESTAMPTZ}
	ivPart   = partType{pgoid.F_EXTRACT_TEXT_INTERVAL, pgoid.F_DATE_PART_TEXT_INTERVAL}
	datePart = partType{pgoid.F_EXTRACT_TEXT_DATE, pgoid.F_DATE_PART_TEXT_DATE}
)

// ok gives the two cases for a unit of a value: the numeric text and the float8.
func (p partType) ok(unit string, v pgtypes.Datum, num string, flt float64) []fcase {
	return []fcase{
		{p.extract, args(unit, v), num, ""},
		{p.part, args(unit, v), flt, ""},
	}
}

// null gives the two cases for a unit that gives NULL.
func (p partType) null(unit string, v pgtypes.Datum) []fcase {
	return []fcase{{p.extract, args(unit, v), nil, ""}, {p.part, args(unit, v), nil, ""}}
}

// fail gives the two cases for a unit that is an error, with extract's message and date_part's. They are
// the same except for the date: date_part(text, date) is the SQL function that casts to timestamp.
func (p partType) fail(unit string, v pgtypes.Datum, err string) []fcase {
	return []fcase{{p.extract, args(unit, v), nil, err}, {p.part, args(unit, v), nil, err}}
}

func collect(groups ...[]fcase) []fcase {
	var all []fcase
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}

const (
	notRecTs = `22023 unit "%s" not recognized for type timestamp without time zone`
	notSupTs = `0A000 unit "%s" not supported for type timestamp without time zone`
	notSupTz = `0A000 unit "%s" not supported for type timestamp with time zone`
	notSupIv = `0A000 unit "%s" not supported for type interval`
	notRecIv = `22023 unit "%s" not recognized for type interval`
	notSupDt = `0A000 unit "%s" not supported for type date`
)

func msg(format, unit string) string { return strings.Replace(format, "%s", unit, 1) }

// Every unit of a timestamp. 2024-02-29 is a Thursday in ISO week 9, the 60th day of the year.
func TestExtractTimestampUnits(t *testing.T) {
	ts := mk(2024, 2, 29, 13, 45, 1, 123456)
	sec, fsec := 1.0, 123456.0 // the C code adds in double, so the expected values do
	p := tsPart
	runCases(t, collect(
		p.ok("year", ts, "2024", 2024),
		p.ok("month", ts, "2", 2),
		p.ok("day", ts, "29", 29),
		p.ok("hour", ts, "13", 13),
		p.ok("minute", ts, "45", 45),
		p.ok("second", ts, "1.123456", sec+fsec/1000000.0),
		p.ok("milliseconds", ts, "1123.456", sec*1000.0+fsec/1000.0),
		p.ok("microseconds", ts, "1123456", 1123456),
		p.ok("epoch", ts, "1709214301.123456", 1709214301.123456),
		p.ok("quarter", ts, "1", 1),
		p.ok("week", ts, "9", 9),
		p.ok("isoyear", ts, "2024", 2024),
		p.ok("dow", ts, "4", 4),
		p.ok("isodow", ts, "4", 4),
		p.ok("doy", ts, "60", 60),
		p.ok("decade", ts, "202", 202),
		p.ok("century", ts, "21", 21),
		p.ok("millennium", ts, "3", 3),
		// aliases, case and the 10 characters that datebsearch compares
		p.ok("YEAR", ts, "2024", 2024),
		p.ok("Yrs", ts, "2024", 2024),
		p.ok("mons", ts, "2", 2),
		p.ok("MiCrOsEcOnDs", ts, "1123456", 1123456),
		p.ok("msec", ts, "1123.456", sec*1000.0+fsec/1000.0),
		p.ok("dow", mk(2024, 3, 3, 0, 0, 0, 0), "0", 0),
		p.ok("isodow", mk(2024, 3, 3, 0, 0, 0, 0), "7", 7),
		// no zone: the fields are the UTC ones
		p.fail("timezone", ts, msg(notSupTs, "timezone")),
		p.fail("timezone_hour", ts, msg(notSupTs, "timezone_hour")),
		p.fail("timezone_minute", ts, msg(notSupTs, "timezone_minute")),
		// units that are not fields
		p.fail("foo", ts, msg(notRecTs, "foo")),
		p.fail(" year", ts, msg(notRecTs, " year")),
		p.fail("jan", ts, msg(notRecTs, "jan")),
		p.fail("now", ts, msg(notSupTs, "now")),
		p.fail("infinity", ts, msg(notSupTs, "infinity")),
		// the unit is cut to 63 bytes at a character boundary, and only ASCII letters fold
		p.fail(strings.Repeat("X", 70), ts, msg(notRecTs, strings.Repeat("x", 63))),
		p.fail(strings.Repeat("É", 40), ts, msg(notRecTs, strings.Repeat("É", 31))),
		p.fail(strings.Repeat("e", 63), ts, msg(notRecTs, strings.Repeat("e", 63))),
	))
}

// julian is the Julian day with the fraction of the day: numeric to the scale of numeric division,
// and a float8 that sums in double.
func TestExtractJulian(t *testing.T) {
	ts := mk(2024, 2, 29, 13, 45, 1, 123456)
	runCases(t, []fcase{
		{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("julian", ts), "2460370.57292966962962962963", ""},
		{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("julian", mk(2024, 2, 29, 0, 0, 0, 0)), "2460370.0000000000000000000000000000", ""},
		{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("julian", mk(2000, 1, 1, 12, 0, 0, 0)), "2451545.50000000000000000000", ""},
		{pgoid.F_EXTRACT_TEXT_TIMESTAMPTZ, args("julian", mk(2000, 1, 1, 12, 0, 0, 0)), "2451545.50000000000000000000", ""},
		{pgoid.F_EXTRACT_TEXT_DATE, args("julian", dayOf(2024, 2, 29)), "2460370", ""},
		{pgoid.F_DATE_PART_TEXT_TIMESTAMP, args("julian", mk(2000, 1, 1, 12, 0, 0, 0)), 2451545.5, ""},
		{pgoid.F_DATE_PART_TEXT_TIMESTAMPTZ, args("julian", mk(2000, 1, 1, 18, 0, 0, 0)), 2451545.75, ""},
		{pgoid.F_DATE_PART_TEXT_DATE, args("julian", dayOf(2024, 2, 29)), 2460370.0, ""},
	})
	got, _, err := (&pgfunc.Ctx{Env: pgtypes.DefaultEnv()}).Call(pgoid.F_DATE_PART_TEXT_TIMESTAMP, 0, args("julian", ts))
	if f, ok := got.(float64); err != nil || !ok || math.Abs(f-2460370.5729296696) > 1e-9 {
		t.Errorf("date_part(julian) = %v, %v", got, err)
	}
}

// The ISO year and week belong to the Thursday of the week: the week of 4 January is week 1.
func TestExtractIsoWeekBoundaries(t *testing.T) {
	var cases []fcase
	for _, c := range []struct {
		y, m, d       int
		week, isoyear int
		dow, isodow   int
		desc          string
	}{
		{2024, 12, 30, 1, 2025, 1, 1, "Monday of week 1 of 2025"},
		{2021, 1, 1, 53, 2020, 5, 5, "Friday in week 53 of 2020"},
		{2020, 12, 31, 53, 2020, 4, 4, "Thursday in week 53 of 2020"},
		{2026, 1, 1, 1, 2026, 4, 4, "Thursday in week 1 of 2026"},
		{2027, 1, 1, 53, 2026, 5, 5, "Friday in week 53 of 2026"},
		{2018, 12, 31, 1, 2019, 1, 1, "Monday in week 1 of 2019"},
		{2016, 1, 3, 53, 2015, 0, 7, "Sunday in week 53 of 2015"},
		{2015, 12, 28, 53, 2015, 1, 1, "Monday in week 53 of 2015"},
		{2019, 12, 29, 52, 2019, 0, 7, "Sunday ending 2019"},
		{2019, 12, 30, 1, 2020, 1, 1, "Monday in week 1 of 2020"},
		{2010, 1, 3, 53, 2009, 0, 7, "Sunday in week 53 of 2009"},
		{2010, 1, 4, 1, 2010, 1, 1, "Monday in week 1 of 2010"},
		// year 0 is 1 BC: 1 January of it is a Saturday of week 52 of ISO year -1, which is 2 BC
		{0, 1, 1, 52, -2, 6, 6, "1 January 1 BC"},
	} {
		ts, day := mk(c.y, c.m, c.d, 6, 0, 0, 0), dayOf(c.y, c.m, c.d)
		s := strconv.Itoa
		for _, p := range []partType{tsPart, tzPart} {
			cases = append(cases, collect(
				p.ok("week", ts, s(c.week), float64(c.week)),
				p.ok("isoyear", ts, s(c.isoyear), float64(c.isoyear)),
				p.ok("dow", ts, s(c.dow), float64(c.dow)),
				p.ok("isodow", ts, s(c.isodow), float64(c.isodow)),
			)...)
		}
		cases = append(cases, collect(
			datePart.ok("week", day, s(c.week), float64(c.week)),
			datePart.ok("isoyear", day, s(c.isoyear), float64(c.isoyear)),
		)...)
	}
	runCases(t, cases)
}

// BC years: there is no year 0, so the year 0 of the broken-down time is 1 BC and the BC fields count from
// -1. The decade and century formulas of timestamp.c:5648 and :5663 differ for the years of a BC decade.
func TestExtractBC(t *testing.T) {
	var cases []fcase
	for _, c := range []struct {
		year                          int // astronomical
		y, decade, century, millennia int
	}{
		{-44, -45, -5, -1, -1},    // 45 BC
		{0, -1, 0, -1, -1},        // 1 BC
		{-1, -2, -1, -1, -1},      // 2 BC
		{-9, -10, -1, -1, -1},     // 10 BC
		{-10, -11, -1, -1, -1},    // 11 BC
		{-11, -12, -2, -1, -1},    // 12 BC
		{-99, -100, -10, -1, -1},  // 100 BC
		{-100, -101, -10, -2, -1}, // 101 BC
		{-999, -1000, -100, -10, -1},
		{-1000, -1001, -100, -11, -2},
		{1, 1, 0, 1, 1},      // 1 AD
		{10, 10, 1, 1, 1},    // 10 AD
		{100, 100, 10, 1, 1}, // 100 AD
		{101, 101, 10, 2, 1}, // 101 AD
		{1000, 1000, 100, 10, 1},
		{1001, 1001, 100, 11, 2},
	} {
		ts, day := mk(c.year, 3, 15, 0, 0, 0, 0), dayOf(c.year, 3, 15)
		for _, p := range []partType{tsPart, tzPart} {
			cases = append(cases, collect(
				p.ok("year", ts, strconv.Itoa(c.y), float64(c.y)),
				p.ok("decade", ts, strconv.Itoa(c.decade), float64(c.decade)),
				p.ok("century", ts, strconv.Itoa(c.century), float64(c.century)),
				p.ok("millennium", ts, strconv.Itoa(c.millennia), float64(c.millennia)),
			)...)
		}
		cases = append(cases, collect(
			datePart.ok("year", day, strconv.Itoa(c.y), float64(c.y)),
			datePart.ok("decade", day, strconv.Itoa(c.decade), float64(c.decade)),
			datePart.ok("century", day, strconv.Itoa(c.century), float64(c.century)),
			datePart.ok("millennium", day, strconv.Itoa(c.millennia), float64(c.millennia)),
		)...)
	}
	bc := mk(-43, 3, 15, 0, 0, 0, 0) // 0044-03-15 BC
	cases = append(cases, collect(
		tsPart.ok("epoch", bc, "-63517824000.000000", -63517824000),
		tsPart.ok("year", bc, "-44", -44),
		tsPart.ok("decade", bc, "-5", -5),
		datePart.ok("century", dayOf(0, 1, 1), "-1", -1),
	)...)
	runCases(t, cases)
}

// An infinite timestamp gives +-Infinity for the units that grow with time, NULL for the others, and the errors
// of the finite case for a unit that is not recognized or supported.
func TestExtractInfinity(t *testing.T) {
	pinf, minf := int64(math.MaxInt64), int64(math.MinInt64)
	var cases []fcase
	for _, p := range []partType{tsPart, tzPart} {
		for _, u := range []string{"year", "decade", "century", "millennium", "julian", "isoyear", "epoch"} {
			cases = append(cases,
				fcase{p.extract, args(u, pinf), "Infinity", ""},
				fcase{p.extract, args(u, minf), "-Infinity", ""},
				fcase{p.part, args(u, pinf), math.Inf(1), ""},
				fcase{p.part, args(u, minf), math.Inf(-1), ""},
			)
		}
		for _, u := range []string{"microseconds", "milliseconds", "second", "minute", "hour", "day", "month", "quarter",
			"week", "dow", "isodow", "doy", "timezone", "timezone_hour", "timezone_minute"} {
			cases = append(cases, p.null(u, pinf)...)
			cases = append(cases, p.null(u, minf)...)
		}
	}
	cases = append(cases, collect(
		tsPart.fail("foo", pinf, msg(notRecTs, "foo")),
		tsPart.fail("jan", minf, msg(notRecTs, "jan")),
		tsPart.fail("now", pinf, msg(notSupTs, "now")),
		tzPart.fail("now", minf, msg(notSupTz, "now")),
		tzPart.fail("foo", pinf, `22023 unit "foo" not recognized for type timestamp with time zone`),

		// date
		datePart.null("day", int64(math.MaxInt32)),
		datePart.null("dow", int64(math.MinInt32)),
		[]fcase{
			{pgoid.F_EXTRACT_TEXT_DATE, args("epoch", int64(math.MaxInt32)), "Infinity", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("julian", int64(math.MinInt32)), "-Infinity", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("isoyear", int64(math.MinInt32)), "-Infinity", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("hour", int64(math.MaxInt32)), nil, msg(notSupDt, "hour")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("timezone", int64(math.MinInt32)), nil, msg(notSupDt, "timezone")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("foo", int64(math.MaxInt32)), nil, `22023 unit "foo" not recognized for type date`},
			{pgoid.F_EXTRACT_TEXT_DATE, args("now", int64(math.MaxInt32)), nil, msg(notSupDt, "now")},
			// date_part(text, date) goes through the timestamp of the date
			{pgoid.F_DATE_PART_TEXT_DATE, args("year", int64(math.MaxInt32)), math.Inf(1), ""},
			{pgoid.F_DATE_PART_TEXT_DATE, args("epoch", int64(math.MinInt32)), math.Inf(-1), ""},
			{pgoid.F_DATE_PART_TEXT_DATE, args("hour", int64(math.MinInt32)), nil, ""},
		},

		// interval: the hour and day grow with the interval, the week and month do not
		ivPart.null("minute", pgdt.IntervalSend(pgdt.IntervalNoEnd)),
		ivPart.null("week", pgdt.IntervalSend(pgdt.IntervalNoBegin)),
		ivPart.null("month", pgdt.IntervalSend(pgdt.IntervalNoEnd)),
		ivPart.null("quarter", pgdt.IntervalSend(pgdt.IntervalNoEnd)),
		ivPart.null("microseconds", pgdt.IntervalSend(pgdt.IntervalNoEnd)),
		ivPart.fail("dow", pgdt.IntervalSend(pgdt.IntervalNoEnd), msg(notSupIv, "dow")),
		ivPart.fail("timezone", pgdt.IntervalSend(pgdt.IntervalNoBegin), msg(notSupIv, "timezone")),
		ivPart.fail("foo", pgdt.IntervalSend(pgdt.IntervalNoEnd), msg(notRecIv, "foo")),
		[]fcase{
			{pgoid.F_EXTRACT_TEXT_INTERVAL, args("hour", pgdt.IntervalSend(pgdt.IntervalNoEnd)), "Infinity", ""},
			{pgoid.F_EXTRACT_TEXT_INTERVAL, args("epoch", pgdt.IntervalSend(pgdt.IntervalNoBegin)), "-Infinity", ""},
			{pgoid.F_EXTRACT_TEXT_INTERVAL, args("year", pgdt.IntervalSend(pgdt.IntervalNoBegin)), "-Infinity", ""},
			{pgoid.F_DATE_PART_TEXT_INTERVAL, args("day", pgdt.IntervalSend(pgdt.IntervalNoEnd)), math.Inf(1), ""},
			{pgoid.F_DATE_PART_TEXT_INTERVAL, args("millennium", pgdt.IntervalSend(pgdt.IntervalNoBegin)), math.Inf(-1), ""},
		},
	)...)
	runCases(t, cases)
}

// timestamp_part_common and extract_date at the ends of the ranges.
func TestExtractRangeEnds(t *testing.T) {
	last := int64(pgdt.EndTimestamp - 1) // 294276-12-31 23:59:59.999999
	first := int64(pgdt.MinTimestamp)    // 4714-11-24 00:00:00 BC
	lastDate := dayOf(5874897, 12, 31)
	firstDate := dayOf(-4713, 11, 24)
	runCases(t, collect(
		// the epoch: 9224318015999.999999 does not fit int64 microseconds from 1970, so numeric does it
		[]fcase{
			{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("epoch", last), "9224318016000.000000", ""},
			{pgoid.F_EXTRACT_TEXT_TIMESTAMPTZ, args("epoch", last), "9224318016000.000000", ""},
			{pgoid.F_DATE_PART_TEXT_TIMESTAMP, args("epoch", last), 9224318016000.0, ""},
			{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("epoch", first), "-210866803200.000000", ""},
			{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("epoch", int64(0)), "946684800.000000", ""},
			{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("epoch", mk(1969, 12, 31, 23, 59, 59, 999999)), "-0.000001", ""},
			{pgoid.F_EXTRACT_TEXT_TIMESTAMP, args("epoch", mk(1970, 1, 1, 0, 0, 0, 0)), "0.000000", ""},
		},
		tsPart.ok("year", last, "294276", 294276),
		tsPart.ok("second", last, "59.999999", 59.999999),
		tsPart.ok("year", first, "-4714", -4714),
		tsPart.ok("julian", first, "0.0000000000000000000000000000", 0),
		[]fcase{
			{pgoid.F_EXTRACT_TEXT_DATE, args("year", lastDate), "5874897", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("epoch", lastDate), "185331706992000", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("year", firstDate), "-4714", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("epoch", dayOf(1970, 1, 1)), "0", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("epoch", dayOf(1969, 12, 31)), "-86400", ""},
			{pgoid.F_EXTRACT_TEXT_DATE, args("julian", firstDate), "0", ""},
			{pgoid.F_DATE_PART_TEXT_DATE, args("year", dayOf(294276, 12, 31)), 294276.0, ""},
			// a finite date past the timestamps cannot be cast
			{pgoid.F_DATE_PART_TEXT_DATE, args("year", dayOf(294277, 1, 1)), nil, "22008 date out of range for timestamp"},
			{pgoid.F_DATE_PART_TEXT_DATE, args("year", lastDate), nil, "22008 date out of range for timestamp"},
		},
	))
}

// extract on a date has no time units, while date_part(text, date) takes them from the timestamp of the date.
func TestExtractDate(t *testing.T) {
	d := dayOf(2024, 2, 29)
	p := datePart
	runCases(t, collect(
		p.ok("year", d, "2024", 2024),
		p.ok("month", d, "2", 2),
		p.ok("day", d, "29", 29),
		p.ok("doy", d, "60", 60),
		p.ok("dow", d, "4", 4),
		p.ok("isodow", d, "4", 4),
		p.ok("week", d, "9", 9),
		p.ok("quarter", d, "1", 1),
		p.ok("decade", d, "202", 202),
		p.ok("century", d, "21", 21),
		p.ok("millennium", d, "3", 3),
		p.ok("isoyear", d, "2024", 2024),
		p.ok("epoch", d, "1709164800", 1709164800),
		p.ok("julian", d, "2460370", 2460370),
		p.ok("isoyear", dayOf(2021, 1, 1), "2020", 2020),
		[]fcase{
			{pgoid.F_EXTRACT_TEXT_DATE, args("hour", d), nil, msg(notSupDt, "hour")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("minute", d), nil, msg(notSupDt, "minute")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("second", d), nil, msg(notSupDt, "second")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("microseconds", d), nil, msg(notSupDt, "microseconds")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("timezone", d), nil, msg(notSupDt, "timezone")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("timezone_hour", d), nil, msg(notSupDt, "timezone_hour")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("now", d), nil, msg(notSupDt, "now")},
			{pgoid.F_EXTRACT_TEXT_DATE, args("foo", d), nil, `22023 unit "foo" not recognized for type date`},
			{pgoid.F_EXTRACT_TEXT_DATE, args("jan", d), nil, `22023 unit "jan" not recognized for type date`},
			{pgoid.F_DATE_PART_TEXT_DATE, args("hour", d), 0.0, ""},
			{pgoid.F_DATE_PART_TEXT_DATE, args("second", d), 0.0, ""},
			{pgoid.F_DATE_PART_TEXT_DATE, args("milliseconds", d), 0.0, ""},
			{pgoid.F_DATE_PART_TEXT_DATE, args("timezone", d), nil, msg(notSupTs, "timezone")},
			{pgoid.F_DATE_PART_TEXT_DATE, args("foo", d), nil, msg(notRecTs, "foo")},
		},
	))
}

// The fields of a timestamptz are those of the session zone, and the timezone units are its offset east of
// Greenwich: timezone in seconds, timezone_hour the whole hours and timezone_minute the minutes left, with the
// sign of C's % so that a half hour west is -30.
func TestExtractTimestamptzZones(t *testing.T) {
	zone := func(name string) *pgfunc.Ctx {
		z, ok := pgdt.LookupZone(name)
		if !ok {
			t.Fatalf("no zone %s", name)
		}
		return &pgfunc.Ctx{Env: &pgtypes.Env{Zone: z}}
	}
	jan, jul := mk(2024, 1, 1, 12, 0, 0, 0), mk(2024, 7, 1, 12, 0, 0, 0)
	p := tzPart
	// America/Los_Angeles: PST UTC-8, PDT UTC-7
	runCasesIn(t, zone("America/Los_Angeles"), collect(
		p.ok("hour", jul, "5", 5),
		p.ok("timezone", jul, "-25200", -25200),
		p.ok("timezone_hour", jul, "-7", -7),
		p.ok("timezone_minute", jul, "0", 0),
		p.ok("timezone", jan, "-28800", -28800),
		p.ok("timezone_hour", jan, "-8", -8),
		p.ok("hour", jan, "4", 4),
		p.ok("epoch", jul, "1719835200.000000", 1719835200),
		p.ok("day", mk(2024, 7, 1, 2, 0, 0, 0), "30", 30),
		p.ok("month", mk(2024, 7, 1, 2, 0, 0, 0), "6", 6),
		p.ok("doy", mk(2024, 1, 1, 7, 0, 0, 0), "365", 365),
		p.ok("year", mk(2024, 1, 1, 7, 0, 0, 0), "2023", 2023),
		p.ok("isoyear", mk(2024, 1, 1, 7, 0, 0, 0), "2023", 2023),
		p.ok("week", mk(2024, 1, 1, 7, 0, 0, 0), "52", 52),
		p.ok("julian", mk(2024, 7, 1, 7, 0, 0, 0), "2460493.0000000000000000000000000000", 2460493),
		// the change of 2024-03-10 is at 02:00 PST, 10:00 UTC; that of 2024-11-03 at 09:00 UTC
		p.ok("hour", mk(2024, 3, 10, 9, 59, 59, 0), "1", 1),
		p.ok("timezone", mk(2024, 3, 10, 9, 59, 59, 0), "-28800", -28800),
		p.ok("hour", mk(2024, 3, 10, 10, 0, 0, 0), "3", 3),
		p.ok("timezone", mk(2024, 3, 10, 10, 0, 0, 0), "-25200", -25200),
		p.ok("hour", mk(2024, 11, 3, 8, 30, 0, 0), "1", 1),
		p.ok("timezone", mk(2024, 11, 3, 8, 30, 0, 0), "-25200", -25200),
		p.ok("hour", mk(2024, 11, 3, 9, 30, 0, 0), "1", 1),
		p.ok("timezone", mk(2024, 11, 3, 9, 30, 0, 0), "-28800", -28800),
		p.ok("minute", mk(2024, 11, 3, 9, 30, 0, 0), "30", 30),
		p.fail("foo", jul, `22023 unit "foo" not recognized for type timestamp with time zone`),
		p.fail("now", jul, msg(notSupTz, "now")),
	))
	runCasesIn(t, zone("Asia/Kolkata"), collect(
		p.ok("hour", jul, "17", 17),
		p.ok("minute", jul, "30", 30),
		p.ok("timezone", jul, "19800", 19800),
		p.ok("timezone_hour", jul, "5", 5),
		p.ok("timezone_minute", jul, "30", 30),
	))
	// America/St_Johns: NST UTC-3:30, NDT UTC-2:30
	runCasesIn(t, zone("America/St_Johns"), collect(
		p.ok("timezone", jan, "-12600", -12600),
		p.ok("timezone_hour", jan, "-3", -3),
		p.ok("timezone_minute", jan, "-30", -30),
		p.ok("hour", jan, "8", 8),
		p.ok("minute", jan, "30", 30),
		p.ok("timezone", jul, "-9000", -9000),
		p.ok("timezone_hour", jul, "-2", -2),
		p.ok("timezone_minute", jul, "-30", -30),
	))
	// Australia/Lord_Howe: DST is 30 minutes, +11:00 in January and +10:30 in July
	runCasesIn(t, zone("Australia/Lord_Howe"), collect(
		p.ok("timezone", jan, "39600", 39600),
		p.ok("timezone_hour", jan, "11", 11),
		p.ok("timezone_minute", jan, "0", 0),
		p.ok("timezone", jul, "37800", 37800),
		p.ok("timezone_hour", jul, "10", 10),
		p.ok("timezone_minute", jul, "30", 30),
		p.ok("hour", jul, "22", 22),
		p.ok("minute", jul, "30", 30),
	))
	// America/New_York before 1883 is on local mean time, UTC-4:56:02: the offset has leftover seconds
	lmt := mk(1850, 1, 1, 12, 0, 0, 0)
	runCasesIn(t, zone("America/New_York"), collect(
		p.ok("timezone", lmt, "-17762", -17762),
		p.ok("timezone_hour", lmt, "-4", -4),
		p.ok("timezone_minute", lmt, "-56", -56),
		p.ok("hour", lmt, "7", 7),
		p.ok("minute", lmt, "3", 3),
		p.ok("second", lmt, "58.000000", 58),
	))
	// Pacific/Kiritimati is UTC+14 and crosses the day
	runCasesIn(t, zone("Pacific/Kiritimati"), collect(
		p.ok("timezone_hour", jul, "14", 14),
		p.ok("day", mk(2024, 7, 1, 12, 0, 0, 0), "2", 2),
		p.ok("hour", mk(2024, 7, 1, 12, 0, 0, 0), "2", 2),
	))
	// a timestamp has no zone: the session zone does not change its fields
	runCasesIn(t, zone("Asia/Kolkata"), collect(
		tsPart.ok("hour", jul, "12", 12),
		tsPart.ok("day", jul, "1", 1),
	))
	// a fixed offset zone, UTC+5:45 (FixedZone takes seconds west)
	runCasesIn(t, &pgfunc.Ctx{Env: &pgtypes.Env{Zone: pgdt.FixedZone(-(5*3600 + 45*60))}}, collect(
		p.ok("timezone", jul, "20700", 20700),
		p.ok("timezone_hour", jul, "5", 5),
		p.ok("timezone_minute", jul, "45", 45),
		p.ok("hour", jul, "17", 17),
		p.ok("minute", jul, "45", 45),
	))
}

// Every unit of an interval. The fields are those of interval2itm: the months give years and months, the
// time gives hours that can pass 24, and the days stay apart.
func TestExtractInterval(t *testing.T) {
	const (
		sec  = pgdt.UsecsPerSec
		min  = pgdt.UsecsPerMinute
		hour = pgdt.UsecsPerHour
	)
	iv := func(month, day int32, time int64) []byte { return ivBytes(month, day, time) }
	// 2 years 14 mons 40 days 25:59:59.5
	big1 := iv(2*12+14, 40, 25*hour+59*min+59*sec+500000)
	p := ivPart
	runCases(t, collect(
		p.ok("year", big1, "3", 3),
		p.ok("month", big1, "2", 2),
		p.ok("day", big1, "40", 40),
		p.ok("hour", big1, "25", 25),
		p.ok("minute", big1, "59", 59),
		p.ok("second", big1, "59.500000", 59.5),
		p.ok("milliseconds", big1, "59500.000", 59500),
		p.ok("microseconds", big1, "59500000", 59500000),
		p.ok("week", big1, "5", 5),
		p.ok("quarter", big1, "1", 1),
		p.ok("decade", big1, "0", 0),
		p.ok("century", big1, "0", 0),
		p.ok("millennium", big1, "0", 0),
		p.ok("quarter", iv(7, 0, 0), "3", 3),
		p.ok("quarter", iv(12, 0, 0), "1", 1),
		p.ok("quarter", iv(11, 0, 0), "4", 4),
		p.ok("decade", iv(-25*12, 0, 0), "-2", -2),
		p.ok("century", iv(250*12, 0, 0), "2", 2),
		p.ok("millennium", iv(2500*12, 0, 0), "2", 2),
		p.ok("microseconds", iv(0, 0, 1500000), "1500000", 1500000),
		p.ok("second", iv(0, 0, 1500000), "1.500000", 1.5),
		p.ok("milliseconds", iv(0, 0, 1500500), "1500.500", 1500.5),
		// negative intervals: each field is the negative of that of the opposite interval
		p.ok("quarter", iv(-7, 0, 0), "-3", -3),
		p.ok("quarter", iv(-13, 0, 0), "-1", -1),
		p.ok("quarter", iv(-12, 0, 0), "-1", -1),
		p.ok("quarter", iv(-1, 0, 0), "-1", -1),
		p.ok("quarter", iv(-10, 0, 0), "-4", -4),
		p.ok("year", iv(-13, 0, 0), "-1", -1),
		p.ok("month", iv(-13, 0, 0), "-1", -1),
		p.ok("hour", iv(0, 0, -25*hour), "-25", -25),
		p.ok("minute", iv(0, 0, -30*min), "-30", -30),
		p.ok("second", iv(0, 0, -1500000), "-1.500000", -1.5),
		p.ok("week", iv(0, -15, 0), "-2", -2),
		p.ok("day", iv(0, -15, 0), "-15", -15),
		p.ok("week", iv(0, 15, 0), "2", 2),
		// the epoch counts a year as 365.25 days and a month as 30
		p.ok("epoch", iv(13, 1, hour+500000), "34239600.500000", 34239600.5),
		p.ok("epoch", iv(0, -1, 0), "-86400.000000", -86400),
		p.ok("epoch", iv(12, 0, 0), "31557600.000000", 31557600),
		p.ok("epoch", iv(1, 0, 0), "2592000.000000", 2592000),
		p.ok("epoch", iv(0, 0, 1500000), "1.500000", 1.5),
		p.ok("epoch", iv(0, 0, -1), "-0.000001", -0.000001),
		p.ok("epoch", iv(0, 0, 0), "0.000000", 0),
		p.ok("epoch", iv(-13, 0, 0), "-34149600.000000", -34149600),
		p.fail("dow", big1, msg(notSupIv, "dow")),
		p.fail("doy", big1, msg(notSupIv, "doy")),
		p.fail("isoyear", big1, msg(notSupIv, "isoyear")),
		p.fail("julian", big1, msg(notSupIv, "julian")),
		p.fail("timezone", big1, msg(notSupIv, "timezone")),
		p.fail("foo", big1, msg(notRecIv, "foo")),
		p.fail("now", big1, msg(notRecIv, "now")),
		p.fail("jan", big1, msg(notRecIv, "jan")),
	))
}

// The epoch of an interval is computed in int64 microseconds when it fits and in numeric when it does not
// (around 10^9 days), to the same value with six decimals.
func TestExtractIntervalEpochOverflow(t *testing.T) {
	month, day, time := int32(math.MaxInt32-1), int32(math.MaxInt32-1), int64(123456789)
	// secs = (1461 * (month / 12) + 120 * (month % 12) + 4 * day) * 21600
	secs := big.NewInt(1461 * int64(month/12))
	secs.Add(secs, big.NewInt(120*int64(month%12)+4*int64(day)))
	secs.Mul(secs, big.NewInt(21600))
	if new(big.Int).Mul(secs, big.NewInt(1000000)).IsInt64() {
		t.Fatal("the case does not overflow int64")
	}
	// the microseconds are 123.456789 seconds
	want := new(big.Int).Add(secs, big.NewInt(123)).String() + ".456789"
	runCases(t, []fcase{{pgoid.F_EXTRACT_TEXT_INTERVAL, args("epoch", ivBytes(month, day, time)), want, ""}})

	// the float8 form has no overflow
	f := 123.456789 + (365.25*86400)*float64(month/12) + (30*86400)*float64(month%12) + 86400*float64(day)
	runCases(t, []fcase{{pgoid.F_DATE_PART_TEXT_INTERVAL, args("epoch", ivBytes(month, day, time)), f, ""}})

	// a negative time with a large positive day and month: the numeric fallback adds a negative fraction
	want3 := new(big.Int).Add(secs, big.NewInt(-124)).String() + ".543211" // secs - 123.456789
	runCases(t, []fcase{{pgoid.F_EXTRACT_TEXT_INTERVAL, args("epoch", ivBytes(month, day, -time)), want3, ""}})

	// the first interval whose product with 10^6 overflows by days alone: still exact in numeric
	days := int32(math.MaxInt32 - 1)
	want2 := new(big.Int).Mul(big.NewInt(4*int64(days)), big.NewInt(21600))
	runCases(t, []fcase{{pgoid.F_EXTRACT_TEXT_INTERVAL, args("epoch", ivBytes(0, days, 0)), want2.String() + ".000000", ""}})
}
