// Package initsql runs the SQL files that initdb of PostgreSQL 18.7 feeds to the standalone backend:
// system_functions.sql, system_views.sql and information_schema.sql. A statement that pqlite cannot
// run yet is skipped and listed, so that the list is the work still to do.
package initsql

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/session"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// chunk is one command of the standalone backend: its text, the offset in it of its first token
// (after space and comments) and the line of src that token is on.
type chunk struct {
	text string
	tok  int
	line int
}

// split cuts src as InteractiveBackend does in -j mode (postgres.c:252-270): a command ends at a
// newline that follows a ";\n", and the rest of src is the last command. The rule is textual: it
// does not know quotes or comments. A chunk of nothing but space and comments is an empty query and
// is left out, but not one that ends in an unterminated comment, which is an error. The text of a chunk has its surrounding space trimmed.
func split(src string) []chunk {
	var out []chunk
	line := 1
	for src != "" {
		n := len(src)
		if i := strings.Index(src, ";\n\n"); i >= 0 {
			n = i + 3
		}
		text := src[:n]
		src = src[n:]
		if tok := skipSpace(text); tok < len(text) {
			lead := len(text) - len(strings.TrimLeft(text, " \t\n\r\f\v"))
			out = append(out, chunk{strings.TrimSpace(text), tok - lead, line + strings.Count(text[:tok], "\n")})
		}
		line += strings.Count(text, "\n")
	}
	return out
}

// skipSpace returns the offset of the first token of s after space and comments (/* */ nests, as in
// PostgreSQL), or len(s) if there is none. An unterminated /* comment counts as a token.
func skipSpace(s string) int {
	i := 0
	for i < len(s) {
		switch {
		case strings.IndexByte(" \t\n\r\f\v", s[i]) >= 0:
			i++
		case strings.HasPrefix(s[i:], "--"):
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				return len(s)
			}
		case strings.HasPrefix(s[i:], "/*"):
			start, depth := i, 1
			i += 2
			for i < len(s) && depth > 0 {
				switch {
				case strings.HasPrefix(s[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(s[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth > 0 {
				return start // unterminated: the parser reports it
			}
		default:
			return i
		}
	}
	return len(s)
}

// Split returns the statements of src as initdb feeds them to the standalone backend, see split.
func Split(src string) []string {
	var out []string
	for _, c := range split(src) {
		out = append(out, c.text)
	}
	return out
}

// Skip is a statement that failed: the file, the line its first token is on, its first 60
// characters with each run of space made one space (First), and the SQLSTATE of its error.
type Skip struct {
	File  string
	Line  int
	First string
	Code  string
}

// String is the line of tests/initdb/skipped.txt for the statement: the fields separated by tabs.
func (s Skip) String() string { return fmt.Sprintf("%s\t%d\t%s\t%s", s.File, s.Line, s.Code, s.First) }

type discard struct{}

func (discard) RowDescription([]wire.Column) {}
func (discard) DataRow([][]byte) error       { return nil }
func (discard) Complete(string)              {}
func (discard) Empty()                       {}
func (discard) Notice(*pgerr.Error)          {}

// first returns the first 60 characters of a statement, each run of space made one space, without
// a space at the end.
func first(stmt string) string {
	f := []rune(strings.Join(strings.Fields(stmt), " "))
	if len(f) > 60 {
		f = f[:60]
	}
	return strings.TrimRight(string(f), " ")
}

// fatal reports whether an error says something about the database or the process rather than the
// statement: no resources (class 53), an operator's cancel or shutdown (class 57), a system or I/O
// error (58000, 58030), a corrupt database or index (XX001, XX002) or a lock that could not be had
// (55P03). The other class 58 codes are about a file the statement named.
func fatal(code string) bool {
	switch {
	case strings.HasPrefix(code, "53"), strings.HasPrefix(code, "57"):
		return true
	}
	switch code {
	case pgerr.SystemError, pgerr.IoError, pgerr.LockNotAvailable, pgerr.DataCorrupted, pgerr.IndexCorrupted:
		return true
	}
	return false
}

// Run runs the statements of src, one query string each, through s: one implicit transaction per
// statement, as the standalone backend does, which also gives total, the number of statements. A
// statement that fails is recorded in skipped under the file name and the run goes on. Any other
// error, see fatal, ends the run and is returned with the statements skipped before it.
//
// initdb's backend runs with exit_on_error and ends at the first error. Run goes on, except after
// a failed statement that has a SET in it: that SET is undone with the statement, so the rest would
// run with another search_path, and initdb's statements would land in the wrong schema. Run then
// skips the remaining statements of src without running them, with the Code "-". name is only the
// name given in the Skips.
func Run(ctx context.Context, s *session.Session, name, src string) (skipped []Skip, total int, err error) {
	chunks := split(src)
	for i, c := range chunks {
		err := s.Simple(ctx, c.text, discard{})
		if err == nil {
			continue
		}
		var pe *pgerr.Error
		if !errors.As(err, &pe) || ctx.Err() != nil || fatal(pe.Code) {
			return skipped, len(chunks), fmt.Errorf("%s line %d: %w", name, c.line, err)
		}
		skipped = append(skipped, Skip{File: name, Line: c.line, First: first(c.text[c.tok:]), Code: pe.Code})
		if hasSet(c.text) {
			for _, c := range chunks[i+1:] {
				skipped = append(skipped, Skip{File: name, Line: c.line, First: first(c.text[c.tok:]), Code: "-"})
			}
			break
		}
	}
	return skipped, len(chunks), nil
}

// hasSet reports whether a statement of the query string is a SET or RESET of a setting.
func hasSet(sql string) bool {
	stmts, err := parser.Parse(sql)
	if err != nil {
		return false
	}
	for _, st := range stmts {
		if _, ok := st.Node.(*nodes.VariableSetStmt); ok {
			return true
		}
	}
	return false
}
