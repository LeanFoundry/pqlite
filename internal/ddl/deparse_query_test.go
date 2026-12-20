package ddl

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// viewDefSetup creates the tables that the views of TestViewDef read.
var viewDefSetup = []string{
	`CREATE TABLE vd_t (a int, b text, c numeric(10,2), d date, e int[])`,
	`CREATE TABLE vd_u (a int PRIMARY KEY, x text, y bigint)`,
	`CREATE SCHEMA vd_s`,
	`CREATE TABLE vd_s.vd_w (a int, z text)`,
}

func (e *env) viewDefSetup() {
	e.t.Helper()
	for _, sql := range viewDefSetup {
		e.run(sql)
	}
}

// TestViewDef checks the text of pg_get_viewdef against what PostgreSQL 18.7 prints for the same views
// (tests/golden/catalog/viewdef holds the rest of them).
func TestViewDef(t *testing.T) {
	e := newEnv(t)
	e.viewDefSetup()
	for _, tc := range []struct{ name, query, plain, pretty string }{
		{"v01", `SELECT a, b FROM vd_t WHERE a > 0`,
			" SELECT a,\n    b\n   FROM vd_t\n  WHERE (a > 0);",
			" SELECT a,\n    b\n   FROM vd_t\n  WHERE a > 0;"},
		{"v03", `SELECT t.a, u.x FROM vd_t t JOIN vd_u u ON t.a = u.a`,
			" SELECT t.a,\n    u.x\n   FROM (vd_t t\n     JOIN vd_u u ON ((t.a = u.a)));",
			" SELECT t.a,\n    u.x\n   FROM vd_t t\n     JOIN vd_u u ON t.a = u.a;"},
		{"v04", `SELECT * FROM vd_t JOIN vd_u USING (a)`,
			" SELECT vd_t.a,\n    vd_t.b,\n    vd_t.c,\n    vd_t.d,\n    vd_t.e,\n    vd_u.x,\n    vd_u.y\n   FROM (vd_t\n     JOIN vd_u USING (a));",
			" SELECT vd_t.a,\n    vd_t.b,\n    vd_t.c,\n    vd_t.d,\n    vd_t.e,\n    vd_u.x,\n    vd_u.y\n   FROM vd_t\n     JOIN vd_u USING (a);"},
		{"v06", `SELECT b, count(*) AS n, sum(c) FILTER (WHERE a > 1) AS s, max(d) FROM vd_t GROUP BY b HAVING count(*) > 1`,
			" SELECT b,\n    count(*) AS n,\n    sum(c) FILTER (WHERE (a > 1)) AS s,\n    max(d) AS max\n   FROM vd_t\n  GROUP BY b\n HAVING (count(*) > 1);",
			" SELECT b,\n    count(*) AS n,\n    sum(c) FILTER (WHERE a > 1) AS s,\n    max(d) AS max\n   FROM vd_t\n  GROUP BY b\n HAVING count(*) > 1;"},
		{"v08", `SELECT a FROM vd_t UNION ALL SELECT a FROM vd_u ORDER BY 1`,
			" SELECT vd_t.a\n   FROM vd_t\nUNION ALL\n SELECT vd_u.a\n   FROM vd_u\n  ORDER BY 1;",
			" SELECT vd_t.a\n   FROM vd_t\nUNION ALL\n SELECT vd_u.a\n   FROM vd_u\n  ORDER BY 1;"},
		{"v11", `SELECT a, row_number() OVER (PARTITION BY b ORDER BY a DESC) AS rn, sum(a) OVER w AS s, rank() OVER (ORDER BY c) AS r FROM vd_t WINDOW w AS (PARTITION BY b ORDER BY a ROWS BETWEEN 1 PRECEDING AND CURRENT ROW)`,
			" SELECT a,\n    row_number() OVER (PARTITION BY b ORDER BY a DESC) AS rn,\n    sum(a) OVER w AS s,\n    rank() OVER (ORDER BY c) AS r\n   FROM vd_t\n  WINDOW w AS (PARTITION BY b ORDER BY a ROWS BETWEEN 1 PRECEDING AND CURRENT ROW);",
			" SELECT a,\n    row_number() OVER (PARTITION BY b ORDER BY a DESC) AS rn,\n    sum(a) OVER w AS s,\n    rank() OVER (ORDER BY c) AS r\n   FROM vd_t\n  WINDOW w AS (PARTITION BY b ORDER BY a ROWS BETWEEN 1 PRECEDING AND CURRENT ROW);"},
		{"v13", `SELECT a FROM vd_t WHERE EXISTS (SELECT 1 FROM vd_u WHERE vd_u.a = vd_t.a) AND a IN (SELECT a FROM vd_u) AND a > ANY (SELECT y FROM vd_u) AND a <> ALL (SELECT a FROM vd_u) AND (SELECT max(y) FROM vd_u) > 3`,
			" SELECT a\n   FROM vd_t\n  WHERE ((EXISTS ( SELECT 1\n           FROM vd_u\n          WHERE (vd_u.a = vd_t.a))) AND (a IN ( SELECT vd_u.a\n           FROM vd_u)) AND (a > ANY ( SELECT vd_u.y\n           FROM vd_u)) AND (a <> ALL ( SELECT vd_u.a\n           FROM vd_u)) AND (( SELECT max(vd_u.y) AS max\n           FROM vd_u) > 3));",
			" SELECT a\n   FROM vd_t\n  WHERE (EXISTS ( SELECT 1\n           FROM vd_u\n          WHERE vd_u.a = vd_t.a)) AND (a IN ( SELECT vd_u.a\n           FROM vd_u)) AND (a > ANY ( SELECT vd_u.y\n           FROM vd_u)) AND (a <> ALL ( SELECT vd_u.a\n           FROM vd_u)) AND (( SELECT max(vd_u.y) AS max\n           FROM vd_u)) > 3;"},
		{"v17", `SELECT b, a, count(*) FROM vd_t GROUP BY ROLLUP (b, a)`,
			" SELECT b,\n    a,\n    count(*) AS count\n   FROM vd_t\n  GROUP BY ROLLUP(b, a);",
			" SELECT b,\n    a,\n    count(*) AS count\n   FROM vd_t\n  GROUP BY ROLLUP(b, a);"},
	} {
		e.run("CREATE VIEW vd_" + tc.name + " AS " + tc.query)
		for _, p := range []struct {
			pretty bool
			want   string
		}{{false, tc.plain}, {true, tc.pretty}} {
			got, found, err := e.deparser().ViewDef(ctxb, e.class("vd_"+tc.name).OID, PrettyFlags(p.pretty), 0)
			if err != nil || !found || got != p.want {
				t.Errorf("%s pretty=%v: %q, %v, %v; want %q", tc.name, p.pretty, got, found, err, p.want)
			}
		}
	}
	if _, found, err := e.deparser().ViewDef(ctxb, e.class("vd_u").OID, 0, 0); err != nil || found {
		t.Errorf("a table: found %v, %v", found, err)
	}
}

// TestViewDefRefused checks that a view of what the printer does not model is 0A000, not a wrong text.
func TestViewDefRefused(t *testing.T) {
	e := newEnv(t)
	e.viewDefSetup()
	e.run(`CREATE VIEW vd_rc AS SELECT a FROM vd_t WHERE (a, b) < (1, 'x')`)
	_, _, err := e.deparser().ViewDef(ctxb, e.class("vd_rc").OID, 0, 0)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
		t.Errorf("a row comparison: %v", err)
	}
}

// TestViewDefWrapAndRule checks the wrap column of pg_get_viewdef(oid, int) and pg_get_ruledef for the rule of a view.
func TestViewDefWrapAndRule(t *testing.T) {
	e := newEnv(t)
	e.viewDefSetup()
	e.run(`CREATE VIEW vd_w AS SELECT a, b, c, d, e FROM vd_t`)
	oid := e.class("vd_w").OID
	for _, tc := range []struct {
		wrap int
		want string
	}{
		{0, " SELECT a,\n    b,\n    c,\n    d,\n    e\n   FROM vd_t;"},
		{-1, " SELECT a, b, c, d, e\n   FROM vd_t;"},
		{10, " SELECT a,\n    b, c,\n    d, e\n   FROM vd_t;"},
	} {
		got, found, err := e.deparser().ViewDef(ctxb, oid, PrettyFlags(true), tc.wrap)
		if err != nil || !found || got != tc.want {
			t.Errorf("wrap %d: %q, %v, %v; want %q", tc.wrap, got, found, err, tc.want)
		}
	}
	rw, err := e.x.Tx.Snapshot.RewriteOf(ctxb, oid)
	if err != nil || rw == nil {
		t.Fatalf("rule: %v, %v", rw, err)
	}
	for _, tc := range []struct {
		pretty bool
		want   string
	}{
		{false, "CREATE RULE \"_RETURN\" AS\n    ON SELECT TO public.vd_w DO INSTEAD  SELECT a,\n    b,\n    c,\n    d,\n    e\n   FROM vd_t;"},
		{true, "CREATE RULE \"_RETURN\" AS\n    ON SELECT TO vd_w DO INSTEAD  SELECT a,\n    b,\n    c,\n    d,\n    e\n   FROM vd_t;"},
	} {
		got, found, err := e.deparser().RuleDef(ctxb, rw.OID, PrettyFlags(tc.pretty))
		if err != nil || !found || got != tc.want {
			t.Errorf("rule pretty=%v: %q, %v, %v; want %q", tc.pretty, got, found, err, tc.want)
		}
	}
}
