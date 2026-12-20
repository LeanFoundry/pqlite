package plpgsql

import (
	"fmt"
	"strconv"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

// Token kinds produced by our PL/pgSQL scanner wrapper over omni.Lexer.
// Single-character punctuation tokens use their ASCII byte value (1..127).
type tokKind int

const (
	tokEOF tokKind = 0

	tokIdent          tokKind = 256 + iota // unquoted or quoted identifier (includes unreserved PL keywords & SQL keywords not reserved in PL/pgSQL)
	tokReserved                            // unquoted PL/pgSQL reserved keyword (pl_reserved_kwlist.h)
	tokParam                               // $1, $2, ...
	tokSConst                              // '...' / E'...' / $$...$$ / U&'...'
	tokIConst                              // integer literal
	tokFConst                              // numeric/float literal
	tokBConst                              // B'...'
	tokXConst                              // X'...'
	tokColonEquals                         // :=
	tokDotDot                              // ..
	tokTypecast                            // ::
	tokEqualsGreater                       // =>
	tokLessEquals                          // <=
	tokGreaterEquals                       // >=
	tokNotEquals                           // <> or !=
	tokLessLess                            // <<
	tokGreaterGreater                      // >>
	tokOp                                  // other multi-char SQL operator
)

// omniLexTypes records the internal token type ints returned by omni.Lexer.NextToken().
// Probed once at init from a fixed SQL snippet so we don't depend on unexported constants.
var omniLexTypes struct {
	iconst        int
	fconst        int
	sconst        int
	bconst        int
	xconst        int
	usconst       int
	ident         int
	typecast      int
	dotDot        int
	colonEquals   int
	equalsGreater int
	lessEquals    int
	greaterEquals int
	notEquals     int
	param         int
	op            int
}

func init() {
	const probe = "1 1.5 'a' B'1' X'1' U&'a' x :: .. := => <= >= <> $1 <<"
	l := omni.NewServerLexerRange(probe, 0, len(probe))
	next := func() int { return l.NextToken().Type }
	omniLexTypes.iconst = next()
	omniLexTypes.fconst = next()
	omniLexTypes.sconst = next()
	omniLexTypes.bconst = next()
	omniLexTypes.xconst = next()
	omniLexTypes.usconst = next()
	omniLexTypes.ident = next()
	omniLexTypes.typecast = next()
	omniLexTypes.dotDot = next()
	omniLexTypes.colonEquals = next()
	omniLexTypes.equalsGreater = next()
	omniLexTypes.lessEquals = next()
	omniLexTypes.greaterEquals = next()
	omniLexTypes.notEquals = next()
	omniLexTypes.param = next()
	omniLexTypes.op = next()
}

type token struct {
	kind   tokKind
	str    string // decoded identifier/keyword/string/op text; for tokParam it is "$N"
	ival   int64  // numeric value for tokIConst / tokParam
	quoted bool   // true if identifier was double-quoted ("..." or U&"...")
	loc    int    // byte offset of token start in source
	end    int    // byte offset past token end in source
}

// isKeyword reports whether t is an unquoted PL/pgSQL keyword matching kw
// (either reserved or unreserved).
func (t token) isKeyword(kw string) bool {
	return !t.quoted && (t.kind == tokReserved || t.kind == tokIdent) && t.str == kw
}

// isIdentLike reports whether t can be used as an identifier (any identifier,
// including quoted identifiers and unreserved PL/pgSQL keywords, but NOT
// reserved PL/pgSQL keywords).
func (t token) isIdentLike() bool {
	return t.kind == tokIdent
}

// rawText returns the source slice for t, or "" at EOF.
func (t token) rawText(src string) string {
	if t.kind == tokEOF {
		return ""
	}
	if t.loc >= 0 && t.end > t.loc && t.end <= len(src) {
		return src[t.loc:t.end]
	}
	if t.str != "" {
		return t.str
	}
	if t.kind > 0 && t.kind < 128 {
		return string(rune(t.kind))
	}
	return ""
}

// scanner wraps omni.Lexer with arbitrary lookahead and exact pl_scanner.c
// line-number computation.
type scanner struct {
	src    string
	lexer  *omni.Lexer
	buf    []token // lookahead buffer; buf[0] is the next token to be consumed
	lexErr *pgerr.Error
}

func newScanner(src string) *scanner {
	return &scanner{
		src:   src,
		lexer: omni.NewServerLexerRange(src, 0, len(src)),
	}
}

func (s *scanner) lineOf(loc int) int {
	return LineOf(s.src, loc)
}

func (s *scanner) charPos(loc int) int {
	if loc < 0 {
		return 0
	}
	if loc > len(s.src) {
		loc = len(s.src)
	}
	return utf8.RuneCountInString(s.src[:loc]) + 1
}

// peek returns the n-th lookahead token (0 = next token, 1 = token after that, ...).
func (s *scanner) peek(n int) (token, error) {
	for len(s.buf) <= n {
		tok, err := s.readOne()
		if err != nil {
			return token{}, err
		}
		s.buf = append(s.buf, tok)
		if tok.kind == tokEOF {
			// Repeat EOF if caller peeks further past end of input.
			return tok, nil
		}
	}
	return s.buf[n], nil
}

// next consumes and returns the next token.
func (s *scanner) next() (token, error) {
	if len(s.buf) > 0 {
		tok := s.buf[0]
		copy(s.buf, s.buf[1:])
		s.buf = s.buf[:len(s.buf)-1]
		return tok, nil
	}
	return s.readOne()
}

// unread pushes tok back onto the front of the lookahead buffer.
func (s *scanner) unread(tok token) {
	s.buf = append(s.buf, token{})
	copy(s.buf[1:], s.buf)
	s.buf[0] = tok
}

func (s *scanner) readOne() (token, error) {
	if s.lexErr != nil {
		return token{}, s.lexErr
	}
	raw := s.lexer.NextToken()
	if s.lexer.Err != nil {
		s.lexErr = s.makeLexerError(raw, s.lexer.Err)
		return token{}, s.lexErr
	}
	return s.convertToken(raw), nil
}

func (s *scanner) makeLexerError(raw omni.Token, err error) *pgerr.Error {
	msg := err.Error()
	var text string
	if raw.Loc >= 0 && raw.End > raw.Loc && raw.End <= len(s.src) {
		text = s.src[raw.Loc:raw.End]
	}
	if text != "" {
		msg = fmt.Sprintf("%s at or near %q", msg, text)
	}
	return &pgerr.Error{
		Severity: "ERROR",
		Code:     pgerr.SyntaxError,
		Message:  msg,
		Position: s.charPos(raw.Loc),
	}
}

func (s *scanner) convertToken(raw omni.Token) token {
	t := token{
		str:  raw.Str,
		ival: raw.Ival,
		loc:  raw.Loc,
		end:  raw.End,
	}
	if raw.Type == 0 {
		t.kind = tokEOF
		return t
	}
	if raw.Type > 0 && raw.Type < 256 {
		t.kind = tokKind(raw.Type)
		if t.str == "" {
			t.str = string(rune(raw.Type))
		}
		return t
	}

	switch raw.Type {
	case omniLexTypes.iconst:
		t.kind = tokIConst
	case omniLexTypes.fconst:
		t.kind = tokFConst
	case omniLexTypes.sconst, omniLexTypes.usconst:
		t.kind = tokSConst
	case omniLexTypes.bconst:
		t.kind = tokBConst
	case omniLexTypes.xconst:
		t.kind = tokXConst
	case omniLexTypes.typecast:
		t.kind = tokTypecast
	case omniLexTypes.dotDot:
		t.kind = tokDotDot
	case omniLexTypes.colonEquals:
		t.kind = tokColonEquals
	case omniLexTypes.equalsGreater:
		t.kind = tokEqualsGreater
	case omniLexTypes.lessEquals:
		t.kind = tokLessEquals
	case omniLexTypes.greaterEquals:
		t.kind = tokGreaterEquals
	case omniLexTypes.notEquals:
		t.kind = tokNotEquals
	case omniLexTypes.param:
		t.kind = tokParam
		t.str = "$" + strconv.FormatInt(raw.Ival, 10)
	case omniLexTypes.op:
		// Match pl_scanner.c:361-368: reclassify <<, >>, and #.
		switch raw.Str {
		case "<<":
			t.kind = tokLessLess
		case ">>":
			t.kind = tokGreaterGreater
		case "#":
			t.kind = tokKind('#')
		default:
			t.kind = tokOp
		}
	default:
		// Either omniLexTypes.ident (unquoted ident or double-quoted ident) or
		// an omni SQL keyword token (>= 57366). In PL/pgSQL, ONLY the 24 words
		// in pl_reserved_kwlist.h are reserved keywords when unquoted.
		t.quoted = s.isQuotedIdent(raw.Loc, raw.End)
		if !t.quoted && isReservedKeyword(raw.Str) {
			t.kind = tokReserved
		} else {
			t.kind = tokIdent
		}
	}
	return t
}

func (s *scanner) isQuotedIdent(loc, end int) bool {
	if loc < 0 || loc >= len(s.src) {
		return false
	}
	if s.src[loc] == '"' {
		return true
	}
	// Unicode delimited identifier: U&"..."
	if end-loc >= 3 && (s.src[loc] == 'u' || s.src[loc] == 'U') && s.src[loc+1] == '&' && s.src[loc+2] == '"' {
		return true
	}
	return false
}
