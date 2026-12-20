package ddl

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
)

// TestViewDefJSON checks the text of pg_get_viewdef of views that use the SQL/JSON constructors and IS JSON against
// what PostgreSQL 18.7 prints for the same views.
func TestViewDefJSON(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE vj (a int, b text, c int)`)
	for _, tc := range []struct{ name, query, plain, pretty string }{
		{"j01", `SELECT json_object('a': a, 'b' : b ABSENT ON NULL RETURNING jsonb) AS j FROM vj`,
			" SELECT JSON_OBJECT('a' : a, 'b' : b ABSENT ON NULL RETURNING jsonb) AS j\n   FROM vj;", ""},
		{"j02", `SELECT json_object('k' : 1 WITH UNIQUE KEYS RETURNING text) AS j, json_object('x' : 1 NULL ON NULL) AS j2`,
			" SELECT JSON_OBJECT('k' : 1 WITH UNIQUE KEYS RETURNING text) AS j,\n    JSON_OBJECT('x' : 1 RETURNING json) AS j2;", ""},
		{"j03", `SELECT json_array(a, b NULL ON NULL RETURNING jsonb) AS j, json_array(SELECT a FROM vj) AS q FROM vj`,
			" SELECT JSON_ARRAY(a, b NULL ON NULL RETURNING jsonb) AS j,\n    ( SELECT JSON_ARRAYAGG(q.a RETURNING json) AS \"json_arrayagg\"\n           FROM ( SELECT vj_1.a\n                   FROM vj vj_1) q(a)) AS q\n   FROM vj;", ""},
		{"j04", `SELECT json_objectagg(b : a ABSENT ON NULL WITH UNIQUE KEYS) FILTER (WHERE a > 1) AS j, json_arrayagg(a ORDER BY c NULL ON NULL RETURNING jsonb) AS k FROM vj`,
			" SELECT JSON_OBJECTAGG(b : a ABSENT ON NULL WITH UNIQUE KEYS RETURNING json) FILTER (WHERE (a > 1)) AS j,\n    JSON_ARRAYAGG(a ORDER BY c NULL ON NULL RETURNING jsonb) AS k\n   FROM vj;",
			" SELECT JSON_OBJECTAGG(b : a ABSENT ON NULL WITH UNIQUE KEYS RETURNING json) FILTER (WHERE a > 1) AS j,\n    JSON_ARRAYAGG(a ORDER BY c NULL ON NULL RETURNING jsonb) AS k\n   FROM vj;"},
		{"j05", `SELECT json_arrayagg(a) OVER (PARTITION BY c) AS w, json_objectagg(b : a) OVER (PARTITION BY c) AS w2 FROM vj`,
			" SELECT JSON_ARRAYAGG(a RETURNING json) OVER (PARTITION BY c) AS w,\n    JSON_OBJECTAGG(b : a RETURNING json) OVER (PARTITION BY c) AS w2\n   FROM vj;", ""},
		{"j06", `SELECT json('{"a":1}' WITH UNIQUE KEYS) AS j, json_scalar(a) AS s, json_serialize(b FORMAT JSON RETURNING bytea) AS z FROM vj`,
			" SELECT JSON('{\"a\":1}'::text WITH UNIQUE KEYS) AS j,\n    JSON_SCALAR(a) AS s,\n    JSON_SERIALIZE(b FORMAT JSON RETURNING bytea) AS z\n   FROM vj;", ""},
		{"j07", `SELECT b IS JSON AS p, b IS JSON OBJECT AS o, b IS JSON ARRAY WITH UNIQUE KEYS AS ar, b IS JSON SCALAR AS sc, b IS NOT JSON VALUE AS nv FROM vj`,
			" SELECT (b IS JSON) AS p,\n    (b IS JSON OBJECT) AS o,\n    (b IS JSON ARRAY WITH UNIQUE KEYS) AS ar,\n    (b IS JSON SCALAR) AS sc,\n    (NOT (b IS JSON)) AS nv\n   FROM vj;",
			" SELECT b IS JSON AS p,\n    b IS JSON OBJECT AS o,\n    b IS JSON ARRAY WITH UNIQUE KEYS AS ar,\n    b IS JSON SCALAR AS sc,\n    NOT b IS JSON AS nv\n   FROM vj;"},
		{"j08", `SELECT json_object(b : b FORMAT JSON) o, json_array(c::text::bytea FORMAT JSON ENCODING UTF8 RETURNING bytea) a1, json_array(c::text::bytea FORMAT JSON ENCODING UTF16 RETURNING bytea) a2 FROM vj`,
			" SELECT JSON_OBJECT(b : b FORMAT JSON RETURNING json) AS o,\n    JSON_ARRAY(((c)::text)::bytea FORMAT JSON ENCODING UTF8 RETURNING bytea) AS a1,\n    JSON_ARRAY(((c)::text)::bytea FORMAT JSON ENCODING UTF16 RETURNING bytea) AS a2\n   FROM vj;",
			" SELECT JSON_OBJECT(b : b FORMAT JSON RETURNING json) AS o,\n    JSON_ARRAY(c::text::bytea FORMAT JSON ENCODING UTF8 RETURNING bytea) AS a1,\n    JSON_ARRAY(c::text::bytea FORMAT JSON ENCODING UTF16 RETURNING bytea) AS a2\n   FROM vj;"},
	} {
		e.run("CREATE VIEW vj_" + tc.name + " AS " + tc.query)
		pretty := tc.pretty
		if pretty == "" {
			pretty = tc.plain
		}
		for _, p := range []struct {
			pretty bool
			want   string
		}{{false, tc.plain}, {true, pretty}} {
			got, found, err := e.deparser().ViewDef(ctxb, e.class("vj_"+tc.name).OID, PrettyFlags(p.pretty), 0)
			if err != nil || !found || got != p.want {
				t.Errorf("%s pretty=%v: %q, %v, %v; want %q", tc.name, p.pretty, got, found, err, p.want)
			}
		}
	}
}

// TestViewDefJSONQuery checks the text of pg_get_viewdef of views that use JSON_EXISTS, JSON_VALUE and JSON_QUERY
// against what PostgreSQL 18.7 prints for the same views.
func TestViewDefJSONQuery(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE vj (a int, b text, c int)`)
	for _, tc := range []struct{ name, query, plain, pretty string }{
		{"q1", `SELECT JSON_EXISTS(b, '$.a' PASSING a AS x, c AS "Y z") AS e, JSON_EXISTS(b::jsonb, '$.a' ERROR ON ERROR) AS e2, JSON_EXISTS(b, '$.a' UNKNOWN ON ERROR) AS e3 FROM vj`,
			" SELECT JSON_EXISTS(b, '$.\"a\"' PASSING a AS x, c AS \"Y z\") AS e,\n    JSON_EXISTS((b)::jsonb, '$.\"a\"' ERROR ON ERROR) AS e2,\n    JSON_EXISTS(b, '$.\"a\"' UNKNOWN ON ERROR) AS e3\n   FROM vj;",
			" SELECT JSON_EXISTS(b, '$.\"a\"' PASSING a AS x, c AS \"Y z\") AS e,\n    JSON_EXISTS(b::jsonb, '$.\"a\"' ERROR ON ERROR) AS e2,\n    JSON_EXISTS(b, '$.\"a\"' UNKNOWN ON ERROR) AS e3\n   FROM vj;"},
		{"q2", `SELECT JSON_VALUE(b, '$.a' RETURNING numeric(5,2) DEFAULT 1 + 2 ON EMPTY ERROR ON ERROR) AS v, JSON_VALUE(b FORMAT JSON, '$.a') AS v2 FROM vj`,
			" SELECT JSON_VALUE(b, '$.\"a\"' RETURNING numeric(5,2) DEFAULT ((1 + 2))::numeric(5,2) ON EMPTY ERROR ON ERROR) AS v,\n    JSON_VALUE(b FORMAT JSON, '$.\"a\"' RETURNING text) AS v2\n   FROM vj;",
			" SELECT JSON_VALUE(b, '$.\"a\"' RETURNING numeric(5,2) DEFAULT (1 + 2)::numeric(5,2) ON EMPTY ERROR ON ERROR) AS v,\n    JSON_VALUE(b FORMAT JSON, '$.\"a\"' RETURNING text) AS v2\n   FROM vj;"},
		{"q3", `SELECT JSON_QUERY(b, '$.a' RETURNING text OMIT QUOTES) AS q, JSON_QUERY(b, '$.a' RETURNING json WITH UNCONDITIONAL WRAPPER EMPTY OBJECT ON EMPTY) AS q2, JSON_QUERY(b, '$.a' RETURNING bytea FORMAT JSON ENCODING UTF8) AS q3, JSON_QUERY(b, '$.a' RETURNING text FORMAT JSON) AS q4, JSON_QUERY(b, '$.a' DEFAULT '1' ON ERROR) AS q5 FROM vj`,
			" SELECT JSON_QUERY(b, '$.\"a\"' RETURNING text WITHOUT WRAPPER OMIT QUOTES) AS q,\n    JSON_QUERY(b, '$.\"a\"' RETURNING json WITH UNCONDITIONAL WRAPPER KEEP QUOTES EMPTY OBJECT ON EMPTY) AS q2,\n    JSON_QUERY(b, '$.\"a\"' RETURNING bytea WITHOUT WRAPPER KEEP QUOTES) AS q3,\n    JSON_QUERY(b, '$.\"a\"' RETURNING text WITHOUT WRAPPER KEEP QUOTES) AS q4,\n    JSON_QUERY(b, '$.\"a\"' RETURNING jsonb WITHOUT WRAPPER KEEP QUOTES DEFAULT '1'::jsonb ON ERROR) AS q5\n   FROM vj;",
			" SELECT JSON_QUERY(b, '$.\"a\"' RETURNING text WITHOUT WRAPPER OMIT QUOTES) AS q,\n    JSON_QUERY(b, '$.\"a\"' RETURNING json WITH UNCONDITIONAL WRAPPER KEEP QUOTES EMPTY OBJECT ON EMPTY) AS q2,\n    JSON_QUERY(b, '$.\"a\"' RETURNING bytea WITHOUT WRAPPER KEEP QUOTES) AS q3,\n    JSON_QUERY(b, '$.\"a\"' RETURNING text WITHOUT WRAPPER KEEP QUOTES) AS q4,\n    JSON_QUERY(b, '$.\"a\"' RETURNING jsonb WITHOUT WRAPPER KEEP QUOTES DEFAULT '1'::jsonb ON ERROR) AS q5\n   FROM vj;"},
		{"q4", `SELECT JSON_VALUE(b, 'strict $.a' RETURNING int) + 1 AS s, JSON_VALUE(b, '$.a')::int * 2 AS t, a + JSON_VALUE(b, '$.a' RETURNING int DEFAULT -1 ON ERROR) AS u, JSON_VALUE(b, ('$.' || 'a')::jsonpath) AS w FROM vj`,
			" SELECT (JSON_VALUE(b, 'strict $.\"a\"' RETURNING integer) + 1) AS s,\n    ((JSON_VALUE(b, '$.\"a\"' RETURNING text))::integer * 2) AS t,\n    (a + JSON_VALUE(b, '$.\"a\"' RETURNING integer DEFAULT '-1'::integer ON ERROR)) AS u,\n    JSON_VALUE(b, (('$.'::text || 'a'::text))::jsonpath RETURNING text) AS w\n   FROM vj;",
			" SELECT JSON_VALUE(b, 'strict $.\"a\"' RETURNING integer) + 1 AS s,\n    JSON_VALUE(b, '$.\"a\"' RETURNING text)::integer * 2 AS t,\n    a + JSON_VALUE(b, '$.\"a\"' RETURNING integer DEFAULT '-1'::integer ON ERROR) AS u,\n    JSON_VALUE(b, ('$.'::text || 'a'::text)::jsonpath RETURNING text) AS w\n   FROM vj;"},
	} {
		e.run("CREATE VIEW vj_" + tc.name + " AS " + tc.query)
		for _, p := range []struct {
			pretty bool
			want   string
		}{{false, tc.plain}, {true, tc.pretty}} {
			got, found, err := e.deparser().ViewDef(ctxb, e.class("vj_"+tc.name).OID, PrettyFlags(p.pretty), 0)
			if err != nil || !found || got != p.want {
				t.Errorf("%s pretty=%v: %q, %v, %v; want %q", tc.name, p.pretty, got, found, err, p.want)
			}
		}
	}
}

// TestViewDefJSONTable checks the text of pg_get_viewdef of views that use JSON_TABLE against what PostgreSQL 18.7
// prints for the same views (tests/golden/types/json/sqljson_table_def holds more of them). An empty text is not checked.
func TestViewDefJSONTable(t *testing.T) {
	e := newEnv(t)
	lines := func(l ...string) string { return strings.Join(l, "\n") + ";" }
	for _, tc := range []struct{ name, query, plain, pretty string }{
		// The names of the columns are those of COLUMNS, not those of the alias.
		{"t1", `SELECT a, b FROM JSON_TABLE(jsonb '[{"k": 1, "v": "x"}]', '$[*]' COLUMNS (k int, v text)) AS jt (a, b)`, "",
			lines(" SELECT a,", "    b", "   FROM JSON_TABLE(", `            '[{"k": 1, "v": "x"}]'::jsonb, '$[*]' AS json_table_path_0`, "            COLUMNS (",
				`                k integer PATH '$."k"',`, `                v text PATH '$."v"'`, "            )", "        ) jt")},
		// Paths without a name get json_table_path_N in the order of the plan.
		{"t2", `SELECT * FROM JSON_TABLE(jsonb '{"a": [{"b": [1, 2]}, {"b": [3]}], "c": [4]}', '$' COLUMNS (NESTED PATH '$.a[*]' COLUMNS (x int PATH '$.k' DEFAULT 5 ON EMPTY, NESTED PATH '$.b[*]' COLUMNS (y int PATH '$')), NESTED PATH '$.c[*]' AS named COLUMNS (z int PATH '$'), NESTED PATH '$.c[*]' COLUMNS (w int PATH '$'))) jt`, "",
			lines(" SELECT x,", "    y,", "    z,", "    w", "   FROM JSON_TABLE(", `            '{"a": [{"b": [1, 2]}, {"b": [3]}], "c": [4]}'::jsonb, '$' AS json_table_path_0`,
				"            COLUMNS (", `                NESTED PATH '$."a"[*]' AS json_table_path_1`, "                COLUMNS (", `                    x integer PATH '$."k"' DEFAULT 5 ON EMPTY,`,
				`                    NESTED PATH '$."b"[*]' AS json_table_path_2`, "                    COLUMNS (", "                        y integer PATH '$'", "                    )", "                ),",
				`                NESTED PATH '$."c"[*]' AS named`, "                COLUMNS (", "                    z integer PATH '$'", "                ),",
				`                NESTED PATH '$."c"[*]' AS json_table_path_3`, "                COLUMNS (", "                    w integer PATH '$'", "                )", "            )", "        ) jt")},
		// PASSING, EXISTS and the other kinds of column; the plain text has more parentheses.
		{"t3", `SELECT * FROM JSON_TABLE(jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c" COLUMNS (exists1 bool EXISTS PATH '$.aaa', exists2 int EXISTS PATH '$.aaa' TRUE ON ERROR, exists3 text EXISTS PATH 'strict $.aaa' UNKNOWN ON ERROR))`,
			lines(" SELECT exists1,", "    exists2,", "    exists3", "   FROM JSON_TABLE(", "            'null'::jsonb, '$[*]' AS json_table_path_0", "            PASSING",
				"                (1 + 2) AS a,", `                '"foo"'::json AS "b c"`, "            COLUMNS (", `                exists1 boolean EXISTS PATH '$."aaa"',`,
				`                exists2 integer EXISTS PATH '$."aaa"' TRUE ON ERROR,`, `                exists3 text EXISTS PATH 'strict $."aaa"' UNKNOWN ON ERROR`, "            )", "        )"),
			lines(" SELECT exists1,", "    exists2,", "    exists3", "   FROM JSON_TABLE(", "            'null'::jsonb, '$[*]' AS json_table_path_0", "            PASSING",
				"                1 + 2 AS a,", `                '"foo"'::json AS "b c"`, "            COLUMNS (", `                exists1 boolean EXISTS PATH '$."aaa"',`,
				`                exists2 integer EXISTS PATH '$."aaa"' TRUE ON ERROR,`, `                exists3 text EXISTS PATH 'strict $."aaa"' UNKNOWN ON ERROR`, "            )", "        )")},
	} {
		e.run("CREATE VIEW vjt_" + tc.name + " AS " + tc.query)
		for _, p := range []struct {
			pretty bool
			want   string
		}{{false, tc.plain}, {true, tc.pretty}} {
			if p.want == "" {
				continue
			}
			got, found, err := e.deparser().ViewDef(ctxb, e.class("vjt_"+tc.name).OID, PrettyFlags(p.pretty), 0)
			if err != nil || !found || got != p.want {
				t.Errorf("%s pretty=%v: %q, %v, %v; want %q", tc.name, p.pretty, got, found, err, p.want)
			}
		}
	}
}

// TestViewDefJSONTableOlderBuild checks that a view stored without the ColNames of its JSON_TABLE, as an earlier build
// wrote it, is refused as pg_get_viewdef refuses a construct (0A000, which pqlite_get_viewdef gives as NULL), not a panic.
func TestViewDefJSONTableOlderBuild(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE VIEW vjt_old AS SELECT * FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (a int PATH '$')) jt`)
	rw, err := e.x.Tx.Snapshot.RewriteOf(ctxb, e.class("vjt_old").OID)
	if err != nil || rw == nil {
		t.Fatalf("rule: %v, %v", rw, err)
	}
	n, err := analyze.UnmarshalNode(rw.Action)
	if err != nil {
		t.Fatal(err)
	}
	for _, rte := range n.(*analyze.Query).RTable {
		if rte.TableFunc != nil {
			rte.TableFunc.ColNames = nil
		}
	}
	old := *rw
	if old.Action, err = analyze.MarshalNode(n); err != nil {
		t.Fatal(err)
	}
	if err := e.x.Tx.DeleteRewrite(ctxb, rw.OID); err != nil {
		t.Fatal(err)
	}
	if err := e.x.Tx.InsertRewrite(ctxb, &old); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.deparser().ViewDef(ctxb, e.class("vjt_old").OID, 0, 0)
	if !IsViewDefRefused(err) || !strings.Contains(err.Error(), "stored by an older pqlite build") {
		t.Errorf("a view without ColNames: %v", err)
	}
}
