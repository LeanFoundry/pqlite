package pgtypes

import (
	"encoding/hex"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	register(&typ{
		oid: pgoid.BYTEAOID, name: "bytea", storage: "BLOB", cmp: Native,
		in: func(s string, _ int32, _ *Env) (Datum, error) { return byteaIn(s) },
		out: func(d Datum, e *Env) (string, error) {
			b, ok := d.([]byte)
			if !ok {
				return "", badDatum("bytea", d)
			}
			if !e.byteaEscape() {
				return "\\x" + hex.EncodeToString(b), nil
			}
			var sb strings.Builder
			for _, c := range b {
				switch {
				case c == '\\':
					sb.WriteString("\\\\")
				case c < 0x20 || c > 0x7e:
					sb.WriteByte('\\')
					sb.WriteByte('0' + c>>6)
					sb.WriteByte('0' + c>>3&7)
					sb.WriteByte('0' + c&7)
				default:
					sb.WriteByte(c)
				}
			}
			return sb.String(), nil
		},
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) { return append([]byte{}, m.rest()...), nil },
		send: func(d Datum, _ *Env) ([]byte, error) {
			b, ok := d.([]byte)
			if !ok {
				return nil, badDatum("bytea", d)
			}
			return append([]byte{}, b...), nil
		},
	})
}

// byteaIn is byteain: "\x" and hexadecimal digits, or the escape form where a backslash is "\\" or
// a backslash and three octal digits. The result is never nil.
func byteaIn(s string) (Datum, error) {
	out := []byte{}
	if strings.HasPrefix(s, "\\x") {
		// hex_decode_safe: white space is allowed before a pair of digits, not inside one.
		for i := 2; i < len(s); {
			if c := s[i]; c == ' ' || c == '\n' || c == '\t' || c == '\r' {
				i++
				continue
			}
			var v [2]byte
			for j := range v {
				if i >= len(s) {
					return nil, pgerr.New(pgerr.InvalidParameterValue, "invalid hexadecimal data: odd number of digits")
				}
				d, ok := digitVal(s[i], 16)
				if !ok {
					n := min(mbLen(s[i]), len(s)-i)
					return nil, pgerr.New(pgerr.InvalidParameterValue, "invalid hexadecimal digit: \"%s\"", s[i:i+n])
				}
				v[j] = byte(d)
				i++
			}
			out = append(out, v[0]<<4|v[1])
		}
		return out, nil
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] != '\\':
			out = append(out, s[i])
			i++
		case i+3 < len(s) && s[i+1] >= '0' && s[i+1] <= '3' && isOctal(s[i+2]) && isOctal(s[i+3]):
			out = append(out, (s[i+1]-'0')<<6|(s[i+2]-'0')<<3|(s[i+3]-'0'))
			i += 4
		case i+1 < len(s) && s[i+1] == '\\':
			out = append(out, '\\')
			i += 2
		default:
			return nil, pgerr.New(pgerr.InvalidTextRepresentation, "invalid input syntax for type bytea")
		}
	}
	return out, nil
}
