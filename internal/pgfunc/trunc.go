package pgfunc

import (
	"math"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// date_trunc, date_bin, the time zone functions (AT TIME ZONE, AT LOCAL) and date_add and
// date_subtract with a zone, from timestamp.c of PostgreSQL 18.7. A text argument is a string, an
// interval the 16 bytes of interval_send, a timestamp and a timestamptz an int64.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_DATE_TRUNC_TEXT_TIMESTAMP, timestampTrunc},              // timestamp_trunc, timestamp.c:4689
		{pgoid.F_DATE_TRUNC_TEXT_TIMESTAMPTZ, timestamptzTrunc},          // timestamptz_trunc, timestamp.c:5105
		{pgoid.F_DATE_TRUNC_TEXT_TIMESTAMPTZ_TEXT, timestamptzTruncZone}, // timestamptz_trunc_zone, timestamp.c:5120
		{pgoid.F_DATE_TRUNC_TEXT_INTERVAL, intervalTrunc},                // interval_trunc, timestamp.c:5142

		{pgoid.F_DATE_BIN_INTERVAL_TIMESTAMP_TIMESTAMP, timestampBin},     // timestamp_bin, timestamp.c:4618
		{pgoid.F_DATE_BIN_INTERVAL_TIMESTAMPTZ_TIMESTAMPTZ, timestampBin}, // timestamptz_bin, timestamp.c:4853: the same code on the same int64

		{pgoid.F_TIMEZONE_TEXT_TIMESTAMP, timestampZone},          // timestamp_zone, timestamp.c:6338
		{pgoid.F_TIMEZONE_INTERVAL_TIMESTAMP, timestampIzone},     // timestamp_izone, timestamp.c:6403
		{pgoid.F_TIMEZONE_TEXT_TIMESTAMPTZ, timestamptzZone},      // timestamptz_zone, timestamp.c:6576
		{pgoid.F_TIMEZONE_INTERVAL_TIMESTAMPTZ, timestamptzIzone}, // timestamptz_izone, timestamp.c:6640
		{pgoid.F_TIMEZONE_TIMESTAMP, timestampTimestamptz},        // timestamp_at_local, timestamp.c:6953: timestamp_timestamptz
		{pgoid.F_TIMEZONE_TIMESTAMPTZ, timestamptzTimestamp},      // timestamptz_at_local, timestamp.c:6959: timestamptz_timestamp

		{pgoid.F_DATE_ADD_TIMESTAMPTZ_INTERVAL_TEXT, atZone(timestamptzPlIntervalInternal)},      // timestamptz_pl_interval_at_zone, timestamp.c:3423
		{pgoid.F_DATE_SUBTRACT_TIMESTAMPTZ_INTERVAL_TEXT, atZone(timestamptzMiIntervalInternal)}, // timestamptz_mi_interval_at_zone, timestamp.c:3434
	} {
		Register(r.oid, r.f)
	}
}

// atZone is timestamptz_pl_interval_at_zone and timestamptz_mi_interval_at_zone: the zone of the third
// argument is looked up first.
func atZone(f func(ts int64, span pgdt.Interval, zone *pgdt.Zone) (int64, error)) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		ts, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		span, err := argInterval(args, 1)
		if err != nil {
			return nil, err
		}
		name, err := argStr(args, 2)
		if err != nil {
			return nil, err
		}
		zone, err := lookupTimezone(c, name)
		if err != nil {
			return nil, err
		}
		r, err := f(ts, span, zone)
		if err != nil {
			return nil, err
		}
		return r, nil
	}
}

// clipBytes is pg_mbcliplen: s cut to at most n bytes, not inside a character.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func intervalStyleOf(c *Ctx) int {
	if c == nil || c.Env == nil {
		return pgdt.IntstylePostgres
	}
	return pgdt.IntervalStyleOf(c.Env.IntervalStyle)
}

// decodeTimezoneName is DecodeTimezoneName (datetime.c:3288) on the text of an argument, which
// text_to_cstring_buffer cuts to TZ_STRLEN_MAX bytes. It returns the cut text, which the dynamic abbreviation
// of a TznameDynTZ is read from.
func decodeTimezoneName(c *Ctx, zone string) (cut string, kind, offset int, tz *pgdt.Zone, err error) {
	zone = clipBytes(zone, pgdt.TzStrlenMax)
	abbrevs := ""
	var session *pgdt.Zone
	if c != nil && c.Env != nil {
		abbrevs, session = c.Env.Abbrevs, c.Env.Zone
	}
	kind, offset, tz, perr := pgdt.DecodeTimezoneName(zone, session, abbrevs)
	if perr != nil {
		return zone, 0, 0, nil, perr
	}
	return zone, kind, offset, tz, nil
}

// lookupTimezone is lookup_timezone (timestamp.c:560) with DecodeTimezoneNameToTz (datetime.c:3343): the zone
// of a name, a fixed-offset abbreviation as a fixed zone and a dynamic one as its underlying zone.
func lookupTimezone(c *Ctx, name string) (*pgdt.Zone, error) {
	_, kind, offset, tz, err := decodeTimezoneName(c, name)
	if err != nil {
		return nil, err
	}
	if kind == pgdt.TznameFixedOffset {
		return pgdt.FixedZone(-offset), nil // flip to POSIX sign convention
	}
	return tz, nil
}

// unitsOf is the start of the truncation functions: the DecodeUnits value of the lower-cased text, or
// "not recognized" for a word that is not a unit at all. typeName is format_type_be of the type.
func unitsOf(units, typeName string) (val int, lowunits string, err error) {
	lowunits = downcaseUnits(units)
	typ, val := pgdt.DecodeUnits(lowunits)
	if typ != pgdt.Units {
		return 0, lowunits, errUnitNotRecognized(lowunits, typeName)
	}
	return val, lowunits, nil
}

// errIntervalUnitNotSupported is errUnitNotSupported for an interval, which says why it has no week.
func errIntervalUnitNotSupported(lowunits string, val int) error {
	err := errUnitNotSupported(lowunits, intervalName)
	if val == pgdt.DtkWeek {
		err.(*pgerr.Error).Detail = "Months usually have fractional weeks."
	}
	return err
}

// truncTimestampUnit is true for the units that timestamp_trunc and timestamptz_trunc_internal accept; for
// an infinite timestamp they decide before anything else, with the same error as for a finite one.
func truncTimestampUnit(val int) bool {
	switch val {
	case pgdt.DtkWeek, pgdt.DtkMillennium, pgdt.DtkCentury, pgdt.DtkDecade, pgdt.DtkYear, pgdt.DtkQuarter,
		pgdt.DtkMonth, pgdt.DtkDay, pgdt.DtkHour, pgdt.DtkMinute, pgdt.DtkSecond, pgdt.DtkMillisec, pgdt.DtkMicrosec:
		return true
	}
	return false
}

// truncTm is the switch of timestamp_trunc (timestamp.c:4747) and timestamptz_trunc_internal
// (timestamp.c:4986) on the broken-down time. redotz says the offset of the zone must be determined again for
// the new local time (units of a day and more), which only timestamptz uses. ok is false for a unit that is
// not accepted.
func truncTm(val int, tm *pgdt.Tm, fsec *int64) (redotz, ok bool) {
	switch val {
	case pgdt.DtkWeek:
		woy := pgdt.Date2IsoWeek(tm.Year, tm.Mon, tm.Mday)
		// If it is week 52/53 and the month is January, then the week must belong to the previous year. Also,
		// some December dates belong to the next year.
		if woy >= 52 && tm.Mon == 1 {
			tm.Year--
		}
		if woy <= 1 && tm.Mon == pgdt.MonthsPerYear {
			tm.Year++
		}
		tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(pgdt.Isoweek2J(tm.Year, woy))
		tm.Hour, tm.Min, tm.Sec = 0, 0, 0
		*fsec = 0
		redotz = true
	case pgdt.DtkMillennium:
		// the first year of the millennium: -1000, 1, 1001, 2001...
		if tm.Year > 0 {
			tm.Year = ((tm.Year+999)/1000)*1000 - 999
		} else {
			tm.Year = -((999-(tm.Year-1))/1000)*1000 + 1
		}
		fallthrough
	case pgdt.DtkCentury:
		// the first year of the century: -100, 1, 101...
		if tm.Year > 0 {
			tm.Year = ((tm.Year+99)/100)*100 - 99
		} else {
			tm.Year = -((99-(tm.Year-1))/100)*100 + 1
		}
		fallthrough
	case pgdt.DtkDecade:
		// the first year of the decade; not applied if the year was truncated before
		if val != pgdt.DtkMillennium && val != pgdt.DtkCentury {
			if tm.Year > 0 {
				tm.Year = (tm.Year / 10) * 10
			} else {
				tm.Year = -((8 - (tm.Year - 1)) / 10) * 10
			}
		}
		fallthrough
	case pgdt.DtkYear:
		tm.Mon = 1
		fallthrough
	case pgdt.DtkQuarter:
		tm.Mon = (3 * ((tm.Mon - 1) / 3)) + 1
		fallthrough
	case pgdt.DtkMonth:
		tm.Mday = 1
		fallthrough
	case pgdt.DtkDay:
		tm.Hour = 0
		redotz = true // for all cases >= DAY
		fallthrough
	case pgdt.DtkHour:
		tm.Min = 0
		fallthrough
	case pgdt.DtkMinute:
		tm.Sec = 0
		fallthrough
	case pgdt.DtkSecond:
		*fsec = 0
	case pgdt.DtkMillisec:
		*fsec = (*fsec / 1000) * 1000
	case pgdt.DtkMicrosec:
	default:
		return false, false
	}
	return redotz, true
}

// timestampTrunc is timestamp_trunc (timestamp.c:4689).
func timestampTrunc(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	units, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	val, lowunits, err := unitsOf(units, timestampName)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		if truncTimestampUnit(val) {
			return ts, nil
		}
		return nil, errUnitNotSupported(lowunits, timestampName)
	}
	tm, fsec, ok := pgdt.Timestamp2Tm(ts, nil)
	if !ok {
		return nil, errTimestampRange()
	}
	if _, ok := truncTm(val, &tm, &fsec); !ok {
		return nil, errUnitNotSupported(lowunits, timestampName)
	}
	result, ok := pgdt.Tm2Timestamp(&tm, fsec, nil)
	if !ok {
		return nil, errTimestampRange()
	}
	return result, nil
}

// timestamptzTrunc is timestamptz_trunc (timestamp.c:5105): truncation in the session zone.
func timestamptzTrunc(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	units, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return timestamptzTruncInternal(units, ts, zoneOf(c))
}

// timestamptzTruncZone is timestamptz_trunc_zone (timestamp.c:5120): truncation in the zone of the third
// argument, which is looked up first.
func timestamptzTruncZone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	units, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	name, err := argStr(args, 2)
	if err != nil {
		return nil, err
	}
	zone, err := lookupTimezone(c, name)
	if err != nil {
		return nil, err
	}
	return timestamptzTruncInternal(units, ts, zone)
}

// timestamptzTruncInternal is timestamptz_trunc_internal (timestamp.c:4927).
func timestamptzTruncInternal(units string, ts int64, zone *pgdt.Zone) (pgtypes.Datum, error) {
	val, lowunits, err := unitsOf(units, timestamptzName)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		if truncTimestampUnit(val) {
			return ts, nil
		}
		return nil, errUnitNotSupported(lowunits, timestamptzName)
	}
	tm, fsec, ok := pgdt.Timestamp2Tm(ts, zone)
	if !ok {
		return nil, errTimestampRange()
	}
	tz := -tm.GmtOff // seconds west, as timestamp2tm gives it
	redotz, ok := truncTm(val, &tm, &fsec)
	if !ok {
		return nil, errUnitNotSupported(lowunits, timestamptzName)
	}
	if redotz {
		tz, _ = zone.DetermineOffset(&tm)
	}
	result, ok := pgdt.Tm2Timestamp(&tm, fsec, &tz)
	if !ok {
		return nil, errTimestampRange()
	}
	return result, nil
}

// intervalTrunc is interval_trunc (timestamp.c:5142).
func intervalTrunc(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	units, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	span, err := argInterval(args, 1)
	if err != nil {
		return nil, err
	}
	val, lowunits, err := unitsOf(units, intervalName)
	if err != nil {
		return nil, err
	}
	if span.NotFinite() {
		// Errors thrown here for invalid units match those below, so finite and infinite inputs agree.
		if val != pgdt.DtkWeek && truncTimestampUnit(val) {
			return args[1], nil
		}
		return nil, errIntervalUnitNotSupported(lowunits, val)
	}
	tm := pgdt.Interval2Itm(span)
	switch val {
	case pgdt.DtkMillennium:
		// caution: C division may have negative remainder
		tm.Year = (tm.Year / 1000) * 1000
		fallthrough
	case pgdt.DtkCentury:
		tm.Year = (tm.Year / 100) * 100
		fallthrough
	case pgdt.DtkDecade:
		tm.Year = (tm.Year / 10) * 10
		fallthrough
	case pgdt.DtkYear:
		tm.Mon = 0
		fallthrough
	case pgdt.DtkQuarter:
		tm.Mon = 3 * (tm.Mon / 3)
		fallthrough
	case pgdt.DtkMonth:
		tm.Mday = 0
		fallthrough
	case pgdt.DtkDay:
		tm.Hour = 0
		fallthrough
	case pgdt.DtkHour:
		tm.Min = 0
		fallthrough
	case pgdt.DtkMinute:
		tm.Sec = 0
		fallthrough
	case pgdt.DtkSecond:
		tm.Usec = 0
	case pgdt.DtkMillisec:
		tm.Usec = (tm.Usec / 1000) * 1000
	case pgdt.DtkMicrosec:
	default:
		return nil, errIntervalUnitNotSupported(lowunits, val)
	}
	result, ok := pgdt.Itm2Interval(&tm)
	if !ok {
		return nil, errIntervalRange()
	}
	return intervalDatum(result), nil
}

// timestampBin is timestamp_bin (timestamp.c:4618) and timestamptz_bin (timestamp.c:4853), the same code:
// the timestamp binned into the stride, counted from the origin.
func timestampBin(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	stride, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	origin, err := argInt(args, 2)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		return ts, nil
	}
	if notFiniteTimestamp(origin) {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "origin out of range")
	}
	if stride.NotFinite() {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamps cannot be binned into infinite intervals")
	}
	if stride.Month != 0 {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "timestamps cannot be binned into intervals containing months or years")
	}
	// pg_mul_s64_overflow(stride->day, USECS_PER_DAY) and pg_add_s64_overflow
	day := int64(stride.Day)
	if day > math.MaxInt64/pgdt.UsecsPerDay || day < math.MinInt64/pgdt.UsecsPerDay {
		return nil, errIntervalRange()
	}
	strideUsecs, ovf := addOvf64(day*pgdt.UsecsPerDay, stride.Time)
	if ovf {
		return nil, errIntervalRange()
	}
	if strideUsecs <= 0 {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "stride must be greater than zero")
	}
	tmDiff, ovf := subOvf64(ts, origin)
	if ovf {
		return nil, errIntervalRange()
	}
	// These calculations cannot overflow
	tmModulo := tmDiff % strideUsecs
	tmDelta := tmDiff - tmModulo
	result := origin + tmDelta
	// We want to round towards -infinity, not 0, when tm_diff is negative and not a multiple of stride_usecs.
	// This adjustment *can* cause overflow, since the result might now be out of the range origin .. timestamp.
	if tmModulo < 0 {
		result, ovf = subOvf64(result, strideUsecs)
		if ovf || !pgdt.IsValidTimestamp(result) {
			return nil, errTimestampRange()
		}
	}
	return result, nil
}

// timestampZone is timestamp_zone (timestamp.c:6338): the timestamp taken to be in the zone of the
// first argument, as a timestamptz.
func timestampZone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	zone, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		return ts, nil
	}
	tzname, kind, val, tzp, err := decodeTimezoneName(c, zone)
	if err != nil {
		return nil, err
	}
	var result int64
	if kind == pgdt.TznameFixedOffset {
		result = dt2local(ts, val) // fixed-offset abbreviation
	} else if kind == pgdt.TznameDynTZ {
		// dynamic-offset abbreviation, resolve using specified time
		tm, _, ok := pgdt.Timestamp2Tm(ts, nil)
		if !ok {
			return nil, errTimestampRange()
		}
		result = dt2local(ts, -tzp.DetermineAbbrevOffset(&tm, tzname))
	} else {
		// full zone name, rotate to that zone
		tm, fsec, ok := pgdt.Timestamp2Tm(ts, nil)
		if !ok {
			return nil, errTimestampRange()
		}
		tz, _ := tzp.DetermineOffset(&tm)
		if result, ok = pgdt.Tm2Timestamp(&tm, fsec, &tz); !ok {
			return nil, errTimestampRange()
		}
	}
	if !pgdt.IsValidTimestamp(result) {
		return nil, errTimestampRange()
	}
	return result, nil
}

// timestamptzZone is timestamptz_zone (timestamp.c:6576): the local time in the zone of the first
// argument, as a timestamp.
func timestamptzZone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	zone, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		return ts, nil
	}
	tzname, kind, val, tzp, err := decodeTimezoneName(c, zone)
	if err != nil {
		return nil, err
	}
	var result int64
	if kind == pgdt.TznameFixedOffset {
		result = dt2local(ts, -val) // fixed-offset abbreviation
	} else if kind == pgdt.TznameDynTZ {
		// dynamic-offset abbreviation, resolve using specified time
		west, _, ok := tzp.DetermineAbbrevOffsetTS(ts, tzname)
		if !ok {
			return nil, errTimestampRange()
		}
		result = dt2local(ts, west)
	} else {
		// full zone name, rotate from that zone
		tm, fsec, ok := pgdt.Timestamp2Tm(ts, tzp)
		if !ok {
			return nil, errTimestampRange()
		}
		if result, ok = pgdt.Tm2Timestamp(&tm, fsec, nil); !ok {
			return nil, errTimestampRange()
		}
	}
	if !pgdt.IsValidTimestamp(result) {
		return nil, errTimestampRange()
	}
	return result, nil
}

// dt2local is dt2local (timestamp.c:2138): the timestamp shifted by timezone seconds west.
func dt2local(dt int64, timezone int) int64 { return dt - int64(timezone)*pgdt.UsecsPerSec }

// timestampIzone is timestamp_izone (timestamp.c:6403) and timestamptzIzone timestamptz_izone
// (timestamp.c:6640): the interval of the first argument as a zone.
func timestampIzone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return izone(c, args, false)
}

func timestamptzIzone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return izone(c, args, true)
}

func izone(c *Ctx, args []pgtypes.Datum, fromTz bool) (pgtypes.Datum, error) {
	zone, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	ts, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(ts) {
		return ts, nil
	}
	if zone.NotFinite() {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "interval time zone \"%s\" must be finite", pgdt.IntervalOut(zone, intervalStyleOf(c)))
	}
	if zone.Month != 0 || zone.Day != 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "interval time zone \"%s\" must not include months or days", pgdt.IntervalOut(zone, intervalStyleOf(c)))
	}
	tz := zone.Time / pgdt.UsecsPerSec
	if fromTz {
		tz = -tz
	}
	result := dt2local(ts, int(int32(tz))) // tz is an int in C
	if !pgdt.IsValidTimestamp(result) {
		return nil, errTimestampRange()
	}
	return result, nil
}
