package main

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// Stmt is one chunk of a regression script: the run of input lines up to and
// including the line on which a statement or a backslash command ends. psql -a
// echoes input line by line, so the anchor (the echoed lines from the first
// content line to the last) is findable in the output.
type Stmt struct {
	Line    int      // 1-based line of Anchor[0]
	Anchor  []string // echoed lines; blank lines outside quotes are not echoed by psql
	Hash    string   // first 12 hex digits of SHA-256 of the anchor lines joined by "\n"
	N       int      // statements and backslash commands ending in the chunk
	Explain bool     // the anchor starts with EXPLAIN
	Ordered bool     // the anchor has a top-level ORDER BY
	lead    []string // echoed comment and whitespace lines before Anchor[0]
}

// Lexer states, a subset of psqlscan.l's: xb, xh and xus lex like xq, xui like xd.
const (
	sInit = iota
	sXC
	sXQ
	sXE
	sXD
	sDolq
)

// lexer follows psqlscan.l far enough to find where statements end.
type lexer struct {
	lexState
	std         bool // standard_conforming_strings
	newStd      int  // 1 or 2 if a statement ended in this line set it on or off; applied from the next line
	copyIn      int  // COPY FROM STDIN statements ended in this chunk
	ordered     bool // the current statement has a top-level ORDER BY
	doneOrdered bool // a statement ended in this chunk with one
	lastIdent   string
	words       []string // leading words of the current statement, for SET standard_conforming_strings
}

// lexState is what \if saves and \elif, \else and \endif restore (command.c).
type lexState struct {
	state        int
	xc           int
	dolq         string
	paren, begin int
	idents       [8]byte
	nIdents      int
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isIdentStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= 0x80
}
func isVarChar(c byte) bool   { return isIdentStart(c) || isDigit(c) }
func isIdentCont(c byte) bool { return isVarChar(c) || c == '$' }

// dolqDelim returns the $tag$ delimiter at the start of s, or "".
func dolqDelim(s string) string {
	j := 1
	if j < len(s) && isIdentStart(s[j]) {
		for j++; j < len(s) && isVarChar(s[j]); j++ {
		}
	}
	if j < len(s) && s[j] == '$' {
		return s[:j+1]
	}
	return ""
}

// track mirrors psqlscan_track_identifier.
func (l *lexer) track(w string) {
	if l.paren != 0 {
		return
	}
	lw := strings.ToLower(w)
	if l.lastIdent == "order" && lw == "by" {
		l.ordered = true
	}
	l.lastIdent = lw
	l.word(lw)
	if l.nIdents == 0 {
		l.idents = [8]byte{}
	}
	if l.nIdents < len(l.idents) {
		switch lw {
		case "create", "function", "procedure", "or", "replace":
			l.idents[l.nIdents] = lw[0]
		case "copy", "from", "stdin", "stdout":
			l.idents[l.nIdents] = lw[0] - 'a' + 'A'
		}
		l.nIdents++
	}
	id := l.idents
	if id[0] == 'c' && (id[1] == 'f' || id[1] == 'p' || id[1] == 'o' && id[2] == 'r' && (id[3] == 'f' || id[3] == 'p')) {
		switch lw {
		case "begin":
			l.begin++
		case "case":
			if l.begin >= 1 {
				l.begin++
			}
		case "end":
			if l.begin > 0 {
				l.begin--
			}
		}
	}
}

// word records a leading word (or "=") of the current statement.
func (l *lexer) word(w string) {
	if len(l.words) < 6 {
		l.words = append(l.words, w)
	}
}

// setStd reads a finished statement of the form SET [SESSION|LOCAL]
// standard_conforming_strings {TO|=} value, RESET standard_conforming_strings
// or RESET ALL.
func (l *lexer) setStd() {
	w := l.words
	switch {
	case len(w) == 2 && w[0] == "reset" && (w[1] == "standard_conforming_strings" || w[1] == "all"):
		l.newStd = 1
	case len(w) >= 4 && w[0] == "set":
		if w = w[1:]; w[0] == "session" || w[0] == "local" {
			w = w[1:]
		}
		if len(w) == 3 && w[0] == "standard_conforming_strings" && (w[1] == "to" || w[1] == "=") {
			switch w[2] {
			case "on", "true", "default":
				l.newStd = 1
			case "off", "false":
				l.newStd = 2
			}
		}
	}
}

// endStatement counts a COPY FROM STDIN seen so far (psqlscan_is_copy_from_stdin)
// and starts a new statement.
func (l *lexer) endStatement() {
	l.setStd()
	l.words, l.lastIdent = nil, ""
	l.doneOrdered = l.doneOrdered || l.ordered
	l.ordered = false
	l.paren, l.begin = 0, 0
	if l.idents[0] == 'C' {
		for i := 1; i < len(l.idents)-1; i++ {
			if l.idents[i] == 'F' {
				if l.idents[i+1] == 'S' {
					l.copyIn++
				}
				break
			}
		}
	}
	l.nIdents = 0
}

// scan lexes one input line (without its newline). ends counts statements
// ended by a semicolon, bs is the index of a backslash command (the rest of the
// line is its arguments) or -1, content reports non-comment, non-blank text.
func (l *lexer) scan(s string) (ends, bs int, content bool) {
	bs = -1
	content = l.state != sInit && l.state != sXC
	for i := 0; i < len(s); {
		c := s[i]
		var next byte
		if i+1 < len(s) {
			next = s[i+1]
		}
		switch l.state {
		case sXC:
			switch {
			case c == '/' && next == '*':
				l.xc++
				i += 2
			case c == '*' && next == '/':
				if l.xc <= 0 {
					l.state = sInit
				} else {
					l.xc--
				}
				i += 2
			default:
				i++
			}
		case sXQ, sXE, sXD:
			q := byte('\'')
			if l.state == sXD {
				q = '"'
			}
			switch {
			case c == '\\' && l.state == sXE:
				i += 2
			case c == q && next == q:
				i += 2
			case c == q:
				l.state = sInit
				i++
			default:
				i++
			}
		case sDolq:
			if c != '$' {
				i++
			} else if d := dolqDelim(s[i:]); d == "" {
				i++
			} else if d == l.dolq {
				l.state = sInit
				i += len(d)
			} else {
				i += len(d) - 1
			}
		default:
			if isSpace(c) {
				i++
				continue
			}
			if c == '-' && next == '-' {
				return
			}
			if c == '/' && next == '*' {
				l.state, l.xc = sXC, 0
				i += 2
				continue
			}
			content = true
			switch {
			case c == '\'':
				l.state = sXQ
				if !l.std {
					l.state = sXE
				}
				i++
			case c == '"':
				l.state = sXD
				i++
			case c == '=':
				l.word("=")
				i++
			case c == '(':
				l.paren++
				i++
			case c == ')':
				if l.paren > 0 {
					l.paren--
				}
				i++
			case c == ';':
				i++
				if l.paren == 0 && l.begin == 0 {
					ends++
					l.endStatement()
				}
			case c == '\\' && (next == ';' || next == ':'):
				i += 2
				if next == ';' && l.paren == 0 && l.begin == 0 {
					l.endStatement()
				}
			case c == '\\':
				return ends, i, true
			case c == ':':
				i = skipColon(s, i)
			case c == '$' && isDigit(next):
				for i++; i < len(s) && isIdentCont(s[i]); i++ {
				}
			case c == '$':
				if d := dolqDelim(s[i:]); d != "" {
					l.state, l.dolq = sDolq, d
					i += len(d)
				} else {
					i++
				}
			case isIdentStart(c):
				j := i + 1
				for j < len(s) && isIdentCont(s[j]) {
					j++
				}
				w, rest := s[i:j], s[j:]
				switch {
				case len(w) == 1 && strings.HasPrefix(rest, "'") && strings.Contains("bBxX", w):
					l.state = sXQ
					i = j + 1
				case len(w) == 1 && strings.HasPrefix(rest, "'") && strings.Contains("eE", w):
					l.state = sXE
					i = j + 1
				case len(w) == 1 && strings.HasPrefix(rest, "&'") && strings.Contains("uU", w):
					l.state = sXQ
					i = j + 2
				case len(w) == 1 && strings.HasPrefix(rest, "&\"") && strings.Contains("uU", w):
					l.state = sXD
					i = j + 2
				default:
					l.track(w)
					i = j
				}
			case isDigit(c):
				for i++; i < len(s) && (isIdentCont(s[i]) || s[i] == '.' && i+1 < len(s) && isDigit(s[i+1])); i++ {
				}
			default:
				i++
			}
		}
	}
	return
}

// skipColon returns the index after the psql variable reference or cast at s[i] == ':'.
func skipColon(s string, i int) int {
	j := i + 1
	if j >= len(s) {
		return j
	}
	switch c := s[j]; {
	case c == ':':
		return j + 1
	case isVarChar(c):
		for j < len(s) && isVarChar(s[j]) {
			j++
		}
		return j
	case c == '\'' || c == '"':
		k := j + 1
		for k < len(s) && isVarChar(s[k]) {
			k++
		}
		if k > j+1 && k < len(s) && s[k] == c {
			return k + 1
		}
	}
	return j
}

var (
	copyCmdRe   = regexp.MustCompile(`(?is)^\\copy\b.*\bfrom\s+p?stdin\b`)
	explainRe   = regexp.MustCompile(`(?i)^\s*explain\b`)
	echoRe      = regexp.MustCompile(`^\\set\s+ECHO\s+(\S+)`)
	dataEndLine = `\.`
)

// Split cuts a regression script into chunks the way psql -a reads it (D2-D5).
// Chunks that psql does not echo (between \set ECHO none and \set ECHO all)
// are dropped: no anchor exists, and their output belongs to the previous chunk.
func Split(sql []byte) []Stmt {
	lines := strings.Split(string(sql), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	var (
		out    []Stmt
		lx     = &lexer{std: true}
		ifs    []lexState // saved at \if, restored at \elif, \else and \endif
		echo   = true     // \set ECHO all; with another value psql echoes nothing
		lead   []string
		anchor []string
		first  int
		ends   int
	)
	finish := func(n int) {
		if first != 0 {
			text := strings.Join(anchor, "\n")
			sum := sha256.Sum256([]byte(text))
			out = append(out, Stmt{Line: first, Anchor: anchor, Hash: hex.EncodeToString(sum[:])[:12], N: n,
				Explain: explainRe.MatchString(text), Ordered: lx.doneOrdered, lead: lead})
		}
		lead, anchor, first, ends, lx.doneOrdered = nil, nil, 0, 0, false
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		inQuote := lx.state != sInit
		e, bs, content := lx.scan(line)
		ends += e
		if lx.newStd != 0 {
			lx.std, lx.newStd = lx.newStd == 1, 0
		}
		if echo && (line != "" || inQuote) {
			switch {
			case first != 0:
				anchor = append(anchor, line)
			case content:
				first = i + 1
				anchor = append(anchor, line)
			default:
				lead = append(lead, line)
			}
		}
		if e == 0 && bs < 0 {
			continue
		}
		n := ends
		if bs >= 0 {
			n++
			cmd := line[bs:]
			switch name := backslashName(cmd); name {
			case "if":
				ifs = append(ifs, lx.lexState)
			case "elif", "else", "endif":
				if len(ifs) > 0 {
					lx.lexState = ifs[len(ifs)-1]
					if name == "endif" {
						ifs = ifs[:len(ifs)-1]
					}
				}
			default:
				lx.endStatement()
				if copyCmdRe.MatchString(cmd) {
					lx.copyIn++
				}
			}
			if m := echoRe.FindStringSubmatch(cmd); m != nil {
				echo = strings.EqualFold(m[1], "all")
			}
		}
		finish(n)
		if lx.newStd != 0 {
			lx.std, lx.newStd = lx.newStd == 1, 0
		}
		for ; lx.copyIn > 0; lx.copyIn-- {
			for i++; i < len(lines) && lines[i] != dataEndLine; i++ {
			}
		}
	}
	if first != 0 {
		finish(1)
	}
	return out
}

// backslashName returns the command name of s, which starts with a backslash.
func backslashName(s string) string {
	j := 1
	for j < len(s) && !isSpace(s[j]) && s[j] != '\\' {
		j++
	}
	return s[1:j]
}
