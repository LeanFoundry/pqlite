package pgtypes

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// A jsonb value is stored as its canonical output text (jsonb_out): keys in jsonb order, each key once, and
// numbers as numeric prints them. Its ordering is Key.

// jsonbVersion is the version number that precedes the text in the binary form (JSONB_VERSION, jsonb.c:30).
const jsonbVersion = 1

func init() {
	text := func(d Datum) (string, error) {
		s, ok := d.(string)
		if !ok {
			return "", badDatum("jsonb", d)
		}
		return s, nil
	}
	register(&typ{
		oid: pgoid.JSONBOID, name: "jsonb", storage: "TEXT", cmp: Key,
		// jsonb_in (jsonb.c:64)
		in: func(s string, _ int32, _ *Env) (Datum, error) { return pgjsonb.Canonical(s) },
		// jsonb_out (jsonb.c:99)
		out: func(d Datum, _ *Env) (string, error) { return text(d) },
		// jsonb_recv (jsonb.c:113): version 1, then the text of the document
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			v, err := m.bytes(1)
			if err != nil {
				return nil, err
			}
			if v[0] != jsonbVersion {
				return nil, pgerr.New(pgerr.FeatureNotSupported, "unsupported jsonb version number %d", v[0])
			}
			b := m.rest()
			if err := verifyUTF8(b); err != nil {
				return nil, err
			}
			return pgjsonb.Canonical(string(b))
		},
		// jsonb_send (jsonb.c:134)
		send: func(d Datum, _ *Env) ([]byte, error) {
			s, err := text(d)
			if err != nil {
				return nil, err
			}
			return append([]byte{jsonbVersion}, s...), nil
		},
		key: func(d Datum) ([]byte, error) {
			s, err := text(d)
			if err != nil {
				return nil, err
			}
			return pgjsonb.KeyOf(s)
		},
	})
	register(arrayType(pgoid.JSONBARRAYOID, pgoid.JSONBOID, "jsonb[]"))
}
