package session

import (
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// wantDiagnosed runs the statement sql, which must fail, and checks the code, message and DETAIL of its error.
func wantDiagnosed(t *testing.T, s *Session, sql, code, msg, detail string) {
	t.Helper()
	pe := diagnosed(t, s, sql)
	if pe.Code != code || pe.Message != msg || pe.Detail != detail {
		t.Errorf("%s:\n got %s %q DETAIL %q\nwant %s %q DETAIL %q", sql, pe.Code, pe.Message, pe.Detail, code, msg, detail)
	}
}

// count is the number of rows that table has.
func count(t *testing.T, s *Session, table string) string {
	t.Helper()
	return mustRun(t, s, "SELECT count(*) FROM "+table).sets[0].rows[0][0]
}

// An UPDATE that gives two rows the same key reports the key that the second row collides on, and the
// statement leaves both rows as they were.
func TestUpdateReplayUnique(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ur_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0))")
	mustRun(t, s, "INSERT INTO ur_t VALUES (1, 'x', 1), (2, 'y', 2)")
	wantDiagnosed(t, s, "UPDATE ur_t SET a = 1", pgerr.UniqueViolation,
		`duplicate key value violates unique constraint "ur_t_pkey"`, "Key (a)=(1) already exists.")
	wantDiagnosed(t, s, "UPDATE ur_t SET b = NULL WHERE a = 2", pgerr.NotNullViolation,
		`null value in column "b" of relation "ur_t" violates not-null constraint`, "Failing row contains (2, null, 2).")
	wantDiagnosed(t, s, "UPDATE ur_t SET c = c - 1", pgerr.CheckViolation,
		`new row for relation "ur_t" violates check constraint "ur_t_c_check"`, "Failing row contains (1, x, 0).")
	got := mustRun(t, s, "SELECT a, b, c FROM ur_t ORDER BY a").sets[0].rows
	if len(got) != 2 || got[0][0] != "1" || got[0][2] != "1" || got[1][0] != "2" || got[1][2] != "2" {
		t.Errorf("rows %v after the failed UPDATEs, want (1, x, 1) and (2, y, 2)", got)
	}
	// A row that gets its own key is no collision.
	mustRun(t, s, "UPDATE ur_t SET a = a WHERE a = 1")
}

// An UPDATE ... FROM, and one whose SET reads the table, replay too.
func TestUpdateReplayForms(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE uf_t (a integer PRIMARY KEY, b integer)")
	mustRun(t, s, "CREATE TABLE uf_s (a integer, n integer)")
	mustRun(t, s, "INSERT INTO uf_t VALUES (1, 0), (2, 0), (3, 0)")
	mustRun(t, s, "INSERT INTO uf_s VALUES (2, 20), (3, 30)")
	wantDiagnosed(t, s, "UPDATE uf_t SET a = uf_s.n - 19 FROM uf_s WHERE uf_t.a = uf_s.a", pgerr.UniqueViolation,
		`duplicate key value violates unique constraint "uf_t_pkey"`, "Key (a)=(1) already exists.")
	wantDiagnosed(t, s, "UPDATE uf_t SET a = (SELECT max(a) FROM uf_t) WHERE a < 3", pgerr.UniqueViolation,
		`duplicate key value violates unique constraint "uf_t_pkey"`, "Key (a)=(3) already exists.")
	if got := mustRun(t, s, "SELECT a FROM uf_t ORDER BY a").sets[0].rows; len(got) != 3 || got[0][0] != "1" || got[2][0] != "3" {
		t.Errorf("rows %v after the failed UPDATEs, want 1, 2, 3", got)
	}
}

// A DELETE or UPDATE of a parent key that a child row refers to: RESTRICT is 23001 and says "referenced", NO
// ACTION is 23503 and says "still referenced" (ri_ReportViolation, ri_triggers.c:2841, 2855).
func TestDeleteRestrict(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE dr_p (a integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE dr_c (a integer REFERENCES dr_p ON DELETE RESTRICT ON UPDATE RESTRICT)")
	mustRun(t, s, "INSERT INTO dr_p VALUES (1), (2)")
	mustRun(t, s, "INSERT INTO dr_c VALUES (1)")
	const msg = `update or delete on table "dr_p" violates RESTRICT setting of foreign key constraint "dr_c_a_fkey" on table "dr_c"`
	wantDiagnosed(t, s, "DELETE FROM dr_p WHERE a = 1", pgerr.RestrictViolation, msg, `Key (a)=(1) is referenced from table "dr_c".`)
	wantDiagnosed(t, s, "UPDATE dr_p SET a = 3 WHERE a = 1", pgerr.RestrictViolation, msg, `Key (a)=(1) is referenced from table "dr_c".`)
	wantDiagnosed(t, s, "DELETE FROM dr_p", pgerr.RestrictViolation, msg, `Key (a)=(1) is referenced from table "dr_c".`)
	mustRun(t, s, "UPDATE dr_p SET a = 1 WHERE a = 1")
	mustRun(t, s, "DELETE FROM dr_p WHERE a = 2")
	if got := count(t, s, "dr_p"); got != "1" {
		t.Errorf("dr_p has %s rows, want 1", got)
	}
}

func TestDeleteNoAction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE dn_p (a integer PRIMARY KEY, b integer, c integer, UNIQUE (b, c))")
	mustRun(t, s, "CREATE TABLE dn_c (x integer REFERENCES dn_p, y integer, z integer, FOREIGN KEY (y, z) REFERENCES dn_p (b, c))")
	mustRun(t, s, "INSERT INTO dn_p VALUES (1, 10, 100), (2, 20, 200), (3, 30, 300)")
	mustRun(t, s, "INSERT INTO dn_c VALUES (1, 10, 100), (2, NULL, 999)")
	wantDiagnosed(t, s, "DELETE FROM dn_p WHERE a = 1", pgerr.ForeignKeyViolation,
		`update or delete on table "dn_p" violates foreign key constraint "dn_c_x_fkey" on table "dn_c"`, `Key (a)=(1) is still referenced from table "dn_c".`)
	wantDiagnosed(t, s, "UPDATE dn_p SET b = 11 WHERE a = 1", pgerr.ForeignKeyViolation,
		`update or delete on table "dn_p" violates foreign key constraint "dn_c_y_z_fkey" on table "dn_c"`, `Key (b, c)=(10, 100) is still referenced from table "dn_c".`)
	// The first row of the statement that a child refers to is the one reported.
	wantDiagnosed(t, s, "DELETE FROM dn_p WHERE a < 3", pgerr.ForeignKeyViolation,
		`update or delete on table "dn_p" violates foreign key constraint "dn_c_x_fkey" on table "dn_c"`, `Key (a)=(1) is still referenced from table "dn_c".`)
	mustRun(t, s, "UPDATE dn_p SET a = a + 10 WHERE a = 3")
	mustRun(t, s, "DELETE FROM dn_p WHERE a = 13")
	if got := count(t, s, "dn_p"); got != "2" {
		t.Errorf("dn_p has %s rows, want 2", got)
	}
}

// A child row without its parent: INSERT and UPDATE, a key with a NULL passing, the first violating row reported.
func TestChildForeignKeyReplay(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE cf_p (a integer PRIMARY KEY, b integer, c integer, UNIQUE (b, c))")
	mustRun(t, s, "CREATE TABLE cf_c (x integer REFERENCES cf_p, y integer, z integer, FOREIGN KEY (y, z) REFERENCES cf_p (b, c))")
	mustRun(t, s, "INSERT INTO cf_p VALUES (1, 10, 100), (2, 20, 200)")
	mustRun(t, s, "INSERT INTO cf_c VALUES (1, 10, 100), (NULL, NULL, NULL), (2, NULL, 999)")
	const x = `insert or update on table "cf_c" violates foreign key constraint "cf_c_x_fkey"`
	const yz = `insert or update on table "cf_c" violates foreign key constraint "cf_c_y_z_fkey"`
	wantDiagnosed(t, s, "INSERT INTO cf_c VALUES (9, NULL, NULL)", pgerr.ForeignKeyViolation, x, `Key (x)=(9) is not present in table "cf_p".`)
	wantDiagnosed(t, s, "INSERT INTO cf_c VALUES (1, 10, 999)", pgerr.ForeignKeyViolation, yz, `Key (y, z)=(10, 999) is not present in table "cf_p".`)
	wantDiagnosed(t, s, "INSERT INTO cf_c VALUES (1, NULL, NULL), (8, NULL, NULL), (9, NULL, NULL)", pgerr.ForeignKeyViolation, x,
		`Key (x)=(8) is not present in table "cf_p".`)
	wantDiagnosed(t, s, "UPDATE cf_c SET x = 7 WHERE x = 1", pgerr.ForeignKeyViolation, x, `Key (x)=(7) is not present in table "cf_p".`)
	// A constraint of the row that PostgreSQL tests as it inserts comes before a foreign key.
	mustRun(t, s, "CREATE TABLE cf_k (x integer REFERENCES cf_p, n integer NOT NULL)")
	wantDiagnosed(t, s, "INSERT INTO cf_k VALUES (9, 1), (1, NULL)", pgerr.NotNullViolation,
		`null value in column "n" of relation "cf_k" violates not-null constraint`, "Failing row contains (1, null).")
	if got := count(t, s, "cf_c"); got != "3" {
		t.Errorf("cf_c has %s rows after the failed statements, want 3", got)
	}
}

// A self-reference that the statement satisfies row by row is no failure of the replay, and a violation of it is
// reported once the whole statement has been applied.
func TestSelfReferenceReplay(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE sr_t (id integer PRIMARY KEY, parent integer REFERENCES sr_t, u integer UNIQUE)")
	mustRun(t, s, "INSERT INTO sr_t VALUES (2, 1, 2), (1, NULL, 1)")
	wantDiagnosed(t, s, "INSERT INTO sr_t VALUES (4, 5, 4), (5, 3, 5)", pgerr.ForeignKeyViolation,
		`insert or update on table "sr_t" violates foreign key constraint "sr_t_parent_fkey"`, `Key (parent)=(3) is not present in table "sr_t".`)
	mustRun(t, s, "INSERT INTO sr_t VALUES (4, 5, 4), (5, 1, 5)")
	mustRun(t, s, "DELETE FROM sr_t WHERE id > 2")
}

// A foreign key that is deferred until COMMIT: an INSERT that breaks it succeeds, and COMMIT fails with the
// child-side message, whether the violating row is in the block alone or the statement is a block of its own.
// The failed COMMIT rolls the block back, and a key that exists by then passes.
func TestDeferredFKAtCommit(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE dc_p (a integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE dc_d (a integer REFERENCES dc_p DEFERRABLE INITIALLY DEFERRED)")
	mustRun(t, s, "INSERT INTO dc_p VALUES (1)")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO dc_d VALUES (42)")
	mustRun(t, s, "INSERT INTO dc_p VALUES (42)")
	mustRun(t, s, "COMMIT")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO dc_d VALUES (1), (43)")
	wantDiagnosed(t, s, "COMMIT", pgerr.ForeignKeyViolation, `insert or update on table "dc_d" violates foreign key constraint "dc_d_a_fkey"`,
		`Key (a)=(43) is not present in table "dc_p".`)
	if got := mustRun(t, s, "SELECT a FROM dc_d ORDER BY a").sets[0].rows; len(got) != 1 || got[0][0] != "42" {
		t.Errorf("dc_d holds %v after the failed COMMIT, want 42 only", got)
	}
	// A parent row that goes while a deferred child refers to it is reported at COMMIT too.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "DELETE FROM dc_p WHERE a = 42")
	pe := diagnosed(t, s, "COMMIT")
	if pe.Code != pgerr.ForeignKeyViolation {
		t.Errorf("COMMIT after deleting the parent: %s %q, want 23503", pe.Code, pe.Message)
	}
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO dc_d VALUES (43)")
	mustRun(t, s, "INSERT INTO dc_p VALUES (43)")
	mustRun(t, s, "COMMIT")
}

// An UPDATE that leaves a row's own foreign key as it was needs no child-side check for it, so the violation that the
// statement reports is the parent side's: the row (2, NULL) loses the key 2 that row (1, 2) refers to
// (RI_FKey_fk_upd_check_required, ri_triggers.c:1505-1517; ri_ReportViolation, ri_triggers.c:2841, 2855). The same with
// ON UPDATE RESTRICT, which is 23001.
func TestUpdateKeepsChildKey(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ck_x (id integer PRIMARY KEY, parent integer REFERENCES ck_x)")
	mustRun(t, s, "INSERT INTO ck_x VALUES (1, 2), (2, NULL)")
	wantDiagnosed(t, s, "UPDATE ck_x SET id = id + 10", pgerr.ForeignKeyViolation,
		`update or delete on table "ck_x" violates foreign key constraint "ck_x_parent_fkey" on table "ck_x"`, `Key (id)=(2) is still referenced from table "ck_x".`)
	mustRun(t, s, "CREATE TABLE ck_y (id integer PRIMARY KEY, parent integer REFERENCES ck_y ON UPDATE RESTRICT)")
	mustRun(t, s, "INSERT INTO ck_y VALUES (1, 2), (2, NULL)")
	wantDiagnosed(t, s, "UPDATE ck_y SET id = id + 10", pgerr.RestrictViolation,
		`update or delete on table "ck_y" violates RESTRICT setting of foreign key constraint "ck_y_parent_fkey" on table "ck_y"`, `Key (id)=(2) is referenced from table "ck_y".`)
	// A row that does change its key is still checked.
	wantDiagnosed(t, s, "UPDATE ck_x SET parent = 7 WHERE id = 1", pgerr.ForeignKeyViolation,
		`insert or update on table "ck_x" violates foreign key constraint "ck_x_parent_fkey"`, `Key (parent)=(7) is not present in table "ck_x".`)
}

// The SET list of an UPDATE is matched to the columns of the table by column number, so a catalog cache that has
// dropped the table's columns since the statement was analyzed does not turn the assignments into no-ops.
func TestUpdateReplaySmallCache(t *testing.T) {
	s := openCached(t, Config{}, nil, 1024)
	mustRun(t, s, "CREATE TABLE sc_t (a integer PRIMARY KEY, b integer CHECK (b > 0))")
	mustRun(t, s, "INSERT INTO sc_t VALUES (1, 1), (2, 2)")
	wantDiagnosed(t, s, "UPDATE sc_t SET b = b - 1", pgerr.CheckViolation,
		`new row for relation "sc_t" violates check constraint "sc_t_b_check"`, "Failing row contains (1, 0).")
}

// If the replay finds no row to blame, the client gets SQLite's own error for the statement: here the UPDATE
// cascades into a table that a third table still references, which PostgreSQL tests when it runs the cascade after
// the statement, and which the replay does not run.
func TestReplayNothingFound(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE nf_p (a integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE nf_c (a integer PRIMARY KEY REFERENCES nf_p ON UPDATE CASCADE)")
	mustRun(t, s, "CREATE TABLE nf_g (a integer REFERENCES nf_c)")
	mustRun(t, s, "INSERT INTO nf_p VALUES (1)")
	mustRun(t, s, "INSERT INTO nf_c VALUES (1)")
	mustRun(t, s, "INSERT INTO nf_g VALUES (1)")
	c, err := run(s, "UPDATE nf_p SET a = 2")
	var ce *sqlitex.ConstraintError
	if !errors.As(err, &ce) || ce.Err.Code != pgerr.ForeignKeyViolation {
		t.Fatalf("error %v (%T), want the statement's *sqlitex.ConstraintError over 23503", err, err)
	}
	if len(c.tags) != 0 {
		t.Errorf("tags %v after the failure", c.tags)
	}
	if got := mustRun(t, s, "SELECT a FROM nf_p").sets[0].rows[0][0]; got != "1" {
		t.Errorf("nf_p holds %s after the failed UPDATE, want 1", got)
	}
}

// A sub-select of the SET list that reads a table that the statement's foreign key actions change sees the table as
// the statement found it: PostgreSQL runs the actions as AFTER triggers when the statement ends, SQLite runs them row
// by row.
func TestForeignKeyActionTablesAreSnapshots(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE fa_pa (id int PRIMARY KEY, n int)"},
		{sql: "CREATE TABLE fa_ch (id int, pid int REFERENCES fa_pa ON UPDATE CASCADE ON DELETE CASCADE)"},
		{sql: "INSERT INTO fa_pa VALUES (1, 0), (2, 0)"},
		{sql: "INSERT INTO fa_ch VALUES (1, 1), (2, 1), (3, 2)"},
		{sql: "UPDATE fa_pa p SET id = id + 10, n = (SELECT count(*) FROM fa_ch c WHERE c.pid < 10 AND p.id > 0)"},
		{sql: "SELECT id, n FROM fa_pa ORDER BY id", rows: []string{"11|3", "12|3"}},
	})
}

// A RETURNING sub-select over a table that the statement's foreign key actions change is evaluated before the write,
// as one over the target is (PostgreSQL's InitPlan, which the actions at the end of the statement do not touch).
func TestReturningSubselectOverCascadeTable(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE rc_pa (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE rc_ch (id int, pid int REFERENCES rc_pa ON UPDATE CASCADE ON DELETE CASCADE)"},
		{sql: "INSERT INTO rc_pa VALUES (1), (2)"},
		{sql: "INSERT INTO rc_ch VALUES (1, 1), (2, 1), (3, 2)"},
		{sql: "UPDATE rc_pa SET id = id + 10 RETURNING id, (SELECT count(*) FROM rc_ch WHERE pid < 10)", rows: []string{"11|3", "12|3"}},
		{sql: "DELETE FROM rc_pa RETURNING id, (SELECT count(*) FROM rc_ch)", rows: []string{"11|3", "12|3"}},
		{sql: "SELECT count(*) FROM rc_ch", rows: []string{"0"}},
	})
}
