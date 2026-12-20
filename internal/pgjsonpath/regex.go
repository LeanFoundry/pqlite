package pgjsonpath

import (
	"fmt"
	"regexp/syntax"
	"strings"
	"unicode"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The regular expressions of like_regex are PostgreSQL's (Henry Spencer's) advanced regular expressions, which the Go
// library does not read. This file reads them as regcomp.c does, with the same errors in the same order, and writes
// the expression in the syntax of the Go regexp package (RE2) where there is one, so that a function that runs the
// path can match with it. A construct that RE2 lacks (back references, lookaround, \m \M and [[:<:]] [[:>:]], the
// embedded options b e x, and a character beyond Unicode) is valid on input, as in PostgreSQL, and makes
// Translation.Unsupported say what it is. The database is taken to use the C locale: \d \s \w and the POSIX classes
// match ASCII characters (and the class cntrl also U+0080 to U+009F), and the i flag folds ASCII letters only, which
// the translation spells out ([aA]) because RE2's (?i) folds all of Unicode.

// The errors of regcomp.c, with the text of pg_regerror.
const (
	reEParen   = "parentheses () not balanced"
	reEBrack   = "brackets [] not balanced"
	reEBrace   = "braces {} not balanced"
	reBadRpt   = "quantifier operand invalid"
	reBadBr    = "invalid repetition count(s)"
	reERange   = "invalid character range"
	reEEscape  = "invalid escape \\ sequence"
	reECType   = "invalid character class"
	reECollate = "invalid collating element"
	reESubReg  = "invalid backreference number"
	reBadOpt   = "invalid embedded option"
	reBadPat   = "invalid regexp (reg version 0.8)"
	reETooBig  = "regular expression is too complex"
)

// maxCost is where the automaton of PostgreSQL passes REG_MAX_COMPILE_SPACE, in the units of the cost estimate of
// reState: one for each character, class or dot in the expression, multiplied by the repetitions that copy it. Only
// what a counted repetition ({m,n}) multiplies is limited; the rest of a pattern, however long, is not, because
// PostgreSQL's limit is 500,000 states and arcs. It was measured on 18.7: (a{255}){170}, (a{200}){217} and (ab{255}){85}
// pass and (a{255}){171}, (a{200}){218} and ((ab){255}){86} fail, so the real limit depends on what the copies are
// made of; this is the middle.
const maxCost = 43500

// dupMax is DUPMAX, the largest repetition count; maxChr is CHR_MAX.
const (
	dupMax = 255
	maxChr = 0x7ffffffe
)

// reError is an error of the regular expression, as the text of pg_regerror.
type reError string

func (e reError) Error() string { return string(e) }

// Translation is a regular expression of like_regex in the syntax of the Go regexp package.
type Translation struct {
	// Go is the expression. It is not complete if Unsupported is set.
	Go string
	// Unsupported names the construct of the expression that the Go library lacks, "" if there is none.
	Unsupported string
}

// TranslateRegex reads the pattern of a like_regex predicate with the flags (Regex*) as pg_regcomp does with the
// flags that jspConvertRegexFlags makes of them, and returns its Go form, or the error that PostgreSQL gives. The
// "x" flag is not an error here; the caller refuses it (it is not implemented in PostgreSQL either).
func TranslateRegex(pattern string, flags uint32) (Translation, error) {
	s := &reState{r: []rune(pattern), icase: flags&RegexIcase != 0}
	if flags&RegexQuote != 0 {
		s.quote = true
	} else {
		s.nlstop = flags&RegexDotall == 0
		s.nlanch = flags&RegexMline != 0
	}
	if err := s.compile(); err != nil {
		return Translation{}, softErr(pgerr.InvalidRegularExpression, "invalid regular expression: %s", err.Error())
	}
	// PostgreSQL builds the copies of a repetition after it has read the whole expression, so a syntax error that
	// follows the repetition is the one it reports.
	if s.counted > maxCost {
		return Translation{}, softErr(pgerr.InvalidRegularExpression, "invalid regular expression: %s", reETooBig)
	}
	t := Translation{Go: s.out.String(), Unsupported: s.unsupported}
	if t.Unsupported == "" {
		// PostgreSQL accepts counts that the Go library refuses (nested repetitions that multiply past 1000).
		if _, err := syntax.Parse(t.Go, syntax.Perl); err != nil {
			t.Unsupported = "an expression that the Go regexp package refuses: " + err.Error()
		}
	}
	return t, nil
}

// compileRegex is what makeItemLikeRegex checks: the flags, then the expression.
func compileRegex(pattern string, flags uint32) (Translation, error) {
	if flags&RegexQuote == 0 && flags&RegexWspace != 0 {
		return Translation{}, softErr(pgerr.FeatureNotSupported,
			"XQuery \"x\" flag (expanded regular expressions) is not implemented")
	}
	return TranslateRegex(pattern, flags)
}

// reState is the state of the reading: regcomp.c's vars.
type reState struct {
	r      []rune
	i      int
	icase  bool // REG_ICASE
	nlstop bool // REG_NLSTOP: . and [^ do not match a newline
	nlanch bool // REG_NLANCH: ^ and $ match at newlines
	quote  bool // REG_QUOTE: the pattern is a literal string

	expanded bool // REG_EXPANDED: white space and #-comments between tokens are ignored

	cost    float64 // the estimate of the automaton so far, see maxCost
	counted float64 // the part of cost that counted repetitions multiplied
	nsubexp int     // the capturing groups opened so far
	closed  []bool  // the capturing groups that are complete, by number
	out     strings.Builder

	unsupported string
}

func (s *reState) eos() bool { return s.i >= len(s.r) }

func (s *reState) peek() rune {
	if s.eos() {
		return -1
	}
	return s.r[s.i]
}

func (s *reState) peekAt(n int) rune {
	if s.i+n >= len(s.r) {
		return -1
	}
	return s.r[s.i+n]
}

func (s *reState) hasPrefix(p string) bool {
	for k, c := range []rune(p) {
		if s.peekAt(k) != c {
			return false
		}
	}
	return true
}

func (s *reState) unsupport(what string) {
	if s.unsupported == "" {
		s.unsupported = what
	}
}

func isASCIILetter(c rune) bool { return c < 128 && unicode.IsLetter(c) }

// compile is pg_regcomp with the flags that were set: the prefixes, then the expression.
func (s *reState) compile() error {
	if s.quote {
		s.literalRest()
		return nil
	}
	// prefixes
	if len(s.r)-s.i >= 4 && s.hasPrefix("***") {
		switch s.r[s.i+3] {
		case '?':
			return reError(reBadPat)
		case '=':
			s.i += 4
			s.quote = true
			s.nlstop, s.nlanch = false, false
			s.literalRest()
			return nil
		case ':':
			s.i += 4
		default:
			return reError(reBadRpt)
		}
	}
	if len(s.r)-s.i >= 3 && s.hasPrefix("(?") && isASCIILetter(s.r[s.i+2]) {
		s.i += 2
		for ; !s.eos() && isASCIILetter(s.r[s.i]); s.i++ {
			switch s.r[s.i] {
			case 'b', 'e':
				// Basic and extended syntax: the rest is not read.
				s.unsupport("embedded option " + string(s.r[s.i]))
				s.i = len(s.r)
				return nil
			case 'c':
				s.icase = false
			case 'i':
				s.icase = true
			case 'm', 'n':
				s.nlstop, s.nlanch = true, true
			case 'p':
				s.nlstop, s.nlanch = true, false
			case 'q':
				s.quote = true
			case 's':
				s.nlstop, s.nlanch = false, false
			case 't':
			case 'w':
				s.nlstop, s.nlanch = false, true
			case 'x':
				s.expanded = true
			default:
				return reError(reBadOpt)
			}
		}
		if s.peek() != ')' {
			return reError(reBadOpt)
		}
		s.i++
		if s.quote {
			s.nlstop, s.nlanch = false, false
			s.literalRest()
			return nil
		}
	}
	return s.parse(false, false)
}

// literalRest is the rest of the pattern as plain characters.
func (s *reState) literalRest() {
	for ; !s.eos(); s.i++ {
		s.lit(s.r[s.i])
	}
}

// lit writes a literal character.
func (s *reState) lit(c rune) {
	switch {
	case c >= 0xD800 && c <= 0xDFFF || c > unicode.MaxRune:
		s.unsupport("a character that is not Unicode")
		s.out.WriteString(`\x{FFFD}`)
	case s.icase && c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'):
		fmt.Fprintf(&s.out, "[%c%c]", c|0x20, c&^0x20)
	case c < 128 && (c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'):
		s.out.WriteRune(c)
	default:
		fmt.Fprintf(&s.out, `\x{%X}`, c)
	}
}

// skipComments skips what stands between tokens: the comments (?#...), and in expanded mode white space and
// comments up to the end of the line.
func (s *reState) skipComments() {
	for {
		switch {
		case s.hasPrefix("(?#"):
			s.i += 3
			for !s.eos() && s.peek() != ')' {
				s.i++
			}
			if !s.eos() {
				s.i++
			}
		case s.expanded && (s.peek() == ' ' || s.peek() >= '\t' && s.peek() <= '\r'):
			s.i++
		case s.expanded && s.peek() == '#':
			for !s.eos() && s.peek() != '\n' {
				s.i++
			}
		default:
			return
		}
	}
}

// parse is parse() of regcomp.c: branches separated by "|", up to the end of the pattern or, in a group, the ")".
func (s *reState) parse(inGroup, inLook bool) error {
	for {
		if err := s.branch(inGroup, inLook); err != nil {
			return err
		}
		s.skipComments()
		if s.peek() != '|' {
			break
		}
		s.i++
		s.out.WriteByte('|')
		s.cost++
	}
	if inGroup && s.eos() {
		return reError(reEParen)
	}
	return nil
}

// branch is parsebranch(): a sequence of atoms.
func (s *reState) branch(inGroup, inLook bool) error {
	for {
		s.skipComments()
		if s.eos() || s.peek() == '|' || (inGroup && s.peek() == ')') {
			return nil
		}
		if err := s.atom(inLook); err != nil {
			return err
		}
	}
}

// atom is parseqatom(): an atom or a constraint, and the quantifier of an atom.
func (s *reState) atom(inLook bool) error {
	c := s.r[s.i]
	s.i++
	var text string // the atom, which a quantifier applies to
	cost := 1.0     // what the atom adds to the automaton
	counted := 0.0  // and the part that a counted repetition inside it has multiplied
	switch c {
	case '^':
		s.out.WriteString(map[bool]string{true: `(?m:^)`, false: `\A`}[s.nlanch])
		return nil
	case '$':
		s.out.WriteString(map[bool]string{true: `(?m:$)`, false: `\z`}[s.nlanch])
		return nil
	case '*', '+', '?':
		return reError(reBadRpt)
	case '{':
		if s.peek() >= '0' && s.peek() <= '9' {
			return reError(reBadRpt)
		}
		text = s.litText('{')
	case ')':
		return reError(reEParen)
	case '.':
		if s.nlstop {
			text = `[^\n]`
		} else {
			text = `(?s:.)`
		}
	case '[':
		var err error
		if text, err = s.bracket(); err != nil {
			return err
		}
		if text == "" { // [[:<:]] and [[:>:]] are constraints: no quantifier
			return nil
		}
	case '\\':
		kind, r, cls, err := s.escape(false)
		if err != nil {
			return err
		}
		switch kind {
		case escConstraint:
			s.out.WriteString(cls)
			return nil
		case escClass:
			text = "[" + cls + "]"
		case escBackref:
			if inLook || r >= rune(len(s.closed)) || !s.closed[r] {
				return reError(reESubReg)
			}
			s.unsupport("back reference")
			text = `(?:)`
		default:
			text = s.litText(r)
		}
	case '(':
		var err error
		if text, cost, counted, err = s.group(inLook); err != nil {
			return err
		}
		if text == "" { // a lookaround constraint: no quantifier
			return nil
		}
	default:
		text = s.litText(c)
	}
	return s.quantifier(text, cost, counted)
}

// litText is the text of a literal character.
func (s *reState) litText(c rune) string {
	var b strings.Builder
	b, s.out = s.out, b
	s.lit(c)
	b, s.out = s.out, b
	return b.String()
}

// group reads what follows an opening parenthesis: a group, a non-capturing group or a lookaround, with its
// closing parenthesis. It returns the Go form of the group and its cost, "" for a lookaround.
func (s *reState) group(inLook bool) (string, float64, float64, error) {
	capture := true
	look := false
	if s.peek() == '?' {
		s.i++
		if s.eos() {
			return "", 0, 0, reError(reBadRpt)
		}
		c := s.r[s.i]
		s.i++
		switch c {
		case ':':
			capture = false
		case '=', '!':
			capture, look = false, true
		case '<':
			if s.eos() {
				return "", 0, 0, reError(reBadRpt)
			}
			c2 := s.r[s.i]
			s.i++
			if c2 != '=' && c2 != '!' {
				return "", 0, 0, reError(reBadRpt)
			}
			capture, look = false, true
		default:
			return "", 0, 0, reError(reBadRpt)
		}
	}
	if inLook {
		capture = false
	}
	subno := 0
	if capture {
		s.nsubexp++
		subno = s.nsubexp
	}
	var b strings.Builder
	b, s.out = s.out, b
	start, startCounted := s.cost, s.counted
	err := s.parse(true, inLook || look)
	inner := s.out.String()
	b, s.out = s.out, b
	if err != nil {
		return "", 0, 0, err
	}
	s.i++ // the ")"
	if capture {
		for len(s.closed) <= subno {
			s.closed = append(s.closed, false)
		}
		s.closed[subno] = true
	}
	if look {
		s.unsupport("lookaround")
		return "", 0, 0, nil
	}
	// the quantifier that follows copies the group and adds the copies
	groupCost, groupCounted := s.cost-start, s.counted-startCounted
	s.cost, s.counted = start, startCounted
	return "(?:" + inner + ")", groupCost, groupCounted, nil
}

// quantifier reads the quantifier that may follow the atom, which costs cost of which counted is multiplied by a
// counted repetition inside it, and writes the atom with it.
func (s *reState) quantifier(atom string, cost, counted float64) error {
	s.skipComments()
	q := ""
	copies := 1.0 // how many times the automaton holds the atom
	switch c := s.peek(); c {
	case '*', '+', '?':
		s.i++
		q = string(c)
	case '{':
		if d := s.peekAt(1); d < '0' || d > '9' {
			return s.add(atom, cost, counted)
		}
		s.i++
		m, n, err := s.bound()
		if err != nil {
			return err
		}
		switch {
		case n < 0:
			q = fmt.Sprintf("{%d,}", m)
			copies = float64(max(m, 1))
		case m == n:
			q = fmt.Sprintf("{%d}", m)
			copies = float64(m)
		default:
			q = fmt.Sprintf("{%d,%d}", m, n)
			copies = float64(n)
			if m == 0 && n > 1 {
				copies *= 2 // the optional copies nest, which costs about twice as much
			}
		}
	default:
		return s.add(atom, cost, counted)
	}
	if s.peek() == '?' {
		s.i++
		q += "?"
	}
	if copies > 1 {
		// a counted repetition: all that it copies is multiplied
		cost *= copies
		counted = cost
	}
	return s.add(atom+q, cost, counted)
}

// add writes the atom and adds its cost to the estimate of the automaton.
func (s *reState) add(atom string, cost, counted float64) error {
	s.cost += cost
	s.counted += counted
	s.out.WriteString(atom)
	return nil
}

// bound reads the rest of {m}, {m,} or {m,n}, after the brace; n is -1 for no upper limit.
func (s *reState) bound() (int, int, error) {
	num := func() (int, bool) {
		n, any := 0, false
		for !s.eos() && s.peek() >= '0' && s.peek() <= '9' {
			if n <= dupMax {
				n = n*10 + int(s.peek()-'0')
			}
			any = true
			s.i++
		}
		return n, any
	}
	m, _ := num()
	n := m
	if s.peek() == ',' {
		s.i++
		var any bool
		if n, any = num(); !any {
			n = -1
		}
	}
	switch {
	case s.eos():
		return 0, 0, reError(reEBrace)
	case s.peek() != '}':
		return 0, 0, reError(reBadBr)
	}
	s.i++
	if m > dupMax || n > dupMax || (n >= 0 && m > n) {
		return 0, 0, reError(reBadBr)
	}
	return m, n, nil
}

// The kinds of escape.
const (
	escLit        = iota // a character
	escClass             // \d \s \w or the complement: the class is the Go text
	escBackref           // \1: the number is the value
	escConstraint        // \A \Z \y \Y \m \M: the Go text is the output
)

var posixClasses = map[string]string{"alnum": "alnum", "alpha": "alpha", "ascii": "ascii", "blank": "blank",
	"cntrl": "cntrl", "digit": "digit", "graph": "graph", "lower": "lower", "print": "print", "punct": "punct",
	"space": "space", "upper": "upper", "xdigit": "xdigit", "word": "word"}

// escape is lexescape(): the escape after a backslash that has been read. In a bracket, only a character or a class
// is valid. For a class the text is the Go class for use in or outside a bracket.
func (s *reState) escape(inBracket bool) (kind int, r rune, text string, err error) {
	if s.eos() {
		return 0, 0, "", reError(reEEscape)
	}
	c := s.r[s.i]
	s.i++
	if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
		return escLit, c, "", nil
	}
	class := func(name string, neg bool) (int, rune, string, error) {
		if neg {
			name = "^" + name
		}
		return escClass, 0, "[:" + name + ":]", nil
	}
	constraint := func(t string) (int, rune, string, error) {
		if inBracket {
			return 0, 0, "", reError(reEEscape)
		}
		return escConstraint, 0, t, nil
	}
	switch c {
	case 'a':
		return escLit, 7, "", nil
	case 'A':
		return constraint(`\A`)
	case 'b':
		return escLit, '\b', "", nil
	case 'B':
		return escLit, '\\', "", nil
	case 'c':
		if s.eos() {
			return 0, 0, "", reError(reEEscape)
		}
		s.i++
		return escLit, s.r[s.i-1] & 037, "", nil
	case 'd':
		return class("digit", false)
	case 'D':
		return class("digit", true)
	case 'e':
		return escLit, 033, "", nil
	case 'f':
		return escLit, '\f', "", nil
	case 'm', 'M':
		s.unsupport("word boundary \\" + string(c))
		return constraint(``)
	case 'n':
		return escLit, '\n', "", nil
	case 'r':
		return escLit, '\r', "", nil
	case 's':
		return class("space", false)
	case 'S':
		return class("space", true)
	case 't':
		return escLit, '\t', "", nil
	case 'u', 'U':
		n := 4
		if c == 'U' {
			n = 8
		}
		v, ok := s.digits(16, n, n)
		if !ok || v > maxChr {
			return 0, 0, "", reError(reEEscape)
		}
		return escLit, rune(v), "", nil
	case 'v':
		return escLit, '\v', "", nil
	case 'w':
		return class("word", false)
	case 'W':
		return class("word", true)
	case 'x':
		v, ok := s.digits(16, 1, 255)
		if !ok || v > maxChr {
			return 0, 0, "", reError(reEEscape)
		}
		return escLit, rune(v), "", nil
	case 'y':
		return constraint(`\b`)
	case 'Y':
		return constraint(`\B`)
	case 'Z':
		return constraint(`\z`)
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		save := s.i
		s.i--
		v, _ := s.digits(10, 1, 255)
		if s.i == save || (v > 0 && int(v) <= s.nsubexp) {
			if inBracket {
				return 0, 0, "", reError(reEEscape)
			}
			return escBackref, rune(v), "", nil
		}
		s.i = save
		fallthrough
	case '0':
		s.i--
		v, _ := s.digits(8, 1, 3)
		if v > 0xff {
			s.i--
			v >>= 3
		}
		return escLit, rune(v), "", nil
	}
	return 0, 0, "", reError(reEEscape)
}

// digits is lexdigits(): up to max digits of the base, at least min. The value wraps as an unsigned 32-bit number.
func (s *reState) digits(base, min, max int) (uint32, bool) {
	var n uint32
	l := 0
	for ; l < max && !s.eos(); l++ {
		c := s.r[s.i]
		d := -1
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'f':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int(c-'A') + 10
		}
		if d < 0 || d >= base {
			break
		}
		n = n*uint32(base) + uint32(d)
		s.i++
	}
	return n, l >= min
}

// cnames is the table of names of collating elements (regc_locale.c).
var cnames = map[string]rune{
	"NUL": 0, "SOH": 1, "STX": 2, "ETX": 3, "EOT": 4, "ENQ": 5, "ACK": 6, "BEL": 7, "alert": 7, "BS": 8,
	"backspace": 8, "HT": 9, "tab": 9, "LF": 10, "newline": 10, "VT": 11, "vertical-tab": 11, "FF": 12,
	"form-feed": 12, "CR": 13, "carriage-return": 13, "SO": 14, "SI": 15, "DLE": 16, "DC1": 17, "DC2": 18,
	"DC3": 19, "DC4": 20, "NAK": 21, "SYN": 22, "ETB": 23, "CAN": 24, "EM": 25, "SUB": 26, "ESC": 27, "IS4": 28,
	"FS": 28, "IS3": 29, "GS": 29, "IS2": 30, "RS": 30, "IS1": 31, "US": 31, "space": 32, "exclamation-mark": 33,
	"quotation-mark": 34, "number-sign": 35, "dollar-sign": 36, "percent-sign": 37, "ampersand": 38,
	"apostrophe": 39, "left-parenthesis": 40, "right-parenthesis": 41, "asterisk": 42, "plus-sign": 43,
	"comma": 44, "hyphen": 45, "hyphen-minus": 45, "period": 46, "full-stop": 46, "slash": 47, "solidus": 47,
	"zero": 48, "one": 49, "two": 50, "three": 51, "four": 52, "five": 53, "six": 54, "seven": 55, "eight": 56,
	"nine": 57, "colon": 58, "semicolon": 59, "less-than-sign": 60, "equals-sign": 61, "greater-than-sign": 62,
	"question-mark": 63, "commercial-at": 64, "left-square-bracket": 91, "backslash": 92, "reverse-solidus": 92,
	"right-square-bracket": 93, "circumflex": 94, "circumflex-accent": 94, "underscore": 95, "low-line": 95,
	"grave-accent": 96, "left-brace": 123, "left-curly-bracket": 123, "vertical-line": 124, "right-brace": 125,
	"right-curly-bracket": 125, "tilde": 126, "DEL": 127,
}

// bracket reads a bracket expression after its "[" and returns its Go form.
func (s *reState) bracket() (string, error) {
	if s.hasPrefix("[:<:]]") || s.hasPrefix("[:>:]]") {
		s.i += 6
		s.unsupport("word boundary [[:" + string(s.r[s.i-4]) + ":]]")
		return "", nil
	}
	neg := false
	if s.peek() == '^' {
		neg = true
		s.i++
	}
	var set strings.Builder
	first := true // nothing has been read: a "]" or a "-" is a character
	for {
		if s.eos() {
			return "", reError(reEBrack)
		}
		// a token: the end, a range operator, or the start of an item
		c := s.r[s.i]
		if c == ']' && !first {
			s.i++
			break
		}
		if c == '-' && !first && s.peekAt(1) != ']' {
			return "", reError(reERange) // "a-b-c" or other botch
		}
		start, isChar, err := s.bracketItem(&set, first)
		first = false
		if err != nil {
			return "", err
		}
		if !isChar {
			continue
		}
		if s.peek() == '-' && s.peekAt(1) != ']' {
			s.i++ // the range operator
			end, err := s.rangeEnd()
			if err != nil {
				return "", err
			}
			if end < start {
				return "", reError(reERange)
			}
			s.classRange(&set, start, end)
		} else {
			s.classRange(&set, start, start)
		}
	}
	if neg && s.nlstop {
		set.WriteString(`\n`)
	}
	if neg {
		return "[^" + set.String() + "]", nil
	}
	return "[" + set.String() + "]", nil
}

// bracketItem reads one item of a bracket expression. A class is written to set and returns isChar false; a
// character is returned for the caller to see whether a range follows.
func (s *reState) bracketItem(set *strings.Builder, first bool) (r rune, isChar bool, err error) {
	c := s.r[s.i]
	s.i++
	switch c {
	case '\\':
		if s.eos() {
			return 0, false, reError(reEEscape)
		}
		kind, ch, text, err := s.escape(true)
		if err != nil {
			return 0, false, err
		}
		if kind == escClass {
			set.WriteString(text) // "[:digit:]" inside the set
			return 0, false, nil
		}
		return ch, true, nil
	case '[':
		switch s.peek() {
		case '.':
			s.i++
			name, err := s.bracketName('.')
			if err != nil {
				return 0, false, err
			}
			ch, err := element(name)
			if s.eos() {
				err = reError(reEBrack)
			}
			return ch, err == nil, err
		case '=':
			s.i++
			name, err := s.bracketName('=')
			if err != nil {
				return 0, false, err
			}
			ch, err := element(name)
			if s.eos() {
				err = reError(reEBrack)
			}
			if err != nil {
				return 0, false, err
			}
			s.classRange(set, ch, ch)
			return 0, false, nil
		case ':':
			s.i++
			name, err := s.bracketName(':')
			if err != nil {
				return 0, false, err
			}
			if s.eos() {
				return 0, false, reError(reEBrack)
			}
			if name == "" {
				return 0, false, reError(reECType)
			}
			cls, ok := posixClasses[name]
			if !ok {
				return 0, false, reError(reECType)
			}
			switch {
			case cls == "cntrl":
				// hard-wired in cclasscvec: 0 to 1F and 7F to 9F
				set.WriteString(`\x00-\x1F\x7F-\x{9F}`)
			case s.icase && (cls == "lower" || cls == "upper"):
				set.WriteString("[:alpha:]") // cclasscvec: both are alpha when the case does not matter
			default:
				set.WriteString("[:" + cls + ":]")
			}
			return 0, false, nil
		}
	}
	return c, true, nil
}

// bracketName reads the name of [.x.], [=x=] or [:x:] up to the closing, which must be there.
func (s *reState) bracketName(kind rune) (string, error) {
	start := s.i
	for {
		if s.eos() {
			return "", reError(reEBrack)
		}
		if s.r[s.i] == kind && s.peekAt(1) == ']' {
			name := string(s.r[start:s.i])
			s.i += 2
			return name, nil
		}
		s.i++
	}
}

// element is element() of regc_locale.c: a collating element is a character or the name of one.
func element(name string) (rune, error) {
	rs := []rune(name)
	if len(rs) == 0 {
		return 0, reError(reECollate)
	}
	if len(rs) == 1 {
		return rs[0], nil
	}
	if c, ok := cnames[name]; ok {
		return c, nil
	}
	return 0, reError(reECollate)
}

// rangeEnd reads the end of a range: a character, a [.x.] element, or a "-".
func (s *reState) rangeEnd() (rune, error) {
	if s.eos() {
		return 0, reError(reEBrack)
	}
	c := s.r[s.i]
	s.i++
	switch c {
	case '\\':
		kind, ch, _, err := s.escape(true)
		if err != nil {
			return 0, err
		}
		if kind != escLit {
			return 0, reError(reERange)
		}
		return ch, nil
	case '[':
		switch s.peek() {
		case '.':
			s.i++
			name, err := s.bracketName('.')
			if err != nil {
				return 0, err
			}
			return element(name)
		case '=', ':':
			return 0, reError(reERange)
		}
	}
	return c, nil
}

// classRange writes the range from a to b to a Go character class.
func (s *reState) classRange(set *strings.Builder, a, b rune) {
	if a > unicode.MaxRune || b > unicode.MaxRune || (a >= 0xD800 && a <= 0xDFFF) || (b >= 0xD800 && b <= 0xDFFF) {
		s.unsupport("a character that is not Unicode")
		return
	}
	if a == b {
		fmt.Fprintf(set, `\x{%X}`, a)
	} else {
		fmt.Fprintf(set, `\x{%X}-\x{%X}`, a, b)
	}
	if s.icase {
		// the counterparts of the ASCII letters of the range
		if lo, hi := max(a, 'A'), min(b, 'Z'); lo <= hi {
			fmt.Fprintf(set, `\x{%X}-\x{%X}`, lo+32, hi+32)
		}
		if lo, hi := max(a, 'a'), min(b, 'z'); lo <= hi {
			fmt.Fprintf(set, `\x{%X}-\x{%X}`, lo-32, hi-32)
		}
	}
}
