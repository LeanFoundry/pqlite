package pgjson

import (
	"fmt"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// AppendEscaped is escape_json (json.c:1611): the string as a JSON string literal.
func AppendEscaped(b []byte, s string) []byte {
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\b':
			b = append(b, '\\', 'b')
		case '\f':
			b = append(b, '\\', 'f')
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		case '\t':
			b = append(b, '\\', 't')
		case '"':
			b = append(b, '\\', '"')
		case '\\':
			b = append(b, '\\', '\\')
		default:
			if c < ' ' {
				b = fmt.Appendf(b, "\\u%04x", c)
			} else {
				b = append(b, c)
			}
		}
	}
	return append(b, '"')
}

// Validate is json_in without the copy: nil if the text is a JSON document, else the error that json_in
// reports (22P02, or 22P05 for \u0000, which json_in does not reject, so never here).
func Validate(text string) error {
	return NewLex(text, false).Parse(nil)
}

// getState is GetState (jsonfuncs.c:75). A path name or index that PostgreSQL leaves NULL is absent here: names is
// nil, or idx is.
type getState struct {
	lex        *Lex
	normalize  bool
	npath      int
	names      []string
	idx        []int
	pathok     []bool
	cur        []int
	start      int // result_start, -1 for NULL
	result     string
	have       bool // tresult is not NULL
	nextScalar bool
}

// getWorker is get_worker (jsonfuncs.c:1103): the part of the document that the path names, with ok false for
// SQL NULL. Both names and idx have npath entries when they are not nil; an index that is math.MinInt32 never
// matches.
func getWorker(doc string, names []string, idx []int, npath int, normalize bool) (string, bool, error) {
	s := &getState{lex: NewLex(doc, true), normalize: normalize, npath: npath, names: names, idx: idx, start: -1,
		pathok: make([]bool, npath), cur: make([]int, npath)}
	if npath > 0 {
		s.pathok[0] = true
	}
	sem := &Sem{Scalar: s.scalar}
	if npath == 0 {
		sem.ObjectStart, sem.ObjectEnd, sem.ArrayStart, sem.ArrayEnd = s.objectStart, s.objectEnd, s.arrayStart, s.arrayEnd
	}
	if names != nil {
		sem.ObjectFieldStart, sem.ObjectFieldEnd = s.fieldStart, s.fieldEnd
	}
	if idx != nil {
		sem.ArrayStart, sem.ArrayElementStart, sem.ArrayElementEnd = s.arrayStart, s.elementStart, s.elementEnd
	}
	if err := s.lex.Parse(sem); err != nil {
		return "", false, err
	}
	return s.result, s.have, nil
}

func (s *getState) set(text string) { s.result, s.have = text, true }

// setSpan is cstring_to_text_with_len(start, prev_token_terminator - start).
func (s *getState) setSpan(start int) {
	s.set(s.lex.input[start:s.lex.prevTokenTerminator])
}

func (s *getState) objectStart() error {
	if s.lex.lexLevel == 0 && s.npath == 0 {
		s.start = s.lex.tokenStart
	}
	return nil
}

func (s *getState) objectEnd() error {
	if s.lex.lexLevel == 0 && s.npath == 0 {
		s.setSpan(s.start)
	}
	return nil
}

func (s *getState) arrayEnd() error { return s.objectEnd() }

// fieldMatches is the test that get_object_field_start and _end share.
func (s *getState) fieldMatches(fname string) bool {
	level := s.lex.lexLevel
	return level <= s.npath && s.pathok[level-1] && s.names != nil && s.names[level-1] == fname
}

func (s *getState) fieldStart(fname string, isnull bool) error {
	level := s.lex.lexLevel
	getNext := false
	if s.fieldMatches(fname) {
		if level < s.npath {
			s.pathok[level] = true
		} else {
			getNext = true
		}
	}
	if getNext {
		s.have, s.result, s.start = false, "", -1
		if s.normalize && s.lex.tokenType == TokString {
			s.nextScalar = true
		} else {
			s.start = s.lex.tokenStart
		}
	}
	return nil
}

func (s *getState) fieldEnd(fname string, isnull bool) error {
	level := s.lex.lexLevel
	getLast := false
	if s.fieldMatches(fname) {
		if level < s.npath {
			s.pathok[level] = false
		} else {
			getLast = true
		}
	}
	if getLast && s.start != -1 {
		if isnull && s.normalize {
			s.have, s.result = false, ""
		} else {
			s.setSpan(s.start)
		}
		s.start = -1
	}
	return nil
}

func (s *getState) arrayStart() error {
	level := s.lex.lexLevel
	if level < s.npath {
		s.cur[level] = -1
		// math.MinInt32 is reserved to represent an invalid subscript.
		if s.idx[level] < 0 && s.idx[level] != math.MinInt32 {
			n, err := s.lex.CountArrayElements()
			if err != nil {
				return err
			}
			if -s.idx[level] <= n {
				s.idx[level] += n
			}
		}
	} else if level == 0 && s.npath == 0 {
		s.start = s.lex.tokenStart
	}
	return nil
}

func (s *getState) elementMatches() bool {
	level := s.lex.lexLevel
	return level <= s.npath && s.pathok[level-1] && s.idx != nil && s.cur[level-1] == s.idx[level-1]
}

func (s *getState) elementStart(isnull bool) error {
	level := s.lex.lexLevel
	if level <= s.npath {
		s.cur[level-1]++
	}
	getNext := false
	if s.elementMatches() {
		if level < s.npath {
			s.pathok[level] = true
		} else {
			getNext = true
		}
	}
	if getNext {
		s.have, s.result, s.start = false, "", -1
		if s.normalize && s.lex.tokenType == TokString {
			s.nextScalar = true
		} else {
			s.start = s.lex.tokenStart
		}
	}
	return nil
}

func (s *getState) elementEnd(isnull bool) error {
	level := s.lex.lexLevel
	getLast := false
	if s.elementMatches() {
		if level < s.npath {
			s.pathok[level] = false
		} else {
			getLast = true
		}
	}
	if getLast && s.start != -1 {
		if isnull && s.normalize {
			s.have, s.result = false, ""
		} else {
			s.setSpan(s.start)
		}
		s.start = -1
	}
	return nil
}

func (s *getState) scalar(token string, tokentype TokenType) error {
	if s.lex.lexLevel == 0 && s.npath == 0 {
		switch {
		case s.normalize && tokentype == TokString:
			s.nextScalar = true
		case s.normalize && tokentype == TokNull:
			s.have, s.result = false, ""
		default:
			// Whitespace after the scalar token is dropped, but not whitespace before it.
			s.setSpan(0)
		}
	}
	if s.nextScalar {
		s.set(token)
		s.nextScalar = false
	}
	return nil
}

// ObjectField is json_object_field and json_object_field_text (the -> and ->> operators with a text
// right side, jsonfuncs.c:846, :884). ok is false for SQL NULL.
func ObjectField(doc, key string, asText bool) (string, bool, error) {
	return getWorker(doc, []string{key}, nil, 1, asText)
}

// ArrayElement is json_array_element and json_array_element_text (-> and ->> with an integer, jsonfuncs.c:922,
// :965).
func ArrayElement(doc string, element int32, asText bool) (string, bool, error) {
	return getWorker(doc, nil, []int{int(element)}, 1, asText)
}

// ExtractPath is json_extract_path and json_extract_path_text (#> and #>>, get_path_all, jsonfuncs.c:1024)
// for a path without NULL elements.
func ExtractPath(doc string, path []string, asText bool) (string, bool, error) {
	idx := make([]int, len(path))
	for i, p := range path {
		// Convert anything in the path that can be an integer; the others never match.
		idx[i] = math.MinInt32
		if p != "" {
			if v, ok := strtoint(p); ok {
				idx[i] = v
			}
		}
	}
	return getWorker(doc, path, idx, len(path), asText)
}

// PathIndex is the test that get_path_all (jsonfuncs.c:1024, jsonb_get_element) makes of a path element that is
// used as an array index: whether it is an integer that fits an int.
func PathIndex(s string) (int, bool) { return strtoint(s) }

// strtoint is strtoint(s, &end, 10) with the test that get_path_all makes: the whole string is a number that
// fits an int. Like strtol it skips leading white space and takes a sign.
func strtoint(s string) (int, bool) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] >= '\t' && s[i] <= '\r') {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	start := i
	var v int64
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		v = v*10 + int64(s[i]-'0')
		if v > math.MaxInt32+1 {
			return 0, false
		}
		i++
	}
	if i == start || i != len(s) {
		return 0, false
	}
	if neg {
		v = -v
	}
	if v < math.MinInt32 || v > math.MaxInt32 {
		return 0, false
	}
	return int(v), true
}

// ArrayLength is json_array_length (jsonfuncs.c:1852).
func ArrayLength(doc string) (int64, error) {
	lex := NewLex(doc, false)
	var count int64
	err := lex.Parse(&Sem{
		ObjectStart: func() error {
			if lex.lexLevel == 0 {
				return pgerr.New(pgerr.InvalidParameterValue, "cannot get array length of a non-array")
			}
			return nil
		},
		Scalar: func(string, TokenType) error {
			if lex.lexLevel == 0 {
				return pgerr.New(pgerr.InvalidParameterValue, "cannot get array length of a scalar")
			}
			return nil
		},
		ArrayElementStart: func(bool) error {
			if lex.lexLevel == 1 {
				count++
			}
			return nil
		},
	})
	return count, err
}

// StripNulls is json_strip_nulls (jsonfuncs.c:4534): the document without the object fields that are null, and
// with stripInArrays without the null array elements.
func StripNulls(doc string, stripInArrays bool) (string, error) {
	lex := NewLex(doc, true)
	var out []byte
	skipNull := false
	err := lex.Parse(&Sem{
		ObjectStart: func() error { out = append(out, '{'); return nil },
		ObjectEnd:   func() error { out = append(out, '}'); return nil },
		ArrayStart:  func() error { out = append(out, '['); return nil },
		ArrayEnd:    func() error { out = append(out, ']'); return nil },
		ObjectFieldStart: func(fname string, isnull bool) error {
			if isnull {
				// The next thing is the scalar null: skip it there.
				skipNull = true
				return nil
			}
			if out[len(out)-1] != '{' {
				out = append(out, ',')
			}
			// The escaped name is gone, so it is escaped again.
			out = AppendEscaped(out, fname)
			out = append(out, ':')
			return nil
		},
		ArrayElementStart: func(isnull bool) error {
			if isnull && stripInArrays {
				skipNull = true
				return nil
			}
			if len(out) > 0 && out[len(out)-1] != '[' {
				out = append(out, ',')
			}
			return nil
		},
		Scalar: func(token string, tokentype TokenType) error {
			if skipNull {
				skipNull = false
				return nil
			}
			if tokentype == TokString {
				out = AppendEscaped(out, token)
			} else {
				out = append(out, token...)
			}
			return nil
		},
	})
	return string(out), err
}

// TypeOf is json_typeof (json.c:1883).
func TypeOf(doc string) (string, error) {
	t, err := FirstToken(doc)
	if err != nil {
		return "", err
	}
	switch t {
	case TokObjectStart:
		return "object", nil
	case TokArrayStart:
		return "array", nil
	case TokString:
		return "string", nil
	case TokNumber:
		return "number", nil
	case TokTrue, TokFalse:
		return "boolean", nil
	case TokNull:
		return "null", nil
	}
	return "", pgerr.New(pgerr.InternalError, "unexpected json token: %d", int(t))
}
