package pgfmt

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// skip_THth is the macro SKIP_THth (formatting.c:2016): the two characters of an ordinal suffix, as far as
// there are any.
func skip_THth(s *string, suffix uint8) {
	if S_THth(suffix) {
		skip_char(s)
		skip_char(s)
	}
}

// skip_char is `if (*s) s += pg_mblen_cstr(s)`.
func skip_char(s *string) {
	if len(*s) > 0 {
		*s = (*s)[mblen(*s):]
	}
}

// sscanf_Y_YYY is sscanf(s, "%d,%03d%n", &millennia, &years, &nch) of glibc (formatting.c:3714): the number of
// conversions made (0 to 2), the two values, and the bytes consumed. %d skips white space, takes a sign and
// as many digits as there are, and stores the value of strtol cut to an int; %03d takes at most 3
// characters, the sign among them.
func sscanf_Y_YYY(s string) (matched, millennia, years, nch int) {
	// number is the end of the optionally signed decimal number at s[i:], of at most width bytes when width
	// is not 0, or -1 if there is none.
	number := func(i, width int) int {
		end := i
		if end < len(s) && (s[end] == '+' || s[end] == '-') {
			end++
		}
		start := end
		for end < len(s) && s[end] >= '0' && s[end] <= '9' && (width == 0 || end-i < width) {
			end++
		}
		if end == start {
			return -1
		}
		return end
	}
	i := strspace_len(s)
	end := number(i, 0)
	if end < 0 {
		return 0, 0, 0, 0
	}
	m, _, _ := strtol10(s[i:end])
	millennia = int(int32(m))
	i = end
	if i >= len(s) || s[i] != ',' {
		return 1, millennia, 0, 0
	}
	i++
	i += strspace_len(s[i:])
	end = number(i, 3)
	if end < 0 {
		return 1, millennia, 0, 0
	}
	y, _, _ := strtol10(s[i:end])
	return 2, millennia, int(y), end
}

// DCH_from_char is formatting.c:3280: it reads the fields of the format nodes from the string in into out. session
// is the session zone and abbrevs the timezone_abbreviations setting, which the TZ pattern needs. std is the
// standard (jsonpath) mode, which matches the separators and the characters of the format exactly and refuses an
// input that is too short or has trailing characters.
func DCH_from_char(node []FormatNode, in string, out *TmFromChar, session *pgdt.Zone, abbrevs string, std bool) error {
	s := in
	var value int
	fx_mode := std

	// number of extra skipped characters (more than given in format string)
	extra_skip := 0

	ni := 0
	for ; node[ni].Type != NODE_TYPE_END && len(s) > 0; ni++ {
		n := node[ni:]

		// Ignore spaces at the beginning of the string and before fields when not in FX (fixed width) mode.
		if !fx_mode && (n[0].Type != NODE_TYPE_ACTION || n[0].Key.ID != DCH_FX) &&
			(n[0].Type == NODE_TYPE_ACTION || ni == 0) {
			for len(s) > 0 && isspace(s[0]) {
				s = s[1:]
				extra_skip++
			}
		}

		if n[0].Type == NODE_TYPE_SPACE || n[0].Type == NODE_TYPE_SEPARATOR {
			if std {
				// Standard mode requires strict matching between format string separators/spaces and input
				// string.
				if s[0] != n[0].Character[0] {
					return pgerr.New(pgerr.InvalidDatetimeFormat, `unmatched format separator "%c"`, n[0].Character[0])
				}
				s = s[1:]
			} else if !fx_mode {
				// In non FX (fixed format) mode one format string space or separator match to one space or
				// separator in input string. Or match nothing if there is no space or separator in the
				// current position of input string.
				extra_skip--
				if len(s) > 0 && (isspace(s[0]) || is_separator_char(s)) {
					s = s[1:]
					extra_skip++
				}
			} else {
				// In FX mode, on format string space or separator we consume exactly one character from
				// input string. Notice we don't insist that the consumed character match the format's
				// character.
				skip_char(&s)
			}
			continue
		} else if n[0].Type != NODE_TYPE_ACTION {
			// Text character, so consume one character from input string. Notice we don't insist that the
			// consumed character match the format's character.
			if !fx_mode {
				// In non FX mode we might have skipped some extra characters (more than specified in
				// format string) before. In this case we don't skip input string character, because it
				// might be part of field.
				if extra_skip > 0 {
					extra_skip--
				} else {
					skip_char(&s)
				}
			} else {
				// Standard mode requires strict match of format characters.
				if chlen := mblen(s); std && n[0].Type == NODE_TYPE_CHAR && s[:chlen] != n[0].Character {
					return pgerr.New(pgerr.InvalidDatetimeFormat, `unmatched format character "%s"`, n[0].Character)
				}
				skip_char(&s)
			}
			continue
		}

		if err := from_char_set_mode(out, n[0].Key.DateMode); err != nil {
			return err
		}

		var err error
		switch n[0].Key.ID {
		case DCH_FX:
			fx_mode = true
		case DCH_A_M, DCH_P_M, DCH_a_m, DCH_p_m:
			if value, err = from_char_seq_search(&s, ampm_strings_long, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.PM, value%2, n); err != nil {
				return err
			}
			out.Clock = CLOCK_12_HOUR
		case DCH_AM, DCH_PM, DCH_am, DCH_pm:
			if value, err = from_char_seq_search(&s, ampm_strings, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.PM, value%2, n); err != nil {
				return err
			}
			out.Clock = CLOCK_12_HOUR
		case DCH_HH, DCH_HH12:
			if _, err = from_char_parse_int_len(&out.HH, &s, 2, n); err != nil {
				return err
			}
			out.Clock = CLOCK_12_HOUR
			skip_THth(&s, n[0].Suffix)
		case DCH_HH24:
			if _, err = from_char_parse_int_len(&out.HH, &s, 2, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_MI:
			if _, err = from_char_parse_int(&out.MI, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_SS:
			if _, err = from_char_parse_int(&out.SS, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_MS: // millisecond
			var length int
			if length, err = from_char_parse_int_len(&out.MS, &s, 3, n); err != nil {
				return err
			}

			// 25 is 0.25 and 250 is 0.25 too; 025 is 0.025 and not 0.25
			switch length {
			case 1:
				out.MS *= 100
			case 2:
				out.MS *= 10
			}

			skip_THth(&s, n[0].Suffix)
		case DCH_FF1, DCH_FF2, DCH_FF3, DCH_FF4, DCH_FF5, DCH_FF6, DCH_US:
			// FF1 to FF6 set the precision, and read like US
			if n[0].Key.ID != DCH_US {
				out.FF = n[0].Key.ID - DCH_FF1 + 1
			}
			width := out.FF
			if n[0].Key.ID == DCH_US {
				width = 6
			}
			var length int
			if length, err = from_char_parse_int_len(&out.US, &s, width, n); err != nil {
				return err
			}

			switch length {
			case 1:
				out.US *= 100000
			case 2:
				out.US *= 10000
			case 3:
				out.US *= 1000
			case 4:
				out.US *= 100
			case 5:
				out.US *= 10
			}

			skip_THth(&s, n[0].Suffix)
		case DCH_SSSS:
			if _, err = from_char_parse_int(&out.SSSS, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_tz, DCH_TZ, DCH_OF:
			if n[0].Key.ID != DCH_OF {
				tzlen, offset, tz := pgdt.DecodeTimezoneAbbrevPrefix(s, session, abbrevs)
				out.GMTOffset, out.TZP = offset, tz
				if tzlen > 0 {
					out.HasTZ = true
					// we only need the zone abbrev for DYNTZ case
					if out.TZP != nil {
						out.Abbrev = s[:tzlen]
					}
					out.TZSign = 0 // drop any earlier TZH/TZM info
					s = s[tzlen:]
					break
				} else if len(s) > 0 && (s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z') {
					// It doesn't match any abbreviation, but it starts with a letter. OF format certainly
					// won't succeed; assume it's a misspelled abbreviation and complain accordingly.
					e := pgerr.New(pgerr.InvalidDatetimeFormat, `invalid value "%s" for "%s"`, s, n[0].Key.Name)
					e.Detail = "Time zone abbreviation is not recognized."
					return e
				}
				// otherwise parse it like OF
			}
			// OF is equivalent to TZH or TZH:TZM; see TZH comments below
			out.TZSign = tzsign_from_char(&s, in, extra_skip)
			if _, err = from_char_parse_int_len(&out.TZH, &s, 2, n); err != nil {
				return err
			}
			if len(s) > 0 && s[0] == ':' {
				s = s[1:]
				if _, err = from_char_parse_int_len(&out.TZM, &s, 2, n); err != nil {
					return err
				}
			}
		case DCH_TZH:
			// Value of TZH might be negative. And the issue is that we might swallow minus sign as the
			// separator. So, if we have skipped more characters than specified in the format string, then we
			// consider prepending last skipped minus to TZH.
			out.TZSign = tzsign_from_char(&s, in, extra_skip)
			if _, err = from_char_parse_int_len(&out.TZH, &s, 2, n); err != nil {
				return err
			}
		case DCH_TZM:
			// assign positive timezone sign if TZH was not seen before
			if out.TZSign == 0 {
				out.TZSign = +1
			}
			if _, err = from_char_parse_int_len(&out.TZM, &s, 2, n); err != nil {
				return err
			}
		case DCH_A_D, DCH_B_C, DCH_a_d, DCH_b_c:
			if value, err = from_char_seq_search(&s, adbc_strings_long, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.BC, value%2, n); err != nil {
				return err
			}
		case DCH_AD, DCH_BC, DCH_ad, DCH_bc:
			if value, err = from_char_seq_search(&s, adbc_strings, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.BC, value%2, n); err != nil {
				return err
			}
		case DCH_MONTH, DCH_Month, DCH_month:
			if value, err = from_char_seq_search(&s, months_full, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.MM, value+1, n); err != nil {
				return err
			}
		case DCH_MON, DCH_Mon, DCH_mon:
			if value, err = from_char_seq_search(&s, months, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.MM, value+1, n); err != nil {
				return err
			}
		case DCH_MM:
			if _, err = from_char_parse_int(&out.MM, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_DAY, DCH_Day, DCH_day:
			if value, err = from_char_seq_search(&s, days, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.D, value, n); err != nil {
				return err
			}
			out.D++
		case DCH_DY, DCH_Dy, DCH_dy:
			if value, err = from_char_seq_search(&s, days_short, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.D, value, n); err != nil {
				return err
			}
			out.D++
		case DCH_DDD:
			if _, err = from_char_parse_int(&out.DDD, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_IDDD:
			if _, err = from_char_parse_int_len(&out.DDD, &s, 3, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_DD:
			if _, err = from_char_parse_int(&out.DD, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_D:
			if _, err = from_char_parse_int(&out.D, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_ID:
			if _, err = from_char_parse_int_len(&out.D, &s, 1, n); err != nil {
				return err
			}
			// Shift numbering to match Gregorian where Sunday = 1
			out.D++
			if out.D > 7 {
				out.D = 1
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_WW, DCH_IW:
			if _, err = from_char_parse_int(&out.WW, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_Q:
			// We ignore 'Q' when converting to date because it is unclear which date in the quarter to use,
			// and some people specify both quarter and month, so if it was honored it might conflict with
			// the supplied month. That is also why we don't throw an error.
			//
			// We still parse the source string for an integer, but it isn't stored anywhere in 'out'.
			if _, err = from_char_parse_int(nil, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_CC:
			if _, err = from_char_parse_int(&out.CC, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_Y_YYY:
			matched, millennia, years, nch := sscanf_Y_YYY(s)
			if matched < 2 {
				return pgerr.New(pgerr.InvalidDatetimeFormat, `invalid value "%s" for "%s"`, s, "Y,YYY")
			}

			// years += (millennia * 1000);
			m := int64(millennia) * 1000
			y := int64(years) + m
			if m != int64(int32(m)) || y != int64(int32(y)) {
				return pgerr.New(pgerr.DatetimeFieldOverflow, `value for "%s" in source string is out of range`, "Y,YYY")
			}

			if err = from_char_set_int(&out.Year, int(y), n); err != nil {
				return err
			}
			out.YYSZ = 4
			s = s[nch:]
			skip_THth(&s, n[0].Suffix)
		case DCH_YYYY, DCH_IYYY:
			if _, err = from_char_parse_int(&out.Year, &s, n); err != nil {
				return err
			}
			out.YYSZ = 4
			skip_THth(&s, n[0].Suffix)
		case DCH_YYY, DCH_IYY, DCH_YY, DCH_IY, DCH_Y, DCH_I:
			var length int
			if length, err = from_char_parse_int(&out.Year, &s, n); err != nil {
				return err
			}
			if length < 4 {
				out.Year = adjust_partial_year_to_2020(out.Year)
			}
			switch n[0].Key.ID {
			case DCH_YYY, DCH_IYY:
				out.YYSZ = 3
			case DCH_YY, DCH_IY:
				out.YYSZ = 2
			default:
				out.YYSZ = 1
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_RM, DCH_rm:
			if value, err = from_char_seq_search(&s, rm_months_lower, n); err != nil {
				return err
			}
			if err = from_char_set_int(&out.MM, pgdt.MonthsPerYear-value, n); err != nil {
				return err
			}
		case DCH_W:
			if _, err = from_char_parse_int(&out.W, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		case DCH_J:
			if _, err = from_char_parse_int(&out.J, &s, n); err != nil {
				return err
			}
			skip_THth(&s, n[0].Suffix)
		}

		// Ignore all spaces after fields
		if !fx_mode {
			extra_skip = 0
			for len(s) > 0 && isspace(s[0]) {
				s = s[1:]
				extra_skip++
			}
		}
	}

	// Standard parsing mode doesn't allow unmatched format patterns or trailing characters in the input string.
	if std {
		if node[ni].Type != NODE_TYPE_END {
			return pgerr.New(pgerr.InvalidDatetimeFormat, "input string is too short for datetime format")
		}
		for len(s) > 0 && isspace(s[0]) {
			s = s[1:]
		}
		if len(s) > 0 {
			return pgerr.New(pgerr.InvalidDatetimeFormat, "trailing characters remain in input string after datetime format")
		}
	}
	return nil
}

// tzsign_from_char is the sign of TZH and OF (formatting.c:3517 and 3566): a '+', '-' or ' ' at *s is the sign
// and is consumed. Without one the sign is that of a '-' that the pattern before swallowed as a separator,
// which is the character before *s when more characters than the format string gave were skipped.
func tzsign_from_char(s *string, in string, extra_skip int) int {
	if len(*s) > 0 && ((*s)[0] == '+' || (*s)[0] == '-' || (*s)[0] == ' ') {
		sign := +1
		if (*s)[0] == '-' {
			sign = -1
		}
		*s = (*s)[1:]
		return sign
	}
	if p := len(in) - len(*s); extra_skip > 0 && p > 0 && in[p-1] == '-' {
		return -1
	}
	return +1
}
