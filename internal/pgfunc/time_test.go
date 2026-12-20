package pgfunc_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values follow from the C code of date.c, which each group names, and from
// tests/golden/types/datetime/time.out.
func TestTimeFunctions(t *testing.T) {
	const (
		S   int64 = pgdt.UsecsPerSec
		H   int64 = pgdt.UsecsPerHour
		M   int64 = pgdt.UsecsPerMinute
		day int64 = pgdt.UsecsPerDay
	)
	tz := pgdt.TimeTzPack
	iv := func(time int64, d, m int32) []byte {
		return pgdt.IntervalSend(pgdt.Interval{Time: time, Day: d, Month: m})
	}
	noEnd, noBegin := pgdt.IntervalSend(pgdt.IntervalNoEnd), pgdt.IntervalSend(pgdt.IntervalNoBegin)
	b := func(v bool) pgtypes.Datum { return boolInt(v) }
	lastTs := int64(pgdt.EndTimestamp - 1)
	lastTsDate := int64(pgdt.Date2J(294276, 12, 31) - pgdt.PostgresEpochJDate)
	lastDate := int64(pgdt.Date2J(5874897, 12, 31) - pgdt.PostgresEpochJDate)
	// 2024-02-29 13:45:01.123456 UTC, seen in a zone 7 hours west it is 06:45:01.123456
	const xact = int64(762529501123456)
	west7 := &pgfunc.Ctx{Env: &pgtypes.Env{Clock: &pgdt.Clock{Xact: xact, Stmt: xact}, Zone: pgdt.FixedZone(7 * 3600)}}
	la, _ := pgdt.LookupZone("America/Los_Angeles")
	losAngeles := &pgfunc.Ctx{Env: &pgtypes.Env{Clock: &pgdt.Clock{Xact: xact, Stmt: xact}, Zone: la}}

	runCases(t, []fcase{
		// time_cmp and the comparisons of the packed timetz (date.c:1741-1850, :2508-2660)
		{pgoid.F_TIME_CMP, args(H, 2*H), int64(-1), ""},
		{pgoid.F_TIME_LARGER, args(H, 2*H), 2 * H, ""},
		{pgoid.F_TIME_SMALLER, args(H, 2*H), H, ""},
		{pgoid.F_TIME_LE, args(H, H), b(true), ""},
		{pgoid.F_TIME_NE, args(H, H), b(false), ""},
		// 09:00-01 and 10:00+00 are the same instant, the zone orders them; 10:00+00 is the smaller zone
		{pgoid.F_TIMETZ_CMP, args(tz(9*H, 3600), tz(10*H, 0)), int64(1), ""},
		{pgoid.F_TIMETZ_EQ, args(tz(9*H, 3600), tz(10*H, 0)), b(false), ""},
		{pgoid.F_TIMETZ_EQ, args(tz(9*H, 3600), tz(9*H, 3600)), b(true), ""},
		{pgoid.F_TIMETZ_LT, args(tz(9*H, 0), tz(9*H, -3600)), b(false), ""}, // 09:00+00 is 10:00+01 is earlier than 09:00+01
		{pgoid.F_TIMETZ_GT, args(tz(9*H, 0), tz(9*H, -3600)), b(true), ""},
		{pgoid.F_TIMETZ_LARGER, args(tz(9*H, 3600), tz(10*H, 0)), tz(9*H, 3600), ""},
		{pgoid.F_TIMETZ_SMALLER, args(tz(9*H, 3600), tz(10*H, 0)), tz(10*H, 0), ""},

		// time_scale and timetz_scale round half away from zero (date.c:1690, :2490)
		{pgoid.F_TIME_TIME_INT4, args(int64(1234567), int64(3)), int64(1235000), ""},
		{pgoid.F_TIME_TIME_INT4, args(int64(1500000), int64(0)), int64(2000000), ""},
		{pgoid.F_TIMETZ_TIMETZ_INT4, args(tz(1234567, 3600), int64(3)), tz(1235000, 3600), ""},

		// timestamp_time and timestamptz_time: NULL for an infinity (date.c:1970, :2000)
		{pgoid.F_TIME_TIMESTAMP, args(xact), int64(49501123456), ""},
		{pgoid.F_TIME_TIMESTAMP, args(tInf), nil, ""},
		{pgoid.F_TIME_TIMESTAMPTZ, args(tMinf), nil, ""},
		{pgoid.F_TIMETZ_TIMESTAMPTZ, args(tInf), nil, ""},

		// time_interval and interval_time (date.c:2054, :2077)
		{pgoid.F_INTERVAL_TIME, args(5 * H), iv(5*H, 0, 0), ""},
		{pgoid.F_TIME_INTERVAL, args(iv(-H, 0, 0)), 23 * H, ""},
		{pgoid.F_TIME_INTERVAL, args(iv(25*H, 7, 1)), H, ""},
		{pgoid.F_TIME_INTERVAL, args(noEnd), nil, "22008 cannot convert infinite interval to time"},
		{pgoid.F_TIME_INTERVAL, args(noBegin), nil, "22008 cannot convert infinite interval to time"},

		// timetz_time drops the zone; time_timetz is tested below, it reads the clock
		{pgoid.F_TIME_TIMETZ, args(tz(5*H, 3600)), 5 * H, ""},

		// time_mi_time and the arithmetic with an interval wrap around the day (date.c:2098-2160)
		{pgoid.F_TIME_MI_TIME, args(H, 3*H), iv(-2*H, 0, 0), ""},
		{pgoid.F_TIME_PL_INTERVAL, args(23*H, iv(2*H, 5, 1)), H, ""},
		{pgoid.F_TIME_PL_INTERVAL, args(H, iv(-2*H, 0, 0)), 23 * H, ""},
		{pgoid.F_TIME_PL_INTERVAL, args(H, iv(5*day+2*H, 0, 0)), 3 * H, ""},
		{pgoid.F_TIME_MI_INTERVAL, args(H, iv(2*H, 0, 0)), 23 * H, ""},
		{pgoid.F_INTERVAL_PL_TIME, args(iv(2*H, 0, 0), 23*H), H, ""},
		{pgoid.F_TIME_PL_INTERVAL, args(H, noEnd), nil, "22008 cannot add infinite interval to time"},
		{pgoid.F_TIME_MI_INTERVAL, args(H, noBegin), nil, "22008 cannot subtract infinite interval from time"},
		{pgoid.F_TIMETZ_PL_INTERVAL, args(tz(23*H, 3600), iv(2*H, 0, 0)), tz(H, 3600), ""},
		{pgoid.F_TIMETZ_MI_INTERVAL, args(tz(H, 3600), iv(2*H, 0, 0)), tz(23*H, 3600), ""},
		{pgoid.F_INTERVAL_PL_TIMETZ, args(iv(2*H, 0, 0), tz(23*H, -3600)), tz(H, -3600), ""},
		{pgoid.F_TIMETZ_PL_INTERVAL, args(tz(H, 0), noEnd), nil, "22008 cannot add infinite interval to time"},
		{pgoid.F_TIMETZ_MI_INTERVAL, args(tz(H, 0), noEnd), nil, "22008 cannot subtract infinite interval from time"},
		{pgoid.F_INTERVAL_PL_TIMETZ, args(noBegin, tz(H, 0)), nil, "22008 cannot add infinite interval to time"},

		// date + time (date.c:2031, :2951) and the SQL functions that swap the arguments or cast
		{pgoid.F_DATETIME_PL, args(int64(8825), H), int64(8825)*day + H, ""},
		{pgoid.F_TIMESTAMP_DATE_TIME, args(int64(8825), H), int64(8825)*day + H, ""},
		{pgoid.F_TIMEDATE_PL, args(H, int64(8825)), int64(8825)*day + H, ""},
		{pgoid.F_DATETIME_PL, args(dInf, H), tInf, ""},
		{pgoid.F_DATETIME_PL, args(dMinf, H), tMinf, ""},
		{pgoid.F_DATETIME_PL, args(lastDate, H), nil, "22008 date out of range for timestamp"},
		{pgoid.F_DATETIME_PL, args(lastTsDate, day), nil, "22008 timestamp out of range"},
		{pgoid.F_DATETIME_PL, args(lastTsDate, day-1), lastTs, ""},
		// the zone is added to the UTC result: 10:00-01 is 11:00 UTC
		{pgoid.F_DATETIMETZ_PL, args(int64(8825), tz(10*H, 3600)), int64(8825)*day + 11*H, ""},
		{pgoid.F_TIMESTAMPTZ_DATE_TIMETZ, args(int64(8825), tz(10*H, 3600)), int64(8825)*day + 11*H, ""},
		{pgoid.F_TIMETZDATE_PL, args(tz(10*H, 3600), int64(8825)), int64(8825)*day + 11*H, ""},
		{pgoid.F_DATETIMETZ_PL, args(dInf, tz(0, 0)), tInf, ""},
		{pgoid.F_DATETIMETZ_PL, args(dMinf, tz(0, 0)), tMinf, ""},
		{pgoid.F_DATETIMETZ_PL, args(lastDate, tz(0, 0)), nil, "22008 date out of range for timestamp"},
		{pgoid.F_DATETIMETZ_PL, args(lastTsDate, tz(day, 0)), nil, "22008 date out of range for timestamp"},
		{pgoid.F_DATETIMETZ_PL, args(lastTsDate, tz(day-1, 0)), lastTs, ""},

		// make_time (date.c:1642)
		{pgoid.F_MAKE_TIME, args(int64(13), int64(45), 1.5), int64(49501500000), ""},
		{pgoid.F_MAKE_TIME, args(int64(24), int64(0), 0.0), day, ""},
		{pgoid.F_MAKE_TIME, args(int64(24), int64(0), 0.5), nil, "22008 time field value out of range: 24:00:0.5"},
		{pgoid.F_MAKE_TIME, args(int64(1), int64(60), 0.0), nil, "22008 time field value out of range: 1:60:00"},

		// timetz_izone (date.c:3187): the zone is the interval, which is east of Greenwich
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(iv(-8*H, 0, 0), tz(10*H, 0)), tz(2*H, 8*3600), ""},
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(iv(5*H+30*M, 0, 0), tz(23*H, 0)), tz(4*H+30*M, -(5*3600 + 30*60)), ""},
		// a zone beyond 16 hours is stored; the difference of the zones wraps in an int32 as it does in C
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(iv(20*H, 0, 0), tz(12*H, 0)), tz(8*H, -72000), ""},
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(iv(-(2147483647*S), 0, 0), tz(12*H, -(15*3600+59*60))), tz(83709*S, 2147483647), ""},
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(iv(0, 1, 0), tz(0, 0)), nil, "22023 interval time zone \"1 day\" must not include months or days"},
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(iv(0, 0, 1), tz(0, 0)), nil, "22023 interval time zone \"1 mon\" must not include months or days"},
		{pgoid.F_TIMEZONE_INTERVAL_TIMETZ, args(noEnd, tz(0, 0)), nil, "22023 interval time zone \"infinity\" must be finite"},

		// extract and date_part of time (date.c:2205)
		{pgoid.F_EXTRACT_TEXT_TIME, args("hour", int64(49501500000)), "13", ""},
		{pgoid.F_EXTRACT_TEXT_TIME, args("MINUTE", int64(49501500000)), "45", ""},
		{pgoid.F_EXTRACT_TEXT_TIME, args("second", int64(49501500000)), "1.500000", ""},
		{pgoid.F_EXTRACT_TEXT_TIME, args("milliseconds", int64(49501500000)), "1500.000", ""},
		{pgoid.F_EXTRACT_TEXT_TIME, args("microseconds", int64(49501500000)), "1500000", ""},
		{pgoid.F_EXTRACT_TEXT_TIME, args("epoch", int64(49501500000)), "49501.500000", ""},
		{pgoid.F_DATE_PART_TEXT_TIME, args("hour", int64(49501500000)), 13.0, ""},
		{pgoid.F_DATE_PART_TEXT_TIME, args("second", int64(49501500000)), 1.5, ""},
		{pgoid.F_DATE_PART_TEXT_TIME, args("milliseconds", int64(49501500000)), 1500.0, ""},
		{pgoid.F_DATE_PART_TEXT_TIME, args("epoch", int64(49501500000)), 49501.5, ""},
		{pgoid.F_EXTRACT_TEXT_TIME, args("day", int64(0)), nil, "0A000 unit \"day\" not supported for type time without time zone"},
		{pgoid.F_EXTRACT_TEXT_TIME, args("timezone", int64(0)), nil, "0A000 unit \"timezone\" not supported for type time without time zone"},
		{pgoid.F_EXTRACT_TEXT_TIME, args("julian", int64(0)), nil, "0A000 unit \"julian\" not supported for type time without time zone"},
		{pgoid.F_EXTRACT_TEXT_TIME, args("nonsense", int64(0)), nil, "22023 unit \"nonsense\" not recognized for type time without time zone"},

		// extract and date_part of timetz (date.c:2992): the zone is west of Greenwich, the units are east
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("hour", tz(49501500000, 28800)), "13", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone", tz(0, 28800)), "-28800", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone_hour", tz(0, 28800)), "-8", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone_minute", tz(0, -(5*3600+30*60))), "30", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone_minute", tz(0, 28800)), "0", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("epoch", tz(10*H, 28800)), "64800.000000", ""},
		{pgoid.F_DATE_PART_TEXT_TIMETZ, args("epoch", tz(10*H, 28800)), 64800.0, ""},
		{pgoid.F_DATE_PART_TEXT_TIMETZ, args("timezone_hour", tz(0, -3600)), 1.0, ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("second", tz(1500000, 0)), "1.500000", ""},
		// -tz is an int in C and wraps for the most negative zone
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone", tz(0, math.MinInt32)), "-2147483648", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone_hour", tz(0, math.MinInt32)), "-596523", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("timezone_minute", tz(0, math.MinInt32)), "-14", ""},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("month", tz(0, 0)), nil, "0A000 unit \"month\" not supported for type time with time zone"},
		{pgoid.F_EXTRACT_TEXT_TIMETZ, args("nonsense", tz(0, 0)), nil, "22023 unit \"nonsense\" not recognized for type time with time zone"},
	})

	// The functions that read the clock or the session zone.
	for _, c := range []struct {
		ctx  *pgfunc.Ctx
		oid  int32
		args []pgtypes.Datum
		want pgtypes.Datum
	}{
		// timestamptz_time and timestamptz_timetz take the session zone (date.c:2000, :2919)
		{west7, pgoid.F_TIME_TIMESTAMPTZ, args(xact), int64(24301123456)},
		{west7, pgoid.F_TIMETZ_TIMESTAMPTZ, args(xact), tz(24301123456, 7*3600)},
		{west7, pgoid.F_TIME_TIMESTAMP, args(xact), int64(49501123456)},
		// time_timetz gives the offset of the session zone on the current date (date.c:2893)
		{west7, pgoid.F_TIMETZ_TIME, args(H), tz(H, 7*3600)},
		{losAngeles, pgoid.F_TIMETZ_TIME, args(H), tz(H, 8*3600)},
		// timetz_zone: the offset of a named zone is that of the transaction start (date.c:3125)
		{losAngeles, pgoid.F_TIMEZONE_TEXT_TIMETZ, args("America/Los_Angeles", tz(10*H, 0)), tz(2*H, 8*3600)},
		{losAngeles, pgoid.F_TIMEZONE_TEXT_TIMETZ, args("UTC", tz(10*H, 3600)), tz(11*H, 0)},
		// a dynamic abbreviation is resolved at the transaction start
		{losAngeles, pgoid.F_TIMEZONE_TEXT_TIMETZ, args("MSK", tz(12*H, 0)), tz(15*H, -3*3600)},
		{losAngeles, pgoid.F_TIMEZONE_TEXT_TIMETZ, args("UTC+20", tz(12*H, 0)), tz(16*H, 72000)},
		// timetz_at_local is timetz_zone of the session zone (date.c:3230)
		{losAngeles, pgoid.F_TIMEZONE_TIMETZ, args(tz(10*H, 0)), tz(2*H, 8*3600)},
	} {
		got, ok, err := c.ctx.Call(uint32(c.oid), 0, c.args)
		if !ok || err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("function %d(%v) = %#v, %v, %v; want %#v", c.oid, c.args, got, ok, err, c.want)
		}
	}
}
