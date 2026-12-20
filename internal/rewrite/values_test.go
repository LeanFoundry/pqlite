package rewrite_test

import (
	"database/sql/driver"
	"math"
	"math/rand"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// same is true when a and b are the same value; floats are the same only with the same bits, so
// that -0 differs from 0.
func same(a, b driver.Value) bool {
	if fa, ok := a.(float64); ok {
		fb, ok := b.(float64)
		return ok && math.Float64bits(fa) == math.Float64bits(fb)
	}
	return a == b
}

// runPlan runs the one SQL statement of p and returns its rows.
func runPlan(t *testing.T, h *harness, p *rewrite.Plan) [][]driver.Value {
	t.Helper()
	rows, err := h.run(p.Steps[0].(rewrite.ExecSQL).SQL)
	if err != nil {
		t.Fatalf("%s: %v", p.Steps[0].(rewrite.ExecSQL).SQL, err)
	}
	return rows
}

// TestValues: the values that the emitted SQL returns, not only that SQLite accepts it.
func TestValues(t *testing.T) {
	h := newHarness(t)
	const w = ` FROM pg_class WHERE relname = 'pg_class'`
	for _, c := range []struct {
		sql  string
		want []driver.Value
	}{
		// Infinity, NaN and -0 of rule2_no_cast keep their value; 9e999 overflows to infinity.
		{`SELECT 'Infinity'::float8, '-Infinity'::float8, 'NaN'::float8, '-0'::float8, 0.1::float8, 'NaN'::float4`,
			[]driver.Value{math.Inf(1), math.Inf(-1), "NaN", math.Copysign(0, -1), 0.1, "NaN"}},
		// anytextcat and textanycat cast to text, not through the output function: true is 'true'
		// (pg_proc.dat:6251-6258; checked on PostgreSQL 18.7).
		{`SELECT 'a' || true, true || 'b', 'a' || 7::oid, 'a' || 1e20::float4, 'a' || NULL::bool`,
			[]driver.Value{"atrue", "trueb", "a7", "a1e+20", nil}},
		// concat prints with the output function: true is 't'.
		{`SELECT concat(true, 'x', NULL::int4, 7)`, []driver.Value{"tx7"}},
		// The cross-type comparisons agree with the comparison of the same value.
		{`SELECT relnatts = relnatts::int8, relnatts <> relnatts::int8, relpages::int8 >= relpages,
			reltuples = reltuples::float8, reltuples::float8 < reltuples, relname = relname::text,
			relname::text <> relname, relname::text < relname` + w,
			[]driver.Value{int64(1), int64(0), int64(1), int64(1), int64(0), int64(1), int64(0), int64(0)}},
	} {
		p, err := h.plan(t, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		rows := runPlan(t, h, p)
		if len(rows) != 1 || len(rows[0]) != len(c.want) {
			t.Errorf("%s: rows %v", c.sql, rows)
			continue
		}
		for i, v := range rows[0] {
			if !same(v, c.want[i]) {
				t.Errorf("%s: column %d is %#v, want %#v", c.sql, i+1, v, c.want[i])
			}
		}
	}
}

// TestFloatRoundTrip: a float8 constant that the emitter writes and SQLite reads back has the same
// bits, for the edges of the format, float4 values and 10,000 random finite bit patterns.
func TestFloatRoundTrip(t *testing.T) {
	h := newHarness(t)
	vals := []float64{
		0, math.Copysign(0, -1), math.SmallestNonzeroFloat64, math.MaxFloat64, -math.MaxFloat64, 0.1, 1.0 / 3, 3, 1e22, 1e23,
		2.2250738585072014e-308, math.Nextafter(2.2250738585072014e-308, 0), math.Nextafter(2.2250738585072014e-308, 1),
		math.Nextafter(math.MaxFloat64, 0), math.Nextafter(math.SmallestNonzeroFloat64, 1),
	}
	for _, x := range []float64{0.1, 1.0 / 3, 1e20, 3.4e38, 1e-45, 16777217, 123456.789, -2.5e-30} {
		vals = append(vals, float64(float32(x)))
	}
	rng := rand.New(rand.NewSource(1))
	for len(vals) < 10000+30 {
		f := math.Float64frombits(rng.Uint64())
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			vals = append(vals, f)
		}
	}
	var bad []float64
	for len(vals) > 0 {
		n := min(len(vals), 200)
		var xs []analyze.Expr
		for _, f := range vals[:n] {
			xs = append(xs, &analyze.Const{Type: pgoid.FLOAT8OID, TypMod: -1, Val: f})
		}
		p, err := h.rw.Query(t.Context(), selectQ(nil, nil, xs...))
		if err != nil {
			t.Fatal(err)
		}
		rows := runPlan(t, h, p)
		for i, v := range rows[0] {
			if !same(v, vals[i]) {
				bad = append(bad, vals[i])
			}
		}
		vals = vals[n:]
	}
	if len(bad) > 0 {
		t.Errorf("%d values do not round-trip: %v", len(bad), bad[:min(len(bad), 20)])
	}
}

// TestQueryValues: the rows that Part E's query shapes return, not only that SQLite accepts them.
// Where PostgreSQL's answer is a NULL or a row order, the case says so.
func TestQueryValues(t *testing.T) {
	h := newHarness(t)
	n := driver.Value(nil)
	i := func(v int64) driver.Value { return v }
	row := func(vs ...driver.Value) []driver.Value { return vs }
	const some = `(VALUES (2), (NULL), (1)) v(x)`
	const ties = `(VALUES (1), (2), (2), (3), (3)) v(a)`
	const nulls = `(VALUES (NULL::int4), (0)) v(x)`
	const nullsHigh = `(VALUES (NULL::int4), (2)) v(x)`
	const empty = `(SELECT x FROM (VALUES (1)) v(x) WHERE false)`
	const bp = `(VALUES ('a'::bpchar), ('a '::bpchar)) v(x)`
	for _, c := range []struct {
		sql  string
		want [][]driver.Value
	}{
		// Rule 4: ASC puts NULL last and DESC first in PostgreSQL; SQLite does the opposite, so
		// every term says it.
		{`SELECT x FROM ` + some + ` ORDER BY x`, [][]driver.Value{row(i(1)), row(i(2)), row(n)}},
		{`SELECT x FROM ` + some + ` ORDER BY x DESC`, [][]driver.Value{row(n), row(i(2)), row(i(1))}},
		{`SELECT x FROM ` + some + ` ORDER BY x NULLS FIRST`, [][]driver.Value{row(n), row(i(1)), row(i(2))}},
		{`SELECT x FROM ` + some + ` ORDER BY x DESC NULLS LAST`, [][]driver.Value{row(i(2)), row(i(1)), row(n)}},
		// Rule R1: HAVING without GROUP BY is one group, even over no rows.
		{`SELECT 1 FROM pg_am HAVING count(*) > 100`, nil},
		{`SELECT 1 FROM pg_am HAVING count(*) > 0`, [][]driver.Value{row(i(1))}},
		{`SELECT 1 FROM pg_am WHERE false HAVING true`, [][]driver.Value{row(i(1))}},
		{`SELECT 1 FROM pg_am HAVING false`, nil},
		{`SELECT count(*) FROM pg_am WHERE false`, [][]driver.Value{row(i(0))}},
		{`SELECT max(oid) FROM pg_am WHERE false`, [][]driver.Value{row(n)}},
		// Helper -30: no row is NULL, one row its value (the 21000 of two rows is the snapshot sublink_scalar_many).
		{`SELECT (SELECT oid FROM pg_am WHERE false)`, [][]driver.Value{row(n)}},
		{`SELECT (SELECT oid FROM pg_am WHERE amname = 'btree')`, [][]driver.Value{row(i(403))}},
		// ANY and ALL (R3): NULL against false, and the empty set.
		{`SELECT 1 < ANY (SELECT x FROM ` + nulls + `)`, [][]driver.Value{row(n)}},
		{`SELECT 1 < ANY (SELECT x FROM ` + nullsHigh + `)`, [][]driver.Value{row(i(1))}},
		{`SELECT 1 < ALL (SELECT x FROM ` + nullsHigh + `)`, [][]driver.Value{row(n)}},
		{`SELECT 1 < ALL (SELECT x FROM ` + nulls + `)`, [][]driver.Value{row(i(0))}},
		{`SELECT 1 < ANY ` + empty, [][]driver.Value{row(i(0))}},
		{`SELECT 1 < ALL ` + empty, [][]driver.Value{row(i(1))}},
		{`SELECT NULL::int4 < ALL ` + empty, [][]driver.Value{row(i(1))}},
		{`SELECT 1 IN (SELECT x FROM (VALUES (2), (NULL::int4)) v(x))`, [][]driver.Value{row(n)}},
		{`SELECT 2 IN (SELECT x FROM (VALUES (2), (NULL::int4)) v(x))`, [][]driver.Value{row(i(1))}},
		{`SELECT 1 NOT IN (SELECT x FROM (VALUES (2), (NULL::int4)) v(x))`, [][]driver.Value{row(n)}},
		{`SELECT 3 NOT IN (SELECT x FROM (VALUES (2)) v(x))`, [][]driver.Value{row(i(1))}},
		{`SELECT EXISTS (SELECT 1 FROM pg_am WHERE amname = 'btree'), EXISTS (SELECT 1 FROM pg_am WHERE false)`, [][]driver.Value{row(i(1), i(0))}},
		// DISTINCT ON keeps the first row of each group of the ORDER BY; NULLs are one group.
		{`SELECT DISTINCT ON (a) a, b FROM (VALUES (1, 'x'), (1, 'y'), (2, 'z'), (NULL::int4, 'p'), (NULL, 'q')) v(a, b) ORDER BY a, b DESC`,
			[][]driver.Value{row(i(1), "y"), row(i(2), "z"), row(n, "q")}},
		// WITH TIES (R14).
		{`SELECT a FROM ` + ties + ` ORDER BY a FETCH FIRST 2 ROWS WITH TIES`, [][]driver.Value{row(i(1)), row(i(2)), row(i(2))}},
		{`SELECT a FROM ` + ties + ` ORDER BY a OFFSET 1 FETCH FIRST 1 ROWS WITH TIES`, [][]driver.Value{row(i(2)), row(i(2))}},
		{`SELECT a FROM ` + ties + ` ORDER BY a OFFSET 2 FETCH FIRST 1 ROWS WITH TIES`, [][]driver.Value{row(i(2))}},
		{`SELECT a FROM ` + ties + ` ORDER BY a FETCH FIRST 0 ROWS WITH TIES`, nil},
		// Set operations: INTERSECT binds tighter than UNION and EXCEPT, which go left to right.
		{`SELECT 1 UNION ALL SELECT 2 INTERSECT SELECT 2 ORDER BY 1`, [][]driver.Value{row(i(1)), row(i(2))}},
		{`SELECT 3 UNION SELECT 1 EXCEPT SELECT 1 ORDER BY 1`, [][]driver.Value{row(i(3))}},
		{`SELECT 1 EXCEPT SELECT 2 UNION SELECT 3 ORDER BY 1`, [][]driver.Value{row(i(1)), row(i(3))}},
		{`SELECT 1 UNION ALL SELECT 1`, [][]driver.Value{row(i(1)), row(i(1))}},
		{`SELECT 1 UNION SELECT 1`, [][]driver.Value{row(i(1))}},
		{`SELECT count(*) FROM (SELECT 'a '::bpchar UNION SELECT 'a'::bpchar) s`, [][]driver.Value{row(i(1))}},
		// bpchar ignores trailing blanks in DISTINCT and GROUP BY.
		{`SELECT count(*) FROM (SELECT DISTINCT x FROM ` + bp + `) s`, [][]driver.Value{row(i(1))}},
		{`SELECT count(*) FROM (SELECT x FROM ` + bp + ` GROUP BY x) s`, [][]driver.Value{row(i(1))}},
		// Aggregates.
		{`SELECT count(*), count(x), min(x), max(x), count(DISTINCT x) FROM (VALUES (1), (NULL), (1), (3)) v(x)`,
			[][]driver.Value{row(i(4), i(3), i(1), i(3), i(2))}},
		{`SELECT string_agg(x, ',' ORDER BY x) FROM (VALUES ('b'), ('a'), (NULL), ('c')) v(x)`, [][]driver.Value{row("a,b,c")}},
		{`SELECT string_agg(x, ',' ORDER BY x DESC) FILTER (WHERE x <> 'b') FROM (VALUES ('b'), ('a'), ('c')) v(x)`, [][]driver.Value{row("c,a")}},
		{`SELECT string_agg(x, ',') FROM (VALUES ('a')) v(x) WHERE false`, [][]driver.Value{row(n)}},
		{`SELECT x, count(*) FROM (VALUES (1), (1), (2)) v(x) GROUP BY x HAVING count(*) > 1`, [][]driver.Value{row(i(1), i(2))}},
		// Joins.
		{`SELECT l.a, r.b FROM (VALUES (1), (2)) l(a) LEFT JOIN (VALUES (2, 'x')) r(a, b) ON l.a = r.a ORDER BY 1`,
			[][]driver.Value{row(i(1), n), row(i(2), "x")}},
		{`SELECT l.a FROM (VALUES (1), (2)) l(a) JOIN (VALUES (2), (3)) r(a) ON l.a = r.a`, [][]driver.Value{row(i(2))}},
		{`SELECT a FROM (VALUES (1), (2)) l(a) FULL JOIN (VALUES (2), (3)) r(a) USING (a) ORDER BY 1`,
			[][]driver.Value{row(i(1)), row(i(2)), row(i(3))}},
		{`SELECT l.a, r.a FROM (VALUES (1)) l(a) RIGHT JOIN (VALUES (1), (2)) r(a) ON l.a = r.a ORDER BY 2`,
			[][]driver.Value{row(i(1), i(1)), row(n, i(2))}},
		// LIMIT and OFFSET.
		{`SELECT x FROM (VALUES (1), (2), (3), (4)) v(x) ORDER BY x LIMIT 2 OFFSET 1`, [][]driver.Value{row(i(2)), row(i(3))}},
		{`SELECT x FROM (VALUES (1), (2), (3), (4)) v(x) ORDER BY x OFFSET 3`, [][]driver.Value{row(i(4))}},
		{`SELECT x FROM (VALUES (1), (2)) v(x) ORDER BY x LIMIT NULL OFFSET NULL`, [][]driver.Value{row(i(1)), row(i(2))}},
		{`SELECT x FROM (VALUES (1), (2)) v(x) LIMIT 0`, nil},
		{`SELECT n FROM (SELECT x AS n FROM (VALUES (3), (1)) v(x) ORDER BY x) s ORDER BY n DESC`, [][]driver.Value{row(i(3)), row(i(1))}},
		// LATERAL that is inlined.
		{`SELECT n, m FROM (VALUES (1), (2)) v(n), LATERAL (SELECT n + 1 AS m) s ORDER BY 1`, [][]driver.Value{row(i(1), i(2)), row(i(2), i(3))}},
		{`SELECT n, m FROM (VALUES (1), (2)) v(n) JOIN LATERAL (SELECT n + 1 AS m) s ON m > 2`, [][]driver.Value{row(i(2), i(3))}},
		// An inlined LATERAL item leaves the FROM list, and the join items around it keep their aliases.
		{`SELECT n, m, y FROM (VALUES (1), (2)) v(n), LATERAL (SELECT n + 1 AS m) s, (VALUES (1)) a(x) RIGHT JOIN (VALUES (5)) b(y) ON a.x = b.y ORDER BY 1`,
			[][]driver.Value{row(i(1), i(2), i(5)), row(i(2), i(3), i(5))}},
		{`SELECT a.amname, s.n FROM pg_am a, pg_language l JOIN LATERAL (SELECT l.lanname AS n) s ON true ORDER BY 1, 2 LIMIT 2`,
			[][]driver.Value{row("brin", "c"), row("brin", "internal")}},
		{`SELECT a.amname, s.n FROM pg_am a JOIN (pg_language l JOIN LATERAL (SELECT l.lanname AS n) s ON true) ON a.amname = 'btree' ORDER BY 2 LIMIT 2`,
			[][]driver.Value{row("btree", "c"), row("btree", "internal")}},
		// A VALUES list in a scalar sub-select, correlated or not, keeps its column names.
		{`SELECT (SELECT x.column1 FROM (VALUES (1, 'a')) x)`, [][]driver.Value{row(i(1))}},
		{`SELECT n, (SELECT x.column1 FROM (VALUES (n, t)) x) FROM (VALUES (1, 'a'), (2, NULL)) v(n, t) ORDER BY n`,
			[][]driver.Value{row(i(1), i(1)), row(i(2), i(2))}},
		{`SELECT n, (SELECT x.b FROM (VALUES (n, t)) x(a, b)) FROM (VALUES (1, 'a'), (2, NULL)) v(n, t) ORDER BY n`,
			[][]driver.Value{row(i(1), "a"), row(i(2), n)}},
		{`SELECT n, (SELECT x.column1 FROM (VALUES (n, t), (n + 10, t)) x ORDER BY 1 DESC LIMIT 1) FROM (VALUES (1, 'a'), (2, NULL)) v(n, t) ORDER BY n`,
			[][]driver.Value{row(i(1), i(11)), row(i(2), i(12))}},
		{`SELECT n, (SELECT row_to_json(x) FROM (VALUES (n, t)) x) FROM (VALUES (1, 'a'), (2, NULL)) v(n, t) ORDER BY n`,
			[][]driver.Value{row(i(1), `{"column1":1,"column2":"a"}`), row(i(2), `{"column1":2,"column2":null}`)}},
		// Whatever the form of the first row's items, a column among them does not rename the columns: a cast,
		// a relabel, a literal first, a COLLATE.
		{`SELECT n, (SELECT x.column2 FROM (VALUES (1, n::int8)) x) FROM (VALUES (1), (2)) v(n) ORDER BY n`,
			[][]driver.Value{row(i(1), i(1)), row(i(2), i(2))}},
		{`SELECT n, (SELECT x.column1 FROM (VALUES (n::oid), (7)) x ORDER BY 1 LIMIT 1) FROM (VALUES (1), (2)) v(n) ORDER BY n`,
			[][]driver.Value{row(i(1), i(1)), row(i(2), i(2))}},
		{`SELECT n, (SELECT x.column1 FROM (VALUES (t COLLATE "C")) x) FROM (VALUES (1, 'a')) v(n, t)`,
			[][]driver.Value{row(i(1), "a")}},
		// Constant keys are no ordinals: GROUP BY keeps one group for rows and none for no row.
		{`SELECT 5 AS k, count(*) FROM pg_am GROUP BY k`, [][]driver.Value{row(i(5), i(7))}},
		{`SELECT count(*), true AS t FROM pg_am GROUP BY t`, [][]driver.Value{row(i(7), i(1))}},
		{`SELECT 5 AS k, count(*) FROM pg_am WHERE false GROUP BY k`, nil},
		{`SELECT count(*) FROM (SELECT amname FROM pg_am ORDER BY 2::int4) s`, [][]driver.Value{row(i(7))}},
		{`SELECT count(*) FROM (SELECT amname FROM pg_am ORDER BY 2::int4, amname) s`, [][]driver.Value{row(i(7))}},
		// DISTINCT ON with LIMIT and OFFSET (R14): they apply to the rows that remain.
		{`SELECT DISTINCT ON (a) a, b FROM (VALUES (1, 'x'), (1, 'y'), (2, 'z'), (3, 'w')) v(a, b) ORDER BY a, b LIMIT 2`,
			[][]driver.Value{row(i(1), "x"), row(i(2), "z")}},
		{`SELECT DISTINCT ON (a) a, b FROM (VALUES (1, 'x'), (1, 'y'), (2, 'z'), (3, 'w')) v(a, b) ORDER BY a, b OFFSET 1`,
			[][]driver.Value{row(i(2), "z"), row(i(3), "w")}},
		{`SELECT DISTINCT ON (a) a, b FROM (VALUES (1, 'x'), (1, 'y'), (2, 'z'), (3, 'w')) v(a, b) ORDER BY a, b LIMIT 1 OFFSET 1`,
			[][]driver.Value{row(i(2), "z")}},
		// bpchar min and max compare without the trailing blanks.
		{`SELECT max(x), min(x) FROM (VALUES ('a '::char(3)), ('b'::char(3))) v(x)`, [][]driver.Value{row("b  ", "a  ")}},
		{`SELECT max(x) FROM (VALUES ('a '::bpchar), (E'a\001'::bpchar)) v(x)`, [][]driver.Value{row("a\x01")}},
		{`SELECT min(x) = 'a'::bpchar, max(x) = 'b'::bpchar FROM (VALUES ('b'::bpchar), ('a '::bpchar), ('a'::bpchar), ('b  '::bpchar)) v(x)`,
			[][]driver.Value{row(i(1), i(1))}},
		// A sub-link is volatile only when its query calls a volatile function (R22).
		{`SELECT (SELECT 1) < ANY (SELECT 2)`, [][]driver.Value{row(i(1))}},
		{`SELECT CASE (SELECT 'a'::bpchar) WHEN 'a'::bpchar THEN 1 WHEN 'b'::bpchar THEN 2 END`, [][]driver.Value{row(i(1))}},
		{`SELECT NULLIF((SELECT 1), 2), NULLIF((SELECT 2), 2)`, [][]driver.Value{row(i(1), n)}},
	} {
		p, err := h.plan(t, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		rows := runPlan(t, h, p)
		if len(rows) != len(c.want) {
			t.Errorf("%s: rows %v, want %v", c.sql, rows, c.want)
			continue
		}
		for r := range rows {
			if len(rows[r]) != len(c.want[r]) {
				t.Errorf("%s: row %d is %v, want %v", c.sql, r, rows[r], c.want[r])
				continue
			}
			for k, v := range rows[r] {
				if !same(v, c.want[r][k]) {
					t.Errorf("%s: row %d column %d is %#v, want %#v", c.sql, r, k+1, v, c.want[r][k])
				}
			}
		}
	}
}
