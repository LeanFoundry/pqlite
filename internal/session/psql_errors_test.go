package session

import (
	"strings"
	"testing"
)

// A catalog query of a psql meta-command that pqlite cannot run says which meta-command it is, what pqlite lacks, and
// what to query instead.
func TestPsqlMetaCommandErrors(t *testing.T) {
	s := open(t, map[string]string{"application_name": "psql"})
	for _, c := range []struct{ query, name, detail string }{
		{`\dt+`, `\dt+`, "function pg_table_size is not supported in pqlite yet"},
		{`\d t1`, `\d NAME`, "set-returning function pg_partition_ancestors is not supported in pqlite yet"},
		{`\l`, `\l`, "function pg_encoding_to_char is not supported in pqlite yet"},
		{`\df`, `\df`, "function pg_get_function_result is not supported in pqlite yet"},
		{`\dx`, `\dx`, "set-returning function pg_available_extensions is not supported in pqlite yet"},
		{`\db`, `\db`, "function pg_tablespace_location is not supported in pqlite yet"},
		{`\dO`, `\dO`, "function getdatabaseencoding is not supported in pqlite yet"},
		{`\sf now`, `\sf`, "function pg_get_functiondef is not supported in pqlite yet"},
		{`\dc`, `\dc`, "function pg_encoding_to_char is not supported in pqlite yet"},
		{`\dconfig`, `\dconfig`, `relation "pg_catalog.pg_settings" does not exist`},
	} {
		_, err := run(s, psqlQueries[c.query])
		if err == nil {
			t.Errorf("%s: no error", c.query)
			continue
		}
		pe := errOf(t, err)
		if want := "psql " + c.name + " is not supported in pqlite yet"; pe.Code != "0A000" || pe.Message != want {
			t.Errorf("%s: error %s %q, want 0A000 %q", c.query, pe.Code, pe.Message, want)
		}
		if pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.query, pe.Detail, c.detail)
		}
		if !strings.HasPrefix(pe.Hint, "Query ") || !strings.Contains(pe.Hint, "SELECT ") {
			t.Errorf("%s: hint %q, want what to query instead", c.query, pe.Hint)
		}
		if pe.Position != 0 {
			t.Errorf("%s: position %d, but the client did not write this query", c.query, pe.Position)
		}
	}
}

// The pattern of \dt+ is in the name of the command.
func TestPsqlMetaCommandNamesThePattern(t *testing.T) {
	s := open(t, map[string]string{"application_name": "psql"})
	q := strings.Replace(psqlQueries[`\dt+`], "WHERE c.relkind IN ('r','p','')",
		"WHERE c.relkind IN ('r','p','')\n  AND c.relname OPERATOR(pg_catalog.~) '^(t1)$' COLLATE pg_catalog.default", 1)
	_, err := run(s, q)
	if pe := errOf(t, err); pe.Message != `psql \dt+ t1 is not supported in pqlite yet` {
		t.Errorf("message %q does not name the command and its pattern", pe.Message)
	}
}

// Only psql gets this: another client, and a statement that psql did not send, keep the error as it is.
func TestPsqlMetaCommandErrorsOnlyForPsql(t *testing.T) {
	const want = "function pg_table_size is not supported in pqlite yet"
	for _, app := range []string{"", "pgx", "psqlodbc"} {
		s := open(t, map[string]string{"application_name": app})
		_, err := run(s, psqlQueries[`\dt+`])
		if pe := errOf(t, err); pe.Message != want || pe.Detail != "" || pe.Hint != "" {
			t.Errorf("application_name %q: error %q, detail %q, hint %q, want the plain %q", app, pe.Message, pe.Detail, pe.Hint, want)
		}
	}
	s := open(t, map[string]string{"application_name": "psql"})
	_, err := run(s, `SELECT pg_table_size(oid) FROM pg_class`)
	if pe := errOf(t, err); pe.Message != want || pe.Detail != "" || pe.Hint != "" {
		t.Errorf("a query of the user in psql: error %q, detail %q, hint %q, want the plain %q", pe.Message, pe.Detail, pe.Hint, want)
	}
	// An error that is not a gap of pqlite is the user's, as in PostgreSQL.
	_, err = run(s, psqlQueries[`\dt+`]+" nosuch")
	wantErr(t, err, "42601", `syntax error at or near "nosuch"`)
}

// A query of the user that shares a table or a function with a psql catalog query is not one: under psql it keeps
// the error and the position that PostgreSQL gives.
func TestPsqlUserErrorsKeepPostgresErrors(t *testing.T) {
	s := open(t, map[string]string{"application_name": "psql"})
	for _, c := range []struct{ query, code, msg string }{
		{`SELECT nosuchcol FROM pg_catalog.pg_database d`, "42703", `column "nosuchcol" does not exist`},
		{`SELECT 1 FROM pg_catalog.pg_database d JOIN nosuch_t n ON true`, "42P01", `relation "nosuch_t" does not exist`},
		{`SELECT nosuchfn(1) FROM pg_catalog.pg_language l`, "42883", `function nosuchfn(integer) does not exist`},
		{`SELECT pg_catalog.pg_get_functiondef('x'::text)`, "42883", `function pg_catalog.pg_get_functiondef(text) does not exist`},
		{`SELECT 1 WHERE 'a' = 'a' COLLATE "nosuchcoll"`, "42704", `collation "nosuchcoll" for encoding "UTF8" does not exist`},
	} {
		_, err := run(s, c.query)
		if err == nil {
			t.Errorf("%s: no error", c.query)
			continue
		}
		pe := errOf(t, err)
		if pe.Code != c.code || pe.Detail != "" || strings.HasPrefix(pe.Hint, "Query ") || pe.Position == 0 {
			t.Errorf("%s: error %s %q detail %q hint %q position %d, want %s with a position and not the error of a psql command", c.query, pe.Code, pe.Message, pe.Detail, pe.Hint, pe.Position, c.code)
		}
	}
}
