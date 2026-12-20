package pgdt

// The ISO 8601 week and year of a date, from timestamp.c of PostgreSQL 18.7.

// Isoweek2J is isoweek2j (timestamp.c:5274): the Julian day of the Monday of an ISO year's week.
func Isoweek2J(year, week int) int {
	// fourth day of current year
	day4 := Date2J(year, 1, 4)

	// day0 == offset to first day of week (Monday)
	day0 := J2Day(day4 - 1)

	return ((week - 1) * 7) + (day4 - day0)
}

// Isoweek2Date is isoweek2date (timestamp.c:5294): the Gregorian date of the Monday of week woy of the ISO
// year.
func Isoweek2Date(woy, year int) (y, mon, mday int) {
	return J2Date(Isoweek2J(year, woy))
}

// IsoweekDate2Date is isoweekdate2date (timestamp.c:5307): the Gregorian date of day wday (Sunday is 1) of
// week isoweek of the ISO year.
func IsoweekDate2Date(isoweek, wday, year int) (y, mon, mday int) {
	jday := Isoweek2J(year, isoweek)
	// convert Gregorian week start (Sunday=1) to ISO week start (Monday=1)
	if wday > 1 {
		jday += wday - 2
	} else {
		jday += 6
	}
	return J2Date(jday)
}

// Date2IsoWeek is date2isoweek (timestamp.c:5325): the ISO 8601 week number of a Gregorian date.
func Date2IsoWeek(year, mon, mday int) int {
	// current day
	dayn := Date2J(year, mon, mday)

	// fourth day of current year
	day4 := Date2J(year, 1, 4)

	// day0 == offset to first day of week (Monday)
	day0 := J2Day(day4 - 1)

	// We need the first week containing a Thursday, otherwise this day falls into the previous year
	// for purposes of counting weeks
	if dayn < day4-day0 {
		day4 = Date2J(year-1, 1, 4)

		// day0 == offset to first day of week (Monday)
		day0 = J2Day(day4 - 1)
	}

	result := (dayn-(day4-day0))/7 + 1

	// Sometimes the last few days in a year will fall into the first week of the next year, so check
	// for this.
	if result >= 52 {
		day4 = Date2J(year+1, 1, 4)

		// day0 == offset to first day of week (Monday)
		day0 = J2Day(day4 - 1)

		if dayn >= day4-day0 {
			result = (dayn-(day4-day0))/7 + 1
		}
	}

	return result
}

// Date2IsoYear is date2isoyear (timestamp.c:5380): the ISO 8601 year number of a Gregorian date.
// Zero or negative results follow the year-zero-exists convention.
func Date2IsoYear(year, mon, mday int) int {
	// current day
	dayn := Date2J(year, mon, mday)

	// fourth day of current year
	day4 := Date2J(year, 1, 4)

	// day0 == offset to first day of week (Monday)
	day0 := J2Day(day4 - 1)

	// We need the first week containing a Thursday, otherwise this day falls into the previous year
	// for purposes of counting weeks
	if dayn < day4-day0 {
		day4 = Date2J(year-1, 1, 4)

		// day0 == offset to first day of week (Monday)
		day0 = J2Day(day4 - 1)

		year--
	}

	result := (dayn-(day4-day0))/7 + 1

	// Sometimes the last few days in a year will fall into the first week of the next year, so check
	// for this.
	if result >= 52 {
		day4 = Date2J(year+1, 1, 4)

		// day0 == offset to first day of week (Monday)
		day0 = J2Day(day4 - 1)

		if dayn >= day4-day0 {
			year++
		}
	}

	return year
}

// Date2IsoYearDay is date2isoyearday (timestamp.c:5437): the ISO 8601 day of the year of a Gregorian date, 1
// through 371.
func Date2IsoYearDay(year, mon, mday int) int {
	return Date2J(year, mon, mday) - Isoweek2J(Date2IsoYear(year, mon, mday), 1) + 1
}
