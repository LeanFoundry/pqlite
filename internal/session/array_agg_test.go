package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestArrayAgg: array_agg with ORDER BY, DISTINCT and FILTER, per group and over everything, and ARRAY(sub-select),
// whose rows keep the order of the sub-select.
func TestArrayAgg(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ag_t (g int, x int, s text)")
	mustRun(t, s, "INSERT INTO ag_t VALUES (1, 3, 'c'), (1, 1, 'a'), (1, NULL, NULL), (2, 2, 'b'), (2, 2, 'b b'), (3, NULL, NULL)")
	for _, c := range [][2]string{
		{"SELECT array_agg(x ORDER BY x), array_agg(s ORDER BY s DESC) FROM ag_t", "{1,2,2,3,NULL,NULL}|{NULL,NULL,c,\"b b\",b,a}"},
		{"SELECT g, array_agg(x ORDER BY x NULLS FIRST) FROM ag_t GROUP BY g ORDER BY g", "1|{NULL,1,3}\n2|{2,2}\n3|{NULL}"},
		{"SELECT g, array_agg(DISTINCT x ORDER BY x) FROM ag_t GROUP BY g ORDER BY g", "1|{1,3,NULL}\n2|{2}\n3|{NULL}"},
		{"SELECT array_agg(x ORDER BY x) FILTER (WHERE x > 1), array_agg(x) FILTER (WHERE x > 100) FROM ag_t", "{2,2,3}|<null>"},
		{"SELECT array_agg(x), pg_typeof(array_agg(s)) FROM ag_t WHERE false", "<null>|text[]"},
		{"SELECT g, array_agg(x) FROM ag_t WHERE false GROUP BY g", ""},
		{"SELECT g FROM ag_t GROUP BY g HAVING array_agg(x ORDER BY x) = ARRAY[2, 2] ORDER BY g", "2"},
		{"SELECT ARRAY(SELECT x FROM ag_t WHERE x IS NOT NULL ORDER BY x DESC), ARRAY(SELECT s FROM ag_t WHERE false), ARRAY(SELECT x FROM ag_t ORDER BY x LIMIT 2)", "{3,2,2,1}|{}|{1,2}"},
		{"SELECT g, ARRAY(SELECT x FROM ag_t i WHERE i.g = o.g AND x IS NOT NULL ORDER BY x DESC) FROM (SELECT DISTINCT g FROM ag_t) o ORDER BY g", "1|{3,1}\n2|{2,2}\n3|{}"},
		{"SELECT ARRAY(VALUES (3), (1), (2)), pg_typeof(ARRAY(SELECT s FROM ag_t)), ARRAY(SELECT 'a')", "{3,1,2}|text[]|{a}"},
		{"SELECT x FROM ag_t WHERE x = ANY (ARRAY(SELECT x FROM ag_t WHERE g = 2)) ORDER BY x", "2\n2"},
	} {
		got := rowsOf(t, s, c[0])
		if strings.Join(got, "\n") != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	for _, c := range [][3]string{
		{"SELECT array_agg(ARRAY[x]) FROM ag_t", pgerr.FeatureNotSupported, "array_agg of arrays is not supported in pqlite yet"},
		{"SELECT ARRAY(SELECT ARRAY[x] FROM ag_t)", pgerr.FeatureNotSupported, "ARRAY(SELECT ...) over a column that is an array is not supported in pqlite yet"},
		{"SELECT ARRAY(SELECT x, s FROM ag_t)", pgerr.SyntaxError, "subquery must return only one column"},
		{"SELECT ARRAY(SELECT NULL::void)", pgerr.UndefinedObject, "could not find array type for data type void"},
		{"SELECT g, array_agg(x) FROM ag_t", pgerr.GroupingError, `column "ag_t.g" must appear in the GROUP BY clause or be used in an aggregate function`},
	} {
		_, err := run(s, c[0])
		wantErr(t, err, c[1], c[2])
	}
}

// TestArrayAggMem: the rows of array_agg count against pqlite.statement_mem, and a statement that outgrows it fails with
// 53200, as one with rows of the same size under the limit does not.
func TestArrayAggMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ag_m (s text)")
	mustRun(t, s, "INSERT INTO ag_m VALUES (repeat('x', 100))")
	for range 10 {
		mustRun(t, s, "INSERT INTO ag_m SELECT s FROM ag_m")
	}
	mustRun(t, s, "SET pqlite.statement_mem = '64kB'")
	for _, q := range []string{"SELECT array_agg(s) FROM ag_m", "SELECT ARRAY(SELECT s FROM ag_m)"} {
		_, err := run(s, q)
		wantErr(t, err, pgerr.OutOfMemory, "out of memory")
	}
	if got := rowsOf(t, s, "SELECT cardinality(array_agg(s)) FROM ag_m WHERE s IS NULL OR length(s) > 1000"); len(got) != 1 {
		t.Errorf("after the failures: %q", got)
	}
	mustRun(t, s, "RESET pqlite.statement_mem")
	if got := rowsOf(t, s, "SELECT cardinality(array_agg(s)), cardinality(ARRAY(SELECT s FROM ag_m)) FROM ag_m"); strings.Join(got, "") != "1024|1024" {
		t.Errorf("with the default limit: %q, want 1024|1024", got)
	}
}
