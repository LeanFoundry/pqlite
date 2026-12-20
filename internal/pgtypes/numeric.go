package pgtypes

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	register(numericType())
}

// numericType stores a numeric as TEXT holding numeric_out's text, display scale included, so
// that the stored value is exactly what PostgreSQL prints. SQLite cannot order the text: the
// ordering is Key (pgnum.Var.Key), which gives equal bytes to values that differ only in scale.
func numericType() *typ {
	parse := func(d Datum) (pgnum.Var, error) {
		s, ok := d.(string)
		if !ok {
			return pgnum.Var{}, badDatum("numeric", d)
		}
		v, err := pgnum.Parse(s)
		if err != nil {
			return pgnum.Var{}, badDatum("numeric", d)
		}
		return v, nil
	}
	return &typ{
		oid: pgoid.NUMERICOID, name: "numeric", storage: "TEXT", cmp: Key,
		in: func(s string, typmod int32, _ *Env) (Datum, error) {
			v, err := pgnum.ParseTypmod(s, typmod)
			if err != nil {
				return nil, err
			}
			return v.String(), nil
		},
		out: func(d Datum, _ *Env) (string, error) {
			s, ok := d.(string)
			if !ok {
				return "", badDatum("numeric", d)
			}
			return s, nil
		},
		// numeric_recv: ndigits, weight, sign, dscale, then the digits, all 16 bits.
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			n, err := m.u16()
			if err != nil {
				return nil, err
			}
			w, err := m.u16()
			if err != nil {
				return nil, err
			}
			sg, err := m.u16()
			if err != nil {
				return nil, err
			}
			if !pgnum.ValidSign(sg) {
				return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid sign in external \"numeric\" value")
			}
			dscale, err := m.u16()
			if err != nil {
				return nil, err
			}
			if dscale > 0x3FFF {
				return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid scale in external \"numeric\" value")
			}
			digits := make([]int16, n)
			for i := range digits {
				x, err := m.u16()
				if err != nil {
					return nil, err
				}
				if x >= 10000 {
					return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid digit in external \"numeric\" value")
				}
				digits[i] = int16(x)
			}
			v, err := pgnum.ApplyTypmod(pgnum.FromWire(int(int16(w)), sg, int(dscale), digits), typmod)
			if err != nil {
				return nil, err
			}
			return v.String(), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			v, err := parse(d)
			if err != nil {
				return nil, err
			}
			return v.AppendWire(nil), nil
		},
		key: func(d Datum) ([]byte, error) {
			v, err := parse(d)
			if err != nil {
				return nil, err
			}
			return v.Key(), nil
		},
	}
}
