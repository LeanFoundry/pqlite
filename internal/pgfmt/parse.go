// Package pgfmt is a port of formatting.c of PostgreSQL 18.7: to_char, to_date, to_timestamp and to_number.
// The functions keep the names and the order of the C code, with the C function and line in a comment. It works
// on bytes, as C does; the server encoding is UTF-8. The jsonpath mode (STD_FLAG, parse_datetime) and the
// collation-aware case functions are not ported, see the plan of WP3.3.
package pgfmt

import (
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// NUMDesc is formatting.c:311, the description of a number template.
type NUMDesc struct {
	Pre         int // (count) numbers before decimal
	Post        int // (count) numbers after decimal
	Lsign       int // want locales sign
	Flag        int // number parameters
	PreLsignNum int // tmp value for lsign
	Multi       int // multiplier for 'V'
	ZeroStart   int // position of first zero
	ZeroEnd     int // position of last zero
	NeedLocale  bool
	currency    string // localeconv()->currency_symbol of lc_monetary: "" in C, "$" in en_US
}

// Flags of a NUMDesc (formatting.c:328).
const (
	NUM_F_DECIMAL    = 1 << 1
	NUM_F_LDECIMAL   = 1 << 2
	NUM_F_ZERO       = 1 << 3
	NUM_F_BLANK      = 1 << 4
	NUM_F_FILLMODE   = 1 << 5
	NUM_F_LSIGN      = 1 << 6
	NUM_F_BRACKET    = 1 << 7
	NUM_F_MINUS      = 1 << 8
	NUM_F_PLUS       = 1 << 9
	NUM_F_ROMAN      = 1 << 10
	NUM_F_MULTI      = 1 << 11
	NUM_F_PLUS_POST  = 1 << 12
	NUM_F_MINUS_POST = 1 << 13
	NUM_F_EEEE       = 1 << 14
)

const (
	NUM_LSIGN_PRE  = -1
	NUM_LSIGN_POST = 1
	NUM_LSIGN_NONE = 0
)

// Tests of a NUMDesc (formatting.c:351).
func (n *NUMDesc) IS_DECIMAL() bool  { return n.Flag&NUM_F_DECIMAL != 0 }
func (n *NUMDesc) IS_LDECIMAL() bool { return n.Flag&NUM_F_LDECIMAL != 0 }
func (n *NUMDesc) IS_ZERO() bool     { return n.Flag&NUM_F_ZERO != 0 }
func (n *NUMDesc) IS_BLANK() bool    { return n.Flag&NUM_F_BLANK != 0 }
func (n *NUMDesc) IS_FILLMODE() bool { return n.Flag&NUM_F_FILLMODE != 0 }
func (n *NUMDesc) IS_BRACKET() bool  { return n.Flag&NUM_F_BRACKET != 0 }
func (n *NUMDesc) IS_MINUS() bool    { return n.Flag&NUM_F_MINUS != 0 }
func (n *NUMDesc) IS_LSIGN() bool    { return n.Flag&NUM_F_LSIGN != 0 }
func (n *NUMDesc) IS_PLUS() bool     { return n.Flag&NUM_F_PLUS != 0 }
func (n *NUMDesc) IS_ROMAN() bool    { return n.Flag&NUM_F_ROMAN != 0 }
func (n *NUMDesc) IS_MULTI() bool    { return n.Flag&NUM_F_MULTI != 0 }
func (n *NUMDesc) IS_EEEE() bool     { return n.Flag&NUM_F_EEEE != 0 }

// syntaxError is an ereport of ERRCODE_SYNTAX_ERROR from NUMDesc_prepare.
func syntaxError(msg, detail string) error {
	e := pgerr.New(pgerr.SyntaxError, "%s", msg)
	e.Detail = detail
	return e
}

// index_seq_search is formatting.c:1137: the first keyword in table order that is a prefix of str, looking only
// at the keywords that start with the first character of str (the index gives where they start).
func index_seq_search(str string, kw []KeyWord, index *[KeyWord_INDEX_SIZE]int) *KeyWord {
	// KeyWord_INDEX_FILTER
	if str == "" || str[0] <= ' ' || str[0] >= '~' {
		return nil
	}
	poz := index[str[0]-' ']
	if poz > -1 {
		for i := poz; ; {
			k := &kw[i]
			if strings.HasPrefix(str, k.Name[:k.Len]) {
				return k
			}
			i++
			if i >= len(kw) {
				return nil
			}
			if str[0] != kw[i].Name[0] {
				break
			}
		}
	}
	return nil
}

// suff_search is formatting.c:1162.
func suff_search(str string, suf []KeySuffix, typ int) *KeySuffix {
	for i := range suf {
		s := &suf[i]
		if s.Type != typ {
			continue
		}
		if strings.HasPrefix(str, s.Name[:s.Len]) {
			return s
		}
	}
	return nil
}

// is_separator_char is formatting.c:1178 on the first byte of str: an ASCII printable character that is not a
// letter or a digit.
func is_separator_char(str string) bool {
	c := str[0]
	return c > 0x20 && c < 0x7F &&
		!(c >= 'A' && c <= 'Z') &&
		!(c >= 'a' && c <= 'z') &&
		!(c >= '0' && c <= '9')
}

// NUMDesc_prepare is formatting.c:1192: it folds one pattern into the description of the number template and
// refuses the combinations that PostgreSQL refuses.
func NUMDesc_prepare(num *NUMDesc, n *FormatNode) error {
	if n.Type != NODE_TYPE_ACTION {
		return nil
	}

	if num.IS_EEEE() && n.Key.ID != NUM_E {
		return syntaxError(`"EEEE" must be the last pattern used`, "")
	}

	switch n.Key.ID {
	case NUM_9:
		if num.IS_BRACKET() {
			return syntaxError(`"9" must be ahead of "PR"`, "")
		}
		if num.IS_MULTI() {
			num.Multi++
			break
		}
		if num.IS_DECIMAL() {
			num.Post++
		} else {
			num.Pre++
		}

	case NUM_0:
		if num.IS_BRACKET() {
			return syntaxError(`"0" must be ahead of "PR"`, "")
		}
		if !num.IS_ZERO() && !num.IS_DECIMAL() {
			num.Flag |= NUM_F_ZERO
			num.ZeroStart = num.Pre + 1
		}
		if !num.IS_DECIMAL() {
			num.Pre++
		} else {
			num.Post++
		}
		num.ZeroEnd = num.Pre + num.Post

	case NUM_B:
		if num.Pre == 0 && num.Post == 0 && !num.IS_ZERO() {
			num.Flag |= NUM_F_BLANK
		}

	case NUM_D, NUM_DEC:
		if n.Key.ID == NUM_D {
			num.Flag |= NUM_F_LDECIMAL
			num.NeedLocale = true
		}
		if num.IS_DECIMAL() {
			return syntaxError("multiple decimal points", "")
		}
		if num.IS_MULTI() {
			return syntaxError(`cannot use "V" and decimal point together`, "")
		}
		num.Flag |= NUM_F_DECIMAL

	case NUM_FM:
		num.Flag |= NUM_F_FILLMODE

	case NUM_S:
		if num.IS_LSIGN() {
			return syntaxError(`cannot use "S" twice`, "")
		}
		if num.IS_PLUS() || num.IS_MINUS() || num.IS_BRACKET() {
			return syntaxError(`cannot use "S" and "PL"/"MI"/"SG"/"PR" together`, "")
		}
		if !num.IS_DECIMAL() {
			num.Lsign = NUM_LSIGN_PRE
			num.PreLsignNum = num.Pre
			num.NeedLocale = true
			num.Flag |= NUM_F_LSIGN
		} else if num.Lsign == NUM_LSIGN_NONE {
			num.Lsign = NUM_LSIGN_POST
			num.NeedLocale = true
			num.Flag |= NUM_F_LSIGN
		}

	case NUM_MI:
		if num.IS_LSIGN() {
			return syntaxError(`cannot use "S" and "MI" together`, "")
		}
		num.Flag |= NUM_F_MINUS
		if num.IS_DECIMAL() {
			num.Flag |= NUM_F_MINUS_POST
		}

	case NUM_PL:
		if num.IS_LSIGN() {
			return syntaxError(`cannot use "S" and "PL" together`, "")
		}
		num.Flag |= NUM_F_PLUS
		if num.IS_DECIMAL() {
			num.Flag |= NUM_F_PLUS_POST
		}

	case NUM_SG:
		if num.IS_LSIGN() {
			return syntaxError(`cannot use "S" and "SG" together`, "")
		}
		num.Flag |= NUM_F_MINUS
		num.Flag |= NUM_F_PLUS

	case NUM_PR:
		if num.IS_LSIGN() || num.IS_PLUS() || num.IS_MINUS() {
			return syntaxError(`cannot use "PR" and "S"/"PL"/"MI"/"SG" together`, "")
		}
		num.Flag |= NUM_F_BRACKET

	case NUM_rn, NUM_RN:
		if num.IS_ROMAN() {
			return syntaxError(`cannot use "RN" twice`, "")
		}
		num.Flag |= NUM_F_ROMAN

	case NUM_L, NUM_G:
		num.NeedLocale = true

	case NUM_V:
		if num.IS_DECIMAL() {
			return syntaxError(`cannot use "V" and decimal point together`, "")
		}
		num.Flag |= NUM_F_MULTI

	case NUM_E:
		if num.IS_EEEE() {
			return syntaxError(`cannot use "EEEE" twice`, "")
		}
		if num.IS_BLANK() || num.IS_FILLMODE() || num.IS_LSIGN() ||
			num.IS_BRACKET() || num.IS_MINUS() || num.IS_PLUS() ||
			num.IS_ROMAN() || num.IS_MULTI() {
			return syntaxError(`"EEEE" is incompatible with other formats`,
				`"EEEE" may only be used together with digit and decimal point patterns.`)
		}
		num.Flag |= NUM_F_EEEE
	}

	if num.IS_ROMAN() && num.Flag&^(NUM_F_ROMAN|NUM_F_FILLMODE) != 0 {
		return syntaxError(`"RN" is incompatible with other formats`,
			`"RN" may only be used together with "FM".`)
	}
	return nil
}

// mblen is pg_mblen on the first character of s for UTF-8: the length of the character, 1 for an invalid
// byte.
func mblen(s string) int {
	if _, n := utf8.DecodeRuneInString(s); n > 1 {
		return n
	}
	return 1
}

// isspace is isspace() of the C locale and of UTF-8 locales, which is false for every byte over 127.
func isspace(c byte) bool {
	return c == ' ' || (c >= '\t' && c <= '\r')
}

// parse_format is formatting.c:1378. With STD_FLAG (the jsonpath standard mode) it accepts only the separators
// "-./,':; " outside double quotes and errors on the others. It returns the node list, ended by a node of type
// NODE_TYPE_END, as C does. For NUM_FLAG, num receives the description of the number
// template.
func parse_format(str string, kw []KeyWord, suf []KeySuffix, index *[KeyWord_INDEX_SIZE]int, flags uint32, num *NUMDesc) ([]FormatNode, error) {
	var nodes []FormatNode
	for len(str) > 0 {
		suffix := 0

		// Prefix
		if flags&DCH_FLAG != 0 {
			if s := suff_search(str, suf, SUFFTYPE_PREFIX); s != nil {
				suffix |= s.ID
				str = str[s.Len:]
			}
		}

		// Keyword
		var key *KeyWord
		if len(str) > 0 {
			key = index_seq_search(str, kw, index)
		}
		if key != nil {
			n := FormatNode{Type: NODE_TYPE_ACTION, Suffix: uint8(suffix), Key: key}
			str = str[key.Len:]

			// NUM version: Prepare global NUMDesc struct
			if flags&NUM_FLAG != 0 {
				if err := NUMDesc_prepare(num, &n); err != nil {
					return nil, err
				}
			}

			// Postfix
			if flags&DCH_FLAG != 0 && len(str) > 0 {
				if s := suff_search(str, suf, SUFFTYPE_POSTFIX); s != nil {
					n.Suffix |= uint8(s.ID)
					str = str[s.Len:]
				}
			}
			nodes = append(nodes, n)
		} else if len(str) > 0 {
			if flags&STD_FLAG != 0 && str[0] != '"' {
				// Standard mode, allow only following separators: "-./,':; ". However, we support double quotes
				// even in standard mode (see below). This is our extension of standard mode.
				if !strings.ContainsRune("-./,':; ", rune(str[0])) {
					return nil, pgerr.New(pgerr.InvalidDatetimeFormat, `invalid datetime format separator: "%s"`, str[:mblen(str)])
				}
				n := FormatNode{Type: NODE_TYPE_SEPARATOR, Character: str[:1]}
				if str[0] == ' ' {
					n.Type = NODE_TYPE_SPACE
				}
				nodes = append(nodes, n)
				str = str[1:]
			} else if str[0] == '"' {
				// Process double-quoted literal string, if any
				str = str[1:]
				for len(str) > 0 {
					if str[0] == '"' {
						str = str[1:]
						break
					}
					// backslash quotes the next character, if any
					if str[0] == '\\' && len(str) > 1 {
						str = str[1:]
					}
					chlen := mblen(str)
					nodes = append(nodes, FormatNode{Type: NODE_TYPE_CHAR, Character: str[:chlen]})
					str = str[chlen:]
				}
			} else {
				// Outside double-quoted strings, backslash is only special if it immediately precedes a
				// double quote.
				if str[0] == '\\' && len(str) > 1 && str[1] == '"' {
					str = str[1:]
				}
				chlen := mblen(str)

				n := FormatNode{Character: str[:chlen]}
				switch {
				case flags&DCH_FLAG != 0 && is_separator_char(str):
					n.Type = NODE_TYPE_SEPARATOR
				case isspace(str[0]):
					n.Type = NODE_TYPE_SPACE
				default:
					n.Type = NODE_TYPE_CHAR
				}
				nodes = append(nodes, n)
				str = str[chlen:]
			}
		}
	}
	nodes = append(nodes, FormatNode{Type: NODE_TYPE_END})
	return nodes, nil
}
