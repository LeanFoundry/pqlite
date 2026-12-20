// Package pgjson is the JSON lexer and parser of PostgreSQL 18.7 (src/common/jsonapi.c, the recursive descent
// parser only), the error reports of json.c and jsonfuncs.c, and the functions of the json type that read a
// document by its semantic actions (jsonfuncs.c). A document is the text of a json value; positions are byte
// offsets into it, where PostgreSQL has pointers.
package pgjson

import (
	"fmt"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TokenType is JsonTokenType (jsonapi.h:26).
type TokenType int

const (
	TokInvalid TokenType = iota
	TokString
	TokNumber
	TokObjectStart
	TokObjectEnd
	TokArrayStart
	TokArrayEnd
	TokComma
	TokColon
	TokTrue
	TokFalse
	TokNull
	TokEnd
)

// code is JsonParseErrorType (jsonapi.h:44), the cases that the recursive descent parser can return.
type code int

const (
	success code = iota
	errEscapingInvalid
	errEscapingRequired
	errExpectedArrayFirst
	errExpectedArrayNext
	errExpectedColon
	errExpectedEnd
	errExpectedJSON
	errExpectedMore
	errExpectedObjectFirst
	errExpectedObjectNext
	errExpectedString
	errInvalidToken
	errUnicodeCodePointZero
	errUnicodeEscapeFormat
	errUnicodeHighSurrogate
	errUnicodeLowSurrogate
	errSemActionFailed
)

// parseContext is JsonParseContext: what the parser expected when it met a token it cannot use.
type parseContext int

const (
	ctxValue parseContext = iota
	ctxString
	ctxArrayStart
	ctxArrayNext
	ctxObjectStart
	ctxObjectLabel
	ctxObjectNext
	ctxObjectComma
	ctxEnd
)

// MaxDepth is the nesting of arrays and objects that the parser accepts. PostgreSQL's recursive descent calls
// check_stack_depth at each level and fails when the stack is as deep as max_stack_depth allows; pqlite has no
// such stack limit and fails at this fixed depth with the same error.
const MaxDepth = 10000

// Sem is JsonSemAction (jsonapi.h:123): the functions that the parser calls, each of which may be nil. The
// parser stops at the first one that returns an error and returns that error. fname and token are the
// de-escaped text when the lexer was made with needEscapes, and for a number or literal the token's text.
type Sem struct {
	ObjectStart, ObjectEnd, ArrayStart, ArrayEnd func() error
	ObjectFieldStart, ObjectFieldEnd             func(fname string, isnull bool) error
	ArrayElementStart, ArrayElementEnd           func(isnull bool) error
	Scalar                                       func(token string, tokentype TokenType) error
}

// Lex is JsonLexContext. Its fields are the ones that semantic actions read, as accessors.
type Lex struct {
	input                                string
	tokenStart                           int // -1 at the end of the input
	tokenTerminator, prevTokenTerminator int
	tokenType                            TokenType
	lexLevel                             int
	lineStart, lineNumber                int
	needEscapes                          bool
	strval                               []byte
	semErr                               error
}

// NewLex is makeJsonLexContextCstringLen for the UTF-8 database encoding. With needEscapes the lexer decodes
// the escapes of strings.
func NewLex(input string, needEscapes bool) *Lex {
	return &Lex{input: input, tokenStart: -1, lineNumber: 1, needEscapes: needEscapes}
}

// Input is the whole text.
func (l *Lex) Input() string { return l.input }

// TokenStart is the offset of the current token, -1 at the end of the input.
func (l *Lex) TokenStart() int { return l.tokenStart }

// PrevTokenTerminator is the offset after the token before the current one.
func (l *Lex) PrevTokenTerminator() int { return l.prevTokenTerminator }

// TokenType is the type of the current token.
func (l *Lex) TokenType() TokenType { return l.tokenType }

// LexLevel is the nesting level of the parser: 0 outside any array and object.
func (l *Lex) LexLevel() int { return l.lexLevel }

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c >= 0x80
}

// mblen is pg_utf_mblen.
func mblen(c byte) int {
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

// lex is json_lex (jsonapi.c:1589) for a lexer that is not incremental.
func (l *Lex) lex() code {
	end := len(l.input)
	s := l.tokenTerminator
	for s < end && (l.input[s] == ' ' || l.input[s] == '\t' || l.input[s] == '\n' || l.input[s] == '\r') {
		c := l.input[s]
		s++
		if c == '\n' {
			l.lineNumber++
			l.lineStart = s
		}
	}
	l.tokenStart = s
	if s >= end {
		l.tokenStart = -1
		l.prevTokenTerminator = l.tokenTerminator
		l.tokenTerminator = s
		l.tokenType = TokEnd
		return success
	}
	punct := func(t TokenType) code {
		l.prevTokenTerminator = l.tokenTerminator
		l.tokenTerminator = s + 1
		l.tokenType = t
		return success
	}
	switch c := l.input[s]; {
	case c == '{':
		return punct(TokObjectStart)
	case c == '}':
		return punct(TokObjectEnd)
	case c == '[':
		return punct(TokArrayStart)
	case c == ']':
		return punct(TokArrayEnd)
	case c == ',':
		return punct(TokComma)
	case c == ':':
		return punct(TokColon)
	case c == '"':
		if r := l.lexString(); r != success {
			return r
		}
		l.tokenType = TokString
	case c == '-':
		if r := l.lexNumber(s + 1); r != success {
			return r
		}
		l.tokenType = TokNumber
	case c >= '0' && c <= '9':
		if r := l.lexNumber(s); r != success {
			return r
		}
		l.tokenType = TokNumber
	default:
		// Only true, false and null are legal here, but the whole word is scanned, so that an error shows it.
		p := s
		for p < end && isAlnum(l.input[p]) {
			p++
		}
		if p == s {
			l.prevTokenTerminator = l.tokenTerminator
			l.tokenTerminator = s + 1
			return errInvalidToken
		}
		l.prevTokenTerminator = l.tokenTerminator
		l.tokenTerminator = p
		switch l.input[s:p] {
		case "true":
			l.tokenType = TokTrue
		case "null":
			l.tokenType = TokNull
		case "false":
			l.tokenType = TokFalse
		default:
			return errInvalidToken
		}
	}
	return success
}

// failAtCharEnd is FAIL_AT_CHAR_END: the token ends after the character at s.
func (l *Lex) failAtCharEnd(s int, c code) code {
	remaining := len(l.input) - s
	n := mblen(l.input[s])
	if n <= remaining {
		l.tokenTerminator = s + n
	} else {
		l.tokenTerminator = len(l.input)
	}
	return c
}

// lexString is json_lex_string (jsonapi.c:2013): the next token is a string. With needEscapes it decodes the
// string into strval.
func (l *Lex) lexString() code {
	end := len(l.input)
	hiSurrogate := -1
	if l.needEscapes {
		l.strval = l.strval[:0]
	}
	s := l.tokenStart
	for {
		s++
		if s >= end { // premature end of the string
			l.tokenTerminator = s
			return errInvalidToken
		}
		switch l.input[s] {
		case '"':
			if hiSurrogate != -1 {
				l.tokenTerminator = s + 1
				return errUnicodeLowSurrogate
			}
			l.prevTokenTerminator = l.tokenTerminator
			l.tokenTerminator = s + 1
			return success
		case '\\':
			s++
			if s >= end {
				l.tokenTerminator = s
				return errInvalidToken
			}
			if l.input[s] == 'u' {
				ch := 0
				for i := 1; i <= 4; i++ {
					s++
					if s >= end {
						l.tokenTerminator = s
						return errInvalidToken
					}
					switch h := l.input[s]; {
					case h >= '0' && h <= '9':
						ch = ch*16 + int(h-'0')
					case h >= 'a' && h <= 'f':
						ch = ch*16 + int(h-'a') + 10
					case h >= 'A' && h <= 'F':
						ch = ch*16 + int(h-'A') + 10
					default:
						return l.failAtCharEnd(s, errUnicodeEscapeFormat)
					}
				}
				if l.needEscapes {
					// Combine surrogate pairs.
					if ch&0xFC00 == 0xD800 {
						if hiSurrogate != -1 {
							return l.failAtCharEnd(s, errUnicodeHighSurrogate)
						}
						hiSurrogate = ch
						continue
					} else if ch&0xFC00 == 0xDC00 {
						if hiSurrogate == -1 {
							return l.failAtCharEnd(s, errUnicodeLowSurrogate)
						}
						ch = (hiSurrogate&0x3FF)<<10 + ch&0x3FF + 0x10000
						hiSurrogate = -1
					}
					if hiSurrogate != -1 {
						return l.failAtCharEnd(s, errUnicodeLowSurrogate)
					}
					// We can't allow this, since our TEXT type doesn't.
					if ch == 0 {
						return l.failAtCharEnd(s, errUnicodeCodePointZero)
					}
					l.strval = utf8.AppendRune(l.strval, rune(ch))
				}
			} else if l.needEscapes {
				if hiSurrogate != -1 {
					return l.failAtCharEnd(s, errUnicodeLowSurrogate)
				}
				switch e := l.input[s]; e {
				case '"', '\\', '/':
					l.strval = append(l.strval, e)
				case 'b':
					l.strval = append(l.strval, '\b')
				case 'f':
					l.strval = append(l.strval, '\f')
				case 'n':
					l.strval = append(l.strval, '\n')
				case 'r':
					l.strval = append(l.strval, '\r')
				case 't':
					l.strval = append(l.strval, '\t')
				default:
					// Not a valid string escape: only the escape sequence is reported, not the whole string.
					l.tokenStart = s
					return l.failAtCharEnd(s, errEscapingInvalid)
				}
			} else if !isEscapeChar(l.input[s]) {
				l.tokenStart = s
				return l.failAtCharEnd(s, errEscapingInvalid)
			}
		default:
			if hiSurrogate != -1 {
				return l.failAtCharEnd(s, errUnicodeLowSurrogate)
			}
			p := s
			for ; p < end; p++ {
				if l.input[p] == '\\' || l.input[p] == '"' {
					break
				}
				if l.input[p] <= 31 {
					// Per RFC4627, these characters MUST be escaped.
					l.tokenTerminator = p
					return errEscapingRequired
				}
			}
			if l.needEscapes {
				l.strval = append(l.strval, l.input[s:p]...)
			}
			// s is incremented at the top of the loop, so it goes just behind the lookahead position.
			s = p - 1
		}
	}
}

// isEscapeChar is strchr("\"\\/bfnrt", c) != NULL.
func isEscapeChar(c byte) bool {
	switch c {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		return true
	}
	return false
}

// lexNumber is json_lex_number (jsonapi.c:2300) for a lexer that is not incremental and has no num_err: s is
// the offset of the first digit, after any minus sign.
func (l *Lex) lexNumber(s int) code {
	end := len(l.input)
	bad := false
	digits := func() {
		for s < end && l.input[s] >= '0' && l.input[s] <= '9' {
			s++
		}
	}
	// Part (2): the main digit string.
	switch {
	case s < end && l.input[s] == '0':
		s++
	case s < end && l.input[s] >= '1' && l.input[s] <= '9':
		digits()
	default:
		bad = true
	}
	// Part (3): the optional decimal portion.
	if s < end && l.input[s] == '.' {
		s++
		if s == end || l.input[s] < '0' || l.input[s] > '9' {
			bad = true
		} else {
			digits()
		}
	}
	// Part (4): the optional exponent.
	if s < end && (l.input[s] == 'e' || l.input[s] == 'E') {
		s++
		if s < end && (l.input[s] == '+' || l.input[s] == '-') {
			s++
		}
		if s == end || l.input[s] < '0' || l.input[s] > '9' {
			bad = true
		} else {
			digits()
		}
	}
	// Trailing garbage: any alphanumeric stuff is part of the token for the error report.
	for ; s < end && isAlnum(l.input[s]); s++ {
		bad = true
	}
	l.prevTokenTerminator = l.tokenTerminator
	l.tokenTerminator = s
	if bad {
		return errInvalidToken
	}
	return success
}

// expect is lex_expect: move to the next token if the current one is tok, else report the parse error.
func (l *Lex) expect(ctx parseContext, tok TokenType) code {
	if l.tokenType == tok {
		return l.lex()
	}
	return l.parseError(ctx)
}

// parseError is report_parse_error (jsonapi.c:2410).
func (l *Lex) parseError(ctx parseContext) code {
	if l.tokenStart == -1 || l.tokenType == TokEnd {
		return errExpectedMore
	}
	switch ctx {
	case ctxEnd:
		return errExpectedEnd
	case ctxValue:
		return errExpectedJSON
	case ctxString, ctxObjectComma:
		return errExpectedString
	case ctxArrayStart:
		return errExpectedArrayFirst
	case ctxArrayNext:
		return errExpectedArrayNext
	case ctxObjectStart:
		return errExpectedObjectFirst
	case ctxObjectLabel:
		return errExpectedColon
	case ctxObjectNext:
		return errExpectedObjectNext
	}
	return success
}

// semFail records the error of a semantic action, which stops the parse.
func (l *Lex) semFail(err error) code {
	if err == nil {
		return success
	}
	l.semErr = err
	return errSemActionFailed
}

// Parse is pg_parse_json_or_ereport: it parses the document, calling sem, and returns the error that
// json_errsave_error builds for a syntax error, or the error of a semantic action. sem may be nil.
func (l *Lex) Parse(sem *Sem) error {
	if sem == nil {
		sem = &Sem{}
	}
	return l.report(l.parse(sem))
}

// report is json_errsave_error (jsonfuncs.c:641).
func (l *Lex) report(c code) error {
	switch c {
	case success:
		return nil
	case errSemActionFailed:
		return l.semErr
	}
	e := pgerr.New(pgerr.InvalidTextRepresentation, "invalid input syntax for type json")
	if c == errUnicodeCodePointZero {
		e = pgerr.New(pgerr.UntranslatableCharacter, "unsupported Unicode escape sequence")
	}
	e.Detail = l.detail(c)
	e.Where = l.context()
	return e
}

// parse is pg_parse_json (jsonapi.c:745).
func (l *Lex) parse(sem *Sem) code {
	if r := l.lex(); r != success {
		return r
	}
	var r code
	switch l.tokenType {
	case TokObjectStart:
		r = l.parseObject(sem)
	case TokArrayStart:
		r = l.parseArray(sem)
	default:
		r = l.parseScalar(sem) // json can be a bare scalar
	}
	if r == success {
		r = l.expect(ctxEnd, TokEnd)
	}
	return r
}

func (l *Lex) parseScalar(sem *Sem) code {
	tok := l.tokenType
	// A scalar must be a string, a number, true, false, or null.
	if tok != TokString && tok != TokNumber && tok != TokTrue && tok != TokFalse && tok != TokNull {
		return l.parseError(ctxValue)
	}
	if sem.Scalar == nil {
		return l.lex()
	}
	// The de-escaped string value, or the raw lexeme.
	var val string
	if tok == TokString {
		if l.needEscapes {
			val = string(l.strval)
		}
	} else {
		val = l.input[l.tokenStart:l.tokenTerminator]
	}
	if r := l.lex(); r != success {
		return r
	}
	return l.semFail(sem.Scalar(val, tok))
}

func (l *Lex) parseObjectField(sem *Sem) code {
	if l.tokenType != TokString {
		return l.parseError(ctxString)
	}
	var fname string
	if (sem.ObjectFieldStart != nil || sem.ObjectFieldEnd != nil) && l.needEscapes {
		fname = string(l.strval)
	}
	if r := l.lex(); r != success {
		return r
	}
	if r := l.expect(ctxObjectLabel, TokColon); r != success {
		return r
	}
	tok := l.tokenType
	isnull := tok == TokNull
	if sem.ObjectFieldStart != nil {
		if r := l.semFail(sem.ObjectFieldStart(fname, isnull)); r != success {
			return r
		}
	}
	var r code
	switch tok {
	case TokObjectStart:
		r = l.parseObject(sem)
	case TokArrayStart:
		r = l.parseArray(sem)
	default:
		r = l.parseScalar(sem)
	}
	if r != success {
		return r
	}
	if sem.ObjectFieldEnd != nil {
		return l.semFail(sem.ObjectFieldEnd(fname, isnull))
	}
	return success
}

// stackDepth is check_stack_depth for the nesting of the document.
func (l *Lex) stackDepth() code {
	if l.lexLevel < MaxDepth {
		return success
	}
	e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
	e.Hint = pgerr.StackDepthHint
	return l.semFail(e)
}

func (l *Lex) parseObject(sem *Sem) code {
	if r := l.stackDepth(); r != success {
		return r
	}
	if sem.ObjectStart != nil {
		if r := l.semFail(sem.ObjectStart()); r != success {
			return r
		}
	}
	// Data inside an object is at a higher nesting level than the object itself.
	l.lexLevel++
	r := l.lex()
	if r != success {
		return r
	}
	switch l.tokenType {
	case TokString:
		r = l.parseObjectField(sem)
		for r == success && l.tokenType == TokComma {
			if r = l.lex(); r != success {
				break
			}
			r = l.parseObjectField(sem)
		}
	case TokObjectEnd:
	default: // an invalid initial token inside the object
		r = l.parseError(ctxObjectStart)
	}
	if r != success {
		return r
	}
	if r = l.expect(ctxObjectNext, TokObjectEnd); r != success {
		return r
	}
	l.lexLevel--
	if sem.ObjectEnd != nil {
		return l.semFail(sem.ObjectEnd())
	}
	return success
}

func (l *Lex) parseArrayElement(sem *Sem) code {
	tok := l.tokenType
	isnull := tok == TokNull
	if sem.ArrayElementStart != nil {
		if r := l.semFail(sem.ArrayElementStart(isnull)); r != success {
			return r
		}
	}
	var r code
	switch tok {
	case TokObjectStart:
		r = l.parseObject(sem)
	case TokArrayStart:
		r = l.parseArray(sem)
	default:
		r = l.parseScalar(sem)
	}
	if r != success {
		return r
	}
	if sem.ArrayElementEnd != nil {
		return l.semFail(sem.ArrayElementEnd(isnull))
	}
	return success
}

func (l *Lex) parseArray(sem *Sem) code {
	if r := l.stackDepth(); r != success {
		return r
	}
	if sem.ArrayStart != nil {
		if r := l.semFail(sem.ArrayStart()); r != success {
			return r
		}
	}
	l.lexLevel++
	r := l.expect(ctxArrayStart, TokArrayStart)
	if r == success && l.tokenType != TokArrayEnd {
		r = l.parseArrayElement(sem)
		for r == success && l.tokenType == TokComma {
			if r = l.lex(); r != success {
				break
			}
			r = l.parseArrayElement(sem)
		}
	}
	if r != success {
		return r
	}
	if r = l.expect(ctxArrayNext, TokArrayEnd); r != success {
		return r
	}
	l.lexLevel--
	if sem.ArrayEnd != nil {
		return l.semFail(sem.ArrayEnd())
	}
	return success
}

// CountArrayElements is json_count_array_elements (jsonapi.c:804): the number of elements of the array that
// starts at the current token, found on a copy of the lexer. The error is that of json_errsave_error.
func (l *Lex) CountArrayElements() (int, error) {
	cp := *l
	cp.needEscapes = false
	cp.lexLevel++
	// The error of the copy is reported with the context of the original lexer, as PostgreSQL does.
	fail := func(r code) (int, error) {
		if r == errSemActionFailed {
			return 0, cp.semErr
		}
		return 0, l.report(r)
	}
	null := &Sem{}
	n := 0
	r := cp.expect(ctxArrayStart, TokArrayStart)
	if r != success {
		return fail(r)
	}
	if cp.tokenType != TokArrayEnd {
		for {
			n++
			if r = cp.parseArrayElement(null); r != success {
				return fail(r)
			}
			if cp.tokenType != TokComma {
				break
			}
			if r = cp.lex(); r != success {
				return fail(r)
			}
		}
	}
	if r = cp.expect(ctxArrayNext, TokArrayEnd); r != success {
		return fail(r)
	}
	return n, nil
}

// FirstToken is json_get_first_token (jsonfuncs.c:6003) with throw_error: the type of the first token of the
// document, which lexes that token alone.
func FirstToken(doc string) (TokenType, error) {
	l := NewLex(doc, false)
	if r := l.lex(); r != success {
		return TokInvalid, l.report(r)
	}
	return l.tokenType, nil
}

// detail is json_errdetail (jsonapi.c:2454).
func (l *Lex) detail(c code) string {
	tok := func() string {
		if l.tokenStart < 0 || l.tokenTerminator < l.tokenStart {
			return ""
		}
		return l.input[l.tokenStart:l.tokenTerminator]
	}
	switch c {
	case errEscapingInvalid:
		return fmt.Sprintf("Escape sequence \"\\%s\" is invalid.", tok())
	case errEscapingRequired:
		return fmt.Sprintf("Character with value 0x%02x must be escaped.", l.input[l.tokenTerminator])
	case errExpectedEnd:
		return fmt.Sprintf("Expected end of input, but found \"%s\".", tok())
	case errExpectedArrayFirst:
		return fmt.Sprintf("Expected array element or \"]\", but found \"%s\".", tok())
	case errExpectedArrayNext:
		return fmt.Sprintf("Expected \",\" or \"]\", but found \"%s\".", tok())
	case errExpectedColon:
		return fmt.Sprintf("Expected \":\", but found \"%s\".", tok())
	case errExpectedJSON:
		return fmt.Sprintf("Expected JSON value, but found \"%s\".", tok())
	case errExpectedMore:
		return "The input string ended unexpectedly."
	case errExpectedObjectFirst:
		return fmt.Sprintf("Expected string or \"}\", but found \"%s\".", tok())
	case errExpectedObjectNext:
		return fmt.Sprintf("Expected \",\" or \"}\", but found \"%s\".", tok())
	case errExpectedString:
		return fmt.Sprintf("Expected string, but found \"%s\".", tok())
	case errInvalidToken:
		return fmt.Sprintf("Token \"%s\" is invalid.", tok())
	case errUnicodeCodePointZero:
		return "\\u0000 cannot be converted to text."
	case errUnicodeEscapeFormat:
		return "\"\\u\" must be followed by four hexadecimal digits."
	case errUnicodeHighSurrogate:
		return "Unicode high surrogate must not follow a high surrogate."
	case errUnicodeLowSurrogate:
		return "Unicode low surrogate must follow a high surrogate."
	}
	return fmt.Sprintf("unexpected json parse error type: %d", int(c))
}

// context is report_json_context (jsonfuncs.c:700): the CONTEXT line, from the start of the line of the error
// to the end of the token, at most about 50 bytes.
func (l *Lex) context() string {
	lineStart := l.lineStart
	start := lineStart
	end := l.tokenTerminator
	// Advance until we are close enough to the end, by whole characters.
	for end-start >= 50 {
		if l.input[start] >= 0x80 {
			start += min(mblen(l.input[start]), end-start)
		} else {
			start++
		}
	}
	// "..." marks that the excerpt does not start at the beginning of the line, but within 3 bytes of it the
	// whole line is shown.
	if start-lineStart <= 3 {
		start = lineStart
	}
	prefix, suffix := "", ""
	if start > lineStart {
		prefix = "..."
	}
	if l.tokenType != TokEnd && end < len(l.input) && l.input[end] != '\n' && l.input[end] != '\r' {
		suffix = "..."
	}
	return fmt.Sprintf("JSON data, line %d: %s%s%s", l.lineNumber, prefix, l.input[start:end], suffix)
}
