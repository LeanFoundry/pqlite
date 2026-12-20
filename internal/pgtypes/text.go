package pgtypes

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// nameDataLen is NAMEDATALEN.
const nameDataLen = 64

func cannotAcceptNodeTree() error {
	return pgerr.New(pgerr.FeatureNotSupported, "cannot accept a value of type pg_node_tree")
}

func init() {
	register(textType(pgoid.TEXTOID, "text", nil))
	register(textType(pgoid.UNKNOWNOID, "unknown", nil))
	register(textType(pgoid.VARCHAROID, "character varying", varcharInput))
	register(textType(pgoid.BPCHAROID, "character", bpcharInput))
	register(textType(pgoid.REFCURSOROID, "refcursor", nil)) // textin and textout: the value is the name of a cursor

	// pg_node_tree: input is refused in both forms; the catalog stores the text itself.
	node := textType(pgoid.PG_NODE_TREEOID, "pg_node_tree", nil)
	node.in = func(string, int32, *Env) (Datum, error) { return nil, cannotAcceptNodeTree() }
	node.recv = func(*msgBuf, int32, *Env) (Datum, error) { return nil, cannotAcceptNodeTree() }
	register(node)

	// aclitem has no binary form.
	acl := textType(pgoid.ACLITEMOID, "aclitem", nil)
	acl.recv, acl.send = nil, nil
	register(acl)

	// name: the input is cut to 63 bytes; binary input that is longer is an error.
	name := textType(pgoid.NAMEOID, "name", nil)
	name.in = func(s string, _ int32, _ *Env) (Datum, error) {
		if len(s) >= nameDataLen {
			s = s[:mbCliplen(s, nameDataLen-1)]
		}
		return s, nil
	}
	name.recv = func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
		b := m.rest()
		if err := verifyUTF8(b); err != nil {
			return nil, err
		}
		if len(b) >= nameDataLen {
			err := pgerr.New(pgerr.NameTooLong, "identifier too long")
			err.Detail = fmt.Sprintf("Identifier must be less than %d characters.", nameDataLen)
			return nil, err
		}
		return string(b), nil
	}
	register(name)

	register(&typ{
		oid: pgoid.CHAROID, name: `"char"`, storage: "TEXT", cmp: Native,
		in: func(s string, _ int32, _ *Env) (Datum, error) {
			var c byte
			switch {
			case len(s) == 4 && s[0] == '\\' && isOctal(s[1]) && isOctal(s[2]) && isOctal(s[3]):
				c = (s[1]-'0')*64 + (s[2]-'0')*8 + (s[3] - '0')
			case len(s) > 0:
				c = s[0]
			}
			return charDatum(c), nil
		},
		out: func(d Datum, _ *Env) (string, error) {
			s, ok := d.(string)
			if !ok || len(s) > 1 {
				return "", badDatum(`"char"`, d)
			}
			if s != "" && s[0] >= 0x80 {
				return fmt.Sprintf("\\%03o", s[0]), nil
			}
			return s, nil
		},
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			c, err := m.byte()
			return charDatum(c), err
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			s, ok := d.(string)
			if !ok || len(s) > 1 {
				return nil, badDatum(`"char"`, d)
			}
			if s == "" {
				return []byte{0}, nil
			}
			return []byte{s[0]}, nil
		},
	})

	// void is never NULL: its value is the empty string.
	register(&typ{
		oid: pgoid.VOIDOID, name: "void", storage: "TEXT", cmp: None,
		in:   func(string, int32, *Env) (Datum, error) { return "", nil },
		out:  func(Datum, *Env) (string, error) { return "", nil },
		recv: func(*msgBuf, int32, *Env) (Datum, error) { return "", nil },
		send: func(Datum, *Env) ([]byte, error) { return []byte{}, nil },
	})
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// charDatum is the stored "char": the byte as a string of 1 byte, or "" for the byte 0.
func charDatum(c byte) Datum {
	if c == 0 {
		return ""
	}
	return string([]byte{c})
}

// textType is a type stored as a string, with PostgreSQL's text I/O. input, when not nil, is
// varchar_input or bpchar_input: it applies the typmod to a value in text or binary form. The
// output ends at the first byte 0: an output function returns a C string.
func textType(oid uint32, name string, input func(s string, typmod int32) (string, error)) *typ {
	storage, cmp := "TEXT", Native
	switch oid {
	case pgoid.UNKNOWNOID, pgoid.ACLITEMOID, pgoid.PG_NODE_TREEOID:
		cmp = None
	case pgoid.BPCHAROID:
		cmp = NativeRTrim
	}
	return &typ{
		oid: oid, name: name, storage: storage, cmp: cmp,
		in: func(s string, typmod int32, _ *Env) (Datum, error) {
			if input == nil {
				return s, nil
			}
			return input(s, typmod)
		},
		out: func(d Datum, _ *Env) (string, error) {
			s, ok := d.(string)
			if !ok {
				return "", badDatum(name, d)
			}
			s, _, _ = strings.Cut(s, "\x00")
			return s, nil
		},
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			b := m.rest()
			if err := verifyUTF8(b); err != nil {
				return nil, err
			}
			if input == nil {
				return string(b), nil
			}
			return input(string(b), typmod)
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			s, ok := d.(string)
			if !ok {
				return nil, badDatum(name, d)
			}
			return []byte(s), nil
		},
	}
}

// mbLen is pg_utf_mblen: the length of a character from its first byte.
func mbLen(c byte) int {
	switch {
	case c&0x80 == 0:
		return 1
	case c&0xe0 == 0xc0:
		return 2
	case c&0xf0 == 0xe0:
		return 3
	case c&0xf8 == 0xf0:
		return 4
	}
	return 1
}

// mbCliplen is pg_mbcliplen: the longest prefix of s of whole characters in at most limit bytes.
func mbCliplen(s string, limit int) int {
	clen := 0
	for clen < len(s) && s[clen] != 0 {
		l := mbLen(s[clen])
		if clen+l > limit {
			break
		}
		clen += l
		if clen == limit {
			break
		}
	}
	return clen
}

// mbLenWithLen is pg_mblen_with_len (mbutils.c:1106): the length of the character that starts s,
// 22021 when s ends inside it.
func mbLenWithLen(s string) (int, error) {
	l := mbLen(s[0])
	if l > len(s) {
		return 0, invalidUTF8([]byte(s[:min(len(s), 8)]))
	}
	return l, nil
}

// MbCharCliplen is pg_mbcharcliplen (mbutils.c:1251): the length in bytes of the first limit
// characters of s, stopping at a byte 0. It reads one character more than it returns, so a
// character that s cuts off is 22021 (invalid byte sequence).
func MbCharCliplen(s string, limit int) (int, error) {
	clen, nch := 0, 0
	for clen < len(s) && s[clen] != 0 {
		l, err := mbLenWithLen(s[clen:])
		if err != nil {
			return 0, err
		}
		nch++
		if nch > limit {
			break
		}
		clen += l
	}
	return clen, nil
}

// MbCharCliplenChars is pg_mbcharcliplen_chars (varlena.c:1119): the number of characters of s, up
// to limit (above 0), stopping at a byte 0. Each one is checked as pg_mblen_with_len does, so a
// character that s cuts off is 22021 (invalid byte sequence); the one after the limit is not read.
func MbCharCliplenChars(s string, limit int) (int, error) {
	nch := 0
	for len(s) > 0 && s[0] != 0 {
		l, err := mbLenWithLen(s)
		if err != nil {
			return 0, err
		}
		if nch++; nch == limit {
			break
		}
		s = s[l:]
	}
	return nch, nil
}

// MbOffset is the length in bytes of the first n characters of s, each taking pg_mblen_unbounded
// bytes (mbutils.c:1135): s must have been checked, as MbStrlen does.
func MbOffset(s string, n int) int {
	off := 0
	for ; n > 0 && off < len(s); n-- {
		off += mbLen(s[off])
	}
	return off
}

// MbStrlen is pg_mbstrlen_with_len (mbutils.c:1183): the number of characters of s, stopping at a
// byte 0; a character that s cuts off is 22021 (invalid byte sequence).
func MbStrlen(s string) (int, error) {
	n := 0
	for i := 0; i < len(s) && s[i] != 0; n++ {
		l, err := mbLenWithLen(s[i:])
		if err != nil {
			return 0, err
		}
		i += l
	}
	return n, nil
}

// varcharInput is varchar_input: a value longer than the limit is an error unless the characters
// over the limit are spaces, which are cut off. typmod is n+4 for varchar(n).
func varcharInput(s string, typmod int32) (string, error) {
	maxlen := int(typmod) - 4
	if typmod >= 4 && len(s) > maxlen {
		clip, err := MbCharCliplen(s, maxlen)
		if err != nil {
			return "", err
		}
		if strings.Trim(s[clip:], " ") != "" {
			return "", pgerr.New(pgerr.StringDataRightTruncation, "value too long for type character varying(%d)", maxlen)
		}
		s = s[:clip]
	}
	return s, nil
}

// bpcharInput is bpchar_input: as varcharInput, then padded with spaces to n characters.
func bpcharInput(s string, typmod int32) (string, error) {
	if typmod < 4 {
		return s, nil
	}
	maxlen := int(typmod) - 4
	n, err := MbStrlen(s)
	if err != nil {
		return "", err
	}
	if n > maxlen {
		clip, err := MbCharCliplen(s, maxlen)
		if err != nil {
			return "", err
		}
		if strings.Trim(s[clip:], " ") != "" {
			return "", pgerr.New(pgerr.StringDataRightTruncation, "value too long for type character(%d)", maxlen)
		}
		return s[:clip], nil
	}
	return s + strings.Repeat(" ", maxlen-n), nil
}

// utf8Legal is pg_utf8_islegal for a character of length bytes.
func utf8Legal(s []byte, length int) bool {
	switch length {
	case 4, 3, 2:
		for _, a := range s[2:length] {
			if a < 0x80 || a > 0xbf {
				return false
			}
		}
		a := s[1]
		switch s[0] {
		case 0xe0:
			if a < 0xa0 || a > 0xbf {
				return false
			}
		case 0xed:
			if a < 0x80 || a > 0x9f {
				return false
			}
		case 0xf0:
			if a < 0x90 || a > 0xbf {
				return false
			}
		case 0xf4:
			if a < 0x80 || a > 0x8f {
				return false
			}
		default:
			if a < 0x80 || a > 0xbf {
				return false
			}
		}
	case 1:
	default:
		return false
	}
	a := s[0]
	return !(a >= 0x80 && a < 0xc2) && a <= 0xf4
}

// VerifyUTF8 is verifyUTF8 for a string, as PostgreSQL checks text arriving from a client.
func VerifyUTF8(s string) error {
	if utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 {
		return nil
	}
	return verifyUTF8([]byte(s))
}

// verifyUTF8 is pg_verify_mbstr for UTF8: the error names the bytes of the first bad character.
func verifyUTF8(b []byte) error {
	for i := 0; i < len(b); {
		c := b[i]
		if c&0x80 == 0 {
			if c == 0 {
				return invalidUTF8(b[i:])
			}
			i++
			continue
		}
		l := mbLen(c)
		if l > len(b)-i || !utf8Legal(b[i:], l) {
			return invalidUTF8(b[i:])
		}
		i += l
	}
	return nil
}

func invalidUTF8(b []byte) error {
	n := min(mbLen(b[0]), len(b), 8)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = fmt.Sprintf("0x%02x", b[i])
	}
	return pgerr.New(pgerr.CharacterNotInRepertoire, "invalid byte sequence for encoding \"UTF8\": %s", strings.Join(parts, " "))
}
