package analyze

import (
	"regexp"
	"strings"
	"testing"
)

var locField = regexp.MustCompile(` loc=-?\d+`)

// foldedDump is the full dump of the query that sql gives after FoldQuery, without locations, which a
// folded constant does not keep. With fold false it is the dump of the analyzed query.
func foldedDump(t *testing.T, a *Analyzer, sql string, fold bool) string {
	t.Helper()
	q, err := qrefStatement(a, sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if fold {
		if err := a.FoldQuery(t.Context(), q); err != nil {
			t.Fatalf("%s: FoldQuery: %v", sql, err)
		}
	}
	var b strings.Builder
	if err := DumpQuery(&b, q, true); err != nil {
		t.Fatal(err)
	}
	return locField.ReplaceAllString(b.String(), "")
}

// TestFoldQuery: the expressions of every clause of a query are folded, in the subqueries too, so
// that each statement gives the tree of the same statement with the constant written out. A
// statement that folds nothing would not be equal to it.
func TestFoldQuery(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = fakeCall
	for _, tc := range []struct{ name, sql, simple string }{
		{"target list and WHERE",
			"SELECT relpages + (1 + 2) FROM pg_class WHERE relpages > 2 * 3 AND 1 + 1 = 2",
			"SELECT relpages + 3 FROM pg_class WHERE relpages > 6"},
		{"HAVING",
			"SELECT relnatts FROM pg_class GROUP BY relnatts HAVING relnatts > 1 + 1",
			"SELECT relnatts FROM pg_class GROUP BY relnatts HAVING relnatts > 2"},
		{"LIMIT and OFFSET",
			"SELECT 1 LIMIT 1 + 1 OFFSET 2 * 2",
			"SELECT 1 LIMIT 2 OFFSET 4"},
		{"join condition",
			"SELECT 1 FROM pg_class a JOIN pg_class b ON a.relpages = b.relpages + (1 - 1)",
			"SELECT 1 FROM pg_class a JOIN pg_class b ON a.relpages = b.relpages + 0"},
		{"VALUES",
			"VALUES (1 + 1), (2 * 2)",
			"VALUES (2), (4)"},
		{"subquery in FROM",
			"SELECT * FROM (SELECT 1 + 1 AS a) s",
			"SELECT * FROM (SELECT 2 AS a) s"},
		{"set operation leaves",
			"SELECT 1 + 1 UNION SELECT 2 * 2",
			"SELECT 2 UNION SELECT 4"},
		{"sublink subselect",
			"SELECT relpages FROM pg_class WHERE relpages IN (SELECT 1 + 1)",
			"SELECT relpages FROM pg_class WHERE relpages IN (SELECT 2)"},
		{"sublink test expression",
			"SELECT 1 WHERE 1 + 1 IN (SELECT relpages FROM pg_class)",
			"SELECT 1 WHERE 2 IN (SELECT relpages FROM pg_class)"},
		{"sublink in a sublink",
			"SELECT (SELECT (SELECT 1 + 1))",
			"SELECT (SELECT (SELECT 2))"},
		{"aggregate arguments and FILTER",
			"SELECT sum(relpages + (1 + 1)) FILTER (WHERE 1 + 1 = 2) FROM pg_class",
			"SELECT sum(relpages + 2) FILTER (WHERE true) FROM pg_class"},
		{"aggregate is not evaluated",
			"SELECT count(1 + 1) FROM pg_class",
			"SELECT count(2) FROM pg_class"},
		{"UPDATE with DEFAULT",
			"UPDATE pg_description SET objsubid = DEFAULT, description = 'a' || 'b' WHERE objoid = 1 + 1",
			"UPDATE pg_description SET objsubid = DEFAULT, description = 'ab' WHERE objoid = 2"},
		{"RETURNING of DELETE",
			"DELETE FROM pg_description RETURNING objsubid + (1 + 1), 'a' || 'b'",
			"DELETE FROM pg_description RETURNING objsubid + 2, 'ab'"},
		{"RETURNING of UPDATE and OLD",
			"UPDATE pg_description SET objsubid = 1 + 1 RETURNING old.objsubid + (1 + 1), (SELECT 1 + 1)",
			"UPDATE pg_description SET objsubid = 2 RETURNING old.objsubid + 2, (SELECT 2)"},
		{"RETURNING of INSERT",
			"INSERT INTO pg_description (objoid, description) VALUES (1, 'x') RETURNING objsubid + (1 + 1)",
			"INSERT INTO pg_description (objoid, description) VALUES (1, 'x') RETURNING objsubid + 2"},
		{"grouped expression",
			"SELECT relnatts + (1 + 1) FROM pg_class GROUP BY relnatts + (1 + 1)",
			"SELECT relnatts + 2 FROM pg_class GROUP BY relnatts + 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if foldedDump(t, a, tc.sql, false) == foldedDump(t, a, tc.simple, true) {
				t.Fatalf("%s: the statement is already folded", tc.sql)
			}
			if got, want := foldedDump(t, a, tc.sql, true), foldedDump(t, a, tc.simple, true); got != want {
				t.Errorf("%s\n got:\n%s\n want:\n%s", tc.sql, got, want)
			}
		})
	}
}

// TestFoldQueryGrouped: a grouped column in the target list is still a Var of the GROUP entry after
// the fold, and the entry has the folded expression.
func TestFoldQueryGrouped(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = fakeCall
	q, err := qrefStatement(a, "SELECT relnatts + (1 + 1) FROM pg_class GROUP BY relnatts + (1 + 1)")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.FoldQuery(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	v, ok := q.TargetList[0].Expr.(*Var)
	if !ok || q.RTable[v.RT-1].Kind != RTEGroup {
		t.Fatalf("the target is %#v, want a Var of the GROUP entry", q.TargetList[0].Expr)
	}
	var b strings.Builder
	if err := Dump(&b, q.RTable[v.RT-1].GroupExprs[0], false); err != nil {
		t.Fatal(err)
	}
	if got := b.String(); strings.Count(got, "Const") != 1 {
		t.Errorf("the grouped expression has one Const after folding, got:\n%s", got)
	}
}

// TestFoldQueryAliasVars: the join alias expressions of a JOIN entry are folded, which a query that
// the analyzer builds has no constant in.
func TestFoldQueryAliasVars(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = fakeCall
	q, err := qrefStatement(a, "SELECT 1 + 1")
	if err != nil {
		t.Fatal(err)
	}
	e := q.TargetList[0].Expr
	q.RTable = []*RangeTblEntry{{Kind: RTEJoin, JoinAliasVars: []Expr{e}}}
	if err := a.FoldQuery(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if got := constText(t, a, q.RTable[0].JoinAliasVars[0]); got != "2" {
		t.Errorf("the alias expression is %s, want 2", got)
	}
}

// TestFoldQueryError: an error of a function that is evaluated is returned, and the query stays as
// it was.
func TestFoldQueryError(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = fakeCall
	sql := "SELECT 1 FROM pg_class WHERE (SELECT 1 / 0) = 1"
	q, err := qrefStatement(a, sql)
	if err != nil {
		t.Fatal(err)
	}
	var before strings.Builder
	if err := DumpQuery(&before, q, true); err != nil {
		t.Fatal(err)
	}
	err = a.FoldQuery(t.Context(), q)
	if err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("FoldQuery gave %v, want division by zero", err)
	}
	var after strings.Builder
	if err := DumpQuery(&after, q, true); err != nil {
		t.Fatal(err)
	}
	if after.String() != before.String() {
		t.Errorf("the query changed:\n%s\nto\n%s", before.String(), after.String())
	}
}
