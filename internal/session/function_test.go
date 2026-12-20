package session

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// cfCalls counts the calls of the functions of the library sessfunc.
var cfCalls atomic.Int64

func init() {
	pgfunc.RegisterC("sessfunc", "add2", func(_ *pgfunc.Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		cfCalls.Add(1)
		var sum int64
		for _, a := range args {
			if a != nil {
				sum += a.(int64)
			}
		}
		return sum, nil
	})
	pgfunc.RegisterC("sessfunc", "ident", func(_ *pgfunc.Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { return args[0], nil })
	pgfunc.RegisterC("sessfunc", "memseen", func(c *pgfunc.Ctx, _ []pgtypes.Datum) (pgtypes.Datum, error) {
		cfMems = append(cfMems, c.Mem)
		return int64(1), nil
	})
}

// cfMems are the accountants that memseen saw.
var cfMems []*pgfunc.Accountant

func TestCreateFunctionC(t *testing.T) {
	t.Cleanup(pgfunc.ResetBoundC)
	s := open(t, nil)
	cell := func(sql string) string {
		t.Helper()
		c := mustRun(t, s, sql)
		if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
			t.Fatalf("%s: %d sets", sql, len(c.sets))
		}
		if c.sets[0].nils[0][0] {
			return "NULL"
		}
		return c.sets[0].rows[0][0]
	}
	c := mustRun(t, s, `CREATE FUNCTION add2s(int8, int8) RETURNS int8 AS 'sessfunc', 'add2' LANGUAGE C STRICT;
		CREATE FUNCTION add2n(int8, int8) RETURNS int8 AS '/pqlite/sessfunc.so', 'add2' LANGUAGE C;
		CREATE FUNCTION ident(anyelement) RETURNS anyelement AS '$libdir/sessfunc' LANGUAGE C STRICT`)
	if len(c.tags) != 3 || c.tags[0] != "CREATE FUNCTION" || c.tags[2] != "CREATE FUNCTION" {
		t.Errorf("tags %v", c.tags)
	}

	cfCalls.Store(0)
	if got := cell("SELECT add2s(1, 2)"); got != "3" {
		t.Errorf("add2s(1, 2) = %s", got)
	}
	// A strict function is not called with a NULL, a function that is not strict is.
	if got := cell("SELECT add2s(1, NULL)"); got != "NULL" || cfCalls.Load() != 1 {
		t.Errorf("add2s(1, NULL) = %s after %d calls; want NULL and no call", got, cfCalls.Load())
	}
	if got := cell("SELECT add2n(1, NULL)"); got != "1" || cfCalls.Load() != 2 {
		t.Errorf("add2n(1, NULL) = %s after %d calls; want 1 and a call", got, cfCalls.Load())
	}
	// A polymorphic result takes the type of the argument, and a row of a table calls it as well.
	if got := cell("SELECT ident('abc'::text)"); got != "abc" {
		t.Errorf("ident('abc') = %s", got)
	}
	mustRun(t, s, "CREATE TABLE cf_t (a int8, b int8); INSERT INTO cf_t VALUES (1, 10), (2, 20)")
	if got := cell("SELECT max(add2s(a, b)) FROM cf_t"); got != "22" {
		t.Errorf("max(add2s(a, b)) = %s", got)
	}
	if got := cell("SELECT pronargs || prolang::text || prosrc || probin FROM pg_proc WHERE proname = 'add2n'"); got != "213add2/pqlite/sessfunc.so" {
		t.Errorf("pg_proc row of add2n: %s", got)
	}

	// Errors of the statement, and a function the transaction rolls back.
	_, err := run(s, `CREATE FUNCTION nofile(int) RETURNS int AS 'nosuchfile' LANGUAGE C`)
	wantErr(t, err, "58P01", `could not access file "nosuchfile": No such file or directory`)
	mustRun(t, s, "BEGIN; CREATE FUNCTION rolled() RETURNS int8 AS 'sessfunc', 'add2' LANGUAGE C; ROLLBACK")
	_, err = run(s, "SELECT rolled()")
	wantErr(t, err, "42883", "function rolled() does not exist")
}

// TestCreateFunctionCRestart: after a restart, the pg_proc row is there and no function is bound to
// its OID, which a statement that uses the function binds again when it plans.
func TestCreateFunctionCRestart(t *testing.T) {
	t.Cleanup(pgfunc.ResetBoundC)
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	start := func() *Session { return startOn(t, db) }
	s := start()
	mustRun(t, s, `CREATE FUNCTION add2r(int8, int8) RETURNS int8 AS 'sessfunc', 'add2' LANGUAGE C STRICT`)
	s.Close()

	pgfunc.ResetBoundC()
	s = start()
	c := mustRun(t, s, "SELECT add2r(20, 22)")
	if got := c.sets[0].rows[0][0]; got != "42" {
		t.Errorf("add2r(20, 22) after a restart = %s", got)
	}
}

// startOn opens a session on a new handler, scheduler and caches over db: what a restart of the server
// gives.
func startOn(t *testing.T, db *sqlitex.DB) *Session {
	t.Helper()
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatal(err)
	}
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	sess, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	return sess.(*Session)
}

// TestSQLFuncGolden replays every statement of tests/golden/plpgsql/sqlfunc.sql in order and
// verifies rows, NULLs, tags, notices, error codes, messages, hints, positions and CONTEXT lines
// against the PostgreSQL 18.7 golden tests/golden/plpgsql/sqlfunc.out.
func TestSQLFuncGolden(t *testing.T) {
	s := open(t, nil)

	wantRows := func(sql string, want ...[]string) {
		t.Helper()
		c := mustRun(t, s, sql)
		if len(c.sets) != 1 {
			t.Fatalf("%s: got %d result sets, want 1", sql, len(c.sets))
		}
		got := make([][]string, len(c.sets[0].rows))
		for i, r := range c.sets[0].rows {
			row := make([]string, len(r))
			for j, v := range r {
				if c.sets[0].nils[i][j] {
					row[j] = "<NULL>"
				} else {
					row[j] = v
				}
			}
			got[i] = row
		}
		if len(got) != len(want) {
			t.Fatalf("%s: got %d rows %v, want %d rows %v", sql, len(got), got, len(want), want)
		}
		for i := range want {
			if !slices.Equal(got[i], want[i]) {
				t.Errorf("%s row %d: got %v, want %v", sql, i, got[i], want[i])
			}
		}
	}
	wantTag := func(sql, tag string) *capture {
		t.Helper()
		c := mustRun(t, s, sql)
		if len(c.tags) != 1 || c.tags[0] != tag {
			t.Errorf("%s: tags %v, want [%s]", sql, c.tags, tag)
		}
		return c
	}

	// Basic scalar function
	wantTag(`CREATE FUNCTION add2(a int, b int) RETURNS int LANGUAGE sql AS 'select a + b'`, "CREATE FUNCTION")
	wantRows(`SELECT add2(3, 4)`, []string{"7"})
	wantRows(`SELECT add2(10, NULL)`, []string{"<NULL>"})

	// $1 notation and IMMUTABLE STRICT
	wantTag(`CREATE FUNCTION add_pos(int, int) RETURNS int LANGUAGE sql IMMUTABLE STRICT AS 'select $1 + $2'`, "CREATE FUNCTION")
	wantRows(`SELECT add_pos(5, 6)`, []string{"11"})
	wantRows(`SELECT add_pos(5, NULL)`, []string{"<NULL>"})
	wantRows(`SELECT add_pos(NULL, 6)`, []string{"<NULL>"})

	// RETURNS uuid with gen_random_uuid()
	wantTag(`CREATE FUNCTION make_uid() RETURNS uuid LANGUAGE sql AS 'select gen_random_uuid()'`, "CREATE FUNCTION")
	wantRows(`SELECT pg_typeof(make_uid())`, []string{"uuid"})

	// Body reading a table
	mustRun(t, s, `CREATE TABLE sqlfunc_t (id int PRIMARY KEY, name text)`)
	mustRun(t, s, `INSERT INTO sqlfunc_t VALUES (1, 'alice'), (2, 'bob')`)
	wantTag(`CREATE FUNCTION lookup_name(k int) RETURNS text LANGUAGE sql STABLE AS 'select name from sqlfunc_t where id = k'`, "CREATE FUNCTION")
	wantRows(`SELECT lookup_name(1), lookup_name(2), lookup_name(99)`, []string{"alice", "bob", "<NULL>"})

	// Argument name vs column name (column wins silently in LANGUAGE sql)
	wantTag(`CREATE FUNCTION col_wins(name text) RETURNS text LANGUAGE sql STABLE AS 'select name from sqlfunc_t where id = 1'`, "CREATE FUNCTION")
	wantRows(`SELECT col_wins('ignored')`, []string{"alice"})

	// Body with INSERT ... RETURNING (volatile)
	wantTag(`CREATE FUNCTION add_row(i int, n text) RETURNS text LANGUAGE sql AS 'insert into sqlfunc_t values (i, n) returning name'`, "CREATE FUNCTION")
	wantRows(`SELECT add_row(3, 'carol')`, []string{"carol"})
	wantRows(`SELECT id, name FROM sqlfunc_t ORDER BY id`,
		[]string{"1", "alice"},
		[]string{"2", "bob"},
		[]string{"3", "carol"},
	)

	// Multi-statement SQL body
	wantTag(`CREATE FUNCTION add_and_count(i int, n text) RETURNS bigint LANGUAGE sql AS 'insert into sqlfunc_t values (i, n); select count(*) from sqlfunc_t'`, "CREATE FUNCTION")
	wantRows(`SELECT add_and_count(4, 'dave')`, []string{"4"})

	// RETURNS void
	wantTag(`CREATE FUNCTION touch_row(i int, n text) RETURNS void LANGUAGE sql AS 'update sqlfunc_t set name = n where id = i'`, "CREATE FUNCTION")
	wantRows(`SELECT touch_row(4, 'david')`, []string{""})
	wantRows(`SELECT id, name FROM sqlfunc_t WHERE id = 4`, []string{"4", "david"})

	// Overloads
	wantTag(`CREATE FUNCTION ov(a int) RETURNS text LANGUAGE sql AS $$select 'int:' || a::text$$`, "CREATE FUNCTION")
	wantTag(`CREATE FUNCTION ov(a text) RETURNS text LANGUAGE sql AS $$select 'text:' || a$$`, "CREATE FUNCTION")
	wantRows(`SELECT ov(42), ov('hi')`, []string{"int:42", "text:hi"})

	// Duplicate function (42723)
	_, err := run(s, `CREATE FUNCTION add2(a int, b int) RETURNS int LANGUAGE sql AS 'select a - b'`)
	wantErr(t, err, "42723", `function "add2" already exists with same argument types`)

	// CREATE OR REPLACE changing body
	wantTag(`CREATE OR REPLACE FUNCTION add2(a int, b int) RETURNS int LANGUAGE sql AS 'select a * b'`, "CREATE FUNCTION")
	wantRows(`SELECT add2(3, 4)`, []string{"12"})

	// CREATE OR REPLACE changing return type (42P13)
	_, err = run(s, `CREATE OR REPLACE FUNCTION add2(a int, b int) RETURNS text LANGUAGE sql AS 'select (a + b)::text'`)
	pe := wantErr(t, err, "42P13", "cannot change return type of existing function")
	if pe.Hint != "Use DROP FUNCTION add2(integer,integer) first." {
		t.Errorf("42P13 hint = %q, want %q", pe.Hint, "Use DROP FUNCTION add2(integer,integer) first.")
	}

	// Catalog inspection
	wantRows(`SELECT proname, prolang, prosrc, provolatile, proisstrict FROM pg_proc WHERE proname IN ('add2', 'add_pos') ORDER BY proname`,
		[]string{"add2", "14", "select a * b", "v", "f"},
		[]string{"add_pos", "14", "select $1 + $2", "i", "t"},
	)

	// Validator catches missing table at CREATE (42P01) with cursor position inside CREATE FUNCTION
	badSQL := `CREATE FUNCTION bad_tbl() RETURNS int LANGUAGE sql AS 'select x from no_such_table_wp6'`
	_, err = run(s, badSQL)
	pe = wantErr(t, err, "42P01", `relation "no_such_table_wp6" does not exist`)
	wantPos := strings.Index(badSQL, "no_such_table_wp6") + 1
	if pe.Position != wantPos {
		t.Errorf("bad_tbl Position = %d, want %d", pe.Position, wantPos)
	}

	// check_function_bodies = off skips validation at CREATE, fails at call during inlining
	mustRun(t, s, `SET check_function_bodies = off`)
	wantTag(`CREATE FUNCTION deferred_bad() RETURNS int LANGUAGE sql AS 'select x from no_such_table_wp6'`, "CREATE FUNCTION")
	mustRun(t, s, `RESET check_function_bodies`)
	_, err = run(s, `SELECT deferred_bad()`)
	pe = wantErr(t, err, "42P01", `relation "no_such_table_wp6" does not exist`)
	if pe.InternalQuery != "select x from no_such_table_wp6" || pe.InternalPosition != 15 {
		t.Errorf("deferred_bad internal = (%q, %d), want (%q, 15)", pe.InternalQuery, pe.InternalPosition, "select x from no_such_table_wp6")
	}
	if pe.Where != `SQL function "deferred_bad" during inlining` {
		t.Errorf("deferred_bad Where = %q, want %q", pe.Where, `SQL function "deferred_bad" during inlining`)
	}

	// Runtime error with CONTEXT line (inlined and non-inlined)
	wantTag(`CREATE FUNCTION div0(a int) RETURNS int LANGUAGE sql AS 'select 10 / a'`, "CREATE FUNCTION")
	wantRows(`SELECT div0(2)`, []string{"5"})
	_, err = run(s, `SELECT div0(0)`)
	pe = wantErr(t, err, "22012", "division by zero")
	if pe.Where != `SQL function "div0" during inlining` {
		t.Errorf("div0 Where = %q, want %q", pe.Where, `SQL function "div0" during inlining`)
	}
	wantTag(`CREATE FUNCTION div0_stmt(a int) RETURNS int LANGUAGE sql AS 'select 1; select 10 / a'`, "CREATE FUNCTION")
	_, err = run(s, `SELECT div0_stmt(0)`)
	pe = wantErr(t, err, "22012", "division by zero")
	if pe.Where != `SQL function "div0_stmt" statement 2` {
		t.Errorf("div0_stmt Where = %q, want %q", pe.Where, `SQL function "div0_stmt" statement 2`)
	}

	// SET search_path on function
	mustRun(t, s, `CREATE SCHEMA sqlfunc_s`)
	mustRun(t, s, `CREATE TABLE sqlfunc_s.cfg (v text)`)
	mustRun(t, s, `INSERT INTO sqlfunc_s.cfg VALUES ('from_s')`)
	wantTag(`CREATE FUNCTION read_cfg() RETURNS text LANGUAGE sql SET search_path = sqlfunc_s AS 'select v from cfg limit 1'`, "CREATE FUNCTION")
	wantRows(`SELECT read_cfg()`, []string{"from_s"})

	// DROP FUNCTION: ambiguous (42725), with args, without args, missing (42883), IF EXISTS
	_, err = run(s, `DROP FUNCTION ov`)
	pe = wantErr(t, err, "42725", `function name "ov" is not unique`)
	if pe.Hint != "Specify the argument list to select the function unambiguously." {
		t.Errorf("42725 hint = %q", pe.Hint)
	}
	wantTag(`DROP FUNCTION ov(int)`, "DROP FUNCTION")
	wantTag(`DROP FUNCTION ov`, "DROP FUNCTION")
	_, err = run(s, `DROP FUNCTION no_such_fn()`)
	wantErr(t, err, "42883", "function no_such_fn() does not exist")
	c := wantTag(`DROP FUNCTION IF EXISTS no_such_fn()`, "DROP FUNCTION")
	if len(c.notices) != 1 || c.notices[0].Message != "function no_such_fn() does not exist, skipping" {
		t.Errorf("IF EXISTS notices = %v", c.notices)
	}
	for _, stmt := range []string{
		`DROP FUNCTION add2(int, int)`,
		`DROP FUNCTION add_pos(int, int)`,
		`DROP FUNCTION make_uid()`,
		`DROP FUNCTION lookup_name(int)`,
		`DROP FUNCTION col_wins(text)`,
		`DROP FUNCTION add_row(int, text)`,
		`DROP FUNCTION add_and_count(int, text)`,
		`DROP FUNCTION touch_row(int, text)`,
		`DROP FUNCTION deferred_bad()`,
		`DROP FUNCTION div0(int)`,
		`DROP FUNCTION div0_stmt(int)`,
		`DROP FUNCTION read_cfg()`,
	} {
		wantTag(stmt, "DROP FUNCTION")
	}
	mustRun(t, s, `DROP TABLE sqlfunc_t`)
	c = mustRun(t, s, `DROP SCHEMA sqlfunc_s CASCADE`)
	if len(c.notices) != 1 || c.notices[0].Message != "drop cascades to table sqlfunc_s.cfg" {
		t.Errorf("DROP SCHEMA CASCADE notices = %v", c.notices)
	}
}

// TestSQLFuncExtras tests recursion depth, non-volatile DML refusal, Conn.Data preservation,
// SECURITY DEFINER/INVOKER, search_path restoration on error, CREATE OR REPLACE OID preservation,
// DROP FUNCTION edge cases, check_function_bodies GUC, and 0A000 limits.
func TestSQLFuncExtras(t *testing.T) {
	s := open(t, nil)
	cell := func(sql string) string {
		t.Helper()
		c := mustRun(t, s, sql)
		if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
			t.Fatalf("%s: %d sets", sql, len(c.sets))
		}
		if c.sets[0].nils[0][0] {
			return "<NULL>"
		}
		return c.sets[0].rows[0][0]
	}

	// check_function_bodies GUC
	if got := show(t, s, "check_function_bodies"); got != "on" {
		t.Errorf("check_function_bodies default = %q, want on", got)
	}
	mustRun(t, s, "SET check_function_bodies = off")
	if got := show(t, s, "check_function_bodies"); got != "off" {
		t.Errorf("check_function_bodies after SET off = %q, want off", got)
	}
	mustRun(t, s, "RESET check_function_bodies")
	if got := show(t, s, "check_function_bodies"); got != "on" {
		t.Errorf("check_function_bodies after RESET = %q, want on", got)
	}
	all := mustRun(t, s, "SHOW ALL")
	foundCFB := false
	for _, r := range all.sets[0].rows {
		if r[0] == "check_function_bodies" && r[1] == "on" {
			foundCFB = true
			break
		}
	}
	if !foundCFB {
		t.Errorf("SHOW ALL missing check_function_bodies = on")
	}

	// Recursion: terminating factorial and unbounded recursion hitting 54001.
	mustRun(t, s, `SET check_function_bodies = off`)
	mustRun(t, s, `CREATE FUNCTION fact(n int) RETURNS int LANGUAGE sql AS 'select case when n <= 1 then 1 else n * fact(n - 1) end'`)
	mustRun(t, s, `CREATE FUNCTION inf(n int) RETURNS int LANGUAGE sql AS 'select inf(n + 1)'`)
	mustRun(t, s, `RESET check_function_bodies`)
	if got := cell("SELECT fact(5)"); got != "120" {
		t.Errorf("fact(5) = %q, want 120", got)
	}
	_, err := run(s, "SELECT inf(1)")
	pe := errOf(t, err)
	if pe.Code != "54001" {
		t.Errorf("inf(1) error = %s %q, want 54001", pe.Code, pe.Message)
	}

	// Non-volatile (STABLE / IMMUTABLE) DML refusal (0A000).
	mustRun(t, s, `CREATE TABLE nv_t (id int)`)
	mustRun(t, s, `CREATE FUNCTION bad_stable(v int) RETURNS void LANGUAGE sql STABLE AS 'insert into nv_t values (v)'`)
	_, err = run(s, `SELECT bad_stable(1)`)
	wantErr(t, err, "0A000", "INSERT is not allowed in a non-volatile function")
	mustRun(t, s, `CREATE FUNCTION bad_imm(v int) RETURNS void LANGUAGE sql IMMUTABLE AS 'delete from nv_t where id = v'`)
	_, err = run(s, `SELECT bad_imm(1)`)
	wantErr(t, err, "0A000", "DELETE is not allowed in a non-volatile function")
	// Nested: STABLE function calling a VOLATILE function that performs DML.
	mustRun(t, s, `CREATE FUNCTION do_ins(v int) RETURNS int LANGUAGE sql VOLATILE AS 'insert into nv_t values (v); select v'`)
	mustRun(t, s, `CREATE FUNCTION stable_wrap(v int) RETURNS int LANGUAGE sql STABLE AS 'select do_ins(v)'`)
	// The check is for the function's own statements (CommandIsReadOnly): the VOLATILE function writes.
	if got := cell(`SELECT stable_wrap(1)`); got != "1" {
		t.Errorf("stable_wrap(1) = %q, want 1", got)
	}
	// A STABLE function calling nextval() runs, and in a read-only transaction it is 25006.
	mustRun(t, s, `CREATE SEQUENCE nv_seq`)
	mustRun(t, s, `CREATE FUNCTION stable_seq() RETURNS bigint LANGUAGE sql STABLE AS $$SELECT nextval('nv_seq')$$`)
	if got := cell(`SELECT stable_seq()`); got != "1" {
		t.Errorf("stable_seq() = %q, want 1", got)
	}
	mustRun(t, s, `BEGIN TRANSACTION READ ONLY`)
	_, err = run(s, `SELECT stable_seq()`)
	if pe := errOf(t, err); pe.Code != "25006" {
		t.Errorf("stable_seq() in READ ONLY tx = %s %q, want 25006", pe.Code, pe.Message)
	}
	mustRun(t, s, `ROLLBACK`)
	// Only the row of do_ins is there: the rejected DML wrote nothing.
	if got := cell("SELECT count(*) FROM nv_t"); got != "1" {
		t.Errorf("nv_t count = %q after rejected DML, want 1", got)
	}
	mustRun(t, s, `DELETE FROM nv_t`)

	// Conn.Data preservation across nested SQL function calls (multi-row outer scan + builtins).
	mustRun(t, s, `INSERT INTO nv_t VALUES (10), (20), (30)`)
	mustRun(t, s, `CREATE FUNCTION nested_lookup(v int) RETURNS int LANGUAGE sql STABLE AS 'select sum(id)::int from nv_t where id <= v'`)
	c := mustRun(t, s, `SELECT id, upper('row_' || id::text), nested_lookup(id), lower('END') FROM nv_t ORDER BY id`)
	wantNested := [][]string{
		{"10", "ROW_10", "10", "end"},
		{"20", "ROW_20", "30", "end"},
		{"30", "ROW_30", "60", "end"},
	}
	for i, w := range wantNested {
		if !slices.Equal(c.sets[0].rows[i], w) {
			t.Errorf("nested row %d = %v, want %v", i, c.sets[0].rows[i], w)
		}
	}

	// SECURITY DEFINER / INVOKER + CREATE OR REPLACE preserves OID and updates proconfig.
	mustRun(t, s, `CREATE FUNCTION sec_fn() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'select 1'`)
	oid1 := cell(`SELECT oid::text FROM pg_proc WHERE proname = 'sec_fn'`)
	if got := cell(`SELECT prosecdef::text FROM pg_proc WHERE proname = 'sec_fn'`); got != "true" {
		t.Errorf("prosecdef = %q, want true", got)
	}
	if got := cell(`SELECT sec_fn()`); got != "1" {
		t.Errorf("sec_fn() = %q, want 1", got)
	}
	mustRun(t, s, `CREATE OR REPLACE FUNCTION sec_fn() RETURNS int LANGUAGE sql SECURITY INVOKER SET search_path = public AS 'select 2'`)
	oid2 := cell(`SELECT oid::text FROM pg_proc WHERE proname = 'sec_fn'`)
	if oid1 != oid2 {
		t.Errorf("CREATE OR REPLACE changed OID: %s -> %s", oid1, oid2)
	}
	if got := cell(`SELECT prosecdef::text || ':' || array_to_string(proconfig, ',') FROM pg_proc WHERE proname = 'sec_fn'`); got != "false:search_path=public" {
		t.Errorf("updated sec_fn pg_proc = %q, want false:search_path=public", got)
	}
	if got := cell(`SELECT sec_fn()`); got != "2" {
		t.Errorf("replaced sec_fn() = %q, want 2", got)
	}

	// SET search_path is restored even when the function errors out.
	beforeSP := show(t, s, "search_path")
	mustRun(t, s, `CREATE SCHEMA sp_s`)
	mustRun(t, s, `CREATE FUNCTION fail_sp() RETURNS int LANGUAGE sql SET search_path = sp_s AS 'select 1 / 0'`)
	_, err = run(s, `SELECT fail_sp()`)
	wantErr(t, err, "22012", "division by zero")
	if afterSP := show(t, s, "search_path"); afterSP != beforeSP {
		t.Errorf("search_path after failed call = %q, want %q", afterSP, beforeSP)
	}

	// DROP SCHEMA CASCADE cascades to a function (exercises Describe for procedureRelationID).
	mustRun(t, s, `CREATE FUNCTION sp_s.f_in_schema(a int) RETURNS int LANGUAGE sql AS 'select a'`)
	c = mustRun(t, s, `DROP SCHEMA sp_s CASCADE`)
	if len(c.notices) != 1 || c.notices[0].Message != "drop cascades to function sp_s.f_in_schema(integer)" {
		t.Errorf("DROP SCHEMA CASCADE to function notices = %v", c.notices)
	}

	// DROP FUNCTION edge cases: IF EXISTS with missing schema, multiple drops, pinned function refusal.
	c = mustRun(t, s, `DROP FUNCTION IF EXISTS no_such_schema_wp6.f(int)`)
	if len(c.notices) != 1 || !strings.Contains(c.notices[0].Message, "does not exist, skipping") {
		t.Errorf("IF EXISTS missing schema notices = %v", c.notices)
	}
	mustRun(t, s, `DROP FUNCTION fact(int), inf(int)`)
	_, err = run(s, `DROP FUNCTION pg_catalog.abs(int4)`)
	if pe := errOf(t, err); pe.Code != "2BP01" {
		t.Errorf("DROP pinned function = %s %q, want 2BP01", pe.Code, pe.Message)
	}

	// 0A000 limits on LANGUAGE sql.
	for _, sql := range []string{
		`CREATE FUNCTION f_out(OUT x int) LANGUAGE sql AS 'select 1'`,
		`CREATE FUNCTION f_def(a int DEFAULT 1) RETURNS int LANGUAGE sql AS 'select a'`,
		`CREATE FUNCTION f_poly(a anyelement) RETURNS anyelement LANGUAGE sql AS 'select a'`,
		`CREATE FUNCTION f_comp() RETURNS nv_t LANGUAGE sql AS 'select * from nv_t limit 1'`,
		`CREATE FUNCTION f_set() RETURNS int LANGUAGE sql SET work_mem = '8MB' AS 'select 1'`,
		`CREATE FUNCTION f_atomic() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; END`,
		`CREATE TABLE bad_chk (x int CHECK (sec_fn() > 0))`,
	} {
		_, err = run(s, sql)
		if pe := errOf(t, err); pe.Code != "0A000" {
			t.Errorf("%s: error = %s %q, want 0A000", sql, pe.Code, pe.Message)
		}
	}

	// Check pgerr type is used cleanly even if above loops pass.
	var _ *pgerr.Error = pe
}

// TestSQLFuncReviewFixes covers review items F1-F8: return assignment coercion, qualified param
// resolution when a FROM table shares the function name, nested DML in progress -> 0A000,
// CREATE OR REPLACE parameter rename guard & C-binding rollback safety, deferred FK in nested DML,
// nested temp table namespacing, and system catalog / pseudotype / CONTEXT guards.
func TestSQLFuncReviewFixes(t *testing.T) {
	t.Cleanup(pgfunc.ResetBoundC)
	s := open(t, nil)
	cell := func(sql string) string {
		t.Helper()
		c := mustRun(t, s, sql)
		if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
			t.Fatalf("%s: %d sets", sql, len(c.sets))
		}
		if c.sets[0].nils[0][0] {
			return "<NULL>"
		}
		return c.sets[0].rows[0][0]
	}

	// F1: assignment coercion on return type (int -> bigint, int -> text) and rejection of text -> int.
	mustRun(t, s, `CREATE FUNCTION f_bigint() RETURNS bigint LANGUAGE sql AS 'SELECT 1'`)
	if got := cell(`SELECT f_bigint()`); got != "1" {
		t.Errorf("f_bigint() = %q, want 1", got)
	}
	if got := cell(`SELECT pg_typeof(f_bigint())`); got != "bigint" {
		t.Errorf("pg_typeof(f_bigint()) = %q, want bigint", got)
	}
	mustRun(t, s, `CREATE FUNCTION f_bigint_multi() RETURNS bigint LANGUAGE sql AS 'SELECT 0; SELECT 1'`)
	if got := cell(`SELECT f_bigint_multi()`); got != "1" {
		t.Errorf("f_bigint_multi() = %q, want 1", got)
	}
	mustRun(t, s, `CREATE FUNCTION f_text() RETURNS text LANGUAGE sql AS 'SELECT 1'`)
	if got := cell(`SELECT f_text()`); got != "1" {
		t.Errorf("f_text() = %q, want 1", got)
	}
	_, err := run(s, `CREATE FUNCTION f_bad_lit() RETURNS int LANGUAGE sql AS $$SELECT '42'$$`)
	pe := wantErr(t, err, "42P13", "return type mismatch in function declared to return integer")
	if pe.Where != `SQL function "f_bad_lit"` {
		t.Errorf("f_bad_lit Where = %q, want %q", pe.Where, `SQL function "f_bad_lit"`)
	}

	// F2: funcname.argname resolves even when a FROM table shares funcname.
	mustRun(t, s, `CREATE TABLE f (x int); INSERT INTO f VALUES (10)`)
	mustRun(t, s, `CREATE FUNCTION f(arg int) RETURNS int LANGUAGE sql AS 'SELECT f.arg FROM f'`)
	if got := cell(`SELECT f(99)`); got != "99" {
		t.Errorf("f(99) = %q, want 99", got)
	}
	// When column exists on FROM table f, column still wins silently.
	mustRun(t, s, `CREATE FUNCTION f_col(x int) RETURNS int LANGUAGE sql AS 'SELECT f.x FROM f'`)
	if got := cell(`SELECT f_col(99)`); got != "10" {
		t.Errorf("f_col(99) = %q, want 10", got)
	}

	// F4: volatile DML SQL function inside an outer INSERT/UPDATE maps SQLite in-progress/lock error to 0A000 naming the function.
	mustRun(t, s, `CREATE TABLE f4_t (id int PRIMARY KEY, name text); INSERT INTO f4_t VALUES (1, 'a')`)
	mustRun(t, s, `CREATE FUNCTION f4_ins(i int, n text) RETURNS text LANGUAGE sql AS 'INSERT INTO f4_t VALUES (i, n) RETURNING name'`)
	_, err = run(s, `INSERT INTO f4_t SELECT id + 10, f4_ins(id + 100, name) FROM f4_t`)
	pe = errOf(t, err)
	if pe.Code != "0A000" || !strings.Contains(pe.Message, "f4_ins") {
		t.Errorf("INSERT calling f4_ins = %s %q, want 0A000 naming f4_ins", pe.Code, pe.Message)
	}
	_, err = run(s, `UPDATE f4_t SET name = f4_ins(200, 'b') WHERE id = 1`)
	pe = errOf(t, err)
	if pe.Code != "0A000" || !strings.Contains(pe.Message, "f4_ins") {
		t.Errorf("UPDATE calling f4_ins = %s %q, want 0A000 naming f4_ins", pe.Code, pe.Message)
	}

	// F5: CREATE OR REPLACE rejects renaming/removing named input parameters; adding names is allowed.
	mustRun(t, s, `CREATE FUNCTION p_ren(a int, int) RETURNS int LANGUAGE sql AS 'SELECT a + $2'`)
	mustRun(t, s, `CREATE OR REPLACE FUNCTION p_ren(a int, b int) RETURNS int LANGUAGE sql AS 'SELECT a + b'`)
	if got := cell(`SELECT p_ren(3, 4)`); got != "7" {
		t.Errorf("p_ren(3, 4) = %q, want 7", got)
	}
	_, err = run(s, `CREATE OR REPLACE FUNCTION p_ren(x int, b int) RETURNS int LANGUAGE sql AS 'SELECT x + b'`)
	pe = wantErr(t, err, "42P13", `cannot change name of input parameter "a"`)
	if pe.Hint != "Use DROP FUNCTION p_ren(integer,integer) first." {
		t.Errorf("rename param hint = %q", pe.Hint)
	}
	_, err = run(s, `CREATE OR REPLACE FUNCTION p_ren(a int, int) RETURNS int LANGUAGE sql AS 'SELECT a + $2'`)
	pe = wantErr(t, err, "42P13", `cannot change name of input parameter "b"`)
	if pe.Hint != "Use DROP FUNCTION p_ren(integer,integer) first." {
		t.Errorf("remove param name hint = %q", pe.Hint)
	}

	// F5: rolled-back CREATE OR REPLACE of a C function does not corrupt the global binding map.
	mustRun(t, s, `CREATE FUNCTION c_rb(int8, int8) RETURNS int8 AS 'sessfunc', 'add2' LANGUAGE C STRICT`)
	if got := cell(`SELECT c_rb(3, 4)`); got != "7" {
		t.Errorf("c_rb(3, 4) = %q, want 7", got)
	}
	mustRun(t, s, `BEGIN; CREATE OR REPLACE FUNCTION c_rb(int8, int8) RETURNS int8 AS 'sessfunc', 'ident' LANGUAGE C STRICT; ROLLBACK`)
	if got := cell(`SELECT c_rb(3, 4)`); got != "7" {
		t.Errorf("c_rb(3, 4) after rolled-back replace = %q, want 7", got)
	}

	// F6: deferred foreign keys inside a nested SQL function DML statement.
	mustRun(t, s, `CREATE TABLE f6_p (id int PRIMARY KEY)`)
	mustRun(t, s, `CREATE TABLE f6_c (id int PRIMARY KEY, pid int REFERENCES f6_p(id) DEFERRABLE INITIALLY IMMEDIATE)`)
	mustRun(t, s, `CREATE FUNCTION f6_add_child(cid int, pid int) RETURNS int LANGUAGE sql AS 'INSERT INTO f6_c VALUES (cid, pid) RETURNING id'`)
	mustRun(t, s, `BEGIN; SET CONSTRAINTS ALL DEFERRED`)
	if got := cell(`SELECT f6_add_child(1, 42)`); got != "1" {
		t.Errorf("f6_add_child(1, 42) under DEFERRED = %q, want 1", got)
	}
	mustRun(t, s, `INSERT INTO f6_p VALUES (42); COMMIT`)
	if got := cell(`SELECT count(*) FROM f6_c`); got != "1" {
		t.Errorf("f6_c count = %q, want 1", got)
	}

	// F7: nested SQL function using temp tables (modifying CTE + replay on constraint violation)
	// uses depth-namespaced temp tables (pqlite_n1_*) and runs cleanly inside an outer SELECT.
	mustRun(t, s, `CREATE TABLE f7_b (v int PRIMARY KEY)`)
	mustRun(t, s, `CREATE FUNCTION f7_inner(k int) RETURNS int LANGUAGE sql AS 'WITH d AS (INSERT INTO f7_b VALUES (k * 2) RETURNING v) SELECT v FROM d'`)
	if got := cell(`SELECT f7_inner(7)`); got != "14" {
		t.Errorf("f7_inner(7) = %q, want 14", got)
	}
	// Duplicate PK inside nested SQL function exercises dml.Replay with depth-namespaced pqlite_n1_x/r/t.
	mustRun(t, s, `CREATE FUNCTION f7_dup(k int) RETURNS int LANGUAGE sql AS 'INSERT INTO f7_b VALUES (k) RETURNING v'`)
	_, err = run(s, `SELECT f7_dup(14)`)
	pe = errOf(t, err)
	if pe.Code != "23505" || !strings.Contains(pe.Detail, "(v)=(14)") {
		t.Errorf("f7_dup(14) = %s %q detail=%q, want 23505 with (v)=(14)", pe.Code, pe.Message, pe.Detail)
	}

	// F8: system catalog creation guard (42501) and pseudotype arg guard (42P13 even with check_function_bodies = off).
	_, err = run(s, `CREATE FUNCTION pg_catalog.bad_sys() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	wantErr(t, err, "42501", `permission denied to create "pg_catalog.bad_sys"`)
	mustRun(t, s, `SET check_function_bodies = off`)
	_, err = run(s, `CREATE FUNCTION bad_pseudo_arg(a cstring) RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	wantErr(t, err, "42P13", "SQL functions cannot have arguments of type cstring")
	_, err = run(s, `CREATE FUNCTION bad_pseudo_ret() RETURNS cstring LANGUAGE sql AS 'SELECT 1'`)
	wantErr(t, err, "42P13", "SQL functions cannot return type cstring")
	mustRun(t, s, `RESET check_function_bodies`)
}

// TestSQLFuncNestedModifyingCTE: a SQL function whose body has a data-modifying WITH item, called from a statement
// that has one too. Each statement names its temp tables by the call depth, so the two do not meet.
func TestSQLFuncNestedModifyingCTE(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE nc_a (v int PRIMARY KEY); CREATE TABLE nc_b (v int PRIMARY KEY);
		CREATE FUNCTION nc_f(k int) RETURNS int LANGUAGE sql AS 'WITH d AS (INSERT INTO nc_b VALUES (k * 2) RETURNING v) SELECT v FROM d'`)
	c := mustRun(t, s, `WITH o AS (INSERT INTO nc_a VALUES (1)) SELECT nc_f(1)`)
	if len(c.sets) != 1 || len(c.sets[0].rows) != 1 || c.sets[0].rows[0][0] != "2" {
		t.Fatalf("WITH o AS (INSERT ...) SELECT nc_f(1): %+v", c.sets)
	}
	c = mustRun(t, s, `SELECT (SELECT count(*) FROM nc_a) || ',' || (SELECT count(*) FROM nc_b)`)
	if got := c.sets[0].rows[0][0]; got != "1,1" {
		t.Errorf("rows in nc_a, nc_b = %s, want 1,1", got)
	}
}

// TestFunctionSharesStatementMem: a SQL function that a statement calls reserves from the accountant of that statement,
// at any depth. (A column default that calls a SQL function is 0A000, so no utility statement runs one.)
func TestFunctionSharesStatementMem(t *testing.T) {
	t.Cleanup(pgfunc.ResetBoundC)
	s := open(t, nil)
	mustRun(t, s, `CREATE FUNCTION mem_seen() RETURNS int8 AS 'sessfunc', 'memseen' LANGUAGE C;
		CREATE FUNCTION mem_n1() RETURNS int8 LANGUAGE sql AS 'SELECT mem_seen()';
		CREATE FUNCTION mem_n2() RETURNS int8 LANGUAGE sql AS 'SELECT mem_n1()'`)
	cfMems = nil
	mustRun(t, s, `SELECT mem_seen() + mem_n1() + mem_n2()`)
	if len(cfMems) != 3 {
		t.Fatalf("memseen ran %d times, want 3", len(cfMems))
	}
	for i, m := range cfMems {
		if m == nil || m != cfMems[0] {
			t.Errorf("call %d has accountant %p, the first has %p", i, m, cfMems[0])
		}
	}
}
