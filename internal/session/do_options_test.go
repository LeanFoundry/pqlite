package session

import "testing"

// The options of DO are checked as ExecuteDoStmt does (functioncmds.c:2096): a repeated option, code that is missing,
// then the language: it must exist, and have an inline handler, which only plpgsql has of the languages of a database.
func TestDoOptions(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, code, msg string }{
		{`DO LANGUAGE plpgsql LANGUAGE plpgsql 'begin end'`, "42601", "conflicting or redundant options"},
		{`DO LANGUAGE plpgsql`, "42601", "no inline code specified"},
		{`DO LANGUAGE sql 'select 1'`, "0A000", `language "sql" does not support inline code execution`},
		{`DO LANGUAGE foo 'x'`, "42704", `language "foo" does not exist`},
		{`DO LANGUAGE "PLPGSQL" 'begin end'`, "42704", `language "PLPGSQL" does not exist`},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error, want %s %q", c.sql, c.code, c.msg)
			continue
		}
		if pe := errOf(t, err); pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("%s: error %s %q, want %s %q", c.sql, pe.Code, pe.Message, c.code, c.msg)
		}
	}
	mustRun(t, s, `DO 'begin end' LANGUAGE PLPGSQL`)
}
