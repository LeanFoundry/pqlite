package pgfmt

import (
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The helpers of DCH_from_char, from formatting.c of PostgreSQL 18.7. A source string is a *string that the
// functions advance, as C advances a const char **. A node is a slice that starts at the current node: node[0]
// is n and node[1] is n + 1 of C; the list ends with a NODE_TYPE_END node.

// TmFromChar is formatting.c:427: the fields that DCH_from_char reads from a source string. A zero value is
// ZERO_tmfc.
type TmFromChar struct {
	Mode   FromCharDateMode
	HH     int
	PM     int
	MI     int
	SS     int
	SSSS   int
	D      int // stored as 1-7, Sunday = 1, 0 means missing
	DD     int
	DDD    int
	MM     int
	MS     int
	Year   int
	BC     int
	WW     int
	W      int
	CC     int
	J      int
	US     int
	YYSZ   int // is it YY or YYYY ?
	Clock  int // 12 or 24 hour clock?
	TZSign int // +1, -1, or 0 if no TZH/TZM fields
	TZH    int
	TZM    int
	FF     int // fractional precision

	HasTZ     bool       // was there a TZ field?
	GMTOffset int        // GMT offset of fixed-offset zone abbrev
	TZP       *pgdt.Zone // zone for dynamic abbrev
	Abbrev    string     // dynamic abbrev
}

// is_next_separator is formatting.c:2063: true if the next format picture is not a digit value.
func is_next_separator(n []FormatNode) bool {
	if n[0].Type == NODE_TYPE_END {
		return false
	}

	if n[0].Type == NODE_TYPE_ACTION && S_THth(n[0].Suffix) {
		return true
	}

	// Next node
	n = n[1:]

	// end of format string is treated like a non-digit separator
	if n[0].Type == NODE_TYPE_END {
		return true
	}

	if n[0].Type == NODE_TYPE_ACTION {
		if n[0].Key.IsDigit {
			return false
		}

		return true
	} else if len(n[0].Character) == 1 && n[0].Character[0] >= '0' && n[0].Character[0] <= '9' {
		return false
	}

	return true // some non-digit input (separator)
}

// adjust_partial_year_to_2020 is formatting.c:2097.
func adjust_partial_year_to_2020(year int) int {
	// Adjust all dates toward 2020; this is effectively what happens when we assume '70' is 1970 and '69' is
	// 2069.
	// Force 0-69 into the 2000's
	if year < 70 {
		return year + 2000
	} else if year < 100 {
		// Force 70-99 into the 1900's
		return year + 1900
	} else if year < 520 {
		// Force 100-519 into the 2000's
		return year + 2000
	} else if year < 1000 {
		// Force 520-999 into the 1000's
		return year + 1000
	}
	return year
}

// strspace_len is formatting.c:2121: the number of leading white-space bytes of str.
func strspace_len(str string) int {
	n := 0
	for n < len(str) && isspace(str[n]) {
		n++
	}
	return n
}

// from_char_set_mode is formatting.c:2143: it sets the date mode of a from-char conversion, and errors if the
// date mode has already been set and the caller attempts to set it to a conflicting mode.
func from_char_set_mode(tmfc *TmFromChar, mode FromCharDateMode) error {
	if mode != FROM_CHAR_DATE_NONE {
		if tmfc.Mode == FROM_CHAR_DATE_NONE {
			tmfc.Mode = mode
		} else if tmfc.Mode != mode {
			e := pgerr.New(pgerr.InvalidDatetimeFormat, "invalid combination of date conventions")
			e.Hint = "Do not mix Gregorian and ISO week date conventions in a formatting template."
			return e
		}
	}
	return nil
}

// from_char_set_int is formatting.c:2170: it sets *dest to value, and errors if *dest has previously been set
// to some other non-zero value.
func from_char_set_int(dest *int, value int, node []FormatNode) error {
	if *dest != 0 && *dest != value {
		e := pgerr.New(pgerr.InvalidDatetimeFormat, `conflicting values for "%s" field in formatting string`, node[0].Key.Name)
		e.Detail = "This value contradicts a previous setting for the same field type."
		return e
	}
	*dest = value
	return nil
}

// strtol10 is strtol(s, &endptr, 10) of the C locale: the value, clamped to the range of a 64-bit long with
// erange set when it overflows, and the rest of s after the number. Without digits the rest is s itself.
func strtol10(s string) (result int64, rest string, erange bool) {
	i := strspace_len(s)
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	limit := uint64(1<<63 - 1) // LONG_MAX, or -LONG_MIN
	if neg {
		limit++
	}
	var acc uint64
	for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		d := uint64(s[i] - '0')
		if erange || acc > (limit-d)/10 {
			erange = true
		} else {
			acc = acc*10 + d
		}
	}
	if i == start {
		return 0, s, false
	}
	switch {
	case erange && neg:
		result = -1 << 63
	case erange:
		result = 1<<63 - 1
	case neg:
		result = -int64(acc)
	default:
		result = int64(acc)
	}
	return result, s[i:], erange
}

// from_char_parse_int_len is formatting.c:2206: it reads a single integer from the source string, into *dest;
// a nil dest discards the result. In fixed-width mode (the node does not have the FM suffix), it consumes at
// most len characters, not counting leading white space. It returns the number of characters consumed.
func from_char_parse_int_len(dest *int, src *string, length int, node []FormatNode) (int, error) {
	init := *src

	// Skip any whitespace before parsing the integer.
	*src = (*src)[strspace_len(*src):]

	// Assert(len <= DCH_MAX_ITEM_SIZ)
	cp := *src
	if len(cp) > length {
		cp = cp[:length]
	}
	used := len(*src) // strlcpy returns the length of its source
	var result int64
	var erange bool

	if S_FM(node[0].Suffix) || is_next_separator(node) {
		// This node is in Fill Mode, or the next node is known to be a non-digit value, so we just slurp as
		// many characters as we can get.
		var rest string
		result, rest, erange = strtol10(init)
		*src = rest
	} else {
		// We need to pull exactly the number of characters given in 'len' out of the string, and convert those.
		if used < length {
			e := pgerr.New(pgerr.InvalidDatetimeFormat, `source string too short for "%s" formatting field`, node[0].Key.Name)
			e.Detail = fmt.Sprintf("Field requires %d characters, but only %d remain.", length, used)
			e.Hint = `If your source string is not fixed-width, try using the "FM" modifier.`
			return -1, e
		}

		var rest string
		result, rest, erange = strtol10(cp)
		used = len(cp) - len(rest)

		if used > 0 && used < length {
			e := pgerr.New(pgerr.InvalidDatetimeFormat, `invalid value "%s" for "%s"`, cp, node[0].Key.Name)
			e.Detail = fmt.Sprintf("Field requires %d characters, but only %d could be parsed.", length, used)
			e.Hint = `If your source string is not fixed-width, try using the "FM" modifier.`
			return -1, e
		}

		*src = (*src)[used:]
	}

	if len(*src) == len(init) {
		e := pgerr.New(pgerr.InvalidDatetimeFormat, `invalid value "%s" for "%s"`, cp, node[0].Key.Name)
		e.Detail = "Value must be an integer."
		return -1, e
	}

	if erange || result < -1<<31 || result > 1<<31-1 {
		e := pgerr.New(pgerr.DatetimeValueOutOfRange, `value for "%s" in source string is out of range`, node[0].Key.Name)
		e.Detail = fmt.Sprintf("Value must be in the range %d to %d.", int64(-1<<31), int64(1<<31-1))
		return -1, e
	}

	if dest != nil {
		if err := from_char_set_int(dest, int(result), node); err != nil {
			return -1, err
		}
	}

	return len(init) - len(*src), nil
}

// from_char_parse_int is formatting.c:2303: from_char_parse_int_len with the length of the format keyword as
// the expected length of the field.
func from_char_parse_int(dest *int, src *string, node []FormatNode) (int, error) {
	return from_char_parse_int_len(dest, src, node[0].Key.Len, node)
}

// seq_search_ascii is formatting.c:2321: the index of the first entry of array that is a case-insensitive
// match to the initial characters of name, and the length of the match; -1 and 0 for no match.
func seq_search_ascii(name string, array []string) (idx, length int) {
	// empty string can't match anything
	if len(name) == 0 {
		return -1, 0
	}

	// we handle first char specially to gain some speed
	firstc := pgAsciiTolower(name[0])

	for i, a := range array {
		// compare first chars
		if pgAsciiTolower(a[0]) != firstc {
			continue
		}

		// compare rest of string
		p, n := 1, 1
		for ; ; p, n = p+1, n+1 {
			// return success if we matched whole array entry
			if p == len(a) {
				return i, n
			}
			// else, must have another character in "name" ...
			if n == len(name) {
				break
			}
			// ... and it must match
			if pgAsciiTolower(a[p]) != pgAsciiTolower(name[n]) {
				break
			}
		}
	}

	return -1, 0
}

// from_char_seq_search is formatting.c:2572: it searches array for an entry that matches the first characters
// of *src case-insensitively, and on a match returns the index and advances *src past it. The TM modifier
// makes C search localized arrays with seq_search_localized (formatting.c:2413); in the C locale these are the
// same English names, and its exact-case pass, case folding and length search find the same entry and length
// as seq_search_ascii, so the one function serves both.
func from_char_seq_search(src *string, array []string, node []FormatNode) (int, error) {
	idx, length := seq_search_ascii(*src, array)

	if length <= 0 {
		// In the error report, truncate the string at the next whitespace (if any) to avoid including
		// irrelevant data.
		cp := *src
		for i := 0; i < len(cp); i++ {
			if scanner_isspace(cp[i]) {
				cp = cp[:i]
				break
			}
		}

		e := pgerr.New(pgerr.InvalidDatetimeFormat, `invalid value "%s" for "%s"`, cp, node[0].Key.Name)
		e.Detail = "The given value did not match any of the allowed values for this field."
		return -1, e
	}
	*src = (*src)[length:]
	return idx, nil
}

// scanner_isspace is scansup.c:116: the white space of the SQL scanner.
func scanner_isspace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
