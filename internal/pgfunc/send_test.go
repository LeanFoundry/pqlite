package pgfunc_test

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

var (
	posInf  = math.Inf(1)
	negZero = math.Copysign(0, -1)
)

// A send function returns the binary output of its type as bytea. Cases marked "golden" are rows
// of tests/golden/types/{bool,int,float,text,bytea}/io.out.

func TestSend(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_BOOLSEND, args(int64(1)), []byte{1}, ""}, // golden: boolsend(true) is \x01
		{pgoid.F_BOOLSEND, args(int64(0)), []byte{0}, ""},
		{pgoid.F_INT2SEND, args(int64(258)), []byte{1, 2}, ""}, // golden: int2send(258::int2) is \x0102
		{pgoid.F_INT2SEND, args(int64(-2)), []byte{0xff, 0xfe}, ""},
		{pgoid.F_INT4SEND, args(int64(16909060)), []byte{1, 2, 3, 4}, ""}, // golden: int4send(16909060)
		{pgoid.F_INT4SEND, args(int64(minI4)), []byte{0x80, 0, 0, 0}, ""},
		{pgoid.F_INT8SEND, args(int64(72623859790382856)), []byte{1, 2, 3, 4, 5, 6, 7, 8}, ""}, // golden: int8send(72623859790382856)
		{pgoid.F_OIDSEND, args(int64(4294967295)), []byte{0xff, 0xff, 0xff, 0xff}, ""},         // golden: oidsend('4294967295'::oid)
		{pgoid.F_FLOAT4SEND, args(1.5), []byte{0x3f, 0xc0, 0, 0}, ""},                          // golden: float4send(1.5) is \x3fc00000
		{pgoid.F_FLOAT4SEND, args(posInf), []byte{0x7f, 0x80, 0, 0}, ""},                       // golden: float4send('Infinity')
		{pgoid.F_FLOAT4SEND, args("NaN"), []byte{0x7f, 0xc0, 0, 0}, ""},
		{pgoid.F_FLOAT8SEND, args(1.5), []byte{0x3f, 0xf8, 0, 0, 0, 0, 0, 0}, ""},  // golden: float8send(1.5)
		{pgoid.F_FLOAT8SEND, args(negZero), []byte{0x80, 0, 0, 0, 0, 0, 0, 0}, ""}, // golden: float8send('-0')
		{pgoid.F_FLOAT8SEND, args("NaN"), []byte{0x7f, 0xf8, 0, 0, 0, 0, 0, 0}, ""},
		{pgoid.F_TEXTSEND, args("é"), []byte{0xc3, 0xa9}, ""}, // golden: textsend('é') is \xc3a9
		{pgoid.F_TEXTSEND, args(""), []byte{}, ""},
		{pgoid.F_VARCHARSEND, args("é"), []byte{0xc3, 0xa9}, ""},
		{pgoid.F_BPCHARSEND, args("é"), []byte{0xc3, 0xa9}, ""},
		{pgoid.F_NAMESEND, args("é"), []byte{0xc3, 0xa9}, ""},
		{pgoid.F_CHARSEND, args("a"), []byte{0x61}, ""},    // golden: charsend('a') is \x61
		{pgoid.F_CHARSEND, args("\xff"), []byte{0xff}, ""}, // golden: charsend(E'\\377'::"char") is \xff
		{pgoid.F_CHARSEND, args(""), []byte{0}, ""},
		{pgoid.F_BYTEASEND, args([]byte{0, 0xff}), []byte{0, 0xff}, ""}, // golden: byteasend('\x00ff'::bytea)
		{pgoid.F_BYTEASEND, args([]byte{}), []byte{}, ""},               // golden: byteasend('\x'::bytea)
		{pgoid.F_INT4SEND, args(nil), nil, ""},
	})
}
