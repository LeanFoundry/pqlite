package session

import (
	"strings"
	"testing"
)

// TestArrayCompare: =, <>, <, >, <=, >=, ORDER BY, GROUP BY, DISTINCT, UNION and GREATEST over arrays, which
// compare as array_cmp does (a NULL element after every value, a shorter array first).
func TestArrayCompare(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ar_c (id int, a int[], t text[])")
	mustRun(t, s, "INSERT INTO ar_c VALUES (1, '{1,2}', '{a,b}'), (2, '{1,2,3}', '{a}'), (3, '{1,NULL}', '{a,b}'), (4, '{}', NULL), (5, '{1,2}', '{b}'), (6, NULL, '{a}'), (7, '{2}', '{}')")
	for _, c := range [][2]string{
		{"SELECT '{1,2}'::int[] = '{1,2}', '{1,2}'::int[] <> '{1,2}', '{1,2}'::int[] = '{1,2,3}', '[0:1]={1,2}'::int[] = '{1,2}'", "t|f|f|f"},
		{"SELECT '{1,2}'::int[] < '{1,2,3}', '{1,NULL}'::int[] > '{1,2}', '{1,NULL}'::int[] = '{1,NULL}', '{2}'::int[] > '{1,9,9}'", "t|t|t|t"},
		{"SELECT '{}'::int[] < '{1}', '{}'::int[] <= '{}', '{{1,2}}'::int[] > '{1,2}', '{{1,2}}'::int[] >= '{{1,2}}'", "t|t|t|t"},
		{"SELECT id FROM ar_c WHERE a = '{1,2}' ORDER BY id", "1\n5"},
		{"SELECT id FROM ar_c WHERE a > '{1,2}' ORDER BY id", "2\n3\n7"},
		{"SELECT id FROM ar_c ORDER BY a, id", "4\n1\n5\n2\n3\n7\n6"},
		{"SELECT id FROM ar_c ORDER BY a DESC NULLS LAST, id", "7\n3\n2\n1\n5\n4\n6"},
		{"SELECT id FROM ar_c ORDER BY t DESC, id", "4\n5\n1\n3\n2\n6\n7"},
		{"SELECT t, count(*) FROM ar_c GROUP BY t ORDER BY t", "{}|1\n{a}|2\n{a,b}|2\n{b}|1\n<null>|1"},
		{"SELECT DISTINCT a FROM ar_c ORDER BY a", "{}\n{1,2}\n{1,2,3}\n{1,NULL}\n{2}\n<null>"},
		{"SELECT a FROM ar_c WHERE id < 3 UNION SELECT a FROM ar_c WHERE id = 5 ORDER BY 1", "{1,2}\n{1,2,3}"},
		{"SELECT count(DISTINCT a) FROM ar_c", "5"},
		{"SELECT a FROM ar_c WHERE id < 4 INTERSECT SELECT a FROM ar_c WHERE id IN (1, 3, 4) ORDER BY 1", "{1,2}\n{1,NULL}"},
		{"SELECT a FROM ar_c EXCEPT SELECT a FROM ar_c WHERE id IN (1, 2, 3, 4) ORDER BY 1", "{2}\n<null>"},
		{"SELECT GREATEST(a, '{1,3}'), LEAST(a, '{1,3}') FROM ar_c WHERE id = 1", "{1,3}|{1,2}"},
		{"SELECT '{1.0}'::numeric[] = '{1.00}', '{1.0}'::numeric[] < '{1.5}', '{a ,b}'::bpchar[] = '{a,b }', '{NaN}'::float8[] = '{NaN}', '{0}'::float8[] = '{-0}'", "t|t|t|t|t"},
		{"SELECT '{a}'::text[] < '{b}', '{\"a\\\\000\"}'::bytea[] > '{a}', ARRAY['x', 'y'] = ARRAY['x', 'y']", "t|t|t"},
		{"SELECT id FROM ar_c WHERE a IN ('{1,2}', '{2}') ORDER BY id", "1\n5\n7"},
	} {
		got := rowsOf(t, s, c[0])
		if strings.Join(got, "\n") != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	for _, c := range [][2]string{
		{"SELECT '{1}'::int[] = '{a}'::text[]", "operator does not exist: integer[] = text[]"},
		{"CREATE INDEX ON ar_c (a)", "indexes on type integer[] are not supported in pqlite yet"},
	} {
		if _, err := run(s, c[0]); err == nil || errOf(t, err).Message != c[1] {
			t.Errorf("%s: %v, want %q", c[0], err, c[1])
		}
	}
}
