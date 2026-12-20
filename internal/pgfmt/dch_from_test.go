package pgfmt

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The inputs are those of tests/golden/types/formatting/dt_parse.sql and dt_parse_err.sql. The fields are what
// formatting.c of PostgreSQL 18.7 stores for them, worked out by hand from the C code; the results of the SQL
// functions are checked by the golden files.

const (
	greg = FROM_CHAR_DATE_GREGORIAN
	iso  = FROM_CHAR_DATE_ISOWEEK
)

func TestDCHFromChar(t *testing.T) {
	ny, _ := pgdt.LookupZone("America/New_York")
	for _, c := range []struct {
		format, in string
		want       TmFromChar
		zone       string // the name of the zone of a dynamic abbreviation
	}{
		{"YYYY-MM-DD HH24:MI:SS", "2024-08-05 13:02:03", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, SS: 3}, ""},
		{"YYYYMMDDHH24MISS", "20240805130203", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, SS: 3}, ""},
		{"DD Mon YYYY", "05 Aug 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"DD MONTH YYYY", "05 AUGUST 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"DD MON YYYY", "5 aUg 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"Day DD MM YYYY", "Monday 05 08 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, D: 2}, ""},
		{"DY DD MM YYYY", "MON 05 08 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, D: 2}, ""},
		{"D DD MM YYYY", "2 05 08 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, D: 2}, ""},
		{"DD TMMonth YYYY", "05 August 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY-MM-DD HH:MI:SS PM", "2024-08-05 01:02:03 PM", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 1, MI: 2, SS: 3, PM: 1, Clock: CLOCK_12_HOUR}, ""},
		{"YYYY-MM-DD HH12:MI:SS am", "2024-08-05 12:02:03 am", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 12, MI: 2, SS: 3, Clock: CLOCK_12_HOUR}, ""},
		{"YYYY-MM-DD HH12:MI:SS A.M.", "2024-08-05 12:02:03 P.M.", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 12, MI: 2, SS: 3, PM: 1, Clock: CLOCK_12_HOUR}, ""},
		{"PM", "PM", TmFromChar{PM: 1, Clock: CLOCK_12_HOUR}, ""},
		{"BC", "BC", TmFromChar{BC: 1}, ""},
		{"YYYY-MM-DD BC", "0044-03-15 BC", TmFromChar{Mode: greg, Year: 44, YYSZ: 4, MM: 3, DD: 15, BC: 1}, ""},
		{"YYYY-MM-DD B.C.", "0044-03-15 b.c.", TmFromChar{Mode: greg, Year: 44, YYSZ: 4, MM: 3, DD: 15, BC: 1}, ""},
		{"YYYY-MM-DD ad", "44-03-15 bc", TmFromChar{Mode: greg, Year: 44, YYSZ: 4, MM: 3, DD: 15, BC: 1}, ""},
		// the fraction: 5 is half a second, 05 is 50 ms, and FF sets the precision
		{"SS.MS", "03.5", TmFromChar{SS: 3, MS: 500}, ""},
		{"SS.MS", "03.05", TmFromChar{SS: 3, MS: 50}, ""},
		{"SS.US", "03.123456", TmFromChar{SS: 3, US: 123456}, ""},
		{"SS.US", "03.12", TmFromChar{SS: 3, US: 120000}, ""},
		{"SS.FF1", "03.1", TmFromChar{SS: 3, US: 100000, FF: 1}, ""},
		{"SS.FF3", "03.123456", TmFromChar{SS: 3, US: 123456, FF: 3}, ""},
		{"SS.FF6", "03.1", TmFromChar{SS: 3, US: 100000, FF: 6}, ""},
		{"YYYY-MM-DD SSSS", "2024-08-05 46923", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, SSSS: 46923}, ""},
		// years
		{"YY-MM-DD", "24-08-05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 2, MM: 8, DD: 5}, ""},
		{"YY-MM-DD", "69-08-05", TmFromChar{Mode: greg, Year: 2069, YYSZ: 2, MM: 8, DD: 5}, ""},
		{"YY-MM-DD", "70-08-05", TmFromChar{Mode: greg, Year: 1970, YYSZ: 2, MM: 8, DD: 5}, ""},
		{"YYY-MM-DD", "519-08-05", TmFromChar{Mode: greg, Year: 2519, YYSZ: 3, MM: 8, DD: 5}, ""},
		{"YYY-MM-DD", "520-08-05", TmFromChar{Mode: greg, Year: 1520, YYSZ: 3, MM: 8, DD: 5}, ""},
		{"Y-MM-DD", "4-08-05", TmFromChar{Mode: greg, Year: 2004, YYSZ: 1, MM: 8, DD: 5}, ""},
		{"YYYY-MM-DD", "5-08-05", TmFromChar{Mode: greg, Year: 5, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY-MM-DD", "12345-08-05", TmFromChar{Mode: greg, Year: 12345, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY-MM-DD", "-44-03-15", TmFromChar{Mode: greg, Year: -44, YYSZ: 4, MM: 3, DD: 15}, ""},
		{"Y,YYY-MM-DD", "2,024-08-05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"Y,YYY-MM-DD", "12,345-08-05", TmFromChar{Mode: greg, Year: 12345, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"Y,YYY-MM-DD", "1,00-01-01", TmFromChar{Mode: greg, Year: 1000, YYSZ: 4, MM: 1, DD: 1}, ""},
		{"Y,YYY-MM-DD", "100000,000-01-01", TmFromChar{Mode: greg, Year: 100000000, YYSZ: 4, MM: 1, DD: 1}, ""},
		{"Y,YYYth FMRM DD", "1,582nd VIII 21", TmFromChar{Mode: greg, Year: 1582, YYSZ: 4, MM: 8, DD: 21}, ""},
		{"CC YYYY", "21 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, CC: 21}, ""},
		// day of year, week, Julian day, Roman month
		{"YYYY DDD", "2024 218", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, DDD: 218}, ""},
		{"YYYY MM W", "2024 08 2", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, W: 2}, ""},
		{"YYYY Q", "2024 3", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4}, ""}, // Q is read and dropped
		{"J HH24", "2460528 13", TmFromChar{J: 2460528, HH: 13}, ""},
		{"YYYY RM DD", "2024 xii 05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 12, DD: 5}, ""},
		{"YYYY RM DD", "2024 iv 05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 4, DD: 5}, ""},
		{"IYYY-IW-ID", "2024-32-1", TmFromChar{Mode: iso, Year: 2024, YYSZ: 4, WW: 32, D: 2}, ""},
		{"IYYY-IW-ID", "2024-32-7", TmFromChar{Mode: iso, Year: 2024, YYSZ: 4, WW: 32, D: 1}, ""}, // Sunday is 1
		{"IYYY-IDDD", "2024-218", TmFromChar{Mode: iso, Year: 2024, YYSZ: 4, DDD: 218}, ""},
		{"IY-IW-ID", "24-32-7", TmFromChar{Mode: iso, Year: 2024, YYSZ: 2, WW: 32, D: 1}, ""},
		// time zones: a sign that the white space or a separator before TZH swallowed
		{"YYYY-MM-DD HH24:MI TZH", "2024-08-05 13:02 +05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, TZSign: 1, TZH: 5}, ""},
		{"YYYY-MM-DD HH24:MI TZH", "2024-08-05 13:02 05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, TZSign: 1, TZH: 5}, ""},
		{"YYYY-MM-DD HH24:MI TZH", "2024-08-05 13:02 -3", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, TZSign: -1, TZH: 3}, ""},
		{"YYYY-MM-DD HH24:MI TZH:TZM", "2024-08-05 13:02 -05:30", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, TZSign: -1, TZH: 5, TZM: 30}, ""},
		{"YYYY-MM-DD HH24:MITZH", "2024-08-05 13:02-03", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, TZSign: -1, TZH: 3}, ""},
		{"YYYY-MM-DD HH24:MI TZHTZM", "2024-08-05 13:02 +0530", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5, HH: 13, MI: 2, TZSign: 1, TZH: 5, TZM: 30}, ""},
		{"HH24:MI OF", "13:02 -05:30", TmFromChar{HH: 13, MI: 2, TZSign: -1, TZH: 5, TZM: 30}, ""},
		{"HH24:MI TZ", "13:02 +05:30", TmFromChar{HH: 13, MI: 2, TZSign: 1, TZH: 5, TZM: 30}, ""}, // no abbreviation: read like OF
		{"HH24:MI TZ", "13:02 EST", TmFromChar{HH: 13, MI: 2, HasTZ: true, GMTOffset: -18000}, ""},
		{"HH24:MI tz", "13:02 PST", TmFromChar{HH: 13, MI: 2, HasTZ: true, GMTOffset: -28800}, ""},
		{"HH24:MI TZ", "13:02 Z", TmFromChar{HH: 13, MI: 2, HasTZ: true}, ""},
		{"HH24:MI TZ", "13:02 MSK", TmFromChar{HH: 13, MI: 2, HasTZ: true, Abbrev: "MSK"}, "Europe/Moscow"},
		{"HH24:MI TZ\"x\"", "13:02 ESTx", TmFromChar{HH: 13, MI: 2, HasTZ: true, GMTOffset: -18000}, ""},
		{"HH24:MI TZH TZ", "13:02 +05 EST", TmFromChar{HH: 13, MI: 2, HasTZ: true, GMTOffset: -18000, TZH: 5}, ""}, // TZ drops the sign of TZH
		{"HH24:MI TZ TZH", "13:02 EST +05", TmFromChar{HH: 13, MI: 2, HasTZ: true, GMTOffset: -18000, TZSign: 1, TZH: 5}, ""},
		{"HH24:MI TZM", "13:02 30", TmFromChar{HH: 13, MI: 2, TZSign: 1, TZM: 30}, ""},
		// separators, white space, FX, FM, quoted text
		{"YYYY-MM-DD", "2024/08/05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY MM DD", "2024-08-05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY MM DD", "  2024   08   05  ", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY Mon DD", "2024   Aug   05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYYMonDD", "2024Aug05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"FXYYYY-MM-DD", "2024-08-05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"FXYYYY-FMMM-FMDD", "2024-8-5", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"DDth Mon YYYY", "5th Aug 2024", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY \"MM\" DD", "2024 \"08\" 05", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, DD: 8}, ""}, // the text eats the quote and the 0 stays
		{"YYYY\"T\"MM", "2024T08", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8}, ""},
		{"YYYY年MM月DD日", "2024年08月05日", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY-MM-DD", "2024-08-05 extra", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8, DD: 5}, ""},
		{"YYYY-MM-DD", "2024-08", TmFromChar{Mode: greg, Year: 2024, YYSZ: 4, MM: 8}, ""},
		{"YYYY-MM-DD", "", TmFromChar{}, ""},
		{"", "2024", TmFromChar{}, ""},
	} {
		got := TmFromChar{}
		err := DCH_from_char(dchNodes(t, c.format), c.in, &got, ny, "", false)
		zone := ""
		if got.TZP != nil {
			zone, got.TZP = got.TZP.Name(), nil
		}
		if err != nil || got != c.want || zone != c.zone {
			t.Errorf("%q on %q: %+v zone %q, %v; want %+v zone %q", c.format, c.in, got, zone, err, c.want, c.zone)
		}
	}
}

// A session zone that knows an abbreviation answers for it before the table does.
func TestDCHFromCharSessionZone(t *testing.T) {
	ny, _ := pgdt.LookupZone("America/New_York")
	for _, c := range []struct {
		session *pgdt.Zone
		abbrevs string
		in      string
		offset  int
	}{
		{pgdt.UTC, "", "EST", -18000},
		{ny, "", "EDT", -14400},
		{pgdt.UTC, "Australia", "EST", 36000},
	} {
		var got TmFromChar
		if err := DCH_from_char(dchNodes(t, "TZ"), c.in, &got, c.session, c.abbrevs, false); err != nil || got.GMTOffset != c.offset || !got.HasTZ {
			t.Errorf("TZ on %q: %+v, %v; want offset %d", c.in, got, err, c.offset)
		}
	}
}

func TestDCHFromCharErrors(t *testing.T) {
	const fm = `If your source string is not fixed-width, try using the "FM" modifier.`
	const conflict = "This value contradicts a previous setting for the same field type."
	const mixed = "Do not mix Gregorian and ISO week date conventions in a formatting template."
	const nomatch = "The given value did not match any of the allowed values for this field."
	for _, c := range []struct {
		format, in  string
		code        string
		msg, detail string
		hint        string
	}{
		{"YYMonDD", "97/Feb/16", pgerr.InvalidDatetimeFormat, `invalid value "/Feb/16" for "Mon"`, nomatch, ""},
		{"YYYY-MM-DD", "2024-xx-05", pgerr.InvalidDatetimeFormat, `invalid value "xx" for "MM"`, "Value must be an integer.", ""},
		{"YYYYMMDD", "199711xy", pgerr.InvalidDatetimeFormat, `invalid value "xy" for "DD"`, "Value must be an integer.", ""},
		{"YYYYMMDD", "19971", pgerr.InvalidDatetimeFormat, `source string too short for "MM" formatting field`, "Field requires 2 characters, but only 1 remain.", fm},
		{"YYYYMMDD", "19971)24", pgerr.InvalidDatetimeFormat, `invalid value "1)" for "MM"`, "Field requires 2 characters, but only 1 could be parsed.", fm},
		{"YYYY-MM-Mon-DD", "1997-11-Jan-16", pgerr.InvalidDatetimeFormat, `conflicting values for "Mon" field in formatting string`, conflict, ""},
		{"YYYY-MM-DD DD", "2024-08-05 08", pgerr.InvalidDatetimeFormat, `conflicting values for "DD" field in formatting string`, conflict, ""},
		{"HH24 HH12 PM", "13 01 PM", pgerr.InvalidDatetimeFormat, `conflicting values for "HH12" field in formatting string`, conflict, ""},
		{"FMYYYY", "10000000000", pgerr.DatetimeValueOutOfRange, `value for "YYYY" in source string is out of range`, "Value must be in the range -2147483648 to 2147483647.", ""},
		{"YYYY Day DD", "2024 Fooday 05", pgerr.InvalidDatetimeFormat, `invalid value "Fooday" for "Day"`, nomatch, ""},
		{"YYYY-MM-DD AM", "2024-08-05 XM", pgerr.InvalidDatetimeFormat, `invalid value "XM" for "AM"`, nomatch, ""},
		{"YYYY-MM-DD a.m.", "2024-08-05 x.m.", pgerr.InvalidDatetimeFormat, `invalid value "x.m." for "a.m."`, nomatch, ""},
		{"YYYYIWID", "2005527", pgerr.InvalidDatetimeFormat, "invalid combination of date conventions", "", mixed},
		{"IYYY-IW-ID MM", "2024-32-1 08", pgerr.InvalidDatetimeFormat, "invalid combination of date conventions", "", mixed},
		{"YYYY DDD ID", "2024 218 1", pgerr.InvalidDatetimeFormat, "invalid combination of date conventions", "", mixed},
		{"YYYY-MM-DD HH24:MI TZ", "2024-08-05 13:02 JUNK", pgerr.InvalidDatetimeFormat, `invalid value "JUNK" for "TZ"`, "Time zone abbreviation is not recognized.", ""},
		{"YYYY-MM-DD HH24:MI TZ", "2024-08-05 13:02 ...", pgerr.InvalidDatetimeFormat, `invalid value ".." for "TZ"`, "Value must be an integer.", ""},
		{"YYYY-MM-DD HH24:MI OF", "2024-08-05 13:02 +xy", pgerr.InvalidDatetimeFormat, `invalid value "xy" for "OF"`, "Value must be an integer.", ""},
		{"YYYY\"T\"MM", "2024xx08", pgerr.InvalidDatetimeFormat, `invalid value "x0" for "MM"`, "Value must be an integer.", ""},
		{"YYYY-MM-DD", "   ", pgerr.InvalidDatetimeFormat, `invalid value "" for "YYYY"`, "Value must be an integer.", ""},
		{"Y,YYY", "xyz", pgerr.InvalidDatetimeFormat, `invalid value "xyz" for "Y,YYY"`, "", ""},
		{"Y,YYY", "2,", pgerr.InvalidDatetimeFormat, `invalid value "2," for "Y,YYY"`, "", ""},
		{"Y,YYY", "2024", pgerr.InvalidDatetimeFormat, `invalid value "2024" for "Y,YYY"`, "", ""},
		{"Y,YYY", "99999999,000", pgerr.DatetimeFieldOverflow, `value for "Y,YYY" in source string is out of range`, "", ""},
		{"Y,YYY", "2147483,648", pgerr.DatetimeFieldOverflow, `value for "Y,YYY" in source string is out of range`, "", ""},
	} {
		var got TmFromChar
		err := DCH_from_char(dchNodes(t, c.format), c.in, &got, pgdt.UTC, "", false)
		wantErr(t, c.format+" on "+c.in, err, c.code, c.msg, c.detail, c.hint)
	}
}

func TestSscanfYYYY(t *testing.T) {
	for _, c := range []struct {
		s                              string
		matched, millennia, years, nch int
	}{
		{"2,024", 2, 2, 24, 5},
		{"12,345-08", 2, 12, 345, 6},
		{"  7,  5x", 2, 7, 5, 7},  // %d skips white space, also before the second number
		{"-1,234", 2, -1, 234, 6}, // a sign on the first
		{"1,-12", 2, 1, -12, 5},   // the sign is one of the 3 characters of the second
		{"1,1234", 2, 1, 123, 5},  // at most 3 characters
		{"1,+123", 2, 1, 12, 5},   // the sign takes one of them
		{"99999999999,5", 2, int(int32(99999999999 & 0xffffffff)), 5, 13}, // glibc keeps the low 32 bits
		{"1,x", 1, 1, 0, 0},
		{"1;234", 1, 1, 0, 0},
		{"1 ,234", 1, 1, 0, 0}, // no white space before the comma
		{"x", 0, 0, 0, 0},
		{"-", 0, 0, 0, 0},
		{"", 0, 0, 0, 0},
	} {
		matched, millennia, years, nch := sscanf_Y_YYY(c.s)
		if matched != c.matched || millennia != c.millennia || years != c.years || (matched == 2 && nch != c.nch) {
			t.Errorf("%q: %d %d %d %d, want %d %d %d %d", c.s, matched, millennia, years, nch, c.matched, c.millennia, c.years, c.nch)
		}
	}
}
