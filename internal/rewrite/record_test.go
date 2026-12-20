package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestWholeRow: the SQLite text of a whole-row reference is helper -60 over the columns of the row, with a header that
// holds the field names and types (pgtypes.RecordHeader: version 1, the count, then the type OID and the name of each
// field). {t} is the SQLite name of wr_d (id integer, t text, a dropped column, b boolean).
func TestWholeRow(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE wr_d (id integer, t text, gone integer, b boolean)`)
	e.ddl(`ALTER TABLE wr_d DROP COLUMN gone`)
	repl := strings.NewReplacer("{t}", e.table("wr_d"))
	const dRow = `pgi(-60, x'010317026964190174100162', r1_1.c1, r1_1.c2, r1_1.c4)` // id, t, b: no dropped column
	for _, c := range []struct{ sql, want string }{
		{`SELECT row_to_json(s) FROM (SELECT id, t FROM wr_d) s`,
			`SELECT pgv(3155, pgi(-60, x'010217026964190174', r1_1.c1, r1_1.c2)) AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {t} AS r2_1) AS r1_1`},
		{`SELECT row_to_json(d), row_to_json(d.*) FROM wr_d d`,
			`SELECT pgv(3155, ` + dRow + `) AS c1, pgv(3155, ` + dRow + `) AS c2 FROM {t} AS r1_1`},
		// the column aliases of a table do not name the fields: the row type does
		{`SELECT row_to_json(d) FROM wr_d AS d (k, v)`,
			`SELECT pgv(3155, ` + dRow + `) AS c1 FROM {t} AS r1_1`},
		{`SELECT row_to_json(s, true) FROM (SELECT id FROM wr_d) s`,
			`SELECT pgv(3156, pgi(-60, x'010117026964', r1_1.c1), 1) AS c1 FROM (SELECT r2_1.c1 AS c1 FROM {t} AS r2_1) AS r1_1`},
		{`SELECT json_agg(s ORDER BY s.id) FROM (SELECT id, t FROM wr_d) s`,
			`SELECT c1 FROM (SELECT pga(3175, 2249, pgi(-60, x'010217026964190174', r1_1.c1, r1_1.c2) ORDER BY r1_1.c1 NULLS LAST) AS c1, count(*) AS cj FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {t} AS r2_1) AS r1_1)`},
		{`WITH c AS (SELECT id FROM wr_d) SELECT row_to_json(c) FROM c`,
			`WITH pqlite_c1 AS (SELECT r2_1.c1 AS c1 FROM {t} AS r2_1) SELECT pgv(3155, pgi(-60, x'010117026964', r1_1.c1)) AS c1 FROM pqlite_c1 AS r1_1`},
		{`SELECT row_to_json(v) FROM (VALUES (1, 'a')) v (x, y)`,
			`SELECT pgv(3155, pgi(-60, x'0102170178190179', r1_1.c1, r1_1.c2)) AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM (SELECT column1 AS c1, column2 AS c2 FROM (VALUES (1, 'a'))) AS r2_1) AS r1_1`},
		// an inlined LATERAL sub-select: the row is built from the columns that stand for its expressions
		{`SELECT row_to_json(y) FROM wr_d d, LATERAL (SELECT d.id AS parent, d.t) y`,
			`SELECT pgv(3155, pgi(-60, x'01021706706172656e74190174', r1_1.c1, r1_1.c2)) AS c1 FROM {t} AS r1_1`},
		// count(s) counts the rows, and pg_typeof does not read the row
		{`SELECT count(s) FROM (SELECT id FROM wr_d) s`,
			`SELECT c1 FROM (SELECT count(1) AS c1, count(*) AS cj FROM (SELECT r2_1.c1 AS c1 FROM {t} AS r2_1) AS r1_1)`},
		{`SELECT pg_typeof(d), pg_typeof(s) FROM wr_d d, (SELECT 1 AS one) s`,
			`SELECT pgv(-3, 16386, NULL) AS c1, pgv(-3, 2249, NULL) AS c2 FROM {t} AS r1_1 CROSS JOIN (SELECT 1 AS c1) AS r1_2`},
		{`SELECT to_json(s), json_build_object('k', s), json_build_array(s) FROM (SELECT id FROM wr_d) s`,
			`SELECT pgv(3176, 2249, pgi(-60, x'010117026964', r1_1.c1)) AS c1, pgv(3200, 705, 'k', 2249, pgi(-60, x'010117026964', r1_1.c1)) AS c2, pgv(3198, 2249, pgi(-60, x'010117026964', r1_1.c1)) AS c3 FROM (SELECT r2_1.c1 AS c1 FROM {t} AS r2_1) AS r1_1`},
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
