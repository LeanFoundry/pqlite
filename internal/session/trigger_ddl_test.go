package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	pgfunc.RegisterC("sesstrig", "trig_noop", func(_ *pgfunc.Ctx, _ []pgtypes.Datum) (pgtypes.Datum, error) {
		return nil, nil
	})
	pgfunc.RegisterC("sesstrig", "ret_int", func(_ *pgfunc.Ctx, _ []pgtypes.Datum) (pgtypes.Datum, error) {
		return int64(1), nil
	})
}

func rowsText(t *testing.T, s *Session, sql string) [][]string {
	t.Helper()
	c := mustRun(t, s, sql)
	if len(c.sets) != 1 {
		t.Fatalf("%s: got %d result sets, want 1", sql, len(c.sets))
	}
	out := make([][]string, len(c.sets[0].rows))
	for i, row := range c.sets[0].rows {
		out[i] = make([]string, len(row))
		for j, v := range row {
			if c.sets[0].nils[i][j] {
				out[i][j] = "<NULL>"
			} else {
				out[i][j] = v
			}
		}
	}
	return out
}

func assertRows(t *testing.T, got, want [][]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows %v, want %d rows %v", len(got), got, len(want), want)
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			t.Fatalf("row %d: got %v, want %v", i, got[i], want[i])
		}
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				t.Errorf("row %d col %d: got %q, want %q", i, j, got[i][j], want[i][j])
			}
		}
	}
}

// TestTriggerDDLGolden exercises every scenario in local/work/wp6/golden/ddl.sql against the
// recorded PostgreSQL 18.7 outputs in ddl.out (using LANGUAGE C trigger functions since LANGUAGE
// plpgsql lands in Part 4).
func TestTriggerDDLGolden(t *testing.T) {
	s := open(t, nil)

	mustRun(t, s, `
		CREATE TABLE trig_t (id int, a int, b text);
		CREATE FUNCTION trig_fn() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE FUNCTION trig_fn2() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE FUNCTION not_trig_fn() RETURNS int AS 'sesstrig', 'ret_int' LANGUAGE C;
	`)

	// Accepted forms: BEFORE/AFTER, INSERT/UPDATE [OF cols]/DELETE with OR, FOR EACH ROW/STATEMENT, args
	c := mustRun(t, s, `
		CREATE TRIGGER t_bi BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn();
		CREATE TRIGGER t_au AFTER UPDATE OF a, b ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn('x', 'y');
		CREATE TRIGGER t_bdiu BEFORE DELETE OR INSERT OR UPDATE ON trig_t FOR EACH STATEMENT EXECUTE PROCEDURE trig_fn();
		CREATE TRIGGER t_default AFTER DELETE ON trig_t EXECUTE FUNCTION trig_fn('only_one');
	`)
	for i, tag := range c.tags {
		if tag != "CREATE TRIGGER" {
			t.Errorf("tag[%d] = %q, want CREATE TRIGGER", i, tag)
		}
	}

	// Catalog inspection (matches ddl.out lines 12-19)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgtype, tgenabled, tgnargs, tgattr FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{
			{"t_au", "17", "O", "2", "2 3"},
			{"t_bdiu", "30", "O", "0", ""},
			{"t_bi", "7", "O", "0", ""},
			{"t_default", "8", "O", "1", ""},
		},
	)

	// relhastriggers (ddl.out lines 21-25)
	assertRows(t,
		rowsText(t, s, `SELECT relhastriggers FROM pg_class WHERE oid = 'trig_t'::regclass`),
		[][]string{{"t"}},
	)

	// pg_get_triggerdef(oid) (ddl.out lines 27-34)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{
			{"t_au", "CREATE TRIGGER t_au AFTER UPDATE OF a, b ON public.trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn('x', 'y')"},
			{"t_bdiu", "CREATE TRIGGER t_bdiu BEFORE INSERT OR DELETE OR UPDATE ON public.trig_t FOR EACH STATEMENT EXECUTE FUNCTION trig_fn()"},
			{"t_bi", "CREATE TRIGGER t_bi BEFORE INSERT ON public.trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn()"},
			{"t_default", "CREATE TRIGGER t_default AFTER DELETE ON public.trig_t FOR EACH STATEMENT EXECUTE FUNCTION trig_fn('only_one')"},
		},
	)

	// pg_get_triggerdef(oid, true) omits schema for visible table; missing OID returns NULL.
	assertRows(t,
		rowsText(t, s, `SELECT tgname, pg_get_triggerdef(oid, true) FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass AND tgname = 't_bi'`),
		[][]string{{"t_bi", "CREATE TRIGGER t_bi BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn()"}},
	)
	assertRows(t,
		rowsText(t, s, `SELECT pg_get_triggerdef(0::oid), pg_get_triggerdef(0::oid, true)`),
		[][]string{{"<NULL>", "<NULL>"}},
	)

	// CREATE OR REPLACE TRIGGER (ddl.out lines 36-42)
	mustRun(t, s, `CREATE OR REPLACE TRIGGER t_bi AFTER INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn2('replaced')`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgtype, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass AND tgname = 't_bi'`),
		[][]string{{"t_bi", "5", "CREATE TRIGGER t_bi AFTER INSERT ON public.trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn2('replaced')"}},
	)

	// Errors (ddl.out lines 44-53)
	_, err := run(s, `CREATE TRIGGER t_bi BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn()`)
	wantErr(t, err, "42710", `trigger "t_bi" for relation "trig_t" already exists`)

	_, err = run(s, `CREATE TRIGGER t_bad_ret BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION not_trig_fn()`)
	wantErr(t, err, "42P17", `function not_trig_fn must return type trigger`)

	_, err = run(s, `CREATE TRIGGER t_missing_fn BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION no_such_trig_fn()`)
	wantErr(t, err, "42883", `function no_such_trig_fn() does not exist`)

	_, err = run(s, `SELECT trig_fn()`)
	pe := errOf(t, err)
	if pe.Code != "0A000" || pe.Message != "trigger functions can only be called as triggers" || pe.Position != 0 {
		t.Errorf("SELECT trig_fn(): got %+v, want 0A000 without position", pe)
	}
	_, err = run(s, `SELECT * FROM trig_fn()`)
	wantErr(t, err, "0A000", `trigger functions can only be called as triggers`)

	// UPDATE OF column validation
	_, err = run(s, `CREATE TRIGGER t_badcol BEFORE UPDATE OF nope ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn()`)
	wantErr(t, err, "42703", `column "nope" of relation "trig_t" does not exist`)

	_, err = run(s, `CREATE TRIGGER t_dupcol BEFORE UPDATE OF a, a ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn()`)
	wantErr(t, err, "42701", `column "a" specified more than once`)

	// DISABLE / ENABLE TRIGGER (ddl.out lines 54-95)
	mustRun(t, s, `ALTER TABLE trig_t DISABLE TRIGGER t_bi`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{{"t_au", "O"}, {"t_bdiu", "O"}, {"t_bi", "D"}, {"t_default", "O"}},
	)

	mustRun(t, s, `
		ALTER TABLE trig_t ENABLE ALWAYS TRIGGER t_bi;
		ALTER TABLE trig_t ENABLE REPLICA TRIGGER t_au;
	`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{{"t_au", "R"}, {"t_bdiu", "O"}, {"t_bi", "A"}, {"t_default", "O"}},
	)

	mustRun(t, s, `ALTER TABLE trig_t DISABLE TRIGGER USER`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{{"t_au", "D"}, {"t_bdiu", "D"}, {"t_bi", "D"}, {"t_default", "D"}},
	)

	mustRun(t, s, `ALTER TABLE trig_t ENABLE TRIGGER ALL`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{{"t_au", "O"}, {"t_bdiu", "O"}, {"t_bi", "O"}, {"t_default", "O"}},
	)

	mustRun(t, s, `ALTER TABLE trig_t DISABLE TRIGGER ALL`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{{"t_au", "D"}, {"t_bdiu", "D"}, {"t_bi", "D"}, {"t_default", "D"}},
	)

	mustRun(t, s, `ALTER TABLE trig_t ENABLE TRIGGER USER`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname`),
		[][]string{{"t_au", "O"}, {"t_bdiu", "O"}, {"t_bi", "O"}, {"t_default", "O"}},
	)

	_, err = run(s, `ALTER TABLE trig_t DISABLE TRIGGER no_such_trig`)
	wantErr(t, err, "42704", `trigger "no_such_trig" for table "trig_t" does not exist`)

	// ALTER TABLE RENAME keeps the triggers and pg_get_triggerdef shows new table name (ddl.out lines 96-105)
	mustRun(t, s, `ALTER TABLE trig_t RENAME TO trig_t2`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'trig_t2'::regclass ORDER BY tgname`),
		[][]string{
			{"t_au", "CREATE TRIGGER t_au AFTER UPDATE OF a, b ON public.trig_t2 FOR EACH ROW EXECUTE FUNCTION trig_fn('x', 'y')"},
			{"t_bdiu", "CREATE TRIGGER t_bdiu BEFORE INSERT OR DELETE OR UPDATE ON public.trig_t2 FOR EACH STATEMENT EXECUTE FUNCTION trig_fn()"},
			{"t_bi", "CREATE TRIGGER t_bi AFTER INSERT ON public.trig_t2 FOR EACH ROW EXECUTE FUNCTION trig_fn2('replaced')"},
			{"t_default", "CREATE TRIGGER t_default AFTER DELETE ON public.trig_t2 FOR EACH STATEMENT EXECUTE FUNCTION trig_fn('only_one')"},
		},
	)

	// TRUNCATE on a table with user triggers succeeds (hasEnforcedFK regression check)
	mustRun(t, s, `TRUNCATE trig_t2`)

	// ALTER COLUMN TYPE on a column referenced by an UPDATE OF trigger fails with 0A000 + DETAIL
	_, err = run(s, `ALTER TABLE trig_t2 ALTER COLUMN b TYPE varchar(20)`)
	pe = errOf(t, err)
	if pe.Code != "0A000" || pe.Message != "cannot alter type of a column used in a trigger definition" || pe.Detail != `trigger t_au on table trig_t2 depends on column "b"` {
		t.Errorf("ALTER COLUMN TYPE on trigger column: got %+v", pe)
	}

	// ALTER TABLE DROP COLUMN blocked by UPDATE OF trigger, CASCADE drops it
	_, err = run(s, `ALTER TABLE trig_t2 DROP COLUMN b`)
	wantErr(t, err, "2BP01", `cannot drop column b of table trig_t2 because other objects depend on it`)
	c = mustRun(t, s, `ALTER TABLE trig_t2 DROP COLUMN b CASCADE`)
	if len(c.notices) == 0 || !strings.Contains(c.notices[0].Message, "drop cascades to trigger t_au on table trig_t2") {
		t.Errorf("expected cascade notice for t_au, got %+v", c.notices)
	}

	// DROP TRIGGER, IF EXISTS, missing (ddl.out lines 107-112)
	c = mustRun(t, s, `DROP TRIGGER t_default ON trig_t2`)
	if len(c.tags) != 1 || c.tags[0] != "DROP TRIGGER" {
		t.Errorf("DROP TRIGGER tag = %v", c.tags)
	}
	_, err = run(s, `DROP TRIGGER t_default ON trig_t2`)
	wantErr(t, err, "42704", `trigger "t_default" for table "trig_t2" does not exist`)

	c = mustRun(t, s, `DROP TRIGGER IF EXISTS t_default ON trig_t2`)
	if len(c.notices) != 1 || c.notices[0].Message != `trigger "t_default" for relation "trig_t2" does not exist, skipping` {
		t.Errorf("IF EXISTS missing trigger notice = %+v", c.notices)
	}
	c = mustRun(t, s, `DROP TRIGGER IF EXISTS t_default ON no_such_table`)
	if len(c.notices) != 1 || c.notices[0].Message != `relation "no_such_table" does not exist, skipping` {
		t.Errorf("IF EXISTS missing table notice = %+v", c.notices)
	}
	c = mustRun(t, s, `DROP TRIGGER IF EXISTS t_default ON no_such_schema.trig_t2`)
	if len(c.notices) != 1 || c.notices[0].Message != `schema "no_such_schema" does not exist, skipping` {
		t.Errorf("IF EXISTS missing schema notice = %+v", c.notices)
	}
	c = mustRun(t, s, `DROP TRIGGER IF EXISTS no_such ON pg_class`)
	if len(c.notices) != 1 || c.notices[0].Message != `trigger "no_such" for relation "pg_class" does not exist, skipping` {
		t.Errorf("IF EXISTS on system catalog notice = %+v", c.notices)
	}

	// Dropping all remaining triggers leaves relhastriggers true, as PostgreSQL does until VACUUM
	mustRun(t, s, `DROP TRIGGER t_bdiu ON trig_t2`)
	assertRows(t, rowsText(t, s, `SELECT relhastriggers FROM pg_class WHERE oid = 'trig_t2'::regclass`), [][]string{{"t"}})
	mustRun(t, s, `DROP TRIGGER t_bi ON trig_t2`)
	assertRows(t, rowsText(t, s, `SELECT relhastriggers FROM pg_class WHERE oid = 'trig_t2'::regclass`), [][]string{{"t"}})

	// Re-add trigger and verify DROP TABLE removes it automatically
	mustRun(t, s, `CREATE TRIGGER t_bi BEFORE INSERT ON trig_t2 FOR EACH ROW EXECUTE FUNCTION trig_fn2()`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pg_trigger WHERE tgname = 't_bi'`), [][]string{{"1"}})

	// CREATE OR REPLACE TRIGGER flushes old column dependencies: replace UPDATE OF a with INSERT,
	// then DROP COLUMN a succeeds without CASCADE.
	mustRun(t, s, `CREATE TRIGGER t_col BEFORE UPDATE OF a ON trig_t2 FOR EACH ROW EXECUTE FUNCTION trig_fn()`)
	_, err = run(s, `ALTER TABLE trig_t2 DROP COLUMN a`)
	wantErr(t, err, "2BP01", `cannot drop column a of table trig_t2 because other objects depend on it`)
	mustRun(t, s, `CREATE OR REPLACE TRIGGER t_col BEFORE INSERT ON trig_t2 FOR EACH ROW EXECUTE FUNCTION trig_fn()`)
	mustRun(t, s, `ALTER TABLE trig_t2 DROP COLUMN a`)

	// Transactional rollback of CREATE TRIGGER leaves catalog clean.
	mustRun(t, s, `BEGIN; CREATE TRIGGER t_rolled BEFORE INSERT ON trig_t2 FOR EACH ROW EXECUTE FUNCTION trig_fn(); ROLLBACK`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pg_trigger WHERE tgname = 't_rolled'`), [][]string{{"0"}})

	mustRun(t, s, `DROP TABLE trig_t2`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pg_trigger WHERE tgname = 't_bi'`), [][]string{{"0"}})
}

func TestTriggerUnsupported0A000(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE trig_u (id int, a int);
		CREATE VIEW trig_v AS SELECT id FROM trig_u;
		CREATE SEQUENCE trig_seq;
		CREATE FUNCTION trig_fn() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
	`)

	cases := []string{
		`CREATE TRIGGER t_instead INSTEAD OF INSERT ON trig_v FOR EACH ROW EXECUTE FUNCTION trig_fn()`,
		`CREATE TRIGGER t_trunc BEFORE TRUNCATE ON trig_u FOR EACH STATEMENT EXECUTE FUNCTION trig_fn()`,
		`CREATE TRIGGER t_ref AFTER INSERT ON trig_u REFERENCING NEW TABLE AS nt FOR EACH STATEMENT EXECUTE FUNCTION trig_fn()`,
		`CREATE CONSTRAINT TRIGGER t_con AFTER INSERT ON trig_u FOR EACH ROW EXECUTE FUNCTION trig_fn()`,
		`CREATE TRIGGER t_view BEFORE INSERT ON trig_v FOR EACH STATEMENT EXECUTE FUNCTION trig_fn()`,
	}
	for _, sql := range cases {
		_, err := run(s, sql)
		pe := errOf(t, err)
		if pe.Code != "0A000" {
			t.Errorf("%s: got SQLSTATE %s (%s), want 0A000", sql, pe.Code, pe.Message)
		}
	}

	// Non-triggerable relation kinds (sequence) fail with 42809.
	_, err := run(s, `CREATE TRIGGER t_seq BEFORE INSERT ON trig_seq FOR EACH STATEMENT EXECUTE FUNCTION trig_fn()`)
	wantErr(t, err, "42809", `relation "trig_seq" cannot have triggers`)

	// ALTER TABLE ... ENABLE/DISABLE TRIGGER on a view fails with 42809 and PG action names.
	_, err = run(s, `ALTER TABLE trig_v ENABLE TRIGGER ALL`)
	wantErr(t, err, "42809", `ALTER action ENABLE TRIGGER ALL cannot be performed on relation "trig_v"`)
	_, err = run(s, `ALTER TABLE trig_v DISABLE TRIGGER USER`)
	wantErr(t, err, "42809", `ALTER action DISABLE TRIGGER USER cannot be performed on relation "trig_v"`)
}

func TestTriggerDeparseShadowedFunction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE SCHEMA s1;
		CREATE SCHEMA s2;
		CREATE FUNCTION s1.f_shad() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE FUNCTION s2.f_shad() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE TABLE s1.t_shad (id int);
		CREATE TRIGGER tr_s1 BEFORE INSERT ON s1.t_shad FOR EACH ROW EXECUTE FUNCTION s1.f_shad();
		CREATE TRIGGER tr_s2 BEFORE INSERT ON s1.t_shad FOR EACH ROW EXECUTE FUNCTION s2.f_shad();
		SET search_path = s1, s2;
	`)
	assertRows(t,
		rowsText(t, s, `SELECT tgname, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 's1.t_shad'::regclass ORDER BY tgname`),
		[][]string{
			{"tr_s1", "CREATE TRIGGER tr_s1 BEFORE INSERT ON s1.t_shad FOR EACH ROW EXECUTE FUNCTION f_shad()"},
			{"tr_s2", "CREATE TRIGGER tr_s2 BEFORE INSERT ON s1.t_shad FOR EACH ROW EXECUTE FUNCTION s2.f_shad()"},
		},
	)
}

func TestTriggerPsqlDescribeQuery(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE d_tbl (id int, a int);
		CREATE FUNCTION trig_fn() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE TRIGGER t1 BEFORE INSERT ON d_tbl FOR EACH ROW EXECUTE FUNCTION trig_fn();
		CREATE TRIGGER t2 AFTER UPDATE OF a ON d_tbl FOR EACH ROW EXECUTE FUNCTION trig_fn('arg');
	`)
	mustRun(t, s, `ALTER TABLE d_tbl DISABLE TRIGGER t2`)

	// Query matching psql \d trigger listing (describe.c:3222-3273, PG <15 / core trigger query)
	assertRows(t,
		rowsText(t, s, `
			SELECT t.tgname, pg_catalog.pg_get_triggerdef(t.oid, true), t.tgenabled, t.tgisinternal
			FROM pg_catalog.pg_trigger t
			WHERE t.tgrelid = 'd_tbl'::regclass AND (NOT t.tgisinternal OR (t.tgisinternal AND t.tgenabled = 'D'))
			ORDER BY 1
		`),
		[][]string{
			{"t1", "CREATE TRIGGER t1 BEFORE INSERT ON d_tbl FOR EACH ROW EXECUTE FUNCTION trig_fn()", "O", "f"},
			{"t2", "CREATE TRIGGER t2 AFTER UPDATE OF a ON d_tbl FOR EACH ROW EXECUTE FUNCTION trig_fn('arg')", "D", "f"},
		},
	)
}

// TestTriggerWhenTruncate: the WHEN conditions and AFTER TRUNCATE triggers of local/work/wp6/golden/when.sql, with
// a trigger function that returns NULL, which the TRUNCATE of the test fires. The expected rows, texts, codes,
// messages, positions and hints are those of when.out, recorded on PostgreSQL 18.7.
func TestTriggerWhenTruncate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tw (id int, type int, force_mfa bool, force_mfa_local_only bool, key text);
		CREATE FUNCTION tw_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER tw_ins AFTER INSERT ON tw FOR EACH ROW WHEN (NEW.type = 2) EXECUTE FUNCTION tw_fn('a');
		CREATE TRIGGER tw_upd AFTER UPDATE ON tw FOR EACH ROW WHEN ((NEW.force_mfa = true OR NEW.force_mfa_local_only = true) AND (OLD.force_mfa <> true AND OLD.force_mfa_local_only <> true)) EXECUTE FUNCTION tw_fn();
		CREATE TRIGGER tw_del AFTER DELETE ON tw FOR EACH ROW WHEN (OLD.key = 'urn:zitadel:scim:emails') EXECUTE FUNCTION tw_fn();
		CREATE OR REPLACE TRIGGER tw_ins AFTER INSERT ON tw FOR EACH ROW WHEN (NEW.type = 2) EXECUTE FUNCTION tw_fn('b');
		CREATE TRIGGER tw_trunc AFTER TRUNCATE ON tw FOR EACH STATEMENT EXECUTE FUNCTION tw_fn();
	`)
	assertRows(t, rowsText(t, s, `SELECT tgname, tgtype, tgqual IS NOT NULL AS has_qual FROM pg_trigger WHERE tgrelid = 'tw'::regclass ORDER BY tgname`), [][]string{
		{"tw_del", "9", "t"}, {"tw_ins", "5", "t"}, {"tw_trunc", "32", "f"}, {"tw_upd", "17", "t"},
	})
	assertRows(t, rowsText(t, s, `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'tw'::regclass ORDER BY tgname`), [][]string{
		{"CREATE TRIGGER tw_del AFTER DELETE ON public.tw FOR EACH ROW WHEN ((old.key = 'urn:zitadel:scim:emails'::text)) EXECUTE FUNCTION tw_fn()"},
		{"CREATE TRIGGER tw_ins AFTER INSERT ON public.tw FOR EACH ROW WHEN ((new.type = 2)) EXECUTE FUNCTION tw_fn('b')"},
		{"CREATE TRIGGER tw_trunc AFTER TRUNCATE ON public.tw FOR EACH STATEMENT EXECUTE FUNCTION tw_fn()"},
		{"CREATE TRIGGER tw_upd AFTER UPDATE ON public.tw FOR EACH ROW WHEN ((((new.force_mfa = true) OR (new.force_mfa_local_only = true)) AND ((old.force_mfa <> true) AND (old.force_mfa_local_only <> true)))) EXECUTE FUNCTION tw_fn()"},
	})
	assertRows(t, rowsText(t, s, `SELECT pg_get_triggerdef(oid, true) FROM pg_trigger WHERE tgrelid = 'tw'::regclass AND tgname = 'tw_upd'`), [][]string{
		{"CREATE TRIGGER tw_upd AFTER UPDATE ON tw FOR EACH ROW WHEN ((new.force_mfa = true OR new.force_mfa_local_only = true) AND old.force_mfa <> true AND old.force_mfa_local_only <> true) EXECUTE FUNCTION tw_fn()"},
	})

	for _, c := range []struct {
		sql, code, msg, at, hint string // at is the text that the error position points at, "" for none
	}{
		{`CREATE TRIGGER tw_bad1 AFTER INSERT ON tw FOR EACH ROW WHEN (OLD.type = 1) EXECUTE FUNCTION tw_fn()`,
			"42P17", "INSERT trigger's WHEN condition cannot reference OLD values", "OLD.type", ""},
		{`CREATE TRIGGER tw_bad2 AFTER DELETE ON tw FOR EACH ROW WHEN (NEW.type = 1) EXECUTE FUNCTION tw_fn()`,
			"42P17", "DELETE trigger's WHEN condition cannot reference NEW values", "NEW.type", ""},
		{`CREATE TRIGGER tw_bad3 AFTER INSERT ON tw FOR EACH STATEMENT WHEN (NEW.type = 1) EXECUTE FUNCTION tw_fn()`,
			"42P17", "statement trigger's WHEN condition cannot reference column values", "NEW.type", ""},
		{`CREATE TRIGGER tw_bad4 AFTER INSERT ON tw FOR EACH ROW WHEN ((SELECT true)) EXECUTE FUNCTION tw_fn()`,
			"0A000", "cannot use subquery in trigger WHEN condition", "(SELECT true)", ""},
		{`CREATE TRIGGER tw_bad5 AFTER TRUNCATE ON tw FOR EACH ROW EXECUTE FUNCTION tw_fn()`,
			"0A000", "TRUNCATE FOR EACH ROW triggers are not supported", "", ""},
		{`CREATE TRIGGER tw_bad6 AFTER INSERT ON tw FOR EACH ROW WHEN (NEW.nope = 1) EXECUTE FUNCTION tw_fn()`,
			"42703", "column new.nope does not exist", "NEW.nope", `Perhaps you meant to reference the column "new.type".`},
		{`CREATE TRIGGER tw_bad7 AFTER INSERT ON tw FOR EACH ROW WHEN (NEW.type) EXECUTE FUNCTION tw_fn()`,
			"42804", "argument of WHEN must be type boolean, not type integer", "NEW.type", ""},
		// Checked on PostgreSQL 18.7, not in when.out.
		{`CREATE TRIGGER tw_bad8 AFTER INSERT ON tw FOR EACH ROW WHEN (count(*) > 1) EXECUTE FUNCTION tw_fn()`,
			"42803", "aggregate functions are not allowed in trigger WHEN conditions", "count(*)", ""},
		{`CREATE TRIGGER tw_bad9 AFTER INSERT ON tw FOR EACH ROW WHEN (row_number() OVER () > 1) EXECUTE FUNCTION tw_fn()`,
			"42P20", "window functions are not allowed in trigger WHEN conditions", "row_number()", ""},
		{`CREATE TRIGGER tw_bad10 AFTER INSERT ON tw FOR EACH ROW WHEN (generate_series(1, 2) > 1) EXECUTE FUNCTION tw_fn()`,
			"0A000", "set-returning functions are not allowed in trigger WHEN conditions", "generate_series", ""},
		{`CREATE TRIGGER tw_bad11 AFTER INSERT ON tw FOR EACH ROW WHEN (type = 1) EXECUTE FUNCTION tw_fn()`,
			"42702", `column reference "type" is ambiguous`, "type = 1", ""},
		{`CREATE TRIGGER tw_bad12 BEFORE TRUNCATE ON tw FOR EACH STATEMENT EXECUTE FUNCTION tw_fn()`,
			"0A000", "BEFORE TRUNCATE triggers are not supported in pqlite yet", "", ""},
		{`CREATE TRIGGER tw_bad13 BEFORE TRUNCATE ON tw FOR EACH ROW EXECUTE FUNCTION tw_fn()`,
			"0A000", "TRUNCATE FOR EACH ROW triggers are not supported", "", ""},
		{`CREATE TRIGGER tw_bad14 BEFORE TRUNCATE ON tw_missing FOR EACH STATEMENT EXECUTE FUNCTION tw_fn()`,
			"42P01", `relation "tw_missing" does not exist`, "", ""},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		wantPos := 0
		if c.at != "" {
			wantPos = strings.Index(c.sql, c.at) + 1
		}
		if pe.Position != wantPos || pe.Hint != c.hint {
			t.Errorf("%s: position %d, hint %q; want %d, %q", c.sql, pe.Position, pe.Hint, wantPos, c.hint)
		}
	}
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'tw'::regclass`), [][]string{{"4"}})

	// The columns that a WHEN condition reads are its dependencies, as for any stored expression.
	_, err := run(s, `ALTER TABLE tw DROP COLUMN type`)
	pe := wantErr(t, err, "2BP01", "cannot drop column type of table tw because other objects depend on it")
	if pe.Detail != "trigger tw_ins on table tw depends on column type of table tw" {
		t.Errorf("DROP COLUMN detail %q", pe.Detail)
	}
	_, err = run(s, `ALTER TABLE tw ALTER COLUMN key TYPE varchar`)
	wantErr(t, err, "0A000", "cannot alter type of a column used in a trigger definition")
	mustRun(t, s, `TRUNCATE tw; DROP TRIGGER tw_upd ON tw; ALTER TABLE tw DROP COLUMN force_mfa_local_only`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'tw'::regclass`), [][]string{{"3"}})
}

// TestTriggerWhenSystemColumnsAndLayout: a system column in a WHEN condition, the hint for the name of the table
// instead of OLD or NEW, and the layout of a long condition. The expected texts were written by PostgreSQL 18.7.
func TestTriggerWhenSystemColumnsAndLayout(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tc (a int, b text);
		CREATE FUNCTION tc_fn() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE TRIGGER tc_case AFTER UPDATE ON tc FOR EACH ROW WHEN (case when new.a > 1 then true else false end) EXECUTE FUNCTION tc_fn();
	`)
	assertRows(t, rowsText(t, s, `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'tc'::regclass ORDER BY tgname`), [][]string{
		{"CREATE TRIGGER tc_case AFTER UPDATE ON public.tc FOR EACH ROW WHEN (\n        CASE\n            WHEN (new.a > 1) THEN true\n            ELSE false\n        END) EXECUTE FUNCTION tc_fn()"},
	})
	assertRows(t, rowsText(t, s, `SELECT pg_get_triggerdef(oid, true) FROM pg_trigger WHERE tgrelid = 'tc'::regclass ORDER BY tgname`), [][]string{
		{"CREATE TRIGGER tc_case AFTER UPDATE ON tc FOR EACH ROW WHEN (\n        CASE\n            WHEN new.a > 1 THEN true\n            ELSE false\n        END) EXECUTE FUNCTION tc_fn()"},
	})

	for _, c := range []struct {
		sql, code, msg, at, hint string
	}{
		{`CREATE TRIGGER tc_bad1 BEFORE INSERT ON tc FOR EACH ROW WHEN (NEW.ctid IS NOT NULL) EXECUTE FUNCTION tc_fn()`,
			"0A000", "BEFORE trigger's WHEN condition cannot reference NEW system columns", "NEW.ctid", ""},
		// PostgreSQL takes these, but pqlite cannot read a system column when it runs the condition for a row, so the
		// trigger is refused rather than made to fail every statement that fires it (Review S17-2).
		{`CREATE TRIGGER tc_bad3 AFTER UPDATE ON tc FOR EACH ROW WHEN (new.ctid = old.ctid) EXECUTE FUNCTION tc_fn()`,
			"0A000", "a system column in the WHEN condition of a trigger is not supported in pqlite yet", "new.ctid", ""},
		{`CREATE TRIGGER tc_bad4 AFTER UPDATE ON tc FOR EACH ROW WHEN (old.xmin IS NOT NULL) EXECUTE FUNCTION tc_fn()`,
			"0A000", "a system column in the WHEN condition of a trigger is not supported in pqlite yet", "old.xmin", ""},
		{`CREATE TRIGGER tc_bad2 AFTER INSERT ON tc FOR EACH ROW WHEN (tc.a > 0) EXECUTE FUNCTION tc_fn()`,
			"42P01", `invalid reference to FROM-clause entry for table "tc"`, "tc.a", `Perhaps you meant to reference the table alias "old".`},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if pe.Position != strings.Index(c.sql, c.at)+1 || pe.Hint != c.hint {
			t.Errorf("%s: position %d, hint %q; want %d, %q", c.sql, pe.Position, pe.Hint, strings.Index(c.sql, c.at)+1, c.hint)
		}
	}
}

// TestTriggerWhenGeneratedColumn: a BEFORE trigger's WHEN condition may not read a NEW generated column, which is not
// computed yet (42P17 with the column in the detail); an AFTER trigger, or OLD, may.
func TestTriggerWhenGeneratedColumn(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tg (id int, v int, g int GENERATED ALWAYS AS (v * 2) STORED);
		CREATE FUNCTION tg_fn() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
		CREATE TRIGGER tg_after AFTER UPDATE ON tg FOR EACH ROW WHEN (new.g > 10) EXECUTE FUNCTION tg_fn();
		CREATE TRIGGER tg_old BEFORE UPDATE ON tg FOR EACH ROW WHEN (old.g > 10) EXECUTE FUNCTION tg_fn();
	`)
	for _, sql := range []string{
		`CREATE TRIGGER tg_bad1 BEFORE UPDATE ON tg FOR EACH ROW WHEN (new.g > 10) EXECUTE FUNCTION tg_fn()`,
		`CREATE TRIGGER tg_bad2 BEFORE INSERT ON tg FOR EACH ROW WHEN (new.g IS NULL) EXECUTE FUNCTION tg_fn()`,
	} {
		_, err := run(s, sql)
		pe := wantErr(t, err, "42P17", "BEFORE trigger's WHEN condition cannot reference NEW generated columns")
		if pe.Detail != `Column "g" is a generated column.` || pe.Position != strings.Index(sql, "new.g")+1 {
			t.Errorf("%s: detail %q, position %d", sql, pe.Detail, pe.Position)
		}
	}
	wantOne(t, s, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'tg'::regclass`, "2")
}

// TestTriggerWhenWholeRowGenerated: a whole-row reference to NEW in the WHEN condition of a BEFORE trigger on a table with
// generated columns is 42P17 with its own detail; an error of an earlier check, and a table without generated columns,
// are what they are without the generated columns (a whole-row reference is not supported yet, after any other error).
func TestTriggerWhenWholeRowGenerated(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tw (id int, v int, g int GENERATED ALWAYS AS (v * 2) STORED);
		CREATE TABLE tn (id int, v int);
		CREATE FUNCTION tw_fn() RETURNS trigger AS 'sesstrig', 'trig_noop' LANGUAGE C;
	`)
	for _, c := range []struct{ sql, at, code, msg, detail string }{
		{`CREATE TRIGGER tw_1 BEFORE INSERT ON tw FOR EACH ROW WHEN (new IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "new IS", "42P17",
			"BEFORE trigger's WHEN condition cannot reference NEW generated columns", "A whole-row reference is used and the table contains generated columns."},
		{`CREATE TRIGGER tw_2 BEFORE UPDATE ON tw FOR EACH ROW WHEN (new.id > 0 AND (new.*) IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "new.*)", "42P17",
			"BEFORE trigger's WHEN condition cannot reference NEW generated columns", "A whole-row reference is used and the table contains generated columns."},
		{`CREATE TRIGGER tw_8 BEFORE UPDATE ON tw FOR EACH ROW WHEN (old IS NOT NULL AND new.g > 1) EXECUTE FUNCTION tw_fn()`, "new.g", "42P17",
			"BEFORE trigger's WHEN condition cannot reference NEW generated columns", `Column "g" is a generated column.`},
		{`CREATE TRIGGER tw_3 AFTER INSERT ON tw FOR EACH ROW WHEN (new IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "new IS", "0A000",
			"whole-row reference is not supported in pqlite yet", ""},
		{`CREATE TRIGGER tw_4 BEFORE UPDATE ON tw FOR EACH ROW WHEN (old IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "old IS", "0A000",
			"whole-row reference is not supported in pqlite yet", ""},
		{`CREATE TRIGGER tw_5 BEFORE INSERT ON tn FOR EACH ROW WHEN (new IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "new IS", "0A000",
			"whole-row reference is not supported in pqlite yet", ""},
		{`CREATE TRIGGER tw_6 BEFORE DELETE ON tw FOR EACH ROW WHEN (new IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "new IS", "42P17",
			"DELETE trigger's WHEN condition cannot reference NEW values", ""},
		{`CREATE TRIGGER tw_7 BEFORE INSERT ON tw FOR EACH STATEMENT WHEN (new IS NOT NULL) EXECUTE FUNCTION tw_fn()`, "new IS", "42P17",
			"statement trigger's WHEN condition cannot reference column values", ""},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if pe.Detail != c.detail || pe.Position != strings.Index(c.sql, c.at)+1 {
			t.Errorf("%s: detail %q, position %d; want %q, %d", c.sql, pe.Detail, pe.Position, c.detail, strings.Index(c.sql, c.at)+1)
		}
	}
	wantOne(t, s, `SELECT count(*) FROM pg_trigger WHERE tgrelid IN ('tw'::regclass, 'tn'::regclass)`, "0")
}
