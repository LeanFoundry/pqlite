package pgfunc

import (
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// extract and date_part of date, time, timetz, timestamp, timestamptz and interval, from timestamp.c and date.c of
// PostgreSQL 18.7. extract (the extract_* functions) gives a numeric, date_part (the *_part functions)
// a float8; the C code has one function for both with a retnumeric flag, and so does this file. A
// numeric Datum is its text, a float8 a float64.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_DATE_PART_TEXT_TIMESTAMP, timestampPart(false, false)},  // timestamp_part, timestamp.c:5769
		{pgoid.F_EXTRACT_TEXT_TIMESTAMP, timestampPart(true, false)},     // extract_timestamp, timestamp.c:5775
		{pgoid.F_DATE_PART_TEXT_TIMESTAMPTZ, timestampPart(false, true)}, // timestamptz_part, timestamp.c:6041
		{pgoid.F_EXTRACT_TEXT_TIMESTAMPTZ, timestampPart(true, true)},    // extract_timestamptz, timestamp.c:6047
		{pgoid.F_DATE_PART_TEXT_INTERVAL, intervalPart(false)},           // interval_part, timestamp.c:6317
		{pgoid.F_EXTRACT_TEXT_INTERVAL, intervalPart(true)},              // extract_interval, timestamp.c:6323
		{pgoid.F_EXTRACT_TEXT_DATE, extractDate},                         // extract_date, date.c:1131
		{pgoid.F_DATE_PART_TEXT_DATE, datePartDate},                      // date_part(text, date), system_functions.sql: date_part($1, cast($2 as timestamp))
		{pgoid.F_DATE_PART_TEXT_TIME, timePart(false, false)},            // time_part, date.c:2309
		{pgoid.F_EXTRACT_TEXT_TIME, timePart(true, false)},               // extract_time, date.c:2315
		{pgoid.F_DATE_PART_TEXT_TIMETZ, timePart(false, true)},           // timetz_part, date.c:3110
		{pgoid.F_EXTRACT_TEXT_TIMETZ, timePart(true, true)},              // extract_timetz, date.c:3116
	} {
		Register(r.oid, r.f)
	}
}

// The names of the types in "unit not supported for type": format_type_be of their OIDs.
const (
	timestampName   = "timestamp without time zone"
	timestamptzName = "timestamp with time zone"
	intervalName    = "interval"
	dateName        = "date"
	timeName        = "time without time zone"
	timetzName      = "time with time zone"
)

// daysPerYear is DAYS_PER_YEAR (datatype/timestamp.h:106).
const daysPerYear = 365.25

// epochTimestamp is SetEpochTimestamp (timestamp.c:2152): 1970-01-01 as a timestamp.
const epochTimestamp = int64(pgdt.UnixEpochJDate-pgdt.PostgresEpochJDate) * pgdt.UsecsPerDay

func errUnitNotSupported(lowunits, typ string) error {
	return pgerr.New(pgerr.FeatureNotSupported, "unit \"%s\" not supported for type %s", lowunits, typ)
}

func errUnitNotRecognized(lowunits, typ string) error {
	return pgerr.New(pgerr.InvalidParameterValue, "unit \"%s\" not recognized for type %s", lowunits, typ)
}

// decodeUnits is the head that every *_part_common has: downcase_truncate_identifier of the unit, then
// DecodeUnits and, for an unknown unit, DecodeSpecial.
func decodeUnits(units string) (lowunits string, typ, val int) {
	lowunits = downcaseUnits(units)
	typ, val = pgdt.DecodeUnits(lowunits)
	if typ == pgdt.UnknownField {
		typ, val = pgdt.DecodeSpecial(lowunits)
	}
	return lowunits, typ, val
}

// downcaseUnits is downcase_truncate_identifier (scansup.c:37) of a unit, which in UTF8 folds the ASCII
// letters only and cuts the name to NAMEDATALEN-1 bytes at a character boundary. date_trunc uses it
// before DecodeUnits alone, which does not know "dow" and the other units of DecodeSpecial.
func downcaseUnits(units string) string {
	b := []byte(units)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	if len(b) >= 64 {
		n := 63
		for n > 0 && !utf8.RuneStart(b[n]) {
			n--
		}
		b = b[:n]
	}
	return string(b)
}

// partInt is PG_RETURN_NUMERIC(int64_to_numeric(v)) or PG_RETURN_FLOAT8(v).
func partInt(v int64, retnumeric bool) pgtypes.Datum {
	if retnumeric {
		return strconv.FormatInt(v, 10)
	}
	return float64(v)
}

// partInfinity is the result for an infinite value and a monotonic unit: numeric_in of "Infinity" or
// "-Infinity", or the float8.
func partInfinity(r float64, retnumeric bool) pgtypes.Datum {
	if !retnumeric {
		return r
	}
	if r < 0 {
		return "-Infinity"
	}
	return "Infinity"
}

// int64DivFastToNumeric is int64_div_fast_to_numeric (numeric.c:4429): val1 / 10^log10val2 as a
// numeric with that many decimals.
func int64DivFastToNumeric(val1 int64, log10val2 int) string {
	u := uint64(val1)
	if val1 < 0 {
		u = -u
	}
	digits := strconv.FormatUint(u, 10)
	for len(digits) <= log10val2 {
		digits = "0" + digits
	}
	s := digits[:len(digits)-log10val2]
	if log10val2 > 0 {
		s += "." + digits[len(digits)-log10val2:]
	}
	if val1 < 0 {
		s = "-" + s
	}
	return s
}

// The units that timestamp_part, extract_date and interval_part compute alike. year is tm_year, in which
// 1 BC is 0. The divisions are those of C, which truncate toward zero.

func partYear(year int) int64 {
	if year > 0 {
		return int64(year)
	}
	// there is no year 0, just 1 BC and 1 AD
	return int64(year - 1)
}

func partDecade(year int) int64 {
	// what is a decade wrt dates? let us assume that decade 199 is 1990 thru 1999... decade 0 starts
	// on year 1 BC, and -1 is 11 BC thru 2 BC...
	if year >= 0 {
		return int64(year / 10)
	}
	return -int64((8 - (year - 1)) / 10)
}

func partCentury(year int) int64 {
	// centuries AD, c>0: year in [ (c-1)* 100 + 1 : c*100 ]
	// centuries BC, c<0: year in [ c*100 : (c+1) * 100 - 1]
	// there is no number 0 century.
	if year > 0 {
		return int64((year + 99) / 100)
	}
	// caution: C division may have negative remainder
	return -int64((99 - (year - 1)) / 100)
}

func partMillennium(year int) int64 {
	if year > 0 {
		return int64((year + 999) / 1000)
	}
	return -int64((999 - (year - 1)) / 1000)
}

func partIsoYear(year, mon, mday int) int64 {
	r := pgdt.Date2IsoYear(year, mon, mday)
	// Adjust BC years
	if r <= 0 {
		r--
	}
	return int64(r)
}

func partDow(year, mon, mday int, isodow bool) int64 {
	r := pgdt.J2Day(pgdt.Date2J(year, mon, mday))
	if isodow && r == 0 {
		r = 7
	}
	return int64(r)
}

func partDoy(year, mon, mday int) int64 {
	return int64(pgdt.Date2J(year, mon, mday) - pgdt.Date2J(year, 1, 1) + 1)
}

// partMilliSecond and partSecond are DTK_MILLISEC and DTK_SECOND of the three types. Their numeric
// form is int64_div_fast_to_numeric of the microseconds; the float8 form works from the seconds and
// the microseconds apart.
func partMilliSecond(sec int, fsec int64, retnumeric bool) pgtypes.Datum {
	if retnumeric {
		return int64DivFastToNumeric(int64(sec)*1000000+fsec, 3)
	}
	return float64(sec)*1000.0 + float64(fsec)/1000.0
}

func partSecond(sec int, fsec int64, retnumeric bool) pgtypes.Datum {
	if retnumeric {
		return int64DivFastToNumeric(int64(sec)*1000000+fsec, 6)
	}
	return float64(sec) + float64(fsec)/1000000.0
}

// partJulian is DTK_JULIAN of timestamp and timestamptz: the Julian day plus the fraction of the day.
func partJulian(tm *pgdt.Tm, fsec int64, retnumeric bool) (pgtypes.Datum, error) {
	jd := pgdt.Date2J(tm.Year, tm.Mon, tm.Mday)
	secs := ((tm.Hour*pgdt.MinsPerHour)+tm.Min)*pgdt.SecsPerMinute + tm.Sec
	if !retnumeric {
		return float64(jd) + (float64(secs)+float64(fsec)/1000000.0)/float64(pgdt.SecsPerDay), nil
	}
	frac, err := pgnum.Div(pgnum.FromInt64(int64(secs)*1000000+fsec), pgnum.FromInt64(pgdt.SecsPerDay*1000000))
	if err != nil {
		return nil, err
	}
	sum, err := pgnum.Add(pgnum.FromInt64(int64(jd)), frac)
	if err != nil {
		return nil, err
	}
	return sum.String(), nil
}

// nonFiniteTimestampTzPart is NonFiniteTimestampTzPart (timestamp.c:5454): +-Infinity if that is the
// result for the unit, otherwise zero, which the caller takes as NULL.
func nonFiniteTimestampTzPart(typ, unit int, lowunits string, isNegative, isTz bool) (float64, error) {
	name := timestampName
	if isTz {
		name = timestamptzName
	}
	if typ != pgdt.Units && typ != pgdt.Reserv {
		return 0, errUnitNotRecognized(lowunits, name)
	}
	switch unit {
	// Oscillating units
	case pgdt.DtkMicrosec, pgdt.DtkMillisec, pgdt.DtkSecond, pgdt.DtkMinute, pgdt.DtkHour, pgdt.DtkDay,
		pgdt.DtkMonth, pgdt.DtkQuarter, pgdt.DtkWeek, pgdt.DtkDOW, pgdt.DtkISODOW, pgdt.DtkDOY, pgdt.DtkTZ,
		pgdt.DtkTZMinute, pgdt.DtkTZHour:
		return 0, nil

	// Monotonically-increasing units
	case pgdt.DtkYear, pgdt.DtkDecade, pgdt.DtkCentury, pgdt.DtkMillennium, pgdt.DtkJulian, pgdt.DtkISOYear,
		pgdt.DtkEpoch:
		if isNegative {
			return math.Inf(-1), nil
		}
		return math.Inf(1), nil
	}
	return 0, errUnitNotSupported(lowunits, name)
}

// timestampPart is timestamp_part_common (timestamp.c:5511) for isTz false and timestamptz_part_common
// (timestamp.c:5784) for true. The two C functions differ only in the zone of the fields, the timezone
// units that only timestamptz has, and the name of the type in the errors.
func timestampPart(retnumeric, isTz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		units, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		ts, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		var zone *pgdt.Zone
		if isTz {
			zone = zoneOf(c)
		}
		return timestampPartOf(units, ts, zone, retnumeric, isTz)
	}
}

// timestampPartOf is the body of timestampPart; zone is nil for a timestamp.
func timestampPartOf(units string, timestamp int64, zone *pgdt.Zone, retnumeric, isTz bool) (pgtypes.Datum, error) {
	name := timestampName
	if isTz {
		name = timestamptzName
	}
	lowunits, typ, val := decodeUnits(units)

	if notFiniteTimestamp(timestamp) {
		r, err := nonFiniteTimestampTzPart(typ, val, lowunits, timestamp == pgdt.TimestampMinusInfinity, isTz)
		if err != nil {
			return nil, err
		}
		if r == 0 {
			return nil, nil
		}
		return partInfinity(r, retnumeric), nil
	}

	var intresult int64
	switch typ {
	case pgdt.Units:
		tm, fsec, ok := pgdt.Timestamp2Tm(timestamp, zone)
		if !ok {
			return nil, errTimestampRange()
		}
		tz := -tm.GmtOff // seconds west of Greenwich, as the tzp of timestamp2tm
		switch val {
		case pgdt.DtkTZ:
			if !isTz {
				return nil, errUnitNotSupported(lowunits, name)
			}
			intresult = int64(-tz)

		case pgdt.DtkTZMinute:
			if !isTz {
				return nil, errUnitNotSupported(lowunits, name)
			}
			intresult = int64((-tz / pgdt.SecsPerMinute) % pgdt.MinsPerHour)

		case pgdt.DtkTZHour:
			if !isTz {
				return nil, errUnitNotSupported(lowunits, name)
			}
			intresult = int64(-tz / pgdt.SecsPerHour)

		case pgdt.DtkMicrosec:
			intresult = int64(tm.Sec)*1000000 + fsec

		case pgdt.DtkMillisec:
			return partMilliSecond(tm.Sec, fsec, retnumeric), nil

		case pgdt.DtkSecond:
			return partSecond(tm.Sec, fsec, retnumeric), nil

		case pgdt.DtkMinute:
			intresult = int64(tm.Min)

		case pgdt.DtkHour:
			intresult = int64(tm.Hour)

		case pgdt.DtkDay:
			intresult = int64(tm.Mday)

		case pgdt.DtkMonth:
			intresult = int64(tm.Mon)

		case pgdt.DtkQuarter:
			intresult = int64((tm.Mon-1)/3 + 1)

		case pgdt.DtkWeek:
			intresult = int64(pgdt.Date2IsoWeek(tm.Year, tm.Mon, tm.Mday))

		case pgdt.DtkYear:
			intresult = partYear(tm.Year)

		case pgdt.DtkDecade:
			intresult = partDecade(tm.Year)

		case pgdt.DtkCentury:
			intresult = partCentury(tm.Year)

		case pgdt.DtkMillennium:
			intresult = partMillennium(tm.Year)

		case pgdt.DtkJulian:
			return partJulian(&tm, fsec, retnumeric)

		case pgdt.DtkISOYear:
			intresult = partIsoYear(tm.Year, tm.Mon, tm.Mday)

		case pgdt.DtkDOW, pgdt.DtkISODOW:
			intresult = partDow(tm.Year, tm.Mon, tm.Mday, val == pgdt.DtkISODOW)

		case pgdt.DtkDOY:
			intresult = partDoy(tm.Year, tm.Mon, tm.Mday)

		default:
			return nil, errUnitNotSupported(lowunits, name)
		}

	case pgdt.Reserv:
		if val != pgdt.DtkEpoch {
			return nil, errUnitNotSupported(lowunits, name)
		}
		epoch := epochTimestamp
		// (timestamp - epoch) / 1000000
		if retnumeric {
			if timestamp < math.MaxInt64+epoch {
				return int64DivFastToNumeric(timestamp-epoch, 6), nil
			}
			diff, err := pgnum.Sub(pgnum.FromInt64(timestamp), pgnum.FromInt64(epoch))
			if err != nil {
				return nil, err
			}
			result, err := pgnum.Div(diff, pgnum.FromInt64(1000000))
			if err != nil {
				return nil, err
			}
			if result, err = pgnum.Round(result, 6); err != nil {
				return nil, err
			}
			return result.String(), nil
		}
		// try to avoid precision loss in subtraction
		if timestamp < math.MaxInt64+epoch {
			return float64(timestamp-epoch) / 1000000.0, nil
		}
		return (float64(timestamp) - float64(epoch)) / 1000000.0, nil

	default:
		return nil, errUnitNotRecognized(lowunits, name)
	}
	return partInt(intresult, retnumeric), nil
}

// datePartDate is date_part(text, date), the SQL function of system_functions.sql whose body is
// date_part($1, cast($2 as timestamp)).
func datePartDate(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	units, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	d, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	ts, err := date2TimestampOrError(int32(d))
	if err != nil {
		return nil, err
	}
	return timestampPartOf(units, ts, nil, false, false)
}

// extractDate is extract_date (date.c:1131).
func extractDate(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	units, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	d, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	date := int32(d)
	lowunits, typ, val := decodeUnits(units)

	var intresult int64
	switch {
	case (date == pgdt.DateInfinity || date == pgdt.DateMinusInfinity) && (typ == pgdt.Units || typ == pgdt.Reserv):
		switch val {
		// Oscillating units
		case pgdt.DtkDay, pgdt.DtkMonth, pgdt.DtkQuarter, pgdt.DtkWeek, pgdt.DtkDOW, pgdt.DtkISODOW, pgdt.DtkDOY:
			return nil, nil

		// Monotonically-increasing units
		case pgdt.DtkYear, pgdt.DtkDecade, pgdt.DtkCentury, pgdt.DtkMillennium, pgdt.DtkJulian, pgdt.DtkISOYear,
			pgdt.DtkEpoch:
			if date == pgdt.DateMinusInfinity {
				return "-Infinity", nil
			}
			return "Infinity", nil
		}
		return nil, errUnitNotSupported(lowunits, dateName)

	case typ == pgdt.Units:
		jd := int(date) + pgdt.PostgresEpochJDate
		year, mon, mday := pgdt.J2Date(jd)
		switch val {
		case pgdt.DtkDay:
			intresult = int64(mday)

		case pgdt.DtkMonth:
			intresult = int64(mon)

		case pgdt.DtkQuarter:
			intresult = int64((mon-1)/3 + 1)

		case pgdt.DtkWeek:
			intresult = int64(pgdt.Date2IsoWeek(year, mon, mday))

		case pgdt.DtkYear:
			intresult = partYear(year)

		case pgdt.DtkDecade:
			intresult = partDecade(year)

		case pgdt.DtkCentury:
			intresult = partCentury(year)

		case pgdt.DtkMillennium:
			intresult = partMillennium(year)

		case pgdt.DtkJulian:
			intresult = int64(jd)

		case pgdt.DtkISOYear:
			intresult = partIsoYear(year, mon, mday)

		case pgdt.DtkDOW, pgdt.DtkISODOW:
			intresult = partDow(year, mon, mday, val == pgdt.DtkISODOW)

		case pgdt.DtkDOY:
			intresult = partDoy(year, mon, mday)

		default:
			return nil, errUnitNotSupported(lowunits, dateName)
		}

	case typ == pgdt.Reserv:
		if val != pgdt.DtkEpoch {
			return nil, errUnitNotSupported(lowunits, dateName)
		}
		intresult = (int64(date) + pgdt.PostgresEpochJDate - pgdt.UnixEpochJDate) * pgdt.SecsPerDay

	default:
		return nil, errUnitNotRecognized(lowunits, dateName)
	}
	return strconv.FormatInt(intresult, 10), nil
}

// timePart is time_part_common and timetz_part_common (date.c:2205, :2992).
func timePart(retnumeric, isTz bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		units, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		var time int64
		var zone int32
		name := timeName
		if isTz {
			name = timetzName
			if time, zone, err = argTimeTz(args, 1); err != nil {
				return nil, err
			}
		} else if time, err = argInt(args, 1); err != nil {
			return nil, err
		}
		lowunits, typ, val := decodeUnits(units)

		var intresult int64
		switch {
		case typ == pgdt.Units:
			var tm pgdt.Tm
			fsec := pgdt.Time2Tm(time, &tm)
			tz := zone // an int in C: -tz wraps for the most negative zone
			switch {
			case isTz && val == pgdt.DtkTZ:
				intresult = int64(-tz)

			case isTz && val == pgdt.DtkTZMinute:
				intresult = int64((-tz / pgdt.SecsPerMinute) % pgdt.MinsPerHour)

			case isTz && val == pgdt.DtkTZHour:
				intresult = int64(-tz / pgdt.SecsPerHour)

			case val == pgdt.DtkMicrosec:
				intresult = int64(tm.Sec)*1000000 + fsec

			case val == pgdt.DtkMillisec:
				return partMilliSecond(tm.Sec, fsec, retnumeric), nil

			case val == pgdt.DtkSecond:
				return partSecond(tm.Sec, fsec, retnumeric), nil

			case val == pgdt.DtkMinute:
				intresult = int64(tm.Min)

			case val == pgdt.DtkHour:
				intresult = int64(tm.Hour)

			default:
				return nil, errUnitNotSupported(lowunits, name)
			}

		case typ == pgdt.Reserv && val == pgdt.DtkEpoch:
			if isTz {
				if retnumeric {
					return int64DivFastToNumeric(time+int64(zone)*pgdt.UsecsPerSec, 6), nil
				}
				return float64(time)/1000000.0 + float64(zone), nil
			}
			if retnumeric {
				return int64DivFastToNumeric(time, 6), nil
			}
			return float64(time) / 1000000.0, nil

		default:
			return nil, errUnitNotRecognized(lowunits, name)
		}
		return partInt(intresult, retnumeric), nil
	}
}

// nonFiniteIntervalPart is NonFiniteIntervalPart (timestamp.c:6064): +-Infinity if that is the result
// for the unit, otherwise zero, which the caller takes as NULL.
func nonFiniteIntervalPart(typ, unit int, lowunits string, isNegative bool) (float64, error) {
	if typ != pgdt.Units && typ != pgdt.Reserv {
		return 0, errUnitNotRecognized(lowunits, intervalName)
	}
	switch unit {
	// Oscillating units
	case pgdt.DtkMicrosec, pgdt.DtkMillisec, pgdt.DtkSecond, pgdt.DtkMinute, pgdt.DtkWeek, pgdt.DtkMonth,
		pgdt.DtkQuarter:
		return 0, nil

	// Monotonically-increasing units
	case pgdt.DtkHour, pgdt.DtkDay, pgdt.DtkYear, pgdt.DtkDecade, pgdt.DtkCentury, pgdt.DtkMillennium,
		pgdt.DtkEpoch:
		if isNegative {
			return math.Inf(-1), nil
		}
		return math.Inf(1), nil
	}
	return 0, errUnitNotSupported(lowunits, intervalName)
}

// intervalPart is interval_part_common (timestamp.c:6110).
func intervalPart(retnumeric bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		units, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		interval, err := argInterval(args, 1)
		if err != nil {
			return nil, err
		}
		lowunits, typ, val := decodeUnits(units)

		if interval.NotFinite() {
			r, err := nonFiniteIntervalPart(typ, val, lowunits, interval.IsNoBegin())
			if err != nil {
				return nil, err
			}
			if r == 0 {
				return nil, nil
			}
			return partInfinity(r, retnumeric), nil
		}

		var intresult int64
		switch {
		case typ == pgdt.Units:
			tm := pgdt.Interval2Itm(interval)
			switch val {
			case pgdt.DtkMicrosec:
				intresult = int64(tm.Sec)*1000000 + tm.Usec

			case pgdt.DtkMillisec:
				return partMilliSecond(tm.Sec, tm.Usec, retnumeric), nil

			case pgdt.DtkSecond:
				return partSecond(tm.Sec, tm.Usec, retnumeric), nil

			case pgdt.DtkMinute:
				intresult = int64(tm.Min)

			case pgdt.DtkHour:
				intresult = tm.Hour

			case pgdt.DtkDay:
				intresult = int64(tm.Mday)

			case pgdt.DtkWeek:
				intresult = int64(tm.Mday / 7)

			case pgdt.DtkMonth:
				intresult = int64(tm.Mon)

			case pgdt.DtkQuarter:
				// We want to maintain the rule that a field extracted from a negative interval is the
				// negative of the field's value for the sign-reversed interval.  The broken-down tm_year and
				// tm_mon aren't very helpful for that, so work from interval->month.
				if interval.Month >= 0 {
					intresult = int64(tm.Mon/3 + 1)
				} else {
					intresult = -int64((int(-interval.Month)%pgdt.MonthsPerYear)/3 + 1)
				}

			case pgdt.DtkYear:
				intresult = int64(tm.Year)

			// caution: C division may have negative remainder
			case pgdt.DtkDecade:
				intresult = int64(tm.Year / 10)

			case pgdt.DtkCentury:
				intresult = int64(tm.Year / 100)

			case pgdt.DtkMillennium:
				intresult = int64(tm.Year / 1000)

			default:
				return nil, errUnitNotSupported(lowunits, intervalName)
			}

		case typ == pgdt.Reserv && val == pgdt.DtkEpoch:
			month, day := int64(interval.Month), int64(interval.Day)
			if retnumeric {
				// To do this calculation in integer arithmetic even though DAYS_PER_YEAR is fractional,
				// multiply everything by 4 and then divide by 4 again at the end.  This relies on
				// DAYS_PER_YEAR being a multiple of 0.25 and on SECS_PER_DAY being a multiple of 4.
				secsFromDayMonth := (int64(4*daysPerYear)*(month/pgdt.MonthsPerYear) +
					int64(4*daysPerMonth)*(month%pgdt.MonthsPerYear) +
					4*day) * (pgdt.SecsPerDay / 4)

				// result = secs_from_day_month + interval->time / 1'000'000
				//        = (secs_from_day_month * 1'000'000 + interval->time) / 1'000'000
				//
				// Try the computation inside int64; if it overflows, do it in numeric (slower). This
				// overflow happens around 10^9 days, so not common in practice.
				if secsFromDayMonth <= math.MaxInt64/1000000 && secsFromDayMonth >= math.MinInt64/1000000 {
					if v, ovf := addOvf64(secsFromDayMonth*1000000, interval.Time); !ovf {
						return int64DivFastToNumeric(v, 6), nil
					}
				}
				frac, err := pgnum.Parse(int64DivFastToNumeric(interval.Time, 6))
				if err != nil {
					return nil, err
				}
				sum, err := pgnum.Add(frac, pgnum.FromInt64(secsFromDayMonth))
				if err != nil {
					return nil, err
				}
				return sum.String(), nil
			}
			result := float64(interval.Time) / 1000000.0
			result += (float64(daysPerYear) * pgdt.SecsPerDay) * float64(month/pgdt.MonthsPerYear)
			result += (float64(daysPerMonth) * pgdt.SecsPerDay) * float64(month%pgdt.MonthsPerYear)
			result += float64(pgdt.SecsPerDay) * float64(day)
			return result, nil

		default:
			return nil, errUnitNotRecognized(lowunits, intervalName)
		}
		return partInt(intresult, retnumeric), nil
	}
}
