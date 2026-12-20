package pgfunc_test

import (
	"encoding/hex"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// bytea is []byte; a case marked "golden" is a row of tests/golden/types/bytea/{io,casts}.out.

func TestByteaCompare(t *testing.T) {
	bytea := [6]int32{pgoid.F_BYTEAEQ, pgoid.F_BYTEANE, pgoid.F_BYTEALT, pgoid.F_BYTEALE, pgoid.F_BYTEAGT, pgoid.F_BYTEAGE}
	var cases []fcase
	for _, c := range []struct {
		a, b []byte
		sign int
	}{
		{[]byte{1}, []byte{1}, 0},       // golden: '\x01'::bytea = '\x01'::bytea is t
		{[]byte{1}, []byte{1, 0}, -1},   // golden: '\x01' < '\x0100' is t
		{[]byte{0xff}, []byte{0x7f}, 1}, // golden: '\xff' > '\x7f' is t
		{[]byte{}, []byte{0}, -1},       // golden: '\x' < '\x00' is t
		{[]byte{}, []byte{}, 0},
		{[]byte{0, 0}, []byte{0}, 1},          // a longer string wins when the shorter is a prefix (byteagt)
		{[]byte{0x80, 1}, []byte{0x7f, 9}, 1}, // bytes are unsigned
	} {
		cases = append(cases, three(bytea, c.a, c.b, c.sign)...)
	}
	cases = append(cases, fcase{pgoid.F_BYTEAEQ, args(nil, []byte{1}), nil, ""})
	runCases(t, cases)
}

func TestByteaLength(t *testing.T) {
	// byteaoctetlen (varlena.c:3032) is octet_length(bytea) and length(bytea).
	var cases []fcase
	for _, oid := range []int32{pgoid.F_OCTET_LENGTH_BYTEA, pgoid.F_LENGTH_BYTEA} {
		cases = append(cases,
			fcase{oid, args([]byte{0, 1, 2, 3}), int64(4), ""}, // golden: length('\x00010203'::bytea) is 4
			fcase{oid, args([]byte("abc")), int64(3), ""},      // golden: octet_length('abc'::bytea) is 3
			fcase{oid, args([]byte{}), int64(0), ""},
			fcase{oid, args(nil), nil, ""},
		)
	}
	runCases(t, cases)
}

func TestByteaInt4(t *testing.T) {
	runCases(t, []fcase{
		// int4_bytea is int4send: four bytes, most significant first (varlena.c:4228).
		{pgoid.F_BYTEA_INT4, args(int64(1)), []byte{0, 0, 0, 1}, ""}, // golden: 1::int4::bytea is \x00000001
		{pgoid.F_BYTEA_INT4, args(int64(-1)), []byte{0xff, 0xff, 0xff, 0xff}, ""},
		{pgoid.F_BYTEA_INT4, args(int64(minI4)), []byte{0x80, 0, 0, 0}, ""},
		{pgoid.F_BYTEA_INT4, args(int64(maxI4)), []byte{0x7f, 0xff, 0xff, 0xff}, ""},
		{pgoid.F_BYTEA_INT4, args(nil), nil, ""},
		// bytea_int4 reads up to four bytes as an unsigned number and returns it as int4 (varlena.c:4171).
		{pgoid.F_INT4_BYTEA, args([]byte{0}), int64(0), ""}, // golden: '\x00'::bytea::int4 is 0
		{pgoid.F_INT4_BYTEA, args([]byte{}), int64(0), ""},
		{pgoid.F_INT4_BYTEA, args([]byte{1, 2}), int64(0x0102), ""},
		{pgoid.F_INT4_BYTEA, args([]byte{0xff, 0xff, 0xff, 0xff}), int64(-1), ""},
		{pgoid.F_INT4_BYTEA, args([]byte{0x80, 0, 0, 0}), int64(minI4), ""},
		{pgoid.F_INT4_BYTEA, args([]byte{0, 0, 0, 0, 1}), nil, errI4},
		{pgoid.F_INT4_BYTEA, args(nil), nil, ""},
	})
}

func TestMd5(t *testing.T) {
	// md5_text and md5_bytea (cryptohashfuncs.c:34, 59): lowercase hex of the 16-byte digest.
	runCases(t, []fcase{
		{pgoid.F_MD5_TEXT, args(""), "d41d8cd98f00b204e9800998ecf8427e", ""},         // golden: md5('')
		{pgoid.F_MD5_TEXT, args("abc"), "900150983cd24fb0d6963f7d28e17f72", ""},      // golden: md5('abc')
		{pgoid.F_MD5_BYTEA, args([]byte{0}), "93b885adfe0da089cdf634904fd59f71", ""}, // golden: md5('\x00'::bytea)
		{pgoid.F_MD5_TEXT, args(nil), nil, ""},
		{pgoid.F_MD5_BYTEA, args(nil), nil, ""},
	})
}

func TestSha(t *testing.T) {
	// sha224, sha256, sha384 and sha512 of bytea (cryptohashfuncs.c:68-130): the digest as bytea; the values are those of PostgreSQL 18.7.
	unhex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	runCases(t, []fcase{
		{pgoid.F_SHA224, args([]byte("abc")), unhex("23097d223405d8228642a477bda255b32aadbce4bda0b3f7e36c9da7"), ""},
		{pgoid.F_SHA224, args([]byte{}), unhex("d14a028c2a3a2bc9476102bb288234c415a2b01f828ea62ac5b3e42f"), ""},
		{pgoid.F_SHA256, args([]byte("abc")), unhex("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"), ""},
		{pgoid.F_SHA256, args([]byte{}), unhex("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"), ""},
		{pgoid.F_SHA256, args([]byte{0}), unhex("6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d"), ""},
		{pgoid.F_SHA256, args([]byte("é")), unhex("4a99557e4033c3539de2eb65472017cad5f9557f7a0625a09f1c3f6e2ba69c4c"), ""},
		{pgoid.F_SHA384, args([]byte("abc")), unhex("cb00753f45a35e8bb5a03d699ac65007272c32ab0eded1631a8b605a43ff5bed8086072ba1e7cc2358baeca134c825a7"), ""},
		{pgoid.F_SHA512, args([]byte("abc")), unhex("ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f"), ""},
		{pgoid.F_SHA256, args(nil), nil, ""},
	})
}
