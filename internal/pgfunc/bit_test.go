package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// Bit strings are the string of their digits. The values are PostgreSQL 18.7's.

func TestBitCompare(t *testing.T) {
	var cases []fcase
	for _, set := range [][6]int32{
		{pgoid.F_BITEQ, pgoid.F_BITNE, pgoid.F_BITLT, pgoid.F_BITLE, pgoid.F_BITGT, pgoid.F_BITGE},
		{pgoid.F_VARBITEQ, pgoid.F_VARBITNE, pgoid.F_VARBITLT, pgoid.F_VARBITLE, pgoid.F_VARBITGT, pgoid.F_VARBITGE},
	} {
		for _, c := range []struct {
			a, b string
			sign int
		}{
			{"0", "00", -1}, {"1", "10", -1}, {"01", "1", -1}, {"10", "100", -1}, {"10000000", "100000000", -1}, {"", "0", -1},
			{"1", "11", -1}, {"100000000", "11", -1}, {"0111111111", "1", -1}, {"101", "101", 0}, {"1", "0", 1}, {"00000001", "1", -1},
		} {
			cases = append(cases, three(set, c.a, c.b, c.sign)...)
		}
		cases = append(cases, fcase{set[0], args(nil, "1"), nil, ""})
	}
	for _, oid := range []int32{pgoid.F_BITCMP, pgoid.F_VARBITCMP} {
		// The difference of the first bytes that differ, or -1 or 1 by length (memcmp on the reference server).
		for _, c := range []struct {
			a, b string
			want int64
		}{
			{"1", "01", 64}, {"0", "00", -1}, {"01", "01", 0}, {"11", "1", 64}, {"1", "11", -64}, {"", "", 0}, {"", "0", -1}, {"0", "", 1},
			{"0", "1", -128}, {"1", "0", 128}, {"101", "100", 32}, {"10", "11", -64}, {"11110000", "00001111", 225}, {"00000001", "00000010", -1},
			{"1111111100000001", "1111111100000000", 1}, {"0000000011", "0000000100", -1}, {"11111111", "1111111", 1}, {"01", "10", -64},
			{"1000000010", "1000000001", 64}, {"100000001", "10000000", 1},
		} {
			cases = append(cases, fcase{oid, args(c.a, c.b), c.want, ""})
		}
	}
	runCases(t, cases)
}

func TestBitOperators(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_BITAND, args("1100", "1010"), "1000", ""},
		{pgoid.F_BITOR, args("1100", "1010"), "1110", ""},
		{pgoid.F_BITXOR, args("1100", "1010"), "0110", ""},
		{pgoid.F_BITNOT, args("1100"), "0011", ""},
		{pgoid.F_BITAND, args("11", "1"), nil, "22026 cannot AND bit strings of different sizes"},
		{pgoid.F_BITOR, args("11", "1"), nil, "22026 cannot OR bit strings of different sizes"},
		{pgoid.F_BITXOR, args("11", "1"), nil, "22026 cannot XOR bit strings of different sizes"},
		{pgoid.F_BITSHIFTLEFT, args("1100", int64(1)), "1000", ""},
		{pgoid.F_BITSHIFTRIGHT, args("1100", int64(1)), "0110", ""},
		{pgoid.F_BITSHIFTLEFT, args("1100", int64(9)), "0000", ""},
		{pgoid.F_BITSHIFTRIGHT, args("1100", int64(-1)), "1000", ""},
		{pgoid.F_BITSHIFTLEFT, args("1100", int64(-1)), "0110", ""},
		{pgoid.F_BITSHIFTLEFT, args("1100", int64(0)), "1100", ""},
		{pgoid.F_BITCAT, args("1", "01"), "101", ""},
		{pgoid.F_BITCAT, args("", ""), "", ""},
		{pgoid.F_BITNOT, args(nil), nil, ""},
	})
}

func TestBitFunctions(t *testing.T) {
	runCases(t, []fcase{
		{pgoid.F_GET_BIT_BIT_INT4, args("1010", int64(0)), int64(1), ""},
		{pgoid.F_GET_BIT_BIT_INT4, args("1010", int64(3)), int64(0), ""},
		{pgoid.F_GET_BIT_BIT_INT4, args("1010", int64(4)), nil, "2202E bit index 4 out of valid range (0..3)"},
		{pgoid.F_GET_BIT_BIT_INT4, args("1010", int64(-1)), nil, "2202E bit index -1 out of valid range (0..3)"},
		{pgoid.F_GET_BIT_BIT_INT4, args("", int64(0)), nil, "2202E bit index 0 out of valid range (0..-1)"},
		{pgoid.F_SET_BIT_BIT_INT4_INT4, args("1010", int64(0), int64(0)), "0010", ""},
		{pgoid.F_SET_BIT_BIT_INT4_INT4, args("1010", int64(3), int64(1)), "1011", ""},
		{pgoid.F_SET_BIT_BIT_INT4_INT4, args("1010", int64(1), int64(2)), nil, "22023 new bit must be 0 or 1"},
		{pgoid.F_SET_BIT_BIT_INT4_INT4, args("1010", int64(4), int64(1)), nil, "2202E bit index 4 out of valid range (0..3)"},
		{pgoid.F_LENGTH_BIT, args("10101"), int64(5), ""},
		{pgoid.F_BIT_LENGTH_BIT, args("10101"), int64(5), ""},
		{pgoid.F_OCTET_LENGTH_BIT, args("10101"), int64(1), ""},
		{pgoid.F_OCTET_LENGTH_BIT, args("100000000"), int64(2), ""},
		{pgoid.F_BIT_COUNT_BIT, args("1011"), int64(3), ""},
		{pgoid.F_GET_BIT_BIT_INT4, args(nil, int64(0)), nil, ""},
	})
}

func TestBitCasts(t *testing.T) {
	const (
		implicit, explicit = int64(0), int64(1)
	)
	runCases(t, []fcase{
		// bit(int4, int4) and bit(int8, int4): the low bits of the two's complement, sign-extended past the width.
		{pgoid.F_BIT_INT4_INT4, args(int64(5), int64(8)), "00000101", ""},
		{pgoid.F_BIT_INT4_INT4, args(int64(-1), int64(4)), "1111", ""},
		{pgoid.F_BIT_INT4_INT4, args(int64(255), int64(3)), "111", ""},
		{pgoid.F_BIT_INT4_INT4, args(int64(5), int64(-1)), "1", ""},
		{pgoid.F_BIT_INT4_INT4, args(int64(-2), int64(40)), "1111111111111111111111111111111111111110", ""},
		{pgoid.F_BIT_INT8_INT4, args(int64(5), int64(70)), "0000000000000000000000000000000000000000000000000000000000000000000101", ""},
		{pgoid.F_BIT_INT8_INT4, args(int64(-1), int64(66)), "111111111111111111111111111111111111111111111111111111111111111111", ""},
		// int4(bit) and int8(bit): the digits as an unsigned number.
		{pgoid.F_INT4_BIT, args("0101"), int64(5), ""},
		{pgoid.F_INT4_BIT, args("11111111111111111111111111111111"), int64(-1), ""},
		{pgoid.F_INT4_BIT, args("100000000000000000000000000000000"), nil, "22003 integer out of range"},
		{pgoid.F_INT4_BIT, args(""), int64(0), ""},
		{pgoid.F_INT8_BIT, args("1"), int64(1), ""},
		{pgoid.F_INT8_BIT, args("1111111111111111111111111111111111111111111111111111111111111111"), int64(-1), ""},
		{pgoid.F_INT8_BIT, args("10000000000000000000000000000000000000000000000000000000000000000"), nil, "22003 bigint out of range"},
		// bit(bit, int4, bool): an explicit cast cuts or pads with zeros, an implicit one wants the length.
		{pgoid.F_BIT_BIT_INT4_BOOL, args("101", int64(5), explicit), "10100", ""},
		{pgoid.F_BIT_BIT_INT4_BOOL, args("10101", int64(3), explicit), "101", ""},
		{pgoid.F_BIT_BIT_INT4_BOOL, args("101", int64(3), implicit), "101", ""},
		{pgoid.F_BIT_BIT_INT4_BOOL, args("101", int64(5), implicit), nil, "22026 bit string length 3 does not match type bit(5)"},
		{pgoid.F_BIT_BIT_INT4_BOOL, args("101", int64(-1), implicit), "101", ""},
		// varbit(varbit, int4, bool)
		{pgoid.F_VARBIT, args("10101", int64(3), explicit), "101", ""},
		{pgoid.F_VARBIT, args("10101", int64(3), implicit), nil, "22001 bit string too long for type bit varying(3)"},
		{pgoid.F_VARBIT, args("101", int64(5), implicit), "101", ""},
		{pgoid.F_VARBIT, args("101", int64(-1), implicit), "101", ""},
		{pgoid.F_VARBIT, args(nil, int64(3), implicit), nil, ""},
	})
}
