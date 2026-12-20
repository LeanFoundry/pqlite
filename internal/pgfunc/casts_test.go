package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The expected values follow the C of PostgreSQL 18.7 (varchar.c, name.c in varlena.c, char.c,
// oracle_compat.c); a case marked "golden" is a row of tests/golden/types/text/{casts,io}.out. A
// typmod is n+4 for varchar(n) and char(n) (VARHDRSZ), -1 for none.

const (
	explicit = int64(1)
	implicit = int64(0)
)

func TestStringCasts(t *testing.T) {
	longName := strings.Repeat("x", 70)
	runCases(t, []fcase{
		// text(bpchar) is rtrim1 (oracle_compat.c:787): only blanks are cut.
		{pgoid.F_TEXT_BPCHAR, args("abc  "), "abc", ""}, // golden: 'abc  '::bpchar::text || '|' is abc|
		{pgoid.F_TEXT_BPCHAR, args("   "), "", ""},
		{pgoid.F_TEXT_BPCHAR, args(" a "), " a", ""},
		{pgoid.F_TEXT_BPCHAR, args("a\t"), "a\t", ""},
		{pgoid.F_TEXT_BPCHAR, args(nil), nil, ""},

		// text(name) and varchar(name) are name_text (varlena.c:3513); bpchar(name) is name_bpchar
		// (varchar.c:407): the string itself.
		{pgoid.F_TEXT_NAME, args("abc"), "abc", ""},
		{pgoid.F_VARCHAR_NAME, args("abc"), "abc", ""}, // golden: 'abc'::name::varchar is abc
		{pgoid.F_BPCHAR_NAME, args("abc"), "abc", ""},  // golden: 'abc'::name::bpchar || '|' is abc|
		{pgoid.F_TEXT_NAME, args(nil), nil, ""},

		// name(text) and name(varchar) are text_name (varlena.c:3490): cut to 63 bytes at a
		// character boundary; the blanks stay.
		{pgoid.F_NAME_TEXT, args("abc"), "abc", ""},
		{pgoid.F_NAME_TEXT, args(longName), strings.Repeat("x", 63), ""},                // golden: repeat('x', 70)::text::name = repeat('x', 63)::name
		{pgoid.F_NAME_TEXT, args(strings.Repeat("é", 40)), strings.Repeat("é", 31), ""}, // golden: length(repeat('é', 40)::name::text) is 31
		{pgoid.F_NAME_TEXT, args("a "), "a ", ""},
		{pgoid.F_NAME_TEXT, args(strings.Repeat("x", 63)), strings.Repeat("x", 63), ""},
		{pgoid.F_NAME_VARCHAR, args(longName), strings.Repeat("x", 63), ""},
		{pgoid.F_NAME_TEXT, args(nil), nil, ""},

		// name(bpchar) is bpchar_name (varchar.c:371): cut to 63 bytes, then the trailing blanks.
		{pgoid.F_NAME_BPCHAR, args("ab  "), "ab", ""},
		{pgoid.F_NAME_BPCHAR, args(longName), strings.Repeat("x", 63), ""},
		{pgoid.F_NAME_BPCHAR, args(strings.Repeat("x", 62) + "   "), strings.Repeat("x", 62), ""},
		{pgoid.F_NAME_BPCHAR, args("   "), "", ""},

		// "char" from text (char.c:204) follows charin: the first byte, or \ooo, or the byte 0
		// for "".
		{pgoid.F_CHAR_TEXT, args("abc"), "a", ""}, // golden: 'abc'::text::"char" is a
		{pgoid.F_CHAR_TEXT, args(""), "", ""},
		{pgoid.F_CHAR_TEXT, args(`\101`), "A", ""},
		{pgoid.F_CHAR_TEXT, args(`\377`), "\xff", ""},
		{pgoid.F_CHAR_TEXT, args(`\000`), "", ""},
		{pgoid.F_CHAR_TEXT, args(`\400`), "", ""}, // 256 wraps to 0, as in the golden E'\\400'::"char"
		{pgoid.F_CHAR_TEXT, args("é"), "\xc3", ""},
		{pgoid.F_CHAR_TEXT, args(nil), nil, ""},

		// text from "char" (char.c:228): a byte with the high bit is \ooo, the byte 0 is "".
		{pgoid.F_TEXT_CHAR, args("a"), "a", ""},       // golden: 'a'::"char"::text is a
		{pgoid.F_TEXT_CHAR, args("\xff"), `\377`, ""}, // golden: E'\\377'::"char"::text is \377
		{pgoid.F_TEXT_CHAR, args("\x80"), `\200`, ""},
		{pgoid.F_TEXT_CHAR, args(""), "", ""},
		{pgoid.F_TEXT_CHAR, args(nil), nil, ""},

		// bpchar from "char" is char_bpchar (varchar.c:353): the byte itself.
		{pgoid.F_BPCHAR_CHAR, args("a"), "a", ""}, // golden: 'a'::"char"::bpchar || '|' is a|
		{pgoid.F_BPCHAR_CHAR, args("\xff"), "\xff", ""},
		{pgoid.F_BPCHAR_CHAR, args(""), "\x00", ""},
		{pgoid.F_BPCHAR_CHAR, args(nil), nil, ""},
	})
}

func TestVarcharTypmod(t *testing.T) {
	// varchar(varchar, int4, bool), varchar.c:609. The limit counts characters; the string is
	// returned as it is when its byte length fits or the typmod is below VARHDRSZ.
	runCases(t, []fcase{
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abcdef", int64(7), explicit), "abc", ""}, // golden: 'abcdef'::text::varchar(3) is abc
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abcdef", int64(7), implicit), nil, "22001 value too long for type character varying(3)"},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abc   ", int64(7), implicit), "abc", ""}, // blanks over the limit are cut without error
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abc  x", int64(7), implicit), nil, "22001 value too long for type character varying(3)"},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abc", int64(7), implicit), "abc", ""},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("ab", int64(7), explicit), "ab", ""}, // not padded
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abcdef", int64(-1), implicit), "abcdef", ""},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abcdef", int64(3), implicit), "abcdef", ""},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("abc", int64(4), explicit), "", ""}, // maxlen 0
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("é€😀", int64(5), explicit), "é", ""},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("é€", int64(5), implicit), nil, "22001 value too long for type character varying(1)"},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("é", int64(5), implicit), "é", ""}, // 2 bytes, 1 character
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args(nil, int64(7), explicit), nil, ""},
		// pg_mbcharcliplen (mbutils.c:1251) checks every character it reaches, the one after the
		// limit too: a cut-off multibyte character is 22021.
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("ab\xc3", int64(6), explicit), nil, errUTF8c3},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("ab\xe2\x82", int64(6), implicit), nil, `22021 invalid byte sequence for encoding "UTF8": 0xe2 0x82`},
		{pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, args("a\xc3", int64(6), implicit), "a\xc3", ""}, // it fits: no scan
	})
}

func TestBpcharTypmod(t *testing.T) {
	// bpchar(bpchar, int4, bool), varchar.c:271: truncated like varchar, then padded with blanks to
	// the limit in characters.
	runCases(t, []fcase{
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abc", int64(7), implicit), "abc", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("ab", int64(7), explicit), "ab ", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("", int64(6), explicit), "  ", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abcd", int64(7), explicit), "abc", ""}, // golden: 'abcd'::bpchar(10)::bpchar(3) is abc
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abcd", int64(7), implicit), nil, "22001 value too long for type character(3)"},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abc ", int64(7), implicit), "abc", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("ab    ", int64(7), explicit), "ab ", ""}, // golden: 'ab    '::text::bpchar(3) || '|' is "ab |"
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("é", int64(7), explicit), "é  ", ""},      // padded by characters
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("é€😀x", int64(6), explicit), "é€", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abc", int64(4), explicit), "", ""}, // maxlen 0
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abcdef", int64(-1), implicit), "abcdef", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abcdef", int64(3), implicit), "abcdef", ""},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args(nil, int64(7), explicit), nil, ""},
		// The byte 0 ends the count (pg_mbstrlen_with_len): reference server,
		// octet_length(''::"char"::bpchar::char(3)) is 4, the byte 0 and three blanks.
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("\x00", int64(7), explicit), "\x00   ", ""},
		// pg_mbstrlen_with_len (mbutils.c:1183) rejects a cut-off character.
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("a\xc3", int64(7), explicit), nil, errUTF8c3},
		{pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, args("abc\xc3", int64(6), explicit), nil, errUTF8c3},
	})
}

// errUTF8c3 is the error for a string that ends in the first byte of a two-byte character
// (report_invalid_encoding_int, mbutils.c:1832); reference server: length(E'\\303'::"char"::bpchar).
const errUTF8c3 = `22021 invalid byte sequence for encoding "UTF8": 0xc3`

func TestBpcharOfCharLength(t *testing.T) {
	// The facts of the reference server: char_bpchar keeps the byte 0, whose length is 0 and
	// whose octet_length is 1; a lone byte 0xc3 is not a character.
	runCases(t, []fcase{
		{pgoid.F_LENGTH_BPCHAR, args("\x00"), int64(0), ""}, // length(''::"char"::bpchar)
		{pgoid.F_OCTET_LENGTH_BPCHAR, args("\x00"), int64(1), ""},
		{pgoid.F_LENGTH_BPCHAR, args("\xc3"), nil, errUTF8c3},        // length(E'\\303'::"char"::bpchar)
		{pgoid.F_OCTET_LENGTH_BPCHAR, args("\x00   "), int64(4), ""}, // octet_length(''::"char"::bpchar::char(3))
	})
}
