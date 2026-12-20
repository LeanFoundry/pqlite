package rewrite_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// numericRows plans and runs the one SELECT of sql and returns its rows as text, with NULL as "<NULL>".
func numericRows(t *testing.T, h *harness, sql string) string {
	t.Helper()
	p, err := h.plan(t, sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	e, ok := p.Steps[0].(rewrite.ExecSQL)
	if !ok {
		t.Fatalf("%s: step %T", sql, p.Steps[0])
	}
	rows, err := h.run(e.SQL)
	if err != nil {
		t.Fatalf("%s: %v\n%s", sql, err, e.SQL)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		cells := make([]string, len(r))
		for j, v := range r {
			switch v := v.(type) {
			case nil:
				cells[j] = "<NULL>"
			case []byte:
				cells[j] = string(v)
			default:
				cells[j] = fmt.Sprint(v)
			}
		}
		out[i] = strings.Join(cells, "|")
	}
	return strings.Join(out, ";")
}

// TestNumericComparisonSQL: the six comparisons and IS DISTINCT FROM of numeric compare sort keys
// (testdata/numeric_compare), so values of different display scale are equal.
func TestNumericComparisonSQL(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, want string }{
		{`SELECT x = y, x <> y, x < y, x <= y, x > y, x >= y, x IS DISTINCT FROM y FROM (VALUES (1.0, 1.00)) v(x, y)`, "1|0|0|1|0|1|0"},
		{`SELECT x = y, x < y, x > y FROM (VALUES (-1.0001, -1), ('NaN'::numeric, 'Infinity'), ('-Infinity', -1e100), (0.00, 0)) v(x, y)`, "0|1|0;0|0|1;0|1|0;1|0|0"},
		{`SELECT x = y, x < y, x IS DISTINCT FROM y FROM (VALUES (NULL::numeric, 1), (NULL, NULL)) v(x, y)`, "<NULL>|<NULL>|1;<NULL>|<NULL>|0"},
		{`SELECT x = 1, x > 1.5, x < 10000 FROM (VALUES (1.000), (9999.9999), (10000)) v(x)`, "1|0|1;0|1|1;0|1|0"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestNumericInList: IN over a list and over a sub-select compares keys on both sides
// (testdata/numeric_in_list, numeric_in_subselect).
func TestNumericInList(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, want string }{
		{`SELECT x FROM (VALUES (1.0), (2.50), (3)) v(x) WHERE x IN (1, 2.5) ORDER BY x`, "1.0;2.50"},
		{`SELECT x FROM (VALUES (1.0), (2.50), (3)) v(x) WHERE x NOT IN (1, 2.5) ORDER BY x`, "3"},
		{`SELECT x FROM (VALUES (1.0), (2.50), (3)) v(x) WHERE x IN (SELECT y FROM (VALUES (1.00), (3.000)) w(y)) ORDER BY x`, "1.0;3"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestNumericOrderGroup: ORDER BY, GROUP BY, DISTINCT ON, count(DISTINCT) and GREATEST/LEAST use
// the sort key; a group prints the first value seen (testdata/numeric_group_order and the others).
func TestNumericOrderGroup(t *testing.T) {
	h := newHarness(t)
	const vals = `(VALUES (2.50), ('NaN'), (1.0), (NULL), ('-Infinity'), (1.00), (10), ('Infinity'), (-1.5)) v(x)`
	for _, c := range []struct{ sql, want string }{
		{`SELECT x FROM ` + vals + ` ORDER BY x`, "-Infinity;-1.5;1.0;1.00;2.50;10;Infinity;NaN;<NULL>"},
		{`SELECT x FROM ` + vals + ` ORDER BY x DESC`, "<NULL>;NaN;Infinity;10;2.50;1.0;1.00;-1.5;-Infinity"},
		{`SELECT x FROM ` + vals + ` ORDER BY x DESC NULLS LAST LIMIT 3`, "NaN;Infinity;10"},
		{`SELECT x, count(*) FROM ` + vals + ` GROUP BY x ORDER BY x`, "-Infinity|1;-1.5|1;1.0|2;2.50|1;10|1;Infinity|1;NaN|1;<NULL>|1"},
		{`SELECT count(DISTINCT x), count(x) FROM ` + vals, "7|8"},
		{`SELECT y, x FROM (VALUES (1.0, 'b'), (1.00, 'a'), (2, 'c')) v(x, y) ORDER BY x, y`, "a|1.00;b|1.0;c|2"},
		{`SELECT y FROM (VALUES (2.0, 'c'), (1, 'a'), (1.00, 'b')) v(x, y) ORDER BY x, y DESC`, "b;a;c"},
		{`SELECT DISTINCT ON (x) x, y FROM (VALUES (1.0, 2), (1.00, 1), (2, 3)) v(x, y) ORDER BY x, y`, "1.00|1;2|3"},
		{`SELECT GREATEST(x, y), LEAST(x, y) FROM (VALUES (1.0, 9.5), (10, 9.5), (NULL, 2.50)) v(x, y)`, "9.5|1.0;10|9.5;2.50|2.50"},
		{`SELECT x FROM (VALUES (1.0), (2)) v(x) UNION ALL SELECT x FROM (VALUES (1.00)) w(x) ORDER BY x DESC`, "2;1.0;1.00"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestNumericGroupFirstValue: a group of keys prints the value of the first row seen, not of the
// last one (testdata/numeric_group_order, helper -31).
func TestNumericGroupFirstValue(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, want string }{
		{`SELECT x FROM (VALUES (1.0), (1.00), (1)) v(x) GROUP BY x`, "1.0"},
		{`SELECT x FROM (VALUES (1), (1.00), (1.0)) v(x) GROUP BY x`, "1"},
		{`SELECT x, y FROM (VALUES (1.00, 'a'), (1.0, 'a')) v(x, y) GROUP BY x, y`, "1.00|a"},
		{`SELECT x FROM (VALUES (NULL::numeric), (NULL)) v(x) GROUP BY x`, "<NULL>"},
		// The representative is the first row seen, also beside a native min or max, which makes SQLite
		// take its bare columns from the min or max row.
		{`SELECT n, n*2, max(k) FROM (VALUES (1.0,1),(1.00,2),(1,3)) v(n,k) GROUP BY n`, "1.0|2.0|3"},
		{`SELECT n, n::text, min(k), max(k) FROM (VALUES (1.00,5),(1.0,1),(1,9)) v(n,k) GROUP BY n`, "1.00|1.00|1|9"},
		{`SELECT n FROM (VALUES (1.0,1),(1.00,2),(1,3)) v(n,k) GROUP BY n HAVING n::text = '1.0' AND max(k) > 0`, "1.0"},
		{`SELECT n, (SELECT n*2), max(k) FROM (VALUES (1.0,1),(1.00,2),(1,3)) v(n,k) GROUP BY n`, "1.0|2.0|3"},
		{`SELECT n, max(k) FROM (VALUES (1.0,1),(1.00,2),(1,3)) v(n,k) GROUP BY n ORDER BY n`, "1.0|3"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestNumericDistinctSQL: SELECT DISTINCT over numeric removes the values that are equal by key and
// prints the first row's value (testdata/numeric_distinct*), with ORDER BY and LIMIT above the groups.
func TestNumericDistinctSQL(t *testing.T) {
	h := newHarness(t)
	const vals = `(VALUES (2.50), ('NaN'), (1.0), (NULL), ('-Infinity'), (1.00), (NULL), (2.5), (1)) v(x)`
	for _, c := range []struct{ sql, want string }{
		{`SELECT DISTINCT x FROM ` + vals + ` ORDER BY x`, "-Infinity;1.0;2.50;NaN;<NULL>"},
		{`SELECT DISTINCT x FROM ` + vals + ` ORDER BY x DESC LIMIT 3`, "<NULL>;NaN;2.50"},
		{`SELECT DISTINCT x FROM ` + vals + ` ORDER BY x LIMIT 2 OFFSET 1`, "1.0;2.50"},
		{`SELECT count(*) FROM (SELECT DISTINCT x FROM ` + vals + `) s`, "5"},
		{`SELECT DISTINCT x, y FROM (VALUES (1.0, 'a'), (1.00, 'a'), (1.00, 'b'), (1, 'a')) v(x, y) ORDER BY y`, "1.0|a;1.00|b"},
		{`SELECT DISTINCT y, x FROM (VALUES (1.0, 'a'), (1.00, 'a'), (2, NULL), (2.0, NULL)) v(x, y) ORDER BY x`, "a|1.0;<NULL>|2"},
		{`SELECT DISTINCT x FROM (VALUES (1.00, 1), (1.0, 2), (1, 3)) v(x, k) GROUP BY x`, "1.00"},
		{`SELECT DISTINCT count(*), 1.50 FROM (VALUES (1), (2)) v(x)`, "2|1.50"},
		{`SELECT x FROM (SELECT DISTINCT x FROM ` + vals + `) s WHERE x > 1 ORDER BY x`, "2.50;NaN"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestNumericSetOpSQL: UNION, INTERSECT, EXCEPT and EXCEPT ALL over numeric compare by key; the
// first row's value is printed, from the left arm for INTERSECT and EXCEPT (testdata/numeric_union and
// the others). UNION ALL keeps every row.
func TestNumericSetOpSQL(t *testing.T) {
	h := newHarness(t)
	const (
		a = `(VALUES (1), (1.0), (1.00), (2), (NULL), ('NaN'), (NULL)) a(x)`
		b = `(VALUES (1.000), (1.0000), (3), (NULL), ('NaN'), ('Infinity')) b(x)`
		c = `(VALUES (2.0), (1.0)) c(x)`
	)
	for _, c := range []struct{ sql, want string }{
		{`SELECT x FROM ` + a + ` UNION SELECT x FROM ` + b + ` ORDER BY x`, "1;2;3;Infinity;NaN;<NULL>"},
		{`SELECT x FROM ` + b + ` UNION SELECT x FROM ` + a + ` ORDER BY x`, "1.000;2;3;Infinity;NaN;<NULL>"},
		{`SELECT x FROM ` + a + ` UNION ALL SELECT x FROM ` + b + ` ORDER BY x LIMIT 4`, "1;1.0;1.00;1.000"},
		{`SELECT x FROM ` + a + ` INTERSECT SELECT x FROM ` + b + ` ORDER BY x`, "1;NaN;<NULL>"},
		{`SELECT x FROM ` + b + ` INTERSECT SELECT x FROM ` + a + ` ORDER BY x`, "1.000;NaN;<NULL>"},
		{`SELECT x FROM ` + a + ` EXCEPT SELECT x FROM ` + b + ` ORDER BY x`, "2"},
		{`SELECT x FROM ` + b + ` EXCEPT SELECT x FROM ` + a + ` ORDER BY x`, "3;Infinity"},
		{`SELECT x FROM ` + a + ` EXCEPT SELECT x FROM ` + c + ` ORDER BY x`, "NaN;<NULL>"},
		{`SELECT x FROM ` + a + ` EXCEPT ALL SELECT x FROM ` + b + ` ORDER BY x`, "1;2;<NULL>"},
		{`SELECT x FROM ` + a + ` UNION SELECT x FROM ` + b + ` EXCEPT SELECT x FROM ` + c + ` ORDER BY x`, "3;Infinity;NaN;<NULL>"},
		{`SELECT x FROM ` + a + ` EXCEPT (SELECT x FROM ` + b + ` INTERSECT SELECT x FROM ` + c + `) ORDER BY x`, "2;NaN;<NULL>"},
		{`SELECT x FROM ` + a + ` UNION SELECT x FROM ` + b + ` ORDER BY x DESC LIMIT 2 OFFSET 1`, "NaN;Infinity"},
		{`SELECT count(*) FROM (SELECT x FROM ` + a + ` UNION SELECT x FROM ` + b + `) s`, "6"},
		{`SELECT x FROM (VALUES (1::numeric), (1.0), (1.00), (1.000)) a(x) EXCEPT ALL SELECT x FROM (VALUES (1.0::numeric)) b(x)`, "1;1;1"},
		{`SELECT y, x FROM (VALUES (1.0, 'a'), (1.00, 'b')) a(x, y) UNION SELECT y, x FROM (VALUES (1, 'a'), (1.000, 'b'), (2.0, 'a')) b(x, y) ORDER BY x, y`, "a|1.0;b|1.00;a|2.0"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestSetOpCoercedArms: the arms of a set operation whose columns differ in type are coerced to the
// common type, as generate_setop_tlist does (prepunion.c:1357); a typmod-only difference is a relabel
// that keeps the values. The results are those that PostgreSQL 18.7 gives.
func TestSetOpCoercedArms(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, want string }{
		{`SELECT 1 UNION SELECT 1.0`, "1"},
		{`SELECT 1 UNION SELECT 1.5 ORDER BY 1`, "1;1.5"},
		{`SELECT 1.50 UNION ALL SELECT 2`, "1.50;2"},
		{`SELECT 1 UNION SELECT 2 UNION SELECT 1.5 ORDER BY 1`, "1;1.5;2"},
		{`SELECT 1.0 INTERSECT SELECT 1`, "1.0"},
		{`SELECT 1 INTERSECT SELECT 1.0`, "1"},
		{`SELECT 1 EXCEPT SELECT 1.0`, ""},
		{`SELECT 2 EXCEPT SELECT 1.5 ORDER BY 1`, "2"},
		{`SELECT 1::int2 UNION ALL SELECT 2::int8 ORDER BY 1`, "1;2"},
		{`SELECT 'a'::varchar(3) UNION SELECT 'bc'::text ORDER BY 1`, "a;bc"},
		{`SELECT x FROM (SELECT 1.5::numeric(10,2) x UNION SELECT 2::numeric) s ORDER BY 1`, "1.50;2"},
		{`SELECT pg_typeof(x), x FROM (SELECT 1.5::numeric(10,2) x UNION SELECT 2::numeric) s ORDER BY 2`, "1700|1.50;1700|2"},
		{`SELECT count(*) FROM (SELECT 1 UNION SELECT 1.5 UNION ALL SELECT 2.5) s`, "3"},
		{`SELECT x + 0.5 FROM (SELECT 1 x UNION SELECT 2.25) s ORDER BY 1`, "1.5;2.75"},
		{`SELECT 1, 'a' UNION SELECT 2.5, 'b' ORDER BY 1`, "1|a;2.5|b"},
		// EXCEPT ALL over a keyed column (first_value path) and a native one (row_number path).
		{`SELECT x FROM (VALUES (1), (1), (2)) v(x) EXCEPT ALL SELECT 1.0 ORDER BY 1`, "1;2"},
		{`SELECT x::int2 FROM (VALUES (1), (1), (2)) v(x) EXCEPT ALL SELECT 1::int8 ORDER BY 1`, "1;2"},
		// A leaf with ORDER BY, LIMIT and a junk column; a nested operation as the right input.
		{`(SELECT a FROM (VALUES (1, 2), (3, 1)) v(a, b) ORDER BY b LIMIT 1) UNION SELECT 1.5 ORDER BY 1`, "1.5;3"},
		{`SELECT 1 UNION (SELECT 1.5 INTERSECT SELECT 1.5) ORDER BY 1`, "1;1.5"},
		// Native types without ALL, and a column with a collation.
		{`SELECT 1 UNION SELECT 1::int8`, "1"},
		{`SELECT 1 UNION SELECT 1.0::float8`, "1"},
		{`SELECT 'a'::name UNION SELECT 'b'::text ORDER BY 1`, "a;b"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestDistinctWithoutKeyUnchanged: DISTINCT and set operations over native types and bpchar keep
// their SQLite DISTINCT and compound operators; the other testdata/distinct* and setop_* goldens
// pin the text.
func TestDistinctWithoutKeyUnchanged(t *testing.T) {
	h := newHarness(t)
	for _, sql := range []string{
		`SELECT DISTINCT x, y FROM (VALUES (1, 'a')) v(x, y) ORDER BY x`,
		`SELECT x FROM (VALUES (1)) v(x) UNION SELECT x FROM (VALUES (2)) w(x)`,
		`SELECT x FROM (VALUES (1)) v(x) EXCEPT ALL SELECT x FROM (VALUES (2)) w(x)`,
		`SELECT x FROM (VALUES (1.5::float8)) v(x) INTERSECT SELECT x FROM (VALUES (2.5::float8)) w(x)`,
	} {
		p, err := h.plan(t, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if got := p.Steps[0].(rewrite.ExecSQL).SQL; strings.Contains(got, "pga(") || strings.Contains(got, "pgi(") || strings.Contains(got, "GROUP BY") {
			t.Errorf("%s: a key form in %s", sql, got)
		}
	}
}

// TestNumericFirstRowUnderSort (KU1): SQLite steps the rows of a group in input order, also when its
// sorter spills to several runs and merges them, so the first-value aggregate of the grouped DISTINCT
// and set-operation forms returns the first row. 400,000 rows of 50 keys (about 16 MB through the
// sorter, which spills runs of about 1 MB); the row i has the key i mod 50 written with
// 1 + (i/50 mod 8) decimals, so the first row of a key has a different text from most of the others.
func TestNumericFirstRowUnderSort(t *testing.T) {
	h := newHarness(t)
	const n = 400000
	for _, sql := range []string{
		`CREATE TEMP TABLE ku1(i INTEGER PRIMARY KEY, v TEXT)`,
		fmt.Sprintf(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < %d)
			INSERT INTO ku1 SELECT i, (i %% 50) || '.' || substr('00000000', 1, 1 + (i/50) %% 8) FROM c`, n),
	} {
		if _, err := h.run(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// The first row of key g (1 <= g < 50) is i = g, "g.0"; key 0 first appears at i = 50, "0.00".
	want := "0.00"
	for g := 1; g < 50; g++ {
		want += fmt.Sprintf(";%d.0", g)
	}
	group := `SELECT pga(-31, c1) AS c1 FROM (SELECT v AS c1 FROM ku1) GROUP BY pgi(-20, c1) ORDER BY pgi(-20, c1)`
	tagged := `SELECT pga(-31, c1) FILTER (WHERE s = 0) AS c1 FROM (SELECT 0 AS s, * FROM (SELECT v AS c1 FROM ku1) UNION ALL SELECT 1 AS s, * FROM (SELECT v AS c1 FROM ku1)) GROUP BY pgi(-20, c1) HAVING min(s) = 0 AND max(s) = 1 ORDER BY pgi(-20, c1)`
	exceptAll := `SELECT pga(-31, f1) FILTER (WHERE s = 0) AS c1 FROM (SELECT 0 AS s, *, first_value(c1) OVER (PARTITION BY pgi(-20, c1)) AS f1, row_number() OVER (PARTITION BY pgi(-20, c1)) AS rn FROM (SELECT v AS c1 FROM ku1) UNION ALL SELECT 1 AS s, *, first_value(c1) OVER (PARTITION BY pgi(-20, c1)) AS f1, row_number() OVER (PARTITION BY pgi(-20, c1)) AS rn FROM (SELECT v AS c1 FROM ku1 WHERE i % 50 < 49 OR i > 399000)) GROUP BY pgi(-20, c1), rn HAVING max(s) = 0 ORDER BY pgi(-20, c1)`
	for name, sql := range map[string]string{"group": group, "tagged": tagged} {
		rows, err := h.run(sql)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		for _, r := range rows {
			got = append(got, fmt.Sprint(r[0]))
		}
		// Rows come ordered by the key, so key 0 is first and then 1 to 49.
		if g := strings.Join(got, ";"); g != want {
			t.Errorf("%s: first rows of the groups\n got %s\nwant %s", name, g, want)
		}
	}
	// EXCEPT ALL keeps the copies of key 49 that the right arm has fewer of (it has only the rows of
	// that key after i = 399000): each of them prints the first copy's "49.0".
	rows, err := h.run(exceptAll)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("EXCEPT ALL form: no row")
	}
	for _, r := range rows {
		if got := fmt.Sprint(r[0]); got != "49.0" {
			t.Fatalf("EXCEPT ALL form: %q, want 49.0", got)
		}
	}
}

// TestNumericDistinctVolatile: SQLite flattens the plain query under the grouped DISTINCT, which would
// run a volatile column once for the group key and once for the printed value, so it is 0A000.
func TestNumericDistinctVolatile(t *testing.T) {
	h := newHarness(t)
	const msg = "DISTINCT over a volatile expression of type numeric is not supported in pqlite yet"
	for _, sql := range []string{
		`SELECT DISTINCT (random() * 3)::int::numeric FROM (VALUES (1), (2)) v(x)`,
		`SELECT DISTINCT x, (random() * 3)::int::numeric FROM (VALUES (1.0)) v(x)`,
	} {
		_, err := h.plan(t, sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != msg {
			t.Errorf("%s: %v, want 0A000 %q", sql, err, msg)
		}
	}
}

// TestBpcharFirstRow: a bpchar column compared by RTRIM prints the first row of its group, as
// PostgreSQL does: the octet_length of the value shows which row it is (PostgreSQL 18.7 prints 1 for
// the INTERSECT and 1;1 for both EXCEPT ALL queries; the others follow the same rule).
func TestBpcharFirstRow(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ sql, want string }{
		{`SELECT octet_length(c) FROM (SELECT x, c FROM (VALUES (1.0, 'a'::bpchar), (1.0, 'a '::bpchar)) a(x, c) INTERSECT SELECT x, c FROM (VALUES (1.0, 'a  '::bpchar), (1.0, 'a   '::bpchar)) b(x, c)) s`, "1"},
		{`SELECT octet_length(c) FROM (SELECT x, c FROM (VALUES (1.0, 'a'::bpchar), (1.0, 'a  '::bpchar), (1.0, 'a '::bpchar)) a(x, c) EXCEPT ALL SELECT x, c FROM (VALUES (1.0, 'a'::bpchar)) b(x, c)) s`, "1;1"},
		{`SELECT octet_length(c) FROM (SELECT c FROM (VALUES ('a'::bpchar), ('a  '::bpchar), ('a '::bpchar)) a(c) EXCEPT ALL SELECT c FROM (VALUES ('a'::bpchar)) b(c)) s`, "1;1"},
		{`SELECT octet_length(c) FROM (SELECT x, c FROM (VALUES (1.0, 'a'::bpchar), (1.00, 'a  '::bpchar)) a(x, c) UNION SELECT x, c FROM (VALUES (1.000, 'a '::bpchar)) b(x, c)) s`, "1"},
		{`SELECT octet_length(c) FROM (SELECT DISTINCT x, c FROM (VALUES (1.0, 'a'::bpchar), (1.00, 'a  '::bpchar)) v(x, c)) s`, "1"},
	} {
		if got := numericRows(t, h, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}
