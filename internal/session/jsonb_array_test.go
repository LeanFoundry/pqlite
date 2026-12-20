package session

import "testing"

// TestJSONBArray: jsonb[] (_jsonb, OID 3807) works as a column, a cast and a parameter type, with the values that
// PostgreSQL 18.7 gave for the same statements.
func TestJSONBArray(t *testing.T) {
	s := open(t, nil)
	runAll(t, s,
		`CREATE TABLE jba (id int PRIMARY KEY, errors jsonb[] DEFAULT '{}')`,
		`INSERT INTO jba VALUES (1, '{}'), (2, array['{"a":1}'::jsonb, '[1,2]']), (3, '{"{\"b\": 2}",NULL}')`,
		`UPDATE jba SET errors = array_append(errors, '{"at":"x","num":1}'::jsonb) WHERE id = 1`,
		`UPDATE jba SET errors = array_append(errors, $$"str"$$::jsonb) WHERE id = 2`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT errors FROM jba WHERE id = 1`, `{"{\"at\": \"x\", \"num\": 1}"}`},
		{`SELECT errors FROM jba WHERE id = 2`, `{"{\"a\": 1}","[1, 2]","\"str\""}`},
		{`SELECT errors FROM jba WHERE id = 3`, `{"{\"b\": 2}",NULL}`},
		{`SELECT pg_typeof(errors), array_length(errors, 1), cardinality(errors) FROM jba WHERE id = 3`, "jsonb[]|2|2"},
		{`SELECT (errors)[1], errors[2] FROM jba WHERE id = 2`, `{"a": 1}|[1, 2]`},
		{`SELECT string_agg(e::text, ',' ORDER BY e::text) FROM jba, unnest(errors) e WHERE id = 2`, `"str",[1, 2],{"a": 1}`},
		{`SELECT array_agg(j) FROM (VALUES ('{"z":1}'::jsonb), ('[]')) v(j)`, `{"{\"z\": 1}",[]}`},
		{`SELECT '{"{\"a\": 1}"}'::jsonb[], pg_typeof('{"{}"}'::jsonb[])`, `{"{\"a\": 1}"}|jsonb[]`},
		{`SELECT '{}'::jsonb[] = '{}'::jsonb[], array['{"a":1}'::jsonb] = array['{"a": 1}'::jsonb], array['1'::jsonb] < array['2'::jsonb]`, "t|t|t"},
		{`SELECT '{"{}"}'::jsonb[]::text[], '{"{}"}'::text[]::jsonb[]`, `{"{}"}|{"{}"}`},
		{`SELECT to_jsonb(array['{"a":1}'::jsonb]), to_json(array['{"a":1}'::jsonb])`, `[{"a": 1}]|[{"a": 1}]`},
		{`SELECT id FROM jba WHERE errors @> array['[1,2]'::jsonb]`, "2"},
		{`SELECT id FROM jba WHERE errors && array['[1,2]'::jsonb]`, "2"},
		{`SELECT 1 WHERE '[1,2]'::jsonb = any(array['[1,2]'::jsonb])`, "1"},
		{`SELECT array_position(errors, '[1,2]'::jsonb) FROM jba WHERE id = 2`, "2"},
		{`SELECT count(*) FROM (SELECT DISTINCT errors FROM jba) d`, "3"},
		{`SELECT string_agg(id::text, ',' ORDER BY errors, id) FROM jba`, "2,3,1"},
	} {
		wantOne(t, s, c.sql, c.want)
	}
	if got := rowsOf(t, s, `SELECT f FROM (SELECT '{{"{}"},{"[]"}}'::jsonb[][] f) q`); len(got) != 1 || got[0] != `{{"{}"},{[]}}` {
		t.Errorf("a two-dimensional jsonb[]: %q", got)
	}
	wantSQLErr(t, s, `SELECT '{"1",foo}'::jsonb[]`, "22P02", `invalid input syntax for type json`)
	wantSQLErr(t, s, `SELECT array[1,2]::jsonb[]`, "42846", "cannot cast type integer to jsonb")

	// A parameter of type jsonb[], declared or inferred from the cast, and a parameter that fills a column.
	mustParse(t, s, "p1", `SELECT $1::jsonb[], pg_typeof($1)`, 3807)
	mustBind(t, s, "", "p1", `{"{\"a\":1}",NULL}`)
	if rows, tag := rowsAndTag(t, mustExec(t, s, "")); tag != "SELECT 1" || len(rows) != 1 || rows[0] != `{"{\"a\": 1}",NULL}|jsonb[]` {
		t.Errorf("a jsonb[] parameter: %q %s", rows, tag)
	}
	mustSync(t, s)
	mustParse(t, s, "p2", `INSERT INTO jba VALUES ($1, $2::jsonb[])`)
	mustBind(t, s, "", "p2", "9", `{"[1]"}`)
	mustExec(t, s, "")
	mustSync(t, s)
	wantOne(t, s, `SELECT errors FROM jba WHERE id = 9`, `{[1]}`)
}
