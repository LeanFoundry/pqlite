package rewrite_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestWholeRowFence: a whole row feeds the json functions, count and pg_typeof and nothing else. Every other use is
// 0A000, never XX000 and never a record that another operation reads. 997 columns are the most that one call takes.
func TestWholeRowFence(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE wr_d (id integer PRIMARY KEY, t text)`)
	e.ddl(`CREATE TABLE wr_c (c wr_d)`)
	wide := func(n int) string {
		cols := make([]string, n)
		for i := range cols {
			cols[i] = "c" + strconv.Itoa(i) + " integer"
		}
		return strings.Join(cols, ", ")
	}
	e.ddl(`CREATE TABLE wr_wide (` + wide(999) + `)`)
	e.ddl(`CREATE TABLE wr_max (` + wide(998) + `)`)
	if _, err := e.plan(`SELECT row_to_json(w) FROM wr_max w`); err != nil {
		t.Errorf("998 columns: %v", err)
	}
	const s = `(SELECT 1 AS a) s`
	for _, sql := range []string{
		`SELECT s = s FROM ` + s,
		`SELECT 1 FROM ` + s + ` ORDER BY s`,
		`SELECT 1 FROM ` + s + ` GROUP BY s`,
		`SELECT DISTINCT s FROM ` + s,
		`SELECT s FROM ` + s + ` UNION SELECT s FROM ` + s,
		`SELECT s::text FROM ` + s,
		`SELECT array_agg(s) FROM ` + s,
		`SELECT count(DISTINCT s) FROM ` + s,
		`SELECT min(s) FROM ` + s,
		`SELECT ARRAY[s] FROM ` + s,
		`SELECT s IS NULL FROM ` + s,
		`SELECT s IN (s) FROM ` + s,
		`SELECT concat(s) FROM ` + s,
		`SELECT coalesce(s, s) FROM ` + s,
		`SELECT CASE WHEN s.a > 0 THEN s END FROM ` + s,
		// a record is a result column of the top-level SELECT only
		`SELECT 1 FROM (SELECT s FROM ` + s + `) t`,
		`WITH c AS (SELECT s FROM ` + s + `) SELECT 1 FROM c`,
		`SELECT s FROM ` + s + ` UNION ALL SELECT s FROM ` + s,
		`SELECT (SELECT s) FROM ` + s,
		`UPDATE wr_d SET t = 'x' FROM ` + s + ` WHERE false RETURNING s`,
		`SELECT y FROM (SELECT 1 AS a) x LEFT JOIN (SELECT 1 AS a WHERE false) y ON true`,
		`SELECT j FROM ((SELECT 1 AS a) x JOIN (SELECT 2 AS a) y ON true) AS j`,
		`SELECT s FROM ` + s + ` GROUP BY s`,
		`SELECT row_to_json(y) FROM (SELECT 1 AS a) x LEFT JOIN (SELECT 1 AS a WHERE false) y ON true`,
		`SELECT row_to_json(j) FROM ((SELECT 1 AS a) x JOIN (SELECT 2 AS a) y ON true) AS j`,
		`SELECT row_to_json(g) FROM unnest(ARRAY[1, 2]) WITH ORDINALITY AS g (x, n)`,
		`UPDATE wr_d SET t = row_to_json(wr_d)::text`,
		`DELETE FROM wr_d RETURNING row_to_json(wr_d)`,
		`INSERT INTO wr_d (id) VALUES (1) ON CONFLICT (id) DO UPDATE SET t = row_to_json(excluded)::text`,
		`INSERT INTO wr_d (id) VALUES (1) ON CONFLICT (id) DO UPDATE SET t = row_to_json(wr_d)::text`,
		`SELECT row_to_json(w) FROM wr_wide w`,
		// no record is stored: a column of a row type stays NULL
		`INSERT INTO wr_c (c) SELECT d FROM wr_d d`,
		`UPDATE wr_c SET c = (SELECT d FROM wr_d d)`,
	} {
		_, err := e.plan(sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
			t.Errorf("%.100s: got %v, want 0A000", sql, err)
		}
	}
}

// TestWholeRowDefinitions: an index, a default or a constraint that holds a whole row is 0A000.
func TestWholeRowDefinitions(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE wr_d (id integer PRIMARY KEY, t text)`)
	for _, sql := range []string{
		`CREATE TABLE wr_k (a integer, CHECK (row_to_json(wr_k) IS NOT NULL))`,
		`CREATE INDEX wr_i ON wr_d ((row_to_json(wr_d)::text))`,
		`ALTER TABLE wr_d ADD COLUMN u json DEFAULT row_to_json(wr_d)`,
	} {
		stmts, err := parser.Parse(sql)
		if err != nil || len(stmts) != 1 {
			t.Fatalf("%s: %d statements, %v", sql, len(stmts), err)
		}
		e.x.SQL = sql
		if _, err := ddl.Exec(context.Background(), e.x, stmts[0].Node); err == nil {
			t.Errorf("%s: no error", sql)
		} else if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
			t.Errorf("%s: %v, want 0A000", sql, err)
		}
	}
}

// A view over a whole row is its stored query, expanded into the statement that reads it.
func TestWholeRowView(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE wr_d (id integer PRIMARY KEY, t text)`)
	e.ddl(`CREATE VIEW wr_v AS SELECT row_to_json(d) AS j FROM wr_d d`)
	e.ddl(`CREATE VIEW wr_w AS SELECT d.id, d.t FROM wr_d d`)
	repl := strings.NewReplacer("{t}", e.table("wr_d"))
	for _, c := range []struct{ sql, want string }{
		{`SELECT j FROM wr_v`,
			`SELECT r1_1.c1 AS c1 FROM (SELECT pgv(3155, pgi(-60, x'010217026964190174', r2_1.c1, r2_1.c2)) AS c1 FROM {t} AS r2_1) AS r1_1`},
		{`SELECT row_to_json(w) FROM wr_w w`,
			`SELECT pgv(3155, pgi(-60, x'010217026964190174', r1_1.c1, r1_1.c2)) AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {t} AS r2_1) AS r1_1`},
		{`SELECT row_to_json(v) FROM wr_v v`,
			`SELECT pgv(3155, pgi(-60, x'010172016a', r1_1.c1)) AS c1 FROM (SELECT pgv(3155, pgi(-60, x'010217026964190174', r2_1.c1, r2_1.c2)) AS c1 FROM {t} AS r2_1) AS r1_1`},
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
