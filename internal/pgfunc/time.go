package pgfunc

import (
	"bytes"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The functions of time and timetz, from date.c of PostgreSQL 18.7. A time is the int64 Datum of its
// microseconds since midnight; a timetz is the 12 bytes of pgdt.TimeTzPack, whose byte order is
// timetz_cmp_internal (S1).

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_TIME_LARGER, bin(larger)},   // time_larger, date.c:1824
		{pgoid.F_TIME_SMALLER, bin(smaller)}, // time_smaller, date.c:1835
		{pgoid.F_TIME_CMP, bin(func(a, b int64) (int64, error) { return int64(cmp3(a, b)), nil })}, // time_cmp, date.c:1805
		{pgoid.F_TIMETZ_LARGER, timetzLarger(true)},                                                // timetz_larger, date.c:2630
		{pgoid.F_TIMETZ_SMALLER, timetzLarger(false)},                                              // timetz_smaller, date.c:2643
		{pgoid.F_TIMETZ_CMP, timetzCmp},                                                            // timetz_cmp, date.c:2589

		{pgoid.F_TIME_TIME_INT4, bin(func(t, typmod int64) (int64, error) { return pgdt.AdjustTimeForTypmod(t, int32(typmod)), nil })}, // time_scale, date.c:1690
		{pgoid.F_TIMETZ_TIMETZ_INT4, timetzScale}, // timetz_scale, date.c:2490

		{pgoid.F_TIME_TIMESTAMP, timestampTime(false)},           // timestamp_time, date.c:1970
		{pgoid.F_TIME_TIMESTAMPTZ, timestampTime(true)},          // timestamptz_time, date.c:2000
		{pgoid.F_TIMETZ_TIMESTAMPTZ, timestamptzTimetz},          // timestamptz_timetz, date.c:2919
		{pgoid.F_INTERVAL_TIME, intervalFromTime},                // time_interval, date.c:2054
		{pgoid.F_TIME_INTERVAL, timeFromInterval},                // interval_time, date.c:2077
		{pgoid.F_TIME_TIMETZ, timetzTime},                        // timetz_time, date.c:2880
		{pgoid.F_TIMETZ_TIME, timeTimetz},                        // time_timetz, date.c:2893
		{pgoid.F_TIMESTAMP_DATE_TIME, dateTimeTimestamp},         // datetime_timestamp, date.c:2031
		{pgoid.F_DATETIME_PL, dateTimeTimestamp},                 // datetime_pl is datetime_timestamp
		{pgoid.F_TIMESTAMPTZ_DATE_TIMETZ, dateTimetzTimestamptz}, // datetimetz_timestamptz, date.c:2951
		{pgoid.F_DATETIMETZ_PL, dateTimetzTimestamptz},           // datetimetz_pl is datetimetz_timestamptz
		{pgoid.F_TIMESTAMPTZ_DATE_TIME, dateTimeTimestamptz},     // timestamptz(date, time), system_functions.sql: cast(($1 + $2) as timestamptz)
		{pgoid.F_TIMEDATE_PL, swapped(dateTimeTimestamp)},        // timedate_pl, system_functions.sql: $2 + $1
		{pgoid.F_TIMETZDATE_PL, swapped(dateTimetzTimestamptz)},  // timetzdate_pl, system_functions.sql: $2 + $1

		{pgoid.F_TIME_PL_INTERVAL, withInterval(timePlInterval, false)}, // time_pl_interval, date.c:2117
		{pgoid.F_TIME_MI_INTERVAL, withInterval(timeMiInterval, false)}, // time_mi_interval, date.c:2140
		{pgoid.F_INTERVAL_PL_TIME, withInterval(timePlInterval, true)},  // interval_pl_time, system_functions.sql: $2 + $1
		{pgoid.F_TIMETZ_PL_INTERVAL, timetzInterval(false, false)},      // timetz_pl_interval, date.c:2661
		{pgoid.F_TIMETZ_MI_INTERVAL, timetzInterval(true, false)},       // timetz_mi_interval, date.c:2688
		{pgoid.F_INTERVAL_PL_TIMETZ, timetzInterval(false, true)},       // interval_pl_timetz, system_functions.sql: $2 + $1

		{pgoid.F_TIMEZONE_TEXT_TIMETZ, timetzZone},      // timetz_zone, date.c:3125
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, timetzIzone}, // timetz_izone, date.c:3187
		{pgoid.F_TIMEZONE_TIMETZ, timetzAtLocal},        // timetz_at_local, date.c:3230
		{pgoid.F_MAKE_TIME, makeTime},                   // make_time, date.c:1642
	} {
		Register(r.oid, r.f)
	}
	Register(pgoid.F_TIME_MI_TIME, timeMiTime) // time_mi_time, date.c:2098

	// The six comparisons of time and timetz (date.c:1741-1800, :2531-2587).
	registerCompare([6]int32{pgoid.F_TIME_EQ, pgoid.F_TIME_NE, pgoid.F_TIME_LT, pgoid.F_TIME_LE, pgoid.F_TIME_GT, pgoid.F_TIME_GE})
	for i, oid := range [6]int32{pgoid.F_TIMETZ_EQ, pgoid.F_TIMETZ_NE, pgoid.F_TIMETZ_LT, pgoid.F_TIMETZ_LE, pgoid.F_TIMETZ_GT, pgoid.F_TIMETZ_GE} {
		Register(oid, timetzCompare([6]func(c int) bool{
			func(c int) bool { return c == 0 }, func(c int) bool { return c != 0 }, func(c int) bool { return c < 0 },
			func(c int) bool { return c <= 0 }, func(c int) bool { return c > 0 }, func(c int) bool { return c >= 0 },
		}[i]))
	}
}

func errTimetzArg(args []pgtypes.Datum, i int) error {
	return pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T %v, not a timetz", i+1, args[i], args[i])
}

// argTimeTz reads the time and the zone, in seconds west of Greenwich, of a timetz argument.
func argTimeTz(args []pgtypes.Datum, i int) (time int64, zone int32, err error) {
	b, _ := args[i].([]byte)
	time, zone, ok := pgdt.TimeTzUnpack(b)
	if !ok {
		return 0, 0, errTimetzArg(args, i)
	}
	return time, zone, nil
}

// swapped calls f with its two arguments the other way round, as the SQL functions with the body $2 + $1.
func swapped(f Func) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		return f(c, []pgtypes.Datum{args[1], args[0]})
	}
}

// timetzCompare is one of the six comparisons, over timetz_cmp_internal (date.c:2508), which is the
// order of the stored bytes.
func timetzCompare(op func(c int) bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := timetzArgs2(args)
		if err != nil {
			return nil, err
		}
		return boolDatum(op(bytes.Compare(a, b))), nil
	}
}

func timetzArgs2(args []pgtypes.Datum) (a, b []byte, err error) {
	for i := range 2 {
		if _, _, err := argTimeTz(args, i); err != nil {
			return nil, nil, err
		}
	}
	return args[0].([]byte), args[1].([]byte), nil
}

func timetzCmp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, b, err := timetzArgs2(args)
	if err != nil {
		return nil, err
	}
	return int64(bytes.Compare(a, b)), nil
}

// timetzLarger is timetz_larger and timetz_smaller.
func timetzLarger(larger bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := timetzArgs2(args)
		if err != nil {
			return nil, err
		}
		if c := bytes.Compare(a, b); (larger && c > 0) || (!larger && c < 0) {
			return args[0], nil
		}
		return args[1], nil
	}
}

// timetzScale is timetz_scale (date.c:2490).
func timetzScale(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, zone, err := argTimeTz(args, 0)
	if err != nil {
		return nil, err
	}
	typmod, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return pgdt.TimeTzPack(pgdt.AdjustTimeForTypmod(t, int32(typmod)), zone), nil
}

// timestampTime is timestamp_time and timestamptz_time (date.c:1970, :2000): the time of day in the session
// zone for a timestamptz. An infinite timestamp gives NULL.
func timestampTime(isTz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		ts, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		if notFiniteTimestamp(ts) {
			return nil, nil
		}
		var zone *pgdt.Zone
		if isTz {
			zone = zoneOf(c)
		}
		tm, fsec, ok := pgdt.Timestamp2Tm(ts, zone)
		if !ok {
			return nil, errTimestampRange()
		}
		return pgdt.Time2T(tm.Hour, tm.Min, tm.Sec, fsec), nil
	}
}

// timestamptzTimetz is timestamptz_timetz (date.c:2919).
func timestamptzTimetz(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	ts, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		return nil, nil
	}
	tm, fsec, ok := pgdt.Timestamp2Tm(ts, zoneOf(c))
	if !ok {
		return nil, errTimestampRange()
	}
	return pgdt.TimeTzPack(pgdt.Time2T(tm.Hour, tm.Min, tm.Sec, fsec), int32(-tm.GmtOff)), nil
}

// intervalFromTime is time_interval (date.c:2054).
func intervalFromTime(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	return intervalDatum(pgdt.Interval{Time: t}), nil
}

// timeFromInterval is interval_time (date.c:2077): the fraction of the day, the floor for a negative
// interval.
func timeFromInterval(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	span, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	if span.NotFinite() {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "cannot convert infinite interval to time")
	}
	result := span.Time % pgdt.UsecsPerDay
	if result < 0 {
		result += pgdt.UsecsPerDay
	}
	return result, nil
}

// timetzTime is timetz_time (date.c:2880): the time without its zone.
func timetzTime(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, _, err := argTimeTz(args, 0)
	if err != nil {
		return nil, err
	}
	return t, nil
}

// timeTimetz is time_timetz (date.c:2893): the zone is the offset of the session zone on the current date.
func timeTimetz(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	tm, _, ok := pgdt.Timestamp2Tm(xactStart(c), zoneOf(c)) // GetCurrentDateTime
	if !ok {
		return nil, errTimestampRange()
	}
	pgdt.Time2Tm(t, &tm)
	tz, _ := zoneOf(c).DetermineOffset(&tm)
	return pgdt.TimeTzPack(t, int32(tz)), nil
}

// dateTimeTimestamp is datetime_timestamp (date.c:2031).
func dateTimeTimestamp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	date, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	t, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	result, err := date2TimestampOrError(int32(date))
	if err != nil {
		return nil, err
	}
	if !notFiniteTimestamp(result) {
		result += t
		if !pgdt.IsValidTimestamp(result) {
			return nil, errTimestampRange()
		}
	}
	return result, nil
}

// dateTimetzTimestamptz is datetimetz_timestamptz (date.c:2951): the zone of the timetz is added to the
// result, which is in UTC.
func dateTimetzTimestamptz(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	d, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	t, zone, err := argTimeTz(args, 1)
	if err != nil {
		return nil, err
	}
	date := int32(d)
	switch {
	case date == pgdt.DateMinusInfinity:
		return int64(pgdt.TimestampMinusInfinity), nil
	case date == pgdt.DateInfinity:
		return int64(pgdt.TimestampInfinity), nil
	}
	// Date's range is wider than timestamp's, so check for boundaries. Since dates have the same minimum
	// values as timestamps, only the upper boundary need be checked for overflow.
	if date >= pgdt.TimestampEndJulian-pgdt.PostgresEpochJDate {
		return nil, errDateRangeForTimestamp()
	}
	result := int64(date)*pgdt.UsecsPerDay + t + int64(zone)*pgdt.UsecsPerSec
	// Since it is possible to go beyond allowed timestamptz range because of time zone, check for allowed
	// timestamp range after adding tz.
	if !pgdt.IsValidTimestamp(result) {
		return nil, errDateRangeForTimestamp()
	}
	return result, nil
}

func errDateRangeForTimestamp() error {
	return pgerr.New(pgerr.DatetimeValueOutOfRange, "date out of range for timestamp")
}

// dateTimeTimestamptz is the SQL function timestamptz(date, time), whose body is cast(($1 + $2) as
// timestamptz).
func dateTimeTimestamptz(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	ts, err := dateTimeTimestamp(c, args)
	if err != nil {
		return nil, err
	}
	return timestampTimestamptz(c, []pgtypes.Datum{ts})
}

// timeMiTime is time_mi_time (date.c:2098).
func timeMiTime(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	b, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return intervalDatum(pgdt.Interval{Time: a - b}), nil
}

// wrapTime reduces a time plus or minus an interval into a day, as time_pl_interval does (date.c:2132).
func wrapTime(t int64) int64 {
	t -= t / pgdt.UsecsPerDay * pgdt.UsecsPerDay
	if t < 0 {
		t += pgdt.UsecsPerDay
	}
	return t
}

// timePlInterval is time_pl_interval (date.c:2117), timeMiInterval time_mi_interval (date.c:2140).
func timePlInterval(_ *Ctx, t int64, span pgdt.Interval) (int64, error) {
	if span.NotFinite() {
		return 0, pgerr.New(pgerr.DatetimeValueOutOfRange, "cannot add infinite interval to time")
	}
	return wrapTime(t + span.Time), nil
}

func timeMiInterval(_ *Ctx, t int64, span pgdt.Interval) (int64, error) {
	if span.NotFinite() {
		return 0, pgerr.New(pgerr.DatetimeValueOutOfRange, "cannot subtract infinite interval from time")
	}
	return wrapTime(t - span.Time), nil
}

// timetzInterval is timetz_pl_interval and timetz_mi_interval (date.c:2661, :2688). swapped takes the
// interval as the first argument, as interval_pl_timetz does.
func timetzInterval(sub, swapped bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		ti, si := 0, 1
		if swapped {
			ti, si = 1, 0
		}
		t, zone, err := argTimeTz(args, ti)
		if err != nil {
			return nil, err
		}
		span, err := argInterval(args, si)
		if err != nil {
			return nil, err
		}
		if span.NotFinite() {
			if sub {
				return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "cannot subtract infinite interval from time")
			}
			return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "cannot add infinite interval to time")
		}
		if sub {
			return pgdt.TimeTzPack(wrapTime(t-span.Time), zone), nil
		}
		return pgdt.TimeTzPack(wrapTime(t+span.Time), zone), nil
	}
}

// rotateTimetz is the end of timetz_zone and timetz_izone: the time of day in the zone tz, in seconds west of
// Greenwich.
func rotateTimetz(t int64, zone int32, tz int) pgtypes.Datum {
	result := t + int64(zone-int32(tz))*pgdt.UsecsPerSec // the difference is an int in C and wraps
	// C99 modulo has the wrong sign convention for negative input
	for result < 0 {
		result += pgdt.UsecsPerDay
	}
	if result >= pgdt.UsecsPerDay {
		result %= pgdt.UsecsPerDay
	}
	return pgdt.TimeTzPack(result, int32(tz))
}

// timetzZone is timetz_zone (date.c:3125): the zone is looked up by name, and a named zone has the offset of
// the transaction start.
func timetzZone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	zone, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	t, tzone, err := argTimeTz(args, 1)
	if err != nil {
		return nil, err
	}
	return timetzAtZone(c, zone, t, tzone)
}

func timetzAtZone(c *Ctx, zone string, t int64, tzone int32) (pgtypes.Datum, error) {
	tzname, kind, val, tzp, err := decodeTimezoneName(c, zone)
	if err != nil {
		return nil, err
	}
	var tz int
	if kind == pgdt.TznameFixedOffset {
		tz = -val // fixed-offset abbreviation
	} else if kind == pgdt.TznameDynTZ {
		// dynamic-offset abbreviation, resolve using transaction start time
		west, _, ok := tzp.DetermineAbbrevOffsetTS(xactStart(c), tzname)
		if !ok {
			return nil, errTimestampRange()
		}
		tz = west
	} else {
		// Get the offset-from-GMT that is valid now for the zone name
		tm, _, ok := pgdt.Timestamp2Tm(xactStart(c), tzp)
		if !ok {
			return nil, errTimestampRange()
		}
		tz = -tm.GmtOff
	}
	return rotateTimetz(t, tzone, tz), nil
}

// timetzIzone is timetz_izone (date.c:3187).
func timetzIzone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	zone, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	t, tzone, err := argTimeTz(args, 1)
	if err != nil {
		return nil, err
	}
	if zone.NotFinite() {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "interval time zone \"%s\" must be finite", pgdt.IntervalOut(zone, intervalStyleOf(c)))
	}
	if zone.Month != 0 || zone.Day != 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "interval time zone \"%s\" must not include months or days", pgdt.IntervalOut(zone, intervalStyleOf(c)))
	}
	return rotateTimetz(t, tzone, int(int32(-(zone.Time / pgdt.UsecsPerSec)))), nil // tz is an int in C
}

// timetzAtLocal is timetz_at_local (date.c:3230): timetz_zone with the name of the session zone.
func timetzAtLocal(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, tzone, err := argTimeTz(args, 0)
	if err != nil {
		return nil, err
	}
	return timetzAtZone(c, zoneOf(c).Name(), t, tzone)
}

// makeTime is make_time (date.c:1642).
func makeTime(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := args32(args, 2)
	if err != nil {
		return nil, err
	}
	sec, err := argFloat(args, 2)
	if err != nil {
		return nil, err
	}
	// Check for time overflow
	if floatTimeOverflows(a[0], a[1], sec) {
		return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "time field value out of range: %d:%02d:%s", a[0], a[1], formatG2(sec))
	}
	// This should match tm2time
	return int64(a[0]*pgdt.MinsPerHour+a[1])*pgdt.SecsPerMinute*pgdt.UsecsPerSec + int64(math.RoundToEven(sec*pgdt.UsecsPerSec)), nil
}

// sqlTime is GetSQLCurrentTime and GetSQLLocalTime (date.c:345, :367): the time of the transaction start in the
// session zone, rounded to the precision of typmod if there is one, with its zone for CURRENT_TIME.
func sqlTime(c *Ctx, typmod int64, withZone bool) (pgtypes.Datum, error) {
	tm, fsec, ok := pgdt.Timestamp2Tm(xactStart(c), zoneOf(c)) // GetCurrentTimeUsec
	if !ok {
		return nil, errTimestampRange()
	}
	t := pgdt.AdjustTimeForTypmod(pgdt.Time2T(tm.Hour, tm.Min, tm.Sec, fsec), int32(typmod))
	if withZone {
		return pgdt.TimeTzPack(t, int32(-tm.GmtOff)), nil
	}
	return t, nil
}
