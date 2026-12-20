package pgdt

// The token types, field masks and keyword table of datetime.c and datetime.h of PostgreSQL 18.7.

// The type of a token or a field: the "type" column of datetktbl and the base of the field masks
// (datetime.h:96-156). IGNORE_DTF and RESERV are never the value of a DTK_ code below, see the
// "undocumented assumptions" at datetime.h:169.
const (
	Reserv       = 0
	Month        = 1
	Year         = 2
	Day          = 3
	Julian       = 4
	TZ           = 5 // fixed-offset timezone abbreviation
	DTZ          = 6 // fixed-offset timezone abbrev, DST
	DynTZ        = 7 // dynamic timezone abbreviation
	IgnoreDTF    = 8
	AMPM         = 9
	Hour         = 10
	Minute       = 11
	Second       = 12
	Millisecond  = 13
	Microsecond  = 14
	DOY          = 15
	DOW          = 16
	Units        = 17
	ADBC         = 18
	Ago          = 19 // only for relative dates
	AbsBefore    = 20
	AbsAfter     = 21
	ISODate      = 22 // generic fields to help with parsing
	ISOTime      = 23
	Week         = 24 // only for parsing intervals
	Decade       = 25
	Century      = 26
	Millennium   = 27
	DTZMod       = 28 // "DST" as a separate word
	UnknownField = 31 // reserved for unrecognized string values
)

// Meridian and era (datetime.h:67-73).
const (
	AM   = 0
	PM   = 1
	HR24 = 2
	AD   = 0
	BC   = 1
)

// The field types that ParseDateTime assigns and the "value" column of datetktbl (datetime.h:158-205).
const (
	DtkNumber     = 0
	DtkString     = 1
	DtkDate       = 2
	DtkTime       = 3
	DtkTZ         = 4
	DtkAgo        = 5
	DtkSpecial    = 6
	DtkEarly      = 9
	DtkLate       = 10
	DtkEpoch      = 11
	DtkNow        = 12
	DtkYesterday  = 13
	DtkToday      = 14
	DtkTomorrow   = 15
	DtkZulu       = 16
	DtkDelta      = 17
	DtkSecond     = 18
	DtkMinute     = 19
	DtkHour       = 20
	DtkDay        = 21
	DtkWeek       = 22
	DtkMonth      = 23
	DtkQuarter    = 24
	DtkYear       = 25
	DtkDecade     = 26
	DtkCentury    = 27
	DtkMillennium = 28
	DtkMillisec   = 29
	DtkMicrosec   = 30
	DtkJulian     = 31
	DtkDOW        = 32
	DtkDOY        = 33
	DtkTZHour     = 34
	DtkTZMinute   = 35
	DtkISOYear    = 36
	DtkISODOW     = 37
)

// DtkM is DTK_M (datetime.h:213): the bit of a field type in a mask.
func DtkM(t int) int { return 1 << t }

// Masks of several fields (datetime.h:216-218).
var (
	DtkAllSecsM = DtkM(Second) | DtkM(Millisecond) | DtkM(Microsecond)
	DtkDateM    = DtkM(Year) | DtkM(Month) | DtkM(Day)
	DtkTimeM    = DtkM(Hour) | DtkM(Minute) | DtkAllSecsM
)

// IntervalMask is INTERVAL_MASK (timestamp.h:76): the bit of a field in the range of an interval.
func IntervalMask(b int) int { return 1 << b }

// Limits of a date string (datetime.h:226-232).
const (
	MaxDateLen    = 128
	MaxDateFields = 25
	TokMaxLen     = 10 // only this many chars are stored in datetktbl
)

// DateOrder is the field order of DateStyle (miscadmin.h:243-245).
const (
	DateOrderYMD = 0
	DateOrderDMY = 1
	DateOrderMDY = 2
)

// MaxTZDispHour is MAX_TZDISP_HOUR (timestamp.h:143).
const MaxTZDispHour = 15

// The error codes of the date and time input routines (datetime.h:247-253). A routine returns zero
// or a positive value on success; DateTimeParseError turns the others into errors.
const (
	DtErrBadFormat        = -1
	DtErrFieldOverflow    = -2
	DtErrMDFieldOverflow  = -3 // triggers hint about DateStyle
	DtErrIntervalOverflow = -4
	DtErrTZDispOverflow   = -5
	DtErrBadTimezone      = -6
	DtErrBadZoneAbbrev    = -7
)

// datetkn is one entry of a token table (datetime.h:234).
type datetkn struct {
	token string
	typ   int
	value int
}

// datetktbl holds the date/time keywords (datetime.c:84-182). It must be strictly ordered by
// token, for datebsearch. It has no TZ, DTZ or DYNTZ entries, those come from the abbreviation tables.
var datetktbl = []datetkn{
	{"+infinity", Reserv, DtkLate},  // same as "infinity"
	{"-infinity", Reserv, DtkEarly}, // "-infinity" reserved for "early time"
	{"ad", ADBC, AD},                // "ad" for years > 0
	{"allballs", Reserv, DtkZulu},   // 00:00:00
	{"am", AMPM, AM},
	{"apr", Month, 4},
	{"april", Month, 4},
	{"at", IgnoreDTF, 0}, // "at" (throwaway)
	{"aug", Month, 8},
	{"august", Month, 8},
	{"bc", ADBC, BC},     // "bc" for years <= 0
	{"d", Units, DtkDay}, // "day of month" for ISO input
	{"dec", Month, 12},
	{"december", Month, 12},
	{"dow", Units, DtkDOW}, // day of week
	{"doy", Units, DtkDOY}, // day of year
	{"dst", DTZMod, SecsPerHour},
	{"epoch", Reserv, DtkEpoch}, // "epoch" reserved for system epoch time
	{"feb", Month, 2},
	{"february", Month, 2},
	{"fri", DOW, 5},
	{"friday", DOW, 5},
	{"h", Units, DtkHour},          // "hour"
	{"infinity", Reserv, DtkLate},  // "infinity" reserved for "late time"
	{"isodow", Units, DtkISODOW},   // ISO day of week, Sunday == 7
	{"isoyear", Units, DtkISOYear}, // year in terms of the ISO week date
	{"j", Units, DtkJulian},
	{"jan", Month, 1},
	{"january", Month, 1},
	{"jd", Units, DtkJulian},
	{"jul", Month, 7},
	{"julian", Units, DtkJulian},
	{"july", Month, 7},
	{"jun", Month, 6},
	{"june", Month, 6},
	{"m", Units, DtkMonth}, // "month" for ISO input
	{"mar", Month, 3},
	{"march", Month, 3},
	{"may", Month, 5},
	{"mm", Units, DtkMinute}, // "minute" for ISO input
	{"mon", DOW, 1},
	{"monday", DOW, 1},
	{"nov", Month, 11},
	{"november", Month, 11},
	{"now", Reserv, DtkNow}, // current transaction time
	{"oct", Month, 10},
	{"october", Month, 10},
	{"on", IgnoreDTF, 0}, // "on" (throwaway)
	{"pm", AMPM, PM},
	{"s", Units, DtkSecond}, // "seconds" for ISO input
	{"sat", DOW, 6},
	{"saturday", DOW, 6},
	{"sep", Month, 9},
	{"sept", Month, 9},
	{"september", Month, 9},
	{"sun", DOW, 0},
	{"sunday", DOW, 0},
	{"t", ISOTime, DtkTime}, // filler for ISO time fields
	{"thu", DOW, 4},
	{"thur", DOW, 4},
	{"thurs", DOW, 4},
	{"thursday", DOW, 4},
	{"today", Reserv, DtkToday},       // midnight
	{"tomorrow", Reserv, DtkTomorrow}, // tomorrow midnight
	{"tue", DOW, 2},
	{"tues", DOW, 2},
	{"tuesday", DOW, 2},
	{"wed", DOW, 3},
	{"wednesday", DOW, 3},
	{"weds", DOW, 3},
	{"y", Units, DtkYear},               // "year" for ISO input
	{"yesterday", Reserv, DtkYesterday}, // yesterday midnight
}

// strncmp is the C function on strings that end at their length.
func strncmp(a, b string, n int) int {
	for i := 0; i < n; i++ {
		var ca, cb byte
		if i < len(a) {
			ca = a[i]
		}
		if i < len(b) {
			cb = b[i]
		}
		if ca != cb {
			return int(ca) - int(cb)
		}
		if ca == 0 {
			break
		}
	}
	return 0
}

// datebsearch is datebsearch (datetime.c:4275): binary search, from Knuth (6.2.1) Algorithm B, in a
// token table. It matches truncated tokens: only the first TokMaxLen characters are compared.
func datebsearch(key string, tbl []datetkn) *datetkn {
	base, last := 0, len(tbl)-1
	var k0 byte
	if len(key) > 0 {
		k0 = key[0]
	}
	for last >= base {
		position := base + (last-base)>>1
		// precheck the first character for a bit of extra speed
		result := int(k0) - int(tbl[position].token[0])
		if result == 0 {
			// use strncmp so that we match truncated tokens
			result = strncmp(key, tbl[position].token, TokMaxLen)
			if result == 0 {
				return &tbl[position]
			}
		}
		if result < 0 {
			last = position - 1
		} else {
			base = position + 1
		}
	}
	return nil
}
