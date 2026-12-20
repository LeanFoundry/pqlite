package pgfunc_test

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// to_timestamp and to_date, in a session of the zone America/New_York. The expected values are the results of
// PostgreSQL 18.7 in tests/golden/types/formatting/dt_parse.out and dt_parse_err.out, as microseconds since
// 2000-01-01 00:00:00 UTC (to_timestamp) and days since 2000-01-01 (to_date).
func TestToTimestampToDate(t *testing.T) {
	ts := func(y, mon, d, h, mi, s int, us int64) int64 { // a UTC instant
		return int64(pgdt.Date2J(y, mon, d)-pgdt.PostgresEpochJDate)*pgdt.UsecsPerDay + pgdt.Time2T(h, mi, s, us)
	}
	date := func(y, mon, d int) int64 { return int64(pgdt.Date2J(y, mon, d) - pgdt.PostgresEpochJDate) }
	ny, _ := pgdt.LookupZone("America/New_York")
	ctx := &pgfunc.Ctx{Env: &pgtypes.Env{Zone: ny}}

	for _, c := range []struct {
		oid        int32
		in, format string
		want       int64
		err        string
	}{
		// to_timestamp: the session zone, with its DST rules (EDT is -4, EST -5)
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03", "YYYY-MM-DD HH24:MI:SS", ts(2024, 8, 5, 17, 2, 3, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-01-05 13:02", "YYYY-MM-DD HH24:MI", ts(2024, 1, 5, 18, 2, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-03-10 02:30", "YYYY-MM-DD HH24:MI", ts(2024, 3, 10, 7, 30, 0, 0), ""}, // in the gap: the offset before it
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-11-03 01:30", "YYYY-MM-DD HH24:MI", ts(2024, 11, 3, 6, 30, 0, 0), ""}, // in the overlap: the offset after it
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05", "YYYY-MM-DD", ts(2024, 8, 5, 4, 0, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 01:02:03 PM", "YYYY-MM-DD HH:MI:SS PM", ts(2024, 8, 5, 17, 2, 3, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 12:02:03 am", "YYYY-MM-DD HH12:MI:SS am", ts(2024, 8, 5, 4, 2, 3, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 46923", "YYYY-MM-DD SSSS", ts(2024, 8, 5, 17, 2, 3, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03.5", "YYYY-MM-DD HH24:MI:SS.MS", ts(2024, 8, 5, 17, 2, 3, 500000), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03.05", "YYYY-MM-DD HH24:MI:SS.MS", ts(2024, 8, 5, 17, 2, 3, 50000), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03.123456", "YYYY-MM-DD HH24:MI:SS.US", ts(2024, 8, 5, 17, 2, 3, 123456), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03.1234", "YYYY-MM-DD HH24:MI:SS.FF4", ts(2024, 8, 5, 17, 2, 3, 123400), ""},
		// FF sets the precision of the result: .999 at one digit is the next second
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03.999", "YYYY-MM-DD HH24:MI:SS.FF1", ts(2024, 8, 5, 17, 2, 4, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02:03.123456", "YYYY-MM-DD HH24:MI:SS.FF3", ts(2024, 8, 5, 17, 2, 3, 123000), ""},
		// a time zone of the input replaces the session zone
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 +05", "YYYY-MM-DD HH24:MI TZH", ts(2024, 8, 5, 8, 2, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 -05:30", "YYYY-MM-DD HH24:MI TZH:TZM", ts(2024, 8, 5, 18, 32, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 +05:30", "YYYY-MM-DD HH24:MI OF", ts(2024, 8, 5, 7, 32, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 EST", "YYYY-MM-DD HH24:MI TZ", ts(2024, 8, 5, 18, 2, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-01-05 13:02 edt", "YYYY-MM-DD HH24:MI TZ", ts(2024, 1, 5, 17, 2, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 MSK", "YYYY-MM-DD HH24:MI TZ", ts(2024, 8, 5, 10, 2, 0, 0), ""}, // dynamic: Europe/Moscow is +3
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 +05 EST", "YYYY-MM-DD HH24:MI TZH TZ", ts(2024, 8, 5, 18, 2, 0, 0), ""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 EST +05", "YYYY-MM-DD HH24:MI TZ TZH", ts(2024, 8, 5, 8, 2, 0, 0), ""},
		// the edges
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 24:00:00", "YYYY-MM-DD HH24:MI:SS", 0, "22008 date/time field value out of range: \"2024-08-05 24:00:00\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 25:00:00", "YYYY-MM-DD HH24:MI:SS", 0, "22008 date/time field value out of range: \"2024-08-05 25:00:00\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 23:59:61", "YYYY-MM-DD HH24:MI:SS", 0, "22008 date/time field value out of range: \"2024-08-05 23:59:61\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 86401", "YYYY-MM-DD SSSS", 0, "22008 date/time field value out of range: \"2024-08-05 86401\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 15:00 PM", "YYYY-MM-DD HH:MI PM", 0, "22007 hour \"15\" is invalid for the 12-hour clock"},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 00:00 AM", "YYYY-MM-DD HH12:MI AM", 0, "22007 hour \"0\" is invalid for the 12-hour clock"},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 +16", "YYYY-MM-DD HH24:MI TZH", 0, "22009 time zone displacement out of range: \"2024-08-05 13:02 +16\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 13:02 +05:60", "YYYY-MM-DD HH24:MI TZH:TZM", 0, "22009 time zone displacement out of range: \"2024-08-05 13:02 +05:60\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "294277-01-01", "YYYY-MM-DD", 0, "22008 timestamp out of range"},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "4714-11-23 BC", "YYYY-MM-DD BC", 0, "22008 timestamp out of range"},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-13-05", "YYYY-MM-DD", 0, "22008 date/time field value out of range: \"2024-13-05\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-02-30", "YYYY-MM-DD", 0, "22008 date/time field value out of range: \"2024-02-30\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2023 366", "YYYY DDD", 0, "22008 date/time field value out of range: \"2023 366\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "218", "DDD", 0, "22007 cannot calculate day of year without year information"},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-xx-05", "YYYY-MM-DD", 0, "22007 invalid value \"xx\" for \"MM\""},
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, "2024-08-05 08", "YYYY-MM-DD DD", 0, "22007 conflicting values for \"DD\" field in formatting string"},

		// to_date
		{pgoid.F_TO_DATE, "2024-08-05", "YYYY-MM-DD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "20240805", "YYYYMMDD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "August 5, 2024", "Month DD, YYYY", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "24-08-05", "YY-MM-DD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "70-08-05", "YY-MM-DD", date(1970, 8, 5), ""},
		{pgoid.F_TO_DATE, "2,024-08-05", "Y,YYY-MM-DD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "21 24", "CC YY", date(2024, 1, 1), ""},
		{pgoid.F_TO_DATE, "21", "CC", date(2001, 1, 1), ""},
		{pgoid.F_TO_DATE, "20 99", "CC YY", date(1999, 1, 1), ""},
		{pgoid.F_TO_DATE, "-1", "CC", date(-99, 1, 1), ""},
		{pgoid.F_TO_DATE, "0044-03-15 BC", "YYYY-MM-DD BC", date(-43, 3, 15), ""},
		{pgoid.F_TO_DATE, "4713-11-23 BC", "YYYY-MM-DD BC", date(-4712, 11, 23), ""},
		{pgoid.F_TO_DATE, "2024-00-05", "YYYY-MM-DD", date(2024, 1, 5), ""}, // a zero field is not set
		{pgoid.F_TO_DATE, "2024 218", "YYYY DDD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024 0", "YYYY DDD", date(2024, 1, 1), ""},
		{pgoid.F_TO_DATE, "2024 32", "YYYY WW", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024 08 2", "YYYY MM W", date(2024, 8, 8), ""},
		{pgoid.F_TO_DATE, "2460528", "J", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024 VIII 05", "YYYY RM DD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024-32-1", "IYYY-IW-ID", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024-32", "IYYY-IW", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024 54", "IYYY IW", date(2025, 1, 6), ""},
		{pgoid.F_TO_DATE, "2020-53-5", "IYYY-IW-ID", date(2021, 1, 1), ""},
		{pgoid.F_TO_DATE, "2024-218", "IYYY-IDDD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024", "YYYY-MM-DD", date(2024, 1, 1), ""},
		{pgoid.F_TO_DATE, "", "YYYY-MM-DD", date(0, 1, 1), ""}, // nothing is set: 0001-01-01 BC
		{pgoid.F_TO_DATE, "2024-08-05 extra", "YYYY-MM-DD", date(2024, 8, 5), ""},
		{pgoid.F_TO_DATE, "2024-08", "YYYY-MM-DD", date(2024, 8, 1), ""},
		{pgoid.F_TO_DATE, "2024-08-05", "", date(0, 1, 1), ""},
		{pgoid.F_TO_DATE, "5874897-12-31", "YYYY-MM-DD", date(5874897, 12, 31), ""},
		{pgoid.F_TO_DATE, "5874898-01-01", "YYYY-MM-DD", 0, "22008 date out of range: \"5874898-01-01\""},
		{pgoid.F_TO_DATE, "100000,000-01-01", "Y,YYY-MM-DD", 0, "22008 date out of range: \"100000,000-01-01\""},
		{pgoid.F_TO_DATE, "2023-02-29", "YYYY-MM-DD", 0, "22008 date/time field value out of range: \"2023-02-29\""},
		{pgoid.F_TO_DATE, "2024 Foo 05", "YYYY Mon DD", 0, "22007 invalid value \"Foo\" for \"Mon\""},
		{pgoid.F_TO_DATE, "2005527", "YYYYIWID", 0, "22007 invalid combination of date conventions"},
	} {
		got, ok, err := ctx.Call(uint32(c.oid), 0, []pgtypes.Datum{c.in, c.format})
		if !ok {
			t.Fatalf("function %d is not registered", c.oid)
		}
		if c.err != "" {
			if pe, isPg := err.(*pgerr.Error); !isPg || pe.Code+" "+pe.Message != c.err {
				t.Errorf("function %d(%q, %q) = %v, %v; want error %q", c.oid, c.in, c.format, got, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, pgtypes.Datum(c.want)) {
			t.Errorf("function %d(%q, %q) = %#v, %v; want %#v", c.oid, c.in, c.format, got, err, c.want)
		}
	}
}
