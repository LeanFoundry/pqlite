package pgfunc_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values follow the C of PostgreSQL 18.7 (varlena.c, varchar.c, oracle_compat.c,
// regexp.c); a case marked "golden" is a row of tests/golden/types/text/io.out. The reference
// database is initialised with --locale=C (tests/bin/refpg), so every collation orders bytewise.

// three expands one comparison into the six cases eq, ne, lt, le, gt, ge of a pair with the given
// three-way result (-1, 0 or 1).
func three(oids [6]int32, a, b pgtypes.Datum, sign int) []fcase {
	want := [6]bool{sign == 0, sign != 0, sign < 0, sign <= 0, sign > 0, sign >= 0}
	out := make([]fcase, 6)
	for i, oid := range oids {
		out[i] = fcase{oid, args(a, b), boolDatum(want[i]), ""}
	}
	return out
}

func boolDatum(b bool) pgtypes.Datum {
	if b {
		return int64(1)
	}
	return int64(0)
}

func TestTextCompare(t *testing.T) {
	text := [6]int32{pgoid.F_TEXTEQ, pgoid.F_TEXTNE, pgoid.F_TEXT_LT, pgoid.F_TEXT_LE, pgoid.F_TEXT_GT, pgoid.F_TEXT_GE}
	var cases []fcase
	for _, c := range []struct {
		a, b string
		sign int
	}{
		{"abc", "abc", 0},
		{"", "", 0},
		{"", "a", -1},
		{"ab", "abc", -1},
		{"a", "B", 1},    // golden: 'a'::text < 'B'::text is f
		{"é", "z", 1},    // bytes 0xC3 0xA9 against 0x7A
		{"a ", "a", 1},   // a text keeps its trailing blank
		{"b", "ab", 1},   // the first byte decides
		{"\xff", "a", 1}, // the order is of bytes, not of characters
	} {
		cases = append(cases, three(text, c.a, c.b, c.sign)...)
	}
	cases = append(cases, fcase{pgoid.F_TEXTEQ, args(nil, "a"), nil, ""}, fcase{pgoid.F_TEXT_LT, args("a", nil), nil, ""})
	runCases(t, cases)
}

func TestBpcharCompare(t *testing.T) {
	bpchar := [6]int32{pgoid.F_BPCHAREQ, pgoid.F_BPCHARNE, pgoid.F_BPCHARLT, pgoid.F_BPCHARLE, pgoid.F_BPCHARGT, pgoid.F_BPCHARGE}
	var cases []fcase
	for _, c := range []struct {
		a, b string
		sign int
	}{
		{"ab   ", "ab ", 0}, // golden: 'ab '::bpchar(5) = 'ab'::bpchar(3) is t
		{"ab", "abc", -1},   // golden: 'ab'::bpchar < 'abc'::bpchar is t
		{"ab  ", "ab", 0},   // golden: 'ab  '::bpchar = 'ab'::bpchar is t
		{"  ", "", 0},       // bcTruelen of blanks is 0
		{"a", " a", 1},      // only trailing blanks are ignored
		{"a\t", "a", 1},     // a tab is not a blank
		{"ab", "ab\x01", -1},
	} {
		cases = append(cases, three(bpchar, c.a, c.b, c.sign)...)
	}
	cases = append(cases, fcase{pgoid.F_BPCHAREQ, args(nil, "a"), nil, ""})
	runCases(t, cases)
}

func TestTextcat(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_TEXTCAT, args("a", "b"), "ab", ""},
		{pgoid.F_TEXTCAT, args("", "x"), "x", ""},
		{pgoid.F_TEXTCAT, args("x", ""), "x", ""},
		{pgoid.F_TEXTCAT, args("é", "€"), "é€", ""},
		{pgoid.F_TEXTCAT, args(nil, "a"), nil, ""},
		{pgoid.F_TEXTCAT, args("a", nil), nil, ""},
	})
}

func TestTextLength(t *testing.T) {
	var cases []fcase
	// textlen counts characters: 1257 is textlen itself, the others are its names.
	for _, oid := range []int32{pgoid.F_TEXTLEN, pgoid.F_LENGTH_TEXT, pgoid.F_CHARACTER_LENGTH_TEXT, pgoid.F_CHAR_LENGTH_TEXT} {
		cases = append(cases,
			fcase{oid, args(""), int64(0), ""},
			fcase{oid, args("abc"), int64(3), ""},
			fcase{oid, args("é€😀"), int64(3), ""},
			fcase{oid, args(strings.Repeat("é", 31)), int64(31), ""}, // golden: length(repeat('é', 40)::name::text) is 31
			fcase{oid, args(nil), nil, ""},
		)
	}
	// bpcharlen ignores the trailing blanks (bcTruelen) and counts characters.
	for _, oid := range []int32{pgoid.F_LENGTH_BPCHAR, pgoid.F_CHARACTER_LENGTH_BPCHAR, pgoid.F_CHAR_LENGTH_BPCHAR} {
		cases = append(cases,
			fcase{oid, args("ab   "), int64(2), ""}, // golden: length('ab'::bpchar(5)) is 2
			fcase{oid, args("é€  "), int64(2), ""},
			fcase{oid, args("   "), int64(0), ""},
			fcase{oid, args(""), int64(0), ""},
			fcase{oid, args(nil), nil, ""},
		)
	}
	// The octet lengths count every byte, blanks included.
	cases = append(cases,
		fcase{pgoid.F_OCTET_LENGTH_TEXT, args("é€😀"), int64(9), ""},
		fcase{pgoid.F_OCTET_LENGTH_TEXT, args(""), int64(0), ""},
		fcase{pgoid.F_OCTET_LENGTH_BPCHAR, args("ab   "), int64(5), ""}, // golden: octet_length('ab'::bpchar(5)) is 5
		fcase{pgoid.F_OCTET_LENGTH_BPCHAR, args("é€  "), int64(7), ""},  // golden: octet_length('é€'::bpchar(4)) is 7
		fcase{pgoid.F_OCTET_LENGTH_BPCHAR, args(nil), nil, ""},
	)
	// pg_mbstrlen_with_len stops at a byte 0 and rejects a cut-off character (mbutils.c:1183).
	cases = append(cases,
		fcase{pgoid.F_TEXTLEN, args("a\x00b"), int64(1), ""},
		fcase{pgoid.F_TEXTLEN, args("a\xc3"), nil, errUTF8c3},
		fcase{pgoid.F_LENGTH_TEXT, args("\xe2\x82"), nil, `22021 invalid byte sequence for encoding "UTF8": 0xe2 0x82`},
		fcase{pgoid.F_LENGTH_BPCHAR, args("a\xc3  "), nil, errUTF8c3}, // the blanks are cut first
		fcase{pgoid.F_OCTET_LENGTH_TEXT, args("a\xc3"), int64(2), ""},
	)
	runCases(t, cases)
}

func TestSubstr(t *testing.T) {
	var cases []fcase
	// text_substr_no_len (varlena.c:878): from character S to the end; S below 1 means 1.
	for _, oid := range []int32{pgoid.F_SUBSTR_TEXT_INT4, pgoid.F_SUBSTRING_TEXT_INT4} {
		cases = append(cases,
			fcase{oid, args("hello", int64(2)), "ello", ""},
			fcase{oid, args("hello", int64(1)), "hello", ""},
			fcase{oid, args("hello", int64(0)), "hello", ""},
			fcase{oid, args("hello", int64(-5)), "hello", ""},
			fcase{oid, args("hello", int64(minI4)), "hello", ""},
			fcase{oid, args("hello", int64(5)), "o", ""},
			fcase{oid, args("hello", int64(6)), "", ""},
			fcase{oid, args("hello", int64(maxI4)), "", ""},
			fcase{oid, args("", int64(1)), "", ""},
			fcase{oid, args("é€😀x", int64(3)), "😀x", ""}, // characters, not bytes
			fcase{oid, args("é€😀x", int64(4)), "x", ""},
			fcase{oid, args(nil, int64(1)), nil, ""},
			fcase{oid, args("a", nil), nil, ""},
			// the characters are counted as pg_mbstrlen_with_len does (stop at the byte 0, 22021 on a
			// cut-off character); the slice of an empty string is "".
			fcase{oid, args("ab\x00cd", int64(2)), "b", ""},
			fcase{oid, args("ab\x00cd", int64(3)), "", ""},
			fcase{oid, args("a\xc3", int64(1)), nil, errUTF8c3},
			fcase{oid, args("a\xc3", int64(9)), nil, errUTF8c3},
		)
	}
	runCases(t, cases)
}

func TestRepeat(t *testing.T) {
	// oracle_compat.c:1161: a negative count is 0; count * length + VARHDRSZ must be a valid
	// allocation size (at most 0x3fffffff), else 54000 "requested length too large".
	runCases(t, []fcase{
		{pgoid.F_REPEAT, args("ab", int64(3)), "ababab", ""},
		{pgoid.F_REPEAT, args("x", int64(0)), "", ""},
		{pgoid.F_REPEAT, args("x", int64(-1)), "", ""},
		{pgoid.F_REPEAT, args("", int64(5)), "", ""},
		{pgoid.F_REPEAT, args("", int64(maxI4)), "", ""},
		{pgoid.F_REPEAT, args("é", int64(2)), "éé", ""},
		{pgoid.F_REPEAT, args("x", int64(70)), strings.Repeat("x", 70), ""}, // golden: repeat('x', 70)::text::name = repeat('x', 63)::name
		{pgoid.F_REPEAT, args("xx", int64(1<<30)), nil, "54000 requested length too large"},
		{pgoid.F_REPEAT, args("xx", int64(0x1fffffff)), nil, "54000 requested length too large"},
		{pgoid.F_REPEAT, args("x", int64(0x3fffffff-3)), nil, "54000 requested length too large"},
		{pgoid.F_REPEAT, args("xxxxxxxxxx", int64(maxI4)), nil, "54000 requested length too large"},
		{pgoid.F_REPEAT, args(nil, int64(2)), nil, ""},
		{pgoid.F_REPEAT, args("x", nil), nil, ""},
	})
}

func TestUpper(t *testing.T) {
	// upper (oracle_compat.c:80) in a database with ctype C: asc_toupper (formatting.c:1924), which
	// changes ASCII letters only.
	runCases(t, []fcase{
		{pgoid.F_UPPER_TEXT, args("abc"), "ABC", ""},
		{pgoid.F_UPPER_TEXT, args("aBc1 é€"), "ABC1 é€", ""},
		{pgoid.F_UPPER_TEXT, args(""), "", ""},
		{pgoid.F_UPPER_TEXT, args("ab\x00cd"), "AB", ""}, // cstring_to_text (oracle_compat.c:89): the result ends at the byte 0
		{pgoid.F_UPPER_TEXT, args("\x00ab"), "", ""},
		{pgoid.F_UPPER_TEXT, args(nil), nil, ""},
	})
}

func TestTextRegexEq(t *testing.T) {
	// textregexeq (regexp.c:487): a match anywhere in the string. Go's regexp is not PostgreSQL's
	// ARE (plan D13); only the golden row ('1' ~ '1') and the common syntax are covered.
	runCases(t, []fcase{
		{pgoid.F_TEXTREGEXEQ, args("1", "1"), int64(1), ""}, // golden: analyze/unknown.sql:28
		{pgoid.F_TEXTREGEXEQ, args("abc", "b"), int64(1), ""},
		{pgoid.F_TEXTREGEXEQ, args("abc", "^b"), int64(0), ""},
		{pgoid.F_TEXTREGEXEQ, args("abc", "c$"), int64(1), ""},
		{pgoid.F_TEXTREGEXEQ, args("a.c", `a\.c`), int64(1), ""},
		{pgoid.F_TEXTREGEXEQ, args("abc", `a\.c`), int64(0), ""},
		{pgoid.F_TEXTREGEXEQ, args("é€", "^.€$"), int64(1), ""}, // . is one character
		{pgoid.F_TEXTREGEXEQ, args("abc", ""), int64(1), ""},
		{pgoid.F_TEXTREGEXEQ, args(nil, "a"), nil, ""},
		{pgoid.F_TEXTREGEXEQ, args("a", nil), nil, ""},
	})
	// A bad pattern is 2201B "invalid regular expression: ..."; the text after the colon is Go's.
	_, _, err := (&pgfunc.Ctx{}).Call(pgoid.F_TEXTREGEXEQ, 0, args("abc", "("))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "2201B" || !strings.HasPrefix(pe.Message, "invalid regular expression: ") {
		t.Errorf("bad pattern: %v", err)
	}
}

func TestSubstr3(t *testing.T) {
	var cases []fcase
	// text_substr (varlena.c:864) through text_substring (varlena.c:897), for UTF8: S is the start,
	// E = S + L the exclusive end; S below 1 means 1, E up to 1 gives "", a negative length is
	// 22011, and S + L over the int4 range runs to the end of the string. substr and substring are
	// the same C function.
	for _, oid := range []int32{pgoid.F_SUBSTR_TEXT_INT4_INT4, pgoid.F_SUBSTRING_TEXT_INT4_INT4} {
		cases = append(cases,
			fcase{oid, args("hello", int64(2), int64(3)), "ell", ""}, // golden: select/rules.sql, rule 1
			fcase{oid, args("hello", int64(1), int64(5)), "hello", ""},
			fcase{oid, args("hello", int64(1), int64(0)), "", ""},
			fcase{oid, args("hello", int64(0), int64(3)), "he", ""}, // E = 3
			fcase{oid, args("hello", int64(-1), int64(3)), "h", ""}, // E = 2
			fcase{oid, args("hello", int64(-1), int64(2)), "", ""},  // E = 1
			fcase{oid, args("hello", int64(-5), int64(2)), "", ""},
			fcase{oid, args("hello", int64(5), int64(10)), "o", ""},
			fcase{oid, args("hello", int64(6), int64(1)), "", ""},
			fcase{oid, args("hello", int64(3), int64(maxI4)), "llo", ""}, // S + L overflows
			fcase{oid, args("hello", int64(maxI4), int64(1)), "", ""},
			fcase{oid, args("hello", int64(maxI4), int64(maxI4)), "", ""},
			fcase{oid, args("hello", int64(minI4), int64(maxI4)), "", ""}, // E = -1
			fcase{oid, args("hello", int64(minI4), int64(0)), "", ""},
			fcase{oid, args("hello", int64(2), int64(1<<29)), "ello", ""}, // (E - 1) * 4 overflows the slice size
			fcase{oid, args("hello", int64(1), int64(-1)), nil, "22011 negative substring length not allowed"},
			fcase{oid, args("hello", int64(1), int64(minI4)), nil, "22011 negative substring length not allowed"},
			fcase{oid, args("", int64(1), int64(-1)), nil, "22011 negative substring length not allowed"},
			fcase{oid, args("", int64(1), int64(3)), "", ""},
			fcase{oid, args("é€😀x", int64(2), int64(2)), "€😀", ""}, // characters, not bytes
			fcase{oid, args("é€😀x", int64(3), int64(9)), "😀x", ""},
			fcase{oid, args("é€😀x", int64(1), int64(1)), "é", ""},
			fcase{oid, args(nil, int64(1), int64(1)), nil, ""},
			fcase{oid, args("a", nil, int64(1)), nil, ""},
			fcase{oid, args("a", int64(1), nil), nil, ""},
			// the count stops at the byte 0 (pg_mbcharcliplen_chars, varlena.c:1119)
			fcase{oid, args("ab\x00cd", int64(2), int64(5)), "b", ""},
			fcase{oid, args("ab\x00cd", int64(3), int64(1)), "", ""},
			fcase{oid, args("\x00ab", int64(1), int64(2)), "", ""},
			// only the characters up to E - 1 are checked for a cut-off character (22021)
			fcase{oid, args("a\xc3", int64(1), int64(1)), "a", ""},
			fcase{oid, args("a\xc3", int64(1), int64(5)), nil, errUTF8c3},
			fcase{oid, args("a\xc3", int64(1), int64(maxI4)), nil, errUTF8c3},
		)
	}
	runCases(t, cases)
}

func TestLower(t *testing.T) {
	// lower (oracle_compat.c:49) in a database with ctype C: asc_tolower (formatting.c:1901),
	// which changes ASCII letters only.
	runCases(t, []fcase{
		{pgoid.F_LOWER_TEXT, args("ABC"), "abc", ""},
		{pgoid.F_LOWER_TEXT, args("ÀB"), "Àb", ""}, // golden: select/rules.sql, rule 1
		{pgoid.F_LOWER_TEXT, args("aBc1 É€"), "abc1 É€", ""},
		{pgoid.F_LOWER_TEXT, args(""), "", ""},
		{pgoid.F_LOWER_TEXT, args("AB\x00CD"), "ab", ""}, // cstring_to_text (oracle_compat.c:58): the result ends at the byte 0
		{pgoid.F_LOWER_TEXT, args("\x00AB"), "", ""},
		{pgoid.F_LOWER_TEXT, args(nil), nil, ""},
	})
}

func TestLike(t *testing.T) {
	// textlike, textnlike, namelike and namenlike (like.c:242-322) call GenericMatchText, which for
	// UTF8 runs UTF8_MatchText (like_match.c:81) with the default escape \. The text and the name
	// are the same stored string.
	const errEsc = "22025 LIKE pattern must not end with escape character"
	var cases []fcase
	for _, c := range []struct {
		s, p string
		want bool
	}{
		{"abc", "abc", true},
		{"abc", "abd", false},
		{"abc", "ab", false},
		{"ab", "abc", false},
		{"", "", true},
		{"abc", "", false},
		{"", "a", false},
		{"abc", "a%", true},
		{"abc", "%c", true},
		{"abc", "%b%", true},
		{"abc", "%x", false},
		{"abc", "x%", false},
		{"abab", "%ab", true},
		{"ab", "a%b%c", false},
		{"aXbXc", "%X_X%", true},
		{"aXbXc", "%X__X%", false},
		{"aXbXc", "%X_X_", true},
		{"abc", "_b_", true},
		{"abc", "a_", false},
		{"abc", "____", false},
		{"", "%", true},
		{"", "%%", true},
		{"", "_", false},
		{"", "%_", false}, // LIKE_ABORT
		{"a", "%_", true},
		{"a", "%_%", true},
		{"abc", "%%_%%", true},
		{"a\nb", "a_b", true},
		{"é", "_", true}, // _ is one character, not one byte
		{"é", "__", false},
		{"€a", "_a", true},
		{"€", "%", true},
		{"a€c", "a%c", true},
		{"É", "é", false}, // the C locale: bytewise
		{"A", "a", false},
		// the escape takes the next pattern byte literally
		{"a%c", `a\%c`, true},
		{"abc", `a\%c`, false},
		{"a_c", `a\_c`, true},
		{"abc", `a\_c`, false},
		{`a\c`, `a\\c`, true},
		{"a%", `%\%`, true},
		{"ab", `%\%`, false},
		{"abc", `%\c`, true},
		// a pattern that ends in the escape is an error only where the match reaches it
		{"abc", `abc\`, false},
		{"", `\`, false},
		{"", `%\`, false},
		{"abd", `abc\`, false},
	} {
		cases = append(cases,
			fcase{pgoid.F_TEXTLIKE, args(c.s, c.p), boolDatum(c.want), ""},
			fcase{pgoid.F_TEXTNLIKE, args(c.s, c.p), boolDatum(!c.want), ""},
			fcase{pgoid.F_NAMELIKE, args(c.s, c.p), boolDatum(c.want), ""},
			fcase{pgoid.F_NAMENLIKE, args(c.s, c.p), boolDatum(!c.want), ""},
		)
	}
	for _, c := range []struct{ s, p string }{{"abcd", `abc\`}, {"a", `\`}, {"abc", `%\`}, {"abc", `a%\`}, {"b", `\`}} {
		for _, oid := range []int32{pgoid.F_TEXTLIKE, pgoid.F_TEXTNLIKE, pgoid.F_NAMELIKE, pgoid.F_NAMENLIKE} {
			cases = append(cases, fcase{oid, args(c.s, c.p), nil, errEsc})
		}
	}
	for _, oid := range []int32{pgoid.F_TEXTLIKE, pgoid.F_TEXTNLIKE, pgoid.F_NAMELIKE, pgoid.F_NAMENLIKE} {
		cases = append(cases,
			fcase{oid, args(nil, "a"), nil, ""},
			fcase{oid, args("a", nil), nil, ""},
		)
	}
	// a name ends at its first byte 0 (strlen, like.c:253)
	cases = append(cases,
		fcase{pgoid.F_NAMELIKE, args("ab\x00cd", "ab"), int64(1), ""},
		fcase{pgoid.F_NAMENLIKE, args("ab\x00cd", "ab"), int64(0), ""},
	)
	runCases(t, cases)
}

// TestLikeStackDepth: a pattern with many '%a' segments recurses once for each, so the depth is bounded as
// PostgreSQL's check_stack_depth bounds it (54001, with the hint of max_stack_depth). 10,000 segments, which
// PostgreSQL 18.7 matches, still match.
func TestLikeStackDepth(t *testing.T) {
	deep := func(n int) []pgtypes.Datum { return args(strings.Repeat("a", n), strings.Repeat("%a", n)) }
	runCases(t, []fcase{
		{pgoid.F_TEXTLIKE, deep(10000), int64(1), ""},
		{pgoid.F_TEXTLIKE, deep(1000000), nil, "54001 stack depth limit exceeded"},
		{pgoid.F_TEXTNLIKE, deep(1000000), nil, "54001 stack depth limit exceeded"},
	})
}

// TestRepeatMemory: the result of repeat is built in memory, so its length is taken from the statement's budget
// before it is built (53200 when it does not fit) and given back when repeat returns.
func TestRepeatMemory(t *testing.T) {
	const limit = 1 << 20
	mem := pgfunc.NewAccountant(limit)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	_, _, err := ctx.Call(pgoid.F_REPEAT, 0, args("x", int64(2*limit)))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
		t.Fatalf("repeat of 2 MB over a 1 MB budget = %v; want out of memory", err)
	}
	got, _, err := ctx.Call(pgoid.F_REPEAT, 0, args("ab", int64(3)))
	if err != nil || got != "ababab" {
		t.Errorf("repeat('ab', 3) = %v, %v; want ababab", got, err)
	}
	if err := mem.Reserve(limit); err != nil {
		t.Errorf("the reservation was not given back: %v", err)
	}
}

// TestSplitPartAllocation: split_part scans to the field it wants, as varlena.c does, so an input of separators
// costs no memory per field. The results are those of the split of the whole text.
func TestSplitPartAllocation(t *testing.T) {
	commas := strings.Repeat(",", 3000000)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for _, n := range []int64{2, -2} {
		got, _, err := ctx.Call(pgoid.F_SPLIT_PART, 0, args(commas, ",", n))
		if err != nil || got != "" {
			t.Errorf("split_part of 3,000,000 commas, field %d = %q, %v; want empty", n, got, err)
		}
	}
	runtime.ReadMemStats(&after)
	if d := after.TotalAlloc - before.TotalAlloc; d > 1<<20 {
		t.Errorf("split_part of 3,000,000 commas allocated %d bytes; want under 1 MiB", d)
	}
	runCases(t, []fcase{
		{pgoid.F_SPLIT_PART, args("a,bb,,d", ",", int64(3)), "", ""},
		{pgoid.F_SPLIT_PART, args("a,bb,,d", ",", int64(4)), "d", ""},
		{pgoid.F_SPLIT_PART, args("a,bb,,d", ",", int64(5)), "", ""},
		{pgoid.F_SPLIT_PART, args("a,bb,,d", ",", int64(-4)), "a", ""},
		{pgoid.F_SPLIT_PART, args("a,bb,,d", ",", int64(-3)), "bb", ""},
		{pgoid.F_SPLIT_PART, args("a,bb,,d", ",", int64(-5)), "", ""},
		{pgoid.F_SPLIT_PART, args("a,,b", ",,", int64(2)), "b", ""},
		{pgoid.F_SPLIT_PART, args(",,,", ",,", int64(-1)), ",", ""},
		{pgoid.F_SPLIT_PART, args(",,,", ",,", int64(1)), "", ""},
	})
}

// TestPadAndBitLength: lpad and rpad (oracle_compat.c:163, 261), whose two-argument forms pad with a space
// (system_functions.sql), and bit_length of text and bytea, octet_length * 8. Golden values are from PostgreSQL 18.7.
func TestPadAndBitLength(t *testing.T) {
	const errLen = "54000 requested length too large"
	runCases(t, []fcase{
		{pgoid.F_LPAD_TEXT_INT4, args("ab", int64(5)), "   ab", ""},
		{pgoid.F_RPAD_TEXT_INT4, args("ab", int64(5)), "ab   ", ""},
		{pgoid.F_LPAD_TEXT_INT4, args("abcdef", int64(3)), "abc", ""},
		{pgoid.F_RPAD_TEXT_INT4, args("abcdef", int64(3)), "abc", ""},
		{pgoid.F_LPAD_TEXT_INT4, args("ab", int64(-1)), "", ""},
		{pgoid.F_LPAD_TEXT_INT4_TEXT, args("hi", int64(5), "xy"), "xyxhi", ""},
		{pgoid.F_RPAD_TEXT_INT4_TEXT, args("hi", int64(5), "xy"), "hixyx", ""},
		{pgoid.F_LPAD_TEXT_INT4_TEXT, args("hi", int64(5), ""), "hi", ""},
		{pgoid.F_RPAD_TEXT_INT4_TEXT, args("é€", int64(5), "ü😀"), "é€ü😀ü", ""},
		{pgoid.F_LPAD_TEXT_INT4_TEXT, args("é€x", int64(2), "ü"), "é€", ""},
		{pgoid.F_LPAD_TEXT_INT4, args(nil, int64(5)), nil, ""},
		{pgoid.F_LPAD_TEXT_INT4, args("a", int64(268435455)), nil, errLen},
		{pgoid.F_RPAD_TEXT_INT4_TEXT, args("a", int64(1<<31-1), "b"), nil, errLen},
		{pgoid.F_BIT_LENGTH_TEXT, args("abc"), int64(24), ""},
		{pgoid.F_BIT_LENGTH_TEXT, args("é€"), int64(40), ""},
		{pgoid.F_BIT_LENGTH_TEXT, args(""), int64(0), ""},
		{pgoid.F_BIT_LENGTH_BYTEA, args([]byte{1}), int64(8), ""},
		{pgoid.F_BIT_LENGTH_BYTEA, args([]byte{}), int64(0), ""},
	})
}

// btrim, ltrim and rtrim, oracle_compat.c:359-800 (dotrim, dobyteatrim): the set is a set of characters (of
// bytes for bytea), the string is cut from the end(s) up to the first character not in the set, and an empty
// string or set cuts nothing.
func TestTrim(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_BTRIM_TEXT, args("  ab  "), "ab", ""},
		{pgoid.F_LTRIM_TEXT, args("  ab  "), "ab  ", ""},
		{pgoid.F_RTRIM_TEXT, args("  ab  "), "  ab", ""},
		{pgoid.F_RTRIM_TEXT, args("ab \t"), "ab \t", ""}, // only the space
		{pgoid.F_BTRIM_TEXT, args("   "), "", ""},
		{pgoid.F_BTRIM_TEXT, args(""), "", ""},
		{pgoid.F_BTRIM_TEXT, args(nil), nil, ""},
		{pgoid.F_BTRIM_TEXT_TEXT, args("xyxhixyx", "xy"), "hi", ""},
		{pgoid.F_LTRIM_TEXT_TEXT, args("xyxhixyx", "xy"), "hixyx", ""},
		{pgoid.F_RTRIM_TEXT_TEXT, args("xyxhixyx", "xy"), "xyxhi", ""},
		{pgoid.F_BTRIM_TEXT_TEXT, args("abc", ""), "abc", ""},
		{pgoid.F_BTRIM_TEXT_TEXT, args("", "x"), "", ""},
		{pgoid.F_BTRIM_TEXT_TEXT, args("abc", "abc"), "", ""},
		{pgoid.F_BTRIM_TEXT_TEXT, args(nil, "x"), nil, ""},
		{pgoid.F_BTRIM_TEXT_TEXT, args("x", nil), nil, ""},
		// characters, not bytes: é is C3 A9 and ã is C3 A3, which share the first byte
		{pgoid.F_BTRIM_TEXT_TEXT, args("éãéaé", "é"), "ãéa", ""},
		{pgoid.F_LTRIM_TEXT_TEXT, args("€€x€", "€é"), "x€", ""},
		{pgoid.F_RTRIM_TEXT_TEXT, args("x😀😀", "😀"), "x", ""},
		{pgoid.F_BTRIM_BYTEA_BYTEA, args([]byte("xxabxx"), []byte("x")), []byte("ab"), ""},
		{pgoid.F_LTRIM_BYTEA_BYTEA, args([]byte("xyabyx"), []byte("yx")), []byte("abyx"), ""},
		{pgoid.F_RTRIM_BYTEA_BYTEA, args([]byte("xyabyx"), []byte("yx")), []byte("xyab"), ""},
		{pgoid.F_BTRIM_BYTEA_BYTEA, args([]byte{0xc3, 0xa9, 0xc3, 0xa3}, []byte{0xc3}), []byte{0xa9, 0xc3, 0xa3}, ""}, // bytes
		{pgoid.F_BTRIM_BYTEA_BYTEA, args([]byte("abc"), []byte{}), []byte("abc"), ""},
		{pgoid.F_BTRIM_BYTEA_BYTEA, args([]byte{}, []byte("a")), []byte{}, ""},
		{pgoid.F_BTRIM_BYTEA_BYTEA, args([]byte("aa"), []byte("a")), []byte{}, ""},
		{pgoid.F_BTRIM_BYTEA_BYTEA, args(nil, []byte("a")), nil, ""},
	})
}
