package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestFuncScan: a user function in FROM is a FuncScan step before the statement, which reads the temporary table that
// the step fills; Reads says that the statement reads a table, which a function that writes may not do. An argument
// that reads a column of the query, ROWS FROM and WITH ORDINALITY are 0A000.
func TestFuncScan(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE fs_t (id integer UNIQUE)`)
	e.ddl(`CREATE FUNCTION fs_f(n integer) RETURNS SETOF integer LANGUAGE sql AS 'SELECT n'`)
	for _, c := range []struct {
		sql   string
		reads bool
	}{
		{`SELECT * FROM fs_f(1)`, false},
		{`SELECT * FROM fs_t, fs_f(1)`, true},
		{`SELECT * FROM fs_f(1) WHERE EXISTS (SELECT 1 FROM fs_t)`, true},
		{`INSERT INTO fs_t SELECT * FROM fs_f(1)`, false},
		{`INSERT INTO fs_t SELECT fs_f.* FROM fs_f(1), fs_t`, true},
		{`UPDATE fs_t SET id = f FROM fs_f(1) AS f`, true},
		{`DELETE FROM fs_t USING fs_f(1) AS f WHERE id = f`, true},
		// a sub-select in the RETURNING of an INSERT reads a table too
		{`INSERT INTO fs_t SELECT * FROM fs_f(1) RETURNING id, (SELECT count(*) FROM fs_t)`, true},
		{`INSERT INTO fs_t SELECT * FROM fs_f(1) RETURNING id, (SELECT count(*) FROM pg_am)`, true},
		{`INSERT INTO fs_t SELECT * FROM fs_f(1) RETURNING id`, false},
		// so is one in the ON CONFLICT clause
		{`INSERT INTO fs_t SELECT * FROM fs_f(1) ON CONFLICT (id) DO UPDATE SET id = (SELECT count(*) FROM pg_am)`, true},
		{`INSERT INTO fs_t SELECT * FROM fs_f(1) ON CONFLICT (id) DO UPDATE SET id = 1 WHERE (SELECT count(*) FROM pg_am) > 0`, true},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		var scans []rewrite.FuncScan
		for _, st := range p.Steps {
			if f, ok := st.(rewrite.FuncScan); ok {
				scans = append(scans, f)
			}
		}
		if len(scans) != 1 || scans[0].NCols != 1 || !strings.HasPrefix(scans[0].Into, "pqlite_f") || scans[0].Reads != c.reads {
			t.Errorf("%s: FuncScan steps %+v, want one with 1 column and Reads %v", c.sql, scans, c.reads)
		}
	}
	for _, c := range []struct{ sql, want string }{
		{`SELECT * FROM fs_t, fs_f(fs_t.id)`, "a user function in FROM with an argument that reads a column of the query"},
		{`SELECT * FROM fs_f(1) WITH ORDINALITY`, "WITH ORDINALITY on a user function"},
		{`SELECT * FROM ROWS FROM (fs_f(1), fs_f(2))`, "ROWS FROM with a user function"},
	} {
		if _, err := e.plan(c.sql); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.sql, err, c.want)
		}
	}
}
