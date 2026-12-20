package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The expected values below follow the C of PostgreSQL 18.7: int.c (int4pl at line 820 and its
// neighbours), int8.c (int8pl at line 462), and the overflow macros of common/int.h; the casts
// of types/int/casts.out are marked.

func TestIntArithmetic(t *testing.T) {
	runCases(t, []fcase{
		// int4
		{pgoid.F_INT4PL, args(int64(1), int64(2)), int64(3), ""},
		{pgoid.F_INT4PL, args(int64(maxI4), int64(0)), int64(maxI4), ""},
		{pgoid.F_INT4PL, args(int64(maxI4), int64(1)), nil, errI4},
		{pgoid.F_INT4PL, args(int64(minI4), int64(-1)), nil, errI4},
		{pgoid.F_INT4MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT4MI, args(int64(minI4), int64(1)), nil, errI4},
		{pgoid.F_INT4MI, args(int64(0), int64(minI4)), nil, errI4},
		{pgoid.F_INT4MUL, args(int64(0), int64(-5)), int64(0), ""},
		{pgoid.F_INT4MUL, args(int64(-65536), int64(32768)), int64(minI4), ""},
		{pgoid.F_INT4MUL, args(int64(65536), int64(32768)), nil, errI4},
		{pgoid.F_INT4MUL, args(int64(46341), int64(46341)), nil, errI4},
		{pgoid.F_INT4DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT4DIV, args(int64(-7), int64(2)), int64(-3), ""}, // truncates toward zero
		{pgoid.F_INT4DIV, args(int64(minI4), int64(1)), int64(minI4), ""},
		{pgoid.F_INT4DIV, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_INT4DIV, args(int64(minI4), int64(-1)), nil, errI4},
		{pgoid.F_INT4MOD, args(int64(7), int64(3)), int64(1), ""},
		{pgoid.F_INT4MOD, args(int64(-7), int64(3)), int64(-1), ""}, // the sign of the dividend
		{pgoid.F_INT4MOD, args(int64(7), int64(-3)), int64(1), ""},
		{pgoid.F_INT4MOD, args(int64(minI4), int64(-1)), int64(0), ""}, // int4mod special case
		{pgoid.F_INT4MOD, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_MOD_INT4_INT4, args(int64(7), int64(3)), int64(1), ""},
		{pgoid.F_INT4UM, args(int64(5)), int64(-5), ""},
		{pgoid.F_INT4UM, args(int64(0)), int64(0), ""},
		{pgoid.F_INT4UM, args(int64(minI4)), nil, errI4},
		{pgoid.F_INT4ABS, args(int64(-5)), int64(5), ""},
		{pgoid.F_INT4ABS, args(int64(maxI4)), int64(maxI4), ""},
		{pgoid.F_INT4ABS, args(int64(minI4)), nil, errI4},
		{pgoid.F_ABS_INT4, args(int64(-5)), int64(5), ""},

		// int2
		{pgoid.F_INT2PL, args(int64(1), int64(2)), int64(3), ""},
		{pgoid.F_INT2PL, args(int64(maxI2), int64(1)), nil, errI2},
		{pgoid.F_INT2PL, args(int64(minI2), int64(-1)), nil, errI2},
		{pgoid.F_INT2MI, args(int64(minI2), int64(1)), nil, errI2},
		{pgoid.F_INT2MI, args(int64(0), int64(minI2)), nil, errI2},
		{pgoid.F_INT2MUL, args(int64(-256), int64(128)), int64(minI2), ""},
		{pgoid.F_INT2MUL, args(int64(256), int64(128)), nil, errI2},
		{pgoid.F_INT2UM, args(int64(7)), int64(-7), ""},
		{pgoid.F_INT2UM, args(int64(minI2)), nil, errI2},
		{pgoid.F_INT2ABS, args(int64(-7)), int64(7), ""},
		{pgoid.F_INT2ABS, args(int64(minI2)), nil, errI2},
		{pgoid.F_ABS_INT2, args(int64(-7)), int64(7), ""},

		// int8
		{pgoid.F_INT8PL, args(int64(1), int64(2)), int64(3), ""},
		{pgoid.F_INT8PL, args(int64(maxI8), int64(1)), nil, errI8},
		{pgoid.F_INT8PL, args(int64(minI8), int64(-1)), nil, errI8},
		{pgoid.F_INT8PL, args(int64(maxI8), int64(minI8)), int64(-1), ""},
		{pgoid.F_INT8MI, args(int64(minI8), int64(1)), nil, errI8},
		{pgoid.F_INT8MI, args(int64(0), int64(minI8)), nil, errI8},
		{pgoid.F_INT8MI, args(int64(-1), int64(minI8)), int64(maxI8), ""},
		{pgoid.F_INT8MUL, args(int64(4294967296), int64(-2147483648)), int64(minI8), ""},
		{pgoid.F_INT8MUL, args(int64(4294967296), int64(2147483648)), nil, errI8},
		{pgoid.F_INT8MUL, args(int64(minI8), int64(-1)), nil, errI8},
		{pgoid.F_INT8MUL, args(int64(-1), int64(minI8)), nil, errI8},
		{pgoid.F_INT8MUL, args(int64(0), int64(minI8)), int64(0), ""},
		{pgoid.F_INT8DIV, args(int64(-7), int64(2)), int64(-3), ""},
		{pgoid.F_INT8DIV, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_INT8DIV, args(int64(minI8), int64(-1)), nil, errI8},
		{pgoid.F_INT8MOD, args(int64(-7), int64(3)), int64(-1), ""},
		{pgoid.F_INT8MOD, args(int64(minI8), int64(-1)), int64(0), ""},
		{pgoid.F_INT8MOD, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_MOD_INT8_INT8, args(int64(7), int64(3)), int64(1), ""},
		{pgoid.F_INT8UM, args(int64(5)), int64(-5), ""},
		{pgoid.F_INT8UM, args(int64(minI8)), nil, errI8},
		{pgoid.F_INT8ABS, args(int64(-5)), int64(5), ""},
		{pgoid.F_INT8ABS, args(int64(minI8)), nil, errI8},
		{pgoid.F_ABS_INT8, args(int64(-5)), int64(5), ""},

		// mixed widths: the result type decides the range
		{pgoid.F_INT24PL, args(int64(maxI2), int64(maxI4-maxI2)), int64(maxI4), ""},
		{pgoid.F_INT24PL, args(int64(1), int64(maxI4)), nil, errI4},
		{pgoid.F_INT42PL, args(int64(maxI4), int64(1)), nil, errI4},
		{pgoid.F_INT42PL, args(int64(minI4), int64(minI2)), nil, errI4},
		{pgoid.F_INT48PL, args(int64(maxI4), int64(1)), int64(maxI4 + 1), ""},
		{pgoid.F_INT48PL, args(int64(1), int64(maxI8)), nil, errI8},
		{pgoid.F_INT84PL, args(int64(maxI8), int64(1)), nil, errI8},
		{pgoid.F_INT84PL, args(int64(1), int64(2)), int64(3), ""},
		{pgoid.F_INT28PL, args(int64(minI2), int64(minI8)), nil, errI8},
		{pgoid.F_INT28PL, args(int64(1), int64(2)), int64(3), ""},
		{pgoid.F_INT82PL, args(int64(maxI8), int64(1)), nil, errI8},
		{pgoid.F_INT82PL, args(int64(1), int64(2)), int64(3), ""},
		{pgoid.F_INT84DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT84DIV, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_INT84DIV, args(int64(minI8), int64(-1)), nil, errI8},

		// a strict function does not see a NULL
		{pgoid.F_INT4PL, args(nil, int64(1)), nil, ""},
		{pgoid.F_INT8DIV, args(int64(1), nil), nil, ""},
		{pgoid.F_INT2UM, args(nil), nil, ""},
	})
}

func TestIntComparisons(t *testing.T) {
	// The operators in the order eq, ne, lt, le, gt, ge.
	families := map[string][6]int32{
		"int2": {pgoid.F_INT2EQ, pgoid.F_INT2NE, pgoid.F_INT2LT, pgoid.F_INT2LE, pgoid.F_INT2GT, pgoid.F_INT2GE},
		"int4": {pgoid.F_INT4EQ, pgoid.F_INT4NE, pgoid.F_INT4LT, pgoid.F_INT4LE, pgoid.F_INT4GT, pgoid.F_INT4GE},
		"int8": {pgoid.F_INT8EQ, pgoid.F_INT8NE, pgoid.F_INT8LT, pgoid.F_INT8LE, pgoid.F_INT8GT, pgoid.F_INT8GE},
		"oid":  {pgoid.F_OIDEQ, pgoid.F_OIDNE, pgoid.F_OIDLT, pgoid.F_OIDLE, pgoid.F_OIDGT, pgoid.F_OIDGE},
	}
	// For (a, b) = (1, 2), (2, 2), (2, 1), each operator's answer.
	want := [6][3]int64{
		{0, 1, 0}, // eq
		{1, 0, 1}, // ne
		{1, 0, 0}, // lt
		{1, 1, 0}, // le
		{0, 0, 1}, // gt
		{0, 1, 1}, // ge
	}
	pairs := [3][2]int64{{1, 2}, {2, 2}, {2, 1}}
	var cases []fcase
	for _, oids := range families {
		for op, oid := range oids {
			for i, p := range pairs {
				cases = append(cases, fcase{oid, args(p[0], p[1]), want[op][i], ""})
			}
			cases = append(cases, fcase{oid, args(nil, int64(1)), nil, ""})
		}
	}
	// An oid is unsigned: 3000000000 is above 5 although it is above the int4 range.
	cases = append(cases,
		fcase{pgoid.F_OIDGT, args(int64(3000000000), int64(5)), int64(1), ""},
		fcase{pgoid.F_OIDLT, args(int64(3000000000), int64(5)), int64(0), ""},
		// the cross-type comparisons that the golden statements use
		fcase{pgoid.F_INT84GT, args(int64(5), int64(3)), int64(1), ""},
		fcase{pgoid.F_INT84GT, args(int64(3), int64(5)), int64(0), ""},
		fcase{pgoid.F_INT28EQ, args(int64(3), int64(3)), int64(1), ""},
		fcase{pgoid.F_INT28EQ, args(int64(3), int64(4)), int64(0), ""},
	)
	runCases(t, cases)
}

func TestIntCasts(t *testing.T) {
	runCases(t, []fcase{
		// types/int/casts.out: 32767::int2::int4::int8, (-1)::int8::int4::int2, 70000::int4::int8
		{pgoid.F_INT4_INT2, args(int64(32767)), int64(32767), ""},
		{pgoid.F_INT8_INT4, args(int64(70000)), int64(70000), ""},
		{pgoid.F_INT4_INT8, args(int64(-1)), int64(-1), ""},
		{pgoid.F_INT2_INT4, args(int64(-1)), int64(-1), ""},
		// 32768::int4::int2, (-32769)::int4::int2: smallint out of range
		{pgoid.F_INT2_INT4, args(int64(32768)), nil, errI2},
		{pgoid.F_INT2_INT4, args(int64(-32769)), nil, errI2},
		{pgoid.F_INT2_INT4, args(int64(minI2)), int64(minI2), ""},
		// 2147483648::int8::int4, (-2147483649)::int8::int4: integer out of range
		{pgoid.F_INT4_INT8, args(int64(2147483648)), nil, errI4},
		{pgoid.F_INT4_INT8, args(int64(-2147483649)), nil, errI4},
		{pgoid.F_INT4_INT8, args(int64(minI4)), int64(minI4), ""},
		// 65536::int8::int2: smallint out of range
		{pgoid.F_INT2_INT8, args(int64(65536)), nil, errI2},
		{pgoid.F_INT2_INT8, args(int64(maxI2)), int64(maxI2), ""},
		{pgoid.F_INT8_INT2, args(int64(-5)), int64(-5), ""},

		// i4tochar: out of the range of a signed byte is an error (char.c:190); the byte is the
		// two's complement; the byte 0 is the empty string.
		{pgoid.F_CHAR_INT4, args(int64(65)), "A", ""},
		{pgoid.F_CHAR_INT4, args(int64(0)), "", ""},
		{pgoid.F_CHAR_INT4, args(int64(127)), "\x7f", ""},
		{pgoid.F_CHAR_INT4, args(int64(-128)), "\x80", ""},
		{pgoid.F_CHAR_INT4, args(int64(-1)), "\xff", ""},
		{pgoid.F_CHAR_INT4, args(int64(128)), nil, `22003 "char" out of range`},
		{pgoid.F_CHAR_INT4, args(int64(-129)), nil, `22003 "char" out of range`},
		// chartoi4 reads the byte as signed (char.c:182)
		{pgoid.F_INT4_CHAR, args("A"), int64(65), ""},
		{pgoid.F_INT4_CHAR, args(""), int64(0), ""},
		{pgoid.F_INT4_CHAR, args("\x80"), int64(-128), ""},
		{pgoid.F_INT4_CHAR, args("\xff"), int64(-1), ""},
		{pgoid.F_INT4_CHAR, args(nil), nil, ""},
	})
}
