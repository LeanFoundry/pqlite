package pgjsonpath

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A tok is a token of the grammar. The characters that the scanner returns as they are ('(', '$', '+' ...) are their
// own code; the others follow.
type tok int

// tEOF is the end of the input, the 0 that yyterminate returns.
const tEOF tok = 0

const (
	tTo tok = 256 + iota
	tNull
	tTrue
	tFalse
	tIs
	tUnknown
	tExists
	tIdent
	tString
	tNumeric
	tInt
	tVariable
	tOr
	tAnd
	tNot
	tLess
	tLessEqual
	tEqual
	tNotEqual
	tGreaterEqual
	tGreater
	tAny
	tStrict
	tLax
	tLast
	tStarts
	tWith
	tLikeRegex
	tFlag
	tAbs
	tSize
	tType
	tFloor
	tDouble
	tCeiling
	tKeyValue
	tDatetime
	tBigint
	tBoolean
	tDate
	tDecimal
	tInteger
	tNumber
	tStringFunc
	tTime
	tTimeTz
	tTimestamp
	tTimestampTz
)

// A token is what the scanner hands the parser: its kind, the text it carries (the string, key, variable or number)
// and yytext, the text of the scanner rule that returned it. A syntax error quotes yytext of the token that it is
// raised at, so for a word that is the white space after it, or nothing if a special character or the end of the
// input ended it, and for a quoted string the closing quote.
type token struct {
	kind tok
	str  string
	text string
}

// keywords is the array of jsonpath_scan.l: lowercase says that only the lower-case spelling is the keyword
// (null, true and false), the others match in any case.
var keywords = []struct {
	word      string
	lowercase bool
	kind      tok
}{
	{"is", false, tIs}, {"to", false, tTo},
	{"abs", false, tAbs}, {"lax", false, tLax},
	{"date", false, tDate}, {"flag", false, tFlag}, {"last", false, tLast}, {"null", true, tNull},
	{"size", false, tSize}, {"time", false, tTime}, {"true", true, tTrue}, {"type", false, tType}, {"with", false, tWith},
	{"false", true, tFalse}, {"floor", false, tFloor},
	{"bigint", false, tBigint}, {"double", false, tDouble}, {"exists", false, tExists}, {"number", false, tNumber},
	{"starts", false, tStarts}, {"strict", false, tStrict}, {"string", false, tStringFunc},
	{"boolean", false, tBoolean}, {"ceiling", false, tCeiling}, {"decimal", false, tDecimal}, {"integer", false, tInteger},
	{"time_tz", false, tTimeTz}, {"unknown", false, tUnknown},
	{"datetime", false, tDatetime}, {"keyvalue", false, tKeyValue},
	{"timestamp", false, tTimestamp},
	{"like_regex", false, tLikeRegex},
	{"timestamp_tz", false, tTimestampTz},
}

// checkKeyword is checkKeyword of the scanner: the kind of a word.
func checkKeyword(w string) tok {
	if len(w) > 12 {
		return tIdent
	}
	for _, k := range keywords {
		if len(k.word) == len(w) && strings.EqualFold(k.word, w) && (!k.lowercase || k.word == w) {
			return k.kind
		}
	}
	return tIdent
}

// The classes of characters of the scanner (jsonpath_scan.l): special characters, white space and "other", which is
// all the rest but backslash and the double quote. The scanner works on bytes (%option 8bit), so a byte of a
// multibyte character is "other".
func isSpecial(c byte) bool { return strings.IndexByte("?%$.[]{}()|&!=<>@#,*:-+/", c) >= 0 }
func isBlank(c byte) bool   { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
func isOther(c byte) bool   { return !isSpecial(c) && !isBlank(c) && c != '\\' && c != '"' }
func isDigit(c byte) bool   { return c >= '0' && c <= '9' }
func isHex(c byte) bool     { return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') }

func hexVal(c byte) int {
	switch {
	case isDigit(c):
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	}
	return int(c-'A') + 10
}

// scanner is the lexical analyzer: the rules of jsonpath_scan.l, which flex runs as one automaton that takes the
// longest match and, among equal matches, the rule written first. Each state here lists the lengths its rules match
// and takes the same one.
type scanner struct {
	in  string
	pos int
}

// softErr is an error that jsonpath_in reports softly (errsave, ereturn): pg_input_is_valid answers false.
func softErr(code, msg string, args ...any) *pgerr.Error {
	e := pgerr.New(code, msg, args...)
	e.Input = pgerr.SoftInput
	return e
}

// syntaxErr is jsonpath_yyerror: the message with the text of the scanner rule that matched last, or "at end" when
// that text is empty (the first character of yytext is the end-of-buffer character).
func syntaxErr(msg, yytext string) *pgerr.Error {
	if yytext == "" {
		return softErr(pgerr.SyntaxError, "%s at end of jsonpath input", msg)
	}
	return softErr(pgerr.SyntaxError, "%s at or near \"%s\" of jsonpath input", msg, yytext)
}

// next returns the next token of the input.
func (s *scanner) next() (token, error) {
	for {
		if s.pos >= len(s.in) {
			return token{kind: tEOF}, nil
		}
		t, ok, err := s.initial()
		if err != nil || ok {
			return t, err
		}
	}
}

// operators are the rules of INITIAL that match a fixed string, in the order of the file; the single characters
// that are "special" come after them.
var operators = []struct {
	text string
	kind tok
}{
	{"&&", tAnd}, {"||", tOr}, {"!", tNot}, {"**", tAny}, {"<", tLess}, {"<=", tLessEqual}, {"==", tEqual},
	{"<>", tNotEqual}, {"!=", tNotEqual}, {">=", tGreaterEqual}, {">", tGreater},
}

// The rules of INITIAL, in the order of the file.
const (
	rOperator = iota
	rVariable
	rQuotedVariable
	rSpecial
	rBlank
	rComment
	rReal
	rDecimal
	rDecInteger
	rHexInteger
	rOctInteger
	rBinInteger
	rRealFail
	rDecIntegerJunk
	rDecimalJunk
	rRealJunk
	rQuote
	rBackslash
	rOtherRun
)

// initial scans one lexeme in the state INITIAL. ok is false if the lexeme returns no token (white space, a comment,
// a word that a comment ended).
func (s *scanner) initial() (t token, ok bool, err error) {
	in, i := s.in, s.pos
	best, rule := 0, -1
	opKind := tEOF
	try := func(l, r int) {
		if l > best {
			best, rule = l, r
		}
	}
	for _, op := range operators {
		if strings.HasPrefix(in[i:], op.text) && len(op.text) > best {
			best, rule, opKind = len(op.text), rOperator, op.kind
		}
	}
	if in[i] == '$' {
		n := 0
		for i+1+n < len(in) && isOther(in[i+1+n]) {
			n++
		}
		if n > 0 {
			try(1+n, rVariable)
		}
		if i+1 < len(in) && in[i+1] == '"' {
			try(2, rQuotedVariable)
		}
	}
	if isSpecial(in[i]) {
		try(1, rSpecial)
	}
	if isBlank(in[i]) {
		n := 1
		for i+n < len(in) && isBlank(in[i+n]) {
			n++
		}
		try(n, rBlank)
	}
	if strings.HasPrefix(in[i:], "/*") {
		try(2, rComment)
	}
	ints, decs := decIntegerEnds(in, i), decimalEnds(in, i)
	reals := realEnds(in, i, ints, decs)
	try(maxEnd(reals, i), rReal)
	try(maxEnd(decs, i), rDecimal)
	try(maxEnd(ints, i), rDecInteger)
	try(nonDecimalEnd(in, i, 'x', isHex)-i, rHexInteger)
	try(nonDecimalEnd(in, i, 'o', func(c byte) bool { return c >= '0' && c <= '7' })-i, rOctInteger)
	try(nonDecimalEnd(in, i, 'b', func(c byte) bool { return c == '0' || c == '1' })-i, rBinInteger)
	try(failEnd(in, i, ints, decs)-i, rRealFail)
	try(junkEnd(in, i, ints), rDecIntegerJunk)
	try(junkEnd(in, i, decs), rDecimalJunk)
	try(junkEnd(in, i, reals), rRealJunk)
	if in[i] == '"' {
		try(1, rQuote)
	}
	if in[i] == '\\' {
		try(1, rBackslash)
	}
	if isOther(in[i]) {
		n := 1
		for i+n < len(in) && isOther(in[i+n]) {
			n++
		}
		try(n, rOtherRun)
	}
	text := in[i : i+best]
	switch rule {
	case rOperator:
		s.pos += best
		return token{kind: opKind, text: text}, true, nil
	case rVariable:
		s.pos += best
		return token{kind: tVariable, str: text[1:], text: text}, true, nil
	case rQuotedVariable:
		s.pos += best
		str, text, err := s.quoted()
		return token{kind: tVariable, str: str, text: text}, true, err
	case rSpecial:
		s.pos += best
		return token{kind: tok(in[i]), text: text}, true, nil
	case rBlank:
		s.pos += best
		return token{}, false, nil
	case rComment:
		s.pos += best
		return token{}, false, s.comment()
	case rReal, rDecimal:
		s.pos += best
		return token{kind: tNumeric, str: text, text: text}, true, nil
	case rDecInteger, rHexInteger, rOctInteger, rBinInteger:
		s.pos += best
		return token{kind: tInt, str: text, text: text}, true, nil
	case rRealFail:
		return token{}, false, syntaxErr("invalid numeric literal", text)
	case rDecIntegerJunk, rDecimalJunk, rRealJunk:
		return token{}, false, syntaxErr("trailing junk after numeric literal", text)
	case rQuote:
		s.pos += best
		str, text, err := s.quoted()
		return token{kind: tString, str: str, text: text}, true, err
	case rBackslash:
		// yyless(0): the backslash is read again in the state xnq.
		return s.word(nil)
	default: // rOtherRun
		s.pos += best
		return s.word([]byte(text))
	}
}

// maxEnd is the length of the longest of the matches that end at the positions ends (of a rule that starts at i).
func maxEnd(ends []int, i int) int {
	m := 0
	for _, e := range ends {
		m = max(m, e-i)
	}
	return m
}

// digitEnds returns the ends of the matches of digit(_?digit)* at i, shortest first: an underscore belongs to the
// match only if a digit follows it.
func digitEnds(in string, i int, digit func(byte) bool) []int {
	if i >= len(in) || !digit(in[i]) {
		return nil
	}
	ends := []int{i + 1}
	for j := i + 1; j < len(in); {
		switch {
		case digit(in[j]):
			j++
		case in[j] == '_' && j+1 < len(in) && digit(in[j+1]):
			j += 2
		default:
			return ends
		}
		ends = append(ends, j)
	}
	return ends
}

// decIntegerEnds: decinteger is 0 or a digit but 0 followed by digits with single underscores between them.
func decIntegerEnds(in string, i int) []int {
	if i >= len(in) {
		return nil
	}
	if in[i] == '0' {
		return []int{i + 1}
	}
	if in[i] >= '1' && in[i] <= '9' {
		return digitEnds(in, i, isDigit)
	}
	return nil
}

// decimalEnds: decinteger "." decdigits? | "." decdigits.
func decimalEnds(in string, i int) []int {
	var ends []int
	for _, e := range decIntegerEnds(in, i) {
		if e < len(in) && in[e] == '.' {
			ends = append(ends, e+1)
			ends = append(ends, digitEnds(in, e+1, isDigit)...)
		}
	}
	if i < len(in) && in[i] == '.' {
		ends = append(ends, digitEnds(in, i+1, isDigit)...)
	}
	return ends
}

// realEnds: (decinteger | decimal) [Ee] [-+]? decdigits.
func realEnds(in string, i int, ints, decs []int) []int {
	var ends []int
	for _, e := range slices.Concat(ints, decs) {
		if e < len(in) && (in[e] == 'e' || in[e] == 'E') {
			k := e + 1
			if k < len(in) && (in[k] == '+' || in[k] == '-') {
				k++
			}
			ends = append(ends, digitEnds(in, k, isDigit)...)
		}
	}
	return ends
}

// failEnd: realfail is (decinteger | decimal) [Ee] [-+]; it returns the end of the longest match, i if none.
func failEnd(in string, i int, ints, decs []int) int {
	end := i
	for _, e := range slices.Concat(ints, decs) {
		if e+1 < len(in) && (in[e] == 'e' || in[e] == 'E') && (in[e+1] == '+' || in[e+1] == '-') {
			end = max(end, e+2)
		}
	}
	return end
}

// junkEnd: the rules decinteger_junk, decimal_junk and real_junk are a match of the number rule, which need not be
// the longest, and one "other" character. It returns the length of the longest.
func junkEnd(in string, i int, ends []int) int {
	m := 0
	for _, e := range ends {
		if e < len(in) && isOther(in[e]) {
			m = max(m, e+1-i)
		}
	}
	return m
}

// nonDecimalEnd: 0 [xX] hexdigit (_? hexdigit)*, and the same for o and b; it returns the end of the match, i if none.
func nonDecimalEnd(in string, i int, letter byte, digit func(byte) bool) int {
	if i+2 < len(in) && in[i] == '0' && (in[i+1]|0x20) == letter {
		if ends := digitEnds(in, i+2, digit); len(ends) > 0 {
			return ends[len(ends)-1]
		}
	}
	return i
}

// comment skips a C-style comment (the state xc) after its "/*".
func (s *scanner) comment() error {
	if j := strings.Index(s.in[s.pos:], "*/"); j >= 0 {
		s.pos += j + 2
		return nil
	}
	s.pos = len(s.in)
	return syntaxErr("unexpected end of comment", "")
}

// quoted scans a quoted string or variable name (the states xq and xvq) after the opening quote, and returns its
// value and yytext, the closing quote.
func (s *scanner) quoted() (string, string, error) {
	var buf []byte
	for {
		if s.pos >= len(s.in) {
			return "", "", syntaxErr("unterminated quoted string", "")
		}
		switch c := s.in[s.pos]; c {
		case '"':
			s.pos++
			return string(buf), `"`, nil
		case '\\':
			if err := s.escape(&buf); err != nil {
				return "", "", err
			}
		default:
			j := s.pos
			for j < len(s.in) && s.in[j] != '\\' && s.in[j] != '"' {
				j++
			}
			buf = append(buf, s.in[s.pos:j]...)
			s.pos = j
		}
	}
}

// word scans the rest of a word (the state xnq) that starts with buf, and returns it as a keyword or an identifier.
// A word that a comment follows directly is lost, as in the flex rule of <xnq>"/*", which does not return it.
func (s *scanner) word(buf []byte) (token, bool, error) {
	for {
		if s.pos >= len(s.in) {
			return token{kind: checkKeyword(string(buf)), str: string(buf)}, true, nil
		}
		c := s.in[s.pos]
		switch {
		case isOther(c):
			j := s.pos
			for j < len(s.in) && isOther(s.in[j]) {
				j++
			}
			buf = append(buf, s.in[s.pos:j]...)
			s.pos = j
		case c == '\\':
			if err := s.escape(&buf); err != nil {
				return token{}, false, err
			}
		case isBlank(c):
			j := s.pos
			for j < len(s.in) && isBlank(s.in[j]) {
				j++
			}
			text := s.in[s.pos:j]
			s.pos = j
			return token{kind: checkKeyword(string(buf)), str: string(buf), text: text}, true, nil
		case strings.HasPrefix(s.in[s.pos:], "/*"):
			s.pos += 2
			return token{}, false, s.comment()
		default: // a special character or a double quote, read again in INITIAL
			return token{kind: checkKeyword(string(buf)), str: string(buf)}, true, nil
		}
	}
}

// unicodeEnd returns the end of the escape \uXXXX or \u{X...} that starts at i, or i if there is none.
func unicodeEnd(in string, i int) int {
	if !strings.HasPrefix(in[i:], `\u`) {
		return i
	}
	j := i + 2
	if j < len(in) && in[j] == '{' {
		k := j + 1
		for k < len(in) && isHex(in[k]) && k-j-1 < 6 {
			k++
		}
		if k > j+1 && k < len(in) && in[k] == '}' {
			return k + 1
		}
		return i
	}
	if j+4 <= len(in) && isHex(in[j]) && isHex(in[j+1]) && isHex(in[j+2]) && isHex(in[j+3]) {
		return j + 4
	}
	return i
}

// failLen is the length of the longest match of unicodefail at i: \u and up to three hex digits, or \u{ and up to six.
func failLen(in string, i int) int {
	if !strings.HasPrefix(in[i:], `\u`) {
		return 0
	}
	n := 0
	for i+2+n < len(in) && isHex(in[i+2+n]) && n < 3 {
		n++
	}
	best := 2 + n
	if i+2 < len(in) && in[i+2] == '{' {
		n = 0
		for i+3+n < len(in) && isHex(in[i+3+n]) && n < 6 {
			n++
		}
		best = max(best, 3+n)
	}
	return best
}

// The rules for escapes, which are the same in the states xnq, xq and xvq, in the order of the file.
const (
	eSimple = iota
	eUnicode
	eHexChar
	eUnicodeFail
	eHexFail
	eUnicodeBackslash
	eAny
	eBackslash
)

// escape scans the escape sequence that starts at the backslash at s.pos and appends what it stands for to buf.
func (s *scanner) escape(buf *[]byte) error {
	in, i := s.in, s.pos
	best, rule := 0, -1
	try := func(l, r int) {
		if l > best {
			best, rule = l, r
		}
	}
	if i+1 < len(in) && strings.IndexByte("bfnrtv", in[i+1]) >= 0 {
		try(2, eSimple)
	}
	end := i // the end of the run of valid unicode escapes
	for e := unicodeEnd(in, end); e > end; e = unicodeEnd(in, end) {
		end = e
	}
	if end > i {
		try(end-i, eUnicode)
	}
	if i+3 < len(in) && in[i+1] == 'x' && isHex(in[i+2]) && isHex(in[i+3]) {
		try(4, eHexChar)
	}
	try(end-i+failLen(in, end), eUnicodeFail)
	if i+1 < len(in) && in[i+1] == 'x' {
		if i+2 < len(in) && isHex(in[i+2]) {
			try(3, eHexFail)
		} else {
			try(2, eHexFail)
		}
	}
	if end > i && end < len(in) && in[end] == '\\' {
		try(end-i+1, eUnicodeBackslash)
	}
	if i+1 < len(in) && in[i+1] != '\n' {
		try(2, eAny)
	}
	try(1, eBackslash)
	text := in[i : i+best]
	switch rule {
	case eSimple:
		s.pos += 2
		*buf = append(*buf, "\b\f\n\r\t\v"[strings.IndexByte("bfnrtv", in[i+1])])
	case eUnicode, eUnicodeBackslash:
		s.pos = end
		return parseUnicode(in[i:end], buf)
	case eHexChar:
		s.pos += 4
		return addUnicodeChar(hexVal(in[i+2])<<4|hexVal(in[i+3]), buf)
	case eUnicodeFail:
		return syntaxErr("invalid Unicode escape sequence", text)
	case eHexFail:
		return syntaxErr("invalid hexadecimal character sequence", text)
	case eAny:
		s.pos += 2
		*buf = append(*buf, in[i+1])
	default:
		return syntaxErr("unexpected end after backslash", text)
	}
	return nil
}

// addUnicodeChar is addUnicodeChar of the scanner: the character, as the server encoding (UTF-8) writes it.
func addUnicodeChar(ch int, buf *[]byte) error {
	switch {
	case ch == 0:
		// Our text type cannot hold it.
		e := softErr(pgerr.UntranslatableCharacter, "unsupported Unicode escape sequence")
		e.Detail = `\u0000 cannot be converted to text.`
		return e
	case ch > utf8.MaxRune:
		// pg_unicode_to_server raises this, and with an error context pg_unicode_to_server_noerror makes it
		// "could not convert Unicode to server encoding"; pg_input_is_valid answers false either way.
		return softErr(pgerr.SyntaxError, "invalid Unicode code point")
	}
	*buf = utf8.AppendRune(*buf, rune(ch))
	return nil
}

// surrogateError is the error of a surrogate pair that is not one.
func surrogateError(detail string) error {
	e := softErr(pgerr.InvalidTextRepresentation, "invalid input syntax for type %s", "jsonpath")
	e.Detail = detail
	return e
}

const (
	errLowSurrogate = "Unicode low surrogate must follow a high surrogate."
	errHighAfter    = "Unicode high surrogate must not follow a high surrogate."
)

// addUnicode is addUnicode of the scanner: a character, or half of a surrogate pair that waits in hi (-1 if none).
func addUnicode(ch int, hi *int, buf *[]byte) error {
	switch {
	case ch >= 0xD800 && ch <= 0xDBFF:
		if *hi != -1 {
			return surrogateError(errHighAfter)
		}
		*hi = ch
		return nil
	case ch >= 0xDC00 && ch <= 0xDFFF:
		if *hi == -1 {
			return surrogateError(errLowSurrogate)
		}
		ch = 0x10000 + (*hi-0xD800)<<10 + (ch - 0xDC00)
		*hi = -1
	case *hi != -1:
		return surrogateError(errLowSurrogate)
	}
	return addUnicodeChar(ch, buf)
}

// parseUnicode is parseUnicode of the scanner: a run of escapes \uXXXX and \u{X...}.
func parseUnicode(text string, buf *[]byte) error {
	hi := -1
	for i := 2; i < len(text); i += 2 { // skip \u
		ch := 0
		if text[i] == '{' {
			for i++; i < len(text) && text[i] != '}'; i++ {
				ch = ch<<4 | hexVal(text[i])
			}
			i++ // skip }
		} else {
			for j := 0; j < 4 && i < len(text); j++ {
				ch = ch<<4 | hexVal(text[i])
				i++
			}
		}
		if err := addUnicode(ch, &hi, buf); err != nil {
			return err
		}
	}
	if hi != -1 {
		return surrogateError(errLowSurrogate)
	}
	return nil
}

// String names a token for tests and messages.
func (t tok) String() string {
	if t < 256 {
		return fmt.Sprintf("%q", rune(t))
	}
	return fmt.Sprintf("token %d", int(t))
}
