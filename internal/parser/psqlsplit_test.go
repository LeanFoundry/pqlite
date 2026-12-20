package parser

// A psql-style statement splitter for the regression scripts, ported from spike S7. It does not depend on the parser.

import (
	"regexp"
	"sort"
	"strings"
)

// scriptStmt is one statement as psql would send it to the server.
type scriptStmt struct {
	File       string
	Text       string
	StartLine  int      // 1-based line of the first retained character
	EndLine    int      // 1-based line holding the terminator (";" or the backslash command)
	Unresolved []string // psql variable interpolations left as written
	Subst      int      // number of interpolations replaced
}

type cond struct {
	state int // 0 inactive branch (taken later possible), 1 active, 2 branch already taken, 3 ignored (parent inactive)
}

type splitter struct {
	file       string
	src        string
	i          int
	lineStarts []int
	buf        []byte
	hasTok     bool
	firstOff   int
	paren      int
	scs        bool
	vars       map[string]string
	conds      []cond
	unresolved []string
	subst      int
	out        []scriptStmt
	copyData   int // COPY ... FROM stdin statements waiting for their data
	identCount int
	ids        [4]byte
	beginDepth int
	quit       bool
}

var (
	reCopyStdin = regexp.MustCompile(`(?is)^\s*(?:/\*.*?\*/\s*)*copy\b.*?\bfrom\s+stdin\b`)
	reScsOff    = regexp.MustCompile(`(?is)^\s*set\s+(?:session\s+)?standard_conforming_strings\s*(?:=|to)\s*'?(off|false|0)`)
	reScsOn     = regexp.MustCompile(`(?is)^\s*(?:set\s+(?:session\s+)?standard_conforming_strings\s*(?:=|to)\s*'?(on|true|1|default)|reset\s+standard_conforming_strings)`)
	reCopyCmd   = regexp.MustCompile(`(?i)\bfrom\s+p?stdin\b`)
)

// Commands that send the query buffer to the server.
var sendCmds = map[string]bool{
	"g": true, "gx": true, "gset": true, "gexec": true, "crosstabview": true,
	"watch": true, "gdesc": true, "sendpipeline": true, "parse": true,
}

// Commands that take the rest of the line as one argument.
var wholeLineCmds = map[string]bool{"copy": true, "!": true}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}
func isIdentStart(c byte) bool {
	return c == '_' || c >= 0x80 || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isIdentCont(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') || c == '$' }
func isVarChar(c byte) bool   { return isIdentStart(c) || (c >= '0' && c <= '9') }

func newVars() map[string]string {
	return map[string]string{
		"HIDE_TABLEAM": "on", "HIDE_TOAST_COMPRESSION": "on",
		"DBNAME": "regression", "USER": "postgres", "ENCODING": "UTF8",
		"HOST": "localhost", "PORT": "5432", "VERSION_NUM": "180007",
		"SERVER_VERSION_NUM": "180007", "SERVER_VERSION_NAME": "18.7",
		"AUTOCOMMIT": "on", "VERBOSITY": "default", "SHOW_CONTEXT": "errors",
		"LASTOID": "16384", // set by \lo_import
	}
}

func splitFile(name, src string) []scriptStmt {
	s := &splitter{file: name, src: src, scs: true, vars: newVars()}
	s.lineStarts = append(s.lineStarts, 0)
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			s.lineStarts = append(s.lineStarts, i+1)
		}
	}
	s.run()
	return s.out
}

func (s *splitter) lineAt(off int) int {
	if off < 0 {
		off = 0
	}
	return sort.SearchInts(s.lineStarts, off+1) // 1-based
}

func (s *splitter) active() bool {
	if len(s.conds) == 0 {
		return true
	}
	return s.conds[len(s.conds)-1].state == 1
}

// put appends text to the statement buffer. tok marks real (non-whitespace, non-comment) content.
func (s *splitter) put(text string, off int, tok bool) {
	if !s.active() {
		return
	}
	if len(s.buf) == 0 {
		s.firstOff = off
	}
	s.buf = append(s.buf, text...)
	if tok {
		s.hasTok = true
	}
}

func (s *splitter) reset() {
	s.buf = s.buf[:0]
	s.hasTok = false
	s.paren = 0
	s.identCount = 0
	s.ids = [4]byte{}
	s.beginDepth = 0
	s.unresolved = nil
	s.subst = 0
}

// emit finishes the current statement. end is the offset just past its terminator.
func (s *splitter) emit(end int) {
	defer s.reset()
	if !s.hasTok || !s.active() {
		return
	}
	text := string(s.buf)
	endLine := s.lineAt(end - 1)
	st := scriptStmt{File: s.file, Text: text, StartLine: s.lineAt(s.firstOff), EndLine: endLine,
		Unresolved: s.unresolved, Subst: s.subst}
	s.out = append(s.out, st)
	if reScsOff.MatchString(text) {
		s.scs = false
	} else if reScsOn.MatchString(text) {
		s.scs = true
	}
	if reCopyStdin.MatchString(text) {
		s.copyData++
	}
}

// skipCopyData drops COPY data lines up to the "\." line.
func (s *splitter) skipCopyData() {
	if s.copyData == 0 {
		return
	}
	j := strings.IndexByte(s.src[s.i:], '\n')
	if j < 0 {
		s.i = len(s.src)
		s.copyData = 0
		return
	}
	s.i += j + 1
	for ; s.copyData > 0; s.copyData-- {
		for s.i < len(s.src) {
			k := strings.IndexByte(s.src[s.i:], '\n')
			var line string
			if k < 0 {
				line = s.src[s.i:]
				s.i = len(s.src)
			} else {
				line = s.src[s.i : s.i+k]
				s.i += k + 1
			}
			if strings.TrimRight(line, " \t\r") == `\.` {
				break
			}
		}
	}
}

func (s *splitter) run() {
	src := s.src
	n := len(src)
	for s.i < n && !s.quit {
		c := src[s.i]
		start := s.i
		switch {
		case isSpace(c):
			s.i++
			if len(s.buf) > 0 {
				s.put(src[start:s.i], start, false)
			}
		case c == '-' && s.i+1 < n && src[s.i+1] == '-':
			j := strings.IndexByte(src[s.i:], '\n')
			if j < 0 {
				j = n - s.i
			}
			s.i += j
			if len(s.buf) > 0 {
				s.put(src[start:s.i], start, false)
			}
		case c == '/' && s.i+1 < n && src[s.i+1] == '*':
			depth := 0
			for s.i < n {
				if src[s.i] == '/' && s.i+1 < n && src[s.i+1] == '*' {
					depth++
					s.i += 2
				} else if src[s.i] == '*' && s.i+1 < n && src[s.i+1] == '/' {
					depth--
					s.i += 2
					if depth == 0 {
						break
					}
				} else {
					s.i++
				}
			}
			s.put(src[start:s.i], start, false)
		case c == '\'':
			s.i = scanQuoted(src, s.i, '\'', !s.scs)
			s.put(src[start:s.i], start, true)
		case c == '"':
			s.i = scanQuoted(src, s.i, '"', false)
			s.put(src[start:s.i], start, true)
		case isIdentStart(c):
			j := s.i + 1
			for j < n && isIdentCont(src[j]) {
				j++
			}
			word := src[s.i:j]
			s.i = j
			if (word == "e" || word == "E") && s.i < n && src[s.i] == '\'' {
				s.i = scanQuoted(src, s.i, '\'', true)
			} else {
				s.word(word)
			}
			s.put(src[start:s.i], start, true)
		case c == '$':
			s.i = scanDollar(src, s.i)
			s.put(src[start:s.i], start, true)
		case c == ':':
			s.colon()
		case c == '(':
			s.i++
			s.paren++
			s.put("(", start, true)
		case c == ')':
			s.i++
			if s.paren > 0 {
				s.paren--
			}
			s.put(")", start, true)
		case c == ';':
			s.i++
			if s.paren > 0 || s.beginDepth > 0 {
				s.put(";", start, true)
				break
			}
			s.put(";", start, false)
			s.emit(s.i)
			s.skipCopyData()
		case c == '\\':
			s.command()
		default:
			s.i++
			s.put(src[start:s.i], start, true)
		}
	}
	if !s.quit {
		// psql sends what is left at end of file.
		text := strings.TrimRight(string(s.buf), "\r\n")
		s.buf = append(s.buf[:0], text...)
		s.emit(n)
	}
}

// scanQuoted returns the offset just past the closing quote of the literal opening at i.
func scanQuoted(src string, i int, q byte, esc bool) int {
	n := len(src)
	i++
	for i < n {
		c := src[i]
		if esc && c == '\\' {
			i += 2
			continue
		}
		if c == q {
			if i+1 < n && src[i+1] == q {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

// scanDollar handles $$...$$, $tag$...$tag$ and $1 parameters starting at i.
func scanDollar(src string, i int) int {
	n := len(src)
	j := i + 1
	if j < n && src[j] == '$' {
		return dollarBody(src, j+1, "$$")
	}
	if j < n && isIdentStart(src[j]) {
		k := j
		for k < n && (isIdentStart(src[k]) || (src[k] >= '0' && src[k] <= '9')) {
			k++
		}
		if k < n && src[k] == '$' {
			return dollarBody(src, k+1, src[i:k+1])
		}
		return k
	}
	for j < n && src[j] >= '0' && src[j] <= '9' {
		j++
	}
	return j
}

func dollarBody(src string, from int, tag string) int {
	k := strings.Index(src[from:], tag)
	if k < 0 {
		return len(src)
	}
	return from + k + len(tag)
}

func quoteLit(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }
func quoteIdent(v string) string {
	return `"` + strings.ReplaceAll(v, `"`, `""`) + `"`
}

// interpolate tries a psql variable reference at i (src[i] == ':').
// It returns the replacement, the new offset, whether a reference was recognised and whether it was resolved.
func (s *splitter) interpolate(i int) (rep string, next int, isRef, resolved bool) {
	src := s.src
	n := len(src)
	if i+1 >= n {
		return "", i, false, false
	}
	nc := src[i+1]
	switch {
	case nc == '\'' || nc == '"':
		j := i + 2
		for j < n && isVarChar(src[j]) {
			j++
		}
		if j == i+2 || j >= n || src[j] != nc {
			return "", i, false, false
		}
		name := src[i+2 : j]
		v, ok := s.vars[name]
		if !ok {
			return src[i : j+1], j + 1, true, false
		}
		if nc == '\'' {
			return quoteLit(v), j + 1, true, true
		}
		return quoteIdent(v), j + 1, true, true
	case isVarChar(nc):
		j := i + 1
		for j < n && isVarChar(src[j]) {
			j++
		}
		name := src[i+1 : j]
		v, ok := s.vars[name]
		if !ok {
			return src[i:j], j, isIdentStart(nc) && nc < 0x80, false
		}
		return v, j, true, true
	}
	return "", i, false, false
}

func (s *splitter) colon() {
	src := s.src
	start := s.i
	if s.i+1 < len(src) && src[s.i+1] == ':' {
		s.i += 2
		s.put("::", start, true)
		return
	}
	rep, next, isRef, resolved := s.interpolate(s.i)
	if !isRef && next == s.i {
		s.i++
		s.put(":", start, true)
		return
	}
	s.i = next
	if resolved {
		s.subst++
	} else if isRef {
		s.unresolved = append(s.unresolved, rep)
	}
	s.put(rep, start, true)
}

// command handles a backslash meta-command at s.i.
func (s *splitter) command() {
	src := s.src
	n := len(src)
	cmdStart := s.i
	s.i++
	if s.i < n && src[s.i] == ';' {
		// "\;" ends this statement but psql keeps sending the next one in the same query string.
		s.i++
		s.put(";", cmdStart, false)
		s.emit(s.i)
		return
	}
	j := s.i
	for j < n && !isSpace(src[j]) && src[j] != '\\' {
		j++
	}
	name := src[s.i:j]
	s.i = j
	// A command flush left on its own line leaves the buffer as it was.
	if cmdStart > 0 && src[cmdStart-1] == '\n' && len(s.buf) > 0 && s.buf[len(s.buf)-1] == '\n' {
		s.buf = s.buf[:len(s.buf)-1]
	}
	args := s.scanArgs(wholeLineCmds[name])
	switch name {
	case "if", "elif", "else", "endif":
		s.conditional(name, args)
		return
	}
	if !s.active() {
		return
	}
	switch {
	case name == "q" || name == "quit":
		s.quit = true
	case name == "r" || name == "reset":
		s.reset()
	case name == "set":
		if len(args) >= 1 {
			s.vars[args[0]] = strings.Join(args[1:], "")
		}
	case name == "unset" && len(args) >= 1:
		delete(s.vars, args[0])
	case name == "getenv" && len(args) >= 2:
		s.vars[args[0]] = "/pg/" + args[0]
	case sendCmds[name]:
		s.emit(s.i)
		s.skipCopyData()
	case name == "copy":
		if len(args) > 0 && reCopyCmd.MatchString(args[0]) {
			s.copyData++
			s.skipCopyData()
		}
	}
}

func (s *splitter) conditional(name string, args []string) {
	expr := strings.Join(args, " ")
	switch name {
	case "if":
		switch {
		case !s.active():
			s.conds = append(s.conds, cond{state: 3})
		case evalBool(expr):
			s.conds = append(s.conds, cond{state: 1})
		default:
			s.conds = append(s.conds, cond{state: 0})
		}
	case "elif":
		if len(s.conds) == 0 {
			return
		}
		c := &s.conds[len(s.conds)-1]
		switch c.state {
		case 1:
			c.state = 2
		case 0:
			if evalBool(expr) {
				c.state = 1
			}
		}
	case "else":
		if len(s.conds) == 0 {
			return
		}
		c := &s.conds[len(s.conds)-1]
		switch c.state {
		case 1:
			c.state = 2
		case 0:
			c.state = 1
		}
	case "endif":
		if len(s.conds) > 0 {
			s.conds = s.conds[:len(s.conds)-1]
		}
	}
}

// evalBool follows psql's \if: true/yes/on/1 are true; anything else, including an unresolved variable, is false.
func evalBool(e string) bool {
	e = strings.ToLower(strings.TrimSpace(e))
	switch e {
	case "t", "tr", "tru", "true", "y", "ye", "yes", "on", "1":
		return true
	}
	return false
}

// scanArgs reads the arguments of a command up to the end of the line or the next unquoted backslash.
func (s *splitter) scanArgs(whole bool) []string {
	src := s.src
	n := len(src)
	var args []string
	if whole {
		for s.i < n && (src[s.i] == ' ' || src[s.i] == '\t') {
			s.i++
		}
		j := strings.IndexByte(src[s.i:], '\n')
		if j < 0 {
			j = n - s.i
		}
		args = append(args, strings.TrimRight(src[s.i:s.i+j], "\r"))
		s.i += j
		return args
	}
	for {
		for s.i < n && (src[s.i] == ' ' || src[s.i] == '\t') {
			s.i++
		}
		if s.i >= n || src[s.i] == '\n' || src[s.i] == '\r' || src[s.i] == '\\' {
			return args
		}
		var a strings.Builder
		for s.i < n && !isSpace(src[s.i]) && src[s.i] != '\\' {
			c := src[s.i]
			switch c {
			case '\'':
				s.i++
				for s.i < n && src[s.i] != '\n' {
					d := src[s.i]
					if d == '\'' {
						if s.i+1 < n && src[s.i+1] == '\'' {
							a.WriteByte('\'')
							s.i += 2
							continue
						}
						s.i++
						break
					}
					if d == '\\' && s.i+1 < n {
						switch src[s.i+1] {
						case 'n':
							a.WriteByte('\n')
						case 't':
							a.WriteByte('\t')
						default:
							a.WriteByte(src[s.i+1])
						}
						s.i += 2
						continue
					}
					a.WriteByte(d)
					s.i++
				}
			case '"':
				k := s.i + 1
				for k < n && src[k] != '"' && src[k] != '\n' {
					k++
				}
				if k < n && src[k] == '"' {
					k++
				}
				a.WriteString(src[s.i:k])
				s.i = k
			case '`':
				k := s.i + 1
				for k < n && src[k] != '`' && src[k] != '\n' {
					k++
				}
				if k < n && src[k] == '`' {
					k++
				}
				s.i = k
			case ':':
				if s.i+1 < n && src[s.i+1] == ':' {
					a.WriteString("::")
					s.i += 2
					continue
				}
				rep, next, isRef, _ := s.interpolate(s.i)
				if !isRef && next == s.i {
					a.WriteByte(':')
					s.i++
					continue
				}
				a.WriteString(rep)
				s.i = next
			default:
				a.WriteByte(c)
				s.i++
			}
		}
		args = append(args, a.String())
	}
}

// word follows psql's tracking of BEGIN ... END blocks in CREATE [OR REPLACE] FUNCTION|PROCEDURE,
// where semicolons do not end the statement.
func (s *splitter) word(w string) {
	if s.identCount == 0 {
		s.ids = [4]byte{}
	}
	switch strings.ToLower(w) {
	case "create", "function", "procedure", "or", "replace":
		if s.identCount < len(s.ids) {
			s.ids[s.identCount] = strings.ToLower(w)[0]
		}
	}
	s.identCount++
	id := s.ids
	isFunc := id[0] == 'c' && (id[1] == 'f' || id[1] == 'p' || (id[1] == 'o' && id[2] == 'r' && (id[3] == 'f' || id[3] == 'p')))
	if !isFunc || s.paren != 0 {
		return
	}
	switch strings.ToLower(w) {
	case "begin":
		s.beginDepth++
	case "case":
		if s.beginDepth >= 1 {
			s.beginDepth++
		}
	case "end":
		if s.beginDepth > 0 {
			s.beginDepth--
		}
	}
}
