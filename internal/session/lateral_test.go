package session

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestLateralRowSet: a LATERAL sub-select that cannot be inlined runs once for each row of the items before it, as a
// row set through temp.srf_rows<K> (rewrite.rowSet): count(*) over no row is 0, LEFT JOIN keeps the outer row with
// NULL, a volatile function runs once for each outer row, a set-returning function in its select list works, and
// a RIGHT JOIN before it does not disturb the rows.
func TestLateralRowSet(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lt_g (grp text PRIMARY KEY, cap int)")
	mustRun(t, s, "CREATE TABLE lt_t (id int PRIMARY KEY, grp text, n int, tags text[])")
	mustRun(t, s, "INSERT INTO lt_g VALUES ('a', 15), ('b', 100), ('c', 0)")
	mustRun(t, s, "INSERT INTO lt_t VALUES (1, 'a', 10, '{x,y}'), (2, 'a', 20, '{}'), (3, 'b', NULL, NULL), (4, 'b', 40, '{z}')")
	mustRun(t, s, "CREATE SEQUENCE lt_seq")
	for _, c := range [][2]string{
		{"SELECT g.grp, s.c FROM lt_g g, LATERAL (SELECT count(*) AS c FROM lt_t t WHERE t.grp = g.grp) s ORDER BY 1", "a|2,b|2,c|0"},
		{"SELECT g.grp, s.id FROM lt_g g LEFT JOIN LATERAL (SELECT id FROM lt_t t WHERE t.grp = g.grp ORDER BY id DESC LIMIT 1) s ON true ORDER BY 1",
			"a|2,b|4,c|<null>"},
		{"SELECT g.grp, s.id FROM lt_g g LEFT JOIN LATERAL (SELECT id FROM lt_t t WHERE t.grp = g.grp) s ON s.id > 2 ORDER BY 1, 2",
			"a|<null>,b|3,b|4,c|<null>"},
		{"SELECT g.grp, s.m FROM lt_g g LEFT JOIN LATERAL (SELECT g.cap + 1 AS m WHERE g.cap > 10) s ON true ORDER BY 1", "a|16,b|101,c|<null>"},
		{"SELECT g.grp, u.tag FROM lt_g g CROSS JOIN LATERAL (SELECT unnest(t.tags) AS tag FROM lt_t t WHERE t.grp = g.grp) u ORDER BY 1, 2", "a|x,a|y,b|z"},
		{"SELECT count(*), count(DISTINCT s.v), min(s.v), max(s.v) FROM lt_t t LEFT JOIN LATERAL (SELECT nextval('lt_seq') AS v WHERE t.id > 0) s ON true", "4|4|1|4"},
		// A RIGHT JOIN to the left of the item: the row that it adds has NULL for t, so the sub-select gives its row.
		{"SELECT t.id, s.grp, s.cap FROM lt_t t RIGHT JOIN lt_g g ON g.grp = t.grp LEFT JOIN LATERAL (SELECT g.grp, g.cap WHERE t.id IS NULL) s ON true ORDER BY 1 NULLS FIRST, 2",
			"<null>|c|0,1|<null>|<null>,2|<null>|<null>,3|<null>|<null>,4|<null>|<null>"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}

	// 5 columns, 300 rows: every storage class comes back as it went in.
	mustRun(t, s, "CREATE TABLE lt_w (k int PRIMARY KEY, f float8, x bytea, t text, z int)")
	var vals []string
	for i := 0; i < 300; i++ {
		z := "NULL"
		if i%3 == 0 {
			z = fmt.Sprint(i)
		}
		vals = append(vals, fmt.Sprintf("(%d, %d.25e%d, '\\x%02x%02x', 'r%d\"''', %s)", i, i, i%40-20, i%256, 255-i%256, i, z))
	}
	mustRun(t, s, "INSERT INTO lt_w VALUES "+strings.Join(vals, ", "))
	const cols = "k, f::text, x::text, t, z"
	want := rowsOf(t, s, "SELECT "+cols+" FROM lt_w ORDER BY k")
	got := rowsOf(t, s, "SELECT s.k, s.f::text, s.x::text, s.t, s.z FROM (VALUES (1), (2)) v(i), LATERAL (SELECT * FROM lt_w WHERE v.i > 0 ORDER BY k) s WHERE v.i = 2 ORDER BY s.k")
	if len(got) != 300 || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("300 rows of 5 columns through LATERAL: %d rows, first %q, want %q", len(got), got[:min(2, len(got))], want[:2])
	}
}

// TestLateralBoundary: the forms that stay 0A000 (differences.md, LATERAL sub-selects).
func TestLateralBoundary(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lb_a (id int, n int)")
	for _, c := range [][2]string{
		{"SELECT 1 FROM lb_a a JOIN LATERAL (SELECT 1 WHERE a.n > 1) s ON true RIGHT JOIN lb_a b ON true", "LATERAL under a RIGHT or FULL JOIN is not supported in pqlite yet"},
		{"SELECT 1 FROM lb_a a LEFT JOIN (lb_a b JOIN LATERAL (SELECT 1 WHERE b.id = a.id) s ON true) ON true",
			"a LATERAL sub-select in a parenthesised join that uses a column of an item outside the parentheses is not supported in pqlite yet"},
		{"SELECT 1 FROM lb_a a, (lb_a b RIGHT JOIN lb_a c ON true) LEFT JOIN LATERAL (SELECT 1 WHERE a.id = c.id) s ON true",
			"a LATERAL sub-select in a parenthesised join that uses a column of an item outside the parentheses is not supported in pqlite yet"},
		{"SELECT 1 FROM lb_a a, LATERAL (SELECT 1 FROM lb_a b WHERE b.id = a.id LIMIT a.n) s", "a LIMIT or OFFSET that uses a column of an outer query is not supported in pqlite yet"},
	} {
		_, err := run(s, c[0])
		if err == nil {
			t.Errorf("%s: no error", c[0])
			continue
		}
		if pe := errOf(t, err); pe.Code != pgerr.FeatureNotSupported || pe.Message != c[1] {
			t.Errorf("%s: %s %q, want 0A000 %q", c[0], pe.Code, pe.Message, c[1])
		}
	}
}

// TestLateralWideGroup: SQLite reads a parenthesised join as a sub-select that has all the columns of its items, and
// refuses 2000 of them, so a group of LATERAL row sets that is wider than 1999 columns (a row set counts the tier of
// srf_rows<K> and its hidden argument) is 0A000 instead of "too many columns in result set"; narrower ones run.
func TestLateralWideGroup(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lw_a (id int)")
	mustRun(t, s, "CREATE TABLE lw_b1 (aid int)")
	mustRun(t, s, "CREATE TABLE lw_b2 (aid int, z int)")
	mustRun(t, s, "INSERT INTO lw_a VALUES (1)")
	mustRun(t, s, "INSERT INTO lw_b1 VALUES (1)")
	mustRun(t, s, "INSERT INTO lw_b2 VALUES (1, 2)")
	wide := func(n int, alias string) string {
		cols := make([]string, n)
		for i := range cols {
			cols[i] = fmt.Sprintf("x.aid AS c%d", i+1)
		}
		return fmt.Sprintf("(SELECT %s FROM lw_b1 x WHERE x.aid = b.aid LIMIT 1) %s", strings.Join(cols, ", "), alias)
	}
	group := func(b string, n int) string {
		return "(" + b + " b JOIN LATERAL " + wide(n, "s") + " ON true JOIN LATERAL " + wide(n, "t") + " ON true)"
	}
	for _, c := range []struct {
		sql string
		ok  bool
	}{
		{"SELECT a.id, s.c1, t.c1 FROM lw_a a LEFT JOIN " + group("lw_b1", 769) + " ON b.aid = a.id", true},
		{"SELECT a.id, s.c1, t.c1 FROM lw_a a LEFT JOIN " + group("lw_b2", 257) + " ON b.aid = a.id", true},
		{"SELECT a.id, s.c1, t.c1 FROM lw_a a LEFT JOIN " + group("lw_b2", 769) + " ON b.aid = a.id", false},
		{"SELECT a.id, s.c1, t.c1 FROM lw_a a, " + group("lw_b2", 769), false},
	} {
		if c.ok {
			if got := strings.Join(rowsOf(t, s, c.sql), ","); got != "1|1|1" {
				t.Errorf("%.80s: %q, want 1|1|1", c.sql, got)
			}
			continue
		}
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%.80s: no error", c.sql)
			continue
		}
		const want = "a parenthesised join of LATERAL sub-selects of more than 1999 columns is not supported in pqlite yet"
		if pe := errOf(t, err); pe.Code != pgerr.FeatureNotSupported || pe.Message != want {
			t.Errorf("%.80s: %s %q, want 0A000 %q", c.sql, pe.Code, pe.Message, want)
		}
	}
}

// TestLateralFunctionInGroup: a LATERAL unnest that uses an item before the comma and one in its own join, as
// `a, b JOIN LATERAL unnest(...) u ON true`, runs (the join is written without parentheses, as for a row set), and a
// right operand group that uses an item outside it is 0A000.
func TestLateralFunctionInGroup(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lf_a (x int)")
	mustRun(t, s, "CREATE TABLE lf_b (v int)")
	mustRun(t, s, "INSERT INTO lf_a VALUES (1), (2)")
	mustRun(t, s, "INSERT INTO lf_b VALUES (10), (20)")
	for _, c := range [][2]string{
		{"SELECT a.x, b.v, u FROM lf_a a, lf_b b JOIN LATERAL unnest(ARRAY[a.x, b.v]) u ON true ORDER BY 1, 2, 3",
			"1|10|1,1|10|10,1|20|1,1|20|20,2|10|2,2|10|10,2|20|2,2|20|20"},
		{"SELECT a.x, b.v, u FROM lf_a a, lf_b b LEFT JOIN LATERAL unnest(ARRAY[a.x, b.v]) u ON u > 5 ORDER BY 1, 2, 3",
			"1|10|10,1|20|20,2|10|10,2|20|20"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	const q = "SELECT 1 FROM lf_a a LEFT JOIN (lf_b b JOIN LATERAL unnest(ARRAY[a.x, b.v]) u ON true) ON true"
	_, err := run(s, q)
	if err == nil {
		t.Fatalf("%s: no error", q)
	}
	if pe := errOf(t, err); pe.Code != pgerr.FeatureNotSupported {
		t.Errorf("%s: %s %q, want 0A000", q, pe.Code, pe.Message)
	}
}

// A constant column of an inlined LATERAL sub-select as ORDER BY or GROUP BY key sorts and groups nothing; written as
// the integer literal it would be a column ordinal for SQLite.
func TestLateralInlineConstantKey(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE lk_t (k int, v text)"},
		{sql: "INSERT INTO lk_t VALUES (1, 'a1'), (2, 'a2'), (4, 'a4'), (NULL, 'an')"},
		{sql: "SELECT a.k, a.v FROM lk_t a, LATERAL (SELECT a.k AS y, 2 AS x) s ORDER BY s.x, a.v DESC", rows: []string{"<null>|an", "4|a4", "2|a2", "1|a1"}},
		{sql: "SELECT count(*) FROM lk_t a, LATERAL (SELECT a.k AS y, 1 AS x) s GROUP BY s.x", rows: []string{"4"}},
		{sql: "SELECT count(*) FROM lk_t a, LATERAL (SELECT a.k AS y, 'z' AS x) s GROUP BY s.x", rows: []string{"4"}},
	})
}
