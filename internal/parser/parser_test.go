package parser

import (
	"strings"
	"testing"
)

func TestParseStatements(t *testing.T) {
	sql := "  SELECT 1 ;\nCOPY t FROM stdin;\n1\n\\.\nSELECT 'é', 2"
	stmts, err := parseSQL(sql, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"SELECT 1", "COPY t FROM stdin;\n1\n\\.\n", "SELECT 'é', 2"}
	if len(stmts) != len(want) {
		t.Fatalf("got %d statements, want %d", len(stmts), len(want))
	}
	for i, s := range stmts {
		if s.Node == nil {
			t.Errorf("statement %d has no node", i)
		}
		if got := sql[s.Offset : s.Offset+s.Length]; got != want[i] {
			t.Errorf("statement %d covers %q, want %q", i, got, want[i])
		}
	}
}

func TestParseError(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      Error
	}{
		{"syntax error", "SELECT 1;\nSELECT 2 x y", Error{"42601", `syntax error at or near "y"`, 22}},
		{"position counts characters", "SELECT 'é' FROM FROM", Error{"42601", `syntax error at or near "FROM"`, 17}},
		{"nested too deeply", "SELECT " + strings.Repeat("(", 20000) + "1" + strings.Repeat(")", 20000),
			Error{"54001", "statement is nested too deeply", 10006}},
		{"constraint attribute position", "ALTER TABLE t ALTER CONSTRAINT c NOT VALID",
			Error{"0A000", "constraints cannot be altered to be NOT VALID", 34}},
		// omni gives this Position -1.
		{"no position, partition", "CREATE TABLE p (a int) PARTITION BY MAGIC (a)",
			Error{"22023", `unrecognized partitioning strategy "magic"`, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stmts, err := Parse(tc.sql)
			e, ok := err.(*Error)
			if !ok {
				t.Fatalf("got %v, want *Error", err)
			}
			if *e != tc.want || stmts != nil {
				t.Errorf("got %+v (stmts %v), want %+v", *e, stmts, tc.want)
			}
		})
	}
}

func TestParseModes(t *testing.T) {
	// The server ends COPY ... FROM stdin at its ";" and has no meta-commands.
	copySQL := "COPY t FROM stdin;\n1\n\\.\nSELECT 2"
	_, err := Parse(copySQL)
	if e, ok := err.(*Error); !ok || e.Code != "42601" || e.Pos != 20 {
		t.Errorf("Parse COPY data: got %v, want a syntax error at position 20", err)
	}
	stmts, err := Parse("COPY t FROM stdin;")
	if err != nil || len(stmts) != 1 || stmts[0].Length != len("COPY t FROM stdin") {
		t.Errorf("Parse COPY alone: %+v, %v", stmts, err)
	}
	_, err = Parse("\\d")
	if e, ok := err.(*Error); !ok || e.Message != `syntax error at or near "\"` || e.Pos != 1 {
		t.Errorf("Parse meta-command: got %v", err)
	}
	// The server reads a UTF-8 BOM as identifier bytes.
	_, err = Parse("\xEF\xBB\xBFSELECT 1")
	if e, ok := err.(*Error); !ok || e.Code != "42601" || e.Pos != 1 {
		t.Errorf("Parse BOM: got %v, want a syntax error at position 1", err)
	}

	// A psql script takes both.
	stmts, err = parseSQL(copySQL, true)
	if err != nil || len(stmts) != 2 || stmts[0].Length != len("COPY t FROM stdin;\n1\n\\.\n") {
		t.Errorf("script COPY: %+v, %v", stmts, err)
	}
	stmts, err = parseSQL("\\d\nSELECT 1", true)
	if err != nil || len(stmts) != 1 {
		t.Errorf("script meta-command: %+v, %v", stmts, err)
	}
	if _, err = parseSQL("\xEF\xBB\xBFSELECT 1", true); err != nil {
		t.Errorf("script BOM: %v", err)
	}
}

func TestParseTypeName(t *testing.T) {
	for _, sql := range []string{"int4", " numeric(5,2) ", "int4[]", "timestamp(3) with time zone", `pg_catalog."int4"`} {
		if tn, err := ParseTypeName(sql); err != nil || tn == nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
	if tn, err := ParseTypeName("setof int4"); err != nil || !tn.Setof {
		t.Errorf("setof int4: %v, want a Setof type name", err)
	}
	for _, tc := range []struct {
		sql  string
		want Error
	}{
		{"int4(", Error{"42601", "syntax error at end of input", 6}},
		{"int4, int4", Error{"42601", `syntax error at or near ","`, 5}},
		{"int4 x", Error{"42601", `syntax error at or near "x"`, 6}},
		{"é int4", Error{"42601", `syntax error at or near "int4"`, 3}},
		{`"int4`, Error{"42601", `unterminated quoted identifier at or near ""int4"`, 1}},
	} {
		_, err := ParseTypeName(tc.sql)
		if pe, ok := err.(*Error); !ok || *pe != tc.want {
			t.Errorf("%q: got %#v, want %#v", tc.sql, err, tc.want)
		}
	}
}
