package pgfunc

import (
	"fmt"
	"math"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// A date is the int64 Datum of its days since 2000-01-01, a timestamp and a timestamptz the int64
// Datum of their microseconds since 2000-01-01 (pgtypes/datetime.go). Both infinities are the ends of
// the int32 and int64 range. The zone that timestamptz functions use is Env.Zone, which is the
// session_timezone of the C code.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_NOW, clockFunc(xactStart)},                                          // now, timestamp.c:1609
		{pgoid.F_TRANSACTION_TIMESTAMP, clockFunc(xactStart)},                        // transaction_timestamp is now (pg_proc.dat: prosrc now)
		{pgoid.F_STATEMENT_TIMESTAMP, clockFunc(stmtStart)},                          // statement_timestamp, timestamp.c:1615
		{pgoid.F_CLOCK_TIMESTAMP, clockFunc(func(*Ctx) int64 { return pgdt.Now() })}, // clock_timestamp, timestamp.c:1621
		{pgoid.F_TIMEOFDAY, timeofday},                                               // timeofday, timestamp.c:1691
		{pgoid.F_PG_SLEEP, pgSleep},                                                  // pg_sleep, misc.c:370
		{pgoid.F_PG_SLEEP_FOR, pgSleepFor},                                           // pg_sleep_for, system_functions.sql
		{pgoid.F_PG_SLEEP_UNTIL, pgSleepUntil},                                       // pg_sleep_until, system_functions.sql

		{pgoid.F_DATE_LARGER, bin(larger)},          // date_larger, date.c:532
		{pgoid.F_DATE_SMALLER, bin(smaller)},        // date_smaller, date.c:541
		{pgoid.F_TIMESTAMP_LARGER, bin(larger)},     // timestamp_larger, timestamp.c:2834
		{pgoid.F_TIMESTAMP_SMALLER, bin(smaller)},   // timestamp_smaller, timestamp.c:2819
		{pgoid.F_TIMESTAMPTZ_LARGER, bin(larger)},   // timestamptz_larger, the same C function as timestamp_larger
		{pgoid.F_TIMESTAMPTZ_SMALLER, bin(smaller)}, // timestamptz_smaller, the same C function as timestamp_smaller

		{pgoid.F_ISFINITE_DATE, un(func(d int64) (int64, error) {
			return finite(d != pgdt.DateInfinity && d != pgdt.DateMinusInfinity), nil
		})}, // date_finite, date.c:524
		{pgoid.F_ISFINITE_TIMESTAMP, un(timestampFinite)},   // timestamp_finite, timestamp.c:2151
		{pgoid.F_ISFINITE_TIMESTAMPTZ, un(timestampFinite)}, // isfinite(timestamptz) is timestamp_finite

		{pgoid.F_DATE_MI, bin(dateMi)},   // date_mi, date.c:552
		{pgoid.F_DATE_PLI, bin(datePli)}, // date_pli, date.c:569
		{pgoid.F_DATE_MII, bin(dateMii)}, // date_mii, date.c:593
		{pgoid.F_INTEGER_PL_DATE, bin(func(n, d int64) (int64, error) { return datePli(d, n) })}, // integer_pl_date, system_functions.sql: $2 + $1

		{pgoid.F_TIMESTAMP_TIMESTAMP_INT4, timestampScale},     // timestamp_scale, timestamp.c:347
		{pgoid.F_TIMESTAMPTZ_TIMESTAMPTZ_INT4, timestampScale}, // timestamptz_scale, timestamp.c:870

		{pgoid.F_TIMESTAMP_DATE, dateTimestamp},               // date_timestamp, date.c:1348
		{pgoid.F_TIMESTAMPTZ_DATE, dateTimestamptz},           // date_timestamptz, date.c:1392
		{pgoid.F_DATE_TIMESTAMP, timestampDate},               // timestamp_date, date.c:1362
		{pgoid.F_DATE_TIMESTAMPTZ, timestamptzDate},           // timestamptz_date, date.c:1407
		{pgoid.F_TIMESTAMPTZ_TIMESTAMP, timestampTimestamptz}, // timestamp_timestamptz, timestamp.c:6460
		{pgoid.F_TIMESTAMP_TIMESTAMPTZ, timestamptzTimestamp}, // timestamptz_timestamp, timestamp.c:6539
	} {
		Register(r.oid, r.f)
	}

	// The six comparisons and the cmp function of date, timestamp and timestamptz with their own type
	// (date.c:391-445, timestamp.c:2220-2274, the timestamptz ones are the same C functions).
	registerCompare([6]int32{pgoid.F_DATE_EQ, pgoid.F_DATE_NE, pgoid.F_DATE_LT, pgoid.F_DATE_LE, pgoid.F_DATE_GT, pgoid.F_DATE_GE})
	registerCompare([6]int32{pgoid.F_TIMESTAMP_EQ, pgoid.F_TIMESTAMP_NE, pgoid.F_TIMESTAMP_LT, pgoid.F_TIMESTAMP_LE, pgoid.F_TIMESTAMP_GT, pgoid.F_TIMESTAMP_GE})
	registerCompare([6]int32{pgoid.F_TIMESTAMPTZ_EQ, pgoid.F_TIMESTAMPTZ_NE, pgoid.F_TIMESTAMPTZ_LT, pgoid.F_TIMESTAMPTZ_LE, pgoid.F_TIMESTAMPTZ_GT, pgoid.F_TIMESTAMPTZ_GE})
	for _, oid := range []int32{pgoid.F_DATE_CMP, pgoid.F_TIMESTAMP_CMP, pgoid.F_TIMESTAMPTZ_CMP} {
		Register(oid, bin(func(a, b int64) (int64, error) { return int64(cmp3(a, b)), nil }))
	}

	// The cross-type comparisons (date.c:808-1089, timestamp.c:2388-2535). A function whose first
	// argument is the type of the C "internal" comparison's second is reversed, as the C code does.
	registerCross([7]int32{pgoid.F_DATE_EQ_TIMESTAMP, pgoid.F_DATE_NE_TIMESTAMP, pgoid.F_DATE_LT_TIMESTAMP, pgoid.F_DATE_LE_TIMESTAMP, pgoid.F_DATE_GT_TIMESTAMP, pgoid.F_DATE_GE_TIMESTAMP, pgoid.F_DATE_CMP_TIMESTAMP}, false, dateCmpTimestamp)
	registerCross([7]int32{pgoid.F_TIMESTAMP_EQ_DATE, pgoid.F_TIMESTAMP_NE_DATE, pgoid.F_TIMESTAMP_LT_DATE, pgoid.F_TIMESTAMP_LE_DATE, pgoid.F_TIMESTAMP_GT_DATE, pgoid.F_TIMESTAMP_GE_DATE, pgoid.F_TIMESTAMP_CMP_DATE}, true, dateCmpTimestamp)
	registerCross([7]int32{pgoid.F_DATE_EQ_TIMESTAMPTZ, pgoid.F_DATE_NE_TIMESTAMPTZ, pgoid.F_DATE_LT_TIMESTAMPTZ, pgoid.F_DATE_LE_TIMESTAMPTZ, pgoid.F_DATE_GT_TIMESTAMPTZ, pgoid.F_DATE_GE_TIMESTAMPTZ, pgoid.F_DATE_CMP_TIMESTAMPTZ}, false, dateCmpTimestamptz)
	registerCross([7]int32{pgoid.F_TIMESTAMPTZ_EQ_DATE, pgoid.F_TIMESTAMPTZ_NE_DATE, pgoid.F_TIMESTAMPTZ_LT_DATE, pgoid.F_TIMESTAMPTZ_LE_DATE, pgoid.F_TIMESTAMPTZ_GT_DATE, pgoid.F_TIMESTAMPTZ_GE_DATE, pgoid.F_TIMESTAMPTZ_CMP_DATE}, true, dateCmpTimestamptz)
	registerCross([7]int32{pgoid.F_TIMESTAMP_EQ_TIMESTAMPTZ, pgoid.F_TIMESTAMP_NE_TIMESTAMPTZ, pgoid.F_TIMESTAMP_LT_TIMESTAMPTZ, pgoid.F_TIMESTAMP_LE_TIMESTAMPTZ, pgoid.F_TIMESTAMP_GT_TIMESTAMPTZ, pgoid.F_TIMESTAMP_GE_TIMESTAMPTZ, pgoid.F_TIMESTAMP_CMP_TIMESTAMPTZ}, false, timestampCmpTimestamptz)
	registerCross([7]int32{pgoid.F_TIMESTAMPTZ_EQ_TIMESTAMP, pgoid.F_TIMESTAMPTZ_NE_TIMESTAMP, pgoid.F_TIMESTAMPTZ_LT_TIMESTAMP, pgoid.F_TIMESTAMPTZ_LE_TIMESTAMP, pgoid.F_TIMESTAMPTZ_GT_TIMESTAMP, pgoid.F_TIMESTAMPTZ_GE_TIMESTAMP, pgoid.F_TIMESTAMPTZ_CMP_TIMESTAMP}, true, timestampCmpTimestamptz)
}

// cmp3 is timestamp_cmp_internal (timestamp.c:2214), and the comparison of two dates, which is
// dateVal1 < dateVal2 ? -1 : dateVal1 > dateVal2 ? 1 : 0 (date.c:445).
func cmp3(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func finite(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func larger(a, b int64) (int64, error) {
	if a > b {
		return a, nil
	}
	return b, nil
}

func smaller(a, b int64) (int64, error) {
	if a < b {
		return a, nil
	}
	return b, nil
}

func timestampFinite(t int64) (int64, error) {
	return finite(t != pgdt.TimestampInfinity && t != pgdt.TimestampMinusInfinity), nil
}

// zoneOf is session_timezone.
func zoneOf(c *Ctx) *pgdt.Zone {
	if c == nil || c.Env == nil || c.Env.Zone == nil {
		return pgdt.UTC
	}
	return c.Env.Zone
}

// xactStart is GetCurrentTransactionStartTimestamp (xact.c:871), stmtStart GetCurrentStatementStartTimestamp
// (xact.c:880). A context without a session clock gives the current time.
func xactStart(c *Ctx) int64 {
	if c.Env == nil || c.Env.Clock == nil {
		return pgdt.Now()
	}
	return c.Env.Clock.Xact
}

func stmtStart(c *Ctx) int64 {
	if c.Env == nil || c.Env.Clock == nil {
		return pgdt.Now()
	}
	return c.Env.Clock.Stmt
}

// clockFunc is a function without arguments that gives a timestamptz.
func clockFunc(f func(*Ctx) int64) Func {
	return func(c *Ctx, _ []pgtypes.Datum) (pgtypes.Datum, error) { return f(c), nil }
}

// sqlTimestamp is the end of GetSQLCurrentTimestamp and GetSQLLocalTimestamp (timestamp.c:1663,
// :1677): the value rounded to the precision of typmod if there is one.
func sqlTimestamp(ts, typmod int64) (pgtypes.Datum, error) {
	if typmod < 0 {
		return ts, nil
	}
	r, perr := pgdt.AdjustTimestampForTypmod(ts, int32(typmod))
	if perr != nil {
		return nil, perr
	}
	return r, nil
}

// currentDate is GetSQLCurrentDate (date.c:317): the date of the transaction start in the session zone.
func currentDate(c *Ctx) (pgtypes.Datum, error) {
	tm, _, ok := pgdt.Timestamp2Tm(xactStart(c), zoneOf(c))
	if !ok {
		return nil, errTimestampRange()
	}
	return int64(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate), nil
}

func errTimestampRange() error {
	return pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range")
}

func errDateRange() error {
	return pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range")
}

var (
	weekdays = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	months   = [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
)

// timeofday is timestamp.c:1691: the current time in the session zone as pg_strftime prints
// "%a %b %d %H:%M:%S", the microseconds, and "%Y %Z".
func timeofday(c *Ctx, _ []pgtypes.Datum) (pgtypes.Datum, error) {
	tm, fsec, ok := pgdt.Timestamp2Tm(pgdt.Now(), zoneOf(c))
	if !ok {
		return nil, errTimestampRange()
	}
	return fmt.Sprintf("%s %s %02d %02d:%02d:%02d.%06d %s %s", weekdays[pgdt.J2Day(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday))],
		months[tm.Mon-1], tm.Mday, tm.Hour, tm.Min, tm.Sec, fsec, strftimeYear(tm.Year), tm.Zone), nil
}

// strftimeYear is "%Y" of pg_strftime (_yconv, strftime.c:552): the century and the two-digit year,
// each with two digits.
func strftimeYear(year int) string {
	lead, trail := year/100, year%100
	if trail < 0 && lead > 0 {
		trail += 100
		lead--
	} else if lead < 0 && trail > 0 {
		trail -= 100
		lead++
	}
	s := fmt.Sprintf("%02d", lead)
	if lead == 0 && trail < 0 {
		s = "-0"
	}
	if trail < 0 {
		trail = -trail
	}
	return s + fmt.Sprintf("%02d", trail)
}

// pgSleep is pg_sleep (misc.c:370): the wait ends early with the error of a cancel or of the
// statement timeout, which Cancel reports. The end time is in float seconds as in the C code, so an
// infinite or huge wait lasts until a cancel and NaN returns at once.
func pgSleep(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	secs, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	now := func() float64 { return float64(pgdt.Now()) / 1000000.0 } // GetNowFloat
	end := now() + secs
	for {
		if c.Cancel != nil {
			if err := c.Cancel(); err != nil {
				return nil, err
			}
		}
		delay := end - now()
		if !(delay > 0) {
			return "", nil // void
		}
		time.Sleep(min(time.Duration(min(delay, 1)*float64(time.Second)), 5*time.Millisecond))
	}
}

// pgSleepFor is pg_sleep_for, the SQL function of system_functions.sql: pg_sleep(extract(epoch from
// clock_timestamp() + $1) - extract(epoch from clock_timestamp())). An infinite interval gives an
// infinite end, hence an infinite or an ended wait.
func pgSleepFor(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	span, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	end, err := timestamptzPlIntervalInternal(pgdt.Now(), span, zoneOf(c))
	if err != nil {
		return nil, err
	}
	return sleepUntil(c, end)
}

// pgSleepUntil is pg_sleep_until: pg_sleep(extract(epoch from $1) - extract(epoch from clock_timestamp())).
func pgSleepUntil(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	end, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	return sleepUntil(c, end)
}

// sleepUntil calls pg_sleep with the seconds from now to the timestamptz end; extract(epoch) of an
// infinity is the numeric Infinity of that sign.
func sleepUntil(c *Ctx, end int64) (pgtypes.Datum, error) {
	var secs float64
	switch end {
	case pgdt.TimestampInfinity:
		secs = math.Inf(1)
	case pgdt.TimestampMinusInfinity:
		secs = math.Inf(-1)
	default:
		secs = float64(end-pgdt.Now()) / 1000000.0
	}
	return pgSleep(c, []pgtypes.Datum{secs})
}

// dateMi is date_mi (date.c:552).
func dateMi(a, b int64) (int64, error) {
	if a == pgdt.DateInfinity || a == pgdt.DateMinusInfinity || b == pgdt.DateInfinity || b == pgdt.DateMinusInfinity {
		return 0, pgerr.New(pgerr.DatetimeFieldOverflow, "cannot subtract infinite dates")
	}
	return int64(int32(a - b)), nil
}

// datePli is date_pli (date.c:569), dateMii date_mii (date.c:593). The days are an int4 and the sum is
// computed in int32 as in C: the check of its overflow is the comparison with the date.
func datePli(date, days int64) (int64, error) {
	return dateAdd(date, days, false)
}

func dateMii(date, days int64) (int64, error) {
	return dateAdd(date, days, true)
}

func dateAdd(date, days int64, sub bool) (int64, error) {
	if date == pgdt.DateInfinity || date == pgdt.DateMinusInfinity {
		return date, nil // can't change infinity
	}
	d := int32(date)
	n := int32(days)
	var result int32
	var overflow bool
	if sub {
		result = d - n
		overflow = (n >= 0 && result > d) || (n < 0 && result < d)
	} else {
		result = d + n
		overflow = (n >= 0 && result < d) || (n < 0 && result > d)
	}
	if overflow || !pgdt.IsValidDate(result) {
		return 0, errDateRange()
	}
	return int64(result), nil
}

// timestampScale is timestamp_scale and timestamptz_scale (timestamp.c:347, :870).
func timestampScale(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	typmod, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	r, perr := pgdt.AdjustTimestampForTypmod(t, int32(typmod))
	if perr != nil {
		return nil, perr
	}
	return r, nil
}

// date2Timestamp is date2timestamp_opt_overflow (date.c:629): overflow is 1 for a finite date past
// the range of timestamps, with the infinity as the result.
func date2Timestamp(date int32) (result int64, overflow int) {
	switch {
	case date == pgdt.DateMinusInfinity:
		return pgdt.TimestampMinusInfinity, 0
	case date == pgdt.DateInfinity:
		return pgdt.TimestampInfinity, 0
	case date >= pgdt.TimestampEndJulian-pgdt.PostgresEpochJDate:
		return pgdt.TimestampInfinity, 1
	}
	return int64(date) * pgdt.UsecsPerDay, 0
}

// date2Timestamptz is date2timestamptz_opt_overflow (date.c:689): the start of the day in the session
// zone. overflow is -1 or 1 for a value that falls outside the range of timestamps.
func date2Timestamptz(c *Ctx, date int32) (result int64, overflow int) {
	switch {
	case date == pgdt.DateMinusInfinity:
		return pgdt.TimestampMinusInfinity, 0
	case date == pgdt.DateInfinity:
		return pgdt.TimestampInfinity, 0
	case date >= pgdt.TimestampEndJulian-pgdt.PostgresEpochJDate:
		return pgdt.TimestampInfinity, 1
	}
	var tm pgdt.Tm
	tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(int(date) + pgdt.PostgresEpochJDate)
	tz, _ := zoneOf(c).DetermineOffset(&tm)
	result = int64(date)*pgdt.UsecsPerDay + int64(tz)*pgdt.UsecsPerSec
	// It is possible to go beyond the range of timestamptz because of the time zone.
	if !pgdt.IsValidTimestamp(result) {
		if result < pgdt.MinTimestamp {
			return pgdt.TimestampMinusInfinity, -1
		}
		return pgdt.TimestampInfinity, 1
	}
	return result, 0
}

// timestamp2Timestamptz is timestamp2timestamptz_opt_overflow (timestamp.c:6478).
func timestamp2Timestamptz(c *Ctx, ts int64) (result int64, overflow int, ok bool) {
	if ts == pgdt.TimestampInfinity || ts == pgdt.TimestampMinusInfinity {
		return ts, 0, true
	}
	tm, _, valid := pgdt.Timestamp2Tm(ts, nil)
	if !valid {
		return 0, 0, false
	}
	tz, _ := zoneOf(c).DetermineOffset(&tm)
	result = ts + int64(tz)*pgdt.UsecsPerSec // dt2local(timestamp, -tz)
	if pgdt.IsValidTimestamp(result) {
		return result, 0, true
	}
	if result < pgdt.MinTimestamp {
		return pgdt.TimestampMinusInfinity, -1, true
	}
	return pgdt.TimestampInfinity, 1, true
}

// timestamptzToTimestamp is timestamptz2timestamp (timestamp.c:6547).
func timestamptzToTimestamp(c *Ctx, ts int64) (int64, error) {
	if ts == pgdt.TimestampInfinity || ts == pgdt.TimestampMinusInfinity {
		return ts, nil
	}
	tm, fsec, ok := pgdt.Timestamp2Tm(ts, zoneOf(c))
	if !ok {
		return 0, errTimestampRange()
	}
	r, ok := pgdt.Tm2Timestamp(&tm, fsec, nil)
	if !ok {
		return 0, errTimestampRange()
	}
	return r, nil
}

// dateTimestamp is date_timestamp (date.c:1348).
func dateTimestamp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	d, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	r, overflow := date2Timestamp(int32(d))
	if overflow != 0 {
		return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range for timestamp")
	}
	return r, nil
}

// dateTimestamptz is date_timestamptz (date.c:1392).
func dateTimestamptz(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	d, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	r, overflow := date2Timestamptz(c, int32(d))
	if overflow != 0 {
		return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range for timestamp")
	}
	return r, nil
}

// timestampDate is timestamp_date (date.c:1362), timestamptzDate timestamptz_date (date.c:1407).
func timestampDate(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { return toDate(args, nil) }

func timestamptzDate(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return toDate(args, zoneOf(c))
}

func toDate(args []pgtypes.Datum, zone *pgdt.Zone) (pgtypes.Datum, error) {
	ts, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	switch ts {
	case pgdt.TimestampMinusInfinity:
		return int64(pgdt.DateMinusInfinity), nil
	case pgdt.TimestampInfinity:
		return int64(pgdt.DateInfinity), nil
	}
	tm, _, ok := pgdt.Timestamp2Tm(ts, zone)
	if !ok {
		return nil, errTimestampRange()
	}
	return int64(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate), nil
}

// timestampTimestamptz is timestamp_timestamptz (timestamp.c:6460).
func timestampTimestamptz(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	ts, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	r, err := timestamp2TimestamptzOrError(c, ts)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// timestamp2TimestamptzOrError is timestamp2timestamptz (timestamp.c:6527): no overflow indicator is
// asked for, so a value out of range is the error.
func timestamp2TimestamptzOrError(c *Ctx, ts int64) (int64, error) {
	r, _, ok := timestamp2Timestamptz(c, ts)
	if !ok || (r == pgdt.TimestampInfinity || r == pgdt.TimestampMinusInfinity) && ts != r {
		return 0, errTimestampRange()
	}
	return r, nil
}

// timestamptzTimestamp is timestamptz_timestamp (timestamp.c:6539).
func timestamptzTimestamp(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	ts, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	return timestamptzToTimestamp(c, ts)
}

// A cross-type comparison gives the sign of the first argument against the second: the date.c and
// timestamp.c functions named date_cmp_timestamp_internal and the like.

// dateCmpTimestamp is date_cmp_timestamp_internal (date.c:808).
func dateCmpTimestamp(_ *Ctx, date, dt2 int64) (int, error) {
	dt1, overflow := date2Timestamp(int32(date))
	if overflow > 0 {
		// dt1 is larger than any finite timestamp, but less than infinity
		if dt2 == pgdt.TimestampInfinity {
			return -1, nil
		}
		return 1, nil
	}
	return cmp3(dt1, dt2), nil
}

// dateCmpTimestamptz is date_cmp_timestamptz_internal (date.c:888).
func dateCmpTimestamptz(c *Ctx, date, dt2 int64) (int, error) {
	dt1, overflow := date2Timestamptz(c, int32(date))
	return cmpOverflow(dt1, overflow, dt2), nil
}

// timestampCmpTimestamptz is timestamp_cmp_timestamptz_internal (timestamp.c:2388).
func timestampCmpTimestamptz(c *Ctx, ts, dt2 int64) (int, error) {
	dt1, overflow, ok := timestamp2Timestamptz(c, ts)
	if !ok {
		return 0, errTimestampRange()
	}
	return cmpOverflow(dt1, overflow, dt2), nil
}

// cmpOverflow compares dt1, the conversion of the first argument, with dt2; overflow is the sign of
// a conversion that fell outside the finite timestamps.
func cmpOverflow(dt1 int64, overflow int, dt2 int64) int {
	if overflow > 0 {
		// dt1 is larger than any finite timestamp, but less than infinity
		if dt2 == pgdt.TimestampInfinity {
			return -1
		}
		return 1
	}
	if overflow < 0 {
		// dt1 is less than any finite timestamp, but more than -infinity
		if dt2 == pgdt.TimestampMinusInfinity {
			return 1
		}
		return -1
	}
	return cmp3(dt1, dt2)
}

// registerCross registers the comparison functions of two types in the order eq, ne, lt, le, gt, ge
// and cmp. swapped is for the functions whose arguments are in the order of the C function's reversed:
// they negate the answer (date.c:972-1032, timestamp.c:2472-2535).
func registerCross(oids [7]int32, swapped bool, cmp func(c *Ctx, a, b int64) (int, error)) {
	for i, oid := range oids {
		i := i
		Register(oid, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			a, err := argInt(args, 0)
			if err != nil {
				return nil, err
			}
			b, err := argInt(args, 1)
			if err != nil {
				return nil, err
			}
			var r int
			if swapped {
				r, err = cmp(c, b, a)
				r = -r
			} else {
				r, err = cmp(c, a, b)
			}
			if err != nil {
				return nil, err
			}
			if i == 6 {
				return int64(r), nil
			}
			return boolDatum(intOps[i](int64(r), 0)), nil
		})
	}
}
