package pgfmt

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// FmtTm is struct fmt_tm (formatting.c:496): almost the classic tm struct, but with a 64-bit hour, which an
// interval needs. Year is the year of pg_tm (1 BC is 0), or the years of an interval. GmtOff is in seconds east
// of Greenwich.
type FmtTm struct {
	Sec, Min int
	Hour     int64
	Mday     int
	Mon      int
	Year     int
	Wday     int
	Yday     int
	GmtOff   int
}

// TmToChar is formatting.c:509. Fsec is the fractional seconds in microseconds; Tzn is the time zone
// abbreviation, empty for none (C has NULL, which prints the same as an empty name).
type TmToChar struct {
	Tm   FmtTm
	Fsec int32
	Tzn  string
}

// ZERO_tm and ZERO_tmtc (formatting.c:535, 541): all zero but the day and the month, which are 1.
func ZERO_tmtc() TmToChar {
	return TmToChar{Tm: FmtTm{Mday: 1, Mon: 1}}
}

// ADJUST_YEAR is formatting.c:195: There is no 0 AD. Years go from 1 BC to 1 AD, so we make it positive and map
// year == -1 to year zero, and shift all negative years up one. For interval years, we just return the year.
func ADJUST_YEAR(year int, isInterval bool) int {
	if isInterval {
		return year
	}
	if year <= 0 {
		return -(year - 1)
	}
	return year
}

// errInvalidForInterval is INVALID_FOR_INTERVAL (formatting.c:552).
func errInvalidForInterval() error {
	e := pgerr.New(pgerr.InvalidDatetimeFormat, "invalid format specification for an interval value")
	e.Hint = "Intervals are not tied to specific calendar dates."
	return e
}

// zeroPad is sprintf("%0*lld", width, v): v in at least width characters, zero-padded after the sign.
func zeroPad(v int64, width int) string {
	neg := v < 0
	var digits string
	if neg {
		digits = strconv.FormatUint(uint64(-v), 10) // also right for the most negative value
	} else {
		digits = strconv.FormatInt(v, 10)
	}
	w := width
	if neg {
		w--
	}
	if pad := w - len(digits); pad > 0 {
		digits = strings.Repeat("0", pad) + digits
	}
	if neg {
		return "-" + digits
	}
	return digits
}

// padRight is sprintf("%*s", -width, s) for width > 0, and the bare string for 0 (the FM case).
func padRight(s string, width int) string {
	if pad := width - len(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// widthFM is S_FM(n->suffix) ? 0 : w.
func widthFM(suffix uint8, w int) int {
	if S_FM(suffix) {
		return 0
	}
	return w
}

// DCH_to_char is formatting.c:2618: it formats in by the list of nodes. The localized names are those of the C
// locale, which are the English ones (D4 of the plan), so the TM suffix selects the same names as without it,
// without the blank padding; a name never exceeds the length limit of C ("localized string format value too
// long"), so that error is not ported.
func DCH_to_char(node []FormatNode, isInterval bool, in *TmToChar) (string, error) {
	tm := &in.Tm
	var s strings.Builder

	for ni := range node {
		n := &node[ni]
		if n.Type == NODE_TYPE_END {
			break
		}
		if n.Type != NODE_TYPE_ACTION {
			s.WriteString(n.Character)
			continue
		}

		// th appends the ordinal suffix to the number just formatted.
		th := func(num string) string {
			if S_THth(n.Suffix) {
				// every call passes digits, so str_numth cannot fail
				if t, err := str_numth(num, S_TH_TYPE(n.Suffix)); err == nil {
					return t
				}
			}
			return num
		}
		// name is the month or day name of the C locale in the case of the keyword; with TM it is not padded.
		name := func(full string, pad int, conv func(string) string) string {
			full = conv(full)
			if S_TM(n.Suffix) {
				return full
			}
			return padRight(full, widthFM(n.Suffix, pad))
		}
		ident := func(s string) string { return s }

		switch n.Key.ID {
		case DCH_A_M, DCH_P_M:
			if tm.Hour%pgdt.HoursPerDay >= pgdt.HoursPerDay/2 {
				s.WriteString("P.M.")
			} else {
				s.WriteString("A.M.")
			}
		case DCH_AM, DCH_PM:
			if tm.Hour%pgdt.HoursPerDay >= pgdt.HoursPerDay/2 {
				s.WriteString("PM")
			} else {
				s.WriteString("AM")
			}
		case DCH_a_m, DCH_p_m:
			if tm.Hour%pgdt.HoursPerDay >= pgdt.HoursPerDay/2 {
				s.WriteString("p.m.")
			} else {
				s.WriteString("a.m.")
			}
		case DCH_am, DCH_pm:
			if tm.Hour%pgdt.HoursPerDay >= pgdt.HoursPerDay/2 {
				s.WriteString("pm")
			} else {
				s.WriteString("am")
			}
		case DCH_HH, DCH_HH12:
			// display time as shown on a 12-hour clock, even for intervals
			w := 2
			if tm.Hour < 0 {
				w = 3
			}
			v := tm.Hour % (pgdt.HoursPerDay / 2)
			if v == 0 {
				v = pgdt.HoursPerDay / 2
			}
			s.WriteString(th(zeroPad(v, widthFM(n.Suffix, w))))
		case DCH_HH24:
			w := 2
			if tm.Hour < 0 {
				w = 3
			}
			s.WriteString(th(zeroPad(tm.Hour, widthFM(n.Suffix, w))))
		case DCH_MI:
			w := 2
			if tm.Min < 0 {
				w = 3
			}
			s.WriteString(th(zeroPad(int64(tm.Min), widthFM(n.Suffix, w))))
		case DCH_SS:
			w := 2
			if tm.Sec < 0 {
				w = 3
			}
			s.WriteString(th(zeroPad(int64(tm.Sec), widthFM(n.Suffix, w))))

		case DCH_FF1: // tenth of second
			s.WriteString(th(zeroPad(int64(in.Fsec/100000), 1)))
		case DCH_FF2: // hundredth of second
			s.WriteString(th(zeroPad(int64(in.Fsec/10000), 2)))
		case DCH_FF3, DCH_MS: // millisecond
			s.WriteString(th(zeroPad(int64(in.Fsec/1000), 3)))
		case DCH_FF4: // tenth of a millisecond
			s.WriteString(th(zeroPad(int64(in.Fsec/100), 4)))
		case DCH_FF5: // hundredth of a millisecond
			s.WriteString(th(zeroPad(int64(in.Fsec/10), 5)))
		case DCH_FF6, DCH_US: // microsecond
			s.WriteString(th(zeroPad(int64(in.Fsec), 6)))

		case DCH_SSSS:
			s.WriteString(th(strconv.FormatInt(tm.Hour*pgdt.SecsPerHour+int64(tm.Min)*pgdt.SecsPerMinute+int64(tm.Sec), 10)))
		case DCH_tz, DCH_TZ:
			if isInterval {
				return "", errInvalidForInterval()
			}
			if in.Tzn != "" {
				// We assume here that timezone abbreviations aren't localized, so ASCII-only downcasing is
				// sufficient.
				p := in.Tzn
				if n.Key.ID == DCH_tz {
					p = asc_tolower(p)
				}
				if len(p) > n.Key.Len*DCH_MAX_ITEM_SIZ {
					return "", pgerr.New(pgerr.DatetimeFieldOverflow, "time zone format value too long")
				}
				s.WriteString(p)
			}
		case DCH_TZH:
			if isInterval {
				return "", errInvalidForInterval()
			}
			sign := "+"
			if tm.GmtOff < 0 {
				sign = "-"
			}
			s.WriteString(sign + zeroPad(int64(absInt(tm.GmtOff)/pgdt.SecsPerHour), 2))
		case DCH_TZM:
			if isInterval {
				return "", errInvalidForInterval()
			}
			s.WriteString(zeroPad(int64((absInt(tm.GmtOff)%pgdt.SecsPerHour)/pgdt.SecsPerMinute), 2))
		case DCH_OF:
			if isInterval {
				return "", errInvalidForInterval()
			}
			sign := "+"
			if tm.GmtOff < 0 {
				sign = "-"
			}
			s.WriteString(sign + zeroPad(int64(absInt(tm.GmtOff)/pgdt.SecsPerHour), widthFM(n.Suffix, 2)))
			if absInt(tm.GmtOff)%pgdt.SecsPerHour != 0 {
				s.WriteString(":" + zeroPad(int64((absInt(tm.GmtOff)%pgdt.SecsPerHour)/pgdt.SecsPerMinute), 2))
			}
		case DCH_A_D, DCH_B_C:
			if isInterval {
				return "", errInvalidForInterval()
			}
			if tm.Year <= 0 {
				s.WriteString("B.C.")
			} else {
				s.WriteString("A.D.")
			}
		case DCH_AD, DCH_BC:
			if isInterval {
				return "", errInvalidForInterval()
			}
			if tm.Year <= 0 {
				s.WriteString("BC")
			} else {
				s.WriteString("AD")
			}
		case DCH_a_d, DCH_b_c:
			if isInterval {
				return "", errInvalidForInterval()
			}
			if tm.Year <= 0 {
				s.WriteString("b.c.")
			} else {
				s.WriteString("a.d.")
			}
		case DCH_ad, DCH_bc:
			if isInterval {
				return "", errInvalidForInterval()
			}
			if tm.Year <= 0 {
				s.WriteString("bc")
			} else {
				s.WriteString("ad")
			}
		case DCH_MONTH, DCH_Month, DCH_month, DCH_MON, DCH_Mon, DCH_mon:
			if isInterval {
				return "", errInvalidForInterval()
			}
			if tm.Mon == 0 {
				break
			}
			switch n.Key.ID {
			case DCH_MONTH:
				s.WriteString(name(months_full[tm.Mon-1], 9, asc_toupper))
			case DCH_Month:
				s.WriteString(name(months_full[tm.Mon-1], 9, ident))
			case DCH_month:
				s.WriteString(name(months_full[tm.Mon-1], 9, asc_tolower))
			case DCH_MON:
				s.WriteString(asc_toupper(months[tm.Mon-1]))
			case DCH_Mon:
				s.WriteString(months[tm.Mon-1])
			case DCH_mon:
				s.WriteString(asc_tolower(months[tm.Mon-1]))
			}
		case DCH_MM:
			w := 2
			if tm.Mon < 0 {
				w = 3
			}
			s.WriteString(th(zeroPad(int64(tm.Mon), widthFM(n.Suffix, w))))
		case DCH_DAY, DCH_Day, DCH_day, DCH_DY, DCH_Dy, DCH_dy:
			if isInterval {
				return "", errInvalidForInterval()
			}
			switch n.Key.ID {
			case DCH_DAY:
				s.WriteString(name(days[tm.Wday], 9, asc_toupper))
			case DCH_Day:
				s.WriteString(name(days[tm.Wday], 9, ident))
			case DCH_day:
				s.WriteString(name(days[tm.Wday], 9, asc_tolower))
			case DCH_DY:
				s.WriteString(asc_toupper(days_short[tm.Wday]))
			case DCH_Dy:
				s.WriteString(days_short[tm.Wday])
			case DCH_dy:
				s.WriteString(asc_tolower(days_short[tm.Wday]))
			}
		case DCH_DDD, DCH_IDDD:
			v := tm.Yday
			if n.Key.ID != DCH_DDD {
				v = pgdt.Date2IsoYearDay(tm.Year, tm.Mon, tm.Mday)
			}
			s.WriteString(th(zeroPad(int64(v), widthFM(n.Suffix, 3))))
		case DCH_DD:
			s.WriteString(th(zeroPad(int64(tm.Mday), widthFM(n.Suffix, 2))))
		case DCH_D:
			if isInterval {
				return "", errInvalidForInterval()
			}
			s.WriteString(th(strconv.Itoa(tm.Wday + 1)))
		case DCH_ID:
			if isInterval {
				return "", errInvalidForInterval()
			}
			v := tm.Wday
			if v == 0 {
				v = 7
			}
			s.WriteString(th(strconv.Itoa(v)))
		case DCH_WW:
			s.WriteString(th(zeroPad(int64((tm.Yday-1)/7+1), widthFM(n.Suffix, 2))))
		case DCH_IW:
			s.WriteString(th(zeroPad(int64(pgdt.Date2IsoWeek(tm.Year, tm.Mon, tm.Mday)), widthFM(n.Suffix, 2))))
		case DCH_Q:
			if tm.Mon == 0 {
				break
			}
			s.WriteString(th(strconv.Itoa((tm.Mon-1)/3 + 1)))
		case DCH_CC:
			var i int
			if isInterval { // straight calculation
				i = tm.Year / 100
			} else if tm.Year > 0 {
				// Century 20 == 1901 - 2000
				i = (tm.Year-1)/100 + 1
			} else {
				// Century 6BC == 600BC - 501BC
				i = tm.Year/100 - 1
			}
			if i <= 99 && i >= -99 {
				w := 2
				if i < 0 {
					w = 3
				}
				s.WriteString(th(zeroPad(int64(i), widthFM(n.Suffix, w))))
			} else {
				s.WriteString(th(strconv.Itoa(i)))
			}
		case DCH_Y_YYY:
			y := ADJUST_YEAR(tm.Year, isInterval)
			i := y / 1000
			s.WriteString(th(strconv.Itoa(i) + "," + zeroPad(int64(y-i*1000), 3)))
		case DCH_YYYY, DCH_IYYY:
			s.WriteString(th(zeroPad(int64(yearOf(tm, n.Key.ID == DCH_YYYY, isInterval)), widthFM(n.Suffix, yearWidth(tm, isInterval, 4)))))
		case DCH_YYY, DCH_IYY:
			s.WriteString(th(zeroPad(int64(yearOf(tm, n.Key.ID == DCH_YYY, isInterval)%1000), widthFM(n.Suffix, yearWidth(tm, isInterval, 3)))))
		case DCH_YY, DCH_IY:
			s.WriteString(th(zeroPad(int64(yearOf(tm, n.Key.ID == DCH_YY, isInterval)%100), widthFM(n.Suffix, yearWidth(tm, isInterval, 2)))))
		case DCH_Y, DCH_I:
			s.WriteString(th(zeroPad(int64(yearOf(tm, n.Key.ID == DCH_Y, isInterval)%10), 1)))
		case DCH_RM, DCH_rm:
			// For intervals, values like '12 month' will be reduced to 0 month and some years. These should be
			// processed.
			if tm.Mon == 0 && tm.Year == 0 {
				break
			}
			months := rm_months_upper
			if n.Key.ID != DCH_RM {
				months = rm_months_lower
			}

			// Compute the position in the roman-numeral array. Note that the contents of the array are
			// reversed, December being first and January last.
			var mon int
			switch {
			case tm.Mon == 0:
				// This case is special, and tracks the case of full interval years.
				if tm.Year >= 0 {
					mon = 0
				} else {
					mon = pgdt.MonthsPerYear - 1
				}
			case tm.Mon < 0:
				// Negative case. In this case, the calculation is reversed, where -1 means December, -2
				// November, etc.
				mon = -1 * (tm.Mon + 1)
			default:
				// Common case, with a strictly positive value. The position in the array matches with the
				// value of tm_mon.
				mon = pgdt.MonthsPerYear - tm.Mon
			}
			s.WriteString(padRight(months[mon], widthFM(n.Suffix, 4)))
		case DCH_W:
			s.WriteString(th(strconv.Itoa((tm.Mday-1)/7 + 1)))
		case DCH_J:
			s.WriteString(th(strconv.Itoa(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday))))
		}
	}
	return s.String(), nil
}

// yearOf is the year of the YYYY family: the adjusted year, or for the I forms the adjusted ISO year of the
// date (formatting.c:3132-3189).
func yearOf(tm *FmtTm, gregorian, isInterval bool) int {
	if gregorian {
		return ADJUST_YEAR(tm.Year, isInterval)
	}
	return ADJUST_YEAR(pgdt.Date2IsoYear(tm.Year, tm.Mon, tm.Mday), isInterval)
}

// yearWidth is the width of the YYYY family: w, or w + 1 when the adjusted year of the date is negative.
func yearWidth(tm *FmtTm, isInterval bool, w int) int {
	if ADJUST_YEAR(tm.Year, isInterval) >= 0 {
		return w
	}
	return w + 1
}

// datetime_to_char_body is formatting.c:4057: parse fmt, then format tmtc by it.
func datetime_to_char_body(tmtc *TmToChar, fmt string, isInterval bool) (string, error) {
	format, err := parse_format(fmt, DCH_keywords, DCH_suff, DCH_index, DCH_FLAG, nil)
	if err != nil {
		return "", err
	}
	return DCH_to_char(format, isInterval, tmtc)
}

// TimestampToChar is the part of timestamp_to_char and timestamptz_to_char (formatting.c:4126, 4161) that
// follows timestamp2tm: tt, fsec and zone are its results.
func TimestampToChar(tt pgdt.Tm, fsec int64, fmt string) (string, error) {
	tmtc := ZERO_tmtc()

	// calculate wday and yday, because timestamp2tm doesn't
	thisdate := pgdt.Date2J(tt.Year, tt.Mon, tt.Mday)
	tt.Wday = (thisdate + 1) % 7
	tt.Yday = thisdate - pgdt.Date2J(tt.Year, 1, 1) + 1

	tm := &tmtc.Tm // COPY_tm
	tm.Sec, tm.Min, tm.Hour = tt.Sec, tt.Min, int64(tt.Hour)
	tm.Mday, tm.Mon, tm.Year = tt.Mday, tt.Mon, tt.Year
	tm.Wday, tm.Yday, tm.GmtOff = tt.Wday, tt.Yday, tt.GmtOff
	tmtc.Fsec = int32(fsec)
	tmtc.Tzn = tt.Zone
	return datetime_to_char_body(&tmtc, fmt, false)
}

// IntervalToChar is interval_to_char (formatting.c:4202) for a finite interval and a non-empty fmt.
func IntervalToChar(span pgdt.Interval, fmt string) (string, error) {
	tmtc := ZERO_tmtc()
	tm := &tmtc.Tm

	itm := pgdt.Interval2Itm(span)
	tmtc.Fsec = int32(itm.Usec)
	tm.Sec = itm.Sec
	tm.Min = itm.Min
	tm.Hour = itm.Hour
	tm.Mday = itm.Mday
	tm.Mon = itm.Mon
	tm.Year = itm.Year

	// wday is meaningless, yday approximates the total span in days (DAYS_PER_MONTH is 30); C computes it in int,
	// which wraps
	tm.Yday = int(int32((int32(tm.Year)*pgdt.MonthsPerYear+int32(tm.Mon))*30 + int32(tm.Mday)))

	return datetime_to_char_body(&tmtc, fmt, true)
}
