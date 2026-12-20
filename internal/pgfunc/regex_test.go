package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// regexp.c: the ~, !~, ~* and !~* operators on text and on name. A name ends at its first byte 0 (strlen), and ICASE
// folds ASCII letters only in PostgreSQL (the database's ctype being C), but all of Unicode in pqlite (Go's regexp), so no
// test of it covers a non-ASCII letter.
func TestRegexFamily(t *testing.T) {
	var cases []fcase
	for _, f := range []struct {
		oid   int32
		icase bool
		not   bool
	}{
		{pgoid.F_TEXTREGEXEQ, false, false},
		{pgoid.F_TEXTREGEXNE, false, true},
		{pgoid.F_TEXTICREGEXEQ, true, false},
		{pgoid.F_TEXTICREGEXNE, true, true},
		{pgoid.F_NAMEREGEXEQ, false, false},
		{pgoid.F_NAMEREGEXNE, false, true},
		{pgoid.F_NAMEICREGEXEQ, true, false},
		{pgoid.F_NAMEICREGEXNE, true, true},
	} {
		b := func(match bool) bool { return match != f.not }
		cases = append(cases,
			fcase{f.oid, args("abc", "b"), bd(b(true)), ""},
			fcase{f.oid, args("abc", "^b"), bd(b(false)), ""},
			fcase{f.oid, args("ABC", "^abc$"), bd(b(f.icase)), ""},
			fcase{f.oid, args("abc", "^ABC$"), bd(b(f.icase)), ""},
			fcase{f.oid, args("pg_toast", "^pg_"), bd(b(true)), ""},
			fcase{f.oid, args("a\nb", "a.b"), bd(b(true)), ""}, // . matches a newline unless REG_NEWLINE is set
			fcase{f.oid, args(nil, "a"), nil, ""},
			fcase{f.oid, args("a", nil), nil, ""},
		)
	}
	// The text of a name stops at its byte 0; a text keeps it.
	cases = append(cases,
		fcase{pgoid.F_NAMEREGEXEQ, args("ab\x00cd", "cd"), int64(0), ""},
		fcase{pgoid.F_NAMEREGEXEQ, args("ab\x00cd", "b$"), int64(1), ""},
		fcase{pgoid.F_NAMEREGEXNE, args("ab\x00cd", "cd"), int64(1), ""},
		fcase{pgoid.F_NAMEICREGEXEQ, args("AB\x00cd", "b$"), int64(1), ""},
	)
	runCases(t, cases)
	// A bad pattern is 2201B "invalid regular expression: ..."; the text after the colon is Go's.
	for _, oid := range []int32{pgoid.F_TEXTREGEXNE, pgoid.F_TEXTICREGEXEQ, pgoid.F_TEXTICREGEXNE,
		pgoid.F_NAMEREGEXEQ, pgoid.F_NAMEREGEXNE, pgoid.F_NAMEICREGEXEQ, pgoid.F_NAMEICREGEXNE} {
		_, _, err := (&pgfunc.Ctx{}).Call(uint32(oid), 0, args("abc", "("))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "2201B" || !strings.HasPrefix(pe.Message, "invalid regular expression: ") {
			t.Errorf("function %d, bad pattern: %v", oid, err)
		}
	}
}

// ILIKE: texticlike, texticnlike, nameiclike and nameicnlike (like.c:372 to :425) lower both sides, then match as LIKE.
func TestILike(t *testing.T) {
	var cases []fcase
	for _, f := range []struct {
		oid int32
		not bool
	}{
		{pgoid.F_TEXTICLIKE, false},
		{pgoid.F_TEXTICNLIKE, true},
		{pgoid.F_NAMEICLIKE, false},
		{pgoid.F_NAMEICNLIKE, true},
	} {
		b := func(match bool) bool { return match != f.not }
		cases = append(cases,
			fcase{f.oid, args("ABC", "a%"), bd(b(true)), ""},
			fcase{f.oid, args("abc", "A_C"), bd(b(true)), ""},
			fcase{f.oid, args("abc", "B"), bd(b(false)), ""},
			fcase{f.oid, args("É", "é"), bd(b(false)), ""}, // ASCII folding only
			fcase{f.oid, args(nil, "a"), nil, ""},
			fcase{f.oid, args("abc", nil), nil, ""},
			fcase{f.oid, args("abc", "ab\\"), nil, "22025 LIKE pattern must not end with escape character"},
		)
	}
	cases = append(cases, fcase{pgoid.F_NAMEICLIKE, args("AB\x00CD", "ab"), int64(1), ""})
	runCases(t, cases)
}

// bd is a boolean Datum: int64 1 or 0.
func bd(b bool) pgtypes.Datum {
	if b {
		return int64(1)
	}
	return int64(0)
}
