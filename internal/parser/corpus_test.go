package parser

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the testdata/*.golden files from the current results")

const (
	regressDir    = "../../tests/regress/pg18"
	failuresPath  = "testdata/failures.golden"
	syntaxPath    = "testdata/syntax.golden"
	corpusTotal   = 51423 // statements in the 235 scheduled files (spike S7)
	corpusParsed  = 51084 // statements that must keep parsing (99.34%)
	syntaxTotal   = 129   // statements whose expected output is a syntax error, all files (spike S7)
	errorsSyntax  = 41    // the same, in errors.sql, where message and position must all match (spike S7)
	panicSQLState = "XX000"
)

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}

func scheduleFiles(t *testing.T) []string {
	var names []string
	for _, l := range readLines(t, filepath.Join(regressDir, "parallel_schedule")) {
		if rest, ok := strings.CutPrefix(l, "test:"); ok {
			names = append(names, strings.Fields(rest)...)
		}
	}
	return names
}

// expectSyntax is PostgreSQL's syntax-error answer for one statement, read from the expected output.
type expectSyntax struct {
	msg   string // "syntax error at or near ..."
	block string // "LINE n: ..." and caret line
	pos   int    // character position, when PostgreSQL gave it as " at character n" (\set VERBOSITY terse) instead of a block
}

var reAtCharacter = regexp.MustCompile(` at character (\d+)$`)

// alignSyntax finds each statement's echo in the expected output and returns the syntax errors
// that follow, keyed by statement index.
func alignSyntax(stmts []scriptStmt, src, out []string) map[int]expectSyntax {
	res := map[int]expectSyntax{}
	p, prevEnd := 0, 0
	for k, st := range stmts {
		if st.StartLine <= prevEnd {
			continue
		}
		prevEnd = st.EndLine
		span := src[st.StartLine-1 : st.EndLine]
		at := -1
		for i := p; i+len(span) <= len(out); i++ {
			if out[i] != span[0] {
				continue
			}
			match := true
			for j := 1; j < len(span); j++ {
				if out[i+j] != span[j] {
					match = false
					break
				}
			}
			if match {
				at = i
				break
			}
		}
		if at < 0 {
			continue
		}
		e := at + len(span)
		p = e
		if e >= len(out) || !strings.HasPrefix(out[e], "ERROR:  syntax error at ") {
			continue
		}
		if e+3 < len(out) && (strings.HasPrefix(out[e+3], "QUERY:") || strings.HasPrefix(out[e+3], "CONTEXT:")) {
			continue
		}
		x := expectSyntax{msg: strings.TrimPrefix(out[e], "ERROR:  ")}
		if m := reAtCharacter.FindStringSubmatch(x.msg); m != nil {
			x.msg = strings.TrimSuffix(x.msg, m[0])
			x.pos, _ = strconv.Atoi(m[1])
		}
		if e+2 < len(out) && strings.HasPrefix(out[e+1], "LINE ") {
			x.block = strings.TrimRight(out[e+1], " ") + "\n" + strings.TrimRight(out[e+2], " ")
		}
		res[k] = x
	}
	return res
}

// renderPos reproduces libpq's reportErrorPosition for a single-byte-width display (loc is 1-based, in characters).
func renderPos(query string, loc int) string {
	rs := []rune(query)
	loc--
	if loc < 0 {
		return ""
	}
	locLine, ibeg, iend := 1, 0, -1
	cno := 0
	for ; cno < len(rs); cno++ {
		ch := rs[cno]
		if ch == '\r' || ch == '\n' {
			if cno < loc {
				if ch == '\r' || cno == 0 || rs[cno-1] != '\r' {
					locLine++
				}
				ibeg = cno + 1
			} else {
				iend = cno
				break
			}
		}
	}
	if iend < 0 {
		iend = cno
	}
	if loc > cno {
		return ""
	}
	begTrunc, endTrunc := false, false
	if iend-ibeg > 60 {
		for iend-ibeg > 60 && iend-loc > 10 {
			iend--
			endTrunc = true
		}
		for iend-ibeg > 60 {
			ibeg++
			begTrunc = true
		}
	}
	var sb strings.Builder
	sb.WriteString("LINE " + strconv.Itoa(locLine) + ": ")
	if begTrunc {
		sb.WriteString("...")
	}
	prefix := sb.Len()
	sb.WriteString(strings.ReplaceAll(string(rs[ibeg:iend]), "\t", " "))
	if endTrunc {
		sb.WriteString("...")
	}
	return strings.TrimRight(sb.String(), " ") + "\n" + strings.Repeat(" ", prefix+loc-ibeg) + "^"
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

// entry is one line of a golden file: a key that is compared and detail text for the reader.
type entry struct{ key, detail string }

// parse returns the *Error of a psql-script parse and false, or nil and true when the statement parsed.
func parse(t *testing.T, sql string) (*Error, bool) {
	t.Helper()
	_, err := parseSQL(sql, true)
	if err == nil {
		return nil, true
	}
	e, ok := err.(*Error)
	if !ok {
		t.Fatalf("Parse returned %T, want *Error", err)
	}
	return e, false
}

func TestCorpus(t *testing.T) {
	var total int
	var failures, mismatches []entry
	var syntax, syntaxMatched, errorsTotal, errorsMatched int
	for _, name := range scheduleFiles(t) {
		b, err := os.ReadFile(filepath.Join(regressDir, "sql", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		stmts := splitFile(name, src)
		for _, st := range stmts {
			total++
			if e, ok := parse(t, st.Text); !ok {
				key := fmt.Sprintf("%s:%d", name, st.StartLine)
				failures = append(failures, entry{key, oneLine(e.Message, 80) + "\t" + oneLine(st.Text, 200)})
				if e.Code == panicSQLState {
					t.Errorf("%s: parser panic: %s", key, e.Message)
				}
			}
		}
		exp := alignSyntax(stmts, strings.Split(src, "\n"), readLines(t, filepath.Join(regressDir, "expected", name+".out")))
		var idx []int
		for k := range exp {
			idx = append(idx, k)
		}
		sort.Ints(idx)
		for _, k := range idx {
			st, want := stmts[k], exp[k]
			syntax++
			if name == "errors" {
				errorsTotal++
			}
			kind, got := compareSyntax(t, st.Text, want)
			if kind == "" {
				syntaxMatched++
				if name == "errors" {
					errorsMatched++
				}
				continue
			}
			mismatches = append(mismatches, entry{fmt.Sprintf("%s:%d %s", name, st.StartLine, kind),
				"want " + oneLine(want.msg+" "+strings.ReplaceAll(want.block, "\n", "\\n"), 200) + " | got " + oneLine(got, 200) +
					" | " + oneLine(st.Text, 100)})
		}
	}

	parsed := total - len(failures)
	t.Logf("parsed %d of %d statements (%.2f%%), %d failed", parsed, total, 100*float64(parsed)/float64(total), len(failures))
	t.Logf("syntax errors expected by PostgreSQL: %d, identical message and position: %d (errors.sql: %d of %d)",
		syntax, syntaxMatched, errorsMatched, errorsTotal)
	if total != corpusTotal {
		t.Errorf("split %d statements, want %d", total, corpusTotal)
	}
	if parsed < corpusParsed {
		t.Errorf("parsed %d statements, want at least %d", parsed, corpusParsed)
	}
	if syntax != syntaxTotal {
		t.Errorf("%d statements expect a syntax error, want %d", syntax, syntaxTotal)
	}
	if errorsTotal != errorsSyntax || errorsMatched != errorsSyntax {
		t.Errorf("errors.sql: %d of %d syntax errors identical, want %d of %d", errorsMatched, errorsTotal, errorsSyntax, errorsSyntax)
	}
	checkGolden(t, failuresPath, "stopped parsing", "now parse", failures)
	checkGolden(t, syntaxPath, "stopped matching PostgreSQL's syntax error", "changed syntax-error result", mismatches)
}

// compareSyntax compares what Parse says about a statement with PostgreSQL's syntax error: the same
// message and the same position, shown as PostgreSQL's LINE/caret block (under \set VERBOSITY terse
// PostgreSQL gives the character position in the message instead). It returns "" on a match, otherwise
// the kind of mismatch and what Parse answered.
func compareSyntax(t *testing.T, sql string, want expectSyntax) (kind, got string) {
	t.Helper()
	e, ok := parse(t, sql)
	switch {
	case ok:
		return "accepted", "no error"
	case e.Message != want.msg:
		return "message", fmt.Sprintf("%s (%s)", e.Message, e.Code)
	case want.pos != 0 && e.Pos != want.pos:
		return "position", fmt.Sprintf("%s at character %d", e.Message, e.Pos)
	case want.block != "" && renderPos(sql, e.Pos) != want.block:
		return "position", fmt.Sprintf("%s at %d: %s", e.Message, e.Pos, strings.ReplaceAll(renderPos(sql, e.Pos), "\n", "\\n"))
	}
	return "", ""
}

// checkGolden compares entries with the golden file, one line per entry (key, TAB, detail). Only the
// keys are compared, as a multiset, so a changed detail does not fail the test. Entries missing
// from the file are reported as worse, entries only in the file as better; -update rewrites the file.
func checkGolden(t *testing.T, path, worse, better string, entries []entry) {
	t.Helper()
	var sb strings.Builder
	for _, e := range entries {
		sb.WriteString(e.key + "\t" + e.detail + "\n")
	}
	if *update {
		if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	want := map[string]int{}
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l != "" {
			want[strings.SplitN(l, "\t", 2)[0]]++
		}
	}
	var gone []string
	for _, e := range entries {
		if want[e.key] > 0 {
			want[e.key]--
		} else {
			gone = append(gone, e.key+"\t"+e.detail)
		}
	}
	var fixed []string
	for k, n := range want {
		for ; n > 0; n-- {
			fixed = append(fixed, k)
		}
	}
	sort.Strings(fixed)
	if len(gone) > 0 {
		t.Errorf("%d statements %s (not in %s):\n%s", len(gone), worse, path, strings.Join(gone, "\n"))
	}
	if len(fixed) > 0 {
		t.Errorf("%d statements %s (only in %s); run go test ./internal/parser -update to regenerate it:\n%s",
			len(fixed), better, path, strings.Join(fixed, "\n"))
	}
}
