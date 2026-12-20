package pgfmt

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// FmtTz is struct fmt_tz (formatting.c:461): do_to_timestamp's time zone output.
type FmtTz struct {
	HasTZ     bool // was there any TZ/TZH/TZM field?
	GMTOffset int  // GMT offset in seconds, west of Greenwich as in the C code after its sign flip
}

// wrap32 is an int of C after an operation that wraps (PostgreSQL is built with -fwrapv).
func wrap32(x int) int { return int(int32(x)) }

// mulS32, addS32 and subS32 are pg_mul_s32_overflow, pg_add_s32_overflow and pg_sub_s32_overflow: the result
// and whether it overflowed.
func mulS32(a, b int) (int, bool) {
	r := int64(a) * int64(b)
	return int(int32(r)), r != int64(int32(r))
}
func addS32(a, b int) (int, bool) {
	r := int64(a) + int64(b)
	return int(int32(r)), r != int64(int32(r))
}
func subS32(a, b int) (int, bool) {
	r := int64(a) - int64(b)
	return int(int32(r)), r != int64(int32(r))
}

// isleap is the macro of pgtime.h:50.
func isleap(y int) bool { return y%4 == 0 && (y%100 != 0 || y%400 == 0) }

// ysum is the days before each month, for a common and a leap year (formatting.c:4818).
var ysum = [2][13]int{
	{0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334, 365},
	{0, 31, 60, 91, 121, 152, 182, 213, 244, 274, 305, 335, 366}}

// DoToTimestamp is do_to_timestamp (formatting.c:4557) for to_date and to_timestamp: it parses dateTxt according
// to fmtTxt and returns the result as a broken-down time, fractional seconds in microseconds, the time zone, and
// the fractional precision. session is the session zone and abbrevs the timezone_abbreviations setting.
func DoToTimestamp(dateTxt, fmtTxt string, session *pgdt.Zone, abbrevs string) (tm pgdt.Tm, fsec int64, tz FmtTz, fprec int, err error) {
	format, err := ParseDatetimeFormat(fmtTxt, false)
	if err != nil {
		return pgdt.Tm{Mday: 1, Mon: 1}, 0, tz, 0, err
	}
	tm, fsec, tz, fprec, _, err = DoToTimestampNodes(dateTxt, format, false, session, abbrevs)
	return
}

// ParseDatetimeFormat is the parse_format call of do_to_timestamp (formatting.c:4600), which an empty format does not
// make: it gives nil nodes, which DoToTimestampNodes does not read. In the standard mode (std) it refuses a separator that the jsonpath standard does not have. The error is
// never a soft one: PostgreSQL gives soft errors for bad data and not for a bad format.
func ParseDatetimeFormat(fmtTxt string, std bool) ([]FormatNode, error) {
	if fmtTxt == "" {
		return nil, nil
	}
	flags := uint32(DCH_FLAG)
	if std {
		flags |= STD_FLAG
	}
	return parse_format(fmtTxt, DCH_keywords, DCH_suff, DCH_index, flags, nil)
}

// DoToTimestampNodes is do_to_timestamp (formatting.c:4557) from the format nodes that parse_format made, nil for
// an empty format. flags is the mask of the date, time and zone parts that the format has (DCH_DATED, DCH_TIMED,
// DCH_ZONED). Every error is one that PostgreSQL gives to an error context when there is one.
func DoToTimestampNodes(dateTxt string, format []FormatNode, std bool, session *pgdt.Zone, abbrevs string) (tm pgdt.Tm, fsec int64, tz FmtTz, fprec int, flags uint32, err error) {
	var tmfc TmFromChar
	tm = pgdt.Tm{Mday: 1, Mon: 1} // ZERO_tm
	fmask := 0                    // bit mask for ValidateDate()

	if format != nil {
		if err := DCH_from_char(format, dateTxt, &tmfc, session, abbrevs, std); err != nil {
			return tm, 0, tz, 0, 0, err
		}
		flags = DCH_datetime_type(format)
	}

	fieldOverflow := func() error {
		return pgdt.DateTimeParseError(pgdt.DtErrFieldOverflow, nil, dateTxt, "timestamp")
	}

	// Convert to_date/to_timestamp input fields to standard 'tm'
	if tmfc.SSSS != 0 {
		x := tmfc.SSSS

		tm.Hour = x / pgdt.SecsPerHour
		x %= pgdt.SecsPerHour
		tm.Min = x / pgdt.SecsPerMinute
		x %= pgdt.SecsPerMinute
		tm.Sec = x
	}

	if tmfc.SS != 0 {
		tm.Sec = tmfc.SS
	}
	if tmfc.MI != 0 {
		tm.Min = tmfc.MI
	}
	if tmfc.HH != 0 {
		tm.Hour = tmfc.HH
	}

	if tmfc.Clock == CLOCK_12_HOUR {
		if tm.Hour < 1 || tm.Hour > pgdt.HoursPerDay/2 {
			e := pgerr.New(pgerr.InvalidDatetimeFormat, `hour "%d" is invalid for the 12-hour clock`, tm.Hour)
			e.Hint = "Use the 24-hour clock, or give an hour between 1 and 12."
			return tm, 0, tz, 0, 0, e
		}

		if tmfc.PM != 0 && tm.Hour < pgdt.HoursPerDay/2 {
			tm.Hour += pgdt.HoursPerDay / 2
		} else if tmfc.PM == 0 && tm.Hour == pgdt.HoursPerDay/2 {
			tm.Hour = 0
		}
	}

	if tmfc.Year != 0 {
		// If CC and YY (or Y) are provided, use YY as 2 low-order digits for the year in the given century.
		// Keep in mind that the 21st century AD runs from 2001-2100, not 2000-2099; 6th century BC runs from
		// 600BC to 501BC.
		if tmfc.CC != 0 && tmfc.YYSZ <= 2 {
			if tmfc.BC != 0 {
				tmfc.CC = wrap32(-tmfc.CC)
			}
			tm.Year = tmfc.Year % 100
			if tm.Year != 0 {
				var ovf bool
				if tmfc.CC >= 0 {
					// tm->tm_year += (tmfc.cc - 1) * 100;
					tmp := tmfc.CC - 1
					if tmp, ovf = mulS32(tmp, 100); ovf {
						return tm, 0, tz, 0, 0, fieldOverflow()
					}
					if tm.Year, ovf = addS32(tm.Year, tmp); ovf {
						return tm, 0, tz, 0, 0, fieldOverflow()
					}
				} else {
					// tm->tm_year = (tmfc.cc + 1) * 100 - tm->tm_year + 1;
					tmp := tmfc.CC + 1
					if tmp, ovf = mulS32(tmp, 100); ovf {
						return tm, 0, tz, 0, 0, fieldOverflow()
					}
					if tmp, ovf = subS32(tmp, tm.Year); ovf {
						return tm, 0, tz, 0, 0, fieldOverflow()
					}
					if tm.Year, ovf = addS32(tmp, 1); ovf {
						return tm, 0, tz, 0, 0, fieldOverflow()
					}
				}
			} else {
				// find century year for dates ending in "00"
				if tmfc.CC >= 0 {
					tm.Year = wrap32(tmfc.CC * 100)
				} else {
					tm.Year = wrap32(tmfc.CC*100 + 1)
				}
			}
		} else {
			// If a 4-digit year is provided, we use that and ignore CC.
			tm.Year = tmfc.Year
			if tmfc.BC != 0 {
				tm.Year = wrap32(-tm.Year)
			}
			// correct for our representation of BC years
			if tm.Year < 0 {
				tm.Year = wrap32(tm.Year + 1)
			}
		}
		fmask |= pgdt.DtkM(pgdt.Year)
	} else if tmfc.CC != 0 {
		// use first year of century
		if tmfc.BC != 0 {
			tmfc.CC = wrap32(-tmfc.CC)
		}
		var ovf bool
		if tmfc.CC >= 0 {
			// +1 because 21st century started in 2001
			// tm->tm_year = (tmfc.cc - 1) * 100 + 1;
			if tm.Year, ovf = mulS32(tmfc.CC-1, 100); ovf {
				return tm, 0, tz, 0, 0, fieldOverflow()
			}
			if tm.Year, ovf = addS32(tm.Year, 1); ovf {
				return tm, 0, tz, 0, 0, fieldOverflow()
			}
		} else {
			// +1 because year == 599 is 600 BC
			// tm->tm_year = tmfc.cc * 100 + 1;
			if tm.Year, ovf = mulS32(tmfc.CC, 100); ovf {
				return tm, 0, tz, 0, 0, fieldOverflow()
			}
			if tm.Year, ovf = addS32(tm.Year, 1); ovf {
				return tm, 0, tz, 0, 0, fieldOverflow()
			}
		}
		fmask |= pgdt.DtkM(pgdt.Year)
	}

	if tmfc.J != 0 {
		tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(tmfc.J)
		fmask |= pgdt.DtkDateM
	}

	if tmfc.WW != 0 {
		if tmfc.Mode == FROM_CHAR_DATE_ISOWEEK {
			// If tmfc.d is not set, then the date is left at the beginning of the ISO week (Monday).
			if tmfc.D != 0 {
				tm.Year, tm.Mon, tm.Mday = pgdt.IsoweekDate2Date(tmfc.WW, tmfc.D, tm.Year)
			} else {
				tm.Year, tm.Mon, tm.Mday = pgdt.Isoweek2Date(tmfc.WW, tm.Year)
			}
			fmask |= pgdt.DtkDateM
		} else {
			// tmfc.ddd = (tmfc.ww - 1) * 7 + 1;
			var o1, o2, o3 bool
			tmfc.DDD, o1 = subS32(tmfc.WW, 1)
			tmfc.DDD, o2 = mulS32(tmfc.DDD, 7)
			tmfc.DDD, o3 = addS32(tmfc.DDD, 1)
			if o1 || o2 || o3 {
				return tm, 0, tz, 0, 0, fieldOverflow()
			}
		}
	}

	if tmfc.W != 0 {
		// tmfc.dd = (tmfc.w - 1) * 7 + 1;
		var o1, o2, o3 bool
		tmfc.DD, o1 = subS32(tmfc.W, 1)
		tmfc.DD, o2 = mulS32(tmfc.DD, 7)
		tmfc.DD, o3 = addS32(tmfc.DD, 1)
		if o1 || o2 || o3 {
			return tm, 0, tz, 0, 0, fieldOverflow()
		}
	}
	if tmfc.DD != 0 {
		tm.Mday = tmfc.DD
		fmask |= pgdt.DtkM(pgdt.Day)
	}
	if tmfc.MM != 0 {
		tm.Mon = tmfc.MM
		fmask |= pgdt.DtkM(pgdt.Month)
	}

	if tmfc.DDD != 0 && (tm.Mon <= 1 || tm.Mday <= 1) {
		// The month and day field have not been set, so we use the day-of-year field to populate them.
		// Depending on the date mode, this field may be interpreted as a Gregorian day-of-year, or an ISO week
		// date day-of-year.
		if tm.Year == 0 && tmfc.BC == 0 {
			return tm, 0, tz, 0, 0, pgerr.New(pgerr.InvalidDatetimeFormat, "cannot calculate day of year without year information")
		}

		if tmfc.Mode == FROM_CHAR_DATE_ISOWEEK {
			// zeroth day of the ISO year, in Julian
			j0 := pgdt.Isoweek2J(tm.Year, 1) - 1

			tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(j0 + tmfc.DDD)
			fmask |= pgdt.DtkDateM
		} else {
			leap := 0
			if isleap(tm.Year) {
				leap = 1
			}
			y := &ysum[leap]

			i := 1
			for ; i <= pgdt.MonthsPerYear; i++ {
				if tmfc.DDD <= y[i] {
					break
				}
			}
			if tm.Mon <= 1 {
				tm.Mon = i
			}

			if tm.Mday <= 1 {
				tm.Mday = tmfc.DDD - y[i-1]
			}

			fmask |= pgdt.DtkM(pgdt.Month) | pgdt.DtkM(pgdt.Day)
		}
	}

	// fsec_t is an int32 in PostgreSQL 18.7
	if tmfc.MS != 0 {
		// *fsec += tmfc.ms * 1000;
		tmp, ovf := mulS32(tmfc.MS, 1000)
		if ovf {
			return tm, 0, tz, 0, 0, fieldOverflow()
		}
		sum, ovf := addS32(int(fsec), tmp)
		if ovf {
			return tm, 0, tz, 0, 0, fieldOverflow()
		}
		fsec = int64(sum)
	}
	if tmfc.US != 0 {
		fsec = int64(int32(fsec + int64(tmfc.US)))
	}
	fprec = tmfc.FF // fractional precision, if specified

	// Range-check date fields according to bit mask computed above
	if fmask != 0 {
		// We already dealt with AD/BC, so pass isjulian = true
		if dterr := pgdt.ValidateDate(fmask, true, false, false, &tm); dterr != 0 {
			// Force the error to be DTERR_FIELD_OVERFLOW even if ValidateDate said DTERR_MD_FIELD_OVERFLOW,
			// because we don't want to print an irrelevant hint about datestyle.
			return tm, 0, tz, 0, 0, fieldOverflow()
		}
	}

	// Range-check time fields too
	if tm.Hour < 0 || tm.Hour >= pgdt.HoursPerDay ||
		tm.Min < 0 || tm.Min >= pgdt.MinsPerHour ||
		tm.Sec < 0 || tm.Sec >= pgdt.SecsPerMinute ||
		fsec < 0 || fsec >= pgdt.UsecsPerSec {
		return tm, 0, tz, 0, 0, fieldOverflow()
	}

	// If timezone info was present, reduce it to a GMT offset. (We cannot do this until we've filled all of
	// the tm struct, since the zone's offset might be time-varying.)
	if tmfc.TZSign != 0 {
		// TZH and/or TZM fields
		if tmfc.TZH < 0 || tmfc.TZH > pgdt.MaxTZDispHour ||
			tmfc.TZM < 0 || tmfc.TZM >= pgdt.MinsPerHour {
			return tm, 0, tz, 0, 0, pgdt.DateTimeParseError(pgdt.DtErrTZDispOverflow, nil, dateTxt, "timestamp")
		}

		tz.HasTZ = true
		tz.GMTOffset = (tmfc.TZH*pgdt.MinsPerHour + tmfc.TZM) * pgdt.SecsPerMinute
		// note we are flipping the sign convention here
		if tmfc.TZSign > 0 {
			tz.GMTOffset = -tz.GMTOffset
		}
	} else if tmfc.HasTZ {
		// TZ field
		tz.HasTZ = true
		if tmfc.TZP == nil {
			// fixed-offset abbreviation; flip the sign convention
			tz.GMTOffset = -tmfc.GMTOffset
		} else {
			// dynamic-offset abbreviation, resolve using specified time
			tz.GMTOffset = tmfc.TZP.DetermineAbbrevOffset(&tm, tmfc.Abbrev)
		}
	}

	return tm, fsec, tz, fprec, flags, nil
}

// Flags that DCH_datetime_type returns (formatting.c:1053).
const (
	DCH_DATED = 0x01
	DCH_TIMED = 0x02
	DCH_ZONED = 0x04
)

// DCH_datetime_type is formatting.c:3853: the mask of date, time and zone patterns that the format nodes have.
func DCH_datetime_type(node []FormatNode) (flags uint32) {
	for _, n := range node {
		if n.Type != NODE_TYPE_ACTION {
			continue
		}
		switch n.Key.ID {
		case DCH_A_M, DCH_P_M, DCH_a_m, DCH_p_m, DCH_AM, DCH_PM, DCH_am, DCH_pm, DCH_HH, DCH_HH12, DCH_HH24, DCH_MI,
			DCH_SS, DCH_MS, DCH_US, DCH_FF1, DCH_FF2, DCH_FF3, DCH_FF4, DCH_FF5, DCH_FF6, DCH_SSSS:
			flags |= DCH_TIMED
		case DCH_tz, DCH_TZ, DCH_OF, DCH_TZH, DCH_TZM:
			flags |= DCH_ZONED
		case DCH_A_D, DCH_B_C, DCH_a_d, DCH_b_c, DCH_AD, DCH_BC, DCH_ad, DCH_bc, DCH_MONTH, DCH_Month, DCH_month,
			DCH_MON, DCH_Mon, DCH_mon, DCH_MM, DCH_DAY, DCH_Day, DCH_day, DCH_DY, DCH_Dy, DCH_dy, DCH_DDD, DCH_IDDD,
			DCH_DD, DCH_D, DCH_ID, DCH_WW, DCH_Q, DCH_CC, DCH_Y_YYY, DCH_YYYY, DCH_IYYY, DCH_YYY, DCH_IYY, DCH_YY,
			DCH_IY, DCH_Y, DCH_I, DCH_RM, DCH_rm, DCH_W, DCH_J:
			flags |= DCH_DATED
		}
	}
	return flags
}

// DatetimeFormatHasTZ is datetime_format_has_tz (formatting.c:4496): whether the format has a time zone pattern.
func DatetimeFormatHasTZ(fmtTxt string) (bool, error) {
	format, err := ParseDatetimeFormat(fmtTxt, false)
	if err != nil {
		return false, err
	}
	return DCH_datetime_type(format)&DCH_ZONED != 0, nil
}
