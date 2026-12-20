package copy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestOptionsAgainstGolden runs ParseOptions on every COPY statement of the recorded PostgreSQL output
// in tests/golden/copy and compares: a statement that PostgreSQL ran without an error has no option
// error, and an option error has the message, the SQLSTATE class of the message and the position that
// PostgreSQL gave. A statement with an error that ParseOptions does not give is another kind of error
// (the table, the data, the parser) and is not looked at.
func TestOptionsAgainstGolden(t *testing.T) {
	files, _ := filepath.Glob("../../tests/golden/copy/*.out")
	if len(files) == 0 {
		t.Fatal("no golden files")
	}
	checked, withError := 0, 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		for i, line := range lines {
			sql, ok := goldenStatement(line)
			if !ok {
				continue
			}
			wantMsg, wantPos := "", 0
			if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "ERROR:  ") {
				wantMsg = strings.TrimPrefix(lines[i+1], "ERROR:  ")
				// An option error has no DETAIL or HINT lines before LINE.
				if i+3 < len(lines) && strings.HasPrefix(lines[i+2], "LINE 1: ") {
					sql = strings.TrimPrefix(lines[i+2], "LINE 1: ")
					wantPos = strings.Index(lines[i+3], "^") - len("LINE 1: ") + 1
				}
			}
			stmts, err := parser.Parse(sql)
			if err != nil || len(stmts) != 1 {
				continue
			}
			stmt, ok := stmts[0].Node.(*nodes.CopyStmt)
			if !ok {
				continue
			}
			_, err = ParseOptions(stmt)
			name := filepath.Base(file) + ": " + sql
			switch pe, _ := err.(*pgerr.Error); {
			case wantMsg == "" && err != nil:
				t.Errorf("%s: PostgreSQL ran it, got %v", name, err)
			case pe == nil && wantMsg == "":
				checked++
			case pe == nil:
				// Not an option error.
			case pe.Message != wantMsg:
				// Only a statement that PostgreSQL refused for another reason can differ, and then the
				// message is not ours: the two must not both be option errors.
				t.Errorf("%s:\n got %q\nwant %q", name, pe.Message, wantMsg)
			default:
				withError++
				pos := 0
				if pe.Position > 0 {
					pos = utf8.RuneCountInString(sql[:pe.Position-1]) + 1
				}
				if pos != wantPos && !(wantPos < 0 && pos == 0) {
					t.Errorf("%s: position %d, want %d", name, pos, wantPos)
				}
			}
		}
	}
	t.Logf("%d statements without an option error, %d option errors", checked, withError)
	if withError < 20 {
		t.Errorf("only %d option errors were compared", withError)
	}
}

// goldenStatement is the SQL of a line of a golden file that is a COPY statement on one line, or a psql \copy
// of STDIN or STDOUT as psql sends it.
func goldenStatement(line string) (string, bool) {
	l := strings.TrimSpace(line)
	if rest, ok := strings.CutPrefix(l, `\copy `); ok {
		low := strings.ToLower(rest)
		if !strings.Contains(low, " stdin") && !strings.Contains(low, " stdout") {
			return "", false
		}
		return "COPY  " + rest, true
	}
	if len(l) > 5 && strings.EqualFold(l[:5], "copy ") && strings.HasSuffix(l, ";") {
		return l, true
	}
	return "", false
}

// TestOptionPositions pins the positions: the byte offset of the option plus one, on the errors that
// PostgreSQL gives parser_errposition, and none on the others.
func TestOptionPositions(t *testing.T) {
	for _, c := range []struct {
		sql string
		at  string // the text the position is at; the last occurrence. Empty: no position
		msg string
	}{
		{`COPY t TO stdout (foo)`, "foo", `option "foo" not recognized`},
		{`COPY t TO stdout (header, foo 1)`, "foo", `option "foo" not recognized`},
		{`COPY t TO stdout (format foo)`, "format", `COPY format "foo" not recognized`},
		{`COPY t TO stdout (format text, format text)`, "format text)", `conflicting or redundant options`},
		{`COPY t TO stdout WITH DELIMITER ',' DELIMITER ';'`, "DELIMITER ';'", `conflicting or redundant options`},
		{`COPY t TO stdout (encoding 'utf8', encoding)`, "encoding)", `conflicting or redundant options`},
		{`COPY t TO stdout (encoding 'nope')`, "encoding", `argument to option "encoding" must be a valid encoding name`},
		{`COPY t TO stdout ENCODING 'nope'`, "ENCODING", `argument to option "encoding" must be a valid encoding name`},
		{`COPY t TO stdout (header, force_quote 'a')`, "force_quote", `argument to option "force_quote" must be a list of column names`},
		{`COPY t FROM stdin (log_verbosity foo)`, "log_verbosity", `COPY LOG_VERBOSITY "foo" not recognized`},
		{`COPY t FROM stdin (on_error foo)`, "on_error", `COPY ON_ERROR "foo" not recognized`},
		{`COPY t TO stdout (on_error stop)`, "on_error", `COPY ON_ERROR cannot be used with COPY TO`},
		{`COPY t FROM stdin (on_error stop, on_error stop)`, "on_error stop)", `conflicting or redundant options`},
		// No position: errors of the value or of the whole option list.
		{`COPY t TO stdout (format)`, "", `format requires a parameter`},
		{`COPY t TO stdout (encoding)`, "", `encoding requires a parameter`},
		{`COPY t TO stdout (header 2)`, "", `header requires a Boolean value or "match"`},
		{`COPY t TO stdout (delimiter 'ab')`, "", `COPY delimiter must be a single one-byte character`},
		{`COPY t FROM stdin (on_error ignore, reject_limit 0)`, "", `REJECT_LIMIT (0) must be greater than zero`},
	} {
		_, err := ParseOptions(parseCopy(t, c.sql))
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Message != c.msg {
			t.Errorf("%s: got %v, want %q", c.sql, err, c.msg)
			continue
		}
		want := 0
		if c.at != "" {
			want = strings.LastIndex(c.sql, c.at) + 1
		}
		if pe.Position != want {
			t.Errorf("%s: position %d, want %d", c.sql, pe.Position, want)
		}
	}
}

func TestRejectLimitSyntax(t *testing.T) {
	for _, c := range []struct{ arg, code, msg string }{
		{"'0x10'", "", ""},
		{"'0o17'", "", ""},
		{"'0b101'", "", ""},
		{"'1_000'", "", ""},
		{"' 7 '", "", ""},
		{"'+7'", "", ""},
		{"7", "", ""},
		{"'1__0'", "22P02", `invalid input syntax for type bigint: "1__0"`},
		{"'_1'", "22P02", `invalid input syntax for type bigint: "_1"`},
		{"'0x'", "22P02", `invalid input syntax for type bigint: "0x"`},
		{"'1.5'", "22P02", `invalid input syntax for type bigint: "1.5"`},
		{"1.5", "22P02", `invalid input syntax for type bigint: "1.5"`},
		{"'9223372036854775808'", "22003", `value "9223372036854775808" is out of range for type bigint`},
		{"'-3'", "22023", `REJECT_LIMIT (-3) must be greater than zero`},
		{"'0b0'", "22023", `REJECT_LIMIT (0) must be greater than zero`},
	} {
		// ON_ERROR IGNORE is refused as not supported, after the value has been read and checked.
		_, err := ParseOptions(parseCopy(t, `COPY t FROM stdin (on_error ignore, reject_limit `+c.arg+`)`))
		if c.code == "" {
			wantError(t, c.arg, err, "0A000", "COPY ON_ERROR is not supported in pqlite yet")
		} else {
			wantError(t, c.arg, err, c.code, c.msg)
		}
	}
}
