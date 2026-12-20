package session

import (
	"strings"
	"testing"
)

// TestJsonpathFunctions: the jsonb_path_* functions and the operators @? and @@ through SQL, with the defaults of the
// omitted arguments, named arguments, a path read from a column, NULL arguments and the table function in the target
// list and in FROM. The statements of the PostgreSQL regression test are in pgfunc's TestJsonPathRegressOutput.
func TestJsonpathFunctions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE jt (id int, j jsonb, p jsonpath)`)
	mustRun(t, s, `INSERT INTO jt VALUES (1, '{"a": [1, 2, 3]}', '$.a[*] ? (@ > 1)'), (2, '{"a": []}', '$.a[0]'), (3, NULL, '$')`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT jsonb_path_exists('{"a": 1}', '$.a'), jsonb_path_exists('{"a": 1}', '$.b'), jsonb_path_exists('{"a": 1}', 'strict $.b', silent => true)`, "t|f|"},
		{`SELECT jsonb_path_exists('{"a": 1}', 'strict $.b', silent => true)`, ""},
		{`SELECT jsonb_path_exists('{"a": 1}', '$.a ? (@ == $x)', '{"x": 1}')`, "t"},
		{`SELECT jsonb '{"a": 1}' @? '$.a', jsonb '{"a": 1}' @? '$.a ? (@ > 1)', jsonb '{"a": 1}' @@ '$.a == 1', jsonb '{"a": 1}' @@ '$.a'`, "t|f|t|"},
		{`SELECT jsonb_path_match('{"a": 1}', '$.a == 1'), jsonb_path_match('{"a": 1}', 'strict $.a', silent => true)`, "t|"},
		{`SELECT jsonb_path_query_array('{"a": [1, 2, 3]}', '$.a[*] ? (@ > $x)', '{"x": 1}')`, "[2, 3]"},
		{`SELECT jsonb_path_query_first('{"a": [1, 2, 3]}', '$.a[*] ? (@ > 1)'), jsonb_path_query_first('{}', '$.a')`, "2|"},
		{`SELECT jsonb_path_query_array('["1.23456789012345678", 1.23456789012345678]', '$[*].double()')`, "[1.23456789012346, 1.23456789012345678]"},
		{`SELECT jsonb_path_query_array('{"a": 1, "b": "x"}', '$.keyvalue()')`, `[{"id": 0, "key": "a", "value": 1}, {"id": 0, "key": "b", "value": "x"}]`},
		{`SELECT jsonb_path_exists('{"a": {"b": 1}}', '$.a.keyvalue()'), jsonb '{"a": {"b": 1}}' @? 'lax $ ? (exists(@.a.keyvalue()))'`, "t|t"},
		// the ids of PostgreSQL 18.7: the offset in the binary form of the base object, 10^10 for the variables
		{`SELECT jsonb_path_query_array('{"a": {"b": 1}}', '$.a.keyvalue().key'), jsonb_path_exists('{"a": {"b": 1}}', 'strict $.a.keyvalue()')`, `["b"]|t`},
		{`SELECT jsonb_path_query_array('{"a": {"b": 1}}', '$.a.keyvalue()')`, `[{"id": 16, "key": "b", "value": 1}]`},
		{`SELECT jsonb_path_query_array('[{"a": 1, "b": [1, 2]}, {"c": {"a": "bbb"}}]', '$[*].keyvalue().id')`, `[12, 12, 72]`},
		{`SELECT jsonb_path_query_array('{"a": {"b": {"c": 1}}}', '$.keyvalue().value.keyvalue().id')`, `[20000000048]`},
		{`SELECT jsonb_path_query_array('{}', '$y.b.keyvalue().id', '{"x": {"a": 1}, "y": {"b": {"c": 2}}}')`, `[10000000064]`},
		{`SELECT jsonb_path_query_array('[{"a": {"b": 1}}, {"c": {"d": 2}}]', '$[*] ? (@.a.keyvalue().id == 4)'), jsonb '{"a": {"b": 1}}' @@ '$.a.keyvalue().id == 16'`, `[]|t`},
		{`SELECT jsonb_path_query_array('["a", 1]', '$[*] ? (@ like_regex "^A" flag "i")')`, `["a"]`},
		{`SELECT jsonb_path_exists_tz('{"a": 1}', '$.a'), jsonb_path_query_array('[1, 2]', '$[0] + 1'), jsonb_path_query_array('[1, 2]', '$[0] + 1', silent => true)`, "t|[2]|[2]"},
		{`SELECT jsonb_path_query_array('["2020-01-01", "12:00:00.5+03", "2020-01-01 12:00:00", "2020-01-01T12:00:00-05:30"]', '$[*].datetime()')`, `["2020-01-01", "12:00:00.5+03:00", "2020-01-01T12:00:00", "2020-01-01T12:00:00-05:30"]`},
		{`SELECT jsonb_path_query_array_tz('["2020-01-01"]', '$[*].timestamp_tz().type()'), jsonb_path_query_array('["2020-01-01"]', '$[*].date().type()')`, `["timestamp with time zone"]|["date"]`},
		{`SELECT id, jsonb_path_exists(j, p), jsonb_path_query_array(j, p) FROM jt WHERE id = 1`, "1|t|[2, 3]"},
		{`SELECT jsonb_path_exists(NULL, '$'), jsonb_path_exists('{}', NULL), jsonb_path_query_array('{}', '$', NULL)`, "||"},
		{`SELECT jsonb_path_query('{"a": [1, 2, 3]}', '$.a[*]')`, "1;2;3"},
		{`SELECT * FROM jsonb_path_query('{"a": [1, 2, 3]}', '$.a[*] ? (@ > $x)', '{"x": 1}')`, "2;3"},
		{`SELECT * FROM jsonb_path_query('[1]', 'strict $[1]', silent => true)`, ""},
		{`SELECT jsonb_path_query_tz('[1, "a", null, {"b": [true]}]', '$[*]')`, `1;"a";null;{"b": [true]}`},
		{`SELECT id, jsonb_path_query(j, p) FROM jt ORDER BY id`, "1|2;1|3"},
		{`SELECT jt.id, q FROM jt, jsonb_path_query(jt.j, '$.a[*]') AS q ORDER BY 1, 2`, "1|1;1|2;1|3"},
		{`SELECT * FROM jsonb_path_query(NULL, '$')`, ""},
	} {
		rs, err := run(s, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		var rows []string
		for _, r := range rs.sets[0].rows {
			rows = append(rows, strings.Join(r, "|"))
		}
		if got := strings.Join(rows, ";"); got != c.want {
			t.Errorf("%s\n  got %q, want %q", c.sql, got, c.want)
		}
	}
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT jsonb_path_exists('{}', '$', '[]')`, "22023", `"vars" argument is not an object`},
		{`SELECT jsonb_path_exists('{}', '$ ? (@ == $x)')`, "42704", `could not find jsonpath variable "x"`},
		{`SELECT jsonb_path_exists('{}', '$ ? (@ == $x)', silent => true)`, "42704", `could not find jsonpath variable "x"`},
		{`SELECT jsonb_path_match('{"a": 1}', '$.a')`, "22038", `single boolean result is expected`},
		{`SELECT jsonb_path_query_array('{}', 'strict $.a')`, "2203A", `JSON object does not contain key "a"`},
		{`SELECT * FROM jsonb_path_query('{}', 'strict $.a')`, "2203A", `JSON object does not contain key "a"`},
		{`SELECT jsonb_path_query_array('[1]', '$[*].datetime()')`, "22031", `jsonpath item method .datetime() can only be applied to a string`},
		{`SELECT jsonb_path_query_array('["2020-01-01 12:00:00+00"]', '$[*].timestamp()')`, "0A000", `cannot convert value from timestamptz to timestamp without time zone usage`},
		{`SELECT jsonb_path_query_array('["a"]', '$[*] ? (@ like_regex "(a)\\1")')`, "0A000", `like_regex with back reference is not supported in pqlite yet`},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, c.code, c.msg)
	}
}

// TestJsonpathMemoryLimit: what a path collects counts against pqlite.statement_mem, in the scalar functions and in the
// table function, whose items are copied into the text array that it reads.
func TestJsonpathMemoryLimit(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `SET pqlite.statement_mem = 2048`)
	doc := strings.Repeat("[", 100) + strings.Repeat("]", 100)
	for _, sql := range []string{
		`SELECT jsonb_path_exists('` + doc + `', 'strict $.**.**.**')`,
		`SELECT jsonb_path_query_array('` + doc + `', 'lax $.**.**.**')`,
		`SELECT count(*) FROM jsonb_path_query('` + doc + `', 'lax $.**.**.**')`,
		`SELECT jsonb_path_query('` + doc + `', 'lax $.**.**.**')`,
	} {
		_, err := run(s, sql)
		wantErr(t, err, "53200", errOf(t, err).Message)
		if !strings.Contains(errOf(t, err).Message, "memory") {
			t.Errorf("%s: %v", sql, err)
		}
	}
	// A result that fits is returned, and the memory is free for the next statement.
	for i := 0; i < 3; i++ {
		mustRun(t, s, `SELECT jsonb_path_query_array('[1, 2, 3]', '$[*]'), (SELECT count(*) FROM jsonb_path_query('[1, 2, 3]', '$[*]'))`)
	}
}
