package main

import (
	"fmt"
	"os"
	"strings"
)

// datRow is one hash of a .dat file: its fields by name, and the line on which it ends (the line
// Catalog.pm's $. reports in its error messages).
type datRow struct {
	fields map[string]string
	line   int
}

// parseData reads a .dat file: a Perl array of hashes whose keys are barewords and whose values
// are single-quoted strings. Catalog.pm::ParseData evaluates each hash with Perl; this reads the
// subset that the files use, and fails on anything else.
func parseData(path string) ([]*datRow, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := &datParser{src: string(b), line: 1, path: path}
	return p.parse()
}

type datParser struct {
	src  string
	pos  int
	line int
	path string
}

func (p *datParser) errorf(format string, args ...any) error {
	return fmt.Errorf("%s: line %d: %s", p.path, p.line, fmt.Sprintf(format, args...))
}

// skip passes whitespace and # comments.
func (p *datParser) skip() {
	for p.pos < len(p.src) {
		switch c := p.src[p.pos]; {
		case c == '\n':
			p.line++
			p.pos++
		case c == ' ' || c == '\t' || c == '\r':
			p.pos++
		case c == '#':
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		default:
			return
		}
	}
}

func (p *datParser) peek() byte {
	p.skip()
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *datParser) parse() ([]*datRow, error) {
	if p.peek() != '[' {
		return nil, p.errorf("expected [")
	}
	p.pos++
	var rows []*datRow
	for {
		switch p.peek() {
		case ']':
			p.pos++
			if p.peek() == ';' {
				p.pos++
			}
			if p.peek() != 0 {
				return nil, p.errorf("data after the closing ]")
			}
			return rows, nil
		case '{':
			row, err := p.hash()
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		case ',':
			p.pos++
		default:
			return nil, p.errorf("unexpected %q", p.peek())
		}
	}
}

func (p *datParser) hash() (*datRow, error) {
	p.pos++ // {
	row := &datRow{fields: map[string]string{}}
	for {
		switch p.peek() {
		case '}':
			p.pos++
			row.line = p.line
			return row, nil
		case ',':
			p.pos++
			continue
		case 0:
			return nil, p.errorf("file ends within Perl hash")
		}
		key, err := p.word()
		if err != nil {
			return nil, err
		}
		if p.peek() != '=' || !strings.HasPrefix(p.src[p.pos:], "=>") {
			return nil, p.errorf("expected => after %s", key)
		}
		p.pos += 2
		var val string
		if p.peek() == '\'' {
			val, err = p.quoted()
		} else {
			val, err = p.word()
		}
		if err != nil {
			return nil, err
		}
		row.fields[key] = val
	}
}

// word reads a bareword or number.
func (p *datParser) word() (string, error) {
	p.skip()
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			p.pos++
			continue
		}
		break
	}
	if p.pos == start {
		return "", p.errorf("expected a word, found %q", p.peek())
	}
	return p.src[start:p.pos], nil
}

// quoted reads a Perl single-quoted string: \\ and \' are escapes, any other backslash is kept.
func (p *datParser) quoted() (string, error) {
	p.pos++ // '
	var sb strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '\\' && p.pos+1 < len(p.src) && (p.src[p.pos+1] == '\\' || p.src[p.pos+1] == '\''):
			sb.WriteByte(p.src[p.pos+1])
			p.pos += 2
			continue
		case c == '\'':
			p.pos++
			return sb.String(), nil
		case c == '\n':
			p.line++
		}
		sb.WriteByte(c)
		p.pos++
	}
	return "", p.errorf("string is not terminated")
}
