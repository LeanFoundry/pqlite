package session

import "testing"

// TestPLExprShape: an expression or assignment source that gives more than one row or column fails as PostgreSQL 18
// says, with the same CONTEXT.
func TestPLExprShape(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE ple_t (a int); INSERT INTO ple_t VALUES (1), (2)`)
	for _, tc := range []struct{ body, code, msg, where string }{
		{`DECLARE x int; BEGIN x := a FROM ple_t; END`, "21000", "query returned more than one row",
			"query: x := a FROM ple_t\nPL/pgSQL function inline_code_block line 1 at assignment"},
		{`DECLARE x int; BEGIN x := 1 FROM ple_t; END`, "21000", "query returned more than one row",
			"query: x := 1 FROM ple_t\nPL/pgSQL function inline_code_block line 1 at assignment"},
		{`DECLARE x int; BEGIN x := 1, 2; END`, "42601", "assignment source returned 2 columns",
			"PL/pgSQL assignment \"x := 1, 2\"\nPL/pgSQL function inline_code_block line 1 at assignment"},
		{`BEGIN IF 1, 2 THEN NULL; END IF; END`, "42601", "query returned 2 columns",
			"query: 1, 2\nPL/pgSQL function inline_code_block line 1 at IF"},
	} {
		_, err := run(s, `DO $$ `+tc.body+` $$`)
		pe := wantErr(t, err, tc.code, tc.msg)
		if pe.Where != tc.where {
			t.Errorf("%s: context %q, want %q", tc.body, pe.Where, tc.where)
		}
	}
	c := mustRun(t, s, `DO $$ DECLARE x int := 7; BEGIN x := a FROM ple_t WHERE a = 9; RAISE NOTICE '%', x; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "<NULL>" {
		t.Errorf("notices %v", c.notices)
	}
}
