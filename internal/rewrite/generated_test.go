package rewrite_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestGeneratedSQL: a stored generated column is never written, because SQLite computes it: it is not in the
// column list of an INSERT, nor in the SET list of an UPDATE, and it can be given DEFAULT only
// (rewriteTargetListIU, rewriteHandler.c:957). {g} stands for the SQLite name of the table gn_t.
func TestGeneratedSQL(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE gn_t (id int PRIMARY KEY, a int, g int GENERATED ALWAYS AS (a * 2) STORED, b text)`)
	repl := strings.NewReplacer("{g}", e.table("gn_t"))
	for _, c := range []struct{ sql, want string }{
		{`INSERT INTO gn_t (id, a, b) VALUES (1, 2, 'x')`, `INSERT INTO {g} (c1, c2, c4) VALUES (1, 2, 'x')`},
		{`INSERT INTO gn_t VALUES (1, 2, DEFAULT, 'x')`, `INSERT INTO {g} (c1, c2, c4) VALUES (1, 2, 'x')`},
		{`INSERT INTO gn_t (id, g) VALUES (1, DEFAULT)`, `INSERT INTO {g} (c1, c2, c4) VALUES (1, NULL, NULL)`},
		{`INSERT INTO gn_t VALUES (1, 2, 3, 'x')`, `ERROR 428C9`},
		{`INSERT INTO gn_t OVERRIDING SYSTEM VALUE VALUES (1, 2, 3, 'x')`, `ERROR 428C9`},
		{`INSERT INTO gn_t OVERRIDING USER VALUE VALUES (1, 2, 3, 'x')`, `ERROR 428C9`},
		{`INSERT INTO gn_t VALUES (1, 2, DEFAULT, 'x'), (2, 3, 4, 'y')`, `ERROR 428C9`},
		{`INSERT INTO gn_t (id, a, g) SELECT 1, 2, 3`, `ERROR 428C9`},
		{`INSERT INTO gn_t VALUES (1, 2, DEFAULT, 'x'), (2, 3, DEFAULT, 'y')`,
			`INSERT INTO {g} (c1, c2, c4) SELECT r1_2.c1, r1_2.c2, r1_2.c4 FROM (SELECT column1 AS c1, column2 AS c2, column3 AS c3, column4 AS c4 FROM (VALUES (1, 2, NULL, 'x'), (2, 3, NULL, 'y'))) AS r1_2`},
		{`UPDATE gn_t SET a = 5`, `UPDATE {g} AS r1_1 SET c2 = 5`},
		{`UPDATE gn_t SET g = 5`, `ERROR 428C9`},
		{`UPDATE gn_t SET g = DEFAULT, b = 'z'`, `UPDATE {g} AS r1_1 SET c4 = 'z'`},
		// An UPDATE that sets nothing else keeps its rows, which it counts and returns, by assigning a column to itself.
		{`UPDATE gn_t SET g = DEFAULT`, `UPDATE {g} AS r1_1 SET c1 = r1_1.c1`},
		{`INSERT INTO gn_t (id, a) VALUES (1, 2) ON CONFLICT (id) DO UPDATE SET g = DEFAULT`,
			`INSERT INTO {g} AS r1_1 (c1, c2, c4) VALUES (1, 2, NULL) ON CONFLICT (c1) DO UPDATE SET c1 = r1_1.c1 WHERE CASE WHEN pgv(-44, r1_1.rowid) THEN 0 WHEN (1) THEN pgv(-45, r1_1.rowid) ELSE 0 END`},
		{`INSERT INTO gn_t (id, a) VALUES (1, 2) ON CONFLICT (id) DO UPDATE SET g = 3`, `ERROR 428C9`},
	} {
		want := repl.Replace(c.want)
		if strings.HasPrefix(want, "ERROR ") {
			if _, err := e.plan(c.sql); err == nil || !strings.HasPrefix(want, "ERROR "+sqlstate(err)) {
				t.Errorf("%s: error %v, want %s", c.sql, err, want)
			}
			continue
		}
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if got := p.Steps[len(p.Steps)-1].(rewrite.ExecSQL).SQL; got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}

	for _, c := range []struct{ sql, msg string }{
		{`INSERT INTO gn_t VALUES (1, 2, 3, 'x')`, `cannot insert a non-DEFAULT value into column "g"`},
		{`INSERT INTO gn_t OVERRIDING SYSTEM VALUE VALUES (1, 2, 3, 'x')`, `cannot insert a non-DEFAULT value into column "g"`},
		{`UPDATE gn_t SET g = 5`, `column "g" can only be updated to DEFAULT`},
	} {
		_, err := e.plan(c.sql)
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != pgerr.GeneratedAlways || pe.Message != c.msg || pe.Detail != `Column "g" is a generated column.` || pe.Hint != "" {
			t.Errorf("%s: error %+v, want 428C9 %q DETAIL %q", c.sql, err, c.msg, `Column "g" is a generated column.`)
		}
	}
}
