package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestWholeRowColumn: a whole row is a result column of the top-level SELECT, typed as the row type of a table or as
// RECORD for anything else, and ORDER BY on another column still works.
func TestWholeRowColumn(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE wr_d (id integer, t text)`)
	repl := strings.NewReplacer("{t}", e.table("wr_d"))
	for _, c := range []struct {
		sql, want string
		record    bool // the type is RECORD, not the row type of wr_d
	}{
		{`SELECT s FROM (SELECT id, t FROM wr_d) s ORDER BY s.id`,
			`SELECT pgi(-60, x'010217026964190174', r1_1.c1, r1_1.c2) AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {t} AS r2_1) AS r1_1 ORDER BY r1_1.c1 NULLS LAST`, true},
		{`SELECT d FROM wr_d d`,
			`SELECT pgi(-60, x'010217026964190174', r1_1.c1, r1_1.c2) AS c1 FROM {t} AS r1_1`, false},
		{`SELECT x FROM (VALUES (1, '')) x`,
			`SELECT pgi(-60, x'01021707636f6c756d6e311907636f6c756d6e32', r1_1.c1, r1_1.c2) AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM (SELECT column1 AS c1, column2 AS c2 FROM (VALUES (1, ''))) AS r2_1) AS r1_1`, true},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if got, want := p.Steps[0].(rewrite.ExecSQL).SQL, repl.Replace(c.want); got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
		if len(p.Result) == 0 || !p.Result[0].Row || (p.Result[0].Type == 2249) != c.record {
			t.Errorf("%s: result %+v", c.sql, p.Result)
		}
	}
}
