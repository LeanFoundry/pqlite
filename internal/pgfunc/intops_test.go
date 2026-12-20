package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The expected values follow int.c and int8.c of PostgreSQL 18.7: the mixed-width arithmetic
// (int24mi at int.c:1031, int42div at int.c:1120, int48mi at int8.c:1015 and the others), int2div
// and int2mod (int.c:978, 1187), and the bit operations (int.c:1422-1525, int8.c:1214-1265).
//
// The shifts are C shifts with a count that C leaves undefined when it is negative or not below
// the width of the promoted left operand. These tables expect what gcc -O2 makes of them on
// x86-64: the SHL and SAR instructions use the count modulo 32 (modulo 64 for int8). int2shl and
// int2shr shift the int16 promoted to a 32-bit int, so int2shl(1, 16) is 65536 cut to int16, 0.

func TestIntBitOperations(t *testing.T) {
	runCases(t, []fcase{
		// unary plus
		{pgoid.F_INT2UP, args(int64(minI2)), int64(minI2), ""},
		{pgoid.F_INT4UP, args(int64(minI4)), int64(minI4), ""},
		{pgoid.F_INT8UP, args(int64(minI8)), int64(minI8), ""},
		{pgoid.F_INT2UP, args(int64(0)), int64(0), ""},
		{pgoid.F_INT4UP, args(int64(-1)), int64(-1), ""},
		{pgoid.F_INT8UP, args(int64(1)), int64(1), ""},

		// and, or, xor
		{pgoid.F_INT2AND, args(int64(-1), int64(255)), int64(255), ""},
		{pgoid.F_INT2AND, args(int64(minI2), int64(maxI2)), int64(0), ""},
		{pgoid.F_INT2OR, args(int64(3840), int64(240)), int64(4080), ""},
		{pgoid.F_INT2OR, args(int64(minI2), int64(maxI2)), int64(-1), ""},
		{pgoid.F_INT2XOR, args(int64(-1), int64(255)), int64(-256), ""},
		{pgoid.F_INT2XOR, args(int64(minI2), int64(minI2)), int64(0), ""},
		{pgoid.F_INT4AND, args(int64(6), int64(3)), int64(2), ""},
		{pgoid.F_INT4AND, args(int64(-1), int64(5)), int64(5), ""},
		{pgoid.F_INT4AND, args(int64(minI4), int64(maxI4)), int64(0), ""},
		{pgoid.F_INT4OR, args(int64(6), int64(3)), int64(7), ""},
		{pgoid.F_INT4OR, args(int64(minI4), int64(maxI4)), int64(-1), ""},
		{pgoid.F_INT4XOR, args(int64(6), int64(3)), int64(5), ""},
		{pgoid.F_INT4XOR, args(int64(-1), int64(maxI4)), int64(minI4), ""},
		{pgoid.F_INT4XOR, args(int64(minI4), int64(minI4)), int64(0), ""},
		{pgoid.F_INT8AND, args(int64(6), int64(3)), int64(2), ""},
		{pgoid.F_INT8AND, args(int64(minI8), int64(maxI8)), int64(0), ""},
		{pgoid.F_INT8AND, args(int64(-1), int64(minI8)), int64(minI8), ""},
		{pgoid.F_INT8OR, args(int64(6), int64(3)), int64(7), ""},
		{pgoid.F_INT8OR, args(int64(minI8), int64(maxI8)), int64(-1), ""},
		{pgoid.F_INT8XOR, args(int64(6), int64(3)), int64(5), ""},
		{pgoid.F_INT8XOR, args(int64(-1), int64(maxI8)), int64(minI8), ""},

		// not
		{pgoid.F_INT2NOT, args(int64(0)), int64(-1), ""},
		{pgoid.F_INT2NOT, args(int64(-1)), int64(0), ""},
		{pgoid.F_INT2NOT, args(int64(maxI2)), int64(minI2), ""},
		{pgoid.F_INT2NOT, args(int64(minI2)), int64(maxI2), ""},
		{pgoid.F_INT4NOT, args(int64(0)), int64(-1), ""},
		{pgoid.F_INT4NOT, args(int64(-1)), int64(0), ""},
		{pgoid.F_INT4NOT, args(int64(maxI4)), int64(minI4), ""},
		{pgoid.F_INT4NOT, args(int64(minI4)), int64(maxI4), ""},
		{pgoid.F_INT8NOT, args(int64(0)), int64(-1), ""},
		{pgoid.F_INT8NOT, args(int64(maxI8)), int64(minI8), ""},
		{pgoid.F_INT8NOT, args(int64(minI8)), int64(maxI8), ""},
	})
}

func TestIntShifts(t *testing.T) {
	runCases(t, []fcase{
		// int2shl: the int16 is shifted as a 32-bit int, then cut to int16
		{pgoid.F_INT2SHL, args(int64(1), int64(0)), int64(1), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(1)), int64(2), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(14)), int64(16384), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(15)), int64(minI2), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(16)), int64(0), ""}, // 65536 cut to int16
		{pgoid.F_INT2SHL, args(int64(1), int64(17)), int64(0), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(31)), int64(0), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(32)), int64(1), ""}, // count modulo 32 (x86-64)
		{pgoid.F_INT2SHL, args(int64(1), int64(33)), int64(2), ""},
		{pgoid.F_INT2SHL, args(int64(1), int64(-1)), int64(0), ""}, // count 31 (x86-64)
		{pgoid.F_INT2SHL, args(int64(1), int64(minI4)), int64(1), ""},
		{pgoid.F_INT2SHL, args(int64(-1), int64(4)), int64(-16), ""},
		{pgoid.F_INT2SHL, args(int64(-1), int64(16)), int64(0), ""},
		{pgoid.F_INT2SHL, args(int64(maxI2), int64(1)), int64(-2), ""},
		{pgoid.F_INT2SHL, args(int64(3), int64(15)), int64(minI2), ""},
		{pgoid.F_INT2SHL, args(int64(0), int64(5)), int64(0), ""},
		// int2shr: arithmetic shift of the promoted value
		{pgoid.F_INT2SHR, args(int64(minI2), int64(15)), int64(-1), ""},
		{pgoid.F_INT2SHR, args(int64(maxI2), int64(15)), int64(0), ""},
		{pgoid.F_INT2SHR, args(int64(-8), int64(1)), int64(-4), ""},
		{pgoid.F_INT2SHR, args(int64(16), int64(0)), int64(16), ""},
		{pgoid.F_INT2SHR, args(int64(1), int64(16)), int64(0), ""},
		{pgoid.F_INT2SHR, args(int64(-1), int64(16)), int64(-1), ""},
		{pgoid.F_INT2SHR, args(int64(minI2), int64(31)), int64(-1), ""},
		{pgoid.F_INT2SHR, args(int64(4), int64(32)), int64(4), ""}, // count modulo 32 (x86-64)
		{pgoid.F_INT2SHR, args(int64(4), int64(-1)), int64(0), ""}, // count 31 (x86-64)
		{pgoid.F_INT2SHR, args(int64(-4), int64(-1)), int64(-1), ""},

		// int4shl
		{pgoid.F_INT4SHL, args(int64(1), int64(0)), int64(1), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(1)), int64(2), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(30)), int64(1073741824), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(31)), int64(minI4), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(32)), int64(1), ""}, // count modulo 32 (x86-64)
		{pgoid.F_INT4SHL, args(int64(1), int64(33)), int64(2), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(63)), int64(minI4), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(64)), int64(1), ""},
		{pgoid.F_INT4SHL, args(int64(1), int64(-1)), int64(minI4), ""}, // count 31 (x86-64)
		{pgoid.F_INT4SHL, args(int64(1), int64(minI4)), int64(1), ""},
		{pgoid.F_INT4SHL, args(int64(-1), int64(4)), int64(-16), ""},
		{pgoid.F_INT4SHL, args(int64(maxI4), int64(1)), int64(-2), ""},
		{pgoid.F_INT4SHL, args(int64(3), int64(31)), int64(minI4), ""},
		{pgoid.F_INT4SHL, args(int64(0), int64(5)), int64(0), ""},
		// int4shr
		{pgoid.F_INT4SHR, args(int64(minI4), int64(31)), int64(-1), ""},
		{pgoid.F_INT4SHR, args(int64(maxI4), int64(31)), int64(0), ""},
		{pgoid.F_INT4SHR, args(int64(-8), int64(1)), int64(-4), ""},
		{pgoid.F_INT4SHR, args(int64(-1), int64(5)), int64(-1), ""},
		{pgoid.F_INT4SHR, args(int64(16), int64(2)), int64(4), ""},
		{pgoid.F_INT4SHR, args(int64(1), int64(0)), int64(1), ""},
		{pgoid.F_INT4SHR, args(int64(16), int64(32)), int64(16), ""}, // count modulo 32 (x86-64)
		{pgoid.F_INT4SHR, args(int64(16), int64(-1)), int64(0), ""},  // count 31 (x86-64)
		{pgoid.F_INT4SHR, args(int64(-16), int64(-1)), int64(-1), ""},

		// int8shl
		{pgoid.F_INT8SHL, args(int64(1), int64(0)), int64(1), ""},
		{pgoid.F_INT8SHL, args(int64(1), int64(32)), int64(4294967296), ""},
		{pgoid.F_INT8SHL, args(int64(1), int64(62)), int64(4611686018427387904), ""},
		{pgoid.F_INT8SHL, args(int64(1), int64(63)), int64(minI8), ""},
		{pgoid.F_INT8SHL, args(int64(1), int64(64)), int64(1), ""}, // count modulo 64 (x86-64)
		{pgoid.F_INT8SHL, args(int64(1), int64(65)), int64(2), ""},
		{pgoid.F_INT8SHL, args(int64(1), int64(-1)), int64(minI8), ""}, // count 63 (x86-64)
		{pgoid.F_INT8SHL, args(int64(-1), int64(63)), int64(minI8), ""},
		{pgoid.F_INT8SHL, args(int64(3), int64(63)), int64(minI8), ""},
		{pgoid.F_INT8SHL, args(int64(maxI8), int64(1)), int64(-2), ""},
		// int8shr
		{pgoid.F_INT8SHR, args(int64(minI8), int64(63)), int64(-1), ""},
		{pgoid.F_INT8SHR, args(int64(maxI8), int64(63)), int64(0), ""},
		{pgoid.F_INT8SHR, args(int64(-8), int64(1)), int64(-4), ""},
		{pgoid.F_INT8SHR, args(int64(16), int64(64)), int64(16), ""}, // count modulo 64 (x86-64)
		{pgoid.F_INT8SHR, args(int64(16), int64(-1)), int64(0), ""},  // count 63 (x86-64)
		{pgoid.F_INT8SHR, args(int64(-16), int64(-1)), int64(-1), ""},
	})
}

func TestIntMixedArithmetic(t *testing.T) {
	runCases(t, []fcase{
		// int24: an int4 result
		{pgoid.F_INT24MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT24MI, args(int64(-1), int64(minI4)), int64(maxI4), ""},
		{pgoid.F_INT24MI, args(int64(0), int64(minI4)), nil, errI4},
		{pgoid.F_INT24MI, args(int64(minI2), int64(maxI4)), nil, errI4},
		{pgoid.F_INT24MUL, args(int64(2), int64(3)), int64(6), ""},
		{pgoid.F_INT24MUL, args(int64(0), int64(maxI4)), int64(0), ""},
		{pgoid.F_INT24MUL, args(int64(minI2), int64(65536)), int64(minI4), ""},
		{pgoid.F_INT24MUL, args(int64(minI2), int64(65537)), nil, errI4},
		{pgoid.F_INT24MUL, args(int64(maxI2), int64(maxI4)), nil, errI4},
		{pgoid.F_INT24MUL, args(int64(-1), int64(minI4)), nil, errI4},
		{pgoid.F_INT24DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT24DIV, args(int64(-7), int64(2)), int64(-3), ""},
		{pgoid.F_INT24DIV, args(int64(minI2), int64(-1)), int64(32768), ""}, // int24div: no overflow is possible
		{pgoid.F_INT24DIV, args(int64(maxI2), int64(minI4)), int64(0), ""},
		{pgoid.F_INT24DIV, args(int64(1), int64(0)), nil, errDiv},
		// int42
		{pgoid.F_INT42MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT42MI, args(int64(0), int64(minI2)), int64(32768), ""},
		{pgoid.F_INT42MI, args(int64(minI4), int64(1)), nil, errI4},
		{pgoid.F_INT42MI, args(int64(maxI4), int64(minI2)), nil, errI4},
		{pgoid.F_INT42MUL, args(int64(3), int64(4)), int64(12), ""},
		{pgoid.F_INT42MUL, args(int64(0), int64(minI2)), int64(0), ""},
		{pgoid.F_INT42MUL, args(int64(65536), int64(minI2)), int64(minI4), ""},
		{pgoid.F_INT42MUL, args(int64(maxI4), int64(2)), nil, errI4},
		{pgoid.F_INT42MUL, args(int64(minI4), int64(-1)), nil, errI4},
		{pgoid.F_INT42DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT42DIV, args(int64(-7), int64(2)), int64(-3), ""},
		{pgoid.F_INT42DIV, args(int64(maxI4), int64(minI2)), int64(-65535), ""},
		{pgoid.F_INT42DIV, args(int64(minI4), int64(1)), int64(minI4), ""},
		{pgoid.F_INT42DIV, args(int64(minI4), int64(-1)), nil, errI4}, // INT_MIN / -1
		{pgoid.F_INT42DIV, args(int64(1), int64(0)), nil, errDiv},
		// int2 with int2
		{pgoid.F_INT2DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT2DIV, args(int64(-7), int64(2)), int64(-3), ""},
		{pgoid.F_INT2DIV, args(int64(0), int64(5)), int64(0), ""},
		{pgoid.F_INT2DIV, args(int64(minI2), int64(1)), int64(minI2), ""},
		{pgoid.F_INT2DIV, args(int64(maxI2), int64(-1)), int64(-maxI2), ""},
		{pgoid.F_INT2DIV, args(int64(minI2), int64(-1)), nil, errI2}, // SHRT_MIN / -1
		{pgoid.F_INT2DIV, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_INT2MOD, args(int64(7), int64(3)), int64(1), ""},
		{pgoid.F_INT2MOD, args(int64(-7), int64(3)), int64(-1), ""}, // the sign of the dividend
		{pgoid.F_INT2MOD, args(int64(7), int64(-3)), int64(1), ""},
		{pgoid.F_INT2MOD, args(int64(minI2), int64(-1)), int64(0), ""},
		{pgoid.F_INT2MOD, args(int64(1), int64(0)), nil, errDiv},
		{pgoid.F_MOD_INT2_INT2, args(int64(7), int64(3)), int64(1), ""}, // mod(int2, int2) is int2mod
		{pgoid.F_MOD_INT2_INT2, args(int64(1), int64(0)), nil, errDiv},

		// int48: an int8 result
		{pgoid.F_INT48MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT48MI, args(int64(-1), int64(minI8)), int64(maxI8), ""},
		{pgoid.F_INT48MI, args(int64(0), int64(minI8)), nil, errI8},
		{pgoid.F_INT48MI, args(int64(minI4), int64(maxI8)), nil, errI8},
		{pgoid.F_INT48MUL, args(int64(3), int64(4)), int64(12), ""},
		{pgoid.F_INT48MUL, args(int64(0), int64(minI8)), int64(0), ""},
		{pgoid.F_INT48MUL, args(int64(1), int64(minI8)), int64(minI8), ""},
		{pgoid.F_INT48MUL, args(int64(2), int64(4611686018427387904)), nil, errI8},
		{pgoid.F_INT48MUL, args(int64(minI4), int64(maxI8)), nil, errI8},
		{pgoid.F_INT48MUL, args(int64(-1), int64(minI8)), nil, errI8},
		{pgoid.F_INT48DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT48DIV, args(int64(-7), int64(2)), int64(-3), ""},
		{pgoid.F_INT48DIV, args(int64(minI4), int64(-1)), int64(2147483648), ""}, // int48div: no overflow is possible
		{pgoid.F_INT48DIV, args(int64(5), int64(minI8)), int64(0), ""},
		{pgoid.F_INT48DIV, args(int64(1), int64(0)), nil, errDiv},
		// int84
		{pgoid.F_INT84MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT84MI, args(int64(0), int64(minI4)), int64(2147483648), ""},
		{pgoid.F_INT84MI, args(int64(minI8), int64(minI4)), int64(-9223372034707292160), ""},
		{pgoid.F_INT84MI, args(int64(minI8), int64(1)), nil, errI8},
		{pgoid.F_INT84MI, args(int64(maxI8), int64(minI4)), nil, errI8},
		{pgoid.F_INT84MUL, args(int64(3), int64(4)), int64(12), ""},
		{pgoid.F_INT84MUL, args(int64(minI8), int64(1)), int64(minI8), ""},
		{pgoid.F_INT84MUL, args(int64(4294967296), int64(minI4)), int64(minI8), ""},
		{pgoid.F_INT84MUL, args(int64(4294967296), int64(maxI4)), int64(9223372032559808512), ""},
		{pgoid.F_INT84MUL, args(int64(maxI8), int64(2)), nil, errI8},
		{pgoid.F_INT84MUL, args(int64(minI8), int64(-1)), nil, errI8},
		// int28
		{pgoid.F_INT28MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT28MI, args(int64(-1), int64(minI8)), int64(maxI8), ""},
		{pgoid.F_INT28MI, args(int64(minI2), int64(minI8)), int64(9223372036854743040), ""},
		{pgoid.F_INT28MI, args(int64(0), int64(minI8)), nil, errI8},
		{pgoid.F_INT28MI, args(int64(minI2), int64(maxI8)), nil, errI8},
		{pgoid.F_INT28MUL, args(int64(3), int64(4)), int64(12), ""},
		{pgoid.F_INT28MUL, args(int64(0), int64(minI8)), int64(0), ""},
		{pgoid.F_INT28MUL, args(int64(2), int64(4611686018427387904)), nil, errI8},
		{pgoid.F_INT28MUL, args(int64(minI2), int64(maxI8)), nil, errI8},
		{pgoid.F_INT28MUL, args(int64(-1), int64(minI8)), nil, errI8},
		{pgoid.F_INT28DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT28DIV, args(int64(minI2), int64(-1)), int64(32768), ""},
		{pgoid.F_INT28DIV, args(int64(5), int64(minI8)), int64(0), ""},
		{pgoid.F_INT28DIV, args(int64(1), int64(0)), nil, errDiv},
		// int82
		{pgoid.F_INT82MI, args(int64(5), int64(3)), int64(2), ""},
		{pgoid.F_INT82MI, args(int64(0), int64(minI2)), int64(32768), ""},
		{pgoid.F_INT82MI, args(int64(minI8), int64(1)), nil, errI8},
		{pgoid.F_INT82MI, args(int64(maxI8), int64(minI2)), nil, errI8},
		{pgoid.F_INT82MI, args(int64(maxI8), int64(-1)), nil, errI8},
		{pgoid.F_INT82MUL, args(int64(3), int64(4)), int64(12), ""},
		{pgoid.F_INT82MUL, args(int64(4611686018427387904), int64(-2)), int64(minI8), ""},
		{pgoid.F_INT82MUL, args(int64(4611686018427387904), int64(2)), nil, errI8},
		{pgoid.F_INT82MUL, args(int64(maxI8), int64(2)), nil, errI8},
		{pgoid.F_INT82MUL, args(int64(minI8), int64(-1)), nil, errI8},
		{pgoid.F_INT82DIV, args(int64(7), int64(2)), int64(3), ""},
		{pgoid.F_INT82DIV, args(int64(-7), int64(2)), int64(-3), ""},
		{pgoid.F_INT82DIV, args(int64(minI8), int64(1)), int64(minI8), ""},
		{pgoid.F_INT82DIV, args(int64(minI8), int64(-1)), nil, errI8}, // INT64_MIN / -1
		{pgoid.F_INT82DIV, args(int64(1), int64(0)), nil, errDiv},
	})
}

// TestNewIntOperatorsStrict: each function is strict, as in pg_proc: a NULL argument gives NULL
// and not an error, even where the other argument would be one.
func TestNewIntOperatorsStrict(t *testing.T) {
	var cases []fcase
	for _, oid := range []int32{
		pgoid.F_INT2UP, pgoid.F_INT4UP, pgoid.F_INT8UP,
		pgoid.F_INT2NOT, pgoid.F_INT4NOT, pgoid.F_INT8NOT,
	} {
		cases = append(cases, fcase{oid, args(nil), nil, ""})
	}
	for _, oid := range []int32{
		pgoid.F_INT2AND, pgoid.F_INT2OR, pgoid.F_INT2XOR, pgoid.F_INT2SHL, pgoid.F_INT2SHR, pgoid.F_INT2DIV, pgoid.F_INT2MOD,
		pgoid.F_INT4AND, pgoid.F_INT4OR, pgoid.F_INT4XOR, pgoid.F_INT4SHL, pgoid.F_INT4SHR,
		pgoid.F_INT8AND, pgoid.F_INT8OR, pgoid.F_INT8XOR, pgoid.F_INT8SHL, pgoid.F_INT8SHR,
		pgoid.F_INT24MI, pgoid.F_INT24MUL, pgoid.F_INT24DIV, pgoid.F_INT42MI, pgoid.F_INT42MUL, pgoid.F_INT42DIV,
		pgoid.F_INT48MI, pgoid.F_INT48MUL, pgoid.F_INT48DIV, pgoid.F_INT84MI, pgoid.F_INT84MUL,
		pgoid.F_INT28MI, pgoid.F_INT28MUL, pgoid.F_INT28DIV, pgoid.F_INT82MI, pgoid.F_INT82MUL, pgoid.F_INT82DIV,
		pgoid.F_MOD_INT2_INT2,
	} {
		cases = append(cases,
			fcase{oid, args(nil, int64(0)), nil, ""},
			fcase{oid, args(int64(1), nil), nil, ""},
			fcase{oid, args(nil, nil), nil, ""},
		)
	}
	runCases(t, cases)
}
