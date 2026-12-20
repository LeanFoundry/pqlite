package session

import (
	"strings"
	"testing"
)

// TestAlterDomainDefault: SET DEFAULT stores the default of the domain and what it refers to, DROP DEFAULT and a NULL default clear them.
func TestAlterDomainDefault(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE FUNCTION ad_seven() RETURNS int LANGUAGE sql AS 'SELECT 7'")
	mustRun(t, s, "CREATE DOMAIN ad AS int")
	mustRun(t, s, "CREATE TABLE ad_t (a ad, b int)")
	for _, c := range []struct{ stmt, q, want string }{
		{"ALTER DOMAIN ad SET DEFAULT 7", "SELECT typdefault, typdefaultbin IS NULL FROM pg_type WHERE typname = 'ad'", "7|f"},
		{"INSERT INTO ad_t (b) VALUES (1)", "SELECT a FROM ad_t", "7"},
		{"ALTER DOMAIN ad SET DEFAULT ad_seven() + 1", "SELECT typdefault FROM pg_type WHERE typname = 'ad'", "(ad_seven() + 1)"},
		{"INSERT INTO ad_t (b) VALUES (2)", "SELECT a FROM ad_t WHERE b = 2", "8"},
		{"SELECT 1", "SELECT count(*) FROM pg_depend WHERE classid = 'pg_type'::regclass AND objid = 'ad'::regtype AND refclassid = 'pg_proc'::regclass", "1"},
		{"ALTER DOMAIN ad DROP DEFAULT", "SELECT typdefault, typdefaultbin IS NULL FROM pg_type WHERE typname = 'ad'", "<null>|t"},
		{"SELECT 1", "SELECT count(*) FROM pg_depend WHERE classid = 'pg_type'::regclass AND objid = 'ad'::regtype AND refclassid = 'pg_proc'::regclass", "0"},
		{"SELECT 1", "SELECT count(*) FROM pg_depend WHERE classid = 'pg_type'::regclass AND objid = 'ad'::regtype", "1"},
		{"INSERT INTO ad_t (b) VALUES (3)", "SELECT a FROM ad_t WHERE b = 3", "<null>"},
		{"ALTER DOMAIN ad SET DEFAULT 5", "SELECT typdefault FROM pg_type WHERE typname = 'ad'", "5"},
		{"ALTER DOMAIN ad SET DEFAULT NULL", "SELECT typdefault, typdefaultbin IS NULL FROM pg_type WHERE typname = 'ad'", "<null>|t"},
	} {
		mustRun(t, s, c.stmt)
		if got := strings.Join(rowsOf(t, s, c.q), ";"); got != c.want {
			t.Errorf("%s\n%s\n got  %s\n want %s", c.stmt, c.q, got, c.want)
		}
	}
	for _, c := range []struct{ sql, code, msg string }{
		{"ALTER DOMAIN ad SET DEFAULT 'x'", "22P02", `invalid input syntax for type integer: "x"`}, // no position: the statement text is not given to the analyzer
		{"ALTER DOMAIN ad SET DEFAULT value", "0A000", "cannot use column reference in DEFAULT expression"},
		{"ALTER DOMAIN nosuch SET DEFAULT 1", "42704", `type "nosuch" does not exist`},
		{"ALTER DOMAIN int4 SET DEFAULT 1", "42809", "integer is not a domain"},
		{"ALTER DOMAIN ad_t DROP DEFAULT", "42809", "ad_t is not a domain"},
	} {
		_, err := run(s, c.sql)
		if pe := wantErr(t, err, c.code, c.msg); pe.Position != 0 {
			t.Errorf("%s: position %d, want none", c.sql, pe.Position)
		}
	}
}

// TestAlterDomainNotNull: SET NOT NULL tests the values that exist, adds the NOT NULL constraint and sets typnotnull; DROP NOT NULL takes them away.
func TestAlterDomainNotNull(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN nn AS int")
	mustRun(t, s, "CREATE DOMAIN nn2 AS nn")
	mustRun(t, s, "CREATE TABLE nn_t (a nn, b nn2)")
	mustRun(t, s, "INSERT INTO nn_t VALUES (1, NULL)")
	_, err := run(s, "ALTER DOMAIN nn SET NOT NULL")
	pe := wantErr(t, err, "23502", `column "b" of table "nn_t" contains null values`)
	if pe.Table != "nn_t" || pe.Column != "b" || pe.Schema != "public" {
		t.Errorf("fields %q %q %q", pe.Schema, pe.Table, pe.Column)
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_constraint WHERE contypid = 'nn'::regtype"); got[0] != "0" {
		t.Errorf("the refused SET NOT NULL left %s constraints", got[0])
	}
	mustRun(t, s, "DELETE FROM nn_t")
	mustRun(t, s, "ALTER DOMAIN nn SET NOT NULL")
	mustRun(t, s, "ALTER DOMAIN nn SET NOT NULL")
	if got := strings.Join(rowsOf(t, s, "SELECT typnotnull FROM pg_type WHERE typname = 'nn'"), ";"); got != "t" {
		t.Errorf("typnotnull %s", got)
	}
	if got := strings.Join(rowsOf(t, s, "SELECT conname, contype, convalidated FROM pg_constraint WHERE contypid = 'nn'::regtype"), ";"); got != "nn_not_null|n|t" {
		t.Errorf("constraints %s", got)
	}
	_, err = run(s, "INSERT INTO nn_t VALUES (NULL, 1)")
	wantErr(t, err, "23502", "domain nn does not allow null values")
	_, err = run(s, "INSERT INTO nn_t VALUES (1, NULL)")
	wantErr(t, err, "23502", "domain nn2 does not allow null values")
	mustRun(t, s, "ALTER DOMAIN nn DROP NOT NULL")
	mustRun(t, s, "ALTER DOMAIN nn DROP NOT NULL")
	if got := strings.Join(rowsOf(t, s, "SELECT typnotnull, (SELECT count(*) FROM pg_constraint WHERE contypid = 'nn'::regtype) FROM pg_type WHERE typname = 'nn'"), ";"); got != "f|0" {
		t.Errorf("after DROP NOT NULL %s", got)
	}
	mustRun(t, s, "INSERT INTO nn_t VALUES (NULL, NULL)")
	_, err = run(s, "ALTER DOMAIN int4 SET NOT NULL")
	wantErr(t, err, "42809", "integer is not a domain")
}

// TestAlterDomainConstraint: ADD CONSTRAINT tests the values of the columns of the domain and of the domains over it, NOT VALID defers that
// to VALIDATE CONSTRAINT, DROP CONSTRAINT removes a constraint.
func TestAlterDomainConstraint(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN ac AS int")
	mustRun(t, s, "CREATE DOMAIN ac2 AS ac")
	mustRun(t, s, "CREATE TABLE ac_t (a ac, b ac2)")
	mustRun(t, s, "INSERT INTO ac_t VALUES (1, -5), (NULL, NULL)")
	_, err := run(s, "ALTER DOMAIN ac ADD CONSTRAINT ac_pos CHECK (VALUE > 0)")
	pe := wantErr(t, err, "23514", `column "b" of table "ac_t" contains values that violate the new constraint`)
	if pe.Table != "ac_t" || pe.Column != "b" {
		t.Errorf("fields %q %q", pe.Table, pe.Column)
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_constraint WHERE contypid = 'ac'::regtype"); got[0] != "0" {
		t.Errorf("the refused constraint stays")
	}
	mustRun(t, s, "ALTER DOMAIN ac ADD CONSTRAINT ac_pos CHECK (VALUE > 0) NOT VALID")
	if got := strings.Join(rowsOf(t, s, "SELECT conname, convalidated FROM pg_constraint WHERE contypid = 'ac'::regtype"), ";"); got != "ac_pos|f" {
		t.Errorf("constraints %s", got)
	}
	_, err = run(s, "INSERT INTO ac_t VALUES (-1, 1)")
	wantErr(t, err, "23514", `value for domain ac violates check constraint "ac_pos"`)
	_, err = run(s, "ALTER DOMAIN ac VALIDATE CONSTRAINT ac_pos")
	wantErr(t, err, "23514", `column "b" of table "ac_t" contains values that violate the new constraint`)
	mustRun(t, s, "UPDATE ac_t SET b = 5 WHERE b = -5")
	mustRun(t, s, "ALTER DOMAIN ac VALIDATE CONSTRAINT ac_pos")
	if got := strings.Join(rowsOf(t, s, "SELECT convalidated FROM pg_constraint WHERE conname = 'ac_pos'"), ";"); got != "t" {
		t.Errorf("convalidated %s", got)
	}
	mustRun(t, s, "ALTER DOMAIN ac ADD CHECK (VALUE < 100)")
	if got := strings.Join(rowsOf(t, s, "SELECT conname FROM pg_constraint WHERE contypid = 'ac'::regtype ORDER BY conname"), ";"); got != "ac_check;ac_pos" {
		t.Errorf("constraints %s", got)
	}
	_, err = run(s, "INSERT INTO ac_t VALUES (100, 1)")
	wantErr(t, err, "23514", `value for domain ac violates check constraint "ac_check"`)
	mustRun(t, s, "ALTER DOMAIN ac2 ADD CONSTRAINT ac2_even CHECK (VALUE % 2 = 0) NOT VALID")
	// A NOT NULL constraint checks the NULLs of the table and sets typnotnull, and DROP CONSTRAINT clears it.
	_, err = run(s, "ALTER DOMAIN ac ADD CONSTRAINT ac_nn NOT NULL")
	wantErr(t, err, "23502", `column "b" of table "ac_t" contains null values`)
	mustRun(t, s, "DELETE FROM ac_t WHERE a IS NULL")
	mustRun(t, s, "ALTER DOMAIN ac ADD CONSTRAINT ac_nn NOT NULL")
	if got := strings.Join(rowsOf(t, s, "SELECT typnotnull FROM pg_type WHERE typname = 'ac'"), ";"); got != "t" {
		t.Errorf("typnotnull %s", got)
	}
	mustRun(t, s, "ALTER DOMAIN ac DROP CONSTRAINT ac_nn")
	if got := strings.Join(rowsOf(t, s, "SELECT typnotnull FROM pg_type WHERE typname = 'ac'"), ";"); got != "f" {
		t.Errorf("typnotnull after DROP CONSTRAINT %s", got)
	}
	mustRun(t, s, "ALTER DOMAIN ac DROP CONSTRAINT ac_check")
	_, err = run(s, "ALTER DOMAIN ac DROP CONSTRAINT ac_check")
	wantErr(t, err, "42704", `constraint "ac_check" of domain "ac" does not exist`)
	c := mustRun(t, s, "ALTER DOMAIN ac DROP CONSTRAINT IF EXISTS ac_check")
	if len(c.notices) != 1 || c.notices[0].Message != `constraint "ac_check" of domain "ac" does not exist, skipping` {
		t.Errorf("notices %v", c.notices)
	}
	mustRun(t, s, "INSERT INTO ac_t VALUES (100, 2)")
	mustRun(t, s, "ALTER DOMAIN ac ADD CONSTRAINT ac_nn2 NOT NULL")
	_, err = run(s, "ALTER DOMAIN ac VALIDATE CONSTRAINT ac_nn2")
	wantErr(t, err, "42809", `constraint "ac_nn2" of domain "ac" is not a check constraint`)
	_, err = run(s, "ALTER DOMAIN ac VALIDATE CONSTRAINT nosuch")
	wantErr(t, err, "42704", `constraint "nosuch" of domain "ac" does not exist`)
	_, err = run(s, "ALTER DOMAIN ac ADD CONSTRAINT ac_pos CHECK (VALUE > 1)")
	wantErr(t, err, "42710", `constraint "ac_pos" for domain "ac" already exists`)
	_, err = run(s, "ALTER DOMAIN ac ADD CHECK (other > 1)")
	wantErr(t, err, "42703", `column "other" does not exist`)
	_, err = run(s, "ALTER DOMAIN ac ADD CHECK (VALUE > ac_t.a)")
	wantErr(t, err, "42P01", `missing FROM-clause entry for table "ac_t"`)
	_, err = run(s, "ALTER DOMAIN int4 ADD CHECK (VALUE > 1)")
	wantErr(t, err, "42809", "integer is not a domain")
	mustRun(t, s, "ALTER DOMAIN ac DROP CONSTRAINT ac_nn2")
	mustRun(t, s, "INSERT INTO ac_t VALUES (NULL, NULL)")
	_, err = run(s, "ALTER DOMAIN ac ADD CONSTRAINT ac_nn3 NOT NULL")
	wantErr(t, err, "23502", `column "b" of table "ac_t" contains null values`)
}

// TestAlterDomainRename: RENAME TO renames the domain and its array type, RENAME CONSTRAINT a constraint; SET SCHEMA moves the domain, its
// array type and its constraints.
func TestAlterDomainRename(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN ar AS int CONSTRAINT ar_pos CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE TABLE ar_t (a ar)")
	mustRun(t, s, "CREATE TABLE ar_other (b int)")
	mustRun(t, s, "ALTER DOMAIN ar RENAME TO ar2")
	if got := strings.Join(rowsOf(t, s, "SELECT typname FROM pg_type WHERE typname IN ('ar', '_ar', 'ar2', '_ar2') ORDER BY 1"), ";"); got != "_ar2;ar2" {
		t.Errorf("types %s", got)
	}
	if got := strings.Join(rowsOf(t, s, "SELECT format_type(atttypid, NULL) FROM pg_attribute WHERE attrelid = 'ar_t'::regclass AND attnum = 1"), ";"); got != "ar2" {
		t.Errorf("column type %s", got)
	}
	_, err := run(s, "INSERT INTO ar_t VALUES (0)")
	wantErr(t, err, "23514", `value for domain ar2 violates check constraint "ar_pos"`)
	_, err = run(s, "ALTER DOMAIN ar2 RENAME TO ar_t")
	wantErr(t, err, "42710", `type "ar_t" already exists`)
	_, err = run(s, "ALTER DOMAIN int4 RENAME TO x")
	wantErr(t, err, "42809", "integer is not a domain")
	_, err = run(s, "ALTER DOMAIN ar_t RENAME TO x")
	wantErr(t, err, "42809", "ar_t is not a domain")
	_, err = run(s, "ALTER DOMAIN nosuch RENAME TO x")
	wantErr(t, err, "42704", `type "nosuch" does not exist`)

	mustRun(t, s, "ALTER DOMAIN ar2 ADD CONSTRAINT ar_big CHECK (VALUE < 1000)")
	mustRun(t, s, "ALTER DOMAIN ar2 RENAME CONSTRAINT ar_pos TO ar_positive")
	if got := strings.Join(rowsOf(t, s, "SELECT conname FROM pg_constraint WHERE contypid = 'ar2'::regtype ORDER BY 1"), ";"); got != "ar_big;ar_positive" {
		t.Errorf("constraints %s", got)
	}
	_, err = run(s, "ALTER DOMAIN ar2 RENAME CONSTRAINT ar_positive TO ar_big")
	wantErr(t, err, "42710", "constraint \"ar_big\" for domain ar2 already exists")
	_, err = run(s, "ALTER DOMAIN ar2 RENAME CONSTRAINT nosuch TO x")
	wantErr(t, err, "42704", "constraint \"nosuch\" for domain ar2 does not exist")

	mustRun(t, s, "CREATE SCHEMA ar_s")
	mustRun(t, s, "ALTER DOMAIN ar2 SET SCHEMA ar_s")
	if got := strings.Join(rowsOf(t, s, "SELECT typname, typnamespace::regnamespace FROM pg_type WHERE typname IN ('ar2', '_ar2') ORDER BY 1"), ";"); got != "_ar2|ar_s;ar2|ar_s" {
		t.Errorf("types %s", got)
	}
	if got := strings.Join(rowsOf(t, s, "SELECT DISTINCT connamespace::regnamespace FROM pg_constraint WHERE contypid = 'ar_s.ar2'::regtype"), ";"); got != "ar_s" {
		t.Errorf("constraint schema %s", got)
	}
	if got := strings.Join(rowsOf(t, s, "SELECT count(*) FROM pg_depend d WHERE d.classid = 'pg_type'::regclass AND d.objid = 'ar_s.ar2'::regtype AND d.refclassid = 'pg_namespace'::regclass AND d.refobjid = 'ar_s'::regnamespace"), ";"); got != "1" {
		t.Errorf("schema dependency %s", got)
	}
	_, err = run(s, "INSERT INTO ar_t VALUES (-3)")
	wantErr(t, err, "23514", `value for domain ar_s.ar2 violates check constraint "ar_positive"`)
	mustRun(t, s, "CREATE DOMAIN ar2 AS text")
	_, err = run(s, "ALTER DOMAIN ar2 SET SCHEMA ar_s")
	wantErr(t, err, "42710", `type "ar2" already exists in schema "ar_s"`)
	mustRun(t, s, "DROP DOMAIN public.ar2")
	mustRun(t, s, "ALTER DOMAIN ar_s.ar2 SET SCHEMA public")
	if got := strings.Join(rowsOf(t, s, "SELECT count(*) FROM pg_depend WHERE classid = 'pg_type'::regclass AND objid = 'ar2'::regtype AND refclassid = 'pg_namespace'::regclass AND refobjid = 'public'::regnamespace"), ";"); got != "1" {
		t.Errorf("schema dependency of the domain moved back %s", got)
	}
	_, err = run(s, "ALTER DOMAIN ar_t SET SCHEMA ar_s")
	wantErr(t, err, "42809", "ar_t is not a domain")
	_, err = run(s, "ALTER DOMAIN ar2 OWNER TO CURRENT_USER")
	wantErr(t, err, "0A000", "ALTER DOMAIN ... OWNER TO is not supported in pqlite yet")
}

// TestAlterDomainPrepared: a statement prepared before ALTER DOMAIN ADD CONSTRAINT applies the constraint when it runs again.
func TestAlterDomainPrepared(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN ap AS int")
	mustRun(t, s, "CREATE TABLE ap_t (a ap)")
	mustRun(t, s, "PREPARE ap_ins(int) AS INSERT INTO ap_t VALUES ($1)")
	mustRun(t, s, "EXECUTE ap_ins(-1)")
	mustRun(t, s, "ALTER DOMAIN ap ADD CHECK (VALUE > 0) NOT VALID")
	_, err := run(s, "EXECUTE ap_ins(-2)")
	wantErr(t, err, "23514", `value for domain ap violates check constraint "ap_check"`)
	_, err = run(s, "ALTER DOMAIN ap VALIDATE CONSTRAINT ap_check")
	wantErr(t, err, "23514", `column "a" of table "ap_t" contains values that violate the new constraint`)
}
