package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestJsonTableEmit: a JSON_TABLE comes out as a row set (srf_rows) of what its columns give over the rows of helper -72,
// which makes one row for each row of the plan from the document, the number of its columns, the plan as JSON and the
// PASSING variables. A column is helper -69 over the item of its scan, NULL where the scan has none; FOR ORDINALITY is
// the ordinal of the scan.
func TestJsonTableEmit(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE jt_t (id integer, js jsonb)`)
	repl := strings.NewReplacer("{t}", e.table("jt_t"))
	for _, c := range []struct{ sql, want string }{
		{`SELECT * FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (n FOR ORDINALITY, v int PATH '$')) jt`,
			`SELECT r1_1.c1 AS c1, r1_1.c2 AS c2 FROM temp.srf_rows4(COALESCE((SELECT pga(-32, c1, c2) FROM (SELECT pqlite_j1.c1 AS c1, CASE WHEN pqlite_j1.c2 IS NULL THEN NULL ELSE pgi(-69, 2, 0, 1, 1, 23, -1, 'v', pqlite_j1.c2, '$', 0, 0, NULL, 0, 0, NULL) END AS c2 FROM temp.srf_rows4(COALESCE(pgv(-72, '[1]', 2, '{"p":"$[*]","i":1,"o":0}'), 0)) AS pqlite_j1)), 0)) AS r1_1`},
		{`SELECT v FROM jt_t, JSON_TABLE(js, '$' PASSING id AS x COLUMNS (v int PATH '$.v')) jt`,
			`SELECT r1_2.c1 AS c1 FROM {t} AS r1_1 CROSS JOIN temp.srf_rows4(COALESCE((SELECT pga(-32, c1) FROM (SELECT CASE WHEN pqlite_j1.c1 IS NULL THEN NULL ELSE pgi(-69, 2, 0, 1, 1, 23, -1, 'v', pqlite_j1.c1, '$."v"', 0, 0, NULL, 0, 0, NULL, 'x', 23, r1_1.c1) END AS c1 FROM temp.srf_rows4(COALESCE(pgv(-72, r1_1.c2, 1, '{"p":"$","i":0,"o":-1}', 'x', 23, r1_1.c1), 0)) AS pqlite_j1)), 0)) AS r1_2`},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		got := p.Steps[0].(rewrite.ExecSQL).SQL
		if want := repl.Replace(c.want); got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}
}
