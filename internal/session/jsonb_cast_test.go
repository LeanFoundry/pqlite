package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestJsonbNumberCasts: the casts from jsonb to numbers and bool, as SQLAlchemy and hand-written SQL use them on the
// result of ->, in the select list, in WHERE, in ORDER BY and in arithmetic.
func TestJsonbNumberCasts(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE jcast (id int PRIMARY KEY, j jsonb)")
	mustRun(t, s, `INSERT INTO jcast VALUES (1, '{"a":30,"p":1.50,"ok":true}'), (2, '{"a":4,"p":2,"ok":false}'), (3, '{"b":1}'), (4, NULL)`)
	for _, c := range [][2]string{
		{`SELECT id, (j -> 'a')::int FROM jcast ORDER BY id`, `1|30,2|4,3|<null>,4|<null>`},
		{`SELECT id FROM jcast WHERE (j -> 'a')::int > 10 ORDER BY id`, `1`},
		{`SELECT id FROM jcast WHERE (j -> 'ok')::bool ORDER BY id`, `1`},
		{`SELECT id FROM jcast WHERE j ? 'a' ORDER BY (j -> 'a')::bigint`, `2,1`},
		{`SELECT sum((j -> 'p')::numeric), sum((j -> 'a')::int2) FROM jcast`, `3.50|34`},
		{`SELECT (j -> 'p')::float8 * 2, pg_typeof((j -> 'p')::float4) FROM jcast WHERE id = 1`, `3|real`},
		{`SELECT CAST(j -> 'a' AS integer) + 1 FROM jcast WHERE id = 2`, `5`},
		{`SELECT '2.5'::jsonb::int, '-2.5'::jsonb::int8, '1e2'::jsonb::int4`, `3|-3|100`},
		// A jsonb null casts to NULL (jsonb.c:2057), where a missing key gives NULL by ->.
		{`SELECT 'null'::jsonb::int, 'null'::jsonb::int2, 'null'::jsonb::int8, 'null'::jsonb::bool, 'null'::jsonb::numeric, 'null'::jsonb::float4, 'null'::jsonb::float8`, `<null>|<null>|<null>|<null>|<null>|<null>|<null>`},
		{`SELECT ('{"a":null}'::jsonb -> 'a')::int, ('{"a":null}'::jsonb -> 'a')::int IS NULL, coalesce(('{"a":null}'::jsonb -> 'a')::int, -1)`, `<null>|t|-1`},
		{`SELECT id, (j -> 'a')::int FROM (VALUES (1, '{"a":null}'::jsonb), (2, '{"a":7}')) AS v(id, j) WHERE (j -> 'a')::int IS NULL OR (j -> 'a')::int > 5 ORDER BY id`, `1|<null>,2|7`},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT (j -> 'ok')::int FROM jcast WHERE id = 1`, pgerr.InvalidParameterValue, "cannot cast jsonb boolean to type integer"},
		{`SELECT (j -> 'a')::bool FROM jcast WHERE id = 1`, pgerr.InvalidParameterValue, "cannot cast jsonb numeric to type boolean"},
		{`SELECT j::int FROM jcast WHERE id = 1`, pgerr.InvalidParameterValue, "cannot cast jsonb object to type integer"},
		{`SELECT '"7"'::jsonb::int`, pgerr.InvalidParameterValue, "cannot cast jsonb string to type integer"},
		{`SELECT '40000'::jsonb::int2`, pgerr.NumericValueOutOfRange, "smallint out of range"},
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
