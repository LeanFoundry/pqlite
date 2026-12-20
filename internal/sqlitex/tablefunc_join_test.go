package sqlitex

import (
	"strings"
	"testing"
)

// TestTableFunctionJoins: the arguments of a table function that name an earlier table of the FROM clause give
// per-row results under every kind of join, on the right of a LEFT JOIN, inside a correlated sub-select and in
// EXISTS, and an argument that is a COALESCE of a NULL column reaches Open as a value.
func TestTableFunctionJoins(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(n INTEGER)")
	exec(t, w, "INSERT INTO t VALUES (2),(0),(NULL),(3)")
	for _, c := range [][2]string{
		{"SELECT t.n, g.value FROM t CROSS JOIN gs(1, COALESCE(t.n, 0)) g ORDER BY 1, 2", "2|1,2|2,3|1,3|2,3|3"},
		{"SELECT t.n, g.value FROM t, gs(1, COALESCE(t.n, 0)) g ORDER BY 1, 2", "2|1,2|2,3|1,3|2,3|3"},
		{"SELECT t.n, g.value FROM t JOIN gs(1, COALESCE(t.n, 0)) g ON g.value > 1 ORDER BY 1, 2", "2|2,3|2,3|3"},
		{"SELECT t.n, g.value FROM t LEFT JOIN gs(1, COALESCE(t.n, 0)) g ON true ORDER BY 1, 2", "<nil>|<nil>,0|<nil>,2|1,2|2,3|1,3|2,3|3"},
		{"SELECT t.n, (SELECT sum(value) FROM gs(1, COALESCE(t.n, 0))) FROM t ORDER BY 1", "<nil>|<nil>,0|<nil>,2|3,3|6"},
		{"SELECT n FROM t WHERE EXISTS (SELECT 1 FROM gs(1, COALESCE(t.n, 0)) WHERE value = 3) ORDER BY 1", "3"},
	} {
		got, err := queryAll(w, c[0])
		if err != nil || strings.Join(got, ",") != c[1] {
			t.Errorf("%s: %v %v, want %s", c[0], got, err, c[1])
		}
	}
}
