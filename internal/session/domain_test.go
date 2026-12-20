package session

import (
	"strings"
	"testing"
)

// TestCreateDomainCatalog: CREATE DOMAIN writes the pg_type row of the domain with what it takes from the base type and
// what the statement gives it, its array type, and a pg_constraint row for each CHECK and for NOT NULL, named as
// PostgreSQL names them.
func TestCreateDomainCatalog(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dpos AS integer NOT NULL DEFAULT 5 CHECK (VALUE > 0) CONSTRAINT dpos_small CHECK (VALUE < 100)")
	mustRun(t, s, "CREATE DOMAIN dvc AS varchar(4)")
	mustRun(t, s, "CREATE DOMAIN dtop AS dpos")
	for _, c := range []struct{ q, want string }{
		{"SELECT typname, typtype, typbasetype::regtype, typtypmod, typndims, typnotnull, typdefault, typlen, typbyval, typcategory, typarray::regtype FROM pg_type WHERE typname = 'dpos'",
			"dpos|d|integer|-1|0|t|5|4|t|N|dpos[]"},
		{"SELECT typname, typtype, typbasetype::regtype, typtypmod, typnotnull, typdefault FROM pg_type WHERE typname = 'dvc'",
			"dvc|d|character varying|8|f|<null>"},
		{"SELECT typname, typtype, typcategory, typelem::regtype, typbasetype FROM pg_type WHERE typname = '_dpos'", "_dpos|b|A|dpos|0"},
		{"SELECT typname, typbasetype::regtype, typdefault FROM pg_type WHERE typname = 'dtop'", "dtop|dpos|5"},
		{"SELECT typinput::regproc, typoutput::regproc, typreceive::regproc, typsend::regproc FROM pg_type WHERE typname = 'dpos'",
			"domain_in|int4out|domain_recv|int4send"},
		{"SELECT conname, contype, conrelid, contypid::regtype, convalidated, connamespace::regnamespace, conbin IS NULL FROM pg_constraint WHERE contypid = 'dpos'::regtype ORDER BY conname",
			"dpos_check|c|0|dpos|t|public|f;dpos_not_null|n|0|dpos|t|public|t;dpos_small|c|0|dpos|t|public|f"},
		{"SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint WHERE contypid = 'dpos'::regtype ORDER BY conname",
			"dpos_check|CHECK ((VALUE > 0));dpos_not_null|NOT NULL;dpos_small|CHECK ((VALUE < 100))"},
		{"SELECT count(*) FROM pg_depend d JOIN pg_type t ON d.refobjid = t.oid WHERE d.classid = 'pg_type'::regclass AND d.objid = 'dtop'::regtype AND t.typname = 'dpos' AND d.deptype = 'n'", "1"},
		{"SELECT count(*) FROM pg_depend WHERE classid = 'pg_constraint'::regclass AND refobjid = 'dpos'::regtype AND deptype = 'a'", "3"},
	} {
		if got := strings.Join(rowsOf(t, s, c.q), ";"); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
}

// TestCreateDomainErrors: each refusal of DefineDomain, with its SQLSTATE and message.
func TestCreateDomainErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dup AS int")
	mustRun(t, s, "CREATE TYPE dcomp AS (a int)")
	for _, c := range []struct{ sql, code, msg string }{
		{"CREATE DOMAIN dup AS int", "42710", `type "dup" already exists`},
		{"CREATE DOMAIN d AS nosuch", "42704", `type "nosuch" does not exist`},
		{"CREATE DOMAIN d AS anyelement", "42804", `"anyelement" is not a valid base type for a domain`},
		{"CREATE DOMAIN d AS int COLLATE \"C\"", "42804", "collations are not supported by type integer"},
		{"CREATE DOMAIN d AS int DEFAULT 1 DEFAULT 2", "42601", "multiple default expressions"},
		{"CREATE DOMAIN d AS int NOT NULL NULL", "42601", "conflicting NULL/NOT NULL constraints"},
		{"CREATE DOMAIN d AS int NULL NOT NULL", "42601", "conflicting NULL/NOT NULL constraints"},
		{"CREATE DOMAIN d AS int NOT NULL NOT NULL", "42P17", "redundant NOT NULL constraint definition"},
		{"CREATE DOMAIN d AS int NOT NULL NO INHERIT", "42P17", "not-null constraints for domains cannot be marked NO INHERIT"},
		{"CREATE DOMAIN d AS int CHECK (VALUE > 0) NO INHERIT", "42P17", "check constraints for domains cannot be marked NO INHERIT"},
		{"CREATE DOMAIN d AS int UNIQUE", "42601", "unique constraints not possible for domains"},
		{"CREATE DOMAIN d AS int PRIMARY KEY", "42601", "primary key constraints not possible for domains"},
		{"CREATE DOMAIN d AS int REFERENCES dup", "42601", "foreign key constraints not possible for domains"},
		{"CREATE DOMAIN d AS int CHECK (VALUE > 0) DEFERRABLE", "0A000", "specifying constraint deferrability not supported for domains"},
		{"CREATE DOMAIN d AS int GENERATED ALWAYS AS IDENTITY", "0A000", "specifying GENERATED not supported for domains"},
		{"CREATE DOMAIN d AS int CONSTRAINT c CHECK (VALUE > 0) ENFORCED", "42P17", "specifying constraint enforceability not supported for domains"},
		{"CREATE DOMAIN d AS int CONSTRAINT c CHECK (VALUE > 0) CONSTRAINT c CHECK (VALUE < 9)", "42710", `constraint "c" for domain "d" already exists`},
		{"CREATE DOMAIN d AS int CHECK (other > 0)", "42703", `column "other" does not exist`},
		{"CREATE DOMAIN d AS int CHECK (VALUE)", "42804", "argument of CHECK must be type boolean, not type integer"},
		{"CREATE DOMAIN d AS int CHECK ((SELECT 1) > 0)", "0A000", "cannot use subquery in check constraint"},
		{"CREATE DOMAIN d AS int DEFAULT 'x'", "22P02", `invalid input syntax for type integer: "x"`},
		{"CREATE DOMAIN d AS int DEFAULT value", "0A000", "cannot use column reference in DEFAULT expression"},
		{"CREATE DOMAIN d AS dcomp", "0A000", "domains over composite types are not supported in pqlite yet"},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if c.sql == "CREATE DOMAIN d AS nosuch" && pe.Position != 20 {
			t.Errorf("position %d, want 20", pe.Position)
		}
		// The CHECK is analyzed with no statement text (domainAddCheckConstraint's parse state has none), so its errors have no position.
		if c.sql == "CREATE DOMAIN d AS int CHECK (other > 0)" && pe.Position != 0 {
			t.Errorf("%s: position %d, want none", c.sql, pe.Position)
		}
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_type WHERE typname IN ('d', '_d')"); got[0] != "0" {
		t.Errorf("a failed CREATE DOMAIN left %s types", got[0])
	}
}

// TestDropDomain: DROP DOMAIN removes the domain, its array type and its constraints, refuses one that others use, and
// says what it skips.
func TestDropDomain(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dd AS int CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN dd2 AS dd")
	mustRun(t, s, "CREATE TABLE dd_t (a int)")
	_, err := run(s, "DROP DOMAIN dd")
	pe := wantErr(t, err, "2BP01", "cannot drop type dd because other objects depend on it")
	if pe.Detail != "type dd2 depends on type dd" || pe.Hint != "Use DROP ... CASCADE to drop the dependent objects too." {
		t.Errorf("detail %q hint %q", pe.Detail, pe.Hint)
	}
	c := mustRun(t, s, "DROP DOMAIN dd CASCADE")
	if len(c.notices) != 1 || c.notices[0].Message != "drop cascades to type dd2" {
		t.Errorf("notices %v", c.notices)
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_type WHERE typname IN ('dd', '_dd', 'dd2', '_dd2')"); got[0] != "0" {
		t.Errorf("%s types left", got[0])
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_constraint WHERE contypid <> 0 AND conname LIKE 'dd%'"); got[0] != "0" {
		t.Errorf("%s constraints left", got[0])
	}
	c = mustRun(t, s, "DROP DOMAIN IF EXISTS dd")
	if len(c.notices) != 1 || c.notices[0].Message != `type "dd" does not exist, skipping` {
		t.Errorf("notices %v", c.notices)
	}
	_, err = run(s, "DROP DOMAIN dd")
	wantErr(t, err, "42704", `type "dd" does not exist`)
	_, err = run(s, "DROP DOMAIN dd_t")
	wantErr(t, err, "42809", `"dd_t" is not a domain`)
	_, err = run(s, "DROP DOMAIN int4")
	wantErr(t, err, "42809", `"int4" is not a domain`)
	mustRun(t, s, "CREATE DOMAIN d3 AS text")
	mustRun(t, s, "DROP TYPE d3")
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_type WHERE typname = 'd3'"); got[0] != "0" {
		t.Errorf("DROP TYPE left the domain")
	}
}

// TestCommentOnDomain: COMMENT ON DOMAIN and ON CONSTRAINT ... ON DOMAIN write pg_description, and the comment goes with the object.
func TestCommentOnDomain(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dc AS int CONSTRAINT dc_pos CHECK (VALUE > 0)")
	mustRun(t, s, "COMMENT ON DOMAIN dc IS 'a domain'")
	mustRun(t, s, "COMMENT ON CONSTRAINT dc_pos ON DOMAIN dc IS 'positive'")
	if got := rowsOf(t, s, "SELECT obj_description('dc'::regtype, 'pg_type')"); got[0] != "a domain" {
		t.Errorf("domain comment %v", got)
	}
	if got := rowsOf(t, s, "SELECT obj_description(oid, 'pg_constraint') FROM pg_constraint WHERE conname = 'dc_pos'"); got[0] != "positive" {
		t.Errorf("constraint comment %v", got)
	}
	_, err := run(s, "COMMENT ON CONSTRAINT nosuch ON DOMAIN dc IS 'x'")
	wantErr(t, err, "42704", `constraint "nosuch" for domain dc does not exist`)
	_, err = run(s, "COMMENT ON DOMAIN int4 IS 'x'")
	wantErr(t, err, "42809", `"int4" is not a domain`)
	mustRun(t, s, "DROP DOMAIN dc")
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_description WHERE description IN ('a domain', 'positive')"); got[0] != "0" {
		t.Errorf("%s comments left", got[0])
	}
}
