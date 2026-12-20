package pgtypes

import (
	"encoding/binary"
	"math"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	for _, c := range []struct {
		oid  uint32
		name string
		bits uint
	}{
		{pgoid.INT8OID, "bigint", 64},
		{pgoid.INT2OID, "smallint", 16},
		{pgoid.INT4OID, "integer", 32},
	} {
		register(intType(c.oid, c.name, c.bits))
	}
}

// isSpace is isspace() of the C locale.
func isSpace(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }

func digitVal(c byte, base uint64) (uint64, bool) {
	var d uint64
	switch {
	case c >= '0' && c <= '9':
		d = uint64(c - '0')
	case c >= 'a' && c <= 'f':
		d = uint64(c-'a') + 10
	case c >= 'A' && c <= 'F':
		d = uint64(c-'A') + 10
	default:
		return 0, false
	}
	return d, d < base
}

func invalidSyntax(typ, s string) error {
	return pgerr.New(pgerr.InvalidTextRepresentation, "invalid input syntax for type %s: \"%s\"", typ, s)
}

func outOfRange(typ, s string) error {
	return pgerr.New(pgerr.NumericValueOutOfRange, "value \"%s\" is out of range for type %s", s, typ)
}

// strtoint is pg_strtoint16_safe, pg_strtoint32_safe and pg_strtoint64_safe (numutils.c): optional
// white space and sign, then decimal digits or a 0x, 0o or 0b number, with single underscores
// between digits. It checks for overflow before it takes a digit, so that "99999x" is out of range.
func strtoint(s string, bits uint, typ string) (int64, error) {
	p := 0
	for p < len(s) && isSpace(s[p]) {
		p++
	}
	neg := false
	if p < len(s) && s[p] == '-' {
		neg = true
		p++
	} else if p < len(s) && s[p] == '+' {
		p++
	}
	base := uint64(10)
	if p+1 < len(s) && s[p] == '0' {
		switch s[p+1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 10 {
			p += 2
		}
	}
	first := p
	limit := (uint64(1) << (bits - 1)) / base
	var tmp uint64
	for p < len(s) {
		if d, ok := digitVal(s[p], base); ok {
			if tmp > limit {
				return 0, outOfRange(typ, s)
			}
			tmp = tmp*base + d
			p++
		} else if s[p] == '_' {
			// An underscore must be followed by a digit; in decimal it may not come first.
			if base == 10 && p == first {
				return 0, invalidSyntax(typ, s)
			}
			p++
			if p >= len(s) {
				return 0, invalidSyntax(typ, s)
			}
			if _, ok := digitVal(s[p], base); !ok {
				return 0, invalidSyntax(typ, s)
			}
		} else {
			break
		}
	}
	if p == first {
		return 0, invalidSyntax(typ, s)
	}
	for p < len(s) && isSpace(s[p]) {
		p++
	}
	if p < len(s) {
		return 0, invalidSyntax(typ, s)
	}
	if neg {
		if tmp > uint64(1)<<(bits-1) {
			return 0, outOfRange(typ, s)
		}
		return int64(-tmp), nil
	}
	if tmp > uint64(1)<<(bits-1)-1 {
		return 0, outOfRange(typ, s)
	}
	return int64(tmp), nil
}

// intDatum checks that d is an int64 in [lo, hi].
func intDatum(typ string, d Datum, lo, hi int64) (int64, error) {
	v, ok := d.(int64)
	if !ok || v < lo || v > hi {
		return 0, badDatum(typ, d)
	}
	return v, nil
}

func intType(oid uint32, name string, bits uint) *typ {
	lo, hi := -int64(1)<<(bits-1), int64(1)<<(bits-1)-1
	if bits == 64 {
		hi = math.MaxInt64
	}
	return &typ{
		oid: oid, name: name, storage: "INTEGER", cmp: Native,
		in: func(s string, _ int32, _ *Env) (Datum, error) { return strtoint(s, bits, name) },
		out: func(d Datum, _ *Env) (string, error) {
			v, err := intDatum(name, d, lo, hi)
			return strconv.FormatInt(v, 10), err
		},
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			switch bits {
			case 16:
				v, err := m.u16()
				return int64(int16(v)), err
			case 32:
				v, err := m.u32()
				return int64(int32(v)), err
			}
			v, err := m.u64()
			return int64(v), err
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			v, err := intDatum(name, d, lo, hi)
			if err != nil {
				return nil, err
			}
			switch bits {
			case 16:
				return binary.BigEndian.AppendUint16(nil, uint16(v)), nil
			case 32:
				return binary.BigEndian.AppendUint32(nil, uint32(v)), nil
			}
			return binary.BigEndian.AppendUint64(nil, uint64(v)), nil
		},
	}
}
