package session

import (
	"slices"
	"testing"
)

// binArrN is the binary form of an array with the given dimensions and lower bounds.
func binArrN(elem uint32, dims, lbounds []uint32, elems ...[]byte) []byte {
	flags := uint32(0)
	for _, e := range elems {
		if e == nil {
			flags = 1
		}
	}
	b := slices.Concat(bin32(uint32(len(dims))), bin32(flags), bin32(elem))
	for i, d := range dims {
		b = slices.Concat(b, bin32(d), bin32(lbounds[i]))
	}
	for _, e := range elems {
		if e == nil {
			b = append(b, bin32(0xffffffff)...)
			continue
		}
		b = slices.Concat(b, bin32(uint32(len(e))), e)
	}
	return b
}

// binNumeric is the binary form of a numeric: base 10000 digits, the weight of the first, the
// sign (0 positive) and the display scale.
func binNumeric(weight int16, sign, dscale uint16, digits ...uint16) []byte {
	b := slices.Concat(bin16(uint16(len(digits))), bin16(uint16(weight)), bin16(sign), bin16(dscale))
	for _, d := range digits {
		b = append(b, bin16(d)...)
	}
	return b
}

// TestArrayParams: array parameters of the types that clients send, in text and in binary, and
// their results in both formats, in the shapes of array_recv and array_send.
func TestArrayParams(t *testing.T) {
	s := open(t, nil)
	cases := []struct {
		name string
		oid  uint32
		text string
		bin  []byte
	}{
		{"int8[]", 1016, "{1,-9223372036854775808,NULL,9223372036854775807}",
			binArr(20, bin64(1), bin64(1<<63), nil, bin64(1<<63-1))},
		{"text[]", 1009, `{a,"b c",NULL,"",d}`,
			binArr(25, []byte("a"), []byte("b c"), nil, []byte(""), []byte("d"))},
		{"bool[]", 1000, "{t,f,NULL}", binArr(16, []byte{1}, []byte{0}, nil)},
		{"numeric[]", 1231, "{1.5,-0.01,NULL,12345.678}",
			binArr(1700, binNumeric(0, 0, 1, 1, 5000), binNumeric(-1, 0x4000, 2, 100), nil, binNumeric(1, 0, 3, 1, 2345, 6780))},
		{"timestamptz[]", 1185, `{"2000-01-01 00:00:00+00",NULL,"1999-12-31 23:59:59+00"}`,
			binArr(1184, bin64(0), nil, bin64(1<<64-1000000))},
		{"float8[]", 1022, "{1.5,NaN,-Infinity}", binArr(701, bin64(0x3ff8000000000000), bin64(0x7ff8000000000000), bin64(0xfff0000000000000))},
		{"varchar[]", 1015, "{a,b}", binArr(1043, []byte("a"), []byte("b"))},
		{"bytea[]", 1001, `{"\\x6162",NULL}`, binArr(17, []byte("ab"), nil)},
		{"date[]", 1182, "{2000-01-02}", binArr(1082, bin32(1))},
		{"int4[] 2-D", 1007, "{{1,2},{3,4}}",
			binArrN(23, []uint32{2, 2}, []uint32{1, 1}, bin32(1), bin32(2), bin32(3), bin32(4))},
		{"int4[] lower bound 0", 1007, "[0:1]={1,2}", binArrN(23, []uint32{2}, []uint32{0}, bin32(1), bin32(2))},
		{"int4[] empty", 1007, "{}", slices.Concat(bin32(0), bin32(0), bin32(23))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mustParse(t, s, "", "SELECT $1", c.oid)
			for _, f := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
				in, want := []byte(c.text), c.text
				if f[0] == 1 {
					in = c.bin
				}
				if f[1] == 1 {
					want = string(c.bin)
				}
				if got := bindPass(t, s, in, f[0], f[1]); got != want {
					t.Errorf("parameter format %d, result format %d: %q, want %q", f[0], f[1], got, want)
				}
			}
		})
	}
}
