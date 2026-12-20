package pgtypes

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// A jsonpath value is stored as its canonical output text (jsonpath_out), not as the binary form of jsonpath.c, and
// has no ordering or equality operator.

// jsonpathVersion is the version number that precedes the text in the binary form (JSONPATH_VERSION, jsonpath.h).
const jsonpathVersion = 1

// canonicalJSONPath is jsonpath_in followed by jsonpath_out.
func canonicalJSONPath(s string) (Datum, error) {
	p, err := pgjsonpath.Parse(s)
	if err != nil {
		return nil, err
	}
	return p.String(), nil
}

func init() {
	text := func(d Datum) (string, error) {
		s, ok := d.(string)
		if !ok {
			return "", badDatum("jsonpath", d)
		}
		return s, nil
	}
	register(&typ{
		oid: pgoid.JSONPATHOID, name: "jsonpath", storage: "TEXT", cmp: None,
		// jsonpath_in (jsonpath.c:98)
		in: func(s string, _ int32, _ *Env) (Datum, error) { return canonicalJSONPath(s) },
		// jsonpath_out (jsonpath.c:134)
		out: func(d Datum, _ *Env) (string, error) { return text(d) },
		// jsonpath_recv (jsonpath.c:115): version 1, then the text of the path
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			v, err := m.bytes(1)
			if err != nil {
				return nil, err
			}
			if v[0] != jsonpathVersion {
				return nil, pgerr.New(pgerr.InternalError, "unsupported jsonpath version number: %d", v[0])
			}
			b := m.rest()
			if err := verifyUTF8(b); err != nil {
				return nil, err
			}
			return canonicalJSONPath(string(b))
		},
		// jsonpath_send (jsonpath.c:147)
		send: func(d Datum, _ *Env) ([]byte, error) {
			s, err := text(d)
			if err != nil {
				return nil, err
			}
			return append([]byte{jsonpathVersion}, s...), nil
		},
	})
	register(arrayType(pgoid.JSONPATHARRAYOID, pgoid.JSONPATHOID, "jsonpath[]"))
}
