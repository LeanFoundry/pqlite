// Package pgdt is the date and time arithmetic of PostgreSQL: the Julian calendar routines, the
// broken-down time, the time zones, and the clock. It follows datetime.c, timestamp.c and
// timestamp.h of PostgreSQL 18.7, in integers only: Go's calendar functions do not reach 4714 BC or
// 294276 AD, and time.Date does not say which instant it returns in a gap or an overlap of a zone.
package pgdt

import "math"

// Time unit sizes, from timestamp.h:100-137.
const (
	MonthsPerYear  = 12
	DaysPerWeek    = 7
	HoursPerDay    = 24
	SecsPerMinute  = 60
	MinsPerHour    = 60
	SecsPerHour    = 3600
	SecsPerDay     = 86400
	UsecsPerSec    = 1000000
	UsecsPerMinute = 60 * UsecsPerSec
	UsecsPerHour   = 3600 * UsecsPerSec
	UsecsPerDay    = 86400 * UsecsPerSec
)

// Infinite timestamps (timestamp.h:150-151) and dates (date.h:36-37).
const (
	TimestampMinusInfinity = math.MinInt64
	TimestampInfinity      = math.MaxInt64
	DateMinusInfinity      = math.MinInt32
	DateInfinity           = math.MaxInt32
)

// Julian date limits (timestamp.h:220-267).
const (
	JulianMinYear  = -4713
	JulianMinMonth = 11
	JulianMinDay   = 24
	JulianMaxYear  = 5874898
	JulianMaxMonth = 6
	JulianMaxDay   = 3

	UnixEpochJDate     = 2440588 // date2j(1970, 1, 1)
	PostgresEpochJDate = 2451545 // date2j(2000, 1, 1)

	DateTimeMinJulian  = 0
	DateEndJulian      = 2147483494 // date2j(JulianMaxYear, 1, 1)
	TimestampEndJulian = 109203528  // date2j(294277, 1, 1)

	MinTimestamp = -211813488000000000 // (DateTimeMinJulian - PostgresEpochJDate) * UsecsPerDay
	EndTimestamp = 9223371331200000000 // (TimestampEndJulian - PostgresEpochJDate) * UsecsPerDay
)

// IsValidJulian is IS_VALID_JULIAN: the year and month are in the range that date2j and j2date
// handle, checked to the month only (timestamp.h:233).
func IsValidJulian(y, m, d int) bool {
	return (y > JulianMinYear || (y == JulianMinYear && m >= JulianMinMonth)) &&
		(y < JulianMaxYear || (y == JulianMaxYear && m < JulianMaxMonth))
}

// IsValidDate is IS_VALID_DATE for a date in days since 2000-01-01 (timestamp.h:261).
func IsValidDate(d int32) bool {
	return DateTimeMinJulian-PostgresEpochJDate <= d && d < DateEndJulian-PostgresEpochJDate
}

// IsValidTimestamp is IS_VALID_TIMESTAMP (timestamp.h:265).
func IsValidTimestamp(t int64) bool { return MinTimestamp <= t && t < EndTimestamp }

// Date2J is date2j (datetime.c:296): the Julian day number of a proleptic Gregorian date. Years
// are astronomical: 1 BC is 0. It computes in int32 and wraps on overflow, as the C code does
// under -fwrapv; a year near 2^31 reaches it through the day-of-year input.
func Date2J(year, month, day int) int {
	y, m := int32(year), int32(month)
	if m > 2 {
		m++
		y += 4800
	} else {
		m += 13
		y += 4799
	}
	century := y / 100
	julian := y*365 - 32167
	julian += y/4 - century + century/4
	julian += 7834*m/256 + int32(day)
	return int(julian)
}

// J2Date is j2date (datetime.c:321), in the unsigned 32-bit arithmetic of the C code.
func J2Date(jd int) (year, month, day int) {
	julian := uint32(jd)
	julian += 32044
	quad := julian / 146097
	extra := (julian-quad*146097)*4 + 3
	julian += 60 + quad*3 + extra/146097
	quad = julian / 1461
	julian -= quad * 1461
	y := julian * 4 / 1461
	if y != 0 {
		julian = (julian + 305) % 365
	} else {
		julian = (julian + 306) % 366
	}
	julian += 123
	y += quad * 4
	year = int(y) - 4800
	quad = julian * 2141 / 65536
	day = int(julian - 7834*quad/256)
	month = int((quad+10)%MonthsPerYear) + 1
	return
}

// J2Day is j2day (datetime.c:354): the day of the week of a Julian day number, 0 to 6 for Sunday to
// Saturday.
func J2Day(date int) int {
	date++
	date %= 7
	if date < 0 {
		date += 7
	}
	return date
}
