package session

import (
	"strings"
	"testing"
	"time"
)

// TestJsonpathStatementTimeout: a path with a literal document runs while the statement is analyzed, and the statement
// timeout stops it there.
func TestJsonpathStatementTimeout(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `SET statement_timeout = 200`)
	doc := strings.Repeat("[", 1500) + strings.Repeat("]", 1500)
	start := time.Now()
	_, err := run(s, `SELECT jsonb_path_exists('`+doc+`', 'lax $.**.**.** ? (@ == 5)')`)
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the path ran %v under a 200 ms timeout", d)
	}
	mustRun(t, s, `SET statement_timeout = 0`)
}

// TestJsonpathStatementTimeoutInFunctions: a constant call that PL/pgSQL or an SQL function analyzes runs under the
// statement timeout too.
func TestJsonpathStatementTimeoutInFunctions(t *testing.T) {
	s := open(t, nil)
	doc := strings.Repeat("[", 800) + strings.Repeat("]", 800)
	call := `jsonb_path_exists('` + doc + `', 'lax $.**.**.** ? (@ == 5)')`
	mustRun(t, s, `CREATE FUNCTION jp_plpgsql() RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN RETURN `+call+`; END $$`)
	mustRun(t, s, `CREATE FUNCTION jp_sql() RETURNS boolean LANGUAGE sql AS $$ SELECT `+call+` $$`)
	mustRun(t, s, `SET statement_timeout = 200`)
	for _, sql := range []string{
		`DO $$ BEGIN PERFORM ` + call + `; END $$`,
		`SELECT jp_plpgsql()`,
		`SELECT jp_sql()`,
	} {
		start := time.Now()
		_, err := run(s, sql)
		wantErr(t, err, "57014", "canceling statement due to statement timeout")
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%.40s: ran %v under a 200 ms timeout", sql, d)
		}
	}
	mustRun(t, s, `SET statement_timeout = 0`)
}
