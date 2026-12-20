package session

import (
	"strconv"
	"strings"
	"testing"
)

// A function's SET search_path is a GUC nest level that ends with the call (fmgr_security_definer,
// fmgr.c:700-760): a SET LOCAL or set_config inside the call is undone at exit, a plain SET stays, and the
// transaction's own end finds the caller's value on the stack.
func TestFunctionSetSearchPathNestLevel(t *testing.T) {
	const sp = "? search_path="
	const user = `"$user", public`
	setup := []string{
		"CREATE SCHEMA fg_a",
		`CREATE FUNCTION fg_local() RETURNS text LANGUAGE plpgsql SET search_path = fg_a AS $$BEGIN PERFORM set_config('search_path', 'pg_catalog', true); RETURN 1; END$$`,
		`CREATE FUNCTION fg_set() RETURNS text LANGUAGE plpgsql SET search_path = fg_a AS $$BEGIN PERFORM set_config('search_path', 'pg_catalog', false); RETURN 1; END$$`,
		`CREATE FUNCTION fg_caught() RETURNS int LANGUAGE plpgsql AS $$BEGIN BEGIN PERFORM fg_set(); RAISE EXCEPTION 'x'; EXCEPTION WHEN OTHERS THEN NULL; END; RETURN 1; END$$`,
		`CREATE FUNCTION fg_plain() RETURNS int LANGUAGE sql SET search_path = fg_a AS 'select 1'`,
	}
	for _, c := range []struct {
		name  string
		steps []string
	}{
		{"set_config local in the function", []string{"SELECT fg_local()", sp + user, "SELECT fg_local()", sp + user}},
		{"set_config local in a block", []string{"BEGIN", "SELECT fg_local()", sp + user, "COMMIT", sp + user}},
		{"set_config in the function is rolled back", []string{
			"BEGIN", "SELECT fg_set()", sp + "pg_catalog", "ROLLBACK", sp + user}},
		{"set_config in the function stays at commit", []string{
			"BEGIN", "SELECT fg_set()", sp + "pg_catalog", "COMMIT", sp + "pg_catalog", "SET search_path = " + user}},
		{"set_config in the function outside a block", []string{"SELECT fg_set()", sp + "pg_catalog", "SET search_path = " + user}},
		{"set_config in a block that fails", []string{"BEGIN", "SELECT fg_caught()", sp + user, "COMMIT", sp + user}},
		{"a call without a SET inside", []string{"SELECT fg_plain()", sp + user, "BEGIN", "SELECT fg_plain()", sp + user, "ROLLBACK", sp + user}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, nil)
			for _, q := range setup {
				mustRun(t, s, q)
			}
			gucSteps(t, s, c.steps...)
		})
	}
}

// The read-only check of a STABLE or IMMUTABLE function is for its own statements (CommandIsReadOnly, spi.c): it may
// call nextval and a VOLATILE function that writes, and only a DML statement of its own is refused (0A000). Calls
// with and without the writer run (see TestNonVolatileFunctionWithoutWriter).
func TestNonVolatileFunctionCalls(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SEQUENCE nv_seq;
		CREATE TABLE nv_w (a int);
		CREATE FUNCTION nv_sv() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN RETURN nextval('nv_seq'); END$$;
		CREATE FUNCTION nv_vi() RETURNS int VOLATILE LANGUAGE plpgsql AS $$BEGIN INSERT INTO nv_w VALUES (1); RETURN 1; END$$;
		CREATE FUNCTION nv_st() RETURNS int STABLE LANGUAGE plpgsql AS $$BEGIN RETURN nv_vi(); END$$;
		CREATE FUNCTION nv_sqls() RETURNS int STABLE LANGUAGE sql AS $$ SELECT nv_vi() $$;
		CREATE FUNCTION nv_sqlv() RETURNS bigint IMMUTABLE LANGUAGE sql AS $$ SELECT nextval('nv_seq') $$;
		CREATE FUNCTION nv_ins() RETURNS int STABLE LANGUAGE plpgsql AS $$BEGIN INSERT INTO nv_w VALUES (2); RETURN 1; END$$;
		CREATE FUNCTION nv_sqlins() RETURNS int STABLE LANGUAGE sql AS $$ INSERT INTO nv_w VALUES (2) RETURNING a $$;
	`)
	cell := func(q string) string {
		t.Helper()
		return mustRun(t, s, q).sets[0].rows[0][0]
	}
	mustRun(t, s, "BEGIN; INSERT INTO nv_w VALUES (0)") // the transaction holds the writer
	for _, c := range [][2]string{{"SELECT nv_sv()", "1"}, {"SELECT nv_st()", "1"}, {"SELECT nv_sqls()", "1"}, {"SELECT nv_sqlv()", "2"}} {
		if got := cell(c[0]); got != c[1] {
			t.Errorf("%s = %q, want %q", c[0], got, c[1])
		}
	}
	if got := cell("SELECT count(*) FROM nv_w"); got != "3" {
		t.Errorf("rows written = %q, want 3", got)
	}
	_, err := run(s, "SELECT nv_ins()")
	wantErr(t, err, "0A000", "INSERT is not allowed in a non-volatile function")
	mustRun(t, s, "ROLLBACK")
	_, err = run(s, "SELECT nv_sqlins()")
	wantErr(t, err, "0A000", "INSERT is not allowed in a non-volatile function")
	if got := cell("SELECT count(*) FROM nv_w"); got != "0" {
		t.Errorf("rows written after ROLLBACK = %q, want 0", got)
	}
}

// A statement that holds no writer and calls a STABLE or IMMUTABLE function that calls nextval or a VOLATILE function that
// writes runs again on the writer when the call is made, as PostgreSQL has it run once: what the statement had sent is
// held until then, so the client sees every RowDescription, row and notice once, whatever the function does with the error.
func TestNonVolatileFunctionWithoutWriter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SEQUENCE nw_seq;
		CREATE TABLE nw_w (a int);
		CREATE FUNCTION nw_sv() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN RETURN nextval('nw_seq'); END$$;
		CREATE FUNCTION nw_sqlv() RETURNS bigint IMMUTABLE LANGUAGE sql AS $$ SELECT nextval('nw_seq') $$;
		CREATE FUNCTION nw_vi() RETURNS int VOLATILE LANGUAGE plpgsql AS $$BEGIN INSERT INTO nw_w VALUES (1); RETURN 1; END$$;
		CREATE FUNCTION nw_st() RETURNS int STABLE LANGUAGE plpgsql AS $$BEGIN RETURN nw_vi(); END$$;
		CREATE FUNCTION nw_swallow() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN BEGIN RETURN nextval('nw_seq'); EXCEPTION WHEN OTHERS THEN PERFORM set_config('application_name', 'caught', false); RETURN -1; END; END$$;
		CREATE FUNCTION nw_swallow_vi() RETURNS int STABLE LANGUAGE plpgsql AS $$BEGIN BEGIN PERFORM nw_vi(); EXCEPTION WHEN feature_not_supported THEN NULL; END; RETURN 1; END$$;
		CREATE FUNCTION nw_notice() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN RAISE NOTICE 'once'; RETURN nextval('nw_seq'); END$$;
	`)
	rows := func(c *capture) string {
		t.Helper()
		if len(c.sets) != 1 || len(c.tags) != 1 {
			t.Fatalf("sent %d RowDescriptions and %d tags, want 1 of each", len(c.sets), len(c.tags))
		}
		var out []string
		for _, r := range c.sets[0].rows {
			out = append(out, r[0])
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct{ name, sql, want string }{
		{"plpgsql", "SELECT nw_sv()", "1"},
		{"sql", "SELECT nw_sqlv()", "2"},
		{"in every row", "SELECT nw_sv() FROM (VALUES (1), (2), (3)) v(g)", "3,4,5"},
		{"in the last row only", "SELECT CASE WHEN g = 3 THEN nw_sv() END FROM (VALUES (1), (2), (3)) v(g)", ",,6"},
		{"the handler does not catch it", "SELECT nw_swallow()", "7"},
		{"a notice once", "SELECT nw_notice()", "8"},
	} {
		got := rows(mustRun(t, s, c.sql))
		if got != c.want {
			t.Errorf("%s: %s = %q, want %q", c.name, c.sql, got, c.want)
		}
	}
	if got := show(t, s, "application_name"); got == "caught" {
		t.Errorf("the handler of OTHERS caught the call for the writer")
	}
	if c := mustRun(t, s, "SELECT nw_notice()"); len(c.notices) != 1 {
		t.Errorf("notices = %d, want 1", len(c.notices))
	}
	if got := rows(mustRun(t, s, "SELECT nw_st()")); got != "1" {
		t.Errorf("SELECT nw_st() = %q, want 1", got)
	}
	if got := rows(mustRun(t, s, "SELECT nw_swallow_vi()")); got != "1" {
		t.Errorf("SELECT nw_swallow_vi() = %q, want 1", got)
	}
	if got := rows(mustRun(t, s, "SELECT count(*) FROM nw_w")); got != "2" {
		t.Errorf("rows written = %q, want 2: each call once", got)
	}
	// The same statement in a transaction block that has not written, through the extended protocol, and in a
	// read-only transaction, which has no writer to take (the call is refused where it writes).
	mustParse(t, s, "nws", "SELECT nw_sv()")
	for i, step := range []string{"BEGIN", "BEGIN ISOLATION LEVEL REPEATABLE READ"} {
		want := strconv.Itoa(10 + i) // the sequence is at 9
		mustRun(t, s, step)
		mustBind(t, s, "", "nws")
		if got := rows(mustExec(t, s, "")); got != want {
			t.Errorf("%s: Execute = %q, want %s", step, got, want)
		}
		mustRun(t, s, "ROLLBACK")
	}
	mustRun(t, s, "BEGIN READ ONLY")
	_, err := run(s, "SELECT nw_sv()")
	wantErr(t, err, "25006", "cannot execute nextval() in a read-only transaction")
	mustRun(t, s, "ROLLBACK")
}

// The first run of a statement that runs again on the writer leaves nothing behind: a setting that a function changed
// outside a transaction block and an advisory lock that it took or gave up are as they were when the statement began, and
// the second run does them once, as PostgreSQL runs the statement once.
func TestRestartUndoesSideEffects(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SEQUENCE rs_seq;
		CREATE FUNCTION rs_cfg() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN
			PERFORM set_config('application_name', current_setting('application_name') || 'x', false);
			RETURN nextval('rs_seq'); END$$;
		CREATE FUNCTION rs_lock() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN
			PERFORM pg_advisory_lock(42); PERFORM pg_advisory_lock_shared(43); PERFORM pg_advisory_xact_lock(44);
			RETURN nextval('rs_seq'); END$$;
		CREATE FUNCTION rs_unlock() RETURNS bigint STABLE LANGUAGE plpgsql AS $$BEGIN
			PERFORM pg_advisory_unlock(7); RETURN nextval('rs_seq'); END$$;
	`)
	cell := func(q string) string {
		t.Helper()
		return mustRun(t, s, q).sets[0].rows[0][0]
	}
	cell("SELECT rs_cfg()")
	if got := show(t, s, "application_name"); got != "x" {
		t.Errorf("application_name after one call = %q, want x", got)
	}
	mustRun(t, s, "BEGIN")
	cell("SELECT rs_cfg()")
	mustRun(t, s, "ROLLBACK")
	if got := show(t, s, "application_name"); got != "x" {
		t.Errorf("application_name after a rolled back call = %q, want x", got)
	}
	cell("SELECT rs_lock()")
	for _, c := range [][2]string{{"pg_advisory_unlock(42)", "t"}, {"pg_advisory_unlock(42)", "f"}, {"pg_advisory_unlock_shared(43)", "t"}, {"pg_advisory_unlock_shared(43)", "f"}} {
		if got := cell("SELECT " + c[0]); got != c[1] {
			t.Errorf("%s = %s, want %s: each lock is taken once", c[0], got, c[1])
		}
	}
	// A lock that the first run gave up is taken again for the second.
	mustRun(t, s, "SELECT pg_advisory_lock(7)")
	c := mustRun(t, s, "SELECT rs_unlock()")
	if len(c.notices) != 0 {
		t.Errorf("rs_unlock raised %d notices, want none: the lock was held", len(c.notices))
	}
	if c := mustRun(t, s, "SELECT pg_advisory_unlock(7)"); c.sets[0].rows[0][0] != "f" || len(c.notices) != 1 {
		t.Errorf("the lock was given up once: unlock = %v with %d notices, want f with 1", c.sets[0].rows, len(c.notices))
	}
}
