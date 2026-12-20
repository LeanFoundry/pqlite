package pgtypes

import (
	"encoding/binary"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// BitMaxLen is VARBITMAXLEN (varbit.h): INT_MAX - BITS_PER_BYTE + 1.
const BitMaxLen = 1<<31 - 1 - 8 + 1

// A bit or bit varying value is stored as the text of its digits, "1010": SQLite's BINARY order of these strings is
// bit_cmp's (the bytes with the padding zero, then the length), because a string that is a prefix of another is
// the shorter bit string and the first digit that differs decides.

func init() {
	register(bitType(pgoid.BITOID, "bit", false))
	register(bitType(pgoid.VARBITOID, "bit varying", true))
	register(arrayType(pgoid.BITARRAYOID, pgoid.BITOID, "bit[]"))
	register(arrayType(pgoid.VARBITARRAYOID, pgoid.VARBITOID, "bit varying[]"))
}

func bitType(oid uint32, name string, varying bool) *typ {
	return &typ{
		oid: oid, name: name, storage: "TEXT", cmp: Native,
		in: func(s string, typmod int32, _ *Env) (Datum, error) { return BitIn(s, typmod, varying) },
		out: func(d Datum, _ *Env) (string, error) {
			s, ok := d.(string)
			if !ok {
				return "", badDatum(name, d)
			}
			return s, nil
		},
		// bit_recv and varbit_recv (varbit.c:326, :629): the number of bits, then the bytes, with the padding ignored.
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			n, err := m.u32()
			if err != nil {
				return nil, err
			}
			bitlen := int32(n)
			if bitlen < 0 || bitlen > BitMaxLen {
				return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid length in external bit string")
			}
			if err := bitTypmodCheck(int(bitlen), typmod, varying); err != nil {
				return nil, err
			}
			b, err := m.bytes((int(bitlen) + 7) / 8)
			if err != nil {
				return nil, err
			}
			var sb strings.Builder
			for i := 0; i < int(bitlen); i++ {
				sb.WriteByte('0' + b[i/8]>>(7-i%8)&1)
			}
			return sb.String(), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			s, ok := d.(string)
			if !ok {
				return nil, badDatum(name, d)
			}
			out := binary.BigEndian.AppendUint32(nil, uint32(len(s)))
			return append(out, BitBytes(s)...), nil
		},
	}
}

// bitTypmodCheck is what bit_in (varbit.c:211) and varbit_in (:512) say of a string of bitlen bits: a bit(n) takes
// exactly n, a bit varying(n) at most n; no typmod takes any length.
func bitTypmodCheck(bitlen int, typmod int32, varying bool) error {
	switch {
	case varying && typmod >= 0 && bitlen > int(typmod):
		return pgerr.New(pgerr.StringDataRightTruncation, "bit string too long for type bit varying(%d)", typmod)
	case !varying && typmod > 0 && bitlen != int(typmod):
		return pgerr.New(pgerr.StringDataLengthMismatch, "bit string length %d does not match type bit(%d)", bitlen, typmod)
	}
	return nil
}

// BitIn is bit_in and varbit_in: a string of 0 and 1, which a b may precede, or an x and hexadecimal digits.
func BitIn(s string, typmod int32, varying bool) (Datum, error) {
	hex := false
	body := s
	switch {
	case s != "" && (s[0] == 'b' || s[0] == 'B'):
		body = s[1:]
	case s != "" && (s[0] == 'x' || s[0] == 'X'):
		hex, body = true, s[1:]
	}
	var out string
	if hex {
		if len(body) > BitMaxLen/4 {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "bit string length exceeds the maximum allowed (%d)", BitMaxLen)
		}
		if err := bitTypmodCheck(len(body)*4, typmod, varying); err != nil {
			return nil, err
		}
		var sb strings.Builder
		for i := 0; i < len(body); i++ {
			v, ok := digitVal(body[i], 16)
			if !ok {
				return nil, pgerr.New(pgerr.InvalidTextRepresentation, "\"%s\" is not a valid hexadecimal digit", body[i:i+min(mbLen(body[i]), len(body)-i)])
			}
			for b := 3; b >= 0; b-- {
				sb.WriteByte('0' + byte(v>>b&1))
			}
		}
		out = sb.String()
	} else {
		if err := bitTypmodCheck(len(body), typmod, varying); err != nil {
			return nil, err
		}
		for i := 0; i < len(body); i++ {
			if body[i] != '0' && body[i] != '1' {
				return nil, pgerr.New(pgerr.InvalidTextRepresentation, "\"%s\" is not a valid binary digit", body[i:i+min(mbLen(body[i]), len(body)-i)])
			}
		}
		out = body
	}
	return out, nil
}

// BitBytes packs the digits of a bit string into bytes, the last one padded with zero bits: VARBITS.
func BitBytes(s string) []byte {
	b := make([]byte, (len(s)+7)/8)
	for i := 0; i < len(s); i++ {
		if s[i] == '1' {
			b[i/8] |= 0x80 >> (i % 8)
		}
	}
	return b
}
