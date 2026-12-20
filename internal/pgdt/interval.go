package pgdt

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The decoding and encoding of intervals, from datetime.c and timestamp.c of PostgreSQL 18.7.

// Interval is struct Interval (datatype/timestamp.h:47): the microseconds, days and months are kept apart, as
// the length of a day and of a month depends on the date they are added to. The infinite intervals
// hold the extreme value in every field (datatype/timestamp.h:175-195).
type Interval struct {
	Time  int64 // all time units other than days, months and years
	Day   int32 // days, after time for alignment
	Month int32 // months and years, after time for alignment
}

// IntervalNoBegin and IntervalNoEnd are INTERVAL_NOBEGIN and INTERVAL_NOEND (datatype/timestamp.h:175, 185).
var (
	IntervalNoBegin = Interval{Time: math.MinInt64, Day: math.MinInt32, Month: math.MinInt32}
	IntervalNoEnd   = Interval{Time: math.MaxInt64, Day: math.MaxInt32, Month: math.MaxInt32}
)

// IsNoBegin is INTERVAL_IS_NOBEGIN (datatype/timestamp.h:182).
func (i Interval) IsNoBegin() bool { return i == IntervalNoBegin }

// IsNoEnd is INTERVAL_IS_NOEND (datatype/timestamp.h:192).
func (i Interval) IsNoEnd() bool { return i == IntervalNoEnd }

// NotFinite is INTERVAL_NOT_FINITE (datatype/timestamp.h:195).
func (i Interval) NotFinite() bool { return i.IsNoBegin() || i.IsNoEnd() }

// The output styles of IntervalStyle (miscadmin.h:257-260).
const (
	IntstylePostgres        = 0
	IntstylePostgresVerbose = 1
	IntstyleSQLStandard     = 2
	IntstyleISO8601         = 3
)

// IntervalStyleOf reads the style out of the value of the IntervalStyle setting. An unknown value is
// "postgres".
func IntervalStyleOf(s string) int {
	switch s {
	case "postgres_verbose":
		return IntstylePostgresVerbose
	case "sql_standard":
		return IntstyleSQLStandard
	case "iso_8601":
		return IntstyleISO8601
	}
	return IntstylePostgres
}

// The precision bits of the typmod of an interval (utils/timestamp.h:76-82): the range, a bitmap of the
// fields, is in the high 16 bits and the precision in the low 16 bits. IntervalFullRange is in decode.go.
// daysPerMonth is DAYS_PER_MONTH (datatype/timestamp.h:116).
const (
	IntervalFullPrecision = 0xFFFF
	MaxIntervalPrecision  = 6
	daysPerMonth          = 30
)

// IntervalRange is INTERVAL_RANGE (utils/timestamp.h:82).
func IntervalRange(typmod int32) int { return int(typmod>>16) & IntervalFullRange }

// IntervalPrecision is INTERVAL_PRECISION (utils/timestamp.h:81).
func IntervalPrecision(typmod int32) int { return int(typmod) & IntervalFullPrecision }

// deltatktbl holds the keywords for time units (datetime.c:187). It must be strictly ordered by token,
// for datebsearch. The tokens "microsecon" and "millisecon" are truncated to TokMaxLen on purpose.
var deltatktbl = []datetkn{
	{"@", IgnoreDTF, 0},         // postgres relative prefix
	{"ago", Ago, 0},             // "ago" indicates negative time offset
	{"c", Units, DtkCentury},    // "century" relative
	{"cent", Units, DtkCentury}, // "century" relative
	{"centuries", Units, DtkCentury},
	{"century", Units, DtkCentury},
	{"d", Units, DtkDay}, // "day" relative
	{"day", Units, DtkDay},
	{"days", Units, DtkDay},
	{"dec", Units, DtkDecade}, // "decade" relative
	{"decade", Units, DtkDecade},
	{"decades", Units, DtkDecade},
	{"decs", Units, DtkDecade},
	{"h", Units, DtkHour}, // "hour" relative
	{"hour", Units, DtkHour},
	{"hours", Units, DtkHour},
	{"hr", Units, DtkHour},
	{"hrs", Units, DtkHour},
	{"m", Units, DtkMinute},              // "minute" relative
	{"microsecon", Units, DtkMicrosec},   // "microsecond" relative
	{"mil", Units, DtkMillennium},        // "millennium" relative
	{"millennia", Units, DtkMillennium},  // "millennia" relative
	{"millennium", Units, DtkMillennium}, // "millennium" relative
	{"millisecon", Units, DtkMillisec},   // relative
	{"mils", Units, DtkMillennium},       // "millennia" relative
	{"min", Units, DtkMinute},            // "minute" relative
	{"mins", Units, DtkMinute},           // "minutes" relative
	{"minute", Units, DtkMinute},         // "minute" relative
	{"minutes", Units, DtkMinute},        // "minutes" relative
	{"mon", Units, DtkMonth},             // "months" relative
	{"mons", Units, DtkMonth},            // "months" relative
	{"month", Units, DtkMonth},           // "month" relative
	{"months", Units, DtkMonth},
	{"ms", Units, DtkMillisec},
	{"msec", Units, DtkMillisec},
	{"msecond", Units, DtkMillisec},
	{"mseconds", Units, DtkMillisec},
	{"msecs", Units, DtkMillisec},
	{"qtr", Units, DtkQuarter},     // "quarter" relative
	{"quarter", Units, DtkQuarter}, // "quarter" relative
	{"s", Units, DtkSecond},
	{"sec", Units, DtkSecond},
	{"second", Units, DtkSecond},
	{"seconds", Units, DtkSecond},
	{"secs", Units, DtkSecond},
	{"timezone", Units, DtkTZ},         // "timezone" time offset
	{"timezone_h", Units, DtkTZHour},   // timezone hour units
	{"timezone_m", Units, DtkTZMinute}, // timezone minutes units
	{"us", Units, DtkMicrosec},         // "microsecond" relative
	{"usec", Units, DtkMicrosec},       // "microsecond" relative
	{"usecond", Units, DtkMicrosec},    // "microsecond" relative
	{"useconds", Units, DtkMicrosec},   // "microseconds" relative
	{"usecs", Units, DtkMicrosec},      // "microseconds" relative
	{"w", Units, DtkWeek},              // "week" relative
	{"week", Units, DtkWeek},           // "week" relative
	{"weeks", Units, DtkWeek},          // "weeks" relative
	{"y", Units, DtkYear},              // "year" relative
	{"year", Units, DtkYear},           // "year" relative
	{"years", Units, DtkYear},          // "years" relative
	{"yr", Units, DtkYear},             // "year" relative
	{"yrs", Units, DtkYear},            // "years" relative
}

// DecodeUnits is DecodeUnits (datetime.c:4169): it looks a lower-case token up in deltatktbl, which
// holds the keywords of time interval units. C keeps a cache of the last token per field; the result
// is the same without it.
func DecodeUnits(lowtoken string) (typ, val int) {
	tp := datebsearch(lowtoken, deltatktbl)
	if tp == nil {
		return UnknownField, 0
	}
	return tp.typ, tp.value
}

// ItmIn is struct pg_itm_in (datatype/timestamp.h:82): an interval as it is decoded, with the fields of the
// months, days and microseconds apart and with the overflow of each field checked.
type ItmIn struct {
	Usec int64
	Mday int32
	Mon  int32
	Year int32
}

func addOverflow64(a, b int64) (int64, bool) {
	s := a + b
	return s, (a >= 0) == (b >= 0) && (s >= 0) != (a >= 0)
}

func subOverflow64(a, b int64) (int64, bool) {
	d := a - b
	return d, (a >= 0) != (b >= 0) && (d >= 0) != (a >= 0)
}

func mulOverflow64(a, b int64) (int64, bool) {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	// The high word of the signed product is hi - (a < 0 ? b : 0) - (b < 0 ? a : 0).
	shi := int64(hi)
	if a < 0 {
		shi -= b
	}
	if b < 0 {
		shi -= a
	}
	p := int64(lo)
	return p, !(shi == 0 && p >= 0 || shi == -1 && p < 0)
}

func addOverflow32(a, b int32) (int32, bool) {
	s := int64(a) + int64(b)
	return int32(s), s != int64(int32(s))
}

func mulOverflow32(a, b int32) (int32, bool) {
	p := int64(a) * int64(b)
	return int32(p), p != int64(int32(p))
}

// multiplyAdd is int64_multiply_add (datetime.c:532): val * multiplier added to *sum. It returns false on
// overflow.
func multiplyAdd(val, multiplier int64, sum *int64) bool {
	product, ovf := mulOverflow64(val, multiplier)
	if ovf {
		return false
	}
	s, ovf := addOverflow64(*sum, product)
	*sum = s
	return !ovf
}

// adjustFractMicroseconds is AdjustFractMicroseconds (datetime.c:547): frac, of abs value less than 1,
// multiplied by scale and added to Usec. It returns false if itm overflows.
func (itm *ItmIn) adjustFractMicroseconds(frac float64, scale int64) bool {
	// Fast path for common case
	if frac == 0 {
		return true
	}
	frac *= float64(scale)
	usec := int64(frac)

	// Round off any fractional microsecond
	frac -= float64(usec)
	if frac > 0.5 {
		usec++
	} else if frac < -0.5 {
		usec--
	}
	s, ovf := addOverflow64(itm.Usec, usec)
	itm.Usec = s
	return !ovf
}

// adjustFractDays is AdjustFractDays (datetime.c:579): frac multiplied by scale, the integral part of
// the result added to Mday and the fractional part to Usec.
func (itm *ItmIn) adjustFractDays(frac float64, scale int) bool {
	if frac == 0 {
		return true
	}
	frac *= float64(scale)
	extraDays := int32(frac)

	// ... but this could overflow, if tm_mday is already nonzero
	d, ovf := addOverflow32(itm.Mday, extraDays)
	itm.Mday = d
	if ovf {
		return false
	}
	// Handle any fractional day
	frac -= float64(extraDays)
	return itm.adjustFractMicroseconds(frac, UsecsPerDay)
}

// adjustFractYears is AdjustFractYears (datetime.c:611): frac multiplied by scale, in years, scaled up
// to months and rounded to a whole number that is added to Mon.
func (itm *ItmIn) adjustFractYears(frac float64, scale int) bool {
	extraMonths := int32(math.RoundToEven(frac * float64(scale) * MonthsPerYear))
	m, ovf := addOverflow32(itm.Mon, extraMonths)
	itm.Mon = m
	return !ovf
}

// adjustMicroseconds is AdjustMicroseconds (datetime.c:628): (val + fval) * scale added to Usec.
func (itm *ItmIn) adjustMicroseconds(val int64, fval float64, scale int64) bool {
	// Handle the integer part
	if !multiplyAdd(val, scale, &itm.Usec) {
		return false
	}
	// Handle the float part
	return itm.adjustFractMicroseconds(fval, scale)
}

// adjustDays is AdjustDays (datetime.c:643): val multiplied by scale added to Mday.
func (itm *ItmIn) adjustDays(val int64, scale int32) bool {
	if val < math.MinInt32 || val > math.MaxInt32 {
		return false
	}
	days, ovf := mulOverflow32(int32(val), scale)
	if ovf {
		return false
	}
	d, ovf := addOverflow32(itm.Mday, days)
	itm.Mday = d
	return !ovf
}

// adjustMonths is AdjustMonths (datetime.c:659): val, always in months already, added to Mon.
func (itm *ItmIn) adjustMonths(val int64) bool {
	if val < math.MinInt32 || val > math.MaxInt32 {
		return false
	}
	m, ovf := addOverflow32(itm.Mon, int32(val))
	itm.Mon = m
	return !ovf
}

// adjustYears is AdjustYears (datetime.c:671): val multiplied by scale added to Year.
func (itm *ItmIn) adjustYears(val int64, scale int32) bool {
	if val < math.MinInt32 || val > math.MaxInt32 {
		return false
	}
	years, ovf := mulOverflow32(int32(val), scale)
	if ovf {
		return false
	}
	y, ovf := addOverflow32(itm.Year, years)
	itm.Year = y
	return !ovf
}

// decodeTimeForInterval is DecodeTimeForInterval (datetime.c:2754): DecodeTimeCommon with the result in
// itm.Usec, which it sets, it does not add to it.
func decodeTimeForInterval(str string, fmask, rng int, itm *ItmIn) (tmask, dterr int) {
	tmask, t, dterr := DecodeTimeCommon(str, fmask, rng)
	if dterr != 0 {
		return tmask, dterr
	}
	itm.Usec = t.Usec
	if !multiplyAdd(t.Hour, UsecsPerHour, &itm.Usec) ||
		!multiplyAdd(int64(t.Min), UsecsPerMinute, &itm.Usec) ||
		!multiplyAdd(int64(t.Sec), UsecsPerSec, &itm.Usec) {
		return tmask, DtErrFieldOverflow
	}
	return tmask, 0
}

// DecodeInterval is DecodeInterval (datetime.c:3486): it interprets the fields of ParseDateTime as a
// general time interval. It returns dterr 0 if successful, a DTERR code if bogus input is detected.
// dtype is DtkDelta, or DtkLate or DtkEarly for the infinite intervals, for which itm is not defined.
// rng is the range of the typmod, IntervalFullRange for none, and style the IntervalStyle.
//
// It allows the "date" field DtkDate, since this could be just an unsigned floating point number, and
// an ISO-style time span, with implicit units on the number of days preceding an hh:mm:ss field.
func DecodeInterval(field []string, ftype []int, rng, style int) (dtype int, itm ItmIn, dterr int) {
	var (
		forceNegative  bool
		isBefore       bool
		parsingUnitVal bool
		fmask, tmask   int
		uval           int
		val            int64
		fval           float64
	)
	nf := len(field)
	dtype = DtkDelta
	typ := IgnoreDTF

	// The SQL standard defines the interval literal '-1 1:00:00' to mean "negative 1 days and negative 1
	// hours", while Postgres traditionally treats this as meaning "negative 1 days and positive 1
	// hours". In SQL_STANDARD intervalstyle, we apply the leading sign to all fields if there are no
	// other explicit signs.
	//
	// We leave the signs alone if there are additional explicit signs. This protects us against
	// misinterpreting postgres-style dump output, since the postgres-style output code has always put
	// an explicit sign on all fields following a negative field. But note that SQL-spec output is
	// ambiguous and can be misinterpreted on load! (So it's best practice to dump in postgres style,
	// not SQL style.)
	if style == IntstyleSQLStandard && nf > 0 && field[0][0] == '-' {
		forceNegative = true
		// Check for additional explicit signs
		for i := 1; i < nf; i++ {
			if field[i][0] == '-' || field[i][0] == '+' {
				forceNegative = false
				break
			}
		}
	}

	// read through list backwards to pick up units before values
	for i := nf - 1; i >= 0; i-- {
		switch ftype[i] {
		case DtkTime:
			tmask, dterr = decodeTimeForInterval(field[i], fmask, rng, &itm)
			if dterr != 0 {
				return dtype, itm, dterr
			}
			if forceNegative && itm.Usec > 0 {
				itm.Usec = -itm.Usec
			}
			typ = DtkDay
			parsingUnitVal = false

		case DtkTZ, DtkDate, DtkNumber:
			if ftype[i] == DtkTZ {
				// Timezone means a token with a leading sign character and at least one digit; there
				// could be ':', '.', '-' embedded in it as well.
				//
				// Check for signed hh:mm or hh:mm:ss. If so, process exactly like DtkTime case above,
				// plus handling the sign.
				if strings.IndexByte(field[i][1:], ':') >= 0 {
					if m, e := decodeTimeForInterval(field[i][1:], fmask, rng, &itm); e == 0 {
						tmask = m
						if field[i][0] == '-' {
							// flip the sign on time field
							if itm.Usec == math.MinInt64 {
								return dtype, itm, DtErrFieldOverflow
							}
							itm.Usec = -itm.Usec
						}
						if forceNegative && itm.Usec > 0 {
							itm.Usec = -itm.Usec
						}
						// Set the next type to be a day, if units are not specified. This handles the
						// case of '1 +02:03' since we are reading right to left.
						typ = DtkDay
						parsingUnitVal = false
						break
					}
				}
				// Otherwise, fall through to DtkNumber case, which can handle signed float numbers and
				// signed year-month values.
			}

			if typ == IgnoreDTF {
				// use typmod to decide what rightmost field is
				switch rng {
				case IntervalMask(Year):
					typ = DtkYear
				case IntervalMask(Month), IntervalMask(Year) | IntervalMask(Month):
					typ = DtkMonth
				case IntervalMask(Day):
					typ = DtkDay
				case IntervalMask(Hour), IntervalMask(Day) | IntervalMask(Hour):
					typ = DtkHour
				case IntervalMask(Minute), IntervalMask(Hour) | IntervalMask(Minute),
					IntervalMask(Day) | IntervalMask(Hour) | IntervalMask(Minute):
					typ = DtkMinute
				default: // the ranges that end in SECOND, and the others
					typ = DtkSecond
				}
			}

			v, n, erange := strtol(field[i])
			if erange {
				return dtype, itm, DtErrFieldOverflow
			}
			val = v
			cp := field[i][n:]

			switch {
			case cp != "" && cp[0] == '-':
				// SQL "years-months" syntax
				val2, n2, erange := strtoint(cp[1:])
				if erange || val2 < 0 || val2 >= MonthsPerYear {
					return dtype, itm, DtErrFieldOverflow
				}
				if cp[1+n2:] != "" {
					return dtype, itm, DtErrBadFormat
				}
				typ = DtkMonth
				if field[i][0] == '-' {
					val2 = -val2
				}
				var ovf bool
				if val, ovf = mulOverflow64(val, MonthsPerYear); ovf {
					return dtype, itm, DtErrFieldOverflow
				}
				if val, ovf = addOverflow64(val, int64(val2)); ovf {
					return dtype, itm, DtErrFieldOverflow
				}
				fval = 0
			case cp != "" && cp[0] == '.':
				fval, dterr = ParseFraction(cp)
				if dterr != 0 {
					return dtype, itm, dterr
				}
				if field[i][0] == '-' {
					fval = -fval
				}
			case cp == "":
				fval = 0
			default:
				return dtype, itm, DtErrBadFormat
			}

			tmask = 0 // DTK_M(type)

			if forceNegative {
				// val and fval should be of same sign, but test anyway
				if val > 0 {
					val = -val
				}
				if fval > 0 {
					fval = -fval
				}
			}

			switch typ {
			case DtkMicrosec:
				if !itm.adjustMicroseconds(val, fval, 1) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Microsecond)
			case DtkMillisec:
				if !itm.adjustMicroseconds(val, fval, 1000) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Millisecond)
			case DtkSecond:
				if !itm.adjustMicroseconds(val, fval, UsecsPerSec) {
					return dtype, itm, DtErrFieldOverflow
				}
				// If any subseconds were specified, consider this microsecond and millisecond input
				// as well.
				if fval == 0 {
					tmask = DtkM(Second)
				} else {
					tmask = DtkAllSecsM
				}
			case DtkMinute:
				if !itm.adjustMicroseconds(val, fval, UsecsPerMinute) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Minute)
			case DtkHour:
				if !itm.adjustMicroseconds(val, fval, UsecsPerHour) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Hour)
				typ = DtkDay // set for next field
			case DtkDay:
				if !itm.adjustDays(val, 1) || !itm.adjustFractMicroseconds(fval, UsecsPerDay) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Day)
			case DtkWeek:
				if !itm.adjustDays(val, 7) || !itm.adjustFractDays(fval, 7) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Week)
			case DtkMonth:
				if !itm.adjustMonths(val) || !itm.adjustFractDays(fval, daysPerMonth) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Month)
			case DtkYear:
				if !itm.adjustYears(val, 1) || !itm.adjustFractYears(fval, 1) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Year)
			case DtkDecade:
				if !itm.adjustYears(val, 10) || !itm.adjustFractYears(fval, 10) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Decade)
			case DtkCentury:
				if !itm.adjustYears(val, 100) || !itm.adjustFractYears(fval, 100) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Century)
			case DtkMillennium:
				if !itm.adjustYears(val, 1000) || !itm.adjustFractYears(fval, 1000) {
					return dtype, itm, DtErrFieldOverflow
				}
				tmask = DtkM(Millennium)
			default:
				return dtype, itm, DtErrBadFormat
			}
			parsingUnitVal = false

		case DtkString, DtkSpecial:
			// reject consecutive unhandled units
			if parsingUnitVal {
				return dtype, itm, DtErrBadFormat
			}
			typ, uval = DecodeUnits(field[i])
			if typ == UnknownField {
				typ, uval = DecodeSpecial(field[i])
			}
			if typ == IgnoreDTF {
				continue
			}

			tmask = 0 // DTK_M(type)
			switch typ {
			case Units:
				typ = uval
				parsingUnitVal = true
			case Ago:
				// "ago" is only allowed to appear at the end of the interval.
				if i != nf-1 {
					return dtype, itm, DtErrBadFormat
				}
				isBefore = true
				typ = uval
			case Reserv:
				tmask = DtkDateM | DtkTimeM
				// Only reserved words corresponding to infinite intervals are accepted.
				if uval != DtkLate && uval != DtkEarly {
					return dtype, itm, DtErrBadFormat
				}
				// Infinity cannot be followed by anything else. We could allow "ago" to reverse the
				// sign of infinity but using signed infinity is more intuitive.
				if i != nf-1 {
					return dtype, itm, DtErrBadFormat
				}
				dtype = uval
			default:
				return dtype, itm, DtErrBadFormat
			}

		default:
			return dtype, itm, DtErrBadFormat
		}

		if tmask&fmask != 0 {
			return dtype, itm, DtErrBadFormat
		}
		fmask |= tmask
	}

	// ensure that at least one time field has been found
	if fmask == 0 {
		return dtype, itm, DtErrBadFormat
	}

	// reject if unit appeared and was never handled
	if parsingUnitVal {
		return dtype, itm, DtErrBadFormat
	}

	// finally, AGO negates everything
	if isBefore {
		if itm.Usec == math.MinInt64 || itm.Mday == math.MinInt32 || itm.Mon == math.MinInt32 || itm.Year == math.MinInt32 {
			return dtype, itm, DtErrFieldOverflow
		}
		itm.Usec, itm.Mday, itm.Mon, itm.Year = -itm.Usec, -itm.Mday, -itm.Mon, -itm.Year
	}
	return dtype, itm, 0
}

// strtod is the C function on a string that ends at its length, with the glibc rules: white space, a
// sign, then a decimal number with an optional exponent, a hexadecimal number with an optional binary
// exponent, "inf", "infinity" or "nan". n is the number of bytes used, which is 0 if there is no number.
// erange is set when the result overflows, and when it underflows: it is 0 for a number other than 0, or
// it is a subnormal that is not exact.
func strtod(s string) (val float64, n int, erange bool) {
	i := 0
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	sign := 1.0
	if i > start && s[start] == '-' {
		sign = -1
	}
	// Only a prefix is looked at: the input can be long, and strtod runs once per number.
	rest := s[i:min(len(s), i+8)]
	hasPrefix := func(p string) bool { return len(rest) >= len(p) && strings.EqualFold(rest[:len(p)], p) }
	switch {
	case hasPrefix("infinity"):
		return sign * math.Inf(1), i + 8, false
	case hasPrefix("inf"):
		return sign * math.Inf(1), i + 3, false
	case hasPrefix("nan"):
		j := i + 3
		if j < len(s) && s[j] == '(' {
			k := j + 1
			for k < len(s) && (isAlnum(s[k]) || s[k] == '_') {
				k++
			}
			if k < len(s) && s[k] == ')' {
				j = k + 1
			}
		}
		return math.NaN(), j, false
	}
	hex := len(rest) > 2 && rest[0] == '0' && pgTolower(rest[1]) == 'x' && (isHexDigit(rest[2]) || rest[2] == '.' && len(rest) > 3 && isHexDigit(rest[3]))
	digit := isDigit
	if hex {
		i += 2
		digit = isHexDigit
	}
	mant := i
	for i < len(s) && digit(s[i]) {
		i++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && digit(s[i]) {
			i++
		}
	}
	if i == mant || i == mant+1 && s[mant] == '.' {
		return 0, 0, false
	}
	mantEnd := i
	exp, expLetter := "", byte('e')
	if hex {
		expLetter = 'p'
	}
	if i < len(s) && pgTolower(s[i]) == expLetter {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && isDigit(s[j]) {
			for j < len(s) && isDigit(s[j]) {
				j++
			}
			exp = s[i+1 : j]
			i = j
		}
	}
	text := s[mant:mantEnd]
	switch {
	case hex && exp == "":
		text = "0x" + text + "p0"
	case hex:
		text = "0x" + text + "p" + exp
	case exp != "":
		text += "e" + exp
	}
	v, err := strconv.ParseFloat(text, 64)
	switch {
	case err != nil:
		// Only a range error is possible: the text is well-formed.
		erange = true
	case v == 0:
		// an underflow, unless the number is zero
		erange = strings.Trim(s[mant:mantEnd], "0.") != ""
	case v < 0x1p-1022:
		// a subnormal result is an underflow, unless it is exact
		erange = !subnormalIsExact(s[mant:mantEnd], exp, hex, v)
	}
	return sign * v, i, erange
}

// subnormalIsExact says whether the number with the mantissa digits mant (with a point, maybe), the
// exponent text exp (with its sign, or "") and the base 16 if hex, is exactly the subnormal v. The
// mantissa is reduced to its significant digits first: an exact subnormal has at most 767 of them
// (16 in base 16), and big.Rat fails on a decimal exponent over 1e6, so a longer one is inexact
// without the test.
func subnormalIsExact(mant, exp string, hex bool, v float64) bool {
	maxDigits, bitsPerDigit := 767, 1
	if hex {
		maxDigits, bitsPerDigit = 16, 4
	}
	fracDigits := 0
	if point := strings.IndexByte(mant, '.'); point >= 0 {
		fracDigits = len(mant) - point - 1
		mant = mant[:point] + mant[point+1:]
	}
	mant = strings.TrimLeft(mant, "0")
	trimmed := strings.TrimRight(mant, "0")
	if len(trimmed) > maxDigits {
		return false
	}
	// value = trimmed * base^shift * (10 or 2)^e, where the zeros cut off at the end count in the shift
	shift := len(mant) - len(trimmed) - fracDigits
	e := 0
	if exp != "" {
		var err error
		if e, err = strconv.Atoi(exp); err != nil {
			return false
		}
	}
	text := trimmed + "e" + strconv.Itoa(e+shift)
	if hex {
		text = "0x" + trimmed + "p" + strconv.Itoa(e+shift*bitsPerDigit)
	}
	exact, ok := new(big.Rat).SetString(text)
	return ok && exact.Cmp(new(big.Rat).SetFloat64(v)) == 0
}

func isHexDigit(c byte) bool { return isDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }

// parseISO8601Number is ParseISO8601Number (datetime.c:3882): a decimal value at the start of str, as
// the integer part, truncated towards zero, and the fractional part, which has abs value less than 1;
// n is the number of bytes it takes. It returns dterr 0 or a DTERR code.
//
// Historically this has accepted anything that strtod would take, notably including "e" notation, so it
// still does. Values with abs above 1.0e15 are rejected, so that any accepted value has an exact integer
// part.
func parseISO8601Number(str string) (n int, ipart int64, fpart float64, dterr int) {
	if str == "" || !(isDigit(str[0]) || str[0] == '-' || str[0] == '.') {
		return 0, 0, 0, DtErrBadFormat
	}
	val, n, erange := strtod(str)
	// did we not see anything that looks like a double?
	if n == 0 || erange {
		return 0, 0, 0, DtErrBadFormat
	}
	// watch out for overflow, including infinities; reject NaN too
	if math.IsNaN(val) || val < -1.0e15 || val > 1.0e15 {
		return n, 0, 0, DtErrFieldOverflow
	}
	// be very sure we truncate towards zero (cf dtrunc())
	if val >= 0 {
		ipart = int64(math.Floor(val))
	} else {
		ipart = int64(-math.Floor(-val))
	}
	fpart = val - float64(ipart)
	return n, ipart, fpart, 0
}

// iso8601IntegerWidth is ISO8601IntegerWidth (datetime.c:3924): the number of integral digits in a valid
// ISO 8601 number field, ignoring the sign and any fraction part.
func iso8601IntegerWidth(fieldstart string) int {
	// We might have had a leading '-'
	fieldstart = strings.TrimPrefix(fieldstart, "-")
	n := 0
	for n < len(fieldstart) && isDigit(fieldstart[n]) {
		n++
	}
	return n
}

// DecodeISO8601Interval is DecodeISO8601Interval (datetime.c:3951): it decodes an ISO 8601 time interval
// of the "format with designators" (section 4.4.3.2) or "alternative format" (section 4.4.3.3).
// Examples: P1D for 1 day, PT1H for 1 hour, P2Y6M7DT1H30M for 2 years, 6 months, 7 days 1 hour 30 min,
// P0002-06-07T01:30:00 the same value in alternative format.
//
// It returns dterr 0 if successful, a DTERR code if bogus input is detected. The error code is
// DtErrBadFormat if the input does not look like ISO 8601, otherwise this could cause unexpected error
// messages. dtype is always DtkDelta.
//
// A couple exceptions from the spec: a week field ('W') may coexist with other units, and decimals are
// allowed in fields other than the least significant unit.
func DecodeISO8601Interval(str string) (dtype int, itm ItmIn, dterr int) {
	dtype = DtkDelta
	datepart, havefield := true, false

	if len(str) < 2 || str[0] != 'P' {
		return dtype, itm, DtErrBadFormat
	}
	s := str[1:]
	// at is the byte at the position, or the NUL of C beyond the end.
	at := func(p int) byte {
		if p < len(s) {
			return s[p]
		}
		return 0
	}
	p := 0
	// number parses a number at p and moves p after it.
	number := func() (val int64, fval float64, dterr int) {
		var n int
		n, val, fval, dterr = parseISO8601Number(s[min(p, len(s)):])
		p += n
		return
	}

	for p < len(s) {
		if s[p] == 'T' { // T indicates the beginning of the time part
			datepart, havefield = false, false
			p++
			continue
		}

		fieldstart := s[p:]
		val, fval, dterr := number()
		if dterr != 0 {
			return dtype, itm, dterr
		}

		// Note: we could step off the end of the string here. Code below *must* exit the loop if
		// unit == '\0'.
		unit := at(p)
		p++

		if datepart {
			switch unit { // before T: Y M W D
			case 'Y':
				if !itm.adjustYears(val, 1) || !itm.adjustFractYears(fval, 1) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 'M':
				if !itm.adjustMonths(val) || !itm.adjustFractDays(fval, daysPerMonth) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 'W':
				if !itm.adjustDays(val, 7) || !itm.adjustFractDays(fval, 7) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 'D':
				if !itm.adjustDays(val, 1) || !itm.adjustFractMicroseconds(fval, UsecsPerDay) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 'T', 0, '-':
				// 'T' and '\0' are ISO 8601 4.4.3.3 Alternative Format / Basic: the date as yyyymmdd.
				// Else (and for '-') they are the extended alternative format.
				if unit != '-' && iso8601IntegerWidth(fieldstart) == 8 && !havefield {
					if !itm.adjustYears(val/10000, 1) ||
						!itm.adjustMonths((val/100)%100) ||
						!itm.adjustDays(val%100, 1) ||
						!itm.adjustFractMicroseconds(fval, UsecsPerDay) {
						return dtype, itm, DtErrFieldOverflow
					}
					if unit == 0 {
						return dtype, itm, 0
					}
					datepart, havefield = false, false
					continue
				}
				if havefield {
					return dtype, itm, DtErrBadFormat
				}
				if !itm.adjustYears(val, 1) || !itm.adjustFractYears(fval, 1) {
					return dtype, itm, DtErrFieldOverflow
				}
				if unit == 0 {
					return dtype, itm, 0
				}
				if unit == 'T' {
					datepart, havefield = false, false
					continue
				}

				val, fval, dterr = number()
				if dterr != 0 {
					return dtype, itm, dterr
				}
				if !itm.adjustMonths(val) || !itm.adjustFractDays(fval, daysPerMonth) {
					return dtype, itm, DtErrFieldOverflow
				}
				if at(p) == 0 {
					return dtype, itm, 0
				}
				if at(p) == 'T' {
					datepart, havefield = false, false
					continue
				}
				if at(p) != '-' {
					return dtype, itm, DtErrBadFormat
				}
				p++

				val, fval, dterr = number()
				if dterr != 0 {
					return dtype, itm, dterr
				}
				if !itm.adjustDays(val, 1) || !itm.adjustFractMicroseconds(fval, UsecsPerDay) {
					return dtype, itm, DtErrFieldOverflow
				}
				if at(p) == 0 {
					return dtype, itm, 0
				}
				if at(p) == 'T' {
					datepart, havefield = false, false
					continue
				}
				return dtype, itm, DtErrBadFormat
			default:
				// not a valid date unit suffix
				return dtype, itm, DtErrBadFormat
			}
		} else {
			switch unit { // after T: H M S
			case 'H':
				if !itm.adjustMicroseconds(val, fval, UsecsPerHour) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 'M':
				if !itm.adjustMicroseconds(val, fval, UsecsPerMinute) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 'S':
				if !itm.adjustMicroseconds(val, fval, UsecsPerSec) {
					return dtype, itm, DtErrFieldOverflow
				}
			case 0, ':':
				// '\0' is ISO 8601 4.4.3.3 Alternative Format: the time as hhmmss. Else (and for ':')
				// it is the extended alternative format.
				if unit == 0 && iso8601IntegerWidth(fieldstart) == 6 && !havefield {
					if !itm.adjustMicroseconds(val/10000, 0, UsecsPerHour) ||
						!itm.adjustMicroseconds((val/100)%100, 0, UsecsPerMinute) ||
						!itm.adjustMicroseconds(val%100, 0, UsecsPerSec) ||
						!itm.adjustFractMicroseconds(fval, 1) {
						return dtype, itm, DtErrFieldOverflow
					}
					return dtype, itm, 0
				}
				if havefield {
					return dtype, itm, DtErrBadFormat
				}
				if !itm.adjustMicroseconds(val, fval, UsecsPerHour) {
					return dtype, itm, DtErrFieldOverflow
				}
				if unit == 0 {
					return dtype, itm, 0
				}

				val, fval, dterr = number()
				if dterr != 0 {
					return dtype, itm, dterr
				}
				if !itm.adjustMicroseconds(val, fval, UsecsPerMinute) {
					return dtype, itm, DtErrFieldOverflow
				}
				if at(p) == 0 {
					return dtype, itm, 0
				}
				if at(p) != ':' {
					return dtype, itm, DtErrBadFormat
				}
				p++

				val, fval, dterr = number()
				if dterr != 0 {
					return dtype, itm, dterr
				}
				if !itm.adjustMicroseconds(val, fval, UsecsPerSec) {
					return dtype, itm, DtErrFieldOverflow
				}
				if at(p) == 0 {
					return dtype, itm, 0
				}
				return dtype, itm, DtErrBadFormat
			default:
				// not a valid time unit suffix
				return dtype, itm, DtErrBadFormat
			}
		}
		havefield = true
	}
	return dtype, itm, 0
}

// Interval2Itm is interval2itm (timestamp.c:2051): an Interval as a pg_itm. Overflow is not possible,
// because the fields of pg_itm are wide enough for all possible conversion results.
func Interval2Itm(span Interval) Itm {
	var itm Itm
	itm.Year = int(span.Month / MonthsPerYear)
	itm.Mon = int(span.Month % MonthsPerYear)
	itm.Mday = int(span.Day)
	time := span.Time

	tfrac := time / UsecsPerHour
	time -= tfrac * UsecsPerHour
	itm.Hour = tfrac
	tfrac = time / UsecsPerMinute
	time -= tfrac * UsecsPerMinute
	itm.Min = int(tfrac)
	tfrac = time / UsecsPerSec
	time -= tfrac * UsecsPerSec
	itm.Sec = int(tfrac)
	itm.Usec = time
	return itm
}

// Itm2Interval is itm2interval (timestamp.c:2081): a pg_itm as an Interval. ok is false on overflow.
//
// This is for use in computations expected to produce finite results. Any inputs that lead to infinite
// results are treated as overflows.
func Itm2Interval(itm *Itm) (span Interval, ok bool) {
	totalMonths := int64(itm.Year)*MonthsPerYear + int64(itm.Mon)
	if totalMonths > math.MaxInt32 || totalMonths < math.MinInt32 {
		return span, false
	}
	span.Month = int32(totalMonths)
	span.Day = int32(itm.Mday)
	var ovf bool
	if span.Time, ovf = mulOverflow64(itm.Hour, UsecsPerHour); ovf {
		return span, false
	}
	// tm_min, tm_sec are 32 bits in C, so their products can't overflow there; here they are wider
	if int(int32(itm.Min)) != itm.Min || int(int32(itm.Sec)) != itm.Sec {
		return span, false
	}
	if span.Time, ovf = addOverflow64(span.Time, int64(itm.Min)*UsecsPerMinute); ovf {
		return span, false
	}
	if span.Time, ovf = addOverflow64(span.Time, int64(itm.Sec)*UsecsPerSec); ovf {
		return span, false
	}
	if span.Time, ovf = addOverflow64(span.Time, itm.Usec); ovf {
		return span, false
	}
	if span.NotFinite() {
		return span, false
	}
	return span, true
}

// Itmin2Interval is itmin2interval (timestamp.c:2119): a pg_itm_in as an Interval. ok is false on
// overflow.
//
// If the result is infinite, it is not treated as an overflow. This avoids any dump/reload hazards from
// pre-17 databases that do not support infinite intervals, but do allow finite intervals with all fields
// set to INT_MIN/INT_MAX (outside the documented range). Such intervals will be silently converted to
// +/-infinity.
func Itmin2Interval(itm *ItmIn) (span Interval, ok bool) {
	totalMonths := int64(itm.Year)*MonthsPerYear + int64(itm.Mon)
	if totalMonths > math.MaxInt32 || totalMonths < math.MinInt32 {
		return span, false
	}
	return Interval{Time: itm.Usec, Day: itm.Mday, Month: int32(totalMonths)}, true
}

var (
	intervalScales  = [MaxIntervalPrecision + 1]int64{1000000, 100000, 10000, 1000, 100, 10, 1}
	intervalOffsets = [MaxIntervalPrecision + 1]int64{500000, 50000, 5000, 500, 50, 5, 0}
)

// AdjustIntervalForTypmod is AdjustIntervalForTypmod (timestamp.c:1350): it adjusts an interval for the
// range and the sub-second precision of a type modifier. The fields to the right of the last field
// of the range are zeroed out, those to the left remain valid.
func AdjustIntervalForTypmod(interval *Interval, typmod int32) *pgerr.Error {
	// Typmod has no effect on infinite intervals
	if interval.NotFinite() {
		return nil
	}
	// Unspecified range and precision? Then not necessary to adjust. Setting typmod to -1 is the
	// convention for all data types.
	if typmod < 0 {
		return nil
	}
	rng, precision := IntervalRange(typmod), IntervalPrecision(typmod)

	// Our interpretation of intervals with a limited set of fields is that fields to the right of the
	// last one specified are zeroed out, but those to the left of it remain valid. Thus for example
	// there is no operational difference between INTERVAL YEAR TO MONTH and INTERVAL MONTH. (We cannot
	// enforce a range limit on the highest expected field, since we do not have any equivalent of SQL's
	// <interval leading field precision>.)
	switch rng {
	case IntervalFullRange:
		// Do nothing...
	case IntervalMask(Year):
		interval.Month = (interval.Month / MonthsPerYear) * MonthsPerYear
		interval.Day = 0
		interval.Time = 0
	case IntervalMask(Month), IntervalMask(Year) | IntervalMask(Month):
		interval.Day = 0
		interval.Time = 0
	case IntervalMask(Day):
		interval.Time = 0
	case IntervalMask(Hour), IntervalMask(Day) | IntervalMask(Hour):
		interval.Time = (interval.Time / UsecsPerHour) * UsecsPerHour
	case IntervalMask(Minute), IntervalMask(Day) | IntervalMask(Hour) | IntervalMask(Minute),
		IntervalMask(Hour) | IntervalMask(Minute):
		interval.Time = (interval.Time / UsecsPerMinute) * UsecsPerMinute
	case IntervalMask(Second), IntervalMask(Day) | IntervalMask(Hour) | IntervalMask(Minute) | IntervalMask(Second),
		IntervalMask(Hour) | IntervalMask(Minute) | IntervalMask(Second),
		IntervalMask(Minute) | IntervalMask(Second):
		// fractional-second rounding will be dealt with below
	default:
		return pgerr.New(pgerr.InternalError, "unrecognized interval typmod: %d", typmod)
	}

	// Need to adjust sub-second precision?
	if precision != IntervalFullPrecision {
		if precision < 0 || precision > MaxIntervalPrecision {
			return pgerr.New(pgerr.InvalidParameterValue, "interval(%d) precision must be between %d and %d", precision, 0, MaxIntervalPrecision)
		}
		var ovf bool
		if interval.Time >= 0 {
			interval.Time, ovf = addOverflow64(interval.Time, intervalOffsets[precision])
		} else {
			interval.Time, ovf = subOverflow64(interval.Time, intervalOffsets[precision])
		}
		if ovf {
			return pgerr.New(pgerr.DatetimeFieldOverflow, "interval out of range")
		}
		interval.Time -= interval.Time % intervalScales[precision]
	}
	return nil
}

// IntervalIn is interval_in (timestamp.c:891): the Interval of a string, for the type modifier typmod and
// the IntervalStyle style, which only matters for the sign of a literal of the SQL standard style.
func IntervalIn(str string, typmod int32, style int) (Interval, *pgerr.Error) {
	rng := IntervalFullRange
	if typmod >= 0 {
		rng = IntervalRange(typmod)
	}

	var (
		dtype int
		itm   ItmIn
	)
	field, ftype, dterr := ParseDateTime(str, 256, MaxDateFields)
	if dterr == 0 {
		dtype, itm, dterr = DecodeInterval(field, ftype, rng, style)
	}
	// if those functions think it's a bad format, try ISO8601 style
	if dterr == DtErrBadFormat {
		dtype, itm, dterr = DecodeISO8601Interval(str)
	}
	if dterr != 0 {
		if dterr == DtErrFieldOverflow {
			dterr = DtErrIntervalOverflow
		}
		return Interval{}, DateTimeParseError(dterr, &DateTimeErrorExtra{}, str, "interval")
	}

	var result Interval
	switch dtype {
	case DtkDelta:
		var ok bool
		if result, ok = Itmin2Interval(&itm); !ok {
			return Interval{}, pgerr.New(pgerr.DatetimeFieldOverflow, "interval out of range")
		}
	case DtkLate:
		result = IntervalNoEnd
	case DtkEarly:
		result = IntervalNoBegin
	default:
		return Interval{}, pgerr.New(pgerr.InternalError, "unexpected dtype %d while parsing interval \"%s\"", dtype, str)
	}

	if err := AdjustIntervalForTypmod(&result, typmod); err != nil {
		return Interval{}, err
	}
	return result, nil
}

// IntervalOut is interval_out (timestamp.c:973): the text of an interval in the IntervalStyle style,
// with EncodeSpecialInterval (timestamp.c:1598) for the infinite ones.
func IntervalOut(span Interval, style int) string {
	if span.IsNoBegin() {
		return "-infinity"
	}
	if span.IsNoEnd() {
		return "infinity"
	}
	itm := Interval2Itm(span)
	return EncodeInterval(&itm, style)
}

// IntervalSend is interval_send (timestamp.c:1022): the time, the days and the months, big-endian.
func IntervalSend(span Interval) []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(span.Time))
	b = binary.BigEndian.AppendUint32(b, uint32(span.Day))
	return binary.BigEndian.AppendUint32(b, uint32(span.Month))
}

// IntervalRecv is interval_recv (timestamp.c:997): an interval of the 16 bytes that IntervalSend writes,
// adjusted for the type modifier typmod. The caller checks that nothing follows the 16 bytes.
func IntervalRecv(b []byte, typmod int32) (Interval, *pgerr.Error) {
	if len(b) < 16 {
		return Interval{}, pgerr.New(pgerr.ProtocolViolation, "insufficient data left in message")
	}
	span := Interval{
		Time:  int64(binary.BigEndian.Uint64(b)),
		Day:   int32(binary.BigEndian.Uint32(b[8:])),
		Month: int32(binary.BigEndian.Uint32(b[12:])),
	}
	if err := AdjustIntervalForTypmod(&span, typmod); err != nil {
		return Interval{}, err
	}
	return span, nil
}

// addISO8601IntPart is AddISO8601IntPart (datetime.c:4635): an ISO-8601-style interval field, but only
// if value isn't zero.
func addISO8601IntPart(b []byte, value int64, units byte) []byte {
	if value == 0 {
		return b
	}
	return append(strconv.AppendInt(b, value, 10), units)
}

// addPostgresIntPart is AddPostgresIntPart (datetime.c:4645): a postgres-style interval field, but only if
// value isn't zero.
func addPostgresIntPart(b []byte, value int64, units string, isZero, isBefore *bool) []byte {
	if value == 0 {
		return b
	}
	if !*isZero {
		b = append(b, ' ')
	}
	if *isBefore && value > 0 {
		b = append(b, '+')
	}
	b = strconv.AppendInt(b, value, 10)
	b = append(b, ' ')
	b = append(b, units...)
	if value != 1 {
		b = append(b, 's')
	}
	// Each nonzero field sets is_before for (only) the next one. This is a tad bizarre but it's how it
	// worked before...
	*isBefore = value < 0
	*isZero = false
	return b
}

// addVerboseIntPart is AddVerboseIntPart (datetime.c:4668): a verbose-style interval field, but only if
// value isn't zero.
func addVerboseIntPart(b []byte, value int64, units string, isZero, isBefore *bool) []byte {
	if value == 0 {
		return b
	}
	// first nonzero value sets is_before
	if *isZero {
		*isBefore = value < 0
		value = absInt64(value)
	} else if *isBefore {
		value = -value
	}
	b = append(b, ' ')
	b = strconv.AppendInt(b, value, 10)
	b = append(b, ' ')
	b = append(b, units...)
	if value != 1 {
		b = append(b, 's')
	}
	*isZero = false
	return b
}

// EncodeInterval is EncodeInterval (datetime.c:4707): a pg_itm as the text of an interval, in the
// "traditional Postgres" and ISO-8601 styles, and in the SQL standard's "year-month literal" (like '2-3')
// and "day-time literal" (like '4 5:6:7').
func EncodeInterval(itm *Itm, style int) string {
	var b []byte
	year, mon := int64(itm.Year), int64(itm.Mon)
	mday := int64(itm.Mday) // tm_mday could be INT_MIN
	hour := itm.Hour
	min, sec := int64(itm.Min), int64(itm.Sec)
	fsec := itm.Usec
	isBefore, isZero := false, true
	secs := func(fillzeros bool) { b = AppendSeconds(b, int(sec), fsec, MaxIntervalPrecision, fillzeros) }

	// The sign of year and month are guaranteed to match, since they are stored internally as "month".
	// But we'll need to check for is_before and is_zero when determining the signs of day and
	// hour/minute/seconds fields.
	switch style {
	// SQL Standard interval format
	case IntstyleSQLStandard:
		hasNegative := year < 0 || mon < 0 || mday < 0 || hour < 0 || min < 0 || sec < 0 || fsec < 0
		hasPositive := year > 0 || mon > 0 || mday > 0 || hour > 0 || min > 0 || sec > 0 || fsec > 0
		hasYearMonth := year != 0 || mon != 0
		hasDayTime := mday != 0 || hour != 0 || min != 0 || sec != 0 || fsec != 0
		hasDay := mday != 0
		sqlStandardValue := !(hasNegative && hasPositive) && !(hasYearMonth && hasDayTime)

		// SQL Standard wants only 1 "<sign>" preceding the whole interval ... but can't do that if mixed
		// signs.
		if hasNegative && sqlStandardValue {
			b = append(b, '-')
			year, mon, mday, hour, min, sec, fsec = -year, -mon, -mday, -hour, -min, -sec, -fsec
		}

		switch {
		case !hasNegative && !hasPositive:
			b = append(b, '0')
		case !sqlStandardValue:
			// For non sql-standard interval values, force outputting the signs to avoid ambiguities with
			// intervals with mixed sign components.
			yearSign, daySign, secSign := byte('+'), byte('+'), byte('+')
			if year < 0 || mon < 0 {
				yearSign = '-'
			}
			if mday < 0 {
				daySign = '-'
			}
			if hour < 0 || min < 0 || sec < 0 || fsec < 0 {
				secSign = '-'
			}
			b = fmt.Appendf(b, "%c%d-%d %c%d %c%d:%02d:", yearSign, absInt64(year), absInt64(mon), daySign, absInt64(mday), secSign, absInt64(hour), absInt64(min))
			secs(true)
		case hasYearMonth:
			b = fmt.Appendf(b, "%d-%d", year, mon)
		case hasDay:
			b = fmt.Appendf(b, "%d %d:%02d:", mday, hour, min)
			secs(true)
		default:
			b = fmt.Appendf(b, "%d:%02d:", hour, min)
			secs(true)
		}

	// ISO 8601 "time-intervals by duration only"
	case IntstyleISO8601:
		// special-case zero to avoid printing nothing
		if year == 0 && mon == 0 && mday == 0 && hour == 0 && min == 0 && sec == 0 && fsec == 0 {
			return "PT0S"
		}
		b = append(b, 'P')
		b = addISO8601IntPart(b, year, 'Y')
		b = addISO8601IntPart(b, mon, 'M')
		b = addISO8601IntPart(b, mday, 'D')
		if hour != 0 || min != 0 || sec != 0 || fsec != 0 {
			b = append(b, 'T')
		}
		b = addISO8601IntPart(b, hour, 'H')
		b = addISO8601IntPart(b, min, 'M')
		if sec != 0 || fsec != 0 {
			if sec < 0 || fsec < 0 {
				b = append(b, '-')
			}
			secs(false)
			b = append(b, 'S')
		}

	// Compatible with postgresql < 8.4 when DateStyle = 'iso'
	case IntstylePostgres:
		b = addPostgresIntPart(b, year, "year", &isZero, &isBefore)
		// Ideally we should spell out "month" like we do for "year" and "day". However, for backward
		// compatibility, we can't easily fix this. bjm 2011-05-24
		b = addPostgresIntPart(b, mon, "mon", &isZero, &isBefore)
		b = addPostgresIntPart(b, mday, "day", &isZero, &isBefore)
		if isZero || hour != 0 || min != 0 || sec != 0 || fsec != 0 {
			minus := hour < 0 || min < 0 || sec < 0 || fsec < 0
			if !isZero {
				b = append(b, ' ')
			}
			switch {
			case minus:
				b = append(b, '-')
			case isBefore:
				b = append(b, '+')
			}
			b = fmt.Appendf(b, "%02d:%02d:", absInt64(hour), absInt64(min))
			secs(true)
		}

	// Compatible with postgresql < 8.4 when DateStyle != 'iso'
	default: // IntstylePostgresVerbose
		b = append(b, '@')
		b = addVerboseIntPart(b, year, "year", &isZero, &isBefore)
		b = addVerboseIntPart(b, mon, "mon", &isZero, &isBefore)
		b = addVerboseIntPart(b, mday, "day", &isZero, &isBefore)
		b = addVerboseIntPart(b, hour, "hour", &isZero, &isBefore)
		b = addVerboseIntPart(b, min, "min", &isZero, &isBefore)
		if sec != 0 || fsec != 0 {
			b = append(b, ' ')
			if sec < 0 || (sec == 0 && fsec < 0) {
				if isZero {
					isBefore = true
				} else if !isBefore {
					b = append(b, '-')
				}
			} else if isBefore {
				b = append(b, '-')
			}
			secs(false)
			// We output "ago", not negatives, so use abs().
			b = append(b, " sec"...)
			if absInt64(sec) != 1 || fsec != 0 {
				b = append(b, 's')
			}
			isZero = false
		}
		// identically zero? then put in a unitless zero...
		if isZero {
			b = append(b, " 0"...)
		}
		if isBefore {
			b = append(b, " ago"...)
		}
	}
	return string(b)
}

// IntervalCmpValue is interval_cmp_value (timestamp.c:2546): the interval as a count of microseconds in 128
// bits, with a day of 24 hours and a month of 30 days. hi is the signed upper half, lo the lower.
func IntervalCmpValue(i Interval) (hi int64, lo uint64) {
	// Combine the month and day fields into an integral number of days. Because the inputs are int32,
	// int64 arithmetic suffices here.
	days := int64(i.Month)*daysPerMonth + int64(i.Day)
	// Scale up days to microseconds, forming a 128-bit product.
	abs := uint64(days)
	if days < 0 {
		abs = -abs
	}
	h, l := bits.Mul64(abs, UsecsPerDay)
	if days < 0 {
		l = -l
		h = ^h
		if l == 0 {
			h++
		}
	}
	// Widen the time field to 128 bits and add it.
	var carry uint64
	l, carry = bits.Add64(l, uint64(i.Time), 0)
	h, _ = bits.Add64(h, uint64(i.Time>>63), carry)
	return int64(h), l
}

// IntervalCmp is interval_cmp_internal (timestamp.c:2568): -1, 0 or 1.
func IntervalCmp(a, b Interval) int {
	ah, al := IntervalCmpValue(a)
	bh, bl := IntervalCmpValue(b)
	switch {
	case ah != bh:
		if ah < bh {
			return -1
		}
		return 1
	case al < bl:
		return -1
	case al > bl:
		return 1
	}
	return 0
}

// IntervalKey is the sort key of an interval (S2): the 16 bytes of interval_cmp_value, big-endian with the
// top bit flipped, which SQLite compares bytewise in the order of interval_cmp. The infinities are
// the extremes of the value and need no case of their own.
func IntervalKey(i Interval) []byte {
	hi, lo := IntervalCmpValue(i)
	b := binary.BigEndian.AppendUint64(nil, uint64(hi)^1<<63)
	return binary.BigEndian.AppendUint64(b, lo)
}

// IntervalTypmodIn is intervaltypmodin (timestamp.c:1047) on the integers of the modifier array. reduced is
// set when the precision was above MaxIntervalPrecision, which PostgreSQL reports as a WARNING.
func IntervalTypmodIn(tl []int32) (typmod int32, reduced bool, err *pgerr.Error) {
	// tl[0] - interval range (fields bitmask)	tl[1] - precision (optional)
	//
	// Note we must validate tl[0] even though it's normally guaranteed correct by the grammar ---
	// consider SELECT 'foo'::"interval"(1000).
	if len(tl) > 0 {
		switch int(tl[0]) {
		case IntervalMask(Year), IntervalMask(Month), IntervalMask(Day), IntervalMask(Hour), IntervalMask(Minute), IntervalMask(Second),
			IntervalMask(Year) | IntervalMask(Month),
			IntervalMask(Day) | IntervalMask(Hour),
			IntervalMask(Day) | IntervalMask(Hour) | IntervalMask(Minute),
			IntervalMask(Day) | IntervalMask(Hour) | IntervalMask(Minute) | IntervalMask(Second),
			IntervalMask(Hour) | IntervalMask(Minute),
			IntervalMask(Hour) | IntervalMask(Minute) | IntervalMask(Second),
			IntervalMask(Minute) | IntervalMask(Second),
			IntervalFullRange:
			// all OK
		default:
			return 0, false, pgerr.New(pgerr.InvalidParameterValue, "invalid INTERVAL type modifier")
		}
	}
	switch len(tl) {
	case 1:
		if int(tl[0]) != IntervalFullRange {
			return tl[0]<<16 | IntervalFullPrecision, false, nil
		}
		return -1, false, nil
	case 2:
		if tl[1] < 0 {
			return 0, false, pgerr.New(pgerr.InvalidParameterValue, "INTERVAL(%d) precision must not be negative", tl[1])
		}
		if tl[1] > MaxIntervalPrecision {
			return tl[0]<<16 | MaxIntervalPrecision, true, nil
		}
		return tl[0]<<16 | tl[1], false, nil
	}
	return 0, false, pgerr.New(pgerr.InvalidParameterValue, "invalid INTERVAL type modifier")
}
