package rewrite_test

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// cubeKeys is the n group expressions x + 1 ... x + n of a CUBE over the column x.
func cubeKeys(n int) string {
	var keys []string
	for i := 1; i <= n; i++ {
		keys = append(keys, fmt.Sprintf("x + %d", i))
	}
	return strings.Join(keys, ", ")
}

// gsRows is a row source of the columns a (text), b and v, under the alias alias.
func gsRows(alias string) string {
	return `(VALUES ('x', 1, 10), ('x', 2, 20), ('y', 1, 5), (NULL, 3, 1)) AS ` + alias + `(a, b, v)`
}

// TestGroupingSetsRun: the rows that queries with grouping sets give when they run, each row as the
// text of its columns.
func TestGroupingSetsRun(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, want string }{
		// A column outside the set is NULL, GROUPING() is the bit mask of the set, and a set that is given
		// twice gives its rows twice.
		{`SELECT a, sum(v), grouping(a) FROM ` + gsRows("t") + ` GROUP BY GROUPING SETS ((a), (a), ()) ORDER BY 3, 1 NULLS FIRST`,
			`[<nil> 1 0] [<nil> 1 0] [x 30 0] [x 30 0] [y 5 0] [y 5 0] [<nil> 36 1]`},
		{`SELECT a, b, sum(v), grouping(b, a) FROM ` + gsRows("t") + ` GROUP BY CUBE (a, b) HAVING sum(v) > 15 ORDER BY 4`,
			`[x 2 20 0] [<nil> 2 20 1] [x <nil> 30 2] [<nil> <nil> 36 3]`},
		// The empty set gives its row with no input too, the other sets none.
		{`SELECT count(*), sum(v), grouping(a) FROM ` + gsRows("t") + ` WHERE false GROUP BY GROUPING SETS ((), (a))`, `[0 <nil> 1]`},
		{`SELECT count(*) FROM ` + gsRows("t") + ` WHERE false GROUP BY ROLLUP (a, b)`, `[0]`},
		{`SELECT a FROM ` + gsRows("t") + ` WHERE false GROUP BY a, ROLLUP (b)`, ``},
		// A sub-select with grouping sets reads the row of the outer query.
		{`SELECT b, (SELECT max(t2.v) FROM ` + gsRows("t2") + ` WHERE t2.b = t.b GROUP BY ROLLUP (t2.a) ORDER BY 1 DESC LIMIT 1) FROM ` + gsRows("t") + ` ORDER BY 1, 2`,
			`[1 10] [1 10] [2 20] [3 1]`},
		// GROUPING of the outer query inside a sub-select, in the select list, in HAVING and under a VALUES row.
		{`SELECT a, (SELECT grouping(t.a)) FROM ` + gsRows("t") + ` GROUP BY ROLLUP (a) ORDER BY 1, 2`,
			`[x 0] [y 0] [<nil> 0] [<nil> 1]`},
		{`SELECT a, count(*) FROM ` + gsRows("t") + ` GROUP BY ROLLUP (a) HAVING EXISTS (SELECT 1 WHERE grouping(a) = 1)`, `[<nil> 4]`},
		{`SELECT (SELECT grouping(v1)) FROM (VALUES ((SELECT 1))) v(v1) GROUP BY CUBE (v1) ORDER BY 1`, `[0] [1]`},
		// A grouped constant is NULL in the rows of the set that does not group by it, and ORDER BY sees that.
		{`SELECT 1 AS one, count(*) FROM ` + gsRows("t") + ` GROUP BY ROLLUP (one) ORDER BY one NULLS FIRST`, `[<nil> 4] [1 4]`},
		// Each empty set gives a row over an input without rows.
		{`SELECT a, count(*) FROM ` + gsRows("t") + ` WHERE false GROUP BY GROUPING SETS ((a), (), ())`, `[<nil> 0] [<nil> 0]`},
		{`SELECT count(*) FROM ` + gsRows("t") + ` WHERE false GROUP BY GROUPING SETS ((), (), ())`, `[0] [0] [0]`},
		{`SELECT count(*) FROM ` + gsRows("t") + ` GROUP BY GROUPING SETS ((), ())`, `[4] [4]`},
		// GROUP BY DISTINCT keeps the set (a, b) once, whichever way it is written.
		{`SELECT count(*) FROM ` + gsRows("t") + ` GROUP BY DISTINCT GROUPING SETS ((a, b), (b, a))`, `[1] [1] [1] [1]`},
		{`SELECT count(*) FROM ` + gsRows("t") + ` GROUP BY DISTINCT ROLLUP (a, b), ROLLUP (b, a)`, `[1] [1] [1] [1] [2] [1] [1] [1] [2] [1] [4]`},
		// A key of type numeric groups 1.0 and 1.00 together.
		{`SELECT count(*), grouping(n) FROM (VALUES (1.0), (1.00)) AS t(n) GROUP BY ROLLUP (n) ORDER BY 2`, `[2 0] [2 1]`},
		// More sets than one compound SELECT holds: 4096 of them over 2 rows, 2 rows for each set but
		// the empty one, which has 1.
		{`SELECT count(*) FROM (SELECT count(*) FROM (VALUES (1), (2)) AS t(x) GROUP BY CUBE (` + cubeKeys(12) + `))`, `[8191]`},
	} {
		p, err := h.plan(t, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		var got []string
		for _, s := range p.Steps {
			rows, err := h.run(s.(rewrite.ExecSQL).SQL)
			if err != nil {
				t.Errorf("%.100s: %v", c.sql, err)
			}
			for _, r := range rows {
				got = append(got, fmt.Sprint(textRow(r)))
			}
		}
		if g := strings.Join(got, " "); g != c.want {
			t.Errorf("%.100s:\n got: %s\nwant: %s", c.sql, g, c.want)
		}
	}
}

// textRow is the columns of a row, a byte string as text.
func textRow(r []driver.Value) []any {
	out := make([]any, len(r))
	for i, v := range r {
		if b, ok := v.([]byte); ok {
			v = string(b)
		}
		out[i] = v
	}
	return out
}

// TestGroupingSetsLimit: PostgreSQL's limit of 4096 grouping sets, and that of 12 columns in a CUBE.
func TestGroupingSetsLimit(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT count(*) FROM (VALUES (1)) AS t(x) GROUP BY CUBE (` + cubeKeys(12) + `), GROUPING SETS ((x), ())`, "54001", "too many grouping sets present (maximum 4096)"},
		{`SELECT count(*) FROM (VALUES (1)) AS t(x) GROUP BY CUBE (` + cubeKeys(13) + `)`, "54011", "CUBE is limited to 12 elements"},
	} {
		_, err := h.plan(t, c.sql)
		if err == nil || sqlstate(err) != c.code || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%.60s:\n got: %v\nwant: %s %s", c.sql, err, c.code, c.msg)
		}
	}
}

// TestGroupingSetsView: a view whose query has GROUPING() in a sub-select reads back with its references.
func TestGroupingSetsView(t *testing.T) {
	e := newDMLEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.ddl(`CREATE TABLE gs_t (a text, v integer)`)
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.table("gs_t")+` (c1, c2) VALUES ('x', 1), ('x', 2), ('y', 4)`); err != nil {
		t.Fatal(err)
	}
	e.ddl(`CREATE VIEW gs_v AS SELECT a, (SELECT grouping(t.a)) AS g, sum(v) AS s FROM gs_t t GROUP BY ROLLUP (a)`)
	p, err := e.plan(`SELECT a, g, s FROM gs_v ORDER BY g, a`)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.x.Conn.Query(context.Background(), p.Steps[0].(rewrite.ExecSQL).SQL)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for {
		dest := make([]driver.Value, len(rows.Columns()))
		if err := rows.Next(dest); err != nil {
			break
		}
		got = append(got, fmt.Sprint(textRow(dest)))
	}
	if g, want := strings.Join(got, " "), "[x 0 3] [y 0 4] [<nil> 1 7]"; g != want {
		t.Errorf("got %s, want %s", g, want)
	}
}
