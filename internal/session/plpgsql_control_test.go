package session

import (
	"context"
	"testing"
	"time"
)

// TestPLControl: loops, EXIT and CONTINUE with labels, and CASE; each expected value is what PostgreSQL 18 gives for
// the same function.
func TestPLControl(t *testing.T) {
	s := open(t, nil)
	for i, tc := range []struct{ decl, body, want string }{
		{"s text := ''", "FOR i IN 1..3 LOOP BEGIN s := s || i; CONTINUE; EXCEPTION WHEN OTHERS THEN NULL; END; END LOOP; FOR i IN 1..0 LOOP NULL; END LOOP; RETURN s || FOUND;", "123false"},
		{"s text := ''", "FOR i IN 1..3 LOOP FOR j IN 1..3 LOOP s := s || i || j; CONTINUE WHEN j = 2; s := s || '.'; END LOOP; END LOOP; RETURN s;", "11.1213.21.2223.31.3233."},
		{"s text := ''", "FOR i IN 2147483646..2147483647 LOOP s := s || i || ','; END LOOP; RETURN s;", "2147483646,2147483647,"},
		{"s text := ''", "FOR i IN REVERSE 5..1 BY 2 LOOP s := s || i; END LOOP; RETURN s;", "531"},
		{"s text := ''", "FOR i IN 1..3 LOOP s := s || i; EXIT WHEN i = 2; END LOOP; RETURN s || FOUND;", "12true"},
		{"r record; s text := ''", "FOR r IN SELECT 1 AS a, 2 AS b LOOP s := s || r.a || r.b; END LOOP; RETURN s || r.a;", "121"},
		{"a int", "FOR a IN SELECT 5 WHERE false LOOP NULL; END LOOP; RETURN a::text || FOUND;", "<NULL>"},
		{"", "FOR i IN 1..3 LOOP RETURN 'r' || i; END LOOP; RETURN 'n';", "r1"},
		{"s text := ''", "<<b>> BEGIN s := s || 'a'; EXIT b; s := s || 'x'; END; RETURN s || 'z';", "az"},
		{"s text := ''; n int := 0", "<<o>> LOOP n := n + 1; BEGIN LOOP s := s || n; EXIT o WHEN n = 2; EXIT; END LOOP; EXCEPTION WHEN OTHERS THEN NULL; END; END LOOP; RETURN s;", "12"},
		{"", "BEGIN CASE 1 WHEN 2 THEN RETURN 'a'; END CASE; EXCEPTION WHEN case_not_found THEN RETURN 'cnf'; END;", "cnf"},
		{"n int", "CASE n WHEN 1 THEN RETURN 'one'; WHEN NULL THEN RETURN 'null'; ELSE RETURN 'else'; END CASE;", "else"},
		{"n int := 4", "CASE n WHEN 1, 4 THEN RETURN 'a'; ELSE RETURN 'b'; END CASE;", "a"},
		{"t text := 'x'", "CASE t || 'y' WHEN 'xy' THEN RETURN 'xy'; END CASE; RETURN 'no';", "xy"},
	} {
		name := "plc_f" + string(rune('a'+i))
		decl := ""
		if tc.decl != "" {
			decl = "DECLARE " + tc.decl + "; "
		}
		mustRun(t, s, "CREATE FUNCTION "+name+"() RETURNS text LANGUAGE plpgsql AS $$ "+decl+"BEGIN "+tc.body+" END $$")
		got := rowsText(t, s, "SELECT "+name+"()")
		if len(got) != 1 || got[0][0] != tc.want {
			t.Errorf("%s: got %v, want %s", tc.body, got, tc.want)
		}
	}
}

// TestPLControlErrors: the errors of loops and CASE, with the statement that PostgreSQL names in the CONTEXT.
func TestPLControlErrors(t *testing.T) {
	s := open(t, nil)
	for _, tc := range []struct{ body, code, msg, where string }{
		{"FOR i IN 1..3 BY 0 LOOP NULL; END LOOP;", "22023", "BY value of FOR loop must be greater than zero", "PL/pgSQL function plc_e() line 1 at FOR with integer loop variable"},
		{"FOR i IN NULL..3 LOOP NULL; END LOOP;", "22004", "lower bound of FOR loop cannot be null", "PL/pgSQL function plc_e() line 1 at FOR with integer loop variable"},
		{"FOR i IN 1..3 BY NULL LOOP NULL; END LOOP;", "22004", "BY value of FOR loop cannot be null", "PL/pgSQL function plc_e() line 1 at FOR with integer loop variable"},
		{"FOR i IN 1..3 LOOP NULL; END LOOP; RETURN 'a' || i;", "42703", `column "i" does not exist`, "PL/pgSQL function plc_e() line 1 at RETURN"},
		{"WHILE 1/0 > 1 LOOP NULL; END LOOP;", "22012", "division by zero", "PL/pgSQL expression \"1/0 > 1\"\nPL/pgSQL function plc_e() line 1 at WHILE"},
		{"CASE 1 WHEN 2 THEN NULL; END CASE;", "20000", "case not found", "PL/pgSQL function plc_e() line 1 at CASE"},
		{"LOOP NULL; EXIT; END LOOP; FOR i IN 1..2 LOOP IF i = 2 THEN PERFORM 1/0; END IF; END LOOP;", "22012", "division by zero", "SQL statement \"SELECT 1/0\"\nPL/pgSQL function plc_e() line 1 at PERFORM"},
		{"DECLARE r record; BEGIN FOR r IN SELECT 1/0 LOOP NULL; END LOOP; END; RETURN 'a';", "22012", "division by zero", "SQL statement \"SELECT 1/0\"\nPL/pgSQL function plc_e() line 1 at FOR over SELECT rows"},
	} {
		mustRun(t, s, "CREATE OR REPLACE FUNCTION plc_e() RETURNS text LANGUAGE plpgsql AS $$ BEGIN "+tc.body+" END $$")
		_, err := run(s, "SELECT plc_e()")
		if pe := wantErr(t, err, tc.code, tc.msg); pe.Where != tc.where {
			t.Errorf("%s: CONTEXT %q, want %q", tc.body, pe.Where, tc.where)
		}
	}
}

// TestPLLoopCancel: a loop that runs no SQL ends when the statement times out.
func TestPLLoopCancel(t *testing.T) {
	s := open(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := s.Simple(ctx, `DO $$ BEGIN LOOP NULL; END LOOP; END $$`, &capture{})
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
}
