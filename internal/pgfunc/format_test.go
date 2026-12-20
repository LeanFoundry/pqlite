package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values follow text_format of varlena.c (18.7); the cases of tests/golden/types/text/format.sql are not repeated.
func TestFormat(t *testing.T) {
	I := func(oid uint32) any { return int64(oid) }
	T, I4 := I(pgoid.TEXTOID), I(pgoid.INT4OID)
	runCases(t, []fcase{
		{pgoid.F_FORMAT_TEXT_ANY, args(nil, T, "a"), nil, ""},
		{pgoid.F_FORMAT_TEXT, args(nil), nil, ""},
		{pgoid.F_FORMAT_TEXT, args("100%%"), "100%", ""},
	})
	// The width counts characters, not bytes.
	runCases(t, []fcase{
		{pgoid.F_FORMAT_TEXT_ANY, args("%4s|%-4s|", T, "é", T, "é"), "   é|é   |", ""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%*s|", I4, int64(-4), T, "x"), "x   |", ""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%*s|", T, "3", T, "x"), "  x|", ""}, // a width through its text
		{pgoid.F_FORMAT_TEXT_ANY, args("%*s|", I4, nil, T, "x"), "x|", ""},  // a NULL width is zero
		{pgoid.F_FORMAT_TEXT_ANY, args("%*s|", T, "a", T, "x"), nil, "22P02 invalid input syntax for type integer: \"a\""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%2$*1$s|", I4, int64(3), T, "x"), "  x|", ""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%1$*2$s|", T, "x", I4, int64(3)), "  x|", ""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%I %I %I", T, "select", T, "a b", T, "_ok1"), `"select" "a b" _ok1`, ""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%I", T, "a\"b"), `"a""b"`, ""},
		{pgoid.F_FORMAT_TEXT_ANY, args("%L", T, `a\b'c`), `E'a\\b''c'`, ""},
		{pgoid.F_FORMAT_TEXT, args("%"), nil, "22023 unterminated format() type specifier"},
		{pgoid.F_FORMAT_TEXT, args("%5"), nil, "22023 unterminated format() type specifier"},
		{pgoid.F_FORMAT_TEXT_ANY, args("%0$s", T, "a"), nil, "22023 format specifies argument 0, but arguments are numbered from 1"},
		{pgoid.F_FORMAT_TEXT_ANY, args("%*0$s", T, "a"), nil, "22023 format specifies argument 0, but arguments are numbered from 1"},
		{pgoid.F_FORMAT_TEXT_ANY, args("%*1s", T, "a"), nil, `22023 width argument position must be ended by "$"`},
		{pgoid.F_FORMAT_TEXT_ANY, args("%99999999999s", T, "a"), nil, "22003 number is out of range"},
		{pgoid.F_FORMAT_TEXT_ANY, args("%é", T, "a"), nil, `22023 unrecognized format() type specifier "é"`},
		{pgoid.F_FORMAT_TEXT_ANY, args("%s", int64(0), "a"), nil, "XX000 could not determine data type of format() input"},
	})
}

func TestQuoteIdent(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_QUOTE_IDENT, args("abc_1"), "abc_1", ""},
		{pgoid.F_QUOTE_IDENT, args("Abc"), `"Abc"`, ""},
		{pgoid.F_QUOTE_IDENT, args("select"), `"select"`, ""},
		{pgoid.F_QUOTE_IDENT, args("a\"b"), `"a""b"`, ""},
		{pgoid.F_QUOTE_IDENT, args(""), `""`, ""},
		{pgoid.F_QUOTE_IDENT, args(nil), nil, ""},
	})
}

// The buffer limit of the string buffer of PostgreSQL (enlargeStringInfo, stringinfo.c:357): a part of 1073741823 bytes
// or more, counted from what is written, fails with the detail; the padding and the string are enlarged one after the
// other. Below that limit the text counts against the statement's memory as it grows (53200 when it is passed),
// and the reservation is given back when format returns.
func TestFormatBufferLimit(t *testing.T) {
	T := int64(pgoid.TEXTOID)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 20)}
	_, _, err := ctx.Call(pgoid.F_FORMAT_TEXT_ANY, 0, args("%1073741823s", T, ""))
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != "54000" || pe.Message != "string buffer exceeds maximum allowed length (1073741823 bytes)" ||
		pe.Detail != "Cannot enlarge string buffer containing 0 bytes by 1073741823 more bytes." {
		t.Errorf("padding of 1073741823: %#v", err)
	}
	// The string is grown after the padding of a right-justified one, and before that of a left-justified one.
	_, _, err = ctx.Call(pgoid.F_FORMAT_TEXT_ANY, 0, args("ab%-1073741822s", T, ""))
	pe, ok = err.(*pgerr.Error)
	if !ok || pe.Code != "54000" || pe.Detail != "Cannot enlarge string buffer containing 2 bytes by 1073741822 more bytes." {
		t.Errorf("left padding after 2 bytes: %#v", err)
	}
	_, _, err = ctx.Call(pgoid.F_FORMAT_TEXT_ANY, 0, args("%*s", int64(pgoid.INT4OID), int64(10000000), T, "a"))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.OutOfMemory {
		t.Errorf("width of 10000000 under a 1 MiB statement budget: %v; want out of memory", err)
	}
	big := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(16 << 20)}
	got, _, err := big.Call(pgoid.F_FORMAT_TEXT_ANY, 0, args("%*s", int64(pgoid.INT4OID), int64(10000000), T, "a"))
	if s, _ := got.(string); err != nil || len(s) != 10000000 {
		t.Errorf("width of 10000000 under a 16 MiB statement budget: %d bytes, %v", len(s), err)
	}
	if _, _, err = big.Call(pgoid.F_FORMAT_TEXT_ANY, 0, args("%*s", int64(pgoid.INT4OID), int64(10000000), T, "a")); err != nil {
		t.Errorf("the reservation was not given back: %v", err)
	}
}
