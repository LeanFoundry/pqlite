package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestUnnestSelectList: unnest and generate_subscripts in the target list run side by side, one row for each position
// up to the longest and none when every one is empty, and ORDER BY, DISTINCT and LIMIT apply to the rows that come
// out (arrays_srf.sql, nodeProjectSet.c).
func TestUnnestSelectList(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE srf_s (id int PRIMARY KEY, tags text[], nums int[])")
	mustRun(t, s, "INSERT INTO srf_s VALUES (1, '{a,b}', '{10,20,30}'), (2, '{}', '{40}'), (3, NULL, NULL), (4, '{c}', '{50,60}')")
	mustRun(t, s, "CREATE VIEW srf_v AS SELECT id, unnest(tags) AS tag FROM srf_s")
	for _, c := range [][2]string{
		{"SELECT unnest(ARRAY[1, 2, 3])", "1,2,3"},
		{"SELECT unnest(ARRAY['a', 'b']) AS x, 'k' AS y", "a|k,b|k"},
		{"SELECT unnest(ARRAY[1, 2, 3]), unnest(ARRAY['a', 'b'])", "1|a,2|b,3|<null>"},
		{"SELECT unnest(ARRAY[1, 2]) + 10, generate_subscripts(ARRAY['a', 'b', 'c'], 1)", "11|1,12|2,<null>|3"},
		{"SELECT unnest('{}'::int[]), 1", ""},
		{"SELECT unnest(NULL::int[]), unnest(ARRAY[1])", "<null>|1"},
		{"SELECT generate_subscripts('[0:2]={1,2,3}'::int[], 1, true)", "2,1,0"},
		{"SELECT unnest(ARRAY[1, 2]), unnest(ARRAY[3]), unnest(ARRAY[4]), unnest(ARRAY[5, 6, 7])", "1|3|4|5,2|<null>|<null>|6,<null>|<null>|<null>|7"},
		{"SELECT id, unnest(tags) FROM srf_s ORDER BY 1, 2", "1|a,1|b,4|c"},
		{"SELECT id, unnest(nums) AS n, generate_subscripts(nums, 1) AS i FROM srf_s ORDER BY id, i",
			"1|10|1,1|20|2,1|30|3,2|40|1,4|50|1,4|60|2"},
		{"SELECT id, unnest(tags) AS tag FROM srf_s WHERE id <> 4 ORDER BY tag DESC, id LIMIT 2", "1|b,1|a"},
		{"SELECT id, unnest(tags) AS tag FROM srf_s ORDER BY unnest(tags) DESC, id", "4|c,1|b,1|a"},
		{"SELECT DISTINCT unnest(ARRAY[1, 2, 1, 3, 2]) AS v ORDER BY v", "1,2,3"},
		{"SELECT DISTINCT ON (id) id, unnest(nums) FROM srf_s ORDER BY id, 2 DESC", "1|30,2|40,4|60"},
		{"SELECT x, y FROM (SELECT id AS x, unnest(nums) AS y FROM srf_s) s WHERE y > 20 ORDER BY x, y", "1|30,2|40,4|50,4|60"},
		{"SELECT count(*), sum(n) FROM (SELECT unnest(nums) AS n FROM srf_s) s", "6|210"},
		{"SELECT id FROM srf_s WHERE 20 IN (SELECT unnest(nums)) ORDER BY id", "1"},
		{"SELECT id, (SELECT max(v) FROM (SELECT unnest(nums) AS v) m) FROM srf_s ORDER BY id", "1|30,2|40,3|<null>,4|60"},
		{"SELECT unnest(ARRAY[1, 2]) UNION ALL SELECT unnest(ARRAY[3])", "1,2,3"},
		{"SELECT * FROM srf_v ORDER BY id, tag", "1|a,1|b,4|c"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}

	mustRun(t, s, "CREATE TABLE srf_ins (a int, b text)")
	if got := strings.Join(rowsOf(t, s, "INSERT INTO srf_ins SELECT unnest(ARRAY[1, 2, 3]), unnest(ARRAY['x', 'y', 'z']) RETURNING *"), ","); got != "1|x,2|y,3|z" {
		t.Errorf("INSERT ... SELECT unnest RETURNING: %q", got)
	}
	mustRun(t, s, "INSERT INTO srf_ins (a) SELECT unnest(nums) FROM srf_s WHERE id = 4")
	if got := strings.Join(rowsOf(t, s, "SELECT * FROM srf_ins ORDER BY a"), ","); got != "1|x,2|y,3|z,50|<null>,60|<null>" {
		t.Errorf("rows after INSERT ... SELECT: %q", got)
	}
}

// TestUnnestSelectListErrors: where PostgreSQL refuses a set-returning function (check_srf_call_placement,
// parse_func.c:2564, CASE, COALESCE and aggregate arguments), with its HINT where it has one, and what pqlite does
// not run at a level that has them.
func TestUnnestSelectListErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE srf_x (id int, tags text[], nums int[])")
	const hint = "You might be able to move the set-returning function into a LATERAL FROM item."
	for _, c := range []struct{ sql, code, msg, hint string }{
		{"SELECT id FROM srf_x WHERE unnest(tags) = 'a'", pgerr.FeatureNotSupported, "set-returning functions are not allowed in WHERE", ""},
		{"SELECT CASE WHEN id > 1 THEN unnest(tags) END FROM srf_x", pgerr.FeatureNotSupported, "set-returning functions are not allowed in CASE", hint},
		{"SELECT COALESCE(unnest(tags), 'x') FROM srf_x", pgerr.FeatureNotSupported, "set-returning functions are not allowed in COALESCE", hint},
		{"SELECT sum(unnest(nums)) FROM srf_x", pgerr.FeatureNotSupported, "aggregate function calls cannot contain set-returning function calls", hint},
		{"SELECT id FROM srf_x GROUP BY id HAVING unnest(nums) > 1", pgerr.FeatureNotSupported, "set-returning functions are not allowed in HAVING", ""},
		{"SELECT id FROM srf_x LIMIT unnest(ARRAY[1])", pgerr.FeatureNotSupported, "set-returning functions are not allowed in LIMIT", ""},
		{"SELECT id FROM srf_x a JOIN srf_x b ON unnest(a.nums) = b.id", pgerr.FeatureNotSupported, "set-returning functions are not allowed in JOIN conditions", ""},
		{"SELECT count(*) FILTER (WHERE unnest(nums) > 1) FROM srf_x", pgerr.FeatureNotSupported, "set-returning functions are not allowed in FILTER", ""},
		{"UPDATE srf_x SET id = unnest(nums)", pgerr.FeatureNotSupported, "set-returning functions are not allowed in UPDATE", ""},
		{"DELETE FROM srf_x RETURNING unnest(nums)", pgerr.FeatureNotSupported, "set-returning functions are not allowed in RETURNING", ""},
		{"SELECT * FROM (VALUES (unnest(ARRAY[1, 2]))) v", pgerr.FeatureNotSupported, "set-returning functions are not allowed in VALUES", ""},
		{"INSERT INTO srf_x (id) VALUES (unnest(ARRAY[1, 2]))", pgerr.FeatureNotSupported, "a set-returning function in VALUES is not supported in pqlite yet", ""},
		{"SELECT regexp_matches('a', 'a')", pgerr.FeatureNotSupported, "set-returning function regexp_matches is not supported in pqlite yet", ""},
		{"SELECT count(*), unnest(ARRAY[1]) FROM srf_x", pgerr.FeatureNotSupported, "a set-returning function in the select list with aggregates is not supported in pqlite yet", ""},
		{"SELECT id, unnest(nums) FROM srf_x GROUP BY id, 2", pgerr.FeatureNotSupported, "a set-returning function in the select list with GROUP BY or HAVING is not supported in pqlite yet", ""},
		{"SELECT unnest(ARRAY[1]), unnest(ARRAY[2]), unnest(ARRAY[3]), unnest(ARRAY[4]), unnest(ARRAY[5])",
			pgerr.FeatureNotSupported, "more than 4 set-returning functions in the select list is not supported in pqlite yet", ""},
		{"SELECT unnest(ARRAY[generate_subscripts(ARRAY[7, 8], 1)])", pgerr.FeatureNotSupported, "a set-returning function in the arguments of another is not supported in pqlite yet", ""},
		{"SELECT id FROM srf_x ORDER BY unnest(tags)", pgerr.FeatureNotSupported, "a set-returning function that only ORDER BY or DISTINCT ON uses is not supported in pqlite yet", ""},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error, want %s %q", c.sql, c.code, c.msg)
			continue
		}
		if pe := errOf(t, err); pe.Code != c.code || pe.Message != c.msg || pe.Hint != c.hint {
			t.Errorf("%s: %s %q hint %q, want %s %q hint %q", c.sql, pe.Code, pe.Message, pe.Hint, c.code, c.msg, c.hint)
		}
	}
}
