package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// A bit or bit varying value is a string of its digits, "1010" (see package pgtypes). The functions are those of
// varbit.c.

func init() {
	// biteq .. bitle and varbiteq .. varbitle (varbit.c:1010-1120), and bit_cmp, btvarbitcmp (:1127): the bytes with
	// the padding zero, then the length, which is the order of the digit strings.
	registerOrder([6]int32{pgoid.F_BITEQ, pgoid.F_BITNE, pgoid.F_BITLT, pgoid.F_BITLE, pgoid.F_BITGT, pgoid.F_BITGE}, bitOrder)
	registerOrder([6]int32{pgoid.F_VARBITEQ, pgoid.F_VARBITNE, pgoid.F_VARBITLT, pgoid.F_VARBITLE, pgoid.F_VARBITGT, pgoid.F_VARBITGE}, bitOrder)
	for _, oid := range []int32{pgoid.F_BITCMP, pgoid.F_VARBITCMP} {
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			a, b, err := bitArgs2(args)
			return int64(bitCmp(a, b)), err
		})
	}
	// bit(bit, int4, bool), varbit(varbit, int4, bool): the length coercion of a column (varbit.c:391, :742).
	Register(pgoid.F_BIT_BIT_INT4_BOOL, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, n, explicit, err := bitTypmodArgs(args)
		if err != nil || n <= 0 || n > pgtypes.BitMaxLen || n == len(s) {
			return s, err
		}
		if !explicit {
			return nil, pgerr.New(pgerr.StringDataLengthMismatch, "bit string length %d does not match type bit(%d)", len(s), n)
		}
		if n < len(s) {
			return s[:n], nil
		}
		return s + strings.Repeat("0", n-len(s)), nil
	})
	Register(pgoid.F_VARBIT, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, n, explicit, err := bitTypmodArgs(args)
		if err != nil || n <= 0 || n >= len(s) {
			return s, err
		}
		if !explicit {
			return nil, pgerr.New(pgerr.StringDataRightTruncation, "bit string too long for type bit varying(%d)", n)
		}
		return s[:n], nil
	})
	// bitfromint4, bitfromint8 (varbit.c:1511, :1608): the low bits of the two's complement, as many as the typmod says.
	Register(pgoid.F_BIT_INT4_INT4, bitFromInt(32))
	Register(pgoid.F_BIT_INT8_INT4, bitFromInt(64))
	// bittoint4, bittoint8 (varbit.c:1561, :1655): the bits as an unsigned number, which must fit.
	Register(pgoid.F_INT4_BIT, bitToInt(32))
	Register(pgoid.F_INT8_BIT, bitToInt(64))
	// bitand, bitor, bitxor (varbit.c:1244-1345): strings of one length.
	for _, op := range []struct {
		oid  int32
		name string
		f    func(a, b byte) byte
	}{
		{pgoid.F_BITAND, "AND", func(a, b byte) byte { return a & b }},
		{pgoid.F_BITOR, "OR", func(a, b byte) byte { return a | b }},
		{pgoid.F_BITXOR, "XOR", func(a, b byte) byte { return '0' + (a^b)&1 }},
	} {
		Register(op.oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			a, b, err := bitArgs2(args)
			if err != nil {
				return nil, err
			}
			if len(a) != len(b) {
				return nil, pgerr.New(pgerr.StringDataLengthMismatch, "cannot %s bit strings of different sizes", op.name)
			}
			out := make([]byte, len(a))
			for i := range out {
				out[i] = op.f(a[i], b[i])
			}
			return string(out), nil
		})
	}
	// bitnot (varbit.c:1364)
	Register(pgoid.F_BITNOT, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		out := []byte(a)
		for i, c := range out {
			out[i] = '0' + '1' - c
		}
		return string(out), nil
	})
	// bitshiftleft, bitshiftright (varbit.c:1390, :1451): the length stays, the digits that come in are 0.
	Register(pgoid.F_BITSHIFTLEFT, bitShift(true))
	Register(pgoid.F_BITSHIFTRIGHT, bitShift(false))
	// bitcat (varbit.c:1050)
	Register(pgoid.F_BITCAT, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := bitArgs2(args)
		if err != nil {
			return nil, err
		}
		if len(a)+len(b) > pgtypes.BitMaxLen {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "bit string length exceeds the maximum allowed (%d)", pgtypes.BitMaxLen)
		}
		return a + b, nil
	})
	// bitlength, bitoctetlength (varbit.c:1005, :1011): length(bit) and bit_length(bit), octet_length(bit).
	for _, oid := range []int32{pgoid.F_LENGTH_BIT, pgoid.F_BIT_LENGTH_BIT} {
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			s, err := argStr(args, 0)
			return int64(len(s)), err
		})
	}
	Register(pgoid.F_OCTET_LENGTH_BIT, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		return int64((len(s) + 7) / 8), err
	})
	// bit_bit_count (varbit.c:1895)
	Register(pgoid.F_BIT_COUNT_BIT, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		return int64(strings.Count(s, "1")), err
	})
	// bitgetbit (varbit.c:1802): the digit n, counted from 0 on the left.
	Register(pgoid.F_GET_BIT_BIT_INT4, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		n, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		if n < 0 || n >= int64(len(s)) {
			return nil, errBitIndex(n, len(s))
		}
		return int64(s[n] - '0'), nil
	})
	// bitsetbit (varbit.c:1858)
	Register(pgoid.F_SET_BIT_BIT_INT4_INT4, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		n, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		v, err := argInt(args, 2)
		if err != nil {
			return nil, err
		}
		if n < 0 || n >= int64(len(s)) {
			return nil, errBitIndex(n, len(s))
		}
		if v != 0 && v != 1 {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "new bit must be 0 or 1")
		}
		return s[:n] + string(rune('0'+v)) + s[n+1:], nil
	})
}

func errBitIndex(n int64, length int) error {
	return pgerr.New(pgerr.ArraySubscriptError, "bit index %d out of valid range (0..%d)", n, length-1)
}

// bitOrder is the three-way comparison of two bit strings.
func bitOrder(args []pgtypes.Datum) (int, error) {
	a, b, err := bitArgs2(args)
	return strings.Compare(a, b), err
}

// bitCmp is bit_cmp (varbit.c:818): the difference of the first bytes that differ, as memcmp gives it on the server that
// recorded the results (glibc, x86-64), the bytes being the digits with the padding zero; with equal bytes, -1 or 1 by length.
func bitCmp(a, b string) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i += 8 {
		x, y := bitByte(a, i), bitByte(b, i)
		if x != y {
			return x - y
		}
	}
	return strings.Compare(a, b)
}

// bitByte is the byte that starts at digit i of s: the digits that follow, 8 of them or the rest, padded with zeros.
func bitByte(s string, i int) int {
	v := 0
	for j := i; j < i+8; j++ {
		v <<= 1
		if j < len(s) && s[j] == '1' {
			v |= 1
		}
	}
	return v
}

func bitArgs2(args []pgtypes.Datum) (a, b string, err error) {
	if a, err = argStr(args, 0); err != nil {
		return
	}
	b, err = argStr(args, 1)
	return
}

// bitTypmodArgs returns the arguments of bit(bit, int4, bool) and varbit(varbit, int4, bool).
func bitTypmodArgs(args []pgtypes.Datum) (s string, n int, explicit bool, err error) {
	if s, err = argStr(args, 0); err != nil {
		return
	}
	typmod, err := argInt(args, 1)
	if err != nil {
		return
	}
	isExplicit, err := argInt(args, 2)
	return s, int(typmod), isExplicit != 0, err
}

// bitFromInt is bitfromint4 and bitfromint8 for an argument of width bits: the number sign-extended or cut to the
// length of the typmod, 1 if there is none.
func bitFromInt(width int) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		n, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		if n <= 0 || n > pgtypes.BitMaxLen {
			n = 1
		}
		if width == 32 {
			a = int64(int32(a))
		}
		out := make([]byte, n)
		for i := range out {
			shift := int(n) - 1 - i // the digit's weight
			bit := a >> 63 & 1
			if shift < width {
				bit = a >> shift & 1
			}
			out[i] = '0' + byte(bit)
		}
		return string(out), nil
	}
}

// bitToInt is bittoint4 and bittoint8: the digits as an unsigned number of width bits, whose top bit is the sign.
func bitToInt(width int) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		if len(s) > width {
			if width == 32 {
				return nil, errInt4Range()
			}
			return nil, errInt8Range()
		}
		var v uint64
		for i := 0; i < len(s); i++ {
			v = v<<1 | uint64(s[i]-'0')
		}
		if width == 32 {
			return int64(int32(uint32(v))), nil
		}
		return int64(v), nil
	}
}

// bitShift is bitshiftleft or bitshiftright: a negative count shifts the other way.
func bitShift(left bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		n, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		toLeft := left
		if n < 0 {
			toLeft, n = !left, max(-n, -pgtypes.BitMaxLen)
		}
		if n >= int64(len(s)) {
			return strings.Repeat("0", len(s)), nil
		}
		if toLeft {
			return s[n:] + strings.Repeat("0", int(n)), nil
		}
		return strings.Repeat("0", int(n)) + s[:int64(len(s))-n], nil
	}
}
