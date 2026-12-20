package pgfmt

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The error texts are those of PostgreSQL 18.7 in tests/golden/types/formatting/dt_parse_err.out.

func dchNodes(t *testing.T, format string) []FormatNode {
	t.Helper()
	nodes, err := parse_format(format, DCH_keywords, DCH_suff, DCH_index, DCH_FLAG, nil)
	if err != nil {
		t.Fatalf("%q: %v", format, err)
	}
	return nodes
}

func wantErr(t *testing.T, what string, err error, code, msg, detail, hint string) {
	t.Helper()
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Errorf("%s: error %v, want %s %q", what, err, code, msg)
		return
	}
	if pe.Code != code || pe.Message != msg || pe.Detail != detail || pe.Hint != hint {
		t.Errorf("%s: got %s %q detail %q hint %q, want %s %q detail %q hint %q",
			what, pe.Code, pe.Message, pe.Detail, pe.Hint, code, msg, detail, hint)
	}
}

func TestIsNextSeparator(t *testing.T) {
	for _, c := range []struct {
		format string
		at     int // index of the node to ask about
		want   bool
	}{
		{"YYYYMMDD", 0, false}, // MM is a digit field
		{"YYYYMMDD", 1, false},
		{"YYYYMMDD", 2, true}, // the end of the template
		{"YYYY-MM", 0, true},  // a separator
		{"YYYY5", 0, false},   // a digit character
		{"YYYYx", 0, true},    // another character
		{"YYYYMon", 0, true},  // Mon is not a digit field
		{"DDTH", 0, true},     // an ordinal suffix ends the field
		{"DDthMM", 0, true},
		{"DDFMMM", 0, false}, // FM of the next node does not matter
		{"DD", 1, false},     // the END node itself
	} {
		if got := is_next_separator(dchNodes(t, c.format)[c.at:]); got != c.want {
			t.Errorf("is_next_separator(%q, %d) = %v, want %v", c.format, c.at, got, c.want)
		}
	}
}

func TestAdjustPartialYear(t *testing.T) {
	for _, c := range [][2]int{{0, 2000}, {69, 2069}, {70, 1970}, {99, 1999}, {100, 2100}, {519, 2519},
		{520, 1520}, {999, 1999}, {1000, 1000}, {2024, 2024}, {-5, 1995}} {
		if got := adjust_partial_year_to_2020(c[0]); got != c[1] {
			t.Errorf("adjust_partial_year_to_2020(%d) = %d, want %d", c[0], got, c[1])
		}
	}
}

func TestStrspaceLen(t *testing.T) {
	for _, c := range []struct {
		s string
		n int
	}{{"", 0}, {"x", 0}, {"  x", 2}, {" \t\n\v\f\r1", 6}, {"   ", 3}, {" x", 0}} {
		if got := strspace_len(c.s); got != c.n {
			t.Errorf("strspace_len(%q) = %d, want %d", c.s, got, c.n)
		}
	}
}

func TestFromCharSetMode(t *testing.T) {
	var tmfc TmFromChar
	for _, m := range []FromCharDateMode{FROM_CHAR_DATE_NONE, FROM_CHAR_DATE_GREGORIAN, FROM_CHAR_DATE_NONE, FROM_CHAR_DATE_GREGORIAN} {
		if err := from_char_set_mode(&tmfc, m); err != nil {
			t.Errorf("mode %d: %v", m, err)
		}
	}
	if tmfc.Mode != FROM_CHAR_DATE_GREGORIAN {
		t.Errorf("mode %d", tmfc.Mode)
	}
	wantErr(t, "iso after gregorian", from_char_set_mode(&tmfc, FROM_CHAR_DATE_ISOWEEK), pgerr.InvalidDatetimeFormat,
		"invalid combination of date conventions", "", "Do not mix Gregorian and ISO week date conventions in a formatting template.")
}

func TestFromCharSetInt(t *testing.T) {
	node := dchNodes(t, "DD")
	var dd int
	for _, v := range []int{0, 8, 8} { // 0 is a value, and the same value twice is no conflict
		if err := from_char_set_int(&dd, v, node); err != nil {
			t.Errorf("value %d: %v", v, err)
		}
	}
	dd = 5
	wantErr(t, "DD 5 then 8", from_char_set_int(&dd, 8, node), pgerr.InvalidDatetimeFormat,
		`conflicting values for "DD" field in formatting string`, "This value contradicts a previous setting for the same field type.", "")
	if dd != 5 {
		t.Errorf("dd = %d after a conflict", dd)
	}
}

func TestStrtol10(t *testing.T) {
	for _, c := range []struct {
		s      string
		want   int64
		rest   string
		erange bool
	}{
		{"12x", 12, "x", false},
		{"  -7.5", -7, ".5", false},
		{"+3", 3, "", false},
		{"+", 0, "+", false},
		{"  ", 0, "  ", false},
		{"xy", 0, "xy", false},
		{"007", 7, "", false},
		{"9223372036854775807", 1<<63 - 1, "", false},
		{"9223372036854775808", 1<<63 - 1, "", true},
		{"-9223372036854775808", -1 << 63, "", false},
		{"-9223372036854775809", -1 << 63, "", true},
		{"99999999999999999999999z", 1<<63 - 1, "z", true},
		{"10000000000", 10000000000, "", false},
	} {
		got, rest, erange := strtol10(c.s)
		if got != c.want || rest != c.rest || erange != c.erange {
			t.Errorf("strtol10(%q) = %d, %q, %v, want %d, %q, %v", c.s, got, rest, erange, c.want, c.rest, c.erange)
		}
	}
}

func TestFromCharParseInt(t *testing.T) {
	const fm = `If your source string is not fixed-width, try using the "FM" modifier.`
	rangeDetail := "Value must be in the range -2147483648 to 2147483647."
	for _, c := range []struct {
		format string
		at     int    // the node to parse
		src    string // the rest of the source string at that node
		want   int
		rest   string
		used   int
	}{
		{"YYYYMMDD", 0, "19971124", 1997, "1124", 4}, // fixed width: the next node is a digit field
		{"YYYYMMDD", 1, "1124", 11, "24", 2},
		{"YYYYMMDD", 2, "24", 24, "", 2},          // the last field takes all it can
		{"YYYY-MM", 0, "2024-08", 2024, "-08", 4}, // a separator follows: as many digits as there are
		{"YYYY-MM", 0, "20245-08", 20245, "-08", 5},
		{"FMMMDD", 0, "8124", 8124, "", 4},  // FM takes all digits, DD or not
		{"DDMM", 0, " 123", 12, "3", 3},     // white space is not counted in the width
		{"DD-MM", 0, "  -5-1", -5, "-1", 4}, // a sign
		{"DDMM", 0, "+123", 1, "23", 2},     // the sign is one of the 2 characters of the field
		{"DDMM", 0, " xyz", 0, "xyz", 1},    // read from C: no digit, but the white space moved src
		{"DDTH", 0, "08th", 8, "th", 2},
		{"MM-DD", 0, "007-5", 7, "-5", 3},
	} {
		src := c.src
		var got int
		used, err := from_char_parse_int(&got, &src, dchNodes(t, c.format)[c.at:])
		if err != nil || got != c.want || src != c.rest || used != c.used {
			t.Errorf("%q at %d on %q: %d, rest %q, used %d, %v; want %d, %q, %d", c.format, c.at, c.src, got, src, used, err, c.want, c.rest, c.used)
		}
	}

	var v int
	// a discarded value
	src := "12ab"
	if used, err := from_char_parse_int(nil, &src, dchNodes(t, "DDxx")); err != nil || used != 2 || src != "ab" {
		t.Errorf("nil dest: %d %q %v", used, src, err)
	}

	// HH24 has a keyword of 4 characters and a field of 2
	src = "1530"
	if used, err := from_char_parse_int_len(&v, &src, 2, dchNodes(t, "HH24MI")); err != nil || v != 15 || src != "30" || used != 2 {
		t.Errorf("len 2: %d %d %q %v", v, used, src, err)
	}

	// the shapes of dt_parse_err.out
	for _, c := range []struct {
		name, format string
		at           int
		src          string
		code         string
		msg, detail  string
		hint         string
	}{
		{"too short", "YYYYMMDD", 1, "1", pgerr.InvalidDatetimeFormat, `source string too short for "MM" formatting field`,
			"Field requires 2 characters, but only 1 remain.", fm},
		{"too short, spaces", "DDMM", 0, "  ", pgerr.InvalidDatetimeFormat, `source string too short for "DD" formatting field`,
			"Field requires 2 characters, but only 0 remain.", fm},
		{"partly parsed", "YYYYMMDD", 1, "1)24", pgerr.InvalidDatetimeFormat, `invalid value "1)" for "MM"`,
			"Field requires 2 characters, but only 1 could be parsed.", fm},
		{"no integer, separator", "YYYY-MM-DD", 2, "xx-05", pgerr.InvalidDatetimeFormat, `invalid value "xx" for "MM"`,
			"Value must be an integer.", ""},
		{"no integer, last", "YYYYMMDD", 2, "xy", pgerr.InvalidDatetimeFormat, `invalid value "xy" for "DD"`,
			"Value must be an integer.", ""},
		{"no integer, FM", "FMYYYY", 0, "", pgerr.InvalidDatetimeFormat, `invalid value "" for "YYYY"`,
			"Value must be an integer.", ""},
		{"out of int range", "FMYYYY", 0, "10000000000", pgerr.DatetimeValueOutOfRange, `value for "YYYY" in source string is out of range`,
			rangeDetail, ""},
		{"out of int range, MM", "YYYY-MM-DD", 2, "99999999999-05", pgerr.DatetimeValueOutOfRange, `value for "MM" in source string is out of range`,
			rangeDetail, ""},
		{"out of long range", "FMYYYY", 0, "99999999999999999999", pgerr.DatetimeValueOutOfRange, `value for "YYYY" in source string is out of range`,
			rangeDetail, ""},
		{"below int range", "FMYYYY", 0, "-2147483649", pgerr.DatetimeValueOutOfRange, `value for "YYYY" in source string is out of range`,
			rangeDetail, ""},
	} {
		src := c.src
		_, err := from_char_parse_int(&v, &src, dchNodes(t, c.format)[c.at:])
		wantErr(t, c.name, err, c.code, c.msg, c.detail, c.hint)
	}
	v = 0
	src = "2147483647 -2147483648"
	if _, err := from_char_parse_int(&v, &src, dchNodes(t, "FMYYYY")); err != nil || v != 2147483647 {
		t.Errorf("INT_MAX: %d %v", v, err)
	}

	// a second value of a field
	dd := 5
	src = "08"
	_, err := from_char_parse_int(&dd, &src, dchNodes(t, "DD"))
	wantErr(t, "DD twice", err, pgerr.InvalidDatetimeFormat, `conflicting values for "DD" field in formatting string`,
		"This value contradicts a previous setting for the same field type.", "")
}

func TestSeqSearchAscii(t *testing.T) {
	for _, c := range []struct {
		name  string
		array []string
		idx   int
		n     int
	}{
		{"January", months_full, 0, 7},
		{"august", months_full, 7, 6},
		{"AUGUSTA 05", months_full, 7, 6}, // the first entry that matches whole
		{"MAYOR", months_full, 4, 3},
		{"SEPTEMBER", months_full, 8, 9},
		{"Septembe", months_full, -1, 0}, // an entry must match whole
		{"Foo", months_full, -1, 0},
		{"", months_full, -1, 0},
		{"Sep 5", months, 8, 3},
		{"dEc", months, 11, 3},
		{"Wed", days_short, 3, 3},
		{"Wednesday", days, 3, 9},
		{"Wednesday", days_short, 3, 3},
		{"Fooday", days, -1, 0},
		{"PM", ampm_strings, 1, 2},
		{"a.m.", ampm_strings_long, 0, 4},
		{"A.M.x", ampm_strings_long, 0, 4},
		{"bc", adbc_strings, 1, 2},
		{"B.C.", adbc_strings_long, 1, 4},
		{"VIII", rm_months_upper, 4, 4}, // reverse order: VIII wins over V
		{"viii", rm_months_upper, 4, 4},
		{"XIIII", rm_months_upper, 0, 3},
		{"IV", rm_months_upper, 8, 2},
		{"x", rm_months_upper, 2, 1},
		{"é", months_full, -1, 0},
	} {
		idx, n := seq_search_ascii(c.name, c.array)
		if idx != c.idx || n != c.n {
			t.Errorf("seq_search_ascii(%q) = %d, %d, want %d, %d", c.name, idx, n, c.idx, c.n)
		}
	}
}

func TestFromCharSeqSearch(t *testing.T) {
	src := "Augusta 05"
	idx, err := from_char_seq_search(&src, months_full, dchNodes(t, "Month"))
	if err != nil || idx != 7 || src != "a 05" {
		t.Errorf("Augusta: %d %q %v", idx, src, err)
	}
	for _, c := range []struct {
		format, src, value string
	}{
		{"Mon", "/Feb/16", "/Feb/16"},
		{"Mon", "Foo 05", "Foo"}, // cut at the white space
		{"Day", "Fooday\t05", "Fooday"},
		{"Mon", "", ""},
		{"AM", "XM", "XM"},
		{"a.m.", "x.m.", "x.m."},
	} {
		src := c.src
		_, err := from_char_seq_search(&src, months, dchNodes(t, c.format))
		wantErr(t, c.src, err, pgerr.InvalidDatetimeFormat, `invalid value "`+c.value+`" for "`+dchNodes(t, c.format)[0].Key.Name+`"`,
			"The given value did not match any of the allowed values for this field.", "")
		if src != c.src {
			t.Errorf("%q: the source string moved to %q after an error", c.src, src)
		}
	}
}
