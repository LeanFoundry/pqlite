package pgjsonpath

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// pgCase is one input with what PostgreSQL 18.7 answers: the text of jsonpath_out, or the error of jsonpath_in.
type pgCase struct {
	in, out, code, msg, detail string
	hard                       bool // the error is raised by pg_input_is_valid too
}

// stmtRe is a statement of the regression files that casts a literal to jsonpath.
var stmtRe = regexp.MustCompile(`^(?i:select) '((?:[^']|'')*)'::jsonpath(?: as \w+)?;`)

// regressCases reads the statements of a regression test (src/test/regress/sql/jsonpath*.sql) that cast one literal to
// jsonpath, with the outcome that its expected file (18.7) shows: the value, or the ERROR and its DETAIL.
func regressCases(t *testing.T, file string) []pgCase {
	t.Helper()
	raw, err := os.ReadFile("../../tests/regress/pg18/expected/" + file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	isStmt := func(l string) bool { return strings.HasPrefix(l, "select ") || strings.HasPrefix(l, "SELECT ") }
	var cases []pgCase
	for i := 0; i < len(lines); i++ {
		m := stmtRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		c := pgCase{in: strings.ReplaceAll(m[1], "''", "'")}
		switch {
		case strings.HasPrefix(lines[i+1], "ERROR:  "):
			c.code = "error"
			c.msg = strings.TrimPrefix(lines[i+1], "ERROR:  ")
			for j := i + 2; j < len(lines) && !isStmt(lines[j]); j++ {
				if d, ok := strings.CutPrefix(lines[j], "DETAIL:  "); ok {
					c.detail = d
				}
			}
		default:
			// header, ruler, value
			c.out = strings.TrimRight(strings.TrimPrefix(lines[i+3], " "), " ")
		}
		cases = append(cases, c)
	}
	return cases
}

func checkCase(t *testing.T, c pgCase) {
	t.Helper()
	p, err := Parse(c.in)
	if c.code == "" {
		if err != nil {
			t.Errorf("%q: error %v, want %q", c.in, err, c.out)
			return
		}
		if got := p.String(); got != c.out {
			t.Errorf("%q: got %q, want %q", c.in, got, c.out)
		}
		// The output is a jsonpath, and prints as itself.
		if again, err := Parse(c.out); err != nil || again.String() != c.out {
			t.Errorf("%q: output %q does not round-trip: %v", c.in, c.out, err)
		}
		return
	}
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Errorf("%q: got %v (%T), want the error %q", c.in, p, err, c.msg)
		return
	}
	if pe.Message != c.msg || pe.Detail != c.detail || (c.code != "error" && pe.Code != c.code) {
		t.Errorf("%q: got %s %q DETAIL %q, want %s %q DETAIL %q", c.in, pe.Code, pe.Message, pe.Detail, c.code, c.msg, c.detail)
	}
}

// TestRegressInput: every jsonpath literal of the regression tests jsonpath and jsonpath_encoding gives the
// value or the error of expected/jsonpath.out and expected/jsonpath_encoding.out.
func TestRegressInput(t *testing.T) {
	var n int
	for _, f := range []string{"jsonpath.out", "jsonpath_encoding.out"} {
		for _, c := range regressCases(t, f) {
			n++
			checkCase(t, c)
		}
	}
	if n < 250 {
		t.Errorf("only %d cases read from the expected files", n)
	}
}

// TestPgCases: the inputs of testdata/pg_cases.jsonl, recorded on PostgreSQL 18.7 with
//
//	probe(x) = x::jsonpath::text, or sqlstate, message and DETAIL of the error, and pg_input_is_valid(x, 'jsonpath')
//
// (valid is "error" where pg_input_is_valid raises the error, as for the errors of numeric_in).
// They cover where the scanner ends a token (the text after "at or near" is that of the rule that returned the
// token), escapes, comments, keywords and the parenthesization of the output.
func TestPgCases(t *testing.T) {
	f, err := os.Open("testdata/pg_cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	n := 0
	for sc.Scan() {
		var r struct {
			In, Out, Code, Msg, Detail, Valid string
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n++
		c := pgCase{in: r.In, out: r.Out, code: r.Code, msg: r.Msg, detail: r.Detail, hard: r.Valid == "error"}
		checkCase(t, c)
		_, err := Parse(r.In)
		var pe *pgerr.Error
		if err != nil {
			pe = err.(*pgerr.Error)
		}
		switch {
		case err == nil && r.Valid != "true":
			t.Errorf("%q: accepted, pg_input_is_valid says %s", r.In, r.Valid)
		case err != nil && pe.Soft() == c.hard:
			t.Errorf("%q: Soft() = %v for the error %q, but pg_input_is_valid says %s", r.In, pe.Soft(), pe.Message, r.Valid)
		}
	}
	if n < 400 {
		t.Errorf("only %d cases", n)
	}
}
