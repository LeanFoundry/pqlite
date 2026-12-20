package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

// TestCreateFunctionCostRows: COST is stored in procost, ROWS is refused for a function that returns no set, and each
// message and value is the one PostgreSQL 18.7 gives.
func TestCreateFunctionCostRows(t *testing.T) {
	t.Cleanup(pgfunc.ResetBoundC)
	s := open(t, nil)
	runAll(t, s,
		"CREATE FUNCTION fc1(int) RETURNS int LANGUAGE sql COST 5 AS 'select 1'",
		"CREATE FUNCTION fc2(int) RETURNS int LANGUAGE sql AS 'select 1'",
		"CREATE FUNCTION fc3(int) RETURNS int LANGUAGE sql COST 1e3 AS 'select 1'",
		"CREATE FUNCTION fc4(int) RETURNS int LANGUAGE sql COST 0.5 AS 'select 1'",
		"CREATE FUNCTION fc5(int) RETURNS int LANGUAGE sql COST 1.4999 AS 'select 1'",
		"CREATE FUNCTION fc6(int8, int8) RETURNS int8 AS 'sessfunc', 'add2' LANGUAGE C STRICT",
		"CREATE FUNCTION fc7(int8, int8) RETURNS int8 AS 'sessfunc', 'add2' LANGUAGE C COST 7",
		"CREATE FUNCTION fc8(int) RETURNS SETOF int LANGUAGE sql AS 'select 1'",
		"CREATE FUNCTION fc9(int) RETURNS SETOF int LANGUAGE sql ROWS 5 AS 'select 1'")
	wantOne(t, s, "SELECT proname, procost, prorows, proretset FROM pg_proc WHERE proname = 'fc1'", "fc1|5|0|f")
	for _, c := range []struct{ name, want string }{
		{"fc2", "100|0"}, {"fc3", "1000|0"}, {"fc4", "0.5|0"}, {"fc5", "1.4999|0"}, {"fc6", "1|0"}, {"fc7", "7|0"}, {"fc8", "100|1000"}, {"fc9", "100|5"},
	} {
		wantOne(t, s, "SELECT procost, prorows FROM pg_proc WHERE proname = '"+c.name+"'", c.want)
	}

	// CREATE OR REPLACE sets COST again: without the option it is the default.
	mustRun(t, s, "CREATE OR REPLACE FUNCTION fc1(int) RETURNS int LANGUAGE sql AS 'select 2'")
	wantOne(t, s, "SELECT procost FROM pg_proc WHERE proname = 'fc1'", "100")
	mustRun(t, s, "CREATE OR REPLACE FUNCTION fc1(int) RETURNS int LANGUAGE sql COST 2.5 AS 'select 2'")
	wantOne(t, s, "SELECT procost FROM pg_proc WHERE proname = 'fc1'", "2.5")

	for _, c := range []struct{ sql, code, msg string }{
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql ROWS 5 AS 'select 1'", "22023", "ROWS is not applicable when function does not return a set"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql ROWS 5 COST 5 AS 'select 1'", "22023", "ROWS is not applicable when function does not return a set"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql COST 0 AS 'select 1'", "22023", "COST must be positive"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql COST -1 AS 'select 1'", "22023", "COST must be positive"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql ROWS 0 AS 'select 1'", "22023", "ROWS must be positive"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql ROWS -1 AS 'select 1'", "22023", "ROWS must be positive"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql COST 2 COST 3 AS 'select 1'", "42601", "conflicting or redundant options"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql ROWS 3 ROWS 4 AS 'select 1'", "42601", "conflicting or redundant options"},
		{"CREATE FUNCTION fe(int) RETURNS int LANGUAGE sql COST 'x' AS 'select 1'", "42601", `syntax error at or near "'x'"`},
	} {
		wantSQLErr(t, s, c.sql, c.code, c.msg)
	}
	wantOne(t, s, "SELECT count(*) FROM pg_proc WHERE proname = 'fe'", "0")
}
