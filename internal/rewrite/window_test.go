package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestWindowSQL: the SQLite text of window functions. {w} stands for the SQLite name of the table win_t,
// whose columns are id, g (text), v (numeric) and n (integer).
func TestWindowSQL(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE win_t (id integer, g text, v numeric, n integer)`)
	e.ddl(`CREATE TABLE win_u (x bigint, y text)`)
	e.ddl(`CREATE VIEW win_v AS SELECT id, rank() OVER w AS r FROM win_t WINDOW w AS (PARTITION BY g ORDER BY n ROWS 1 PRECEDING)`)
	repl := strings.NewReplacer("{w}", e.table("win_t"), "{u}", e.table("win_u"))
	for _, c := range []struct{ sql, want string }{
		{`SELECT id, row_number() OVER (PARTITION BY g ORDER BY id DESC) FROM win_t`,
			`SELECT c1, c2 FROM (SELECT r1_1.c1 AS c1, row_number() OVER (PARTITION BY r1_1.c2 ORDER BY r1_1.c1 DESC NULLS FIRST) AS c2, r1_1.c2 AS c3 FROM {w} AS r1_1)`},
		{`SELECT id, rank() OVER w, dense_rank() OVER w FROM win_t WINDOW w AS (ORDER BY v)`,
			`SELECT c1, c2, c3 FROM (SELECT r1_1.c1 AS c1, rank() OVER (ORDER BY pgi(-20, r1_1.c3) NULLS LAST) AS c2, dense_rank() OVER (ORDER BY pgi(-20, r1_1.c3) NULLS LAST) AS c3, r1_1.c3 AS c4 FROM {w} AS r1_1)`},
		{`SELECT sum(v) OVER (ORDER BY id) FROM win_t`,
			`SELECT c1 FROM (SELECT pga(2114, r1_1.c3) OVER (ORDER BY r1_1.c1 NULLS LAST) AS c1, r1_1.c1 AS c2 FROM {w} AS r1_1)`},
		{`SELECT sum(n) OVER (ORDER BY id ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) FROM win_t`,
			`SELECT c1 FROM (SELECT pga(2199023257660, r1_1.c4) OVER (ORDER BY r1_1.c1 NULLS LAST ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS c1, r1_1.c1 AS c2 FROM {w} AS r1_1)`},
		{`SELECT string_agg(g, ',') OVER (ORDER BY id ROWS BETWEEN CURRENT ROW AND UNBOUNDED FOLLOWING) FROM win_t`,
			`SELECT c1 FROM (SELECT pga(2199023259090, r1_1.c2, ',') OVER (ORDER BY r1_1.c1 NULLS LAST ROWS BETWEEN CURRENT ROW AND UNBOUNDED FOLLOWING) AS c1, r1_1.c1 AS c2 FROM {w} AS r1_1)`},
		{`SELECT sum(n) OVER (ORDER BY id ROWS BETWEEN 1 PRECEDING AND CURRENT ROW EXCLUDE CURRENT ROW) FROM win_t`,
			`SELECT c1 FROM (SELECT pga(2108, r1_1.c4) OVER (ORDER BY r1_1.c1 NULLS LAST ROWS BETWEEN 1 PRECEDING AND CURRENT ROW EXCLUDE CURRENT ROW) AS c1, r1_1.c1 AS c2 FROM {w} AS r1_1)`},
		{`SELECT count(*) FILTER (WHERE n > 1) OVER (ORDER BY id GROUPS BETWEEN 1 PRECEDING AND 1 FOLLOWING) FROM win_t`,
			`SELECT c1 FROM (SELECT count(*) FILTER (WHERE (r1_1.c4 > 1)) OVER (ORDER BY r1_1.c1 NULLS LAST GROUPS BETWEEN 1 PRECEDING AND 1 FOLLOWING) AS c1, r1_1.c1 AS c2 FROM {w} AS r1_1)`},
		{`SELECT sum(id) OVER (ORDER BY n DESC NULLS FIRST RANGE BETWEEN 2 PRECEDING AND 2 FOLLOWING) FROM win_t`,
			`SELECT c1 FROM (SELECT pga(2199023257660, r1_1.c1) OVER (ORDER BY r1_1.c4 DESC NULLS FIRST RANGE BETWEEN 2 PRECEDING AND 2 FOLLOWING) AS c1, r1_1.c4 AS c2 FROM {w} AS r1_1)`},
		{`SELECT ntile(3) OVER (ORDER BY id), nth_value(g, 2) OVER (ORDER BY id) FROM win_t`,
			`SELECT c1, c2 FROM (SELECT ntile(pgv(-47, 0, 3)) OVER (ORDER BY r1_1.c1 NULLS LAST) AS c1, nth_value(r1_1.c2, pgv(-47, 1, 2)) OVER (ORDER BY r1_1.c1 NULLS LAST) AS c2, r1_1.c1 AS c3 FROM {w} AS r1_1)`},
		{`SELECT nth_value(g, n) OVER (ORDER BY id) FROM win_t`,
			`SELECT c1 FROM (SELECT CASE WHEN (r1_1.c4) IS NULL THEN NULL ELSE nth_value(r1_1.c2, pgv(-47, 1, r1_1.c4)) OVER (ORDER BY r1_1.c1 NULLS LAST) END AS c1, r1_1.c1 AS c2 FROM {w} AS r1_1)`},
		{`SELECT lag(g) OVER (ORDER BY id), lead(g, 2) OVER (ORDER BY id), lag(g, 1, 'x') OVER (ORDER BY id), lag(g, n, 'x') OVER (ORDER BY id) FROM win_t`,
			`SELECT c1, c2, c3, c4 FROM (SELECT lag(r1_1.c2) OVER (ORDER BY r1_1.c1 NULLS LAST) AS c1, lead(r1_1.c2, 2) OVER (ORDER BY r1_1.c1 NULLS LAST) AS c2, lead(r1_1.c2, -(1), 'x') OVER (ORDER BY r1_1.c1 NULLS LAST) AS c3, CASE WHEN (r1_1.c4) IS NULL THEN NULL ELSE lead(r1_1.c2, -(r1_1.c4), 'x') OVER (ORDER BY r1_1.c1 NULLS LAST) END AS c4, r1_1.c1 AS c5 FROM {w} AS r1_1)`},
		{`SELECT first_value(v) OVER (PARTITION BY g ORDER BY id), last_value(v) OVER (PARTITION BY g ORDER BY id), percent_rank() OVER (ORDER BY id), cume_dist() OVER (ORDER BY id) FROM win_t`,
			`SELECT c1, c2, c3, c4 FROM (SELECT first_value(r1_1.c3) OVER (PARTITION BY r1_1.c2 ORDER BY r1_1.c1 NULLS LAST) AS c1, last_value(r1_1.c3) OVER (PARTITION BY r1_1.c2 ORDER BY r1_1.c1 NULLS LAST) AS c2, percent_rank() OVER (ORDER BY r1_1.c1 NULLS LAST) AS c3, cume_dist() OVER (ORDER BY r1_1.c1 NULLS LAST) AS c4, r1_1.c1 AS c5, r1_1.c2 AS c6 FROM {w} AS r1_1)`},
		{`SELECT g, rank() OVER (ORDER BY sum(v) DESC) FROM win_t GROUP BY g`,
			`SELECT c1, c2 FROM (SELECT r1_1.c2 AS c1, rank() OVER (ORDER BY pgi(-20, pga(2114, r1_1.c3)) DESC NULLS FIRST) AS c2, pga(2114, r1_1.c3) AS c3 FROM {w} AS r1_1 GROUP BY r1_1.c2)`},
		{`SELECT v, count(*) OVER (PARTITION BY v) FROM win_t GROUP BY v`,
			`SELECT c1, c2 FROM (SELECT pga(-31, r1_1.c3) AS c1, count(*) OVER (PARTITION BY pgi(-20, r1_1.c3)) AS c2 FROM {w} AS r1_1 GROUP BY pgi(-20, r1_1.c3))`},
		{`SELECT DISTINCT g, count(*) OVER (PARTITION BY g) FROM win_t`,
			`SELECT DISTINCT c1 AS c1, c2 AS c2 FROM (SELECT r1_1.c2 AS c1, count(*) OVER (PARTITION BY r1_1.c2) AS c2 FROM {w} AS r1_1)`},
		{`SELECT DISTINCT ON (g) g, row_number() OVER (ORDER BY id) FROM win_t ORDER BY g, id`,
			`SELECT c1, c2 FROM (SELECT r1_1.c2 AS c1, row_number() OVER (ORDER BY r1_1.c1 NULLS LAST) AS c2, r1_1.c1 AS c3, row_number() OVER (PARTITION BY r1_1.c2 ORDER BY r1_1.c2 NULLS LAST, r1_1.c1 NULLS LAST) AS rn FROM {w} AS r1_1) WHERE rn = 1 ORDER BY c1 NULLS LAST, c3 NULLS LAST`},
		{`SELECT id, row_number() OVER (ORDER BY id DESC) FROM win_t ORDER BY row_number() OVER (ORDER BY id DESC) LIMIT 2 OFFSET 1`,
			`SELECT c1, c2 FROM (SELECT r1_1.c1 AS c1, row_number() OVER (ORDER BY r1_1.c1 DESC NULLS FIRST) AS c2 FROM {w} AS r1_1) ORDER BY c2 NULLS LAST LIMIT 2 OFFSET 1`},
		{`INSERT INTO win_u SELECT row_number() OVER (), g FROM win_t`,
			`INSERT INTO {u} (c1, c2) SELECT r1_2.c1, r1_2.c2 FROM (SELECT c1, c2 FROM (SELECT row_number() OVER () AS c1, r2_1.c2 AS c2 FROM {w} AS r2_1)) AS r1_2`},
		{`SELECT DISTINCT ON (g) g, id FROM win_t ORDER BY g, row_number() OVER (ORDER BY id DESC)`,
			`SELECT c1, c2 FROM (SELECT *, row_number() OVER (PARTITION BY c1 ORDER BY c1 NULLS LAST, c3 NULLS LAST) AS rn FROM (SELECT r1_1.c2 AS c1, r1_1.c1 AS c2, row_number() OVER (ORDER BY r1_1.c1 DESC NULLS FIRST) AS c3 FROM {w} AS r1_1)) WHERE rn = 1 ORDER BY c1 NULLS LAST, c3 NULLS LAST`},
		{`SELECT DISTINCT ON (row_number() OVER (ORDER BY id)) id FROM win_t ORDER BY row_number() OVER (ORDER BY id)`,
			`SELECT c1 FROM (SELECT *, row_number() OVER (PARTITION BY c2 ORDER BY c2 NULLS LAST) AS rn FROM (SELECT r1_1.c1 AS c1, row_number() OVER (ORDER BY r1_1.c1 NULLS LAST) AS c2 FROM {w} AS r1_1)) WHERE rn = 1 ORDER BY c2 NULLS LAST`},
		{`SELECT id FROM win_t ORDER BY rank() OVER (ORDER BY g) FETCH FIRST 2 ROWS WITH TIES`,
			`SELECT c1 FROM (SELECT *, rank() OVER (ORDER BY c2 NULLS LAST) AS rk, row_number() OVER (ORDER BY c2 NULLS LAST) AS rn FROM (SELECT r1_1.c1 AS c1, rank() OVER (ORDER BY r1_1.c2 NULLS LAST) AS c2, r1_1.c2 AS c3 FROM {w} AS r1_1)) WHERE rk <= 2 AND rn > 0 ORDER BY c2 NULLS LAST`},
		{`SELECT row_number() OVER ()`,
			`SELECT c1 FROM (SELECT row_number() OVER () AS c1)`},
		{`SELECT * FROM win_v`,
			`SELECT r1_1.c1 AS c1, r1_1.c2 AS c2 FROM (SELECT c1, c2 FROM (SELECT r2_1.c1 AS c1, rank() OVER (PARTITION BY r2_1.c2 ORDER BY r2_1.c4 NULLS LAST ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS c2, r2_1.c4 AS c3, r2_1.c2 AS c4 FROM {w} AS r2_1)) AS r1_1`},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if got, want := p.Steps[0].(rewrite.ExecSQL).SQL, repl.Replace(c.want); got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}
}

// TestWindowNtileParam: the argument of ntile, which PostgreSQL reads once for a partition, may be a parameter
// under coercions and functions: it has one value for the whole statement. arg is its SQLite text.
func TestWindowNtileParam(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE win_t (id integer, g text, v numeric, n integer)`)
	e.a.ParamTypes = []uint32{pgoid.INT4OID}
	for _, c := range []struct{ sql, arg string }{
		{`$1`, `?1`},
		{`$1::int2`, `pgi(313, pgi(314, ?1))`},
		{`$1::text::int`, `pgi(-10, 25, 23, pgi(-10, 23, 25, ?1))`},
		{`$1::int8::int`, `pgi(480, pgi(481, ?1))`},
		{`$1 + 1`, `pgi(-1, ?1 + 1)`},
		{`abs($1)`, `pgi(1397, ?1)`},
	} {
		p, err := e.plan(`SELECT ntile(` + c.sql + `) OVER (ORDER BY id) FROM win_t`)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		want := `SELECT c1 FROM (SELECT CASE WHEN (` + c.arg + `) IS NULL THEN NULL ELSE ntile(pgv(-47, 0, ` + c.arg + `)) OVER (ORDER BY r1_1.c1 NULLS LAST) END AS c1, r1_1.c1 AS c2 FROM ` + e.table("win_t") + ` AS r1_1)`
		if got := p.Steps[0].(rewrite.ExecSQL).SQL; got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}
}

// TestWindowRefused: what window functions cannot do, and the error that a constant frame offset gets
// when the statement is planned.
func TestWindowRefused(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE win_t (id integer, g text, v numeric, n integer)`)
	e.a.ParamTypes = []uint32{pgoid.INT4OID}
	const ntileArg = "window function ntile with an argument that is not a constant or a parameter is not supported in pqlite yet"
	const volatile = "window functions with a volatile PARTITION BY or ORDER BY expression is not supported in pqlite yet"
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT unnest(ARRAY[1, 2]), row_number() OVER () FROM win_t`, "0A000", "window functions with set-returning functions in the select list is not supported in pqlite yet"},
		{`SELECT row_number() OVER (ORDER BY random()) FROM win_t`, "0A000", volatile},
		{`SELECT row_number() OVER (PARTITION BY random()) FROM win_t`, "0A000", volatile},
		{`SELECT nth_value(id, random()::integer) OVER () FROM win_t`, "0A000", "window function nth_value with a volatile argument is not supported in pqlite yet"},
		{`SELECT ntile(random()::integer) OVER () FROM win_t`, "0A000", ntileArg},
		{`SELECT ntile(n) OVER () FROM win_t`, "0A000", ntileArg},
		{`SELECT ntile($1 + n) OVER () FROM win_t`, "0A000", ntileArg},
		{`SELECT ntile(sum(n)::int) OVER () FROM win_t`, "0A000", ntileArg},
		{`SELECT ntile(($1 + random())::int) OVER () FROM win_t`, "0A000", ntileArg},
		{`SELECT ntile((SELECT 2)) OVER () FROM win_t`, "0A000", ntileArg},
		{`SELECT sum(id) OVER (ORDER BY id ROWS BETWEEN (SELECT 1) PRECEDING AND CURRENT ROW) FROM win_t`, "0A000", "a window frame offset that is not a constant is not supported in pqlite yet"},
		{`SELECT sum(id) OVER (ORDER BY id ROWS BETWEEN n PRECEDING AND CURRENT ROW) FROM win_t`, "42P10", "argument of ROWS must not contain variables"},
		{`SELECT sum(id) OVER (ORDER BY id ROWS BETWEEN NULL PRECEDING AND CURRENT ROW) FROM win_t`, "22004", "frame starting offset must not be null"},
		{`SELECT sum(id) OVER (ORDER BY id ROWS BETWEEN CURRENT ROW AND NULL FOLLOWING) FROM win_t`, "22004", "frame ending offset must not be null"},
		{`SELECT sum(id) OVER (ORDER BY id ROWS BETWEEN -1 PRECEDING AND CURRENT ROW) FROM win_t`, "22013", "frame starting offset must not be negative"},
		{`SELECT sum(id) OVER (ORDER BY id GROUPS BETWEEN CURRENT ROW AND -2 FOLLOWING) FROM win_t`, "22013", "frame ending offset must not be negative"},
		{`SELECT sum(id) OVER (ORDER BY id RANGE BETWEEN -1 PRECEDING AND CURRENT ROW) FROM win_t`, "22013", "invalid preceding or following size in window function"},
	} {
		_, err := e.plan(c.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("%s:\n got: %v\nwant: %s %s", c.sql, err, c.code, c.msg)
		}
	}
}
