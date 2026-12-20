package pgfunc_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// encode and decode are binary_encode and binary_decode (encode.c); a case marked "golden" is a row of
// tests/golden/types/bytea/encode_decode.out, the others come from reading encode.c.

const (
	errEncPrefix = "22023 unrecognized encoding: "
	errB64End    = "22023 invalid base64 end sequence"
	errB64Eq     = "22023 unexpected \"=\" while decoding base64 sequence"
	errBytea     = "22P02 invalid input syntax for type bytea"
)

func TestEncode(t *testing.T) {
	enc := func(b []byte, name string, want pgtypes.Datum) fcase {
		return fcase{pgoid.F_ENCODE, args(b, name), want, ""}
	}
	long := []byte(strings.Repeat("x", 114))
	runCases(t, []fcase{
		enc([]byte{0, 1, 2, 3, 0xff}, "hex", "00010203ff"), // golden
		enc([]byte{}, "hex", ""),
		enc([]byte("abc"), "HEX", "616263"), // golden: the name is matched without regard to case
		enc([]byte("abc"), "base64", "YWJj"),
		enc([]byte("ab"), "base64", "YWI="),
		enc([]byte("a"), "base64", "YQ=="),
		enc([]byte{}, "base64", ""),
		enc([]byte("abc"), "Base64", "YWJj"),
		enc([]byte{0xfb, 0xff}, "base64", "+/8="),
		// A line feed follows every 76 characters, and one after the 76th of a value that ends there.
		enc(long[:57], "base64", strings.Repeat("eHh4", 19)+"\n"),                                    // golden
		enc(long[:100], "base64", strings.Repeat("eHh4", 19)+"\n"+strings.Repeat("eHh4", 14)+"eA=="), // golden
		enc(long[:114], "base64", strings.Repeat("eHh4", 19)+"\n"+strings.Repeat("eHh4", 19)+"\n"),   // golden
		enc([]byte{0, 1, 0x5c, 0x61, 0xff, 0x80}, "escape", "\\000\x01\\\\a\\377\\200"),              // golden
		enc([]byte("é\n"), "escape", "\\303\\251\n"),                                                 // golden
		fcase{pgoid.F_ENCODE, args([]byte("abc"), "base64url"), nil, errEncPrefix + `"base64url"`},   // golden: 18.7 has no base64url
		fcase{pgoid.F_ENCODE, args([]byte("abc"), ""), nil, errEncPrefix + `""`},                     // golden
		fcase{pgoid.F_ENCODE, args([]byte("abc"), "hex "), nil, errEncPrefix + `"hex "`},             // golden
		fcase{pgoid.F_ENCODE, args(nil, "hex"), nil, ""},
		fcase{pgoid.F_ENCODE, args([]byte("abc"), nil), nil, ""},
	})
}

func TestDecode(t *testing.T) {
	dec := func(s, name string, want []byte) fcase { return fcase{pgoid.F_DECODE, args(s, name), want, ""} }
	bad := func(s, name, err string) fcase { return fcase{pgoid.F_DECODE, args(s, name), nil, err} }
	runCases(t, []fcase{
		dec("00010203ff", "hex", []byte{0, 1, 2, 3, 0xff}), // golden
		dec("", "hex", []byte{}),
		dec("AbCdEf", "hex", []byte{0xab, 0xcd, 0xef}),                          // golden
		dec(" 61\n62\t63 \r", "hex", []byte("abc")),                             // golden: white space between pairs
		bad("6 1", "hex", `22023 invalid hexadecimal digit: " "`),               // golden
		bad("6", "hex", "22023 invalid hexadecimal data: odd number of digits"), // golden
		bad("6g", "hex", `22023 invalid hexadecimal digit: "g"`),                // golden
		bad("g6", "hex", `22023 invalid hexadecimal digit: "g"`),                // golden
		bad("é6", "hex", `22023 invalid hexadecimal digit: "é"`),                // golden
		bad("61é", "hex", `22023 invalid hexadecimal digit: "é"`),               // golden
		dec("YWJj", "base64", []byte("abc")),
		dec("YWI=", "base64", []byte("ab")),
		dec("YQ==", "base64", []byte("a")),
		dec("", "base64", []byte{}),
		dec("Y W\nJ\tj", "base64", []byte("abc")), // golden: white space is ignored
		dec("YQ==YQ==", "base64", []byte("aa")),   // golden
		dec("YWJj\nZGVm", "BASE64", []byte("abcdef")),
		dec("YQ=a", "base64", []byte("a")), // golden: after the end sequence a letter counts as 0
		bad("YQ", "base64", errB64End),     // golden
		bad("Y", "base64", errB64End),
		bad("YWJ", "base64", errB64End),
		bad("YQ=", "base64", errB64End),
		bad("YWJjYQ===", "base64", errB64End),
		bad("=YWJj", "base64", errB64Eq), // golden
		bad("Y=", "base64", errB64Eq),
		bad("YWJj=", "base64", errB64Eq),
		bad("YWJj*", "base64", `22023 invalid symbol "*" found while decoding base64 sequence`), // golden
		bad("YWé=", "base64", `22023 invalid symbol "é" found while decoding base64 sequence`),
		dec(`abc\\def\101\000`, "escape", []byte("abc\\def\x41\x00")), // golden
		dec(`\\`, "escape", []byte{'\\'}),
		dec("", "escape", []byte{}),
		dec(`\123`, "escape", []byte{'S'}),
		dec(`\3777`, "escape", []byte{0xff, '7'}), // golden
		bad(`a\`, "escape", errBytea),             // golden
		bad(`a\1`, "escape", errBytea),
		bad(`\400`, "escape", errBytea),
		bad(`\18a`, "escape", errBytea),
		bad(`\\\`, "escape", errBytea),
		bad(`\12`, "escape", errBytea),
		bad("abc", "nope", errEncPrefix+`"nope"`),
		bad("abc", "base64url", errEncPrefix+`"base64url"`),
		fcase{pgoid.F_DECODE, args(nil, "hex"), nil, ""},
		fcase{pgoid.F_DECODE, args("61", nil), nil, ""},
	})
}

// The HINT of the base64 end sequence error.
func TestDecodeBase64Hint(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	_, _, err := ctx.Call(uint32(pgoid.F_DECODE), 0, args("YQ", "base64"))
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Hint != "Input data is missing padding, is truncated, or is otherwise corrupted." {
		t.Errorf("decode('YQ', 'base64') error = %#v; want the padding hint", err)
	}
}
