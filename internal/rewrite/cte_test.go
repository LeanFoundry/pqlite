package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestCTENamesByDepth: the common table expressions of a statement that a SQL function runs are named by the call
// depth, as its temp tables are (Rewriter.TempDepth), so that they never meet those of the statement that called it.
func TestCTENamesByDepth(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE cd_t (id integer)`)
	for _, c := range []struct {
		depth     int
		sql, want string
	}{
		{0, `WITH c AS (SELECT id FROM cd_t) SELECT id FROM c`, "WITH pqlite_c1 AS"},
		{1, `WITH c AS (SELECT id FROM cd_t) SELECT id FROM c`, "WITH pqlite_n1_c1 AS"},
		{2, `WITH c AS (SELECT id FROM cd_t) SELECT id FROM c`, "WITH pqlite_n2_c1 AS"},
		// a recursive item of an INSERT is written out at its reference
		{0, `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 3) INSERT INTO cd_t SELECT n FROM r`, "WITH RECURSIVE pqlite_c"},
		{1, `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 3) INSERT INTO cd_t SELECT n FROM r`, "WITH RECURSIVE pqlite_n1_c"},
	} {
		e.rw.TempDepth = c.depth
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("depth %d: %s: %v", c.depth, c.sql, err)
			continue
		}
		found := false
		for _, st := range p.Steps {
			if x, ok := st.(rewrite.ExecSQL); ok && strings.Contains(x.SQL, c.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("depth %d: %s: no step has %q: %v", c.depth, c.sql, c.want, p.Steps)
		}
	}
}
