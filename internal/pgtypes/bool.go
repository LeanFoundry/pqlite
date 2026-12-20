package pgtypes

import "github.com/LeanFoundry/pqlite/internal/pgoid"

func init() {
	register(&typ{
		oid: pgoid.BOOLOID, name: "boolean", storage: "INTEGER", cmp: Native,
		in: func(s string, _ int32, _ *Env) (Datum, error) {
			v := s
			for len(v) > 0 && isSpace(v[0]) {
				v = v[1:]
			}
			for len(v) > 0 && isSpace(v[len(v)-1]) {
				v = v[:len(v)-1]
			}
			if b, ok := parseBool(v); ok {
				return boolDatum(b), nil
			}
			return nil, invalidSyntax("boolean", s)
		},
		out: func(d Datum, _ *Env) (string, error) {
			v, err := intDatum("boolean", d, 0, 1)
			if v == 1 {
				return "t", err
			}
			return "f", err
		},
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			b, err := m.byte()
			return boolDatum(b != 0), err
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			v, err := intDatum("boolean", d, 0, 1)
			return []byte{byte(v)}, err
		},
	})
}

func boolDatum(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// foldPrefix reports whether v is a non-empty prefix of target, ignoring ASCII case:
// pg_strncasecmp(v, target, len(v)) == 0 for a v that is not empty.
func foldPrefix(v, target string) bool {
	if len(v) == 0 || len(v) > len(target) {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != target[i] {
			return false
		}
	}
	return true
}

// parseBool is parse_bool_with_len (bool.c): v is trimmed.
func parseBool(v string) (value, ok bool) {
	if v == "" {
		return false, false
	}
	switch v[0] {
	case 't', 'T':
		return true, foldPrefix(v, "true")
	case 'f', 'F':
		return false, foldPrefix(v, "false")
	case 'y', 'Y':
		return true, foldPrefix(v, "yes")
	case 'n', 'N':
		return false, foldPrefix(v, "no")
	case 'o', 'O':
		// 'o' alone is not unique enough.
		if len(v) >= 2 {
			if len(v) == 2 && foldPrefix(v, "on") {
				return true, true
			}
			if foldPrefix(v, "off") {
				return false, true
			}
		}
	case '1':
		return true, len(v) == 1
	case '0':
		return false, len(v) == 1
	}
	return false, false
}

// ParseBool is parse_bool (bool.c:30): true, false, yes, no, on, off, 1 and 0, or a unique prefix of one of them, in
// any case. v is not trimmed.
func ParseBool(v string) (value, ok bool) { return parseBool(v) }
