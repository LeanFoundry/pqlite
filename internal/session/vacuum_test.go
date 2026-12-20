package session

import (
	"strings"
	"testing"
)

// TestVacuumQueryString: VACUUM is refused in an explicit block and in a statement of a query
// string of several, where the statements before it have run (R46); ANALYZE is allowed in both.
func TestVacuumQueryString(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE sess_vac (a integer PRIMARY KEY)")

	c, err := run(s, "SELECT 1; VACUUM sess_vac")
	wantErr(t, err, "25001", "VACUUM cannot run inside a transaction block")
	if len(c.sets) != 1 || len(c.sets[0].rows) != 1 || c.sets[0].rows[0][0] != "1" {
		t.Errorf("the SELECT before the VACUUM sent %+v", c.sets)
	}
	_, err = run(s, "VACUUM sess_vac; SELECT 1")
	wantErr(t, err, "25001", "VACUUM cannot run inside a transaction block")
	_, err = run(s, "SET application_name = 'x'; VACUUM")
	wantErr(t, err, "25001", "VACUUM cannot run inside a transaction block")
	if got := show(t, s, "application_name"); got != "" {
		t.Errorf("application_name = %q: the failed query string must roll back", got)
	}

	for _, sql := range []string{"VACUUM sess_vac", "VACUUM", "VACUUM (FULL, ANALYZE) sess_vac", "ANALYZE sess_vac", "ANALYZE",
		"SELECT 1; ANALYZE sess_vac", "ANALYZE sess_vac; ANALYZE sess_vac"} {
		mustRun(t, s, sql)
	}
	c = mustRun(t, s, "VACUUM sess_vac")
	if len(c.tags) != 1 || c.tags[0] != "VACUUM" {
		t.Errorf("tags %v, want [VACUUM]", c.tags)
	}
	c = mustRun(t, s, "ANALYZE sess_vac")
	if len(c.tags) != 1 || c.tags[0] != "ANALYZE" {
		t.Errorf("tags %v, want [ANALYZE]", c.tags)
	}

	// A skipped relation is a WARNING.
	mustRun(t, s, "CREATE VIEW sess_vac_v AS SELECT a FROM sess_vac")
	c = mustRun(t, s, "VACUUM sess_vac_v")
	if len(c.notices) != 1 || c.notices[0].Severity != "WARNING" || c.notices[0].Message != `skipping "sess_vac_v" --- cannot vacuum non-tables or special system tables` {
		t.Errorf("notices %+v", c.notices)
	}

	// An explicit block: VACUUM fails it, ANALYZE does not.
	mustRun(t, s, "BEGIN")
	_, err = run(s, "VACUUM sess_vac")
	wantErr(t, err, "25001", "VACUUM cannot run inside a transaction block")
	_, err = run(s, "ANALYZE sess_vac")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "ANALYZE sess_vac")
	mustRun(t, s, "COMMIT")
}

// TestAllowInPlaceTablespaces: the GUC is off at start, and an empty LOCATION of CREATE TABLESPACE needs it.
func TestAllowInPlaceTablespaces(t *testing.T) {
	s := open(t, nil)
	if got := show(t, s, "allow_in_place_tablespaces"); got != "off" {
		t.Errorf("allow_in_place_tablespaces = %q, want off", got)
	}
	_, err := run(s, "CREATE TABLESPACE sess_tsp LOCATION ''")
	wantErr(t, err, "42P17", "tablespace location must be an absolute path")
	mustRun(t, s, "SET allow_in_place_tablespaces = on")
	c := mustRun(t, s, "CREATE TABLESPACE sess_tsp LOCATION ''")
	if len(c.tags) != 1 || c.tags[0] != "CREATE TABLESPACE" {
		t.Errorf("tags %v", c.tags)
	}
	_, err = run(s, "SELECT 1; DROP TABLESPACE sess_tsp")
	wantErr(t, err, "25001", "DROP TABLESPACE cannot run inside a transaction block")
	mustRun(t, s, "ALTER TABLESPACE sess_tsp RENAME TO sess_tsp2")
	mustRun(t, s, "ALTER TABLESPACE sess_tsp2 SET (seq_page_cost = 2)")
	mustRun(t, s, "DROP TABLESPACE sess_tsp2")
	mustRun(t, s, "RESET allow_in_place_tablespaces")
	if got := show(t, s, "allow_in_place_tablespaces"); got != "off" {
		t.Errorf("after RESET allow_in_place_tablespaces = %q", got)
	}
}

// TestVacuumReadOnly: VACUUM and ANALYZE are COMMAND_OK_IN_READ_ONLY_TXN (utility.c:282): they run in
// a read-only transaction (BEGIN READ ONLY is not supported in pqlite yet, so SET transaction_read_only = on
// makes the block read-only) with every check and WARNING they have outside one. The tablespace statements
// are refused there, before they take the writer.
func TestVacuumReadOnly(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE sess_vro (a integer PRIMARY KEY, b text)")
	mustRun(t, s, "CREATE VIEW sess_vro_v AS SELECT a FROM sess_vro")

	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET transaction_read_only = on")
	mustRun(t, s, "ANALYZE sess_vro")
	mustRun(t, s, "ANALYZE sess_vro (b)")
	mustRun(t, s, "ANALYZE")
	_, err := run(s, "ANALYZE sess_vro (nosuch)")
	wantErr(t, err, "42703", `column "nosuch" of relation "sess_vro" does not exist`)
	mustRun(t, s, "ROLLBACK")

	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET transaction_read_only = on")
	_, err = run(s, "ANALYZE sess_vro_nosuch")
	wantErr(t, err, "42P01", `relation "sess_vro_nosuch" does not exist`)
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET transaction_read_only = on")
	c := mustRun(t, s, "ANALYZE sess_vro_v")
	if len(c.notices) != 1 || c.notices[0].Message != `skipping "sess_vro_v" --- cannot analyze non-tables or special system tables` {
		t.Errorf("notices %+v", c.notices)
	}
	mustRun(t, s, "COMMIT")
	if s.write != nil {
		t.Error("the writer is still held after COMMIT")
	}

	// The default setting: VACUUM runs, in its implicit transaction, and its checks still apply.
	mustRun(t, s, "SET default_transaction_read_only = on")
	for _, sql := range []string{"VACUUM", "VACUUM sess_vro", "VACUUM (ANALYZE) sess_vro (b)", "ANALYZE", "VACUUM FULL sess_vro"} {
		c := mustRun(t, s, sql)
		if len(c.tags) != 1 || c.tags[0] != sql[:strings.IndexAny(sql+" ", " ")] {
			t.Errorf("%s: tags %v", sql, c.tags)
		}
	}
	c = mustRun(t, s, "VACUUM sess_vro_v")
	if len(c.notices) != 1 || c.notices[0].Message != `skipping "sess_vro_v" --- cannot vacuum non-tables or special system tables` {
		t.Errorf("notices %+v", c.notices)
	}
	_, err = run(s, "VACUUM sess_vro_nosuch")
	wantErr(t, err, "42P01", `relation "sess_vro_nosuch" does not exist`)
	_, err = run(s, "VACUUM sess_vro (a)")
	wantErr(t, err, "0A000", "ANALYZE option must be specified when a column list is provided")
	_, err = run(s, "VACUUM (NOSUCH)")
	wantErr(t, err, "42601", `unrecognized VACUUM option "nosuch"`)

	// DDL stays refused, tablespace statements included.
	for _, c := range []struct{ sql, tag string }{
		{"CREATE TABLESPACE sess_vro_ts LOCATION '/sess_vro'", "CREATE TABLESPACE"}, {"DROP TABLESPACE sess_vro_ts", "DROP TABLESPACE"},
		{"ALTER TABLESPACE sess_vro_ts SET (seq_page_cost = 1)", "ALTER TABLESPACE"},
		{"ALTER TABLESPACE sess_vro_ts RENAME TO sess_vro_ts2", "ALTER TABLESPACE"},
	} {
		_, err = run(s, c.sql)
		wantErr(t, err, "25006", "cannot execute "+c.tag+" in a read-only transaction")
		if s.write != nil {
			t.Errorf("%s took the writer", c.sql)
		}
	}

}
