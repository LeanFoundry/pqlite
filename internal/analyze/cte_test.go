package analyze

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestCTEErrors: the parse analysis errors of WITH (parse_cte.c, parse_relation.c), with their SQLSTATE and the
// position of the last occurrence of at, "" for none (the parser gives SEARCH no location). The first six are the errors of tests/golden/select/cte_basic.sql
// that analysis gives.
func TestCTEErrors(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql, code, msg, at string
		detail, hint       string
	}{
		{sql: "WITH t AS (SELECT 1) SELECT * FROM t, t", code: pgerr.DuplicateAlias, msg: `table name "t" specified more than once`},
		{sql: "WITH t AS (SELECT 1), t AS (SELECT 2) SELECT 1", code: pgerr.DuplicateAlias, msg: `WITH query name "t" specified more than once`, at: "t AS (SELECT 2)"},
		{sql: "WITH t(a, b) AS (SELECT 1) SELECT * FROM t", code: pgerr.InvalidColumnReference, msg: `WITH query "t" has 1 columns available but 2 columns specified`, at: "t(a, b)"},
		{sql: "WITH t AS (SELECT nosuch FROM pg_am) SELECT * FROM t", code: pgerr.UndefinedColumn, msg: `column "nosuch" does not exist`, at: "nosuch"},
		{sql: "SELECT * FROM nosuchcte", code: pgerr.UndefinedTable, msg: `relation "nosuchcte" does not exist`, at: "nosuchcte"},
		{sql: "WITH t AS (SELECT 1) SELECT * FROM nosuch_t", code: pgerr.UndefinedTable, msg: `relation "nosuch_t" does not exist`, at: "nosuch_t"},
		// A reference to an item that comes later is told apart from a missing relation.
		{sql: "WITH a AS (SELECT * FROM b), b AS (SELECT 1) SELECT * FROM a", code: pgerr.UndefinedTable, msg: `relation "b" does not exist`, at: "b), b",
			detail: `There is a WITH item named "b", but it cannot be referenced from this part of the query.`,
			hint:   "Use WITH RECURSIVE, or re-order the WITH items to remove forward references."},
		{sql: "WITH t AS (SELECT 1) SELECT * FROM t AS u(a, b)", code: pgerr.InvalidColumnReference, msg: `table "u" has 1 columns available but 2 columns specified`},
		{sql: "SELECT * FROM (WITH x AS (DELETE FROM pg_am RETURNING *) SELECT 1) s", code: pgerr.FeatureNotSupported,
			msg: "WITH clause containing a data-modifying statement must be at the top level", at: "x AS (DELETE"},
		{sql: "SELECT 1 WHERE EXISTS (WITH x AS (INSERT INTO pg_am DEFAULT VALUES RETURNING 1) SELECT 1)", code: pgerr.FeatureNotSupported,
			msg: "WITH clause containing a data-modifying statement must be at the top level", at: "x AS (INSERT"},
		{sql: "WITH x AS (DELETE FROM pg_am) SELECT * FROM x", code: pgerr.FeatureNotSupported, msg: `WITH query "x" does not have a RETURNING clause`, at: "x"},
		{sql: "WITH t AS (SELECT 1 AS x) SELECT * FROM t FOR UPDATE OF t", code: pgerr.FeatureNotSupported, msg: "FOR UPDATE cannot be applied to a WITH query", at: "t"},
		// A schema-qualified name is never a WITH item.
		{sql: "WITH pg_am AS (SELECT 1) SELECT * FROM public.pg_am", code: pgerr.UndefinedTable, msg: `relation "public.pg_am" does not exist`, at: "public.pg_am"},
		// WITH RECURSIVE: the first four are the errors of the golden.
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r ORDER BY 1) SELECT * FROM r", code: pgerr.FeatureNotSupported,
			msg: "ORDER BY in a recursive query is not implemented", at: "1) SELECT"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT n FROM r) SELECT * FROM r", code: pgerr.InvalidRecursion,
			msg: `recursive query "r" does not have the form non-recursive-term UNION [ALL] recursive-term`, at: "r(n)"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT count(*) FROM r) SELECT * FROM r", code: pgerr.InvalidRecursion,
			msg: "aggregate functions are not allowed in a recursive query's recursive term", at: "count"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT 1.5 FROM r) SELECT * FROM r", code: pgerr.DatatypeMismatch,
			msg: `recursive query "r" column 1 has type integer in non-recursive term but type numeric overall`, at: "1 UNION",
			hint: "Cast the output of the non-recursive term to the correct type."},
		{sql: "WITH RECURSIVE r(t) AS (SELECT 'a'::text UNION ALL SELECT t COLLATE \"C\" FROM r) SELECT * FROM r", code: pgerr.CollationMismatch,
			msg: `recursive query "r" column 1 has collation "default" in non-recursive term but collation "C" overall`, at: "'a'",
			hint: "Use the COLLATE clause to set the collation of the non-recursive term."},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r LIMIT 5) SELECT 1", code: pgerr.FeatureNotSupported,
			msg: "LIMIT in a recursive query is not implemented", at: "5)"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r OFFSET 2) SELECT 1", code: pgerr.FeatureNotSupported,
			msg: "OFFSET in a recursive query is not implemented", at: "2)"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n FROM r FOR UPDATE) SELECT 1", code: pgerr.FeatureNotSupported,
			msg: "FOR UPDATE/SHARE in a recursive query is not implemented"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT r.n FROM r, r r2) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear more than once`, at: "r r2"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT n FROM r UNION ALL SELECT 1) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear within its non-recursive term`, at: "r UNION"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT (SELECT n FROM r)) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear within a subquery`, at: "r))"},
		{sql: "WITH RECURSIVE r(n) AS (WITH x AS (SELECT * FROM r) SELECT 1 UNION ALL SELECT 2) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear within a subquery`, at: "r)"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT r.n FROM pg_am LEFT JOIN r ON true) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear within an outer join`, at: "r ON"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL (SELECT n FROM r INTERSECT ALL SELECT 1)) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear within INTERSECT`, at: "r INTERSECT"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL (SELECT 1 EXCEPT SELECT n FROM r)) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive reference to query "r" must not appear within EXCEPT`, at: "r))"},
		{sql: "WITH RECURSIVE r AS (INSERT INTO pg_am SELECT * FROM r RETURNING 1) SELECT 1", code: pgerr.InvalidRecursion,
			msg: `recursive query "r" must not contain data-modifying statements`, at: "r AS (INSERT"},
		{sql: "WITH RECURSIVE a AS (SELECT * FROM b), b AS (SELECT * FROM a) SELECT 1", code: pgerr.FeatureNotSupported,
			msg: "mutual recursion between WITH items is not implemented", at: "a AS"},
		{sql: "WITH t AS (SELECT 1 AS x) SEARCH DEPTH FIRST BY x SET s SELECT * FROM t", code: pgerr.FeatureNotSupported, msg: "SEARCH is not supported in pqlite yet"},
	} {
		stmts, err := parser.Parse(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		_, err = a.Statement(context.Background(), tc.sql, stmts[0].Node)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Detail != tc.detail || pe.Hint != tc.hint {
			t.Errorf("%s: got %#v, want %s %q", tc.sql, err, tc.code, tc.msg)
			continue
		}
		want := 0
		if tc.at != "" {
			want = strings.LastIndex(tc.sql, tc.at) + 1
		}
		if pe.Position != want {
			t.Errorf("%s: position %d, want %d", tc.sql, pe.Position, want)
		}
	}
}

// cteDumpCases are the statements of testdata/cte/dump.txt. Their tables are system catalogs, which a test
// database has.
var cteDumpCases = []string{
	// the shape of the golden's statements, over pg_class and pg_am
	`WITH t AS (SELECT oid, relname FROM pg_class WHERE relpages > 150) SELECT * FROM t ORDER BY oid`,
	`WITH a AS (SELECT 1 AS x), b AS (SELECT x + 1 AS y FROM a) SELECT * FROM a, b`,
	`WITH t(n, s) AS (SELECT relname, relpages FROM pg_class) SELECT n FROM t WHERE s < 100 ORDER BY 1`,
	`WITH t AS MATERIALIZED (SELECT oid FROM pg_am) SELECT count(*) FROM t`,
	`WITH t AS NOT MATERIALIZED (SELECT oid FROM pg_am) SELECT count(*) FROM t WHERE oid > 2`,
	`SELECT * FROM (WITH q AS (SELECT 42 AS v) SELECT v FROM q) s`,
	`SELECT amname FROM pg_am WHERE oid IN (WITH b AS (SELECT amhandler FROM pg_am) SELECT amhandler FROM b)`,
	`WITH t AS (SELECT 1 AS x) SELECT * FROM t UNION ALL SELECT 2 ORDER BY 1`,
	`WITH t AS (SELECT 1 AS x) SELECT * FROM t t1, t t2`,
	// a reference from a sub-select, one level down
	`WITH t AS (SELECT 1 AS x) SELECT (SELECT max(x) FROM t) FROM pg_am`,
	// data-modifying
	`WITH del AS (DELETE FROM pg_am WHERE oid = 1 RETURNING *) SELECT * FROM del`,
	`WITH t AS (SELECT 5 AS v) INSERT INTO pg_description (objoid, classoid, objsubid, description) SELECT v, v, v, 'x' FROM t`,
	`WITH t AS (SELECT 1 AS w) UPDATE pg_description SET description = 'bb' FROM t WHERE objsubid = t.w`,
	`WITH t AS (SELECT 1 AS w) DELETE FROM pg_description USING t WHERE objsubid = t.w`,
	`WITH t AS (SELECT 1 AS x) VALUES (1)`,
	// recursive: the golden's L16 to L21 over catalogs, an unknown column that becomes text, and items in the
	// order that has no forward reference
	`WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 5) SELECT * FROM r`,
	`WITH RECURSIVE r(n) AS (VALUES (1) UNION SELECT n % 3 + 1 FROM r) SELECT * FROM r ORDER BY 1`,
	`WITH RECURSIVE sub AS (SELECT oid, relname, 0 AS depth FROM pg_class WHERE oid = 2 UNION ALL SELECT c.oid, c.relname, s.depth + 1 FROM pg_class c JOIN sub s ON c.relnamespace = s.oid) SELECT * FROM sub ORDER BY depth, oid`,
	`WITH RECURSIVE up AS (SELECT oid, relnamespace, relname::text AS path FROM pg_class WHERE oid = 5 UNION ALL SELECT c.oid, c.relnamespace, up.path || ' > ' || c.relname FROM pg_class c JOIN up ON c.oid = up.relnamespace) SELECT path FROM up WHERE relnamespace = 0`,
	`WITH RECURSIVE fib(a, b) AS (SELECT 0::bigint, 1::bigint UNION ALL SELECT b, a + b FROM fib WHERE b < 100) SELECT a FROM fib`,
	`WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM r) SELECT * FROM r LIMIT 3`,
	`WITH RECURSIVE r(s) AS (SELECT 'a' UNION ALL SELECT s || 'b' FROM r WHERE length(s) < 3) SELECT * FROM r`,
	`WITH RECURSIVE a AS (SELECT * FROM b), b AS (SELECT 1 AS x) SELECT * FROM a`,
}

// TestCTEDump: the trees of the statements of cteDumpCases dump to testdata/cte/dump.txt, which holds each
// statement and its dump. -update rewrites it.
func TestCTEDump(t *testing.T) {
	a := testAnalyzer(t)
	var got strings.Builder
	for _, sql := range cteDumpCases {
		stmts, err := parser.Parse(sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		q, err := a.Statement(context.Background(), sql, stmts[0].Node)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		fmt.Fprintf(&got, "-- %s\n", sql)
		if err := DumpQuery(&got, q, false); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join("testdata", "cte", "dump.txt")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("the dumps differ from %s; run with -update and check the diff\n got:\n%s", path, got.String())
	}
}

// TestCTEReferences: what the entries and the item of a WITH clause say about a reference.
func TestCTEReferences(t *testing.T) {
	a := testAnalyzer(t)
	analyze := func(sql string) *Query {
		t.Helper()
		stmts, err := parser.Parse(sql)
		if err != nil {
			t.Fatal(err)
		}
		q, err := a.Statement(context.Background(), sql, stmts[0].Node)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return q
	}
	// RefCount counts the entries that name the item, and a reference from inside a later item is one level up.
	q := analyze(`WITH a AS (SELECT oid AS o FROM pg_am), b AS (SELECT o FROM a) SELECT * FROM a, b, a AS a2`)
	if got := []int{q.CTEList[0].RefCount, q.CTEList[1].RefCount}; got[0] != 3 || got[1] != 1 {
		t.Errorf("RefCount %v, want [3 1]", got)
	}
	inner := q.CTEList[1].Query.RTable[0]
	if inner.Kind != RTECTE || inner.CTEName != "a" || inner.CTELevelsUp != 1 {
		t.Errorf("reference inside b: %+v", inner)
	}
	// A WITH inside a sub-select hides an outer item of the same name, and the outer one is two levels up from there.
	q = analyze(`WITH t AS (SELECT 1 AS x) SELECT * FROM (WITH t AS (SELECT 2 AS y) SELECT y FROM t) s, t`)
	if q.CTEList[0].RefCount != 1 || q.RTable[0].Subquery.CTEList[0].RefCount != 1 {
		t.Errorf("RefCount of outer %d, inner %d, want 1 and 1", q.CTEList[0].RefCount, q.RTable[0].Subquery.CTEList[0].RefCount)
	}
	q = analyze(`WITH t AS (SELECT 1 AS x) SELECT (SELECT x FROM t) FROM pg_am`)
	if r := q.TargetList[0].Expr.(*SubLink).Subselect.RTable[0]; r.CTELevelsUp != 1 {
		t.Errorf("reference in a sub-select is %d levels up, want 1", r.CTELevelsUp)
	}
	// The origin of a column of an item is that of the column of its query.
	q = analyze(`WITH t AS (SELECT oid, 1 AS one FROM pg_am) SELECT oid, one FROM t`)
	if te := q.TargetList[0]; te.ResOrigTbl != 2601 || te.ResOrigCol != 1 {
		t.Errorf("origin of oid: %d.%d, want 2601.1", te.ResOrigTbl, te.ResOrigCol)
	}
	if te := q.TargetList[1]; te.ResOrigTbl != 0 {
		t.Errorf("origin of a constant: %d.%d", te.ResOrigTbl, te.ResOrigCol)
	}
	// An INSERT, UPDATE or DELETE item has the columns of its RETURNING list.
	q = analyze(`WITH d AS (DELETE FROM pg_am RETURNING oid AS o, amname) SELECT * FROM d`)
	if !q.HasModifyingCTE || !HasCTE(q) || len(q.CTEList[0].ColNames) != 2 || q.CTEList[0].ColNames[0] != "o" {
		t.Errorf("modifying item: HasModifyingCTE %t, columns %v", q.HasModifyingCTE, q.CTEList[0].ColNames)
	}
	// HasCTE finds a WITH at any depth.
	for sql, want := range map[string]bool{
		`SELECT 1`:                   false,
		`SELECT * FROM (SELECT 1) s`: false,
		`SELECT * FROM (WITH t AS (SELECT 1) SELECT * FROM t) s`:       true,
		`SELECT 1 WHERE EXISTS (WITH t AS (SELECT 1) SELECT * FROM t)`: true,
		`WITH t AS (SELECT 1) SELECT 1`:                                true,
	} {
		if got := HasCTE(analyze(sql)); got != want {
			t.Errorf("HasCTE(%s) = %t", sql, got)
		}
	}
}
