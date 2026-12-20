package pgfunc

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The integer types are int64 Datums. The functions work in int64 and check the range of the result
// type: the sum, difference and product of two int4 or two int2 values fit in an int64, so the check
// of the narrow type stands for the overflow macros of common/int.h.

func init() {
	// Each function is registered by the pg_proc OID, with the C function (prosrc) it ports.
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_INT4PL, bin(add(in32))},  // int4pl, int.c:820
		{pgoid.F_INT4MI, bin(sub(in32))},  // int4mi, int.c:834
		{pgoid.F_INT4MUL, bin(mul(in32))}, // int4mul, int.c:848
		{pgoid.F_INT4DIV, bin(div(in32))}, // int4div, int.c:862
		{pgoid.F_INT4MOD, bin(mod)},       // int4mod, int.c:1159
		{pgoid.F_MOD_INT4_INT4, bin(mod)}, // mod(int4, int4) is int4mod too
		{pgoid.F_INT4UM, un(neg(in32))},   // int4um, int.c:800
		{pgoid.F_INT4ABS, un(abs(in32))},  // int4abs, int.c:1220
		{pgoid.F_ABS_INT4, un(abs(in32))}, // abs(int4) is int4abs too
		{pgoid.F_INT2PL, bin(add(in16))},  // int2pl, int.c:935
		{pgoid.F_INT2MI, bin(sub(in16))},  // int2mi, int.c:949
		{pgoid.F_INT2MUL, bin(mul(in16))}, // int2mul, int.c:963
		{pgoid.F_INT2UM, un(neg(in16))},   // int2um, int.c:915
		{pgoid.F_INT2ABS, un(abs(in16))},  // int2abs, int.c:1234
		{pgoid.F_ABS_INT2, un(abs(in16))}, // abs(int2) is int2abs too
		{pgoid.F_INT24PL, bin(add(in32))}, // int24pl, int.c:1017
		{pgoid.F_INT42PL, bin(add(in32))}, // int42pl, int.c:1078
		{pgoid.F_INT8PL, bin(add64)},      // int8pl, int8.c:462
		{pgoid.F_INT8MI, bin(sub64)},      // int8mi, int8.c:476
		{pgoid.F_INT8MUL, bin(mul64)},     // int8mul, int8.c:490
		{pgoid.F_INT8DIV, bin(div64)},     // int8div, int8.c:504
		{pgoid.F_INT8MOD, bin(mod)},       // int8mod, int8.c:563
		{pgoid.F_MOD_INT8_INT8, bin(mod)}, // mod(int8, int8) is int8mod too
		{pgoid.F_INT8UM, un(neg64)},       // int8um, int8.c:440
		{pgoid.F_INT8ABS, un(abs64)},      // int8abs, int8.c:546
		{pgoid.F_ABS_INT8, un(abs64)},     // abs(int8) is int8abs too
		{pgoid.F_INT48PL, bin(add64)},     // int48pl, int8.c:1001
		{pgoid.F_INT84PL, bin(add64)},     // int84pl, int8.c:920
		{pgoid.F_INT28PL, bin(add64)},     // int28pl, int8.c:1143
		{pgoid.F_INT82PL, bin(add64)},     // int82pl, int8.c:1062
		{pgoid.F_INT84DIV, bin(div64)},    // int84div, int8.c:962
		{pgoid.F_INT4_INT2, un(identity)}, // i2toi4, int.c:369
		{pgoid.F_INT2_INT4, un(in16)},     // i4toi2, int.c:377
		{pgoid.F_INT8_INT4, un(identity)}, // int48, int8.c:1271
		{pgoid.F_INT4_INT8, un(in32)},     // int84, int8.c:1279
		{pgoid.F_INT8_INT2, un(identity)}, // int28, int8.c:1292
		{pgoid.F_INT2_INT8, un(in16)},     // int82, int8.c:1300
		{pgoid.F_CHAR_INT4, i4tochar},     // i4tochar, char.c:190
		{pgoid.F_INT4_CHAR, chartoi4},     // chartoi4, char.c:182

		{pgoid.F_INT2UP, un(identity)},     // int2up, int.c:927
		{pgoid.F_INT4UP, un(identity)},     // int4up, int.c:812
		{pgoid.F_INT8UP, un(identity)},     // int8up, int8.c:454
		{pgoid.F_INT2DIV, bin(div(in16))},  // int2div, int.c:978
		{pgoid.F_INT2MOD, bin(mod)},        // int2mod, int.c:1187
		{pgoid.F_MOD_INT2_INT2, bin(mod)},  // mod(int2, int2) is int2mod too
		{pgoid.F_INT24MI, bin(sub(in32))},  // int24mi, int.c:1031
		{pgoid.F_INT24MUL, bin(mul(in32))}, // int24mul, int.c:1045
		{pgoid.F_INT24DIV, bin(div(in32))}, // int24div, int.c:1059: no overflow is possible
		{pgoid.F_INT42MI, bin(sub(in32))},  // int42mi, int.c:1092
		{pgoid.F_INT42MUL, bin(mul(in32))}, // int42mul, int.c:1106
		{pgoid.F_INT42DIV, bin(div(in32))}, // int42div, int.c:1120
		{pgoid.F_INT48MI, bin(sub64)},      // int48mi, int8.c:1015
		{pgoid.F_INT48MUL, bin(mul64)},     // int48mul, int8.c:1029
		{pgoid.F_INT48DIV, bin(div64)},     // int48div, int8.c:1043
		{pgoid.F_INT84MI, bin(sub64)},      // int84mi, int8.c:934
		{pgoid.F_INT84MUL, bin(mul64)},     // int84mul, int8.c:948
		{pgoid.F_INT28MI, bin(sub64)},      // int28mi, int8.c:1157
		{pgoid.F_INT28MUL, bin(mul64)},     // int28mul, int8.c:1171
		{pgoid.F_INT28DIV, bin(div64)},     // int28div, int8.c:1185
		{pgoid.F_INT82MI, bin(sub64)},      // int82mi, int8.c:1076
		{pgoid.F_INT82MUL, bin(mul64)},     // int82mul, int8.c:1090
		{pgoid.F_INT82DIV, bin(div64)},     // int82div, int8.c:1104

		// The bit operations are the same on the sign-extended int64 of each width.
		{pgoid.F_INT2AND, bin(and)},     // int2and, int.c:1475
		{pgoid.F_INT2OR, bin(or)},       // int2or, int.c:1484
		{pgoid.F_INT2XOR, bin(xor)},     // int2xor, int.c:1493
		{pgoid.F_INT2NOT, un(not)},      // int2not, int.c:1502
		{pgoid.F_INT2SHL, bin(int2shl)}, // int2shl, int.c:1511
		{pgoid.F_INT2SHR, bin(int2shr)}, // int2shr, int.c:1520
		{pgoid.F_INT4AND, bin(and)},     // int4and, int.c:1422
		{pgoid.F_INT4OR, bin(or)},       // int4or, int.c:1431
		{pgoid.F_INT4XOR, bin(xor)},     // int4xor, int.c:1440
		{pgoid.F_INT4NOT, un(not)},      // int4not, int.c:1467
		{pgoid.F_INT4SHL, bin(int4shl)}, // int4shl, int.c:1449
		{pgoid.F_INT4SHR, bin(int4shr)}, // int4shr, int.c:1458
		{pgoid.F_INT8AND, bin(and)},     // int8and, int8.c:1214
		{pgoid.F_INT8OR, bin(or)},       // int8or, int8.c:1223
		{pgoid.F_INT8XOR, bin(xor)},     // int8xor, int8.c:1232
		{pgoid.F_INT8NOT, un(not)},      // int8not, int8.c:1241
		{pgoid.F_INT8SHL, bin(int8shl)}, // int8shl, int8.c:1249
		{pgoid.F_INT8SHR, bin(int8shr)}, // int8shr, int8.c:1258
	} {
		Register(r.oid, r.f)
	}

	// The six comparisons of int2, int4 and int8 (int.c:425-532, int8.c:113-167), and of each of
	// them with each other: int24 and int42 (int.c:533-640), int84, int48, int82 and int28 (int8.c:170-394).
	registerCompare([6]int32{pgoid.F_INT2EQ, pgoid.F_INT2NE, pgoid.F_INT2LT, pgoid.F_INT2LE, pgoid.F_INT2GT, pgoid.F_INT2GE})
	registerCompare([6]int32{pgoid.F_INT4EQ, pgoid.F_INT4NE, pgoid.F_INT4LT, pgoid.F_INT4LE, pgoid.F_INT4GT, pgoid.F_INT4GE})
	registerCompare([6]int32{pgoid.F_INT8EQ, pgoid.F_INT8NE, pgoid.F_INT8LT, pgoid.F_INT8LE, pgoid.F_INT8GT, pgoid.F_INT8GE})
	registerCompare([6]int32{pgoid.F_INT24EQ, pgoid.F_INT24NE, pgoid.F_INT24LT, pgoid.F_INT24LE, pgoid.F_INT24GT, pgoid.F_INT24GE})
	registerCompare([6]int32{pgoid.F_INT42EQ, pgoid.F_INT42NE, pgoid.F_INT42LT, pgoid.F_INT42LE, pgoid.F_INT42GT, pgoid.F_INT42GE})
	registerCompare([6]int32{pgoid.F_INT28EQ, pgoid.F_INT28NE, pgoid.F_INT28LT, pgoid.F_INT28LE, pgoid.F_INT28GT, pgoid.F_INT28GE})
	registerCompare([6]int32{pgoid.F_INT82EQ, pgoid.F_INT82NE, pgoid.F_INT82LT, pgoid.F_INT82LE, pgoid.F_INT82GT, pgoid.F_INT82GE})
	registerCompare([6]int32{pgoid.F_INT48EQ, pgoid.F_INT48NE, pgoid.F_INT48LT, pgoid.F_INT48LE, pgoid.F_INT48GT, pgoid.F_INT48GE})
	registerCompare([6]int32{pgoid.F_INT84EQ, pgoid.F_INT84NE, pgoid.F_INT84LT, pgoid.F_INT84LE, pgoid.F_INT84GT, pgoid.F_INT84GE})
}

// intOps are the comparisons in the order eq, ne, lt, le, gt, ge.
var intOps = [6]func(a, b int64) bool{
	func(a, b int64) bool { return a == b },
	func(a, b int64) bool { return a != b },
	func(a, b int64) bool { return a < b },
	func(a, b int64) bool { return a <= b },
	func(a, b int64) bool { return a > b },
	func(a, b int64) bool { return a >= b },
}

// registerCompare registers the six comparison functions of one integer-like type, in the order of
// intOps. The comparisons of bool, int2, int4, int8 and oid are all numeric on int64.
func registerCompare(oids [6]int32) {
	for i, oid := range oids {
		Register(oid, compare(intOps[i]))
	}
}

// boolDatum is the stored boolean.
func boolDatum(b bool) pgtypes.Datum {
	if b {
		return int64(1)
	}
	return int64(0)
}

// argInt returns args[i] as an integer; any other Go type is a caller's bug.
func argInt(args []pgtypes.Datum, i int) (int64, error) {
	v, ok := args[i].(int64)
	if !ok {
		return 0, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T, not an integer", i+1, args[i])
	}
	return v, nil
}

func compare(op func(a, b int64) bool) Func {
	return bin(func(a, b int64) (int64, error) {
		if op(a, b) {
			return 1, nil
		}
		return 0, nil
	})
}

func bin(f func(a, b int64) (int64, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		b, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		return f(a, b)
	}
}

func un(f func(a int64) (int64, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		return f(a)
	}
}

func identity(a int64) (int64, error) { return a, nil }

// in32 and in16 check the range of a result.
func in32(v int64) (int64, error) {
	if v < math.MinInt32 || v > math.MaxInt32 {
		return 0, errInt4Range()
	}
	return v, nil
}

func in16(v int64) (int64, error) {
	if v < math.MinInt16 || v > math.MaxInt16 {
		return 0, errInt2Range()
	}
	return v, nil
}

type rangeCheck func(int64) (int64, error)

func add(chk rangeCheck) func(a, b int64) (int64, error) {
	return func(a, b int64) (int64, error) { return chk(a + b) }
}

func sub(chk rangeCheck) func(a, b int64) (int64, error) {
	return func(a, b int64) (int64, error) { return chk(a - b) }
}

func mul(chk rangeCheck) func(a, b int64) (int64, error) {
	return func(a, b int64) (int64, error) { return chk(a * b) }
}

// div is int4div: a zero divisor is 22012, and the one quotient that does not fit, minimum / -1,
// is out of range.
func div(chk rangeCheck) func(a, b int64) (int64, error) {
	return func(a, b int64) (int64, error) {
		if b == 0 {
			return 0, errDivByZero()
		}
		return chk(a / b)
	}
}

// mod is int4mod and int8mod: a divisor of -1 gives 0, as the C does to avoid the trap of minimum % -1.
func mod(a, b int64) (int64, error) {
	if b == 0 {
		return 0, errDivByZero()
	}
	if b == -1 {
		return 0, nil
	}
	return a % b, nil
}

func and(a, b int64) (int64, error) { return a & b, nil }
func or(a, b int64) (int64, error)  { return a | b, nil }
func xor(a, b int64) (int64, error) { return a ^ b, nil }
func not(a int64) (int64, error)    { return ^a, nil }

// The shifts are C shifts, whose count C leaves undefined when it is negative or not below the
// width of the promoted left operand. These are what gcc makes of them on x86-64, where SHL and
// SAR use the count modulo the width: 32 for int2 and int4, 64 for int8. The count is an int4,
// whose low bits are those of the int64, negative or not. int2shl and int2shr shift the int16
// promoted to a 32-bit int, so int2shl(1, 16) is 65536 cut to int16, which is 0.
func int2shl(a, n int64) (int64, error) { return int64(int16(int32(a) << (uint(n) & 31))), nil } // int.c:1511
func int2shr(a, n int64) (int64, error) { return int64(int16(int32(a) >> (uint(n) & 31))), nil } // int.c:1520
func int4shl(a, n int64) (int64, error) { return int64(int32(a) << (uint(n) & 31)), nil }        // int.c:1449
func int4shr(a, n int64) (int64, error) { return int64(int32(a) >> (uint(n) & 31)), nil }        // int.c:1458
func int8shl(a, n int64) (int64, error) { return a << (uint(n) & 63), nil }                      // int8.c:1249
func int8shr(a, n int64) (int64, error) { return a >> (uint(n) & 63), nil }                      // int8.c:1258

func neg(chk rangeCheck) func(a int64) (int64, error) {
	return func(a int64) (int64, error) { return chk(-a) }
}

func abs(chk rangeCheck) func(a int64) (int64, error) {
	return func(a int64) (int64, error) {
		if a < 0 {
			a = -a
		}
		return chk(a)
	}
}

// add64, sub64 and mul64 are int8pl, int8mi and int8mul: pg_add_s64_overflow and its relatives.
func add64(a, b int64) (int64, error) {
	r := a + b
	if (a >= 0) == (b >= 0) && (r >= 0) != (a >= 0) {
		return 0, errInt8Range()
	}
	return r, nil
}

func sub64(a, b int64) (int64, error) {
	r := a - b
	if (a >= 0) != (b >= 0) && (r >= 0) != (a >= 0) {
		return 0, errInt8Range()
	}
	return r, nil
}

func mul64(a, b int64) (int64, error) {
	r := a * b
	if a != 0 && (r/a != b || a == -1 && b == math.MinInt64) {
		return 0, errInt8Range()
	}
	return r, nil
}

// div64 is int8div and int84div (int8.c:504): minimum / -1 is "bigint out of range".
func div64(a, b int64) (int64, error) {
	if b == 0 {
		return 0, errDivByZero()
	}
	if b == -1 {
		return neg64(a)
	}
	return a / b, nil
}

func neg64(a int64) (int64, error) {
	if a == math.MinInt64 {
		return 0, errInt8Range()
	}
	return -a, nil
}

func abs64(a int64) (int64, error) {
	if a < 0 {
		return neg64(a)
	}
	return a, nil
}

// charDatum is the stored "char": the byte as a string of 1 byte, or "" for the byte 0.
func charDatum(c byte) pgtypes.Datum {
	if c == 0 {
		return ""
	}
	return string([]byte{c})
}

// i4tochar converts int4 to "char": a value outside the range of a signed byte is an error
// (char.c:190), and the byte is its two's complement.
func i4tochar(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	if v < math.MinInt8 || v > math.MaxInt8 {
		return nil, errCharRange()
	}
	return charDatum(byte(int8(v))), nil
}

// chartoi4 converts "char" to int4: the byte is a signed value (char.c:182).
func chartoi4(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	s, ok := args[0].(string)
	if !ok || len(s) > 1 {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: argument 1 is %v, not a \"char\"", args[0])
	}
	if s == "" {
		return int64(0), nil
	}
	return int64(int8(s[0])), nil
}
