package session

import "testing"

// A session refuses to create a relation in pg_catalog (heap_create, heap.c:288), unless initdb's
// -O is on: SetAllowSystemTableMods.
func TestSystemTableMods(t *testing.T) {
	s := open(t, nil)
	stmts := []struct{ sql, name string }{
		{`CREATE TABLE pg_catalog.sm_t (a int)`, "sm_t"},
		{`CREATE VIEW pg_catalog.sm_v AS SELECT 1 AS a`, "sm_v"},
		{`CREATE SEQUENCE pg_catalog.sm_s`, "sm_s"},
	}
	for _, c := range stmts {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, "42501", `permission denied to create "pg_catalog.`+c.name+`"`)
		if pe.Detail != "System catalog modifications are currently disallowed." {
			t.Errorf("%s: detail %q", c.sql, pe.Detail)
		}
	}
	s.SetAllowSystemTableMods(true)
	for _, c := range stmts {
		mustRun(t, s, c.sql)
		got := mustRun(t, s, `SELECT relnamespace FROM pg_class WHERE relname = '`+c.name+`'`)
		if len(got.sets) != 1 || len(got.sets[0].rows) != 1 || got.sets[0].rows[0][0] != "11" {
			t.Errorf("%s: pg_class row %+v, want relnamespace 11", c.name, got.sets)
		}
	}
	s.SetAllowSystemTableMods(false)
	_, err := run(s, `CREATE TABLE pg_catalog.sm_t2 (a int)`)
	wantErr(t, err, "42501", `permission denied to create "pg_catalog.sm_t2"`)
}
