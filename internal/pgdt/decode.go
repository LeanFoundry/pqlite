package pgdt

import (
	"math"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The decoding of date and time input, from datetime.c of PostgreSQL 18.7. Strings are never
// changed in place, as the C code does: where it writes a NUL into a field and goes on, a field is
// cut to a shorter string.

// dayTab is day_tab (datetime.c:74): the days of each month, in a common and in a leap year.
var dayTab = [2][12]int{
	{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31},
	{31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31},
}

// isLeap is isleap (datetime.h:300). The Gregorian rules apply to all years, as the SQL standard
// asks.
func isLeap(y int) bool { return y%4 == 0 && (y%100 != 0 || y%400 == 0) }

// DaysInMonth is day_tab[isleap(year)][mon-1], for mon from 1 to 12.
func DaysInMonth(year, mon int) int {
	if isLeap(year) {
		return dayTab[1][mon-1]
	}
	return dayTab[0][mon-1]
}

// Itm is struct pg_itm (datatype/timestamp.h:65): the fields of an interval. The decoding of a time of day uses
// only the first four.
type Itm struct {
	Usec int64
	Sec  int
	Min  int
	Hour int64
	Mday int
	Mon  int
	Year int
}

// DateTimeErrorExtra is struct DateTimeErrorExtra (datetime.h:255): what DateTimeParseError needs
// beyond the string for DtErrBadTimezone and DtErrBadZoneAbbrev.
type DateTimeErrorExtra struct {
	Timezone string // the incorrect time zone name
	Abbrev   string // for DtErrBadZoneAbbrev, the relevant time zone abbreviation
}

// strtol is the C function with base 10 on a string that ends at its length: white space, an
// optional sign, and digits. n is the number of bytes used, which is 0 if there are no digits.
// val is clamped to the int64 range and erange is set when it does not fit, as in glibc.
func strtol(s string) (val int64, n int, erange bool) {
	i := 0
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	var u uint64
	for i < len(s) && isDigit(s[i]) {
		d := uint64(s[i] - '0')
		if u > (math.MaxUint64-d)/10 {
			erange = true
			u = math.MaxUint64
		} else if !erange {
			u = u*10 + d
		}
		i++
	}
	if i == start {
		return 0, 0, false
	}
	switch {
	case neg && u > 1<<63:
		return math.MinInt64, i, true
	case neg:
		return -int64(u), i, erange
	case u > math.MaxInt64:
		return math.MaxInt64, i, true
	}
	return int64(u), i, erange
}

// strtoint is strtoint (common/string.c): strtol with a result that has to fit an int32, which
// sets erange if it does not.
func strtoint(s string) (val int, n int, erange bool) {
	v, n, erange := strtol(s)
	if v != int64(int32(v)) {
		erange = true
	}
	return int(int32(v)), n, erange
}

// atoiC is the C function atoi: strtol cut to an int. (Not named atoi: a test helper has that name.)
func atoiC(s string) int {
	v, _, _ := strtol(s)
	return int(int32(v))
}

// ParseFraction is ParseFraction (datetime.c:690): the decimal fraction at the start of cp, which
// is a "." followed by digits and the end of the string, as a number from 0 to 1. dterr is 0 if
// successful, a DTERR code if bogus input is detected.
//
// Deviation: C also fails if strtod reports ERANGE, which for a fraction below 1 means an
// underflow of more than 300 digits. The work buffer of ParseDateTime is shorter than that.
func ParseFraction(cp string) (frac float64, dterr int) {
	// We want to allow just "." with no digits
	if len(cp) == 1 {
		return 0, 0
	}
	// Reject anything that's not digits after the "."
	for i := 1; i < len(cp); i++ {
		if !isDigit(cp[i]) {
			return 0, DtErrBadFormat
		}
	}
	frac, err := strconv.ParseFloat(cp, 64)
	if err != nil {
		return 0, DtErrBadFormat
	}
	return frac, 0
}

// ParseFractionalSecond is ParseFractionalSecond (datetime.c:728): ParseFraction with the result in
// integer microseconds.
func ParseFractionalSecond(cp string) (fsec int64, dterr int) {
	frac, dterr := ParseFraction(cp)
	if dterr != 0 {
		return 0, dterr
	}
	return int64(math.RoundToEven(frac * 1000000)), 0
}

// DecodeDate is DecodeDate (datetime.c:2451): it decodes a date string which includes delimiters.
// It returns dterr 0 if okay, a DTERR code if not.
//
//	str: field to be parsed
//	fmask: bitmask for field types already seen
//	tmask: bitmask for fields found here
//	is2digits: set to true if we find 2-digit year
//	tm: field values are stored into appropriate members of this struct
//	dateOrder: the field order of DateStyle (DateOrderYMD, DateOrderDMY or DateOrderMDY)
func DecodeDate(str string, fmask int, is2digits *bool, tm *Tm, dateOrder int) (tmask, dterr int) {
	var fsec int64
	var field []string // a field that is done becomes "": no field is empty
	haveTextMonth := false
	dmask := 0

	// parse this string...
	p := 0
	for p < len(str) && len(field) < MaxDateFields {
		// skip field separators
		for p < len(str) && !isAlnum(str[p]) {
			p++
		}
		if p == len(str) {
			return tmask, DtErrBadFormat // end of string after separator
		}

		start := p
		if isDigit(str[p]) {
			for p < len(str) && isDigit(str[p]) {
				p++
			}
		} else if isAlpha(str[p]) {
			for p < len(str) && isAlpha(str[p]) {
				p++
			}
		}
		field = append(field, str[start:p])

		// Just get rid of any non-digit, non-alpha characters...
		if p < len(str) {
			p++
		}
	}

	// look first for text fields, since that will be unambiguous month
	for i := range field {
		if isAlpha(field[i][0]) {
			typ, val := DecodeSpecial(field[i])
			if typ == IgnoreDTF {
				continue
			}

			dmask = DtkM(typ)
			switch typ {
			case Month:
				tm.Mon = val
				haveTextMonth = true
			default:
				return tmask, DtErrBadFormat
			}
			if fmask&dmask != 0 {
				return tmask, DtErrBadFormat
			}

			fmask |= dmask
			tmask |= dmask

			// mark this field as being completed
			field[i] = ""
		}
	}

	// now pick up remaining numeric fields
	for i := range field {
		if field[i] == "" {
			continue
		}

		dmask, dterr = DecodeNumber(len(field[i]), field[i], haveTextMonth, fmask, tm, &fsec, is2digits, dateOrder)
		if dterr != 0 {
			return tmask, dterr
		}

		if fmask&dmask != 0 {
			return tmask, DtErrBadFormat
		}

		fmask |= dmask
		tmask |= dmask
	}

	if fmask&^(DtkM(DOY)|DtkM(TZ)) != DtkDateM {
		return tmask, DtErrBadFormat
	}

	// validation of the field values must wait until ValidateDate()

	return tmask, 0
}

// ValidateDate is ValidateDate (datetime.c:2561): it checks valid year/month/day values and handles
// the BC and DOY cases. It returns 0 if okay, a DTERR code if not.
func ValidateDate(fmask int, isjulian, is2digits, bc bool, tm *Tm) int {
	if fmask&DtkM(Year) != 0 {
		if isjulian {
			// tm_year is correct and should not be touched
		} else if bc {
			// there is no year zero in AD/BC notation
			if tm.Year <= 0 {
				return DtErrFieldOverflow
			}
			// internally, we represent 1 BC as year zero, 2 BC as -1, etc
			tm.Year = -(tm.Year - 1)
		} else if is2digits {
			// process 1 or 2-digit input as 1970-2069 AD, allow '0' and '00'
			if tm.Year < 0 { // just paranoia
				return DtErrFieldOverflow
			}
			if tm.Year < 70 {
				tm.Year += 2000
			} else if tm.Year < 100 {
				tm.Year += 1900
			}
		} else {
			// there is no year zero in AD/BC notation
			if tm.Year <= 0 {
				return DtErrFieldOverflow
			}
		}
	}

	// now that we have correct year, decode DOY
	if fmask&DtkM(DOY) != 0 {
		tm.Year, tm.Mon, tm.Mday = J2Date(Date2J(tm.Year, 1, 1) + tm.Yday - 1)
	}

	// check for valid month
	if fmask&DtkM(Month) != 0 {
		if tm.Mon < 1 || tm.Mon > MonthsPerYear {
			return DtErrMDFieldOverflow
		}
	}

	// minimal check for valid day
	if fmask&DtkM(Day) != 0 {
		if tm.Mday < 1 || tm.Mday > 31 {
			return DtErrMDFieldOverflow
		}
	}

	if fmask&DtkDateM == DtkDateM {
		// Check for valid day of month, now that we know for sure the month and year.  Note we
		// don't use MD_FIELD_OVERFLOW here, since it seems unlikely that "Feb 29" is a YMD-order
		// error.
		leap := 0
		if isLeap(tm.Year) {
			leap = 1
		}
		if tm.Mday > dayTab[leap][tm.Mon-1] {
			return DtErrFieldOverflow
		}
	}

	return 0
}

// IntervalFullRange is INTERVAL_FULL_RANGE (timestamp.h:96), the range that DecodeDateTime passes
// to DecodeTime.
const IntervalFullRange = 0x7fff

// TimeOverflows is time_overflows (date.c:1492): whether a time of day is out of range. 24:00:00
// and a seconds field of 60 are allowed, as long as the total does not pass 24:00:00.
func TimeOverflows(hour, min, sec int, fsec int64) bool {
	// Range-check the fields individually.
	if hour < 0 || hour > HoursPerDay ||
		min < 0 || min >= MinsPerHour ||
		sec < 0 || sec > SecsPerMinute ||
		fsec < 0 || fsec > UsecsPerSec {
		return true
	}

	// Because we allow, eg, hour = 24 or sec = 60, we must check separately that the total time
	// value doesn't exceed 24:00:00.
	return (((int64(hour)*MinsPerHour+int64(min))*SecsPerMinute+int64(sec))*UsecsPerSec + fsec) > UsecsPerDay
}

// DecodeTimeCommon is DecodeTimeCommon (datetime.c:2643): it decodes a time string which includes
// delimiters. It returns dterr 0 if okay, a DTERR code if not. The wrappers below convert and
// range-check the result as necessary: only the Usec, Sec, Min and Hour fields of itm are set, and the
// caller must check the range of Hour.
//
// rng is the range of an interval, or the full range for a timestamp.
func DecodeTimeCommon(str string, fmask, rng int) (tmask int, itm Itm, dterr int) {
	var fsec int64

	tmask = DtkTimeM

	hour, n, erange := strtol(str)
	itm.Hour = hour
	if erange {
		return tmask, itm, DtErrFieldOverflow
	}
	cp := n
	if cp >= len(str) || str[cp] != ':' {
		return tmask, itm, DtErrBadFormat
	}
	min, n, erange := strtoint(str[cp+1:])
	itm.Min = min
	if erange {
		return tmask, itm, DtErrFieldOverflow
	}
	cp += 1 + n
	if cp == len(str) {
		itm.Sec = 0
		// If it's a MINUTE TO SECOND interval, take 2 fields as being mm:ss
		if rng == IntervalMask(Minute)|IntervalMask(Second) {
			if itm.Hour > math.MaxInt32 || itm.Hour < math.MinInt32 {
				return tmask, itm, DtErrFieldOverflow
			}
			itm.Sec = itm.Min
			itm.Min = int(itm.Hour)
			itm.Hour = 0
		}
	} else if str[cp] == '.' {
		// always assume mm:ss.sss is MINUTE TO SECOND
		fsec, dterr = ParseFractionalSecond(str[cp:])
		if dterr != 0 {
			return tmask, itm, dterr
		}
		if itm.Hour > math.MaxInt32 || itm.Hour < math.MinInt32 {
			return tmask, itm, DtErrFieldOverflow
		}
		itm.Sec = itm.Min
		itm.Min = int(itm.Hour)
		itm.Hour = 0
	} else if str[cp] == ':' {
		sec, n, erange := strtoint(str[cp+1:])
		itm.Sec = sec
		if erange {
			return tmask, itm, DtErrFieldOverflow
		}
		cp += 1 + n
		if cp < len(str) && str[cp] == '.' {
			fsec, dterr = ParseFractionalSecond(str[cp:])
			if dterr != 0 {
				return tmask, itm, dterr
			}
		} else if cp < len(str) {
			return tmask, itm, DtErrBadFormat
		}
	} else {
		return tmask, itm, DtErrBadFormat
	}

	// do a sanity check; but caller must check the range of tm_hour
	if itm.Hour < 0 ||
		itm.Min < 0 || itm.Min > MinsPerHour-1 ||
		itm.Sec < 0 || itm.Sec > SecsPerMinute ||
		fsec < 0 || fsec > UsecsPerSec {
		return tmask, itm, DtErrFieldOverflow
	}

	itm.Usec = fsec

	return tmask, itm, 0
}

// DecodeTime is DecodeTime (datetime.c:2725): it decodes a time string which includes delimiters.
// It returns dterr 0 if okay, a DTERR code if not.
//
// This version is used for timestamps. The results are returned into the Hour, Min and Sec fields
// of tm, and microseconds into fsec.
func DecodeTime(str string, fmask, rng int, tm *Tm) (tmask int, fsec int64, dterr int) {
	tmask, itm, dterr := DecodeTimeCommon(str, fmask, rng)
	if dterr != 0 {
		return tmask, 0, dterr
	}

	if itm.Hour > math.MaxInt32 {
		return tmask, 0, DtErrFieldOverflow
	}
	tm.Hour = int(itm.Hour)
	tm.Min = itm.Min
	tm.Sec = itm.Sec
	return tmask, itm.Usec, 0
}

// DecodeNumber is DecodeNumber (datetime.c:2780): it interprets a plain numeric field as a date
// value in context. It returns dterr 0 if okay, a DTERR code if not.
func DecodeNumber(flen int, str string, haveTextMonth bool, fmask int, tm *Tm, fsec *int64, is2digits *bool, dateOrder int) (tmask, dterr int) {
	val, n, erange := strtoint(str)
	if erange {
		return 0, DtErrFieldOverflow
	}
	if n == 0 {
		return 0, DtErrBadFormat
	}
	cp := str[n:]

	if cp != "" && cp[0] == '.' {
		// More than two digits before decimal point? Then could be a date or a run-together time:
		// 2001.360 20011225 040506.789
		if n > 2 {
			tmask, dterr = DecodeNumberField(flen, str, fmask|DtkDateM, tm, fsec, is2digits)
			if dterr < 0 {
				return tmask, dterr
			}
			return tmask, 0
		}

		*fsec, dterr = ParseFractionalSecond(cp)
		if dterr != 0 {
			return 0, dterr
		}
	} else if cp != "" {
		return 0, DtErrBadFormat
	}

	// Special case for day of year
	if flen == 3 && fmask&DtkDateM == DtkM(Year) && val >= 1 && val <= 366 {
		tmask = DtkM(DOY) | DtkM(Month) | DtkM(Day)
		tm.Yday = val
		// tm_mon and tm_mday can't actually be set yet ...
		return tmask, 0
	}

	// Switch based on what we have so far
	switch fmask & DtkDateM {
	case 0:
		// Nothing so far; make a decision about what we think the input is.  There used to be lots
		// of heuristics here, but the consensus now is to be paranoid.  It *must* be either
		// YYYY-MM-DD (with a more-than-two-digit year field), or the field order defined by
		// DateOrder.
		if flen >= 3 || dateOrder == DateOrderYMD {
			tmask = DtkM(Year)
			tm.Year = val
		} else if dateOrder == DateOrderDMY {
			tmask = DtkM(Day)
			tm.Mday = val
		} else {
			tmask = DtkM(Month)
			tm.Mon = val
		}

	case DtkM(Year):
		// Must be at second field of YY-MM-DD
		tmask = DtkM(Month)
		tm.Mon = val

	case DtkM(Month):
		if haveTextMonth {
			// We are at the first numeric field of a date that included a textual month name.  We
			// want to support the variants MON-DD-YYYY, DD-MON-YYYY, and YYYY-MON-DD as unambiguous
			// inputs.  We will also accept MON-DD-YY or DD-MON-YY in either DMY or MDY modes, as
			// well as YY-MON-DD in YMD mode.
			if flen >= 3 || dateOrder == DateOrderYMD {
				tmask = DtkM(Year)
				tm.Year = val
			} else {
				tmask = DtkM(Day)
				tm.Mday = val
			}
		} else {
			// Must be at second field of MM-DD-YY
			tmask = DtkM(Day)
			tm.Mday = val
		}

	case DtkM(Year) | DtkM(Month):
		if haveTextMonth {
			// Need to accept DD-MON-YYYY even in YMD mode
			if flen >= 3 && *is2digits {
				// Guess that first numeric field is day was wrong
				tmask = DtkM(Day) // YEAR is already set
				tm.Mday = tm.Year
				tm.Year = val
				*is2digits = false
			} else {
				tmask = DtkM(Day)
				tm.Mday = val
			}
		} else {
			// Must be at third field of YY-MM-DD
			tmask = DtkM(Day)
			tm.Mday = val
		}

	case DtkM(Day):
		// Must be at second field of DD-MM-YY
		tmask = DtkM(Month)
		tm.Mon = val

	case DtkM(Month) | DtkM(Day):
		// Must be at third field of DD-MM-YY or MM-DD-YY
		tmask = DtkM(Year)
		tm.Year = val

	case DtkM(Year) | DtkM(Month) | DtkM(Day):
		// we have all the date, so it must be a time field
		tmask, dterr = DecodeNumberField(flen, str, fmask, tm, fsec, is2digits)
		if dterr < 0 {
			return tmask, dterr
		}
		return tmask, 0

	default:
		// Anything else is bogus input
		return 0, DtErrBadFormat
	}

	// When processing a year field, mark it for adjustment if it's only one or two digits.
	if tmask == DtkM(Year) {
		*is2digits = flen <= 2
	}

	return tmask, 0
}

// DecodeNumberField is DecodeNumberField (datetime.c:2965): it interprets a numeric string as a
// concatenated date or time field. It returns a DTK token (>= 0) if successful, a DTERR code (< 0)
// if not.
//
// Use the context of previously decoded fields to help with the interpretation.
func DecodeNumberField(flen int, str string, fmask int, tm *Tm, fsec *int64, is2digits *bool) (tmask, ret int) {
	// This function was originally meant to cope only with DTK_NUMBER fields, but we now sometimes
	// abuse it to parse (parts of) DTK_DATE fields, which can contain letters and other
	// punctuation.  Reject if it's not a valid DTK_NUMBER, that is digits and decimal point(s).
	// (ParseFraction will reject if there's more than one decimal point.)
	span := 0
	for span < len(str) && (isDigit(str[span]) || str[span] == '.') {
		span++
	}
	if span != flen {
		return 0, DtErrBadFormat
	}

	// Have a decimal point? Then this is a date or something with a seconds field...
	if dot := strings.IndexByte(str, '.'); dot >= 0 {
		// Convert the fraction and store at *fsec
		var dterr int
		*fsec, dterr = ParseFractionalSecond(str[dot:])
		if dterr != 0 {
			return 0, dterr
		}
		// Now truncate off the fraction for further processing
		str = str[:dot]
		flen = len(str)
	} else if fmask&DtkDateM != DtkDateM {
		// No decimal point and no complete date yet?
		if flen >= 6 {
			tmask = DtkDateM

			// Start from end and consider first 2 as Day, next 2 as Month, and the rest as Year.
			tm.Mday = atoiC(str[flen-2:])
			tm.Mon = atoiC(str[flen-4 : flen-2])
			tm.Year = atoiC(str[:flen-4])
			if flen-4 == 2 {
				*is2digits = true
			}

			return tmask, DtkDate
		}
	}

	// not all time fields are specified?
	if fmask&DtkTimeM != DtkTimeM {
		if flen == 6 {
			// hhmmss
			tmask = DtkTimeM
			tm.Sec = atoiC(str[4:])
			tm.Min = atoiC(str[2:4])
			tm.Hour = atoiC(str[:2])

			return tmask, DtkTime
		} else if flen == 4 {
			// hhmm?
			tmask = DtkTimeM
			tm.Sec = 0
			tm.Min = atoiC(str[2:])
			tm.Hour = atoiC(str[:2])

			return tmask, DtkTime
		}
	}

	return 0, DtErrBadFormat
}

// DecodeTimezone is DecodeTimezone (datetime.c:3057): it interprets a string as a numeric
// timezone. It returns dterr 0 if okay (and the offset in seconds west of Greenwich, as tz), a
// DTERR code if not okay.
func DecodeTimezone(str string) (tzp, dterr int) {
	sec := 0

	// leading character must be "+" or "-"
	if str == "" || str[0] != '+' && str[0] != '-' {
		return 0, DtErrBadFormat
	}

	hr, n, erange := strtoint(str[1:])
	if erange {
		return 0, DtErrTZDispOverflow
	}
	cp := 1 + n

	var min int
	if cp < len(str) && str[cp] == ':' {
		// explicit delimiter?
		min, n, erange = strtoint(str[cp+1:])
		if erange {
			return 0, DtErrTZDispOverflow
		}
		cp += 1 + n
		if cp < len(str) && str[cp] == ':' {
			sec, n, erange = strtoint(str[cp+1:])
			if erange {
				return 0, DtErrTZDispOverflow
			}
			cp += 1 + n
		}
	} else if cp == len(str) && len(str) > 3 {
		// otherwise, might have run things together...
		min = hr % 100
		hr = hr / 100
		// we could, but don't, support a run-together hhmmss format
	} else {
		min = 0
	}

	// Range-check the values; see notes in datatype/timestamp.h
	if hr < 0 || hr > MaxTZDispHour {
		return 0, DtErrTZDispOverflow
	}
	if min < 0 || min >= MinsPerHour {
		return 0, DtErrTZDispOverflow
	}
	if sec < 0 || sec >= SecsPerMinute {
		return 0, DtErrTZDispOverflow
	}

	tz := (hr*MinsPerHour+min)*SecsPerMinute + sec
	if str[0] == '-' {
		tz = -tz
	}

	tzp = -tz

	if cp != len(str) {
		return tzp, DtErrBadFormat
	}

	return tzp, 0
}

// DecodeSpecial is DecodeSpecial (datetime.c:3246): it decodes a text string using the lookup
// table datetktbl. It returns the type of the token, UnknownField if it is not in the table, and
// its value.
//
// Note: at one time this would also recognize timezone abbreviations, but no more; use
// DecodeTimezoneAbbrev for that.
//
// The string must be lowercased already.
//
// Deviation: C remembers the last token of each field position; a hit is the token that the search
// finds, so the result is the same.
func DecodeSpecial(lowtoken string) (typ, val int) {
	tp := datebsearch(lowtoken, datetktbl)
	if tp == nil {
		return UnknownField, 0
	}
	return tp.typ, tp.value
}

// DateTimeParseError is DateTimeParseError (datetime.c:4214): the error for a DTERR code of the
// input routines, for the string str of the type datatype. extra is needed for DtErrBadTimezone and
// DtErrBadZoneAbbrev.
//
// Note: it might seem useless to distinguish DtErrIntervalOverflow and DtErrTZDispOverflow from
// DtErrFieldOverflow, but SQL99 mandates three separate SQLSTATE codes, so ...
func DateTimeParseError(dterr int, extra *DateTimeErrorExtra, str, datatype string) *pgerr.Error {
	switch dterr {
	case DtErrFieldOverflow:
		return pgerr.New(pgerr.DatetimeFieldOverflow, "date/time field value out of range: \"%s\"", str)
	case DtErrMDFieldOverflow:
		// same as above, but add hint about DateStyle
		e := pgerr.New(pgerr.DatetimeFieldOverflow, "date/time field value out of range: \"%s\"", str)
		e.Hint = "Perhaps you need a different \"DateStyle\" setting."
		return e
	case DtErrIntervalOverflow:
		return pgerr.New(pgerr.IntervalFieldOverflow, "interval field value out of range: \"%s\"", str)
	case DtErrTZDispOverflow:
		return pgerr.New(pgerr.InvalidTimeZoneDisplacementValue, "time zone displacement out of range: \"%s\"", str)
	case DtErrBadTimezone:
		return pgerr.New(pgerr.InvalidParameterValue, "time zone \"%s\" not recognized", extra.Timezone)
	case DtErrBadZoneAbbrev:
		e := pgerr.New(pgerr.ConfigFileError, "time zone \"%s\" not recognized", extra.Timezone)
		e.Detail = "This time zone name appears in the configuration file for time zone abbreviation \"" + extra.Abbrev + "\"."
		return e
	}
	// DTERR_BAD_FORMAT and default
	return pgerr.New(pgerr.InvalidDatetimeFormat, "invalid input syntax for type %s: \"%s\"", datatype, str)
}
