package ddl

import (
	"context"
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// stats is the tables of the user relations that have a row in sqlite_stat1, which SQLite's ANALYZE
// writes: the only physical effect of VACUUM and ANALYZE.
func (e *env) stats() []string {
	e.t.Helper()
	if e.scalar(`SELECT count(*) FROM sqlite_schema WHERE name = 'sqlite_stat1'`) == "0" {
		return nil
	}
	var out []string
	for _, r := range e.rows(`SELECT DISTINCT tbl FROM sqlite_stat1 WHERE tbl GLOB 't[0-9]*' ORDER BY tbl`) {
		out = append(out, r[0])
	}
	return out
}

// warnings returns the messages of the WARNINGs sent since the last call, as "code message".
func (e *env) warnings() []string {
	e.t.Helper()
	var out []string
	for _, n := range e.notices {
		if n.Severity != "WARNING" {
			e.t.Errorf("notice %+v, want only warnings", n)
		}
		out = append(out, n.Code+" "+n.Message)
	}
	e.notices = nil
	return out
}

// TestVacuumAnalyze: VACUUM and ANALYZE take PostgreSQL's options and relation list; their only
// effect is SQLite's ANALYZE of the tables named, or of the database if none is, and a view or a
// sequence is skipped with a WARNING.
func TestVacuumAnalyze(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_vac_t (a integer PRIMARY KEY, b text)`)
	e.run(`CREATE TABLE ddl_vac_u (a integer PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_vac_w (a integer PRIMARY KEY)`)
	e.run(`CREATE VIEW ddl_vac_v AS SELECT a FROM ddl_vac_t`)
	e.run(`CREATE SEQUENCE ddl_vac_s`)
	e.insertRows("ddl_vac_t", "c1, c2", "(1, 'x')", "(2, 'y')")
	e.insertRows("ddl_vac_u", "c1", "(1)")
	e.insertRows("ddl_vac_w", "c1", "(1)")
	t1, u1 := e.phys("ddl_vac_t"), e.phys("ddl_vac_u")
	version := e.x.Tx.Version()

	// VACUUM without ANALYZE changes nothing, whatever its options.
	for _, sql := range []string{
		`VACUUM`, `VACUUM ddl_vac_t`, `VACUUM FULL ddl_vac_t`, `VACUUM (FULL, FREEZE, VERBOSE) ddl_vac_t, ddl_vac_u`,
		`VACUUM (DISABLE_PAGE_SKIPPING false, INDEX_CLEANUP auto, TRUNCATE on, PROCESS_TOAST, PROCESS_MAIN, PARALLEL 2, SKIP_LOCKED) ddl_vac_t`,
		`VACUUM (INDEX_CLEANUP 1, TRUNCATE off, BUFFER_USAGE_LIMIT '1MB', SKIP_DATABASE_STATS) ddl_vac_t`,
		`VACUUM (ONLY_DATABASE_STATS)`, `VACUUM (BUFFER_USAGE_LIMIT 0, ANALYZE false) ddl_vac_t`,
	} {
		if tag, err := e.exec(sql); err != nil || tag != "VACUUM" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
		if got := e.stats(); got != nil {
			t.Fatalf("%s wrote statistics for %v", sql, got)
		}
	}

	// ANALYZE of a table analyzes that table.
	if tag, err := e.exec(`ANALYZE ddl_vac_t`); err != nil || tag != "ANALYZE" {
		t.Fatalf("ANALYZE: %q, %v", tag, err)
	}
	if got := fmt.Sprint(e.stats()); got != fmt.Sprint([]string{t1}) {
		t.Errorf("after ANALYZE ddl_vac_t the statistics are for %s, want [%s]", got, t1)
	}
	// With a column list, ANALYZE of the same table twice, and VERBOSE and SKIP_LOCKED.
	for _, sql := range []string{`ANALYZE ddl_vac_t (b)`, `ANALYZE (SKIP_LOCKED) ddl_vac_t, ddl_vac_t`, `ANALYZE VERBOSE ddl_vac_t`,
		`ANALYZE (BUFFER_USAGE_LIMIT '256kB', VERBOSE false) ddl_vac_t (a, b)`} {
		if tag, err := e.exec(sql); err != nil || tag != "ANALYZE" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
	}
	// VACUUM with ANALYZE, in either spelling, analyzes the tables named, and with no list the database.
	for _, sql := range []string{`VACUUM ANALYZE ddl_vac_u`, `VACUUM FREEZE ANALYZE ddl_vac_u`, `VACUUM (ANALYZE, SKIP_LOCKED) ddl_vac_u (a)`,
		`VACUUM (FULL, ANALYZE) ddl_vac_u`} {
		if tag, err := e.exec(sql); err != nil || tag != "VACUUM" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
	}
	if got := fmt.Sprint(e.stats()); got != fmt.Sprint([]string{t1, u1}) {
		t.Errorf("after ANALYZE of both the statistics are for %s, want [%s %s]", got, t1, u1)
	}
	for _, sql := range []string{`ANALYZE`, `VACUUM ANALYZE`, `VACUUM (ANALYZE)`} {
		if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM sqlite_stat1`); err != nil {
			t.Fatal(err)
		}
		if _, err := e.exec(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		// SQLite analyzes every table, which includes the one of the sequence.
		want := fmt.Sprint([]string{t1, u1, e.phys("ddl_vac_w"), e.phys("ddl_vac_s")})
		if got := fmt.Sprint(e.stats()); got != want {
			t.Errorf("%s: statistics for %s, want %s", sql, got, want)
		}
	}
	if len(e.notices) != 0 {
		t.Errorf("notices %v", e.notices)
	}
	e.checkPhys()

	// A view or a sequence is skipped with a WARNING: VACUUM says so, and ANALYZE says so unless VACUUM did.
	if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM sqlite_stat1`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ sql, rel, what string }{
		{`VACUUM ddl_vac_v`, "ddl_vac_v", "vacuum"}, {`ANALYZE ddl_vac_v`, "ddl_vac_v", "analyze"},
		{`VACUUM ddl_vac_s`, "ddl_vac_s", "vacuum"}, {`ANALYZE ddl_vac_s`, "ddl_vac_s", "analyze"},
		{`VACUUM (ANALYZE) ddl_vac_v`, "ddl_vac_v", "vacuum"}, {`VACUUM (FULL) ddl_vac_s`, "ddl_vac_s", "vacuum"},
		{`VACUUM ddl_vac_t_pkey`, "ddl_vac_t_pkey", "vacuum"}, {`ANALYZE ddl_vac_t_pkey`, "ddl_vac_t_pkey", "analyze"},
		{`VACUUM (ANALYZE) ddl_vac_t_pkey`, "ddl_vac_t_pkey", "vacuum"},
	} {
		if _, err := e.exec(c.sql); err != nil {
			t.Fatalf("%s: %v", c.sql, err)
		}
		want := fmt.Sprintf(`01000 skipping "%s" --- cannot %s non-tables or special system tables`, c.rel, c.what)
		if got := e.warnings(); fmt.Sprint(got) != fmt.Sprint([]string{want}) {
			t.Errorf("%s: warnings %q, want %q", c.sql, got, want)
		}
	}
	// A relation that is skipped does not stop the next one, and the lookup of all comes first.
	if _, err := e.exec(`VACUUM (ANALYZE) ddl_vac_v, ddl_vac_u`); err != nil {
		t.Fatal(err)
	}
	if got, want := e.warnings(), []string{`01000 skipping "ddl_vac_v" --- cannot vacuum non-tables or special system tables`}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("warnings %q, want %q", got, want)
	}
	if got := fmt.Sprint(e.stats()); got != fmt.Sprint([]string{u1}) {
		t.Errorf("statistics for %s, want only %s", got, u1)
	}
	_, err := e.exec(`VACUUM (ANALYZE) ddl_vac_v, ddl_vac_nosuch`)
	wantErr(t, err, pgerr.UndefinedTable, `relation "ddl_vac_nosuch" does not exist`)
	if got := e.warnings(); len(got) != 0 {
		t.Errorf("warnings %q before the error of the lookup", got)
	}

	// A system catalog is a table: it is vacuumed and analyzed, with a column list, by its SQLite name.
	for _, sql := range []string{`ANALYZE pg_class`, `ANALYZE pg_class (relname)`, `VACUUM FULL pg_class`, `VACUUM ANALYZE pg_catalog.pg_attribute (attname)`} {
		if _, err := e.exec(sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
	e.wantExec(`ANALYZE pg_class (nosuch)`, "42703", `column "nosuch" of relation "pg_class" does not exist`, "")
	if got := e.warnings(); len(got) != 0 {
		t.Errorf("warnings %q for a catalog", got)
	}

	// No catalog row changed.
	if v := e.x.Tx.Version(); v != version {
		t.Errorf("catalog version %d after VACUUM and ANALYZE, %d before", v, version)
	}

	// The errors of ExecVacuum (vacuum.c:162), in its order, and of the lookup (vacuum.c:899) and
	// do_analyze_rel (analyze.c:278). at is where the caret goes, if there is one.
	for _, c := range []struct{ sql, code, msg, at string }{
		{`VACUUM ddl_vac_nosuch`, "42P01", `relation "ddl_vac_nosuch" does not exist`, ""},
		{`ANALYZE ddl_vac_nosuch`, "42P01", `relation "ddl_vac_nosuch" does not exist`, ""},
		{`ANALYZE ddl_vac_nosuch.t`, "3F000", `schema "ddl_vac_nosuch" does not exist`, ""},
		{`ANALYZE ddl_vac_t (nosuch)`, "42703", `column "nosuch" of relation "ddl_vac_t" does not exist`, ""},
		{`ANALYZE ddl_vac_t (ctid)`, "42703", `column "ctid" of relation "ddl_vac_t" does not exist`, ""},
		{`VACUUM ddl_vac_t (a)`, "0A000", `ANALYZE option must be specified when a column list is provided`, ""},
		{`VACUUM (ANALYZE) ddl_vac_t (a, a)`, "42701", `column "a" of relation "ddl_vac_t" appears more than once`, ""},
		{`VACUUM (NOSUCH) ddl_vac_t`, "42601", `unrecognized VACUUM option "nosuch"`, "NOSUCH"},
		{`VACUUM (ANALYZE, NOSUCH 1) ddl_vac_t`, "42601", `unrecognized VACUUM option "nosuch"`, "NOSUCH"},
		{`ANALYZE (FULL) ddl_vac_t`, "42601", `unrecognized ANALYZE option "full"`, "FULL"},
		{`ANALYZE (VERBOSE, ANALYZE) ddl_vac_t`, "42601", `unrecognized ANALYZE option "analyze"`, "ANALYZE) ddl"},
		{`VACUUM (FULL, PARALLEL 2) ddl_vac_t`, "0A000", `VACUUM FULL cannot be performed in parallel`, ""},
		{`VACUUM (PARALLEL -1) ddl_vac_t`, "42601", `parallel workers for vacuum must be between 0 and 1024`, "PARALLEL"},
		{`VACUUM (PARALLEL 1025) ddl_vac_t`, "42601", `parallel workers for vacuum must be between 0 and 1024`, "PARALLEL"},
		{`VACUUM (PARALLEL) ddl_vac_t`, "42601", `parallel option requires a value between 0 and 1024`, "PARALLEL"},
		{`VACUUM (PARALLEL 'x') ddl_vac_t`, "42601", `parallel requires an integer value`, ""},
		// A literal over the int4 range is a Float for PostgreSQL's lexer, and so is -2147483648.
		{`VACUUM (PARALLEL 2147483648) ddl_vac_t`, "42601", `parallel requires an integer value`, ""},
		{`VACUUM (PARALLEL 4294967297) ddl_vac_t`, "42601", `parallel requires an integer value`, ""},
		{`VACUUM (PARALLEL -2147483648) ddl_vac_t`, "42601", `parallel requires an integer value`, ""},
		{`VACUUM (PARALLEL 2147483647) ddl_vac_t`, "42601", `parallel workers for vacuum must be between 0 and 1024`, "PARALLEL"},
		{`VACUUM (VERBOSE 2) ddl_vac_t`, "42601", `verbose requires a Boolean value`, ""},
		{`VACUUM (SKIP_LOCKED 'maybe') ddl_vac_t`, "42601", `skip_locked requires a Boolean value`, ""},
		{`VACUUM (INDEX_CLEANUP maybe) ddl_vac_t`, "42601", `index_cleanup requires a Boolean value`, ""},
		{`VACUUM (TRUNCATE 2) ddl_vac_t`, "42601", `truncate requires a Boolean value`, ""},
		{`VACUUM (FULL, DISABLE_PAGE_SKIPPING) ddl_vac_t`, "0A000", `VACUUM option DISABLE_PAGE_SKIPPING cannot be used with FULL`, ""},
		{`VACUUM (FULL, PROCESS_TOAST false) ddl_vac_t`, "0A000", `PROCESS_TOAST required with VACUUM FULL`, ""},
		{`VACUUM (ONLY_DATABASE_STATS) ddl_vac_t`, "0A000", `ONLY_DATABASE_STATS cannot be specified with a list of tables`, ""},
		{`VACUUM (ONLY_DATABASE_STATS, ANALYZE)`, "0A000", `ONLY_DATABASE_STATS cannot be specified with other VACUUM options`, ""},
		{`VACUUM (BUFFER_USAGE_LIMIT '1MB', FULL) ddl_vac_t`, "0A000", `BUFFER_USAGE_LIMIT cannot be specified for VACUUM FULL`, ""},
		{`VACUUM (BUFFER_USAGE_LIMIT)`, "42601", `buffer_usage_limit requires a parameter`, ""},
		{`VACUUM (BUFFER_USAGE_LIMIT '64kB') ddl_vac_t`, "22023", `BUFFER_USAGE_LIMIT option must be 0 or between 128 kB and 16777216 kB`, ""},
		{`VACUUM (BUFFER_USAGE_LIMIT '17GB') ddl_vac_t`, "22023", `BUFFER_USAGE_LIMIT option must be 0 or between 128 kB and 16777216 kB`, ""},
		{`ANALYZE (BUFFER_USAGE_LIMIT 'x') ddl_vac_t`, "22023", `BUFFER_USAGE_LIMIT option must be 0 or between 128 kB and 16777216 kB`, ""},
		{`VACUUM (BUFFER_USAGE_LIMIT '0128') ddl_vac_t`, "22023", `BUFFER_USAGE_LIMIT option must be 0 or between 128 kB and 16777216 kB`, ""},
		{`VACUUM (BUFFER_USAGE_LIMIT 'inf') ddl_vac_t`, "22023", `BUFFER_USAGE_LIMIT option must be 0 or between 128 kB and 16777216 kB`, ""},
	} {
		e.wantExec(c.sql, c.code, c.msg, c.at)
	}
	// The hint of parse_int (guc.c:2871): a unit that is not one; octal 012 followed by a unit "8"; a value
	// over the int range; and none for what strtol does not take, such as inf.
	units := `Valid units for this parameter are "B", "kB", "MB", "GB", and "TB".`
	for _, c := range []struct{ val, hint string }{{"1 parsec", units}, {"0128", units}, {"3000000000", "Value exceeds integer range."},
		{"1e20", "Value exceeds integer range."}, {"inf", ""}, {"x", ""}, {"0x80", ""}} {
		_, err = e.exec(`VACUUM (BUFFER_USAGE_LIMIT '` + c.val + `') ddl_vac_t`)
		if c.val == "0x80" { // 128 kB
			if err != nil {
				t.Errorf("BUFFER_USAGE_LIMIT %s: %v", c.val, err)
			}
			continue
		}
		if pe := wantErr(t, err, "22023", `BUFFER_USAGE_LIMIT option must be 0 or between 128 kB and 16777216 kB`); pe.Hint != c.hint {
			t.Errorf("BUFFER_USAGE_LIMIT %s: hint %q, want %q", c.val, pe.Hint, c.hint)
		}
	}
	if len(e.stats()) != 1 || len(e.notices) != 0 {
		t.Errorf("a statement that failed left statistics %v or notices %v", e.stats(), e.notices)
	}
}

// TestVacuumInBlock: VACUUM cannot run in a transaction block or in a query string of several
// statements, but ANALYZE can. The options are checked first, then the block, then the relations.
func TestVacuumInBlock(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_vacb_t (a integer PRIMARY KEY)`)
	e.insertRows("ddl_vacb_t", "c1", "(1)")
	e.x.InBlock = true
	for _, sql := range []string{`VACUUM ddl_vacb_t`, `VACUUM`, `VACUUM ANALYZE ddl_vacb_t`, `VACUUM (FULL) ddl_vacb_t`, `VACUUM ddl_vacb_nosuch`} {
		e.wantExec(sql, "25001", "VACUUM cannot run inside a transaction block", "")
	}
	if got := e.stats(); got != nil {
		t.Errorf("a refused VACUUM ANALYZE wrote statistics for %v", got)
	}
	// ANALYZE is allowed, and its errors are those it has outside a block.
	if tag, err := e.exec(`ANALYZE ddl_vacb_t`); err != nil || tag != "ANALYZE" {
		t.Fatalf("ANALYZE in a block: %q, %v", tag, err)
	}
	if got := fmt.Sprint(e.stats()); got != fmt.Sprint([]string{e.phys("ddl_vacb_t")}) {
		t.Errorf("ANALYZE in a block: statistics for %s", got)
	}
	e.wantExec(`ANALYZE ddl_vacb_nosuch`, "42P01", `relation "ddl_vacb_nosuch" does not exist`, "")
	// ExecVacuum checks its options before vacuum() checks the block.
	e.wantExec(`VACUUM (NOSUCH) ddl_vacb_t`, "42601", `unrecognized VACUUM option "nosuch"`, "NOSUCH")
	e.wantExec(`VACUUM (FULL, PARALLEL 2) ddl_vacb_t`, "0A000", `VACUUM FULL cannot be performed in parallel`, "")
	e.wantExec(`VACUUM ddl_vacb_t (a)`, "0A000", `ANALYZE option must be specified when a column list is provided`, "")

	// Not top level: a statement of a function.
	e.x.InBlock, e.x.TopLevel = false, false
	e.wantExec(`VACUUM ddl_vacb_t`, "25001", "VACUUM cannot be executed from a function", "")
	e.x.TopLevel = true
	if tag, err := e.exec(`VACUUM ddl_vacb_t`); err != nil || tag != "VACUUM" {
		t.Fatalf("VACUUM outside a block: %q, %v", tag, err)
	}
}

// TestVacuumPartitioned: VACUUM and ANALYZE of a partitioned table skip nothing and warn of nothing, and ANALYZE
// analyzes the SQLite table that holds the rows of its partitions.
func TestVacuumPartitioned(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_vp (a int PRIMARY KEY, b int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_vp1 PARTITION OF ddl_vp FOR VALUES IN (1)`)
	e.insertRows("ddl_vp", "c1, c2", "(1, 1)")
	for _, sql := range []string{`VACUUM ddl_vp`, `VACUUM ddl_vp1`} {
		if _, err := e.exec(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if got := e.warnings(); len(got) != 0 {
			t.Errorf("%s: warnings %q", sql, got)
		}
	}
	if got := e.stats(); len(got) != 0 {
		t.Errorf("VACUUM analyzed %v", got)
	}
	for i, sql := range []string{`ANALYZE ddl_vp`, `VACUUM (ANALYZE) ddl_vp`} {
		if i > 0 {
			if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM sqlite_stat1`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.exec(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if got := e.warnings(); len(got) != 0 {
			t.Errorf("%s: warnings %q", sql, got)
		}
		if got, want := fmt.Sprint(e.stats()), fmt.Sprint([]string{e.phys("ddl_vp")}); got != want {
			t.Errorf("%s: statistics for %s, want %s", sql, got, want)
		}
	}
}
