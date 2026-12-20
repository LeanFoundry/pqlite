package session

import (
	"slices"
	"strings"
	"testing"
)

// TestRowComparison: ROW(...) op ROW(...) and IS [NOT] DISTINCT FROM between rows answer as PostgreSQL 18.7 does,
// the expected values being the output of the reference server for the same statements.
func TestRowComparison(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rc (a int, b text)", "INSERT INTO rc VALUES (1,'a'),(1,'b'),(2,'a'),(2,NULL),(NULL,'x')")
	got := rowsOf(t, s, `SELECT a, b, (a,b) > (1,'a'), (a,b) >= (1,'b'), (a,b) < (2,'a'), (a,b) <= (2,'a'), (a,b) = (1,'a'), (a,b) <> (1,'a')
		FROM rc ORDER BY a, b`)
	want := []string{
		"1|a|f|f|t|t|t|f",
		"1|b|t|t|t|t|f|t",
		"2|a|t|t|f|t|f|t",
		"2|<null>|t|t|<null>|<null>|f|t",
		"<null>|x|<null>|<null>|<null>|<null>|f|t",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
	for _, c := range [][2]string{
		// The first column that differs decides, a NULL before it makes the result NULL, a NULL after it does not matter.
		{"SELECT (1,NULL) < (2,3), (NULL,1) < (2,3), (1,NULL) < (1,3), (2,NULL) < (1,3), (1,2) < (1,3), (1,2,3) >= (1,2,3), (1,2,3) > (1,2,3)",
			"t|<null>|<null>|f|t|t|f"},
		{"SELECT ROW(1,2) < ROW(1,3), ROW(1) < ROW(2), (1,NULL) = (2,3), (1,NULL) = (1,3), (1,NULL) <> (1,3), (1,NULL) <> (2,3)",
			"t|t|f|<null>|<null>|t"},
		{"SELECT (1,NULL) IS DISTINCT FROM (1,NULL), (1,NULL) IS NOT DISTINCT FROM (1,NULL), (1,2) IS DISTINCT FROM (1,3), (1,2) IS NOT DISTINCT FROM (1,3)",
			"f|t|t|f"},
		{"SELECT ('a','b') < ('a','c'), (1, 2.5) < (1, 3), ('2024-01-01'::date, 1) > ('2023-01-01', 5), (1, 'a'::text) > (1, 'B' COLLATE \"C\")", "t|t|t|t"},
		{"SELECT (1, random()) < (2, 0.5)", "t"},
	} {
		if got := rowsOf(t, s, c[0]); len(got) != 1 || got[0] != c[1] {
			t.Errorf("%s = %q, want %q", c[0], got, c[1])
		}
	}
	wantSQLErr(t, s, "SELECT (1,2) < (1,2,3)", "42601", "unequal number of entries in row expressions")
	wantSQLErr(t, s, "SELECT (1,2) IS DISTINCT FROM (1,2,3)", "42601", "unequal number of entries in row expressions")
	wantSQLErr(t, s, "SELECT ROW() = ROW()", "0A000", "cannot compare rows of zero length")
	wantSQLErr(t, s, "SELECT (1,2) ~ (1,2)", "42883", "operator does not exist: integer ~ integer")
	// A volatile function in a column that the comparison reads twice would run twice: not supported.
	wantSQLErr(t, s, "SELECT (random(), 1) < (0.5, 2)", "0A000", "a volatile function or a sub-select before the last column of a row comparison is not supported in pqlite yet")
}

// TestRowComparisonKeyset: the keyset page of Zitadel's count backfill, with an array parameter.
func TestRowComparisonKeyset(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rck (instance_id text, id text)", "INSERT INTO rck VALUES ('i1','a'),('i1','b'),('i2','a'),('i2','b')")
	if err := parse(s, "", "SELECT instance_id || id FROM rck WHERE (instance_id, id) > (COALESCE(($1::text[])[1], ''), COALESCE(($1::text[])[2], '')) ORDER BY instance_id, id"); err != nil {
		t.Fatal(err)
	}
	mustBind(t, s, "", "", "{i1,b}")
	c := mustExec(t, s, "")
	if got := len(c.sets[0].rows); got != 2 || c.sets[0].rows[0][0] != "i2a" || c.sets[0].rows[1][0] != "i2b" {
		t.Errorf("rows %v, want i2a, i2b", c.sets[0].rows)
	}
	mustSync(t, s)
	mustBind(t, s, "", "", "{}")
	if got := len(mustExec(t, s, "").sets[0].rows); got != 4 {
		t.Errorf("empty key: %d rows, want 4", got)
	}
	mustSync(t, s)
}

// TestRowComparisonStar: ROW(t.*) in a row comparison is the row of the columns of t (transformExpressionList), as
// PostgreSQL 18.7 answers for these statements.
func TestRowComparisonStar(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rt (a int, b int)", "INSERT INTO rt VALUES (1,2),(1,3),(NULL,2)")
	for _, c := range [][2]string{
		{"SELECT row(rt.*) = row(1,2) FROM rt ORDER BY b, a", "t|<null>|f"},
		{"SELECT row(rt.*) < row(1,3) FROM rt ORDER BY b, a", "t|<null>|f"},
		{"SELECT row(rt.*) IS DISTINCT FROM row(1,2) FROM rt ORDER BY b, a", "f|t|t"},
		{"SELECT row(rt.*) IS NOT DISTINCT FROM row(NULL,2) FROM rt ORDER BY b, a", "f|t|f"},
		{"SELECT row(1,2) = row(rt.*) FROM rt ORDER BY b, a", "t|<null>|f"},
		{"SELECT row(rt.*, 5) <> row(1,2,5) FROM rt ORDER BY b, a", "f|<null>|t"},
		{"SELECT row(rt.*) = row(rt.*) FROM rt ORDER BY b, a", "t|<null>|t"},
		{"SELECT row(x.*, x.a) = row(1,2,1) FROM rt x ORDER BY b, a", "t|<null>|f"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), "|"); got != c[1] {
			t.Errorf("%s = %q, want %q", c[0], got, c[1])
		}
	}
	wantSQLErr(t, s, "SELECT row(rt.*) = row(1) FROM rt", "42601", "unequal number of entries in row expressions")
}
