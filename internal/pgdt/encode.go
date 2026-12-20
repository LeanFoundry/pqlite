package pgdt

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The output styles of DateStyle (miscadmin.h:236-240).
const (
	UsePostgresDates = 0
	UseISODates      = 1
	UseSQLDates      = 2
	UseGermanDates   = 3
	UseXSDDates      = 4
)

// Precisions and the longest zone abbreviation that is printed (timestamp.h:92, date.h:45,
// miscadmin.h:264).
const (
	MaxTimestampPrecision = 6
	MaxTZLen              = 10
)

var (
	months = [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	days   = [...]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
)

// DateStyleOf reads the style and the field order out of the value of the DateStyle setting, which the
// session keeps as "Style, Order". An empty or unknown value is "ISO, MDY".
func DateStyleOf(s string) (style, order int) {
	name, ord, _ := strings.Cut(s, ", ")
	style, order = UseISODates, DateOrderMDY
	switch name {
	case "SQL":
		style = UseSQLDates
	case "Postgres":
		style = UsePostgresDates
	case "German":
		style = UseGermanDates
	}
	switch ord {
	case "YMD":
		order = DateOrderYMD
	case "DMY":
		order = DateOrderDMY
	}
	return
}

// appendZeroPad is pg_ultostr_zeropad (numutils.c:1267): value in decimal, padded with zeros to minwidth.
func appendZeroPad(b []byte, value uint32, minwidth int) []byte {
	for n := len(strconv.FormatUint(uint64(value), 10)); n < minwidth; n++ {
		b = append(b, '0')
	}
	return strconv.AppendUint(b, uint64(value), 10)
}

// appendYear writes the year as the encoders do: 1 BC (year 0) is printed as 1 and the " BC" is added
// by the caller.
func appendYear(b []byte, year int) []byte {
	if year > 0 {
		return appendZeroPad(b, uint32(year), 4)
	}
	return appendZeroPad(b, uint32(-(year - 1)), 4)
}

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// AppendSeconds is AppendSeconds (datetime.c:458): the seconds and the fractional seconds, if any,
// with at most precision digits of fraction and no trailing zeros. fillzeros pads the integral seconds
// to two digits. The sign of sec and fsec is dropped. fsec is a microsecond count that fits an int32
// in C; an interval passes its tm_usec the same way.
func AppendSeconds(b []byte, sec int, fsec int64, precision int, fillzeros bool) []byte {
	if fillzeros {
		b = appendZeroPad(b, uint32(absInt64(int64(sec))), 2)
	} else {
		b = strconv.AppendInt(b, absInt64(int64(sec)), 10)
	}
	if fsec == 0 {
		return b
	}
	value := absInt64(fsec)
	b = append(b, '.')
	start := len(b)
	b = append(b, make([]byte, precision)...)
	end := start + precision
	gotnonzero := false
	// The fraction is built in reverse; zeros are skipped until a non-zero digit has been output.
	for p := precision; p > 0; {
		p--
		remainder := value % 10
		value /= 10
		if remainder != 0 {
			gotnonzero = true
		}
		if gotnonzero {
			b[start+p] = '0' + byte(remainder)
		} else {
			end = start + p
		}
	}
	// If a non-zero value is left, precision was not enough to print the number: print all of it.
	if value != 0 {
		return strconv.AppendInt(b[:start], absInt64(fsec), 10)
	}
	return b[:end]
}

// AppendTimestampSeconds is AppendTimestampSeconds (datetime.c:521).
func AppendTimestampSeconds(b []byte, tm *Tm, fsec int64) []byte {
	return AppendSeconds(b, tm.Sec, fsec, MaxTimestampPrecision, true)
}

// AppendTimezone is EncodeTimezone (datetime.c:4311): the numeric offset tz, in seconds west of Greenwich,
// as "+hh", "+hh:mm" or "+hh:mm:ss" (the minutes always for style XSD).
func AppendTimezone(b []byte, tz, style int) []byte {
	sec := tz
	if sec < 0 {
		sec = -sec
	}
	min := sec / SecsPerMinute
	sec -= min * SecsPerMinute
	hour := min / MinsPerHour
	min -= hour * MinsPerHour

	// TZ is negated compared to sign we wish to display ...
	if tz <= 0 {
		b = append(b, '+')
	} else {
		b = append(b, '-')
	}
	switch {
	case sec != 0:
		b = appendZeroPad(b, uint32(hour), 2)
		b = append(b, ':')
		b = appendZeroPad(b, uint32(min), 2)
		b = append(b, ':')
		b = appendZeroPad(b, uint32(sec), 2)
	case min != 0 || style == UseXSDDates:
		b = appendZeroPad(b, uint32(hour), 2)
		b = append(b, ':')
		b = appendZeroPad(b, uint32(min), 2)
	default:
		b = appendZeroPad(b, uint32(hour), 2)
	}
	return b
}

// appendDayMonth writes "mm/dd", or with order DMY "dd/mm", with sep between the two.
func appendDayMonth(b []byte, tm *Tm, order int, sep byte) []byte {
	if order == DateOrderDMY {
		b = appendZeroPad(b, uint32(tm.Mday), 2)
		b = append(b, sep)
		return appendZeroPad(b, uint32(tm.Mon), 2)
	}
	b = appendZeroPad(b, uint32(tm.Mon), 2)
	b = append(b, sep)
	return appendZeroPad(b, uint32(tm.Mday), 2)
}

// EncodeDateOnly is EncodeDateOnly (datetime.c:4349): a date as local time, in the style and the field
// order of DateStyle.
func EncodeDateOnly(tm *Tm, style, order int) string {
	var b []byte
	switch style {
	case UseISODates, UseXSDDates:
		b = appendYear(b, tm.Year)
		b = append(b, '-')
		b = appendZeroPad(b, uint32(tm.Mon), 2)
		b = append(b, '-')
		b = appendZeroPad(b, uint32(tm.Mday), 2)
	case UseSQLDates:
		b = appendDayMonth(b, tm, order, '/')
		b = append(b, '/')
		b = appendYear(b, tm.Year)
	case UseGermanDates:
		b = appendZeroPad(b, uint32(tm.Mday), 2)
		b = append(b, '.')
		b = appendZeroPad(b, uint32(tm.Mon), 2)
		b = append(b, '.')
		b = appendYear(b, tm.Year)
	default: // UsePostgresDates
		b = appendDayMonth(b, tm, order, '-')
		b = append(b, '-')
		b = appendYear(b, tm.Year)
	}
	if tm.Year <= 0 {
		b = append(b, " BC"...)
	}
	return string(b)
}

// EncodeDateTime is EncodeDateTime (datetime.c:4464): a date and time interpreted as local time. tm and
// fsec are the value; printTz says whether to print a time zone (the difference between timestamp and
// timestamptz); tz is the numeric offset in seconds west of Greenwich; tzn is the abbreviation, which
// some styles print instead of tz, or "" for none. It sets tm.Wday for the Postgres style.
func EncodeDateTime(tm *Tm, fsec int64, printTz bool, tz int, tzn string, style, order int) string {
	// Negative tm_isdst means we have no valid time zone translation.
	if tm.Isdst < 0 {
		printTz = false
	}
	var b []byte
	// zone writes the abbreviation if there is one, else the offset (with a leading space in the Postgres
	// style, to avoid something that the date/time parser would reject).
	zone := func(spaceBeforeOffset bool) {
		if tzn != "" {
			b = append(b, ' ')
			b = append(b, tzn[:min(len(tzn), MaxTZLen)]...)
		} else {
			if spaceBeforeOffset {
				b = append(b, ' ')
			}
			b = AppendTimezone(b, tz, style)
		}
	}
	hms := func() {
		b = appendZeroPad(b, uint32(tm.Hour), 2)
		b = append(b, ':')
		b = appendZeroPad(b, uint32(tm.Min), 2)
		b = append(b, ':')
		b = AppendTimestampSeconds(b, tm, fsec)
	}
	switch style {
	case UseISODates, UseXSDDates:
		// Compatible with ISO-8601 date formats
		b = appendYear(b, tm.Year)
		b = append(b, '-')
		b = appendZeroPad(b, uint32(tm.Mon), 2)
		b = append(b, '-')
		b = appendZeroPad(b, uint32(tm.Mday), 2)
		if style == UseISODates {
			b = append(b, ' ')
		} else {
			b = append(b, 'T')
		}
		hms()
		if printTz {
			b = AppendTimezone(b, tz, style)
		}
	case UseSQLDates:
		// Compatible with Oracle/Ingres date formats
		b = appendDayMonth(b, tm, order, '/')
		b = append(b, '/')
		b = appendYear(b, tm.Year)
		b = append(b, ' ')
		hms()
		if printTz {
			zone(false)
		}
	case UseGermanDates:
		// German variant on European style
		b = appendZeroPad(b, uint32(tm.Mday), 2)
		b = append(b, '.')
		b = appendZeroPad(b, uint32(tm.Mon), 2)
		b = append(b, '.')
		b = appendYear(b, tm.Year)
		b = append(b, ' ')
		hms()
		if printTz {
			zone(false)
		}
	default: // UsePostgresDates
		// Backward-compatible with traditional Postgres abstime dates
		tm.Wday = J2Day(Date2J(tm.Year, tm.Mon, tm.Mday))
		b = append(b, days[tm.Wday]...)
		b = append(b, ' ')
		if order == DateOrderDMY {
			b = appendZeroPad(b, uint32(tm.Mday), 2)
			b = append(b, ' ')
			b = append(b, months[tm.Mon-1]...)
		} else {
			b = append(b, months[tm.Mon-1]...)
			b = append(b, ' ')
			b = appendZeroPad(b, uint32(tm.Mday), 2)
		}
		b = append(b, ' ')
		hms()
		b = append(b, ' ')
		b = appendYear(b, tm.Year)
		if printTz {
			zone(true)
		}
	}
	if tm.Year <= 0 {
		b = append(b, " BC"...)
	}
	return string(b)
}

// EncodeSpecialDate is EncodeSpecialDate (date.c:302): the text of an infinite date.
func EncodeSpecialDate(dt int32) (string, error) {
	switch dt {
	case DateMinusInfinity:
		return "-infinity", nil
	case DateInfinity:
		return "infinity", nil
	}
	return "", pgerr.New(pgerr.InternalError, "invalid argument for EncodeSpecialDate")
}

// EncodeSpecialTimestamp is EncodeSpecialTimestamp (timestamp.c:1587): the text of an infinite timestamp.
func EncodeSpecialTimestamp(dt int64) (string, error) {
	switch dt {
	case TimestampMinusInfinity:
		return "-infinity", nil
	case TimestampInfinity:
		return "infinity", nil
	}
	return "", pgerr.New(pgerr.InternalError, "invalid argument for EncodeSpecialTimestamp")
}

// timestampScales and timestampOffsets are the tables of AdjustTimestampForTypmod (timestamp.c:368).
var (
	timestampScales  = [MaxTimestampPrecision + 1]int64{1000000, 100000, 10000, 1000, 100, 10, 1}
	timestampOffsets = [MaxTimestampPrecision + 1]int64{500000, 50000, 5000, 500, 50, 5, 0}
)

// AdjustTimestampForTypmod is AdjustTimestampForTypmod (timestamp.c:368): it rounds a timestamp or
// timestamptz in microseconds to the precision of the type modifier, away from zero at a tie. An
// infinite value, and typmod -1 or 6, are left alone.
func AdjustTimestampForTypmod(t int64, typmod int32) (int64, *pgerr.Error) {
	if t == TimestampInfinity || t == TimestampMinusInfinity || typmod == -1 || typmod == MaxTimestampPrecision {
		return t, nil
	}
	if typmod < 0 || typmod > MaxTimestampPrecision {
		return t, pgerr.New(pgerr.InvalidParameterValue, "timestamp(%d) precision must be between %d and %d", typmod, 0, MaxTimestampPrecision)
	}
	if t >= 0 {
		return (t + timestampOffsets[typmod]) / timestampScales[typmod] * timestampScales[typmod], nil
	}
	return -((-t + timestampOffsets[typmod]) / timestampScales[typmod] * timestampScales[typmod]), nil
}
