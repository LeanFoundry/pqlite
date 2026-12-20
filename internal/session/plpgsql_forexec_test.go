package session

import "testing"

// TestPLForExecute: a loop over EXECUTE gives its rows to the body one at a time, with the USING values, and leaves no
// cursor table behind; each expected value is what PostgreSQL 18.7 gives (tests/golden/plpgsql/for_execute).
func TestPLForExecute(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE fx_t (id int, a text);
		INSERT INTO fx_t VALUES (1, 'x'), (2, 'y'), (3, 'z')`)
	mustRun(t, s, `BEGIN`)
	for i, tc := range []struct{ decl, body, want string }{
		{"r record; s text := ''", "FOR r IN EXECUTE 'SELECT id, a FROM fx_t WHERE id <= $1 ORDER BY id' USING 2 LOOP s := s || r.id || r.a || ','; END LOOP; RETURN s || FOUND;", "1x,2y,true"},
		{"i int; t text; s text := ''", "FOR i, t IN EXECUTE 'SELECT id, a FROM fx_t ORDER BY id DESC' LOOP s := s || i || t; EXIT WHEN i = 2; END LOOP; RETURN s || FOUND;", "3z2ytrue"},
		{"r record", "FOR r IN EXECUTE 'SELECT 1 WHERE false' LOOP NULL; END LOOP; RETURN FOUND || coalesce(r::text, 'null');", "false()"},
		{"r record; s text := ''", "FOR r IN EXECUTE 'UPDATE fx_t SET a = a || $1 WHERE id < 3 RETURNING id, a' USING '!' LOOP s := s || r.id || r.a; END LOOP; RETURN s;", "1x!2y!"},
		{"r record; q record; s text := ''", "<<o>> FOR r IN EXECUTE 'SELECT id FROM fx_t ORDER BY id' LOOP FOR q IN EXECUTE 'SELECT $1 * 10 AS v UNION ALL SELECT $1 * 100' USING r.id LOOP CONTINUE o WHEN q.v = 100 AND r.id = 1; EXIT o WHEN r.id = 3; s := s || q.v || ','; END LOOP; END LOOP; RETURN s;", "10,20,200,"},
		{"r record", "FOR r IN EXECUTE 'SELECT $1' USING 1, 2 LOOP RETURN 'one'; END LOOP; RETURN 'none';", "one"},
		{"r record", "FOR r IN EXECUTE 'VALUES (1)' LOOP RETURN 'v' || r.column1; END LOOP; RETURN 'none';", "v1"},
		{"r record", "FOR r IN EXECUTE '(SELECT 7 AS n)' LOOP RETURN 'p' || r.n; END LOOP; RETURN 'none';", "p7"},
	} {
		name := "fx_f" + string(rune('a'+i))
		mustRun(t, s, "CREATE FUNCTION "+name+"() RETURNS text LANGUAGE plpgsql AS $$ DECLARE "+tc.decl+"; BEGIN "+tc.body+" END $$")
		got := rowsText(t, s, "SELECT "+name+"()")
		if len(got) != 1 || got[0][0] != tc.want {
			t.Errorf("%s: got %v, want %s", tc.body, got, tc.want)
		}
	}
	if n := tempCursors(t, s.write.Conn); n != 0 {
		t.Errorf("the writer keeps %d cursor tables", n)
	}
	mustRun(t, s, `ROLLBACK`)
}

// TestPLForExecuteErrors: what a loop over EXECUTE refuses, with the CONTEXT that PostgreSQL gives.
func TestPLForExecuteErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE fx_e (id int)`)
	const at = "PL/pgSQL function fx_err() line 1 at FOR over EXECUTE statement"
	for _, tc := range []struct{ query, code, msg, where string }{
		{"NULL", "22004", "query string argument of EXECUTE is null", at},
		{"'INSERT INTO fx_e VALUES (1)'", "42P11", "cannot open INSERT query as cursor", at},
		{"'SELECT 1; SELECT 2'", "42P11", "cannot open multi-query plan as cursor", at},
		{"'SELECT 1 INTO fx_e2'", "42P11", "cannot open SELECT INTO query as cursor", at},
		{"'CREATE TABLE fx_new (a int)'", "42P11", "cannot open CREATE TABLE query as cursor", at},
		{"'SELECT 1/0'", "22012", "division by zero", "SQL statement \"SELECT 1/0\"\n" + at},
		{"'SELEC 1'", "42601", `syntax error at or near "SELEC"`, at},
	} {
		mustRun(t, s, "CREATE OR REPLACE FUNCTION fx_err() RETURNS void LANGUAGE plpgsql AS $$ DECLARE r record; BEGIN FOR r IN EXECUTE "+tc.query+" LOOP NULL; END LOOP; END $$")
		_, err := run(s, "SELECT fx_err()")
		if pe := wantErr(t, err, tc.code, tc.msg); pe.Where != tc.where {
			t.Errorf("%s: CONTEXT %q, want %q", tc.query, pe.Where, tc.where)
		}
	}
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM fx_e`), [][]string{{"0"}})
}
