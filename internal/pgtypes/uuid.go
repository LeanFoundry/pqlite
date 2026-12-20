package pgtypes

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// UUIDLen is UUID_LEN.
const UUIDLen = 16

// A uuid is stored as the 16 bytes of pg_uuid_t, which SQLite orders as uuid_internal_cmp (memcmp) does.

func init() {
	register(&typ{
		oid: pgoid.UUIDOID, name: "uuid", storage: "BLOB", cmp: Native,
		in: func(s string, _ int32, _ *Env) (Datum, error) { return uuidIn(s) },
		out: func(d Datum, _ *Env) (string, error) {
			b, ok := d.([]byte)
			if !ok || len(b) != UUIDLen {
				return "", badDatum("uuid", d)
			}
			return UUIDOut(b), nil
		},
		// uuid_recv (uuid.c:198)
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			b, err := m.bytes(UUIDLen)
			if err != nil {
				return nil, err
			}
			return append([]byte{}, b...), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			b, ok := d.([]byte)
			if !ok || len(b) != UUIDLen {
				return nil, badDatum("uuid", d)
			}
			return append([]byte{}, b...), nil
		},
	})
	register(arrayType(pgoid.UUIDARRAYOID, pgoid.UUIDOID, "uuid[]"))
}

// uuidIn is string_to_uuid (uuid.c:148): 32 hexadecimal digits with an optional hyphen after each group of 4, and
// optionally surrounded by braces.
func uuidIn(s string) (Datum, error) {
	src := s
	braces := false
	if len(src) > 0 && src[0] == '{' {
		src = src[1:]
		braces = true
	}
	u := make([]byte, UUIDLen)
	for i := range u {
		if len(src) < 2 {
			return nil, errUUIDSyntax(s)
		}
		hi, ok1 := digitVal(src[0], 16)
		lo, ok2 := digitVal(src[1], 16)
		if !ok1 || !ok2 {
			return nil, errUUIDSyntax(s)
		}
		u[i] = byte(hi<<4 | lo)
		src = src[2:]
		if len(src) > 0 && src[0] == '-' && i%2 == 1 && i < UUIDLen-1 {
			src = src[1:]
		}
	}
	if braces {
		if len(src) == 0 || src[0] != '}' {
			return nil, errUUIDSyntax(s)
		}
		src = src[1:]
	}
	if len(src) != 0 {
		return nil, errUUIDSyntax(s)
	}
	return u, nil
}

func errUUIDSyntax(s string) error {
	return pgerr.New(pgerr.InvalidTextRepresentation, "invalid input syntax for type uuid: \"%s\"", s)
}

// UUIDOut is uuid_out (uuid.c:106): lower case, groups of 8, 4, 4, 4 and 12 digits.
func UUIDOut(b []byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, 2*UUIDLen+4)
	for i, c := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hex[c>>4], hex[c&15])
	}
	return string(out)
}
