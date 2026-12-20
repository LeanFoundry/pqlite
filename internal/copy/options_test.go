package copy

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

func parseCopy(t *testing.T, sql string) *nodes.CopyStmt {
	t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil {
		t.Fatalf("parse %q: %v", sql, err)
	}
	stmt, ok := stmts[0].Node.(*nodes.CopyStmt)
	if !ok {
		t.Fatalf("%q is a %T, not a COPY", sql, stmts[0].Node)
	}
	return stmt
}

// wantError checks that err is a *pgerr.Error with the SQLSTATE and message.
func wantError(t *testing.T, what string, err error, code, msg string) {
	t.Helper()
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Errorf("%s: got %v (%T), want %s %q", what, err, err, code, msg)
		return
	}
	if pe.Code != code || pe.Message != msg {
		t.Errorf("%s: got %s %q, want %s %q", what, pe.Code, pe.Message, code, msg)
	}
}

// TestOptionErrors pins the errors of ProcessCopyOptions (copy.c:537-970), in the order it raises them.
func TestOptionErrors(t *testing.T) {
	for _, c := range []struct{ sql, code, msg string }{
		// Unknown and repeated options.
		{`COPY t TO stdout (foo)`, "42601", `option "foo" not recognized`},
		{`COPY t TO stdout (format text, format text)`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (delimiter ',', delimiter ',')`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (null 'a', null 'a')`, "42601", `conflicting or redundant options`},
		{`COPY t FROM stdin (freeze, freeze)`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (header, header)`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (encoding 'utf8', encoding)`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (encoding 'utf8', encoding 'unicode')`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (quote 'a', quote 'b')`, "42601", `conflicting or redundant options`},
		{`COPY t FROM stdin (on_error stop, on_error stop)`, "42601", `conflicting or redundant options`},
		{`COPY t TO stdout (format xml)`, "22023", `COPY format "xml" not recognized`},
		{`COPY t TO stdout (delimiter)`, "42601", `delimiter requires a parameter`},
		{`COPY t TO stdout (freeze maybe)`, "42601", `freeze requires a Boolean value`},
		{`COPY t TO stdout (freeze 2)`, "42601", `freeze requires a Boolean value`},
		{`COPY t TO stdout (header 2)`, "42601", `header requires a Boolean value or "match"`},
		{`COPY t TO stdout (header maybe)`, "42601", `header requires a Boolean value or "match"`},
		{`COPY t TO stdout (header match)`, "0A000", `cannot use "match" with HEADER in COPY TO`},
		{`COPY t TO stdout (encoding 'nope')`, "22023", `argument to option "encoding" must be a valid encoding name`},
		{`COPY t TO stdout (force_quote 'a')`, "22023", `argument to option "force_quote" must be a list of column names`},
		{`COPY t TO stdout (force_null)`, "22023", `argument to option "force_null" must be a list of column names`},
		{`COPY t FROM stdin (on_error foo)`, "22023", `COPY ON_ERROR "foo" not recognized`},
		{`COPY t TO stdout (on_error stop)`, "22023", `COPY ON_ERROR cannot be used with COPY TO`},
		{`COPY t FROM stdin (log_verbosity foo)`, "22023", `COPY LOG_VERBOSITY "foo" not recognized`},
		{`COPY t FROM stdin (on_error ignore, reject_limit)`, "42601", `reject_limit requires a numeric value`},
		{`COPY t FROM stdin (on_error ignore, reject_limit 0)`, "22023", `REJECT_LIMIT (0) must be greater than zero`},
		{`COPY t FROM stdin (on_error ignore, reject_limit 'x')`, "22P02", `invalid input syntax for type bigint: "x"`},
		{`COPY t FROM stdin (on_error ignore, reject_limit 99999999999999999999)`, "22003", `value "99999999999999999999" is out of range for type bigint`},

		// After the defaults are set.
		{`COPY BINARY t FROM stdin DELIMITER ','`, "42601", `cannot specify DELIMITER in BINARY mode`},
		{`COPY BINARY t FROM stdin (null 'x')`, "42601", `cannot specify NULL in BINARY mode`},
		{`COPY BINARY t FROM stdin (default 'x')`, "42601", `cannot specify DEFAULT in BINARY mode`},
		{`COPY t TO stdout (delimiter 'ab')`, "0A000", `COPY delimiter must be a single one-byte character`},
		{`COPY t TO stdout (delimiter '')`, "0A000", `COPY delimiter must be a single one-byte character`},
		{`COPY t TO stdout (delimiter 'é')`, "0A000", `COPY delimiter must be a single one-byte character`},
		{`COPY t TO stdout (delimiter E'\n')`, "22023", `COPY delimiter cannot be newline or carriage return`},
		{`COPY t TO stdout (delimiter E'\r')`, "22023", `COPY delimiter cannot be newline or carriage return`},
		{`COPY t TO stdout (null E'a\nb')`, "22023", `COPY null representation cannot use newline or carriage return`},
		{`COPY t FROM stdin (default E'a\rb')`, "22023", `COPY default representation cannot use newline or carriage return`},
		{`COPY t TO stdout (delimiter '\')`, "22023", `COPY delimiter cannot be "\"`},
		{`COPY t TO stdout (delimiter '.')`, "22023", `COPY delimiter cannot be "."`},
		{`COPY t TO stdout (delimiter 'a')`, "22023", `COPY delimiter cannot be "a"`},
		{`COPY t TO stdout (delimiter '7')`, "22023", `COPY delimiter cannot be "7"`},
		{`COPY BINARY t FROM stdin (header)`, "0A000", `cannot specify HEADER in BINARY mode`},
		{`COPY t TO stdout (quote '"')`, "0A000", `COPY QUOTE requires CSV mode`},
		{`COPY t TO stdout (escape '"')`, "0A000", `COPY ESCAPE requires CSV mode`},
		{`COPY t TO stdout (force_quote *)`, "0A000", `COPY FORCE_QUOTE requires CSV mode`},
		{`COPY t FROM stdin (force_not_null (a))`, "0A000", `COPY FORCE_NOT_NULL requires CSV mode`},
		{`COPY t FROM stdin (force_null *)`, "0A000", `COPY FORCE_NULL requires CSV mode`},
		{`COPY t FROM stdin (format csv, quote 'ab')`, "0A000", `COPY quote must be a single one-byte character`},
		{`COPY t FROM stdin (format csv, delimiter '"')`, "22023", `COPY delimiter and quote must be different`},
		{`COPY t FROM stdin (format csv, escape 'ab')`, "0A000", `COPY escape must be a single one-byte character`},
		{`COPY t FROM stdin (format csv, force_quote *)`, "0A000", `COPY FORCE_QUOTE cannot be used with COPY FROM`},
		{`COPY t TO stdout (format csv, force_not_null (a))`, "22023", `COPY FORCE_NOT_NULL cannot be used with COPY TO`},
		{`COPY t TO stdout (format csv, force_null (a))`, "22023", `COPY FORCE_NULL cannot be used with COPY TO`},
		{`COPY t TO stdout (delimiter ',', null 'a,b')`, "22023", `COPY delimiter character must not appear in the NULL specification`},
		{`COPY t TO stdout (format csv, null 'a"b')`, "22023", `CSV quote character must not appear in the NULL specification`},
		{`COPY t TO stdout (freeze)`, "22023", `COPY FREEZE cannot be used with COPY TO`},
		{`COPY t TO stdout (default 'x')`, "0A000", `COPY DEFAULT cannot be used with COPY TO`},
		{`COPY t FROM stdin (default 'a', delimiter 'a' )`, "22023", `COPY delimiter cannot be "a"`},
		{`COPY t FROM stdin (default 'a|b', delimiter '|')`, "0A000", `COPY delimiter character must not appear in the DEFAULT specification`},
		{`COPY t FROM stdin (format csv, default 'a"b')`, "0A000", `CSV quote character must not appear in the DEFAULT specification`},
		{`COPY t FROM stdin (default '\N')`, "0A000", `NULL specification and DEFAULT specification cannot be the same`},
		{`COPY t FROM stdin (reject_limit 5)`, "22023", `COPY REJECT_LIMIT requires ON_ERROR to be set to IGNORE`},

		// What PostgreSQL accepts and pqlite does not run.
		{`COPY t FROM stdin (format csv)`, "0A000", `COPY format "csv" is not supported in pqlite yet`},
		{`COPY t FROM stdin CSV HEADER`, "0A000", `COPY format "csv" is not supported in pqlite yet`},
		{`COPY t TO stdout (format csv, quote '''')`, "0A000", `COPY format "csv" is not supported in pqlite yet`},
		{`COPY BINARY t TO stdout`, "0A000", `COPY format "binary" is not supported in pqlite yet`},
		{`COPY t TO stdout (format binary)`, "0A000", `COPY format "binary" is not supported in pqlite yet`},
		{`COPY t TO stdout (encoding 'latin1')`, "0A000", `COPY encoding "latin1" is not supported in pqlite yet`},
		{`COPY t FROM stdin (default 'x')`, "0A000", `COPY DEFAULT is not supported in pqlite yet`},
		{`COPY t FROM stdin (on_error ignore)`, "0A000", `COPY ON_ERROR is not supported in pqlite yet`},
		{`COPY t FROM stdin (on_error ignore, reject_limit 3)`, "0A000", `COPY ON_ERROR is not supported in pqlite yet`},
		{`COPY t FROM stdin (log_verbosity verbose)`, "0A000", `COPY LOG_VERBOSITY is not supported in pqlite yet`},
		{`COPY t FROM stdin (convert_selectively)`, "0A000", `COPY CONVERT_SELECTIVELY is not supported in pqlite yet`},
		{`COPY t FROM stdin WHERE a > 1`, "0A000", `COPY WHERE is not supported in pqlite yet`},
	} {
		_, err := ParseOptions(parseCopy(t, c.sql))
		wantError(t, c.sql, err, c.code, c.msg)
	}
}

func TestOptionValues(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want Options
	}{
		{`COPY t FROM stdin`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t TO stdout`, Options{Delim: '\t', Null: `\N`}},
		{`COPY (SELECT 1) TO stdout`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin (format text)`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin DELIMITER ';' NULL 'x'`, Options{Delim: ';', Null: "x"}},
		{`COPY t FROM stdin USING DELIMITERS '|'`, Options{Delim: '|', Null: `\N`}},
		{`COPY t TO stdout (delimiter E'\t', null '')`, Options{Delim: '\t', Null: ""}},
		{`COPY t TO stdout (delimiter E'\x01')`, Options{Delim: 1, Null: `\N`}},
		{`COPY t TO stdout (delimiter ' ', null 'NULL')`, Options{Delim: ' ', Null: "NULL"}},
		{`COPY t TO stdout (header)`, Options{Delim: '\t', Null: `\N`, Header: HeaderOn}},
		{`COPY t TO stdout (header true)`, Options{Delim: '\t', Null: `\N`, Header: HeaderOn}},
		{`COPY t TO stdout (header 'ON')`, Options{Delim: '\t', Null: `\N`, Header: HeaderOn}},
		{`COPY t TO stdout (header 1)`, Options{Delim: '\t', Null: `\N`, Header: HeaderOn}},
		{`COPY t TO stdout (header 0)`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t TO stdout (header off)`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t TO stdout (header false)`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin (header match)`, Options{Delim: '\t', Null: `\N`, Header: HeaderMatch}},
		{`COPY t FROM stdin (header 'MATCH')`, Options{Delim: '\t', Null: `\N`, Header: HeaderMatch}},
		{`COPY t FROM stdin HEADER`, Options{Delim: '\t', Null: `\N`, Header: HeaderOn}},
		{`COPY t FROM stdin (freeze)`, Options{Delim: '\t', Null: `\N`, Freeze: true}},
		{`COPY t FROM stdin (freeze false)`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin FREEZE`, Options{Delim: '\t', Null: `\N`, Freeze: true}},
		{`COPY t FROM stdin (encoding 'UTF-8')`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin (encoding 'Unicode')`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin ENCODING 'utf8'`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin (on_error stop)`, Options{Delim: '\t', Null: `\N`}},
		{`COPY t FROM stdin (on_error STOP)`, Options{Delim: '\t', Null: `\N`}},
	} {
		got, err := ParseOptions(parseCopy(t, c.sql))
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
		} else if *got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.sql, *got, c.want)
		}
	}
}

// TestEncodingNames checks the table against pg_char_to_encoding: the cleaning of the name and the
// names that are UTF8.
func TestEncodingNames(t *testing.T) {
	for _, c := range []struct {
		name        string
		utf8, known bool
	}{
		{"UTF8", true, true}, {"utf-8", true, true}, {"UNICODE", true, true}, {"Utf_8", true, true},
		{"LATIN1", false, true}, {"iso-8859-1", false, true}, {"SQL_ASCII", false, true}, {"windows-1252", false, true},
		{"EUC_JP", false, true}, {"koi8-r", false, true}, {"win", false, true}, {"abc", false, true},
		{"", false, false}, {"utf9", false, false}, {"---", false, false}, {"latin11", false, false},
		{"a1234567890123456789012345678901234567890123456789012345678901234", false, false},
	} {
		if utf8, known := encodingByName(c.name); utf8 != c.utf8 || known != c.known {
			t.Errorf("%q: got utf8 %v known %v, want %v %v", c.name, utf8, known, c.utf8, c.known)
		}
	}
}
