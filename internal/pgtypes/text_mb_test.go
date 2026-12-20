package pgtypes

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestTextOutStopsAtNUL: the output function of a string type returns a C string, and the server
// sends strlen bytes (printtup), so a value with a byte 0 prints up to it. Send is unchanged.
func TestTextOutStopsAtNUL(t *testing.T) {
	for _, oid := range []uint32{pgoid.TEXTOID, pgoid.VARCHAROID, pgoid.BPCHAROID, pgoid.NAMEOID, pgoid.UNKNOWNOID} {
		typ, ok := Lookup(oid)
		if !ok {
			t.Fatalf("type %d is not registered", oid)
		}
		for _, c := range []struct{ in, want string }{{"a\x00b", "a"}, {"\x00", ""}, {"ab", "ab"}, {"", ""}} {
			if got, err := typ.Out(c.in, nil); err != nil || got != c.want {
				t.Errorf("type %d Out(%q) = %q, %v; want %q", oid, c.in, got, err, c.want)
			}
		}
		if b, err := typ.Send("a\x00b", nil); err != nil || string(b) != "a\x00b" {
			t.Errorf("type %d Send keeps the byte 0: %q, %v", oid, b, err)
		}
	}
}

// TestMbStrlen: pg_mbstrlen_with_len (mbutils.c:1183) stops at the first byte 0 and reports a
// character that the string cuts off, as report_invalid_encoding_int does (mbutils.c:1832).
func TestMbStrlen(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
		err  string
	}{
		{"", 0, ""},
		{"abc", 3, ""},
		{"é€😀", 3, ""},
		{"a\x00b", 1, ""},
		{"\x00\xc3", 0, ""}, // the scan never reaches the cut-off character
		{"a\xc3", 0, `22021: invalid byte sequence for encoding "UTF8": 0xc3`},
		{"\xe2\x82", 0, `22021: invalid byte sequence for encoding "UTF8": 0xe2 0x82`},
		{"\xf0\x9f\x98", 0, `22021: invalid byte sequence for encoding "UTF8": 0xf0 0x9f 0x98`},
		{"\xff\x80", 2, ""}, // bytes that start no character count as one each (pg_utf_mblen)
	} {
		got, err := MbStrlen(c.in)
		if es := errString(err); es != c.err || (err == nil && got != c.want) {
			t.Errorf("MbStrlen(%q) = %d, %q; want %d, %q", c.in, got, es, c.want, c.err)
		}
	}
}

// TestMbCharCliplen: pg_mbcharcliplen (mbutils.c:1251) gives the byte length of the first limit
// characters; it stops at a byte 0 and checks the character after the limit too.
func TestMbCharCliplen(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  int
		err   string
	}{
		{"abc", 2, 2, ""},
		{"abc", 5, 3, ""},
		{"abc", 0, 0, ""},
		{"é€😀", 2, 5, ""},
		{"é€😀", 3, 9, ""},
		{"a\x00b", 3, 1, ""},
		{"ab\xc3", 2, 0, `22021: invalid byte sequence for encoding "UTF8": 0xc3`}, // the third character is read
		{"ab\xc3", 3, 0, `22021: invalid byte sequence for encoding "UTF8": 0xc3`},
		{"a\xe2\x82", 5, 0, `22021: invalid byte sequence for encoding "UTF8": 0xe2 0x82`},
	} {
		got, err := MbCharCliplen(c.in, c.limit)
		if es := errString(err); es != c.err || (err == nil && got != c.want) {
			t.Errorf("MbCharCliplen(%q, %d) = %d, %q; want %d, %q", c.in, c.limit, got, es, c.want, c.err)
		}
	}
}
