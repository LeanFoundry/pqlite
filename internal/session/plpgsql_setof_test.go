package session

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestPLSetof: a function that returns a set, by RETURN QUERY or by a SQL body, read in FROM.
func TestPLSetof(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE pls_t (id int, grp text);
		INSERT INTO pls_t VALUES (1,'a'),(2,'a'),(3,'b');
		CREATE FUNCTION pls_rows(n int) RETURNS SETOF pls_t LANGUAGE plpgsql AS $$
		BEGIN
			RETURN QUERY SELECT * FROM pls_t WHERE id <= n ORDER BY id;
			RETURN QUERY SELECT 99, 'z';
		END $$;
		CREATE FUNCTION pls_tab(g text) RETURNS TABLE (id int, grp text) LANGUAGE plpgsql AS $$
		BEGIN RETURN QUERY SELECT t.id, t.grp FROM pls_t t WHERE t.grp = g ORDER BY t.id; END $$;
		CREATE FUNCTION pls_out(a int, OUT b int, OUT c text) LANGUAGE plpgsql AS $$
		BEGIN b := a * 2; c := 'x' || a; END $$;
		CREATE FUNCTION pls_sql(n int) RETURNS SETOF int LANGUAGE sql AS $$ SELECT id FROM pls_t WHERE id <= n ORDER BY id $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT * FROM pls_rows(2)`), [][]string{{"1", "a"}, {"2", "a"}, {"99", "z"}})
	assertRows(t, rowsText(t, s, `SELECT id FROM pls_tab('a')`), [][]string{{"1"}, {"2"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM pls_out(4)`), [][]string{{"8", "x4"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM pls_sql(3)`), [][]string{{"1"}, {"2"}, {"3"}})
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pls_sql(3) f(x) JOIN pls_t ON pls_t.id = f.x`), [][]string{{"3"}})
}

// TestPLSetofContexts: a set-returning function in the source of an INSERT, in a function that is itself read in FROM, and
// run twice from the plan cache; in the select list it is 0A000.
func TestPLSetofContexts(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plc_t (id int PRIMARY KEY, grp text);
		CREATE FUNCTION plc_src(n int) RETURNS TABLE (id int, grp text) LANGUAGE plpgsql AS $$
		BEGIN RETURN QUERY SELECT x, 'g' || x FROM unnest(ARRAY[1,2,3,4]) x WHERE x <= n; END $$;
		CREATE FUNCTION plc_outer(n int) RETURNS SETOF int LANGUAGE plpgsql AS $$
		BEGIN RETURN QUERY SELECT s.id * 10 FROM plc_src(n) s; END $$;
	`)
	mustRun(t, s, `INSERT INTO plc_t SELECT * FROM plc_src(3)`)
	assertRows(t, rowsText(t, s, `SELECT id, grp FROM plc_t ORDER BY id`), [][]string{{"1", "g1"}, {"2", "g2"}, {"3", "g3"}})
	wantSQLErr(t, s, `INSERT INTO plc_t SELECT * FROM plc_src(2)`, "23505", `duplicate key value violates unique constraint "plc_t_pkey"`)
	assertRows(t, rowsText(t, s, `SELECT * FROM plc_outer(2)`), [][]string{{"10"}, {"20"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM plc_outer(3)`), [][]string{{"10"}, {"20"}, {"30"}})
	wantSQLErr(t, s, `SELECT plc_src(2)`, "0A000", "set-returning function plc_src is not supported in pqlite yet")
}

// TestUserFunctionPlan: a user function in FROM is a FuncScan step before the statement, which reads the table that the
// step fills; an argument that reads a column of the query is 0A000.
func TestUserFunctionPlan(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ufp_t (id int);
		CREATE FUNCTION ufp_f(a int, b int) RETURNS SETOF int LANGUAGE sql AS $$ SELECT a + b $$;
	`)
	plan := func(sql string) (*rewrite.Plan, error) {
		stmts, err := parser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		var p *rewrite.Plan
		ctx := context.Background()
		err = s.withSnapshot(ctx, func(x *stmtEnv) error {
			var err error
			p, err = s.plan(ctx, x, stmt{sql, 0, stmts[0].Node}, nil)
			return err
		})
		return p, err
	}
	p, err := plan(`SELECT * FROM ufp_f(1, 2)`)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 {
		t.Fatalf("%d steps, want 2: %+v", len(p.Steps), p.Steps)
	}
	fs, ok := p.Steps[0].(rewrite.FuncScan)
	if !ok || fs.Into != "pqlite_f1" || fs.NCols != 1 || len(fs.Args) != 0 || !strings.HasPrefix(fs.Select, "SELECT ") {
		t.Errorf("step 0 is %+v", p.Steps[0])
	}
	if q, ok := p.Steps[1].(rewrite.ExecSQL); !ok || !strings.Contains(q.SQL, "temp.pqlite_f1") || !q.Returns {
		t.Errorf("step 1 is %+v", p.Steps[1])
	}
	_, err = plan(`SELECT * FROM ufp_t, ufp_f(ufp_t.id, 1)`)
	wantErr(t, err, "0A000", "a user function in FROM with an argument that reads a column of the query is not supported in pqlite yet")
}
