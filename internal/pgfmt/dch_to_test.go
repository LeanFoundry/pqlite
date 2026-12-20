package pgfmt

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The expected strings are the answers of PostgreSQL 18.7 in tests/golden/types/formatting/dt_tochar.out and
// dt_tochar_mod.out.

// tsAt is a timestamp of fields of a UTC time, with the astronomical year (1 BC is 0).
func tsAt(year, mon, day, hour, min, sec int, usec int64) int64 {
	return int64(pgdt.Date2J(year, mon, day)-pgdt.PostgresEpochJDate)*pgdt.UsecsPerDay + pgdt.Time2T(hour, min, sec, usec)
}

func toChar(t *testing.T, ts int64, zone *pgdt.Zone, format string) string {
	t.Helper()
	tt, fsec, ok := pgdt.Timestamp2Tm(ts, zone)
	if !ok {
		t.Fatal("timestamp out of range")
	}
	got, err := TimestampToChar(tt, fsec, format)
	if err != nil {
		t.Fatalf("%q: %v", format, err)
	}
	return got
}

func TestTimestampToChar(t *testing.T) {
	r1 := tsAt(2024, 8, 5, 3, 4, 5, 12345)       // fmt_ts id 1
	r2 := tsAt(1999, 12, 31, 23, 59, 59, 999999) // id 2
	r3 := tsAt(2000, 1, 1, 0, 0, 0, 0)           // id 3
	r4 := tsAt(-43, 3, 15, 12, 0, 0, 0)          // id 4: 0044-03-15 BC
	r5 := tsAt(2021, 1, 3, 12, 30, 0, 500000)    // id 5
	r6 := tsAt(12345, 2, 28, 13, 0, 0, 1)        // id 6
	r8 := tsAt(0, 12, 31, 23, 59, 59, 0)         // id 8: 0001-12-31 BC
	for _, c := range []struct {
		ts           int64
		format, want string
	}{
		{r1, "HH HH12 HH24 MI SS SSSS SSSSS", "03 03 03 04 05 11045 11045"},
		{r2, "HH HH12 HH24 MI SS SSSS SSSSS", "11 11 23 59 59 86399 86399"},
		{r3, "HH HH12 HH24 MI SS SSSS SSSSS", "12 12 00 00 00 0 0"},
		{r1, "MS US FF1 FF2 FF3 FF4 FF5 FF6", "012 012345 0 01 012 0123 01234 012345"},
		{r5, "MS US FF1 FF2 FF3 FF4 FF5 FF6", "500 500000 5 50 500 5000 50000 500000"},
		{r1, "AM PM A.M. P.M. am pm a.m. p.m.", "AM AM A.M. A.M. am am a.m. a.m."},
		{r2, "AM PM A.M. P.M. am pm a.m. p.m.", "PM PM P.M. P.M. pm pm p.m. p.m."},
		{r1, "Y,YYY YYYY YYY YY Y", "2,024 2024 024 24 4"},
		{r4, "Y,YYY YYYY YYY YY Y", "0,044 0044 044 44 4"},
		{r6, "Y,YYY YYYY YYY YY Y", "12,345 12345 345 45 5"},
		{r1, "IYYY IYY IY I IW IDDD ID", "2024 024 24 4 32 218 1"},
		{r3, "IYYY IYY IY I IW IDDD ID", "1999 999 99 9 52 363 6"},
		{r4, "IYYY IYY IY I IW IDDD ID", "0044 044 44 4 11 075 5"},
		{r5, "IYYY IYY IY I IW IDDD ID", "2020 020 20 0 53 371 7"},
		{r6, "IYYY IYY IY I IW IDDD ID", "12345 345 45 5 09 059 3"},
		{r8, "IYYY IYY IY I IW IDDD ID", "0001 001 01 1 52 364 7"},
		{r4, "BC AD B.C. A.D. bc ad b.c. a.d.", "BC BC B.C. B.C. bc bc b.c. b.c."},
		{r1, "BC AD B.C. A.D. bc ad b.c. a.d.", "AD AD A.D. A.D. ad ad a.d. a.d."},
		{r1, "MONTH|Month|month|MON|Mon|mon|MM|RM|rm|", "AUGUST   |August   |august   |AUG|Aug|aug|08|VIII|viii|"},
		{r2, "MONTH|Month|month|MON|Mon|mon|MM|RM|rm|", "DECEMBER |December |december |DEC|Dec|dec|12|XII |xii |"},
		{r3, "MONTH|Month|month|MON|Mon|mon|MM|RM|rm|", "JANUARY  |January  |january  |JAN|Jan|jan|01|I   |i   |"},
		{r6, "MONTH|Month|month|MON|Mon|mon|MM|RM|rm|", "FEBRUARY |February |february |FEB|Feb|feb|02|II  |ii  |"},
		{r1, "DAY|Day|day|DY|Dy|dy|DDD|DD|D|", "MONDAY   |Monday   |monday   |MON|Mon|mon|218|05|2|"},
		{r6, "DAY|Day|day|DY|Dy|dy|DDD|DD|D|", "WEDNESDAY|Wednesday|wednesday|WED|Wed|wed|059|28|4|"},
		{r1, "WW W CC J Q", "32 1 21 2460528 3"},
		{r2, "WW W CC J Q", "53 5 20 2451544 4"},
		{r4, "WW W CC J Q", "11 3 -01 1705428 1"},
		// FM, TH, th, SP, TM, FX
		{r1, "FMHH|FMHH12|FMHH24|FMMI|FMSS|FMMS|FMUS|FMSSSS|", "3|3|3|4|5|012|012345|11045|"},
		{tsAt(-43, 3, 5, 3, 4, 5, 0), "FMYYYY|FMYYY|FMYY|FMY|FMY,YYY|FMIYYY|FMIYY|FMIY|FMI|", "44|44|44|4|0,044|44|44|44|4|"},
		{tsAt(2024, 2, 5, 3, 4, 5, 0), "FMMM|FMDD|FMDDD|FMD|FMWW|FMW|FMCC|FMJ|FMQ|FMIW|FMIDDD|FMID|", "2|5|36|2|6|1|21|2460346|1|6|36|1|"},
		{tsAt(2024, 5, 5, 3, 4, 5, 0), "FMMonth|FMMONTH|FMmonth|FMDay|FMDAY|FMday|FMMon|FMDy|FMRM|FMrm|", "May|MAY|may|Sunday|SUNDAY|sunday|May|Sun|V|v|"},
		{tsAt(2024, 5, 5, 3, 4, 5, 0), "Month|MONTH|month|Day|DAY|day|RM|rm|", "May      |MAY      |may      |Sunday   |SUNDAY   |sunday   |V   |v   |"},
		{tsAt(2024, 8, 5, 3, 4, 5, 0), "FMFMDD", "FM05"},
		{tsAt(2024, 1, 11, 0, 0, 0, 0), "DDTH DDth", "11TH 11th"},
		{tsAt(2024, 1, 22, 0, 0, 0, 0), "FMDDTH FMDDth", "22ND 22nd"},
		{tsAt(2024, 4, 20, 0, 0, 0, 0), "DDDTH DDDth", "111TH 111th"},
		{tsAt(2024, 8, 5, 13, 2, 3, 11012), "HHTH HH12th HH24TH MIth SSTH MSth USTH SSSSth", "01ST 01st 13TH 02nd 03RD 011th 011012TH 46923rd"},
		{tsAt(2024, 8, 5, 13, 2, 3, 11012), "YYYYTH YYYth YYTH Yth Y,YYYTH CCth JTH Qth", "2024TH 024th 24TH 4th 2,024TH 21st 2460528TH 3rd"},
		{tsAt(2024, 8, 5, 13, 2, 3, 11012), "MMTH WWth WTH IWth IDTH IDDDth Dth IYYYTH IYYth IYTH Ith", "08TH 32nd 1ST 32nd 1ST 218th 2nd 2024TH 024th 24TH 4th"},
		{tsAt(2024, 8, 5, 13, 2, 3, 11012), "FF1TH FF2th FF3TH FF4th FF5TH FF6th", "0TH 01st 011TH 0110th 01101ST 011012th"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), "MonthTH DayTH MonTH AMTH TZTH RMth", "August    Monday    Aug PM  VIII"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), "DDSP|DDSPTH|FMDDSP|HH24SP|YYYYSPth|", "05|05TH|5|13|2024th|"},
		{tsAt(2024, 5, 5, 3, 4, 5, 0), "TMMonth|TMMONTH|TMmonth|TMMon|TMMON|TMmon|TMDay|TMDAY|TMday|TMDy|TMDY|TMdy|", "May|MAY|may|May|MAY|may|Sunday|SUNDAY|sunday|Sun|SUN|sun|"},
		{tsAt(2024, 9, 4, 3, 4, 5, 0), "TMMonth TMDay TMDD TMYYYY FMTMMonth TMFMDay", "September Wednesday 04 2024 T09onth FMWednesday"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), "FXYYYY  MM  DD", "2024  08  05"},
		// text in the template
		{tsAt(2024, 8, 5, 13, 2, 3, 0), `"Year:" YYYY "Month:" MM "HH24 DD Day"`, "Year: 2024 Month: 08 HH24 DD Day"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), `\"YYYY\" "a \"quoted\" word" \\ MM`, `"2024" a "quoted" word \\ 08`},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), `"unterminated YYYY`, "unterminated YYYY"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), `YYYY年MM月DD日 "時刻" HH24時`, "2024年08月05日 時刻 13時"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), "xyz efg kln 123 !@#$%^&*()_+ YYYY", "x4z efg kln 123 !@#$%^&*()_+ 2024"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), "YyYy mM Dd", "4444 mM 22"},
		{tsAt(2024, 8, 5, 13, 2, 3, 0), "DAy MOnth", "2A4 MOnth"},
		// a timestamp has no zone
		{r1, "TZ|tz|TZH|TZM|OF|", "||+00|00|+00|"},
	} {
		if got := toChar(t, c.ts, nil, c.format); got != c.want {
			t.Errorf("to_char(%d, %q) = %q, want %q", c.ts, c.format, got, c.want)
		}
	}
}

func TestTimestamptzToChar(t *testing.T) {
	ny, _ := pgdt.LookupZone("America/New_York")
	kolkata, _ := pgdt.LookupZone("Asia/Kolkata")
	stJohns, _ := pgdt.LookupZone("America/St_Johns")
	// 2024-08-05 03:04:05.012345-04, fmt_ts id 1
	r1 := tsAt(2024, 8, 5, 7, 4, 5, 12345)
	if got, want := toChar(t, r1, ny, "YYYY-MM-DD HH24:MI:SS.US Dy Mon AD AM"), "2024-08-05 03:04:05.012345 Mon Aug AD AM"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := toChar(t, r1, ny, "TZ|tz|TZH|TZM|OF|TZH:TZM|"), "EDT|edt|-04|00|-04|-04:00|"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := toChar(t, r1, kolkata, "HH24:MI TZ OF TZH:TZM"), "12:34 IST +05:30 +05:30"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := toChar(t, r1, stJohns, "HH24:MI TZ OF FMOF"), "04:34 NDT -02:30 -2:30"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// a zone abbreviation of more than 24 bytes is refused (formatting.c:2763)
	tt := pgdt.Tm{Year: 2024, Mon: 1, Mday: 1, Zone: "<-0123456789012345678901234567890>"}
	_, err := TimestampToChar(tt, 0, "TZ")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.DatetimeFieldOverflow || pe.Message != "time zone format value too long" {
		t.Errorf("long zone: %v", err)
	}
}

func TestIntervalToChar(t *testing.T) {
	iv := func(months, days int32, time int64) pgdt.Interval {
		return pgdt.Interval{Month: months, Day: days, Time: time}
	}
	const h, m, s = pgdt.UsecsPerHour, pgdt.UsecsPerMinute, pgdt.UsecsPerSec
	for _, c := range []struct {
		span         pgdt.Interval
		format, want string
	}{
		{iv(14, 3, 4*h+5*m+6*s+789012), "YYYY MM DD HH HH12 HH24 MI SS MS US SSSS", "0001 02 03 04 04 04 05 06 789 789012 14706"},
		{iv(14, 3, 4*h+5*m+6*s+789012), "Y,YYY YYY YY Y DDD FF1 FF3 FF6 AM PM", "0,001 001 01 1 423 7 789 789012 AM AM"},
		{iv(-14, -3, -(4*h + 5*m + 6*s + 789012)), "YYYY MM DD HH HH12 HH24 MI SS MS US SSSS DDD", "-0001 -02 -3 -04 -04 -04 -05 -06 -789 -789012 -14706 -423"},
		{iv(0, 0, 100000*h+59*m), "HH HH12 HH24:MI:SS", "04 04 100000:59:00"},
		{iv(0, 0, 0), "HH HH12 HH24:MI:SS", "12 12 00:00:00"},
		{iv(0, 0, 12*h), "HH HH12 HH24 AM", "12 12 12 PM"},
		{iv(0, 15, 0), "DD DDD HH24", "15 015 00"},
		{iv(0, 3, 4*h+5*m+6*s), "FMDD FMHH24 FMMI FMSS DDth HH24TH", "3 4 5 6 03rd 04TH"},
		{iv(0, 0, 30*h), `"hours:" HH24 "text"`, "hours: 30 text"},
		{iv(14, 0, 0), "Q", "1"},
		{iv(12, 0, 0), "Q|", "|"},
		{iv(0, 0, 13*h+45*m+10*s+500000), "HH12:MI:SS.MS AM", "01:45:10.500 PM"},
		{iv(0, 1, 0), "WW", "01"},
		{iv(0, 40, 0), "W", "6"},
		{iv(0, 1, 0), "IW", "48"},
		{iv(0, 1, 0), "J", "1721029"},
		{iv(0, 1, 0), "CC", "00"},
		{iv(0, 1, 0), "RM", ""},
		{iv(0, 1, 0), "IYYY", "-001"},
	} {
		got, err := IntervalToChar(c.span, c.format)
		if err != nil || got != c.want {
			t.Errorf("to_char(%v, %q) = %q, %v, want %q", c.span, c.format, got, err, c.want)
		}
	}
	for _, f := range []string{"Month", "Mon", "Day", "Dy", "D", "TZ", "OF", "BC"} {
		_, err := IntervalToChar(iv(0, 1, 0), f)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.InvalidDatetimeFormat || pe.Message != "invalid format specification for an interval value" ||
			pe.Hint != "Intervals are not tied to specific calendar dates." {
			t.Errorf("to_char(1 day, %q): %v", f, err)
		}
	}
}
