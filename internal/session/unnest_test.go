package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestUnnestFrom: unnest and generate_subscripts in FROM, alone, side by side as ROWS FROM and unnest of
// several arrays, with WITH ORDINALITY, and joined to the tables that give their arguments (arrays_srf.sql).
func TestUnnestFrom(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE srf_t (id int PRIMARY KEY, tags text[], nums int[])")
	mustRun(t, s, "INSERT INTO srf_t VALUES (1, '{a,b}', '{10,20,30}'), (2, '{}', '{40}'), (3, NULL, NULL), (4, '{c}', '{50,60}')")
	for _, c := range [][2]string{
		{"SELECT * FROM unnest(ARRAY[10, 20, 30])", "10,20,30"},
		{"SELECT * FROM unnest(ARRAY['a', NULL, 'c']) AS u", "a,<null>,c"},
		{"SELECT u, pg_typeof(u) FROM unnest('{1.5,2}'::numeric[]) u", "1.5|numeric,2|numeric"},
		{"SELECT * FROM unnest('{}'::int[])", ""},
		{"SELECT * FROM unnest(NULL::int[])", ""},
		{"SELECT * FROM unnest('{{1,2},{3,4}}'::int[])", "1,2,3,4"},
		{"SELECT * FROM unnest(ARRAY['a', 'b', 'c']) WITH ORDINALITY", "a|1,b|2,c|3"},
		{"SELECT t.elem, t.n FROM unnest(ARRAY['a', 'b', 'c']) WITH ORDINALITY AS t(elem, n) WHERE t.n > 1 ORDER BY t.n DESC", "c|3,b|2"},
		{"SELECT * FROM unnest(ARRAY[1, 2, 3], ARRAY['a', 'b'])", "1|a,2|b,3|<null>"},
		{"SELECT * FROM unnest(ARRAY[1, 2], ARRAY['a', 'b', 'c'], NULL::bool[]) WITH ORDINALITY AS z(i, s, b, ord)",
			"1|a|<null>|1,2|b|<null>|2,<null>|c|<null>|3"},
		{"SELECT * FROM generate_subscripts(ARRAY['a', 'b', 'c'], 1)", "1,2,3"},
		{"SELECT * FROM generate_subscripts('[0:2]={1,2,3}'::int[], 1, true)", "2,1,0"},
		{"SELECT * FROM generate_subscripts('{{1,2,3},{4,5,6}}'::int[], 2) AS s", "1,2,3"},
		{"SELECT * FROM generate_subscripts(ARRAY[1, 2], 2)", ""},
		{"SELECT * FROM generate_subscripts('{}'::int[], 1)", ""},
		{"SELECT * FROM ROWS FROM (unnest(ARRAY[1, 2]), generate_subscripts(ARRAY['a', 'b', 'c'], 1)) AS r(v, i)", "1|1,2|2,<null>|3"},
		{"SELECT id, tag FROM srf_t, unnest(tags) AS tag ORDER BY id, tag", "1|a,1|b,4|c"},
		{"SELECT id, tag, n FROM srf_t CROSS JOIN unnest(tags) WITH ORDINALITY AS u(tag, n) ORDER BY id, n", "1|a|1,1|b|2,4|c|1"},
		{"SELECT id, tag FROM srf_t CROSS JOIN LATERAL unnest(tags) AS tag WHERE tag <> 'b' ORDER BY id, tag", "1|a,4|c"},
		{"SELECT id, tag FROM srf_t JOIN unnest(tags) AS tag ON tag > 'a' ORDER BY id, tag", "1|b,4|c"},
		{"SELECT id, tag, num FROM srf_t, unnest(tags, nums) AS u(tag, num) ORDER BY id, num",
			"1|a|10,1|b|20,1|<null>|30,2|<null>|40,4|c|50,4|<null>|60"},
		{"SELECT id, i, nums[i] FROM srf_t, generate_subscripts(nums, 1) AS i ORDER BY id, i", "1|1|10,1|2|20,1|3|30,2|1|40,4|1|50,4|2|60"},
		{"SELECT id, tag FROM srf_t LEFT JOIN LATERAL unnest(tags) AS tag ON true ORDER BY id, tag", "1|a,1|b,2|<null>,3|<null>,4|c"},
		{"SELECT id FROM srf_t WHERE EXISTS (SELECT 1 FROM unnest(tags) AS tag WHERE tag = 'c') ORDER BY id", "4"},
		{"SELECT id, (SELECT count(*) FROM unnest(nums)) FROM srf_t ORDER BY id", "1|3,2|1,3|0,4|2"},
		{"SELECT id, ARRAY(SELECT n * 2 FROM unnest(nums) AS n ORDER BY n DESC) FROM srf_t ORDER BY id", "1|{60,40,20},2|{80},3|{},4|{120,100}"},
		{"SELECT tag, count(*) FROM srf_t, unnest(tags) AS tag GROUP BY tag ORDER BY tag", "a|1,b|1,c|1"},
		{"SELECT id, array_agg(n ORDER BY n DESC) FROM srf_t, unnest(nums) AS n GROUP BY id ORDER BY id", "1|{30,20,10},2|{40},4|{60,50}"},
		{"SELECT a.attname, k.ord FROM pg_index i, unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord), pg_attribute a " +
			"WHERE i.indrelid = 'srf_t'::regclass AND a.attrelid = i.indrelid AND a.attnum = k.attnum ORDER BY k.ord", "id|1"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
}

// TestUnnestFromErrors: the arguments that no unnest or generate_subscripts takes, a column list longer than the
// columns, and the places where PostgreSQL has no function in FROM or pqlite does not run one yet.
func TestUnnestFromErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE srf_e (id int, tags text[])")
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT * FROM unnest(5)", pgerr.UndefinedFunction, "function unnest(integer) does not exist"},
		{"SELECT u.unnest FROM unnest(ARRAY[1]) u", pgerr.UndefinedColumn, "column u.unnest does not exist"},
		{"SELECT (u).unnest FROM unnest(ARRAY[1]) u", pgerr.WrongObjectType, "column notation .unnest applied to type integer, which is not a composite type"},
		{"SELECT (ARRAY[1])[1].x", pgerr.WrongObjectType, "column notation .x applied to type integer, which is not a composite type"},
		{"SELECT * FROM unnest(ARRAY[1]) AS u(a, b)", pgerr.InvalidColumnReference, `table "u" has 1 columns available but 2 columns specified`},
		{"SELECT * FROM generate_subscripts(5, 1)", pgerr.UndefinedFunction, "function generate_subscripts(integer, integer) does not exist"},
		{"SELECT id FROM srf_e, unnest(missing) AS u", pgerr.UndefinedColumn, `column "missing" does not exist`},
		{"SELECT * FROM ROWS FROM (unnest(ARRAY[1]), unnest(ARRAY[2]), unnest(ARRAY[3]), unnest(ARRAY[4]), unnest(ARRAY[5]))",
			pgerr.FeatureNotSupported, "more than 4 places of functions in one FROM item is not supported in pqlite yet"},
		{"SELECT * FROM upper(unnest(ARRAY['a']))", pgerr.FeatureNotSupported, "set-returning functions must appear at top level of FROM"},
		{"SELECT * FROM regexp_split_to_table('a', 'a')", pgerr.FeatureNotSupported, "set-returning function regexp_split_to_table is not supported in pqlite yet"},
		{"SELECT * FROM coalesce(NULL, 1)", pgerr.FeatureNotSupported, "a function in FROM that does not return a set is not supported in pqlite yet"},
		{"SELECT * FROM unnest(ARRAY[1]) AS u FOR UPDATE OF u", pgerr.FeatureNotSupported, "FOR UPDATE cannot be applied to a function"},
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

// TestUnnestColumnDefinitionList: the errors of a column definition list on a function that returns one
// scalar column, with the positions and hints of PostgreSQL 18.7 (parse_clause.c:600-660, parse_relation.c:1895).
func TestUnnestColumnDefinitionList(t *testing.T) {
	s := open(t, nil)
	const only = `a column definition list is only allowed for functions returning "record"`
	for _, c := range []struct {
		sql, msg, hint string
		pos            int
	}{
		{"SELECT * FROM unnest(ARRAY[1]) AS t(a int)", only, "", 37},
		{"SELECT * FROM unnest(ARRAY[1]) AS (a int)", only, "", 36},
		{"SELECT * FROM ROWS FROM (unnest(ARRAY[1]) AS (a int))", only, "", 47},
		{"SELECT * FROM generate_subscripts(ARRAY[1], 1) AS t(a int)", only, "", 53},
		{"SELECT * FROM unnest(ARRAY[1], ARRAY[2]) AS t(a int, b int)", "UNNEST() with multiple arguments cannot have a column definition list",
			"Use separate UNNEST() calls inside ROWS FROM(), and attach a column definition list to each one.", 47},
		{"SELECT * FROM unnest(ARRAY[1]) WITH ORDINALITY AS t(a int)", "WITH ORDINALITY cannot be used with a column definition list",
			"Put the column definition list inside ROWS FROM().", 53},
		{"SELECT * FROM ROWS FROM (unnest(ARRAY[1]), unnest(ARRAY[2])) AS t(a int, b int)",
			"ROWS FROM() with multiple functions cannot have a column definition list",
			"Put a separate column definition list for each function inside ROWS FROM().", 67},
		{"SELECT * FROM ROWS FROM (unnest(ARRAY[1]) AS (a int)) AS t(a int)", "multiple column definition lists are not allowed for the same function", "", 60},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error", c.sql)
			continue
		}
		if pe := errOf(t, err); pe.Code != pgerr.SyntaxError || pe.Message != c.msg || pe.Hint != c.hint || pe.Position != c.pos {
			t.Errorf("%s: %s %q hint %q at %d, want %s %q hint %q at %d", c.sql, pe.Code, pe.Message, pe.Hint, pe.Position, pgerr.SyntaxError, c.msg, c.hint, c.pos)
		}
	}
}
