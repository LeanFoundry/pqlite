package session

import (
	"strings"
	"testing"
)

// TestVectorCompare: equality, ordering and grouping of oidvector and int2vector, as the index reflection of
// Rails and pg_proc.proargtypes need them. The expected values are those of PostgreSQL 18.7 on pg_proc, pg_index
// and literals.
func TestVectorCompare(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE vec_t (a int, b int, c int)")
	mustRun(t, s, "CREATE INDEX vec_ab ON vec_t (a, b)")
	mustRun(t, s, "CREATE UNIQUE INDEX vec_c ON vec_t (c)")
	for _, c := range [][2]string{
		{"SELECT count(*) FROM pg_proc WHERE proargtypes = '23 23'::oidvector", "39"},
		{"SELECT count(DISTINCT proargtypes) FROM pg_proc WHERE proargtypes < '23 23'::oidvector", "145"},
		{"SELECT '2'::oidvector > '1 3'::oidvector, '2'::oidvector < '1 3'::oidvector, '1 2'::oidvector <> '1 2'::oidvector", "f|t|f"},
		{"SELECT '2'::int2vector > '1 3'::int2vector, '1 2'::int2vector = '1 2'::int2vector, '1 2'::int2vector <> '1 3'::int2vector", "t|t|t"},
		{"SELECT v FROM (VALUES ('2'::oidvector), ('1 3'), ('1'), ('')) t(v) ORDER BY v", ",1,2,1 3"},
		{"SELECT v FROM (VALUES ('2'::int2vector), ('1 3'), ('1'), ('')) t(v) ORDER BY v", ",1,1 3,2"},
		{"SELECT count(*) FROM (SELECT '1 2'::oidvector UNION SELECT '1 2' UNION SELECT '1 3') u", "2"},
		{"SELECT i.relname, d.indisunique, d.indkey FROM pg_index d JOIN pg_class i ON i.oid = d.indexrelid " +
			"WHERE d.indrelid = 'vec_t'::regclass ORDER BY i.relname", "vec_ab|f|1 2,vec_c|t|3"},
		{"SELECT DISTINCT i.relname, d.indisunique, d.indkey FROM pg_index d JOIN pg_class i ON i.oid = d.indexrelid " +
			"WHERE d.indrelid = 'vec_t'::regclass ORDER BY i.relname", "vec_ab|f|1 2,vec_c|t|3"},
		{"SELECT indkey, count(*) FROM pg_index WHERE indrelid = 'vec_t'::regclass GROUP BY indkey ORDER BY indkey DESC", "3|1,1 2|1"},
		{"SELECT GREATEST('1 2'::oidvector, '3'::oidvector), LEAST('1 2'::int2vector, '1'::int2vector)", "1 2|1"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s\n got %s\nwant %s", c[0], got, c[1])
		}
	}
}
