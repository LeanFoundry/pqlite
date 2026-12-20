package analyze

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestExpandGroupingSets: the sets that GROUP BY items stand for, by the sort group references of the
// columns oid (1) and amname (2), as PostgreSQL's expand_grouping_sets gives them.
func TestExpandGroupingSets(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		groupBy string
		want    string
	}{
		{"ROLLUP (oid, amname)", "[[] [1] [1 2]]"},
		{"CUBE (oid, amname)", "[[] [1] [2] [1 2]]"},
		{"GROUPING SETS ((amname, oid), (oid), ())", "[[] [2] [1 2]]"},
		// A column repeated in a set is dropped, and a set given twice is kept.
		{"GROUPING SETS ((oid, oid, amname), (oid, amname))", "[[1 2] [1 2]]"},
		{"oid, ROLLUP (amname)", "[[1] [1 2]]"},
		{"ROLLUP (oid), ROLLUP (amname)", "[[] [1] [2] [1 2]]"},
		{"GROUPING SETS (oid, amname), GROUPING SETS (oid, ())", "[[1] [1] [2] [2 1]]"},
	} {
		q := analyzeGroupBy(t, a, tc.groupBy)
		if got := fmt.Sprint(ExpandGroupingSets(q.GroupingSets, q.GroupDistinct, -1)); got != tc.want {
			t.Errorf("GROUP BY %s: got %s, want %s", tc.groupBy, got, tc.want)
		}
	}
	// DISTINCT drops the sets that equal the one before them.
	q := analyzeGroupBy(t, a, "DISTINCT GROUPING SETS ((oid, amname), (oid, amname), ROLLUP ((oid, amname)))")
	if !q.GroupDistinct {
		t.Error("GROUP BY DISTINCT: GroupDistinct is not set")
	}
	if got, want := fmt.Sprint(ExpandGroupingSets(q.GroupingSets, q.GroupDistinct, -1)), "[[] [1 2]]"; got != want {
		t.Errorf("GROUP BY DISTINCT: got %s, want %s", got, want)
	}
	// DISTINCT puts each set in order first: (a, b) and (b, a) are one set, and the crossed rollups are 4 sets.
	for _, tc := range []struct{ groupBy, want string }{
		{"DISTINCT GROUPING SETS ((oid, amname), (amname, oid), ())", "[[] [1 2]]"},
		{"DISTINCT ROLLUP (oid, amname), ROLLUP (amname, oid)", "[[] [1] [2] [1 2]]"},
	} {
		q := analyzeGroupBy(t, a, tc.groupBy)
		if got := fmt.Sprint(ExpandGroupingSets(q.GroupingSets, q.GroupDistinct, -1)); got != tc.want {
			t.Errorf("GROUP BY %s: got %s, want %s", tc.groupBy, got, tc.want)
		}
	}
	// More sets than the limit give nil.
	q = analyzeGroupBy(t, a, "CUBE (oid, amname)")
	if got := ExpandGroupingSets(q.GroupingSets, false, 3); got != nil {
		t.Errorf("limit 3: got %v, want nil", got)
	}
	// A single set that is not empty is a plain GROUP BY.
	if q := analyzeGroupBy(t, a, "GROUPING SETS ((oid, amname))"); len(q.GroupingSets) != 0 || len(q.GroupClause) != 2 {
		t.Errorf("one set: %d grouping sets, %d group clauses", len(q.GroupingSets), len(q.GroupClause))
	}
}

// analyzeGroupBy analyzes SELECT oid, amname FROM pg_am GROUP BY groupBy.
func analyzeGroupBy(t *testing.T, a *Analyzer, groupBy string) *Query {
	t.Helper()
	sql := "SELECT oid, amname FROM pg_am GROUP BY " + groupBy
	stmts, err := parser.Parse(sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	n, err := a.Statement(context.Background(), sql, stmts[0].Node)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// TestGroupingErrors: the errors of GROUPING and of grouping sets.
func TestGroupingErrors(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct{ sql, code, msg string }{
		{"SELECT grouping(amname) FROM pg_am GROUP BY oid", pgerr.GroupingError, "arguments to GROUPING must be grouping expressions of the associated query level"},
		{"SELECT max(grouping(amname)) FROM pg_am GROUP BY ROLLUP (amname)", pgerr.GroupingError, "aggregate function calls cannot be nested"},
		{"SELECT grouping(1) FROM pg_am GROUP BY 1", pgerr.GroupingError, "aggregate functions are not allowed in GROUP BY"},
		// An aggregate or GROUPING in a function in FROM (Review S15-2).
		{"SELECT * FROM pg_am, unnest(array[count(*)])", pgerr.GroupingError, "aggregate functions are not allowed in functions in FROM"},
		{"SELECT 1 FROM unnest(array[count(*)])", pgerr.GroupingError, "aggregate functions are not allowed in functions in FROM"},
		{"SELECT * FROM pg_am, unnest(array[grouping(amname)])", pgerr.GroupingError, "grouping operations are not allowed in functions in FROM"},
		// The arguments of GROUPING are checked before the columns that are not grouped: x.a would be 42803 too.
		{"SELECT x.a, (SELECT grouping(x.a) FROM pg_am u GROUP BY ROLLUP (u.amname) LIMIT 1) FROM (VALUES (1)) x(a)", pgerr.GroupingError, "arguments to GROUPING must be grouping expressions of the associated query level"},
		{"SELECT grouping(oid) FROM pg_am", pgerr.GroupingError, "arguments to GROUPING must be grouping expressions of the associated query level"},
		{"SELECT oid, amname FROM pg_am GROUP BY ROLLUP (oid)", pgerr.GroupingError, `column "pg_am.amname" must appear in the GROUP BY clause or be used in an aggregate function`},
		{"SELECT 1 FROM pg_am GROUP BY CUBE (" + strings.Repeat("oid, ", 12) + "amname)", pgerr.TooManyColumns, "CUBE is limited to 12 elements"},
		{"SELECT 1 FROM pg_am GROUP BY CUBE (oid, amname, amtype, amhandler), CUBE (oid, amname, amtype, amhandler), CUBE (oid, amname, amtype, amhandler), GROUPING SETS ((oid), ())", pgerr.StatementTooComplex, "too many grouping sets present (maximum 4096)"},
	} {
		stmts, err := parser.Parse(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		_, err = a.Statement(context.Background(), tc.sql, stmts[0].Node)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg {
			t.Errorf("%.80s: got %v, want %s %q", tc.sql, err, tc.code, tc.msg)
		}
	}
}

// TestGroupingOuterLevel: GROUPING in a sub-select belongs to the outer query when its arguments are columns of
// it, and finds them among the GROUP BY items of that query.
func TestGroupingOuterLevel(t *testing.T) {
	a := testAnalyzer(t)
	for _, sql := range []string{
		"SELECT amname, (SELECT grouping(t.amname)) FROM pg_am t GROUP BY ROLLUP (amname) ORDER BY 1, 2",
		"SELECT amname FROM pg_am GROUP BY ROLLUP (amname) HAVING EXISTS (SELECT 1 WHERE GROUPING(amname) = 1)",
		"SELECT (SELECT grouping(v1)) FROM (VALUES ((SELECT 1))) v(v1) GROUP BY CUBE (v1)",
		"SELECT amname, (SELECT (SELECT grouping(amname))) FROM pg_am GROUP BY ROLLUP (amname)",
	} {
		stmts, err := parser.Parse(sql)
		if err != nil {
			t.Errorf("%s: %v", sql, err)
			continue
		}
		if _, err := a.Statement(context.Background(), sql, stmts[0].Node); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
	// The call carries the references of the GROUP BY items that it names.
	stmts, _ := parser.Parse("SELECT amname, (SELECT grouping(t.amname, t.oid)) FROM pg_am t GROUP BY ROLLUP (oid, amname)")
	q, err := a.Statement(context.Background(), "", stmts[0].Node)
	if err != nil {
		t.Fatal(err)
	}
	var refs []int
	WalkLevels(q.TargetList[1].Expr, func(n Expr, sub int) bool {
		if g, ok := n.(*GroupingFunc); ok {
			refs = g.Refs
		}
		return true
	})
	if fmt.Sprint(refs) != "[2 1]" {
		t.Errorf("refs %v, want [2 1]", refs)
	}
}

// TestGroupingSetPlainItemNulls: a plain expression inside GROUPING SETS takes the ORDER BY semantics of the
// item with NULLS LAST, as an item of a nested set does, where a top-level GROUP BY item keeps NULLS FIRST.
func TestGroupingSetPlainItemNulls(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		groupBy string
		first   bool
	}{{"amname", true}, {"GROUPING SETS (amname, ())", false}, {"ROLLUP (amname)", false}} {
		sql := "SELECT amname FROM pg_am GROUP BY " + tc.groupBy + " ORDER BY amname DESC"
		stmts, err := parser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		q, err := a.Statement(context.Background(), sql, stmts[0].Node)
		if err != nil {
			t.Fatal(err)
		}
		if got := q.GroupClause[0].NullsFirst; got != tc.first {
			t.Errorf("%s: NullsFirst %v, want %v", sql, got, tc.first)
		}
	}
}
