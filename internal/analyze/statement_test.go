package analyze

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestStatementCuts: what a later step adds gives 0A000, at the point of the analysis where
// PostgreSQL would reach it, so that an error before it is the one that is reported. pos is where
// the error points: the first occurrence of at; "" means no position.
func TestStatementCuts(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql, code, msg string
		at             string // the text at the position of the error, "" for none
	}{
		{"SELECT 1 INTO t", pgerr.FeatureNotSupported, "SELECT ... INTO is not supported in pqlite yet", ""},
		{"SELECT 1 INTO t UNION SELECT 2", pgerr.FeatureNotSupported, "SELECT ... INTO is not supported in pqlite yet", ""},
		{"SELECT * FROM (SELECT 1 INTO t) s", pgerr.SyntaxError, "SELECT ... INTO is not allowed here", "t) s"},
		{"SELECT attname FROM pg_attribute GROUP BY attrelid, attnum", pgerr.FeatureNotSupported, "functional dependency in GROUP BY is not supported in pqlite yet", "attname"},
		// ROW(...) op (SELECT ...) is a ROWCOMPARE sublink, and a row on the left of ANY and ALL is compared a column at a time.
		{"SELECT ROW(1, 2) = (SELECT 1)", pgerr.SyntaxError, "subquery has too few columns", "= (SELECT"},
		{"SELECT amname FROM pg_am WHERE (oid, amname) < (SELECT 1, 'x', 3)", pgerr.SyntaxError, "subquery has too many columns", "< (SELECT"},
		{"SELECT ROW(1, 2) = (SELECT 'x', 2)", pgerr.UndefinedFunction, "operator does not exist: integer = text", "= (SELECT"},
		{"SELECT mode() WITHIN GROUP (ORDER BY 1)", pgerr.FeatureNotSupported, "ordered-set aggregates is not supported in pqlite yet", "mode"},
		{"SELECT sum(1) OVER (ORDER BY 1.5::float8 RANGE 1 PRECEDING)", pgerr.FeatureNotSupported, "RANGE with offset PRECEDING/FOLLOWING for column type double precision is not supported in pqlite yet", "1 PRECEDING"},
		// An error that PostgreSQL gives before it reaches the clause comes first.
		{"SELECT 1 FROM nosuch ORDER BY 1", pgerr.UndefinedTable, `relation "nosuch" does not exist`, "nosuch"},
		{"SELECT nosuch ORDER BY 1", pgerr.UndefinedColumn, `column "nosuch" does not exist`, "nosuch"},
		{"SELECT 1 WHERE 1 ORDER BY 1", pgerr.DatatypeMismatch, "argument of WHERE must be type boolean, not type integer", "1 ORDER"},
		{"SELECT 2 HAVING 1", pgerr.DatatypeMismatch, "argument of HAVING must be type boolean, not type integer", "1"},
		// Grouping sets count as a GROUP BY for the locking check.
		{"SELECT 1 FROM pg_am GROUP BY ROLLUP (oid) FOR UPDATE", pgerr.FeatureNotSupported, "FOR UPDATE is not allowed with GROUP BY clause", ""},
		{"SELECT unnest(array[1, 2]) FROM pg_am FOR UPDATE", pgerr.FeatureNotSupported, "FOR UPDATE is not allowed with set-returning functions in the target list", ""},
		// An integer beyond int32 is a Float in PostgreSQL, so not a position.
		{"SELECT oid FROM pg_am ORDER BY 99999999999", pgerr.SyntaxError, "non-integer constant in ORDER BY", "99999999999"},
		{"SELECT oid FROM pg_am GROUP BY 2147483648", pgerr.SyntaxError, "non-integer constant in GROUP BY", "2147483648"},
		{"SELECT oid FROM pg_am ORDER BY 2147483647", pgerr.InvalidColumnReference, "ORDER BY position 2147483647 is not in select list", "2147483647"},
		{"SELECT 1 LIMIT true FOR UPDATE", pgerr.DatatypeMismatch, "argument of LIMIT must be type bigint, not type boolean", "true"},
	} {
		stmts, err := parser.Parse(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		_, err = a.Statement(context.Background(), tc.sql, stmts[0].Node)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg {
			t.Errorf("%s: got %v, want %s %q", tc.sql, err, tc.code, tc.msg)
			continue
		}
		want := 0
		if tc.at != "" {
			want = strings.Index(tc.sql, tc.at) + 1
		}
		if pe.Position != want {
			t.Errorf("%s: position %d, want %d", tc.sql, pe.Position, want)
		}
	}
}

// TestStatementWindow: a window function in the target list makes a window clause and sets HasWindowFuncs.
func TestStatementWindow(t *testing.T) {
	a := testAnalyzer(t)
	sql := "SELECT count(*) OVER (PARTITION BY amtype ORDER BY oid) FROM pg_am"
	stmts, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	q, err := a.Statement(context.Background(), sql, stmts[0].Node)
	if err != nil {
		t.Fatal(err)
	}
	if !q.HasWindowFuncs || len(q.WindowClause) != 1 || len(q.WindowClause[0].PartitionClause) != 1 || len(q.WindowClause[0].OrderClause) != 1 {
		t.Errorf("HasWindowFuncs %t, %d window clauses", q.HasWindowFuncs, len(q.WindowClause))
	}
}

// TestLimitWithTies: FETCH FIRST ... WITH TIES takes no NULL count.
func TestLimitWithTies(t *testing.T) {
	a := testAnalyzer(t)
	p := a.state(context.Background(), "", &Scope{}, ExprKindSelectTarget)
	null := &nodes.A_Const{Isnull: true}
	_, err := p.transformLimitClause(null, ExprKindLimit, "LIMIT", true)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.InvalidRowCountInLimitClause || pe.Position != 0 ||
		pe.Message != "row count cannot be null in FETCH FIRST ... WITH TIES clause" {
		t.Errorf("WITH TIES: got %#v", err)
	}
	// Without TIES, or hidden in an expression, a NULL is fine.
	if e, err := p.transformLimitClause(null, ExprKindLimit, "LIMIT", false); err != nil || ExprType(e) != pgoid.INT8OID {
		t.Errorf("LIMIT NULL: got %v, %v", e, err)
	}
}

// TestAssignQueryCollationsSortGroup: two implicit collations that conflict are an error for a target
// entry that a sort or group clause refers to, and are not for another.
func TestAssignQueryCollationsSortGroup(t *testing.T) {
	a := testAnalyzer(t)
	p := a.state(context.Background(), "SELECT x || y", &Scope{}, ExprKindSelectTarget)
	var x, y Expr = &Var{RT: 1, Att: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: 950, Loc: 7}, &Var{RT: 1, Att: 2, Type: pgoid.TEXTOID, TypMod: -1, Coll: 951, Loc: 12}
	build := func(ref int) *Query {
		e, err := p.makeOp(opName{name: "||"}, x, y, 9)
		if err != nil {
			t.Fatal(err)
		}
		return &Query{TargetList: []*TargetEntry{{Expr: e, ResNo: 1, SortGroupRef: ref}}}
	}
	if err := p.assignQueryCollations(build(0)); err != nil {
		t.Errorf("no sort or group: %v", err)
	}
	err := p.assignQueryCollations(build(1))
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.CollationMismatch || pe.Position != 13 || pe.Hint == "" ||
		pe.Message != `collation mismatch between implicit collations "C" and "POSIX"` {
		t.Errorf("sort group: got %#v", err)
	}
}

func TestLevenshteinLessEqual(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		max  int
		want int
	}{
		{"amnam", "amname", 4, 1}, {"", "abc", 4, 3}, {"abc", "abc", 4, 0}, {"kitten", "sitting", 4, 3},
		{"abcdef", "uvwxyz", 2, 3}, {"é", "e", 4, 1},
	} {
		if got := levenshteinLessEqual(tc.a, tc.b, tc.max); got != tc.want {
			t.Errorf("%q %q max %d: got %d, want %d", tc.a, tc.b, tc.max, got, tc.want)
		}
	}
}
