package pgfunc

import (
	"math"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The arithmetic of timestamp, timestamptz, date and interval, from timestamp.c and date.c of
// PostgreSQL 18.7: sums and differences with intervals, the interval operators, justify_*, age, and
// the constructors make_date, make_timestamp, make_timestamptz, make_interval and to_timestamp. An
// interval is the 16-byte Datum of interval_send (pgtypes/interval.go).

func init() {
	// A function over a timestamp-like value and an interval; those of the second row have the interval
	// first: the SQL-language commutators of system_functions.sql, whose body is $2 + $1.
	tsPl := func(_ *Ctx, ts int64, span pgdt.Interval) (int64, error) { return timestampPlInterval(ts, span) }
	tsMi := func(_ *Ctx, ts int64, span pgdt.Interval) (int64, error) {
		return timestampMiInterval(ts, span)
	}
	tzPl := func(c *Ctx, ts int64, span pgdt.Interval) (int64, error) {
		return timestamptzPlIntervalInternal(ts, span, zoneOf(c))
	}
	tzMi := func(c *Ctx, ts int64, span pgdt.Interval) (int64, error) {
		return timestamptzMiIntervalInternal(ts, span, zoneOf(c))
	}
	datePl := func(_ *Ctx, d int64, span pgdt.Interval) (int64, error) {
		ts, err := date2TimestampOrError(int32(d))
		if err != nil {
			return 0, err
		}
		return timestampPlInterval(ts, span)
	}
	dateMi := func(_ *Ctx, d int64, span pgdt.Interval) (int64, error) {
		ts, err := date2TimestampOrError(int32(d))
		if err != nil {
			return 0, err
		}
		return timestampMiInterval(ts, span)
	}

	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_TIMESTAMP_PL_INTERVAL, withInterval(tsPl, false)},              // timestamp_pl_interval, timestamp.c:3112
		{pgoid.F_TIMESTAMP_MI_INTERVAL, withInterval(tsMi, false)},              // timestamp_mi_interval, timestamp.c:3229
		{pgoid.F_TIMESTAMPTZ_PL_INTERVAL, withInterval(tzPl, false)},            // timestamptz_pl_interval, timestamp.c:3402
		{pgoid.F_TIMESTAMPTZ_MI_INTERVAL, withInterval(tzMi, false)},            // timestamptz_mi_interval, timestamp.c:3411
		{pgoid.F_DATE_ADD_TIMESTAMPTZ_INTERVAL, withInterval(tzPl, false)},      // date_add, pg_proc.dat:2518: prosrc timestamptz_pl_interval
		{pgoid.F_DATE_SUBTRACT_TIMESTAMPTZ_INTERVAL, withInterval(tzMi, false)}, // date_subtract, pg_proc.dat:2530: prosrc timestamptz_mi_interval
		{pgoid.F_DATE_PL_INTERVAL, withInterval(datePl, false)},                 // date_pl_interval, date.c:1311
		{pgoid.F_DATE_MI_INTERVAL, withInterval(dateMi, false)},                 // date_mi_interval, date.c:1331
		{pgoid.F_INTERVAL_PL_DATE, withInterval(datePl, true)},                  // interval_pl_date, system_functions.sql: $2 + $1
		{pgoid.F_INTERVAL_PL_TIMESTAMP, withInterval(tsPl, true)},               // interval_pl_timestamp, system_functions.sql: $2 + $1
		{pgoid.F_INTERVAL_PL_TIMESTAMPTZ, withInterval(tzPl, true)},             // interval_pl_timestamptz, system_functions.sql: $2 + $1

		{pgoid.F_TIMESTAMP_MI, timestampMi},   // timestamp_mi, timestamp.c:2849
		{pgoid.F_TIMESTAMPTZ_MI, timestampMi}, // timestamptz_mi is the same C function as timestamp_mi

		{pgoid.F_INTERVAL_UM, intervalUn(intervalUm)},                   // interval_um, timestamp.c:3468
		{pgoid.F_INTERVAL_PL, intervalBin(intervalPl)},                  // interval_pl, timestamp.c:3525
		{pgoid.F_INTERVAL_MI, intervalBin(intervalMi)},                  // interval_mi, timestamp.c:3581
		{pgoid.F_INTERVAL_MUL, intervalFloat(intervalMul, false)},       // interval_mul, timestamp.c:3630
		{pgoid.F_MUL_D_INTERVAL, intervalFloat(intervalMul, true)},      // mul_d_interval, timestamp.c:3750
		{pgoid.F_INTERVAL_DIV, intervalFloat(intervalDiv, false)},       // interval_div, timestamp.c:3760
		{pgoid.F_JUSTIFY_HOURS, intervalUn(intervalJustifyHours)},       // interval_justify_hours, timestamp.c:3023
		{pgoid.F_JUSTIFY_DAYS, intervalUn(intervalJustifyDays)},         // interval_justify_days, timestamp.c:3065
		{pgoid.F_JUSTIFY_INTERVAL, intervalUn(intervalJustifyInterval)}, // interval_justify_interval, timestamp.c:2943

		{pgoid.F_AGE_TIMESTAMP_TIMESTAMP, ageFunc(false)},                                          // timestamp_age, timestamp.c:4318
		{pgoid.F_AGE_TIMESTAMPTZ_TIMESTAMPTZ, ageFunc(true)},                                       // timestamptz_age, timestamp.c:4464
		{pgoid.F_AGE_TIMESTAMPTZ, ageCurrentDate(true)},                                            // age(timestamptz), system_functions.sql: age(cast(current_date as timestamptz), $1)
		{pgoid.F_AGE_TIMESTAMP, ageCurrentDate(false)},                                             // age(timestamp), system_functions.sql: age(cast(current_date as timestamp), $1)
		{pgoid.F_MAKE_DATE, makeDate},                                                              // make_date, date.c:246
		{pgoid.F_MAKE_TIMESTAMP, makeTimestamp},                                                    // make_timestamp, timestamp.c:645
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8, makeTimestamptz},                // make_timestamptz, timestamp.c:665
		{pgoid.F_MAKE_TIMESTAMPTZ_INT4_INT4_INT4_INT4_INT4_FLOAT8_TEXT, makeTimestamptzAtTimezone}, // make_timestamptz_at_timezone, timestamp.c:686
		{pgoid.F_MAKE_INTERVAL, makeInterval},                                                      // make_interval, timestamp.c:1530
		{pgoid.F_TO_TIMESTAMP_FLOAT8, float8Timestamptz},                                           // float8_timestamptz, timestamp.c:726
	} {
		Register(r.oid, r.f)
	}
}

func errIntervalRange() error {
	return pgerr.New(pgerr.DatetimeValueOutOfRange, "interval out of range")
}

func intervalDatum(span pgdt.Interval) pgtypes.Datum { return pgdt.IntervalSend(span) }

func notFiniteTimestamp(t int64) bool {
	return t == pgdt.TimestampInfinity || t == pgdt.TimestampMinusInfinity
}

// The overflow checks of pg_add_s32_overflow and its relatives: the wrapped result and whether it
// overflowed.
func add32(a, b int32) (int32, bool) { s := int64(a) + int64(b); return int32(s), s != int64(int32(s)) }
func sub32(a, b int32) (int32, bool) { d := int64(a) - int64(b); return int32(d), d != int64(int32(d)) }
func mul32(a, b int32) (int32, bool) { p := int64(a) * int64(b); return int32(p), p != int64(int32(p)) }
func addOvf64(a, b int64) (int64, bool) {
	s := a + b
	return s, (a >= 0) == (b >= 0) && (s >= 0) != (a >= 0)
}
func subOvf64(a, b int64) (int64, bool) {
	d := a - b
	return d, (a >= 0) != (b >= 0) && (d >= 0) != (a >= 0)
}

// FLOAT8_FITS_IN_INT32 and FLOAT8_FITS_IN_INT64 (c.h:1079-1082).
func float8FitsInt32(f float64) bool { return f >= math.MinInt32 && f < -float64(math.MinInt32) }
func float8FitsInt64(f float64) bool { return f >= math.MinInt64 && f < -float64(math.MinInt64) }

// withInterval makes the Func of a function over an int64 value and an interval; swapped has the
// interval as the first argument.
func withInterval(f func(c *Ctx, v int64, span pgdt.Interval) (int64, error), swapped bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		vi, si := 0, 1
		if swapped {
			vi, si = 1, 0
		}
		v, err := argInt(args, vi)
		if err != nil {
			return nil, err
		}
		span, err := argInterval(args, si)
		if err != nil {
			return nil, err
		}
		r, err := f(c, v, span)
		if err != nil {
			return nil, err
		}
		return r, nil
	}
}

func intervalUn(f func(span pgdt.Interval) (pgdt.Interval, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		span, err := argInterval(args, 0)
		if err != nil {
			return nil, err
		}
		r, err := f(span)
		if err != nil {
			return nil, err
		}
		return intervalDatum(r), nil
	}
}

func intervalBin(f func(a, b pgdt.Interval) (pgdt.Interval, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := argInterval2(args)
		if err != nil {
			return nil, err
		}
		r, err := f(a, b)
		if err != nil {
			return nil, err
		}
		return intervalDatum(r), nil
	}
}

// intervalFloat is a function of an interval and a float8, in that order unless reversed.
func intervalFloat(f func(span pgdt.Interval, factor float64) (pgdt.Interval, error), reversed bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		si, fi := 0, 1
		if reversed {
			si, fi = 1, 0
		}
		span, err := argInterval(args, si)
		if err != nil {
			return nil, err
		}
		factor, err := argFloat(args, fi)
		if err != nil {
			return nil, err
		}
		r, err := f(span, factor)
		if err != nil {
			return nil, err
		}
		return intervalDatum(r), nil
	}
}

// date2TimestampOrError is date2timestamp (date.c:659): the error of an overflow.
func date2TimestampOrError(date int32) (int64, error) {
	r, overflow := date2Timestamp(date)
	if overflow != 0 {
		return 0, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range for timestamp")
	}
	return r, nil
}

// addMonths is the month arithmetic of timestamp_pl_interval and timestamptz_pl_interval_internal
// (timestamp.c:3157-3174): the month and year of tm moved by months, the day clamped to the end of the
// month. It returns false on overflow.
func addMonths(tm *pgdt.Tm, months int32) bool {
	m, ovf := add32(int32(tm.Mon), months)
	if ovf {
		return false
	}
	mon := int(m)
	if mon > pgdt.MonthsPerYear {
		tm.Year += (mon - 1) / pgdt.MonthsPerYear
		mon = (mon-1)%pgdt.MonthsPerYear + 1
	} else if mon < 1 {
		tm.Year += mon/pgdt.MonthsPerYear - 1
		mon = mon%pgdt.MonthsPerYear + pgdt.MonthsPerYear
	}
	tm.Mon = mon
	// adjust for end of month boundary problems...
	tm.Mday = min(tm.Mday, pgdt.DaysInMonth(tm.Year, tm.Mon))
	return true
}

// addDays is the day arithmetic of the same functions (timestamp.c:3198-3204): tm moved by days
// through the Julian day number, which must not fall below minJulian. It returns false on overflow.
func addDays(tm *pgdt.Tm, days int32, minJulian int32) bool {
	julian, ovf := add32(int32(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday)), days)
	if ovf || julian < minJulian {
		return false
	}
	tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(int(julian))
	return true
}

// plIntervalInfinite handles the infinite intervals and timestamps of timestamp_pl_interval and
// timestamptz_pl_interval_internal: done is true when result is the answer.
func plIntervalInfinite(timestamp int64, span pgdt.Interval) (result int64, done bool, err error) {
	switch {
	case span.IsNoBegin():
		if timestamp == pgdt.TimestampInfinity {
			return 0, true, errTimestampRange()
		}
		return pgdt.TimestampMinusInfinity, true, nil
	case span.IsNoEnd():
		if timestamp == pgdt.TimestampMinusInfinity {
			return 0, true, errTimestampRange()
		}
		return pgdt.TimestampInfinity, true, nil
	case notFiniteTimestamp(timestamp):
		return timestamp, true, nil
	}
	return 0, false, nil
}

// addTime is the end of both: the time part added and the range checked.
func addTime(timestamp, usec int64) (int64, error) {
	timestamp, ovf := addOvf64(timestamp, usec)
	if ovf || !pgdt.IsValidTimestamp(timestamp) {
		return 0, errTimestampRange()
	}
	return timestamp, nil
}

// timestampPlInterval is timestamp_pl_interval (timestamp.c:3112): the months first, then the days,
// then the time.
func timestampPlInterval(timestamp int64, span pgdt.Interval) (int64, error) {
	if r, done, err := plIntervalInfinite(timestamp, span); done {
		return r, err
	}
	if span.Month != 0 {
		tm, fsec, ok := pgdt.Timestamp2Tm(timestamp, nil)
		if !ok || !addMonths(&tm, span.Month) {
			return 0, errTimestampRange()
		}
		if timestamp, ok = pgdt.Tm2Timestamp(&tm, fsec, nil); !ok {
			return 0, errTimestampRange()
		}
	}
	if span.Day != 0 {
		tm, fsec, ok := pgdt.Timestamp2Tm(timestamp, nil)
		if !ok || !addDays(&tm, span.Day, 0) {
			return 0, errTimestampRange()
		}
		if timestamp, ok = pgdt.Tm2Timestamp(&tm, fsec, nil); !ok {
			return 0, errTimestampRange()
		}
	}
	return addTime(timestamp, span.Time)
}

// timestampMiInterval is timestamp_mi_interval (timestamp.c:3229).
func timestampMiInterval(timestamp int64, span pgdt.Interval) (int64, error) {
	neg, err := intervalUm(span)
	if err != nil {
		return 0, err
	}
	return timestampPlInterval(timestamp, neg)
}

// timestamptzMiIntervalInternal is timestamptz_mi_interval_internal (timestamp.c:3387): the sum with the
// negated interval.
func timestamptzMiIntervalInternal(timestamp int64, span pgdt.Interval, attimezone *pgdt.Zone) (int64, error) {
	neg, err := intervalUm(span)
	if err != nil {
		return 0, err
	}
	return timestamptzPlIntervalInternal(timestamp, neg, attimezone)
}

// timestamptzPlIntervalInternal is timestamptz_pl_interval_internal (timestamp.c:3255) in the zone
// attimezone: the same sum as for a timestamp, on the local time of the zone, with the offset that
// the new local time has.
func timestamptzPlIntervalInternal(timestamp int64, span pgdt.Interval, attimezone *pgdt.Zone) (int64, error) {
	if r, done, err := plIntervalInfinite(timestamp, span); done {
		return r, err
	}
	if span.Month != 0 {
		tm, fsec, ok := pgdt.Timestamp2Tm(timestamp, attimezone)
		if !ok || !addMonths(&tm, span.Month) {
			return 0, errTimestampRange()
		}
		tz, _ := attimezone.DetermineOffset(&tm)
		if timestamp, ok = pgdt.Tm2Timestamp(&tm, fsec, &tz); !ok {
			return 0, errTimestampRange()
		}
	}
	if span.Day != 0 {
		tm, fsec, ok := pgdt.Timestamp2Tm(timestamp, attimezone)
		// A Julian day of -1 is allowed, to avoid timezone-dependent failures (timestamp.c:3344).
		if !ok || !addDays(&tm, span.Day, -1) {
			return 0, errTimestampRange()
		}
		tz, _ := attimezone.DetermineOffset(&tm)
		if timestamp, ok = pgdt.Tm2Timestamp(&tm, fsec, &tz); !ok {
			return 0, errTimestampRange()
		}
	}
	return addTime(timestamp, span.Time)
}

// timestampMi is timestamp_mi (timestamp.c:2849), also timestamptz_mi: an infinity gives an infinite
// interval, except infinity minus itself, and the difference is justified to whole days of 24 hours.
func timestampMi(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	dt1, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	dt2, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if notFiniteTimestamp(dt1) || notFiniteTimestamp(dt2) {
		span, err := infiniteDifference(dt1, dt2)
		if err != nil {
			return nil, err
		}
		return intervalDatum(span), nil
	}
	t, ovf := subOvf64(dt1, dt2)
	if ovf {
		return nil, errIntervalRange()
	}
	// This is wrong, but removing it breaks a lot of regression tests (timestamp.c:2899).
	span, err := intervalJustifyHours(pgdt.Interval{Time: t})
	if err != nil {
		return nil, err
	}
	return intervalDatum(span), nil
}

// infiniteDifference is the handling of infinities in timestamp_mi, timestamp_age and timestamptz_age
// (timestamp.c:2863, :4340, :4488), for a difference in which at least one side is infinite or, in
// the two age functions, any case: the infinite interval, or an error for infinity minus itself.
func infiniteDifference(dt1, dt2 int64) (pgdt.Interval, error) {
	switch {
	case dt1 == pgdt.TimestampMinusInfinity:
		if dt2 == pgdt.TimestampMinusInfinity {
			return pgdt.Interval{}, errIntervalRange()
		}
		return pgdt.IntervalNoBegin, nil
	case dt1 == pgdt.TimestampInfinity:
		if dt2 == pgdt.TimestampInfinity {
			return pgdt.Interval{}, errIntervalRange()
		}
		return pgdt.IntervalNoEnd, nil
	case dt2 == pgdt.TimestampMinusInfinity:
		return pgdt.IntervalNoEnd, nil
	}
	return pgdt.IntervalNoBegin, nil // dt2 is infinity
}

// intervalSign is interval_sign (timestamp.c:2577).
func intervalSign(span pgdt.Interval) int {
	hi, lo := pgdt.IntervalCmpValue(span)
	switch {
	case hi < 0:
		return -1
	case hi > 0 || lo != 0:
		return 1
	}
	return 0
}

// intervalUm is interval_um_internal (timestamp.c:3448).
func intervalUm(span pgdt.Interval) (pgdt.Interval, error) {
	switch {
	case span.IsNoBegin():
		return pgdt.IntervalNoEnd, nil
	case span.IsNoEnd():
		return pgdt.IntervalNoBegin, nil
	}
	t, o1 := subOvf64(0, span.Time)
	d, o2 := sub32(0, span.Day)
	m, o3 := sub32(0, span.Month)
	r := pgdt.Interval{Time: t, Day: d, Month: m}
	if o1 || o2 || o3 || r.NotFinite() {
		return r, errIntervalRange()
	}
	return r, nil
}

// intervalPl is interval_pl (timestamp.c:3525): infinity plus its opposite is an error.
func intervalPl(a, b pgdt.Interval) (pgdt.Interval, error) {
	switch {
	case a.IsNoBegin():
		if b.IsNoEnd() {
			return a, errIntervalRange()
		}
		return pgdt.IntervalNoBegin, nil
	case a.IsNoEnd():
		if b.IsNoBegin() {
			return a, errIntervalRange()
		}
		return pgdt.IntervalNoEnd, nil
	case b.NotFinite():
		return b, nil
	}
	// finite_interval_pl (timestamp.c:3510)
	m, o1 := add32(a.Month, b.Month)
	d, o2 := add32(a.Day, b.Day)
	t, o3 := addOvf64(a.Time, b.Time)
	r := pgdt.Interval{Time: t, Day: d, Month: m}
	if o1 || o2 || o3 || r.NotFinite() {
		return r, errIntervalRange()
	}
	return r, nil
}

// intervalMi is interval_mi (timestamp.c:3581).
func intervalMi(a, b pgdt.Interval) (pgdt.Interval, error) {
	switch {
	case a.IsNoBegin():
		if b.IsNoBegin() {
			return a, errIntervalRange()
		}
		return pgdt.IntervalNoBegin, nil
	case a.IsNoEnd():
		if b.IsNoEnd() {
			return a, errIntervalRange()
		}
		return pgdt.IntervalNoEnd, nil
	case b.IsNoBegin():
		return pgdt.IntervalNoEnd, nil
	case b.IsNoEnd():
		return pgdt.IntervalNoBegin, nil
	}
	// finite_interval_mi (timestamp.c:3566)
	m, o1 := sub32(a.Month, b.Month)
	d, o2 := sub32(a.Day, b.Day)
	t, o3 := subOvf64(a.Time, b.Time)
	r := pgdt.Interval{Time: t, Day: d, Month: m}
	if o1 || o2 || o3 || r.NotFinite() {
		return r, errIntervalRange()
	}
	return r, nil
}

// intervalMul is interval_mul (timestamp.c:3630). The whole part of the month and day products stays in
// its field, and the fractions cascade down: months to days, days to seconds, as the C code does with
// the same rounding (TSROUND, rint). The products and sums are kept apart by conversions so that
// no fused multiply-add changes a result.
func intervalMul(span pgdt.Interval, factor float64) (pgdt.Interval, error) {
	if math.IsNaN(factor) {
		return pgdt.Interval{}, errIntervalRange()
	}
	if span.NotFinite() {
		if factor == 0 {
			return pgdt.Interval{}, errIntervalRange()
		}
		if factor < 0 {
			return intervalUm(span)
		}
		return span, nil
	}
	if math.IsInf(factor, 0) {
		isign := intervalSign(span)
		if isign == 0 {
			return pgdt.Interval{}, errIntervalRange()
		}
		if factor*float64(isign) < 0 {
			return pgdt.IntervalNoBegin, nil
		}
		return pgdt.IntervalNoEnd, nil
	}
	return cascadeFractions(span, func(n int32) float64 { return float64(float64(n) * factor) },
		func(t int64) float64 { return float64(float64(t) * factor) })
}

// intervalDiv is interval_div (timestamp.c:3760).
func intervalDiv(span pgdt.Interval, factor float64) (pgdt.Interval, error) {
	if factor == 0 {
		return pgdt.Interval{}, errDivByZero()
	}
	if math.IsNaN(factor) {
		return pgdt.Interval{}, errIntervalRange()
	}
	if span.NotFinite() {
		if math.IsInf(factor, 0) {
			return pgdt.Interval{}, errIntervalRange()
		}
		if factor < 0 {
			return intervalUm(span)
		}
		return span, nil
	}
	return cascadeFractions(span, func(n int32) float64 { return float64(n) / factor },
		func(t int64) float64 { return float64(t) / factor })
}

// cascadeFractions is the common body of interval_mul and interval_div (timestamp.c:3679-3738,
// :3801-3839): scale gives a month or day count scaled by the factor, scaleTime the time.
func cascadeFractions(span pgdt.Interval, scale func(int32) float64, scaleTime func(int64) float64) (pgdt.Interval, error) {
	var result pgdt.Interval
	v := scale(span.Month)
	if math.IsNaN(v) || !float8FitsInt32(v) {
		return result, errIntervalRange()
	}
	result.Month = int32(v)
	v = scale(span.Day)
	if math.IsNaN(v) || !float8FitsInt32(v) {
		return result, errIntervalRange()
	}
	result.Day = int32(v)

	// The fractions of the month and day products cascade down, not up, so the user can choose to
	// cascade up later with justify_hours and justify_days.
	tsround := func(j float64) float64 { return math.RoundToEven(float64(j*1000000.0)) / 1000000.0 }
	monthRemainderDays := float64(float64(scale(span.Month)-float64(result.Month)) * daysPerMonth)
	monthRemainderDays = tsround(monthRemainderDays)
	secRemainder := float64(float64(scale(span.Day)-float64(result.Day)+monthRemainderDays-float64(int(monthRemainderDays))) * pgdt.SecsPerDay)
	secRemainder = tsround(secRemainder)

	// Might have 24:00:00 hours due to rounding, or more because of the cascade from months and days.
	if math.Abs(secRemainder) >= pgdt.SecsPerDay {
		whole := int32(int(secRemainder / pgdt.SecsPerDay))
		var ovf bool
		if result.Day, ovf = add32(result.Day, whole); ovf {
			return result, errIntervalRange()
		}
		secRemainder -= float64(int(secRemainder/pgdt.SecsPerDay)) * pgdt.SecsPerDay
	}

	// cascade units down
	var ovf bool
	if result.Day, ovf = add32(result.Day, int32(monthRemainderDays)); ovf {
		return result, errIntervalRange()
	}
	v = math.RoundToEven(scaleTime(span.Time) + float64(secRemainder*pgdt.UsecsPerSec))
	if math.IsNaN(v) || !float8FitsInt64(v) {
		return result, errIntervalRange()
	}
	result.Time = int64(v)
	if result.NotFinite() {
		return result, errIntervalRange()
	}
	return result, nil
}

// daysPerMonth is DAYS_PER_MONTH (datatype/timestamp.h:107): the days that justify_* count in a month.
const daysPerMonth = 30

// intervalJustifyInterval is interval_justify_interval (timestamp.c:2943): the time within a day, the
// days within a month, and the same sign in all three fields.
func intervalJustifyInterval(span pgdt.Interval) (pgdt.Interval, error) {
	if span.NotFinite() {
		return span, nil
	}
	// pre-justify days if it might prevent overflow
	if span.Day > 0 && span.Time > 0 || span.Day < 0 && span.Time < 0 {
		wholemonth := span.Day / daysPerMonth
		span.Day -= wholemonth * daysPerMonth
		var ovf bool
		if span.Month, ovf = add32(span.Month, wholemonth); ovf {
			return span, errIntervalRange()
		}
	}
	// abs(wholeday) can't exceed about 1.07e8, so the sum cannot overflow (timestamp.c:2971).
	wholeday := span.Time / pgdt.UsecsPerDay // TMODULO
	span.Time -= wholeday * pgdt.UsecsPerDay
	span.Day += int32(wholeday)

	wholemonth := span.Day / daysPerMonth
	span.Day -= wholemonth * daysPerMonth
	var ovf bool
	if span.Month, ovf = add32(span.Month, wholemonth); ovf {
		return span, errIntervalRange()
	}
	if span.Month > 0 && (span.Day < 0 || span.Day == 0 && span.Time < 0) {
		span.Day += daysPerMonth
		span.Month--
	} else if span.Month < 0 && (span.Day > 0 || span.Day == 0 && span.Time > 0) {
		span.Day -= daysPerMonth
		span.Month++
	}
	if span.Day > 0 && span.Time < 0 {
		span.Time += pgdt.UsecsPerDay
		span.Day--
	} else if span.Day < 0 && span.Time > 0 {
		span.Time -= pgdt.UsecsPerDay
		span.Day++
	}
	return span, nil
}

// intervalJustifyHours is interval_justify_hours (timestamp.c:3023): the time within a day, the excess
// added to the days.
func intervalJustifyHours(span pgdt.Interval) (pgdt.Interval, error) {
	if span.NotFinite() {
		return span, nil
	}
	wholeday := span.Time / pgdt.UsecsPerDay // TMODULO
	span.Time -= wholeday * pgdt.UsecsPerDay
	var ovf bool
	if span.Day, ovf = add32(span.Day, int32(wholeday)); ovf {
		return span, errIntervalRange()
	}
	if span.Day > 0 && span.Time < 0 {
		span.Time += pgdt.UsecsPerDay
		span.Day--
	} else if span.Day < 0 && span.Time > 0 {
		span.Time -= pgdt.UsecsPerDay
		span.Day++
	}
	return span, nil
}

// intervalJustifyDays is interval_justify_days (timestamp.c:3065): the days within a month, the excess
// added to the months.
func intervalJustifyDays(span pgdt.Interval) (pgdt.Interval, error) {
	if span.NotFinite() {
		return span, nil
	}
	wholemonth := span.Day / daysPerMonth
	span.Day -= wholemonth * daysPerMonth
	var ovf bool
	if span.Month, ovf = add32(span.Month, wholemonth); ovf {
		return span, errIntervalRange()
	}
	if span.Month > 0 && span.Day < 0 {
		span.Day += daysPerMonth
		span.Month--
	} else if span.Month < 0 && span.Day > 0 {
		span.Day -= daysPerMonth
		span.Month++
	}
	return span, nil
}

// age is timestamp_age and timestamptz_age (timestamp.c:4318, :4464): the symbolic difference of two
// timestamps, in years, months, days and time, which keeps the year and month fields. zone is nil for a
// timestamp, the session zone for a timestamptz (whose offset difference is ignored on purpose).
func age(dt1, dt2 int64, zone *pgdt.Zone) (pgdt.Interval, error) {
	if notFiniteTimestamp(dt1) || notFiniteTimestamp(dt2) {
		return infiniteDifference(dt1, dt2)
	}
	tm1, fsec1, ok1 := pgdt.Timestamp2Tm(dt1, zone)
	tm2, fsec2, ok2 := pgdt.Timestamp2Tm(dt2, zone)
	if !ok1 || !ok2 {
		return pgdt.Interval{}, errTimestampRange()
	}
	// form the symbolic difference
	var tm pgdt.Itm
	tm.Usec = fsec1 - fsec2
	tm.Sec = tm1.Sec - tm2.Sec
	tm.Min = tm1.Min - tm2.Min
	tm.Hour = int64(tm1.Hour - tm2.Hour)
	tm.Mday = tm1.Mday - tm2.Mday
	tm.Mon = tm1.Mon - tm2.Mon
	tm.Year = tm1.Year - tm2.Year
	flip := func() {
		tm.Usec, tm.Sec, tm.Min, tm.Hour = -tm.Usec, -tm.Sec, -tm.Min, -tm.Hour
		tm.Mday, tm.Mon, tm.Year = -tm.Mday, -tm.Mon, -tm.Year
	}
	if dt1 < dt2 {
		flip()
	}
	// propagate any negative fields into the next higher field
	for tm.Usec < 0 {
		tm.Usec += pgdt.UsecsPerSec
		tm.Sec--
	}
	for tm.Sec < 0 {
		tm.Sec += pgdt.SecsPerMinute
		tm.Min--
	}
	for tm.Min < 0 {
		tm.Min += pgdt.MinsPerHour
		tm.Hour--
	}
	for tm.Hour < 0 {
		tm.Hour += pgdt.HoursPerDay
		tm.Mday--
	}
	for tm.Mday < 0 {
		if dt1 < dt2 {
			tm.Mday += pgdt.DaysInMonth(tm1.Year, tm1.Mon)
		} else {
			tm.Mday += pgdt.DaysInMonth(tm2.Year, tm2.Mon)
		}
		tm.Mon--
	}
	for tm.Mon < 0 {
		tm.Mon += pgdt.MonthsPerYear
		tm.Year--
	}
	// recover sign if necessary...
	if dt1 < dt2 {
		flip()
	}
	span, ok := pgdt.Itm2Interval(&tm)
	if !ok {
		return span, errIntervalRange()
	}
	return span, nil
}

// ageFunc is timestamp_age, or timestamptz_age when tz is set.
func ageFunc(tz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		dt1, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		dt2, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		var zone *pgdt.Zone
		if tz {
			zone = zoneOf(c)
		}
		span, err := age(dt1, dt2, zone)
		if err != nil {
			return nil, err
		}
		return intervalDatum(span), nil
	}
}

// ageCurrentDate is age(timestamptz) and age(timestamp), the SQL-language functions of
// system_functions.sql: age(cast(current_date as <type>), $1).
func ageCurrentDate(tz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		dt2, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		today, err := currentDate(c)
		if err != nil {
			return nil, err
		}
		var dt1 int64
		var zone *pgdt.Zone
		if tz {
			// date_timestamptz (date.c:1392)
			r, overflow := date2Timestamptz(c, int32(today.(int64)))
			if overflow != 0 {
				return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range for timestamp")
			}
			dt1, zone = r, zoneOf(c)
		} else if dt1, err = date2TimestampOrError(int32(today.(int64))); err != nil {
			return nil, err
		}
		span, err := age(dt1, dt2, zone)
		if err != nil {
			return nil, err
		}
		return intervalDatum(span), nil
	}
}

// formatG is %g of PostgreSQL's snprintf (port/snprintf.c:1203) with the default precision of 6, which
// strconv does as C does, except that NaN and the infinities are spelled "NaN" and "Infinity".
func formatG(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}

// formatG2 is "%02g".
func formatG2(f float64) string {
	s := formatG(f)
	if len(s) < 2 {
		s = "0" + s
	}
	return s
}

func errDateField(year, mon, mday int) error {
	return pgerr.New(pgerr.DatetimeFieldOverflow, "date field value out of range: %d-%02d-%02d", year, mon, mday)
}

func errDateOutOfRange(year, mon, mday int) error {
	return pgerr.New(pgerr.DatetimeValueOutOfRange, "date out of range: %d-%02d-%02d", year, mon, mday)
}

// floatTimeOverflows is float_time_overflows (date.c:1516): whether a time of day with seconds as a
// double is out of range.
func floatTimeOverflows(hour, min int, sec float64) bool {
	if hour < 0 || hour > pgdt.HoursPerDay || min < 0 || min >= pgdt.MinsPerHour {
		return true
	}
	// Cope with NaN, and round off before the range check to avoid errors due to imprecise input.
	if math.IsNaN(sec) {
		return true
	}
	sec = math.RoundToEven(sec * pgdt.UsecsPerSec)
	if sec < 0 || sec > pgdt.SecsPerMinute*pgdt.UsecsPerSec {
		return true
	}
	return (int64(hour*pgdt.MinsPerHour+min)*pgdt.SecsPerMinute*pgdt.UsecsPerSec + int64(sec)) > pgdt.UsecsPerDay
}

// args32 reads the first n arguments as int4.
func args32(args []pgtypes.Datum, n int) ([]int, error) {
	out := make([]int, n)
	for i := range out {
		v, err := argInt(args, i)
		if err != nil {
			return nil, err
		}
		out[i] = int(int32(v))
	}
	return out, nil
}

// makeDate is make_date (date.c:246).
func makeDate(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := args32(args, 3)
	if err != nil {
		return nil, err
	}
	tm := pgdt.Tm{Year: a[0], Mon: a[1], Mday: a[2]}
	bc := false
	// Handle negative years as BC
	if tm.Year < 0 {
		bc = true
		if tm.Year == math.MinInt32 { // pg_neg_s32_overflow
			return nil, errDateField(tm.Year, tm.Mon, tm.Mday)
		}
		tm.Year = -tm.Year
	}
	if pgdt.ValidateDate(pgdt.DtkDateM, false, false, bc, &tm) != 0 {
		return nil, errDateField(tm.Year, tm.Mon, tm.Mday)
	}
	// Prevent overflow in Julian-day routines
	if !pgdt.IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		return nil, errDateOutOfRange(tm.Year, tm.Mon, tm.Mday)
	}
	date := int32(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate)
	// Now check for just-out-of-range dates
	if !pgdt.IsValidDate(date) {
		return nil, errDateOutOfRange(tm.Year, tm.Mon, tm.Mday)
	}
	return int64(date), nil
}

// makeTimestampInternal is make_timestamp_internal (timestamp.c:574).
func makeTimestampInternal(year, month, day, hour, min int, sec float64) (int64, error) {
	tm := pgdt.Tm{Year: year, Mon: month, Mday: day}
	bc := false
	// Handle negative years as BC
	if tm.Year < 0 {
		bc = true
		tm.Year = int(-int32(tm.Year)) // wraps for the smallest year, as the C negation does
	}
	if pgdt.ValidateDate(pgdt.DtkDateM, false, false, bc, &tm) != 0 {
		return 0, errDateField(year, month, day)
	}
	if !pgdt.IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		return 0, errDateOutOfRange(year, month, day)
	}
	date := int64(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate)

	// Check for time overflow
	if floatTimeOverflows(hour, min, sec) {
		return 0, pgerr.New(pgerr.DatetimeFieldOverflow, "time field value out of range: %d:%02d:%s", hour, min, formatG2(sec))
	}
	// This should match tm2time
	time := (int64(hour*pgdt.MinsPerHour+min)*pgdt.SecsPerMinute)*pgdt.UsecsPerSec + int64(math.RoundToEven(sec*pgdt.UsecsPerSec))

	result := date * pgdt.UsecsPerDay
	outOfRange := func() error {
		return pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamp out of range: %d-%02d-%02d %d:%02d:%s", year, month, day, hour, min, formatG2(sec))
	}
	if date > math.MaxInt64/pgdt.UsecsPerDay || date < math.MinInt64/pgdt.UsecsPerDay { // pg_mul_s64_overflow
		return 0, outOfRange()
	}
	result, ovf := addOvf64(result, time)
	// final range check catches just-out-of-range timestamps
	if ovf || !pgdt.IsValidTimestamp(result) {
		return 0, outOfRange()
	}
	return result, nil
}

func makeTimestampArgs(args []pgtypes.Datum) (int64, error) {
	a, err := args32(args, 5)
	if err != nil {
		return 0, err
	}
	sec, err := argFloat(args, 5)
	if err != nil {
		return 0, err
	}
	return makeTimestampInternal(a[0], a[1], a[2], a[3], a[4], sec)
}

// makeTimestamp is make_timestamp (timestamp.c:645).
func makeTimestamp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	r, err := makeTimestampArgs(args)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// makeTimestamptz is make_timestamptz (timestamp.c:665): the timestamp read in the session zone.
func makeTimestamptz(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	ts, err := makeTimestampArgs(args)
	if err != nil {
		return nil, err
	}
	r, err := timestamp2TimestamptzOrError(c, ts)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// makeTimestamptzAtTimezone is make_timestamptz_at_timezone (timestamp.c:686): the timestamp read in the
// zone of the seventh argument.
func makeTimestamptzAtTimezone(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	ts, err := makeTimestampArgs(args)
	if err != nil {
		return nil, err
	}
	zone, ok := args[6].(string)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: argument 7 is %T, not text", args[6])
	}
	tm, _, valid := pgdt.Timestamp2Tm(ts, nil)
	if !valid {
		return nil, errTimestampRange()
	}
	tz, err := parseSaneTimezone(c, &tm, zone)
	if err != nil {
		return nil, err
	}
	result := ts + int64(tz)*pgdt.UsecsPerSec // dt2local(timestamp, -tz)
	if !pgdt.IsValidTimestamp(result) {
		return nil, errTimestampRange()
	}
	return result, nil
}

// parseSaneTimezone is parse_sane_timezone (timestamp.c:491): the offset in seconds west of Greenwich
// that the time zone specification zone has at the local time tm.
func parseSaneTimezone(c *Ctx, tm *pgdt.Tm, zone string) (int, error) {
	zone = clipBytes(zone, pgdt.TzStrlenMax) // text_to_cstring_buffer
	// A digit in the first position would be accepted by the zone database but rejected by
	// DecodeTimezone, so it is refused here (timestamp.c:504).
	if zone != "" && zone[0] >= '0' && zone[0] <= '9' {
		e := pgerr.New(pgerr.InvalidParameterValue, "invalid input syntax for type %s: \"%s\"", "numeric time zone", zone)
		e.Hint = "Numeric time zones must have \"-\" or \"+\" as first character."
		return 0, e
	}
	tz, dterr := pgdt.DecodeTimezone(zone)
	if dterr == 0 {
		return tz, nil
	}
	switch dterr {
	case pgdt.DtErrTZDispOverflow:
		return 0, pgerr.New(pgerr.InvalidParameterValue, "numeric time zone \"%s\" out of range", zone)
	case pgdt.DtErrBadFormat:
	default:
		return 0, pgerr.New(pgerr.InvalidParameterValue, "time zone \"%s\" not recognized", zone)
	}
	_, kind, val, tzp, err := decodeTimezoneName(c, zone)
	if err != nil {
		return 0, err
	}
	switch kind {
	case pgdt.TznameFixedOffset:
		return -val, nil // fixed-offset abbreviation
	case pgdt.TznameDynTZ:
		return tzp.DetermineAbbrevOffset(tm, zone), nil // dynamic-offset abbreviation, resolve using specified time
	}
	tz, _ = tzp.DetermineOffset(tm) // full zone name
	return tz, nil
}

// makeInterval is make_interval (timestamp.c:1530).
func makeInterval(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := args32(args, 6)
	if err != nil {
		return nil, err
	}
	secs, err := argFloat(args, 6)
	if err != nil {
		return nil, err
	}
	// Reject out-of-range inputs: any value that causes integer overflow of the interval fields.
	if math.IsInf(secs, 0) || math.IsNaN(secs) {
		return nil, errIntervalRange()
	}
	var result pgdt.Interval
	var o1, o2 bool
	// years and months -> months
	result.Month, o1 = mul32(int32(a[0]), pgdt.MonthsPerYear)
	if result.Month, o2 = add32(result.Month, int32(a[1])); o1 || o2 {
		return nil, errIntervalRange()
	}
	// weeks and days -> days
	result.Day, o1 = mul32(int32(a[2]), pgdt.DaysPerWeek)
	if result.Day, o2 = add32(result.Day, int32(a[3])); o1 || o2 {
		return nil, errIntervalRange()
	}
	// hours and mins -> usecs (cannot overflow 64-bit)
	result.Time = int64(a[4])*pgdt.UsecsPerHour + int64(a[5])*pgdt.UsecsPerMinute
	// secs -> usecs
	us := secs * pgdt.UsecsPerSec // float8_mul
	if math.IsInf(us, 0) {
		return nil, errFloatOverflow()
	}
	us = math.RoundToEven(us)
	var ovf bool
	if !float8FitsInt64(us) {
		return nil, errIntervalRange()
	}
	if result.Time, ovf = addOvf64(result.Time, int64(us)); ovf || result.NotFinite() {
		return nil, errIntervalRange()
	}
	return intervalDatum(result), nil
}

// float8Timestamptz is to_timestamp(float8), float8_timestamptz (timestamp.c:726): the seconds since
// 1970-01-01 as a timestamptz.
func float8Timestamptz(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	seconds, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	// Deal with NaN and infinite inputs ...
	if math.IsNaN(seconds) {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamp cannot be NaN")
	}
	if math.IsInf(seconds, -1) {
		return int64(pgdt.TimestampMinusInfinity), nil
	}
	if math.IsInf(seconds, 1) {
		return int64(pgdt.TimestampInfinity), nil
	}
	orig := seconds
	outOfRange := func() error {
		return pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamp out of range: \"%s\"", formatG(orig))
	}
	// Out of range?
	if seconds < float64(pgdt.SecsPerDay)*float64(pgdt.DateTimeMinJulian-pgdt.UnixEpochJDate) ||
		seconds >= float64(pgdt.SecsPerDay)*float64(pgdt.TimestampEndJulian-pgdt.UnixEpochJDate) {
		return nil, outOfRange()
	}
	// Convert UNIX epoch to Postgres epoch
	seconds -= float64((pgdt.PostgresEpochJDate - pgdt.UnixEpochJDate) * pgdt.SecsPerDay)
	seconds = math.RoundToEven(float64(seconds * pgdt.UsecsPerSec))
	result := int64(seconds)
	// Recheck in case roundoff produces something just out of range
	if !pgdt.IsValidTimestamp(result) {
		return nil, outOfRange()
	}
	return result, nil
}
