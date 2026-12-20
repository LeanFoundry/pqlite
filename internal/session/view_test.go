package session

import "testing"

// The statements of tests/golden/ddl/view.sql that read a view, with the results that the golden
// records from PostgreSQL 18.7. The tables are VALUES lists, as INSERT is not there yet.
func TestSelectFromView(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ddl_view_t (a integer, b text)"},
		{sql: "CREATE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t WHERE a > 0"},
		{sql: "SELECT a, b FROM ddl_view_v ORDER BY a", rows: nil},
		{sql: "CREATE VIEW ddl_view_c (x, y) AS SELECT 1, 'two', 3 AS z"},
		{sql: "SELECT * FROM ddl_view_c", rows: []string{"1|two|3"}},
		{sql: "CREATE VIEW ddl_view_vals AS SELECT * FROM (VALUES (1, 'a'), (2, 'b'), (3, NULL)) v(n, s)"},
		{sql: "SELECT n, s FROM ddl_view_vals WHERE n > 1 ORDER BY n", rows: []string{"2|b", "3|<null>"}},
		{sql: "SELECT v.n, w.n FROM ddl_view_vals v JOIN ddl_view_vals w ON w.n = v.n + 1 ORDER BY 1", rows: []string{"1|2", "2|3"}},
		{sql: "SELECT count(*), max(s) FROM ddl_view_vals", rows: []string{"3|b"}},
		{sql: "SELECT n FROM ddl_view_vals WHERE n IN (SELECT n FROM ddl_view_vals WHERE s IS NULL)", rows: []string{"3"}},
		// An alias for the view, and one with column names.
		{sql: "SELECT q.m FROM ddl_view_vals AS q(m) WHERE m = 2", rows: []string{"2"}},
		// A view in the select list's subquery, and in a set operation.
		{sql: "SELECT (SELECT max(n) FROM ddl_view_vals)", rows: []string{"3"}},
		{sql: "SELECT n FROM ddl_view_vals UNION ALL SELECT n FROM ddl_view_vals WHERE n = 1 ORDER BY 1", rows: []string{"1", "1", "2", "3"}},
		// A view has no system columns.
		{sql: "SELECT ctid FROM ddl_view_vals", code: "42703", msg: `column "ctid" does not exist`, pos: 8},
		{sql: "SELECT * FROM ddl_view_nosuch", code: "42P01", msg: `relation "ddl_view_nosuch" does not exist`, pos: 15},
	})
}

// A set operation over columns of different types gives the common type, numeric here; a view of one
// is coerced the same way. The rows are those of PostgreSQL 18.7.
func TestSetOpMixedTypes(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "SELECT 1 UNION SELECT 1.0", rows: []string{"1"}},
		{sql: "SELECT 1 UNION SELECT 1.5 ORDER BY 1", rows: []string{"1", "1.5"}},
		{sql: "SELECT 1.50 UNION ALL SELECT 2", rows: []string{"1.50", "2"}},
		{sql: "SELECT 1 UNION SELECT 2 UNION SELECT 1.5 ORDER BY 1", rows: []string{"1", "1.5", "2"}},
		{sql: "SELECT 1.0 INTERSECT SELECT 1", rows: []string{"1.0"}},
		{sql: "SELECT 2 EXCEPT SELECT 2.0", rows: nil},
		{sql: "SELECT 1::int2 UNION ALL SELECT 2::int8 ORDER BY 1", rows: []string{"1", "2"}},
		{sql: "SELECT 'a'::varchar(3) UNION SELECT 'bc'::text ORDER BY 1", rows: []string{"a", "bc"}},
		{sql: "SELECT x, y FROM (SELECT 1 x, 'a' y UNION SELECT 2.5, 'b') s ORDER BY x", rows: []string{"1|a", "2.5|b"}},
		{sql: "SELECT pg_typeof(x), x FROM (SELECT 1.5::numeric(10,2) x UNION SELECT 2::numeric) s ORDER BY 2", rows: []string{"numeric|1.50", "numeric|2"}},
		{sql: "CREATE VIEW ddl_view_mix AS SELECT 1 AS n UNION SELECT 1.5"},
		{sql: "SELECT n FROM ddl_view_mix ORDER BY n", rows: []string{"1", "1.5"}},
	})
	c, err := run(s, "SELECT 1.5::numeric(10,2) UNION SELECT 2::numeric")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.sets[0].oids; len(got) != 1 || got[0] != 1700 {
		t.Errorf("column type OIDs %v, want [1700]", got)
	}
}

func TestViewOnView(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE VIEW ddl_view_vals AS SELECT * FROM (VALUES (1, 'a'), (2, 'b'), (3, NULL)) v(n, s)"},
		{sql: "CREATE VIEW ddl_view_vv AS SELECT n * 10 AS m, s FROM ddl_view_vals WHERE s IS NOT NULL"},
		{sql: "SELECT m, s FROM ddl_view_vv ORDER BY m", rows: []string{"10|a", "20|b"}},
		{sql: "CREATE VIEW ddl_view_vvv AS SELECT m FROM ddl_view_vv WHERE m IN (SELECT n * 10 FROM ddl_view_vals)"},
		{sql: "SELECT m FROM ddl_view_vvv ORDER BY m", rows: []string{"10", "20"}},
		// A view in another schema, and the search path at its creation and at its use.
		{sql: "CREATE SCHEMA ddl_view_s"},
		{sql: "CREATE VIEW ddl_view_s.v AS SELECT n FROM ddl_view_vals"},
		{sql: "SELECT n FROM ddl_view_s.v ORDER BY n", rows: []string{"1", "2", "3"}},
		{sql: "SET search_path = ddl_view_s"},
		{sql: "SELECT n FROM v ORDER BY n", rows: []string{"1", "2", "3"}},
		{sql: "RESET search_path"},
		// Two views of the same name that no alias tells apart.
		{sql: "CREATE VIEW public.v AS SELECT 1 AS n"},
		{sql: "SELECT count(*) FROM ddl_view_s.v, public.v", rows: []string{"3"}},
		{sql: "SELECT count(*) FROM public.v, public.v", code: "42712", msg: `table name "v" specified more than once`},
	})
}

// A view created in a transaction is there until it is rolled back.
func TestViewInTransaction(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE VIEW ddl_view_tx AS SELECT 1 AS a"},
		{sql: "SELECT a FROM ddl_view_tx", rows: []string{"1"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT a FROM ddl_view_tx", code: "42P01", msg: `relation "ddl_view_tx" does not exist`, pos: 15},
	})
}

// A cached plan that reads a view is not used once the view is replaced or dropped: the plan is keyed
// by the catalog version.
func TestViewPlanInvalidated(t *testing.T) {
	s := open(t, nil)
	const sql = "SELECT n FROM ddl_view_p ORDER BY n"
	runSteps(t, s, []seqStep{
		{sql: "CREATE VIEW ddl_view_p AS SELECT * FROM (VALUES (1), (2)) v(n)"},
		{sql: sql, rows: []string{"1", "2"}},
		{sql: sql, rows: []string{"1", "2"}},
	})
	if s.plans.Hits() != 1 {
		t.Fatalf("%d plan cache hits, want 1", s.plans.Hits())
	}
	runSteps(t, s, []seqStep{
		{sql: "CREATE OR REPLACE VIEW ddl_view_p AS SELECT * FROM (VALUES (10), (20), (30)) v(n)"},
		{sql: sql, rows: []string{"10", "20", "30"}},
		{sql: "DROP VIEW ddl_view_p"},
		{sql: sql, code: "42P01", msg: `relation "ddl_view_p" does not exist`, pos: 15},
		{sql: "CREATE VIEW ddl_view_p AS SELECT 5 AS n"},
		{sql: sql, rows: []string{"5"}},
	})
}

// The forms that give 0A000 until a later part, and a view as the target of a statement that changes
// rows, which WP2.6 adds.
func TestViewUnsupportedForms(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE VIEW ddl_view_v AS SELECT 1 AS a"},
		{sql: "CREATE VIEW ddl_view_x AS SELECT 1 AS a WITH CHECK OPTION", code: "0A000", msg: "WITH CHECK OPTION is not supported in pqlite yet"},
		{sql: "CREATE VIEW ddl_view_x WITH (security_barrier) AS SELECT 1 AS a", code: "0A000", msg: "view options are not supported in pqlite yet"},
		{sql: "CREATE RECURSIVE VIEW ddl_view_x (n) AS SELECT 1 UNION ALL SELECT n + 1 FROM ddl_view_x WHERE n < 3", code: "0A000", msg: "WITH in a view is not supported in pqlite yet"},
		{sql: "CREATE MATERIALIZED VIEW ddl_view_x AS SELECT 1 AS a", code: "0A000", msg: "CREATE MATERIALIZED VIEW is not supported in pqlite yet"},
		{sql: "INSERT INTO ddl_view_v VALUES (1)", code: "0A000", msg: `changing the view "ddl_view_v" is not supported in pqlite yet`, pos: 13},
		{sql: "UPDATE ddl_view_v SET a = 2", code: "0A000", msg: `changing the view "ddl_view_v" is not supported in pqlite yet`, pos: 8},
		{sql: "DELETE FROM ddl_view_v", code: "0A000", msg: `changing the view "ddl_view_v" is not supported in pqlite yet`, pos: 13},
	})
}

// FOR UPDATE OF names a view as it names a table (ApplyRetrieveRule keeps the entry's name), and
// then runs as FOR UPDATE alone does.
func TestViewForUpdateOf(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE VIEW ddl_view_f AS SELECT * FROM (VALUES (1)) v(n)"},
		{sql: "CREATE VIEW ddl_view_fa AS SELECT count(*) AS n FROM (VALUES (1)) v(n)"},
		{sql: "SELECT * FROM ddl_view_f FOR UPDATE", rows: []string{"1"}},
		{sql: "SELECT * FROM ddl_view_f FOR UPDATE OF ddl_view_f", rows: []string{"1"}},
		{sql: "SELECT * FROM ddl_view_f AS x FOR UPDATE OF x", rows: []string{"1"}},
		{sql: "SELECT * FROM ddl_view_fa FOR UPDATE OF ddl_view_fa", code: "0A000", msg: "FOR UPDATE is not allowed with aggregate functions"},
		// What names no entry, or one that has no name, is still not found.
		{sql: "SELECT * FROM ddl_view_f FOR UPDATE OF nosuch", code: "42P01", msg: `relation "nosuch" in FOR UPDATE clause not found in FROM clause`, pos: 40},
		{sql: "SELECT * FROM (SELECT 1) FOR UPDATE OF unnamed_subquery", code: "42P01", msg: `relation "unnamed_subquery" in FOR UPDATE clause not found in FROM clause`, pos: 40},
	})
}
