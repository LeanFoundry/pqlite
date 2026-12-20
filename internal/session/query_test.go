package session

import (
	"strings"
	"testing"
)

// rowsOf runs sql and returns the rows of its one result set, each as its values joined by "|".
func rowsOf(t *testing.T, s *Session, sql string) []string {
	t.Helper()
	c := mustRun(t, s, sql)
	if len(c.sets) != 1 {
		t.Fatalf("%s: %d result sets", sql, len(c.sets))
	}
	var out []string
	for i, r := range c.sets[0].rows {
		for j, null := range c.sets[0].nils[i] {
			if null {
				r[j] = "<null>"
			}
		}
		out = append(out, strings.Join(r, "|"))
	}
	return out
}

// A SELECT of a catalog table reaches the client: the RowDescription, a DataRow per row, and the
// tag of ExecutorRun (BuildQueryCompletionString, cmdtag.c:121).
func TestSelectCatalogTable(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, "SELECT amname FROM pg_am ORDER BY 1")
	if len(c.sets) != 1 {
		t.Fatalf("%d result sets", len(c.sets))
	}
	rs := c.sets[0]
	if len(rs.cols) != 1 || rs.cols[0] != "amname" || rs.oids[0] != 19 { // name
		t.Errorf("columns %v, types %v; want amname of type name", rs.cols, rs.oids)
	}
	var got []string
	for _, r := range rs.rows {
		got = append(got, r[0])
	}
	if want := "brin,btree,gin,gist,hash,heap,spgist"; strings.Join(got, ",") != want {
		t.Errorf("rows %v, want %s", got, want)
	}
	if len(c.tags) != 1 || c.tags[0] != "SELECT 7" {
		t.Errorf("tags %v, want [SELECT 7]", c.tags)
	}
}

func TestSelectOfLiterals(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, want string }{
		{"SELECT 1", "1"},
		{"SELECT 1 + 1, 'a' || 'b'", "2|ab"},
		{"SELECT pg_typeof(1)", "integer"},
		{"SELECT pg_typeof(1::int8), pg_typeof('x'::text), pg_typeof(NULL)", "bigint|text|unknown"},
		{"SELECT 23::regtype, 0::regtype, 999999::regtype", "integer|-|999999"},
		{"SELECT 1259::regclass", "pg_class"},
		// regprocout (regproc.c:136): the name, qualified when regprocin would not find it alone
		{"SELECT 65::regproc, 0::regproc, 999999::regproc, 1397::regproc", "int4eq|-|999999|pg_catalog.abs"},
		{"SELECT current_user, current_schema", "postgres|public"},
		{"SELECT current_setting('work_mem')", "4MB"},
		{"SELECT relname, relkind FROM pg_class WHERE oid = 1259", "pg_class|r"},
	} {
		if got := strings.Join(rowsOf(t, s, c.sql), ";"); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}
}

func TestSelectErrors(t *testing.T) {
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT 1/0", "22012", "division by zero"},
		{"SELECT 1 FROM nosuch", "42P01", `relation "nosuch" does not exist`},
		{"SELECT nosuch", "42703", `column "nosuch" does not exist`},
		{"SELECT nosuch(1)", "42883", "function nosuch(integer) does not exist"},
	} {
		_, err := run(open(t, nil), c.sql)
		wantErr(t, err, c.code, c.msg)
	}
}

// INSERT into a catalog table, UPDATE and DELETE are analyzed, and then refused until WP2.6; an analysis error comes first.
func TestDMLIsAnalyzedThenUnsupported(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{
		"INSERT INTO pg_am (amname) VALUES ('x')", "UPDATE pg_am SET amname = 'x'", "DELETE FROM pg_am",
	} {
		_, err := run(s, sql)
		wantErr(t, err, "0A000", "a change to the system catalog pg_am is not supported in pqlite yet")
	}
	for _, sql := range []string{"INSERT INTO nosuch VALUES (1)", "DELETE FROM nosuch"} {
		_, err := run(s, sql)
		wantErr(t, err, "42P01", `relation "nosuch" does not exist`)
	}
	_, err := run(s, "ALTER COLLATION t RENAME TO u")
	wantErr(t, err, "0A000", "ALTER COLLATION ... RENAME is not supported in pqlite yet")
}

// Folding bakes extra_float_digits into the constant, so a plan made under one value must not serve
// another (D10).
func TestSettingChangesThePlan(t *testing.T) {
	s := open(t, nil)
	const sql = "SELECT 0.1::float4::float8"
	if got := rowsOf(t, s, sql); got[0] != "0.10000000149011612" {
		t.Errorf("extra_float_digits 1: %v", got)
	}
	mustRun(t, s, "SET extra_float_digits = 0")
	if got := rowsOf(t, s, sql); got[0] != "0.100000001490116" { // 15 digits
		t.Errorf("extra_float_digits 0: %v", got)
	}
	mustRun(t, s, "SET extra_float_digits = 1")
	if got := rowsOf(t, s, sql); got[0] != "0.10000000149011612" {
		t.Errorf("extra_float_digits 1 again: %v", got)
	}
}

func TestPlanCache(t *testing.T) {
	s := open(t, nil)
	const sql = "SELECT amname FROM pg_am WHERE amname = 'heap'"
	rowsOf(t, s, sql)
	if s.plans.Hits() != 0 || s.plans.Len() != 1 {
		t.Fatalf("after the first run: %d hits, %d plans; want 0, 1", s.plans.Hits(), s.plans.Len())
	}
	if got := rowsOf(t, s, sql); len(got) != 1 || got[0] != "heap" {
		t.Errorf("the cached plan returned %v", got)
	}
	if s.plans.Hits() != 1 {
		t.Errorf("after the second run: %d hits, want 1", s.plans.Hits())
	}
	// Another search path is another key.
	mustRun(t, s, "SET search_path = pg_catalog")
	rowsOf(t, s, sql)
	if s.plans.Hits() != 1 || s.plans.Len() != 2 {
		t.Errorf("after SET search_path: %d hits, %d plans; want 1, 2", s.plans.Hits(), s.plans.Len())
	}
	rowsOf(t, s, sql)
	if s.plans.Hits() != 2 {
		t.Errorf("under the new search path: %d hits, want 2", s.plans.Hits())
	}
	// The index of the statement in its query string is part of the key.
	c := mustRun(t, s, "SELECT 1; SELECT 2")
	if len(c.sets) != 2 || c.sets[0].rows[0][0] != "1" || c.sets[1].rows[0][0] != "2" {
		t.Errorf("two statements: %+v", c.sets)
	}
}

// A stable function is not folded: a cached plan reads the setting of the run, not of the first one.
func TestCachedPlanReadsTheCurrentSetting(t *testing.T) {
	s := open(t, nil)
	const sql = "SELECT current_setting('application_name')"
	for _, v := range []string{"a", "b"} {
		mustRun(t, s, "SET application_name = '"+v+"'")
		if got := rowsOf(t, s, sql); got[0] != v {
			t.Errorf("after SET application_name = %s: %v", v, got)
		}
	}
	if s.plans.Hits() != 1 {
		t.Errorf("%d hits, want 1: the second run uses the plan of the first", s.plans.Hits())
	}
}

// current_schema reads the search_path of the moment it runs, not of the start of the statement
// (current_schema, name.c:279; fetch_search_path, namespace.c:4843).
func TestCurrentSchemaFollowsSearchPathInTheStatement(t *testing.T) {
	s := open(t, nil)
	const sql = "SELECT current_schema, set_config('search_path', 'pg_catalog', false), current_schema, current_schema"
	if got := rowsOf(t, s, sql); len(got) != 1 || got[0] != "public|pg_catalog|pg_catalog|pg_catalog" {
		t.Errorf("%s = %v, want public|pg_catalog|pg_catalog|pg_catalog", sql, got)
	}
	if got := rowsOf(t, s, "SELECT current_schema"); got[0] != "pg_catalog" {
		t.Errorf("the next statement: current_schema = %v, want pg_catalog", got)
	}
}
