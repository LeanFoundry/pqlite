package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestJsonbSRF: the set-returning functions on a jsonb in FROM and in the select list, alone, side by side, with
// ordinality, after LATERAL and with unnest (jsonb_srf.sql has the full list).
func TestJsonbSRF(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE jsrf (id int PRIMARY KEY, j jsonb)")
	mustRun(t, s, `INSERT INTO jsrf VALUES (1, '{"t":["a","b"],"o":{"x":1,"y":null}}'), (2, '{"t":[]}'), (3, NULL)`)
	for _, c := range [][2]string{
		{`SELECT * FROM jsonb_array_elements('[1,"a",null,[2]]')`, `1,"a",null,[2]`},
		{`SELECT * FROM jsonb_array_elements_text('[1,"a",null,[2]]')`, `1,a,<null>,[2]`},
		{`SELECT * FROM jsonb_object_keys('{"bb":1,"a":2}')`, `a,bb`},
		{`SELECT * FROM jsonb_each('{"b":1,"a":null}')`, `a|null,b|1`},
		{`SELECT * FROM jsonb_each_text('{"b":1,"a":null}')`, `a|<null>,b|1`},
		{`SELECT e.value, pg_typeof(e.value) FROM jsonb_array_elements('[1]') AS e`, `1|jsonb`},
		{`SELECT e ->> 'n' FROM jsonb_array_elements('[{"n":"a"}]') AS e`, `a`},
		{`SELECT k, v FROM jsonb_each('{"a":1}') AS t(k, v)`, `a|1`},
		{`SELECT * FROM jsonb_each('{"a":1,"b":2}') WITH ORDINALITY`, `a|1|1,b|2|2`},
		{`SELECT * FROM ROWS FROM (jsonb_each_text('{"a":1}'), unnest(ARRAY[10, 20]))`, `a|1|10,<null>|<null>|20`},
		{`SELECT * FROM ROWS FROM (jsonb_array_elements('[1,2,3]'), jsonb_object_keys('{"a":1}')) AS r(v, k)`, `1|a,2|<null>,3|<null>`},
		{`SELECT * FROM jsonb_array_elements(NULL)`, ``},
		{`SELECT count(*) FROM jsonb_array_elements(jsonb_build_array(random(), random()))`, `2`},
		{`SELECT id, e FROM jsrf, jsonb_array_elements_text(j -> 't') AS e ORDER BY id, e`, `1|a,1|b`},
		{`SELECT id, k, v FROM jsrf LEFT JOIN LATERAL jsonb_each(j -> 'o') AS o(k, v) ON true ORDER BY id, k`, `1|x|1,1|y|null,2|<null>|<null>,3|<null>|<null>`},
		{`SELECT jsonb_array_elements('[1,2]'), jsonb_object_keys('{"a":1}')`, `1|a,2|<null>`},
		{`SELECT id, jsonb_array_elements_text(j -> 't') FROM jsrf WHERE id < 3 ORDER BY 1, 2`, `1|a,1|b`},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
}

// TestJsonbSRFErrors: PostgreSQL's errors of the functions, and what pqlite refuses: jsonb_each and jsonb_each_text in
// the select list, where they return a record.
func TestJsonbSRFErrors(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT * FROM jsonb_array_elements('{"a":1}')`, pgerr.InvalidParameterValue, "cannot extract elements from an object"},
		{`SELECT * FROM jsonb_array_elements_text('1')`, pgerr.InvalidParameterValue, "cannot extract elements from a scalar"},
		{`SELECT * FROM jsonb_each('[1]')`, pgerr.InvalidParameterValue, "cannot call jsonb_each on a non-object"},
		{`SELECT * FROM jsonb_each_text('1')`, pgerr.InvalidParameterValue, "cannot call jsonb_each_text on a non-object"},
		{`SELECT * FROM jsonb_object_keys('[1]')`, pgerr.InvalidParameterValue, "cannot call jsonb_object_keys on an array"},
		{`SELECT * FROM jsonb_object_keys('"s"')`, pgerr.InvalidParameterValue, "cannot call jsonb_object_keys on a scalar"},
		{`SELECT * FROM jsonb_each('{}') AS t(a, b, c)`, pgerr.InvalidColumnReference, `table "t" has 2 columns available but 3 columns specified`},
		{`SELECT (jsonb_each('{}')).key`, pgerr.FeatureNotSupported, "selecting a field of a record whose fields are unknown is not supported in pqlite yet"},
		{`SELECT jsonb_build_array(VARIADIC ARRAY[1, 2])`, pgerr.FeatureNotSupported, "json_build_object, json_build_array, jsonb_build_object and jsonb_build_array with VARIADIC is not supported in pqlite yet"},
		{`SELECT jsonb_each('{}')`, pgerr.FeatureNotSupported, "a set-returning function that returns a record in the select list is not supported in pqlite yet"},
		{`SELECT jsonb_each_text('{}') IS NULL`, pgerr.FeatureNotSupported, "a set-returning function that returns a record in the select list is not supported in pqlite yet"},
		{`SELECT * FROM jsonb_each(jsonb_build_object('a', random()))`, pgerr.FeatureNotSupported, "jsonb_each and jsonb_each_text with a volatile argument is not supported in pqlite yet"},
		{`SELECT * FROM jsonb_each_text((SELECT jsonb_build_object('a', random())))`, pgerr.FeatureNotSupported, "jsonb_each and jsonb_each_text with a volatile argument is not supported in pqlite yet"},
		{`SELECT * FROM ROWS FROM (jsonb_each('{}'), jsonb_each('{}'), jsonb_object_keys('{}'))`,
			pgerr.FeatureNotSupported, "more than 4 places of functions in one FROM item is not supported in pqlite yet"},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error, want %s %q", c.sql, c.code, c.msg)
			continue
		}
		if pe := errOf(t, err); pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("%s: %s %q, want %s %q", c.sql, pe.Code, pe.Message, c.code, c.msg)
		}
	}
}
