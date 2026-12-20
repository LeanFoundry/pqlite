package pgdt

import (
	"slices"
	"strings"
	"testing"
)

// TestTokenTable is CheckDateTokenTable (datetime.c:4901): the keyword table is strictly ordered, in
// lower case, and its tokens fit TokMaxLen.
func TestTokenTable(t *testing.T) {
	for i, e := range datetktbl {
		if len(e.token) > TokMaxLen || e.token != strings.ToLower(e.token) {
			t.Errorf("token %q is too long or not in lower case", e.token)
		}
		if i > 0 && strncmp(datetktbl[i-1].token, e.token, TokMaxLen) >= 0 {
			t.Errorf("token %q is not ordered after %q", e.token, datetktbl[i-1].token)
		}
	}
	if len(datetktbl) != 72 {
		t.Errorf("%d tokens, datetime.c has 72", len(datetktbl))
	}
}

func TestDecodeSpecial(t *testing.T) {
	for _, c := range []struct {
		token    string
		typ, val int
	}{
		{"infinity", Reserv, DtkLate},
		{"+infinity", Reserv, DtkLate},
		{"-infinity", Reserv, DtkEarly},
		{"epoch", Reserv, DtkEpoch},
		{"now", Reserv, DtkNow},
		{"today", Reserv, DtkToday},
		{"tomorrow", Reserv, DtkTomorrow},
		{"yesterday", Reserv, DtkYesterday},
		{"allballs", Reserv, DtkZulu},
		{"t", ISOTime, DtkTime},
		{"am", AMPM, AM},
		{"pm", AMPM, PM},
		{"ad", ADBC, AD},
		{"bc", ADBC, BC},
		{"at", IgnoreDTF, 0},
		{"on", IgnoreDTF, 0},
		{"dst", DTZMod, 3600},
		{"j", Units, DtkJulian},
		{"sept", Month, 9},
		{"september", Month, 9},
		{"thurs", DOW, 4},
		{"sun", DOW, 0},
		{"isoyear", Units, DtkISOYear},
		{"zulu", UnknownField, 0}, // a time zone abbreviation, not in the keyword table
		{"z", UnknownField, 0},
		{"ago", UnknownField, 0}, // in the table of intervals
		{"", UnknownField, 0},
		{"januar", UnknownField, 0},
		{"januaryx", UnknownField, 0},
		{"septemberx", UnknownField, 0}, // 10 characters: the table matches truncated tokens
	} {
		if typ, val := DecodeSpecial(c.token); typ != c.typ || val != c.val {
			t.Errorf("DecodeSpecial(%q) = %d, %d, want %d, %d", c.token, typ, val, c.typ, c.val)
		}
	}
	// strncmp stops at TokMaxLen: a long key is equal to a long token that has its first 10 characters
	if strncmp("microsecondsx", "microsecon", TokMaxLen) != 0 || strncmp("abc", "abd", TokMaxLen) >= 0 || strncmp("ab", "abc", TokMaxLen) >= 0 {
		t.Error("strncmp")
	}
}

func TestStrtol(t *testing.T) {
	for _, c := range []struct {
		in     string
		val    int64
		n      int
		erange bool
	}{
		{"123", 123, 3, false},
		{"123abc", 123, 3, false},
		{"  -45.6", -45, 5, false},
		{"+7", 7, 2, false},
		{"abc", 0, 0, false},
		{"-", 0, 0, false},
		{"", 0, 0, false},
		{"9223372036854775807", 1<<63 - 1, 19, false},
		{"9223372036854775808", 1<<63 - 1, 19, true},
		{"-9223372036854775808", -1 << 63, 20, false},
		{"-9223372036854775809", -1 << 63, 20, true},
		{"99999999999999999999999", 1<<63 - 1, 23, true},
	} {
		if val, n, erange := strtol(c.in); val != c.val || n != c.n || erange != c.erange {
			t.Errorf("strtol(%q) = %d, %d, %v, want %d, %d, %v", c.in, val, n, erange, c.val, c.n, c.erange)
		}
	}
	for _, c := range []struct {
		in     string
		val, n int
		erange bool
	}{
		{"2147483647x", 2147483647, 10, false},
		{"2147483648", -2147483648, 10, true},
		{"-2147483648", -2147483648, 11, false},
		{"-2147483649", 2147483647, 11, true},
	} {
		if val, n, erange := strtoint(c.in); val != c.val || n != c.n || erange != c.erange {
			t.Errorf("strtoint(%q) = %d, %d, %v, want %d, %d, %v", c.in, val, n, erange, c.val, c.n, c.erange)
		}
	}
	if atoiC("100000000000") != int(int32(100000000000&0xffffffff)) || atoiC("12") != 12 {
		t.Errorf("atoi: %d", atoiC("100000000000"))
	}
}

func TestParseFraction(t *testing.T) {
	for _, c := range []struct {
		in    string
		frac  float64
		fsec  int64
		dterr int
	}{
		{".", 0, 0, 0},
		{".5", 0.5, 500000, 0},
		{".123456", 0.123456, 123456, 0},
		{".1234565", 0.1234565, 123456, 0}, // rint rounds the double, which is below the half
		{".9999994", 0.9999994, 999999, 0},
		{".9999995", 0.9999995, 1000000, 0},
		{".0000004", 0.0000004, 0, 0},
		{".0000006", 0.0000006, 1, 0},
		{".5x", 0, 0, DtErrBadFormat},
		{".5e3", 0, 0, DtErrBadFormat},
		{".5.5", 0, 0, DtErrBadFormat},
		{".-5", 0, 0, DtErrBadFormat},
	} {
		frac, dterr := ParseFraction(c.in)
		if frac != c.frac || dterr != c.dterr {
			t.Errorf("ParseFraction(%q) = %v, %d, want %v, %d", c.in, frac, dterr, c.frac, c.dterr)
		}
		fsec, dterr := ParseFractionalSecond(c.in)
		if fsec != c.fsec || dterr != c.dterr {
			t.Errorf("ParseFractionalSecond(%q) = %v, %d, want %v, %d", c.in, fsec, dterr, c.fsec, c.dterr)
		}
	}
}

func TestParseDateTime(t *testing.T) {
	type f struct {
		s  string
		ft int
	}
	const N, D, T, S, Z, P = DtkNumber, DtkDate, DtkTime, DtkString, DtkTZ, DtkSpecial
	for _, c := range []struct {
		in     string
		fields []f
	}{
		{"2000-01-02 03:04:05", []f{{"2000-01-02", D}, {"03:04:05", T}}},
		{"  2000-1-2   03:04:05.678  ", []f{{"2000-1-2", D}, {"03:04:05.678", T}}},
		{"2000-01-02T03:04:05Z", []f{{"2000-01-02", D}, {"t", S}, {"03:04:05", T}, {"z", S}}},
		{"20000102T030405+07", []f{{"20000102", N}, {"t", S}, {"030405", N}, {"+07", Z}}},
		{"2000-01-02 03:04:05-08:30", []f{{"2000-01-02", D}, {"03:04:05", T}, {"-08:30", Z}}},
		{"2000-01-02 03:04:05 - 0800", []f{{"2000-01-02", D}, {"03:04:05", T}, {"-0800", Z}}},
		{"2000-01-02 03:04:05 EST", []f{{"2000-01-02", D}, {"03:04:05", T}, {"est", S}}},
		{"Jan 2, 2000 BC", []f{{"jan", S}, {"2", N}, {"2000", N}, {"bc", S}}},
		{"January-02-2000", []f{{"january-02-2000", D}}},
		{"2000-Jan-02", []f{{"2000-jan-02", D}}},
		{"2-JAN-2000", []f{{"2-jan-2000", D}}},
		{"2000/01/02", []f{{"2000/01/02", D}}},
		{"2000-01/02", []f{{"2000-01", D}, {"02", N}}}, // the delimiters must match for a third field
		{"1.2.2000", []f{{"1.2.2000", D}}},
		{"1.2", []f{{"1.2", N}}},
		{"2000.366", []f{{"2000.366", N}}},
		{".5", []f{{".5", N}}},
		{".", []f{{".", N}}},
		{"1.", []f{{"1.", D}}}, // a delimiter, and no digit after it: a date with a text month
		{"- infinity", []f{{"-infinity", P}}},
		{"+Infinity", []f{{"+infinity", P}}},
		{"infinity", []f{{"infinity", S}}},
		{"J2451545", []f{{"j", S}, {"2451545", N}}}, // j is a keyword: no time zone name
		{"america/new_york", []f{{"america/new_york", D}}},
		{"America/New_York", []f{{"america/new_york", D}}},
		{"PST8PDT", []f{{"pst8pdt", D}}},
		{"GMT+8", []f{{"gmt+8", D}}},
		{"UTC-03:30", []f{{"utc-03:30", D}}},
		{"etc/gmt-5", []f{{"etc/gmt-5", D}}},
		{"04:05:06,789", []f{{"04:05:06", T}, {"789", N}}}, // other punctuation separates
		{"04:05:06+07", []f{{"04:05:06", T}, {"+07", Z}}},
		{"1:2:3.4:5", []f{{"1:2:3.4:5", T}}},
		{"4pm", []f{{"4", N}, {"pm", S}}},
		{"allballs", []f{{"allballs", S}}},
		{"-05:30:15", []f{{"-05:30:15", Z}}},
		{"+1-2", []f{{"+1-2", Z}}},
		{"", nil},
		{"   ", nil},
		{",;", nil},
	} {
		field, ftype, dterr := ParseDateTime(c.in, MaxDateLen+1, MaxDateFields)
		if dterr != 0 {
			t.Errorf("ParseDateTime(%q): error %d", c.in, dterr)
			continue
		}
		var got []f
		for i := range field {
			got = append(got, f{field[i], ftype[i]})
		}
		if !slices.Equal(got, c.fields) {
			t.Errorf("ParseDateTime(%q) = %v, want %v", c.in, got, c.fields)
		}
	}

	for _, c := range []string{
		"é",                      // not a character of any class
		"2000-01-02 \x01",        // a control character
		"+",                      // a sign that is followed by nothing
		"- ",                     // or by white space
		"+ ,",                    // or by punctuation
		strings.Repeat("1", 129), // longer than the work buffer
		strings.Repeat("a ", 26), // more fields than MAXDATEFIELDS
		strings.Repeat("1 ", 26),
	} {
		if _, _, dterr := ParseDateTime(c, MaxDateLen+1, MaxDateFields); dterr != DtErrBadFormat {
			t.Errorf("ParseDateTime(%q): error %d, want %d", c, dterr, DtErrBadFormat)
		}
	}
	// the buffer holds the characters of the fields and a NUL after each: 128 characters in all
	for _, c := range []struct {
		in    string
		dterr int
	}{
		{strings.Repeat("1", 128), 0},
		{strings.Repeat("1", 64) + " " + strings.Repeat("1", 63), 0},
		{strings.Repeat("1", 64) + " " + strings.Repeat("1", 64), DtErrBadFormat},
		{strings.Repeat("1 ", 25), 0},
	} {
		if _, _, dterr := ParseDateTime(c.in, MaxDateLen+1, MaxDateFields); dterr != c.dterr {
			t.Errorf("ParseDateTime of %d characters: error %d, want %d", len(c.in), dterr, c.dterr)
		}
	}
}

func TestDecodeTimezone(t *testing.T) {
	for _, c := range []struct {
		in    string
		tz    int
		dterr int
	}{
		{"+07", -25200, 0},
		{"-07", 25200, 0},
		{"+0", 0, 0},
		{"+07:30", -27000, 0},
		{"-0800", 28800, 0},
		{"-08:00", 28800, 0},
		{"+0530", -19800, 0},
		{"+05:30:15", -19815, 0},
		{"-15:59:59", 57599, 0},
		{"+15:59:59", -57599, 0},
		{"+000", 0, 0}, // three characters: the hour only
		{"+123", -(1*3600 + 23*60), 0},
		{"+16", 0, DtErrTZDispOverflow},
		{"+16:00", 0, DtErrTZDispOverflow},
		{"+24", 0, DtErrTZDispOverflow},
		{"+2400", 0, DtErrTZDispOverflow},
		{"+07:60", 0, DtErrTZDispOverflow},
		{"+07:00:60", 0, DtErrTZDispOverflow},
		{"+1560", 0, DtErrTZDispOverflow},
		{"+99999999999", 0, DtErrTZDispOverflow},
		{"+07:99999999999", 0, DtErrTZDispOverflow},
		{"+07:00:99999999999", 0, DtErrTZDispOverflow},
		{"+-7", 0, DtErrTZDispOverflow}, // the hour is -7
		{"+--7", 0, DtErrBadFormat},
		{"+07x", -25200, DtErrBadFormat},
		{"+07:30x", -27000, DtErrBadFormat},
		{"+07:00:00:00", -25200, DtErrBadFormat},
		{"+07.5", -25200, DtErrBadFormat},
		{"07", 0, DtErrBadFormat},
		{"x", 0, DtErrBadFormat},
		{"", 0, DtErrBadFormat},
	} {
		tz, dterr := DecodeTimezone(c.in)
		if dterr != c.dterr || dterr == 0 && tz != c.tz || dterr == DtErrBadFormat && c.tz != 0 && tz != c.tz {
			t.Errorf("DecodeTimezone(%q) = %d, %d, want %d, %d", c.in, tz, dterr, c.tz, c.dterr)
		}
	}
}

func TestDecodeTime(t *testing.T) {
	const full = IntervalFullRange
	ms := IntervalMask(Minute) | IntervalMask(Second)
	for _, c := range []struct {
		in         string
		rng        int
		h, m, s    int
		fsec       int64
		dterr      int
		hourBeyond bool // DecodeTimeCommon keeps an hour that DecodeTime refuses
	}{
		{"04:05:06", full, 4, 5, 6, 0, 0, false},
		{"4:5:6", full, 4, 5, 6, 0, 0, false},
		{"04:05", full, 4, 5, 0, 0, 0, false},
		{"04:05:06.789", full, 4, 5, 6, 789000, 0, false},
		{"04:05:06.", full, 4, 5, 6, 0, 0, false},
		{"04:05:06.9999995", full, 4, 5, 6, 1000000, 0, false},
		{"23:59:60", full, 23, 59, 60, 0, 0, false},
		{"24:00:00", full, 24, 0, 0, 0, 0, false},
		{"25:00", full, 25, 0, 0, 0, 0, false}, // the caller checks the range of the hour
		{"12:", full, 12, 0, 0, 0, 0, false},
		{"04:05", ms, 0, 4, 5, 0, 0, false}, // MINUTE TO SECOND takes two fields as mm:ss
		{"04:05.5", full, 0, 4, 5, 500000, 0, false},
		{"04:05.5", ms, 0, 4, 5, 500000, 0, false},
		{"04:60", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"04:05:61", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"04:-05", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"04:05:-06", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"-4:05", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"04:05:06.", full, 4, 5, 6, 0, 0, false},
		{"04:05:06:07", full, 0, 0, 0, 0, DtErrBadFormat, false},
		{"04:05:06x", full, 0, 0, 0, 0, DtErrBadFormat, false},
		{"04:05:06.x", full, 0, 0, 0, 0, DtErrBadFormat, false},
		{"04:05x", full, 0, 0, 0, 0, DtErrBadFormat, false},
		{"0405", full, 0, 0, 0, 0, DtErrBadFormat, false},
		{"99999999999:00", full, 0, 0, 0, 0, 0, true}, // an int64 hour
		{"99999999999999999999:00", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"04:99999999999", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"04:05:99999999999", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"99999999999:00.5", full, 0, 0, 0, 0, DtErrFieldOverflow, false},
		{"99999999999:00", ms, 0, 0, 0, 0, DtErrFieldOverflow, false},
	} {
		var tm Tm
		tmask, fsec, dterr := DecodeTime(c.in, 0, c.rng, &tm)
		if c.hourBeyond {
			if dterr != DtErrFieldOverflow {
				t.Errorf("DecodeTime(%q): error %d, want %d", c.in, dterr, DtErrFieldOverflow)
			}
			if _, itm, dterr := DecodeTimeCommon(c.in, 0, c.rng); dterr != 0 || itm.Hour != 99999999999 || itm.Min != 0 {
				t.Errorf("DecodeTimeCommon(%q) = %+v, %d", c.in, itm, dterr)
			}
			continue
		}
		if dterr != c.dterr || tmask != DtkTimeM {
			t.Errorf("DecodeTime(%q): error %d, mask %#x, want %d, %#x", c.in, dterr, tmask, c.dterr, DtkTimeM)
		}
		if dterr == 0 && (tm.Hour != c.h || tm.Min != c.m || tm.Sec != c.s || fsec != c.fsec) {
			t.Errorf("DecodeTime(%q) = %d:%d:%d.%d, want %d:%d:%d.%d", c.in, tm.Hour, tm.Min, tm.Sec, fsec, c.h, c.m, c.s, c.fsec)
		}
	}
}

func TestDecodeNumber(t *testing.T) {
	Y, M, D := DtkM(Year), DtkM(Month), DtkM(Day)
	for _, c := range []struct {
		name      string
		in        string
		order     int
		fmask     int
		textMonth bool
		is2digits bool // before the call
		init      Tm   // the fields before the call
		tmask     int
		dterr     int
		want      Tm // the fields after the call
		wantFsec  int64
		wantIs2   bool
	}{
		{"year of 4 digits", "2000", DateOrderMDY, 0, false, false, Tm{}, Y, 0, Tm{Year: 2000}, 0, false},
		{"year of 2 digits", "99", DateOrderYMD, 0, false, false, Tm{}, Y, 0, Tm{Year: 99}, 0, true},
		{"first field in MDY", "12", DateOrderMDY, 0, false, false, Tm{}, M, 0, Tm{Mon: 12}, 0, false},
		{"first field in DMY", "12", DateOrderDMY, 0, false, false, Tm{}, D, 0, Tm{Mday: 12}, 0, false},
		{"month after the year", "01", DateOrderMDY, Y, false, false, Tm{}, M, 0, Tm{Mon: 1}, 0, false},
		{"day after the month", "02", DateOrderMDY, M, false, false, Tm{}, D, 0, Tm{Mday: 2}, 0, false},
		{"month after the day", "03", DateOrderDMY, D, false, false, Tm{}, M, 0, Tm{Mon: 3}, 0, false},
		{"year after month and day", "2000", DateOrderMDY, M | D, false, false, Tm{}, Y, 0, Tm{Year: 2000}, 0, false},
		{"year of 2 digits after month and day", "00", DateOrderMDY, M | D, false, false, Tm{}, Y, 0, Tm{Year: 0}, 0, true},
		{"day after year and month", "04", DateOrderMDY, Y | M, false, false, Tm{}, D, 0, Tm{Mday: 4}, 0, false},
		{"year and day", "04", DateOrderMDY, Y | D, false, false, Tm{}, 0, DtErrBadFormat, Tm{}, 0, false},
		{"text month: year of 3 digits", "100", DateOrderMDY, M, true, false, Tm{}, Y, 0, Tm{Year: 100}, 0, false},
		{"text month: day in MDY", "05", DateOrderMDY, M, true, false, Tm{}, D, 0, Tm{Mday: 5}, 0, false},
		{"text month: year in YMD", "05", DateOrderYMD, M, true, false, Tm{}, Y, 0, Tm{Year: 5}, 0, true},
		{"text month, year and month: day", "06", DateOrderMDY, Y | M, true, false, Tm{}, D, 0, Tm{Mday: 6}, 0, false},
		{"text month: day first, then year", "2000", DateOrderYMD, Y | M, true, true, Tm{Year: 7, Mon: 1}, D, 0, Tm{Mday: 7, Mon: 1, Year: 2000}, 0, false},
		{"day of year", "366", DateOrderMDY, Y, false, false, Tm{}, DtkM(DOY) | M | D, 0, Tm{Yday: 366}, 0, false},
		{"not a day of year: 0", "000", DateOrderMDY, Y, false, false, Tm{}, M, 0, Tm{Mon: 0}, 0, false},
		{"not a day of year: 367", "367", DateOrderMDY, Y, false, false, Tm{}, M, 0, Tm{Mon: 367}, 0, false},
		{"fraction", "5.25", DateOrderMDY, 0, false, false, Tm{}, Y, 0, Tm{Year: 5}, 250000, false}, // flen is 4
		{"fraction after a month", "5.25", DateOrderMDY, M, false, false, Tm{}, D, 0, Tm{Mday: 5}, 250000, false},
		{"concatenated time with fraction", "2000.5", DateOrderMDY, 0, false, false, Tm{}, DtkTimeM, 0, Tm{Hour: 20}, 500000, false},
		{"time after the date", "1230", DateOrderMDY, DtkDateM, false, false, Tm{}, DtkTimeM, 0, Tm{Hour: 12, Min: 30}, 0, false},
		{"time with seconds after the date", "123456.5", DateOrderMDY, DtkDateM, false, false, Tm{}, DtkTimeM, 0, Tm{Hour: 12, Min: 34, Sec: 56}, 500000, false},
		{"junk", "5x", DateOrderMDY, 0, false, false, Tm{}, 0, DtErrBadFormat, Tm{}, 0, false},
		{"empty", "", DateOrderMDY, 0, false, false, Tm{}, 0, DtErrBadFormat, Tm{}, 0, false},
		{"overflow", "2147483648", DateOrderMDY, 0, false, false, Tm{}, 0, DtErrFieldOverflow, Tm{}, 0, false},
		{"a field of the other kind in the mask", "5", DateOrderMDY, DtkM(Julian), false, false, Tm{}, M, 0, Tm{Mon: 5}, 0, false},
	} {
		tm, fsec, is2 := c.init, int64(0), c.is2digits
		tmask, dterr := DecodeNumber(len(c.in), c.in, c.textMonth, c.fmask, &tm, &fsec, &is2, c.order)
		if dterr != c.dterr || tmask != c.tmask {
			t.Errorf("%s: DecodeNumber(%q) = mask %#x, error %d, want %#x, %d", c.name, c.in, tmask, dterr, c.tmask, c.dterr)
		} else if dterr == 0 && (tm != c.want || fsec != c.wantFsec || is2 != c.wantIs2) {
			t.Errorf("%s: DecodeNumber(%q) set %+v, fsec %d, is2digits %v, want %+v, %d, %v", c.name, c.in, tm, fsec, is2, c.want, c.wantFsec, c.wantIs2)
		}
	}
}

func TestDecodeNumberField(t *testing.T) {
	for _, c := range []struct {
		in      string
		fmask   int
		tmask   int
		ret     int
		want    Tm
		fsec    int64
		wantIs2 bool
	}{
		{"20000102", 0, DtkDateM, DtkDate, Tm{Year: 2000, Mon: 1, Mday: 2}, 0, false},
		{"000102", 0, DtkDateM, DtkDate, Tm{Year: 0, Mon: 1, Mday: 2}, 0, true},
		{"99999999999", 0, DtkDateM, DtkDate, Tm{Year: 9999999, Mon: 99, Mday: 99}, 0, false},
		{"100000000000000", 0, DtkDateM, DtkDate, Tm{Year: 1410065408}, 0, false}, // atoi cuts 10000000000 to an int
		{"010203", DtkDateM, DtkTimeM, DtkTime, Tm{Hour: 1, Min: 2, Sec: 3}, 0, false},
		{"010203.45", 0, DtkTimeM, DtkTime, Tm{Hour: 1, Min: 2, Sec: 3}, 450000, false}, // the fraction first
		{"0102", 0, DtkTimeM, DtkTime, Tm{Hour: 1, Min: 2}, 0, false},
		{"20000102.5", 0, 0, DtErrBadFormat, Tm{}, 0, false}, // 8 digits are neither hhmmss nor hhmm
		{"2000.5", 0, DtkTimeM, DtkTime, Tm{Hour: 20}, 500000, false},
		{"2000", DtkDateM | DtkTimeM, 0, DtErrBadFormat, Tm{}, 0, false},
		{"20000102", DtkDateM, 0, DtErrBadFormat, Tm{}, 0, false}, // the date is complete: only a time fits
		{"12345", 0, 0, DtErrBadFormat, Tm{}, 0, false},
		{"2000-01", 0, 0, DtErrBadFormat, Tm{}, 0, false}, // a date field with other characters
		{"20.5.5", 0, 0, DtErrBadFormat, Tm{}, 0, false},
		{"20.x", 0, 0, DtErrBadFormat, Tm{}, 0, false},
	} {
		tm, fsec, is2 := Tm{}, int64(0), false
		tmask, ret := DecodeNumberField(len(c.in), c.in, c.fmask, &tm, &fsec, &is2)
		if ret != c.ret || tmask != c.tmask && ret >= 0 {
			t.Errorf("DecodeNumberField(%q, %#x) = mask %#x, %d, want %#x, %d", c.in, c.fmask, tmask, ret, c.tmask, c.ret)
		} else if ret >= 0 && (tm != c.want || fsec != c.fsec || is2 != c.wantIs2) {
			t.Errorf("DecodeNumberField(%q) set %+v, fsec %d, is2digits %v, want %+v, %d, %v", c.in, tm, fsec, is2, c.want, c.fsec, c.wantIs2)
		}
	}
}

func TestDecodeDate(t *testing.T) {
	Y, M, D := DtkM(Year), DtkM(Month), DtkM(Day)
	for _, c := range []struct {
		in    string
		order int
		fmask int
		tmask int
		dterr int
		want  Tm
		is2   bool
	}{
		{"2000-01-02", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},
		{"1/2/2000", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},
		{"1/2/2000", DateOrderDMY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 2, Mday: 1}, false},
		{"1/2/00", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 0, Mon: 1, Mday: 2}, true},
		{"01-02-03", DateOrderYMD, 0, DtkDateM, 0, Tm{Year: 1, Mon: 2, Mday: 3}, true},
		{"2000.1.2", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},
		{"2000-jan-02", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},
		{"jan-02-2000", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},
		{"02-jan-2000", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},
		{"02-jan-2000", DateOrderYMD, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false}, // the swap of day and year
		{"99-jan-02", DateOrderYMD, 0, DtkDateM, 0, Tm{Year: 99, Mon: 1, Mday: 2}, true},
		{"2000.366", DateOrderMDY, 0, DtkM(DOY) | DtkDateM, 0, Tm{Year: 2000, Yday: 366}, false},
		{"2000-at-01-02", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false}, // "at" is skipped by the text pass and left to DecodeNumber
		{"jan-feb-2000", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},  // two months
		{"jan-mon-2000", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},  // a day of the week is not a date field
		{"2000-xyz-02", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},
		{"jan-02", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},     // a field is missing
		{"1-2-3-4", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},    // a field too many
		{"2000-01-", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},   // nothing after the separator
		{"2000-01-02", DateOrderMDY, Y, 0, DtErrBadFormat, Tm{}, false}, // a year before
		{"1-2", DateOrderMDY, Y, M | D, 0, Tm{Mon: 1, Mday: 2}, false},  // a year before
		{"1-2", DateOrderMDY, M | D, 0, DtErrBadFormat, Tm{}, false},    // a year after both: the second field is a time
		{"2000-00-00", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000}, false},
		{"2000-13-45", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 13, Mday: 45}, false}, // ValidateDate checks the values
		{"2000-1x-02", DateOrderMDY, 0, DtkDateM, 0, Tm{Year: 2000, Mon: 1, Mday: 2}, false},   // the "x" after a digit is dropped like a separator
		{"2000-99999999999-02", DateOrderMDY, 0, 0, DtErrFieldOverflow, Tm{}, false},
		{"", DateOrderMDY, 0, 0, DtErrBadFormat, Tm{}, false},
	} {
		tm, is2 := Tm{}, false
		tmask, dterr := DecodeDate(c.in, c.fmask, &is2, &tm, c.order)
		if dterr != c.dterr || dterr == 0 && tmask != c.tmask {
			t.Errorf("DecodeDate(%q, order %d, mask %#x) = mask %#x, error %d, want %#x, %d", c.in, c.order, c.fmask, tmask, dterr, c.tmask, c.dterr)
		} else if dterr == 0 && (tm != c.want || is2 != c.is2) {
			t.Errorf("DecodeDate(%q, order %d) set %+v, is2digits %v, want %+v, %v", c.in, c.order, tm, is2, c.want, c.is2)
		}
	}
}

func TestValidateDate(t *testing.T) {
	Y, M, D, DOYM := DtkM(Year), DtkM(Month), DtkM(Day), DtkM(DOY)
	for _, c := range []struct {
		name            string
		fmask           int
		julian, is2, bc bool
		in, want        Tm
		dterr           int
	}{
		{"plain", DtkDateM, false, false, false, Tm{Year: 2000, Mon: 2, Mday: 29}, Tm{Year: 2000, Mon: 2, Mday: 29}, 0},
		{"not a leap year", DtkDateM, false, false, false, Tm{Year: 2001, Mon: 2, Mday: 29}, Tm{}, DtErrFieldOverflow},
		{"1900 is not a leap year", DtkDateM, false, false, false, Tm{Year: 1900, Mon: 2, Mday: 29}, Tm{}, DtErrFieldOverflow},
		{"April 31", DtkDateM, false, false, false, Tm{Year: 2000, Mon: 4, Mday: 31}, Tm{}, DtErrFieldOverflow},
		{"month 13", DtkDateM, false, false, false, Tm{Year: 2000, Mon: 13, Mday: 1}, Tm{}, DtErrMDFieldOverflow},
		{"month 0", DtkDateM, false, false, false, Tm{Year: 2000, Mon: 0, Mday: 1}, Tm{}, DtErrMDFieldOverflow},
		{"day 32", DtkDateM, false, false, false, Tm{Year: 2000, Mon: 1, Mday: 32}, Tm{}, DtErrMDFieldOverflow},
		{"day 0", DtkDateM, false, false, false, Tm{Year: 2000, Mon: 1, Mday: 0}, Tm{}, DtErrMDFieldOverflow},
		{"year 0", DtkDateM, false, false, false, Tm{Year: 0, Mon: 1, Mday: 1}, Tm{}, DtErrFieldOverflow},
		{"negative year", DtkDateM, false, false, false, Tm{Year: -1, Mon: 1, Mday: 1}, Tm{}, DtErrFieldOverflow},
		{"BC", DtkDateM, false, false, true, Tm{Year: 1, Mon: 1, Mday: 1}, Tm{Year: 0, Mon: 1, Mday: 1}, 0},
		{"2 BC", DtkDateM, false, false, true, Tm{Year: 2, Mon: 12, Mday: 31}, Tm{Year: -1, Mon: 12, Mday: 31}, 0},
		{"year 0 BC", DtkDateM, false, false, true, Tm{Year: 0, Mon: 1, Mday: 1}, Tm{}, DtErrFieldOverflow},
		{"leap day of 5 BC", DtkDateM, false, false, true, Tm{Year: 5, Mon: 2, Mday: 29}, Tm{Year: -4, Mon: 2, Mday: 29}, 0}, // astronomical year -4
		{"julian", DtkDateM, true, false, true, Tm{Year: -4713, Mon: 11, Mday: 24}, Tm{Year: -4713, Mon: 11, Mday: 24}, 0},
		{"2 digits: 69", DtkDateM, false, true, false, Tm{Year: 69, Mon: 1, Mday: 1}, Tm{Year: 2069, Mon: 1, Mday: 1}, 0},
		{"2 digits: 70", DtkDateM, false, true, false, Tm{Year: 70, Mon: 1, Mday: 1}, Tm{Year: 1970, Mon: 1, Mday: 1}, 0},
		{"2 digits: 99", DtkDateM, false, true, false, Tm{Year: 99, Mon: 1, Mday: 1}, Tm{Year: 1999, Mon: 1, Mday: 1}, 0},
		{"2 digits: 0", DtkDateM, false, true, false, Tm{Year: 0, Mon: 1, Mday: 1}, Tm{Year: 2000, Mon: 1, Mday: 1}, 0},
		{"2 digits: 100", DtkDateM, false, true, false, Tm{Year: 100, Mon: 1, Mday: 1}, Tm{Year: 100, Mon: 1, Mday: 1}, 0},
		{"2 digits: negative", DtkDateM, false, true, false, Tm{Year: -1, Mon: 1, Mday: 1}, Tm{}, DtErrFieldOverflow},
		{"day of year", Y | M | D | DOYM, false, false, false, Tm{Year: 2000, Yday: 366}, Tm{Year: 2000, Mon: 12, Mday: 31, Yday: 366}, 0},
		{"day of year in a common year", Y | M | D | DOYM, false, false, false, Tm{Year: 2001, Yday: 366}, Tm{Year: 2002, Mon: 1, Mday: 1, Yday: 366}, 0},
		{"day of year, 2 digit year", Y | M | D | DOYM, false, true, false, Tm{Year: 1, Yday: 1}, Tm{Year: 2001, Mon: 1, Mday: 1, Yday: 1}, 0},
		{"only the month is set", M, false, false, false, Tm{Mon: 12, Mday: 99}, Tm{Mon: 12, Mday: 99}, 0},
		{"only the month is set, 13", M, false, false, false, Tm{Mon: 13}, Tm{}, DtErrMDFieldOverflow},
		{"nothing is set", 0, false, false, false, Tm{Year: -5, Mon: 99}, Tm{Year: -5, Mon: 99}, 0},
	} {
		tm := c.in
		dterr := ValidateDate(c.fmask, c.julian, c.is2, c.bc, &tm)
		if dterr != c.dterr {
			t.Errorf("%s: ValidateDate = %d, want %d", c.name, dterr, c.dterr)
		} else if dterr == 0 && tm != c.want {
			t.Errorf("%s: ValidateDate set %+v, want %+v", c.name, tm, c.want)
		}
	}
}

func TestDateTimeParseError(t *testing.T) {
	for _, c := range []struct {
		dterr                       int
		extra                       DateTimeErrorExtra
		code, message, detail, hint string
	}{
		{DtErrFieldOverflow, DateTimeErrorExtra{}, "22008", `date/time field value out of range: "x"`, "", ""},
		{DtErrMDFieldOverflow, DateTimeErrorExtra{}, "22008", `date/time field value out of range: "x"`, "", `Perhaps you need a different "DateStyle" setting.`},
		{DtErrIntervalOverflow, DateTimeErrorExtra{}, "22015", `interval field value out of range: "x"`, "", ""},
		{DtErrTZDispOverflow, DateTimeErrorExtra{}, "22009", `time zone displacement out of range: "x"`, "", ""},
		{DtErrBadTimezone, DateTimeErrorExtra{Timezone: "mars"}, "22023", `time zone "mars" not recognized`, "", ""},
		{DtErrBadZoneAbbrev, DateTimeErrorExtra{Timezone: "mars", Abbrev: "mrs"}, "F0000", `time zone "mars" not recognized`, `This time zone name appears in the configuration file for time zone abbreviation "mrs".`, ""},
		{DtErrBadFormat, DateTimeErrorExtra{}, "22007", `invalid input syntax for type thing: "x"`, "", ""},
		{1, DateTimeErrorExtra{}, "22007", `invalid input syntax for type thing: "x"`, "", ""},
	} {
		e := DateTimeParseError(c.dterr, &c.extra, "x", "thing")
		if e.Severity != "ERROR" || e.Code != c.code || e.Message != c.message || e.Detail != c.detail || e.Hint != c.hint {
			t.Errorf("DateTimeParseError(%d) = %+v", c.dterr, e)
		}
	}
}

// The day-of-year input of a year near 2^31 wraps in date2j: date_in accepts it, and the date is
// the one the reference server stored.
func TestValidateDateDOYWrap(t *testing.T) {
	for _, c := range []struct {
		year int
		send uint32
	}{
		{2147483647, 0x60ea9bae},
		{2147480000, 0x60d64866},
	} {
		tm := Tm{Year: c.year, Yday: 1}
		if dterr := ValidateDate(DtkM(Year)|DtkM(DOY)|DtkM(Month)|DtkM(Day), false, false, false, &tm); dterr != 0 {
			t.Errorf("%d-001: error %d", c.year, dterr)
			continue
		}
		if !IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
			t.Errorf("%d-001: %+v is not a valid Julian date", c.year, tm)
			continue
		}
		if got := uint32(int32(Date2J(tm.Year, tm.Mon, tm.Mday) - PostgresEpochJDate)); got != c.send {
			t.Errorf("%d-001: date %#x, want %#x", c.year, got, c.send)
		}
	}
	tm := Tm{Year: 2000000000, Yday: 100}
	if dterr := ValidateDate(DtkM(Year)|DtkM(DOY)|DtkM(Month)|DtkM(Day), false, false, false, &tm); dterr != 0 || !IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		t.Errorf("2000000000-100: %+v, error %d", tm, dterr)
	}
}
