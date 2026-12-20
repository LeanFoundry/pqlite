package session

import (
	"strings"
	"testing"
)

// TestScalarFunctionInFrom: a built-in function that returns one value (or a record of OUT parameters) in FROM is one
// row of its columns, also with WITH ORDINALITY, beside other functions in ROWS FROM, and after LATERAL
// (golden select/from_scalar_function).
func TestScalarFunctionInFrom(t *testing.T) {
	s := open(t, nil)
	for _, c := range [][2]string{
		{"SELECT * FROM upper('a')", "A"},
		{"SELECT upper FROM upper('a')", "A"},
		{"SELECT * FROM upper('a') AS u(x)", "A"},
		{"SELECT * FROM upper(NULL::text)", "<null>"},
		{"SELECT * FROM abs(-3) WITH ORDINALITY", "3|1"},
		{"SELECT s, pg_typeof(s) FROM sin(0.5) AS t(s)", "0.479425538604203|double precision"},
		{"SELECT * FROM ROWS FROM (upper('a'), generate_series(1, 2)) AS r(a, b)", "A|1,<null>|2"},
		{"SELECT * FROM ROWS FROM (upper('a'), lower('B')) WITH ORDINALITY", "A|b|1"},
		{"SELECT v.s, x FROM (VALUES ('a'), ('b'), (NULL)) v(s), upper(v.s) x ORDER BY 1", "a|A,b|B,<null>|<null>"},
		{"SELECT * FROM pg_input_error_info('junk', 'bool')", `invalid input syntax for type boolean: "junk"|<null>|<null>|22P02`},
		{"SELECT * FROM pg_input_error_info('42', 'int4')", "<null>|<null>|<null>|<null>"},
		{"SELECT * FROM pg_input_error_info('$.a.', 'jsonpath')", "syntax error at end of jsonpath input|<null>|<null>|42601"},
		{`SELECT * FROM pg_input_error_info('$ ? (@ like_regex "a" flag "a")', 'jsonpath')`, `invalid input syntax for type jsonpath|Unrecognized flag character "a" in LIKE_REGEX predicate.|<null>|42601`},
		{`SELECT * FROM pg_input_error_info('$ ? (@ like_regex "(")', 'jsonpath')`, "invalid regular expression: parentheses () not balanced|<null>|<null>|2201B"},
		{"SELECT pg_input_is_valid('$.a.', 'jsonpath'), pg_input_is_valid('$.a', 'jsonpath')", "f|t"},
		{"SELECT * FROM pg_input_error_info(NULL, 'int4')", "<null>|<null>|<null>|<null>"},
		{"SELECT message, sql_error_code FROM pg_input_error_info('1e400', 'float4')", `"1e400" is out of range for type real|22003`},
		{"SELECT * FROM pg_input_error_info('junk', 'int4') WITH ORDINALITY", `invalid input syntax for type integer: "junk"|<null>|<null>|22P02|1`},
		{"SELECT * FROM pg_input_error_info('999', 'numeric(3,1)')",
			"numeric field overflow|A field with precision 3, scale 1 must round to an absolute value less than 10^2.|<null>|22003"},
		{"SELECT * FROM pg_input_error_info('{1,2', 'int4[]')", `malformed array literal: "{1,2"|Unexpected end of input.|<null>|22P02`},
		{"SELECT * FROM pg_input_error_info('Nonexistent', 'regnamespace')", `schema "nonexistent" does not exist|<null>|<null>|3F000`},
		{"SELECT a, sql_error_code FROM pg_input_error_info('junk', 'bool') f(a, b, c, sql_error_code)", `invalid input syntax for type boolean: "junk"|22P02`},
		{"SELECT a.* FROM (SELECT 1) s, pg_input_error_info('junk','bool') a", `invalid input syntax for type boolean: "junk"|<null>|<null>|22P02`},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	wantSQLErr(t, s, "SELECT * FROM pg_input_error_info('1', 'nosuchtype')", "42704", `type "nosuchtype" does not exist`)
	wantSQLErr(t, s, "SELECT * FROM pg_input_error_info('1', 'int4') f(a, b, c, d, e)", "42P10", `table "f" has 4 columns available but 5 columns specified`)
	wantSQLErr(t, s, "SELECT * FROM pg_input_error_info('junk','bool') AS x(a text, b text, c text, d text)", "42601", "a column definition list is redundant for a function with OUT parameters")
	wantSQLErr(t, s, `SELECT * FROM json_to_record('{"a":1}') AS x(a int)`, "0A000", "a built-in function that returns record with a column definition list is not supported in pqlite yet")
	wantSQLErr(t, s, "SELECT * FROM upper('a') AS x(a text)", "42601", `a column definition list is only allowed for functions returning "record"`)
}
