package pgfunc

import (
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// encode(bytea, text) and decode(text, text): binary_encode and binary_decode of encode.c. PostgreSQL 18.7 has
// the formats hex, base64 and escape, and no base64url.

func init() {
	Register(pgoid.F_ENCODE, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		data, err := argBytes(args, 0)
		if err != nil {
			return nil, err
		}
		name, err := encodingName(args)
		if err != nil {
			return nil, err
		}
		switch name {
		case "hex":
			return hexEncode(data), nil
		case "base64":
			return base64Encode(data), nil
		case "escape":
			return escEncode(data), nil
		}
		return nil, errEncoding(args[1].(string))
	})
	Register(pgoid.F_DECODE, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		data, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		name, err := encodingName(args)
		if err != nil {
			return nil, err
		}
		switch name {
		case "hex":
			return hexDecode(data)
		case "base64":
			return base64Decode(data)
		case "escape":
			return escDecode(data)
		}
		return nil, errEncoding(args[1].(string))
	})
}

// encodingName is the format name of args[1], with its ASCII letters folded to lower case as pg_strcasecmp does.
func encodingName(args []pgtypes.Datum) (string, error) {
	name, err := argStr(args, 1)
	if err != nil {
		return "", err
	}
	folded, err := asciiCase(false)(name)
	return folded.(string), err
}

func errEncoding(name string) error {
	return pgerr.New(pgerr.InvalidParameterValue, "unrecognized encoding: \"%s\"", name)
}

// firstChar is the character at the start of s, as pg_mblen_range finds it in UTF8.
func firstChar(s string) string {
	_, n := utf8.DecodeRuneInString(s)
	return s[:n]
}

func hexEncode(src []byte) string {
	const digits = "0123456789abcdef"
	dst := make([]byte, 0, 2*len(src))
	for _, c := range src {
		dst = append(dst, digits[c>>4], digits[c&15])
	}
	return string(dst)
}

// hexVal is get_hex: the value of an ASCII hexadecimal digit, or -1.
func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func errHexDigit(s string) error {
	return pgerr.New(pgerr.InvalidParameterValue, "invalid hexadecimal digit: \"%s\"", firstChar(s))
}

// hexDecode is hex_decode_safe: white space is skipped between the two-digit pairs only.
func hexDecode(src string) ([]byte, error) {
	dst := make([]byte, 0, len(src)/2)
	for i := 0; i < len(src); {
		if c := src[i]; c == ' ' || c == '\n' || c == '\t' || c == '\r' {
			i++
			continue
		}
		v1 := hexVal(src[i])
		if v1 < 0 {
			return nil, errHexDigit(src[i:])
		}
		i++
		if i >= len(src) {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "invalid hexadecimal data: odd number of digits")
		}
		v2 := hexVal(src[i])
		if v2 < 0 {
			return nil, errHexDigit(src[i:])
		}
		i++
		dst = append(dst, byte(v1<<4|v2))
	}
	return dst, nil
}

const base64Chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

// base64Encode is pg_base64_encode: a line feed follows each 76 output characters, also at the very end.
func base64Encode(src []byte) string {
	dst := make([]byte, 0, (len(src)+2)/3*4+len(src)/57)
	lineEnd := 76
	pos := 2
	var buf uint32
	for _, c := range src {
		buf |= uint32(c) << (uint(pos) << 3)
		pos--
		if pos < 0 {
			dst = append(dst, base64Chars[(buf>>18)&0x3f], base64Chars[(buf>>12)&0x3f], base64Chars[(buf>>6)&0x3f], base64Chars[buf&0x3f])
			pos = 2
			buf = 0
		}
		if len(dst) >= lineEnd {
			dst = append(dst, '\n')
			lineEnd = len(dst) + 76
		}
	}
	if pos != 2 {
		dst = append(dst, base64Chars[(buf>>18)&0x3f], base64Chars[(buf>>12)&0x3f])
		if pos == 0 {
			dst = append(dst, base64Chars[(buf>>6)&0x3f])
		} else {
			dst = append(dst, '=')
		}
		dst = append(dst, '=')
	}
	return string(dst)
}

// b64Val is b64lookup: the value of a base64 character, or -1.
func b64Val(c byte) int {
	switch {
	case c >= 'A' && c <= 'Z':
		return int(c - 'A')
	case c >= 'a' && c <= 'z':
		return int(c-'a') + 26
	case c >= '0' && c <= '9':
		return int(c-'0') + 52
	case c == '+':
		return 62
	case c == '/':
		return 63
	}
	return -1
}

// base64Decode is pg_base64_decode. After the first "=" every further character that is not white space counts
// as the value 0 of its group when it is valid, and a second "=" is no error, as in PostgreSQL.
func base64Decode(src string) ([]byte, error) {
	dst := make([]byte, 0, len(src)*3/4)
	var buf uint32
	pos, end := 0, 0
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		b := 0
		if c == '=' {
			if end == 0 {
				switch pos {
				case 2:
					end = 1
				case 3:
					end = 2
				default:
					return nil, pgerr.New(pgerr.InvalidParameterValue, "unexpected \"=\" while decoding base64 sequence")
				}
			}
		} else if b = b64Val(c); b < 0 {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "invalid symbol \"%s\" found while decoding base64 sequence", firstChar(src[i:]))
		}
		buf = buf<<6 + uint32(b)
		pos++
		if pos == 4 {
			dst = append(dst, byte(buf>>16))
			if end == 0 || end > 1 {
				dst = append(dst, byte(buf>>8))
			}
			if end == 0 || end > 2 {
				dst = append(dst, byte(buf))
			}
			buf = 0
			pos = 0
		}
	}
	if pos != 0 {
		e := pgerr.New(pgerr.InvalidParameterValue, "invalid base64 end sequence")
		e.Hint = "Input data is missing padding, is truncated, or is otherwise corrupted."
		return nil, e
	}
	return dst, nil
}

// escEncode is esc_encode: a zero byte and a byte with the high bit become \ooo, a backslash is doubled.
func escEncode(src []byte) string {
	var b strings.Builder
	for _, c := range src {
		switch {
		case c == 0 || c >= 0x80:
			b.WriteByte('\\')
			b.WriteByte('0' + c>>6)
			b.WriteByte('0' + (c>>3)&7)
			b.WriteByte('0' + c&7)
		case c == '\\':
			b.WriteString(`\\`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// escDecode is esc_decode: \\ and \ooo (first digit 0 to 3) are de-escaped; any other backslash is an error.
func escDecode(src string) ([]byte, error) {
	dst := make([]byte, 0, len(src))
	for i := 0; i < len(src); {
		switch {
		case src[i] != '\\':
			dst = append(dst, src[i])
			i++
		case i+3 < len(src) && src[i+1] >= '0' && src[i+1] <= '3' && src[i+2] >= '0' && src[i+2] <= '7' && src[i+3] >= '0' && src[i+3] <= '7':
			dst = append(dst, (src[i+1]-'0')<<6|(src[i+2]-'0')<<3|(src[i+3]-'0'))
			i += 4
		case i+1 < len(src) && src[i+1] == '\\':
			dst = append(dst, '\\')
			i += 2
		default:
			return nil, pgerr.New(pgerr.InvalidTextRepresentation, "invalid input syntax for type %s", "bytea")
		}
	}
	return dst, nil
}
