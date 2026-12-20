package session

import "testing"

// TestGrantRevoke: GRANT and REVOKE of privileges make the checks of PostgreSQL 18.7 (the messages below were
// recorded on it) and change nothing: the tag is GRANT or REVOKE and the ACL columns stay NULL.
func TestGrantRevoke(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE SCHEMA gs", "CREATE SCHEMA gs2", "CREATE TABLE gs.t (a int, b int)", "CREATE SEQUENCE gs.s",
		"CREATE VIEW gs.v AS SELECT 1 a", "CREATE INDEX gi ON gs.t (a)", "CREATE FUNCTION gs.f(int) RETURNS int LANGUAGE sql AS 'select 1'",
		"CREATE TEMP TABLE gtmp (a int)")

	// The statements of Zitadel, and the other forms of the same.
	for _, c := range []struct{ sql, tag string }{
		{`GRANT ALL ON ALL TABLES IN SCHEMA gs TO "postgres"`, "GRANT"},
		{`GRANT ALL ON DATABASE "postgres" TO "postgres"`, "GRANT"},
		{"GRANT SELECT ON gs.t, gs.v TO postgres, PUBLIC", "GRANT"},
		{"GRANT USAGE ON SEQUENCE gs.s TO postgres", "GRANT"},
		{"GRANT SELECT, USAGE ON gs.s TO postgres", "GRANT"},
		{"GRANT ALL ON gs.s TO postgres", "GRANT"},
		{"GRANT SELECT (a, b), UPDATE (a) ON gs.t TO postgres", "GRANT"},
		{"GRANT SELECT (ctid) ON gs.t TO postgres", "GRANT"},
		{"GRANT ALL (a) ON gs.t TO postgres", "GRANT"},
		{"GRANT ALL PRIVILEGES ON SCHEMA gs TO postgres", "GRANT"},
		{"GRANT CREATE, USAGE ON SCHEMA gs, gs2 TO postgres WITH GRANT OPTION", "GRANT"},
		{"GRANT CONNECT, CREATE, TEMP ON DATABASE postgres TO postgres", "GRANT"},
		{"GRANT EXECUTE ON FUNCTION gs.f(int) TO postgres", "GRANT"},
		{"GRANT EXECUTE ON FUNCTION gs.f TO postgres", "GRANT"},
		{"GRANT ALL ON ALL SEQUENCES IN SCHEMA gs TO postgres", "GRANT"},
		{"GRANT ALL ON ALL FUNCTIONS IN SCHEMA gs TO postgres", "GRANT"},
		{"GRANT SELECT ON ALL TABLES IN SCHEMA gs, gs2 TO postgres", "GRANT"},
		{"GRANT USAGE ON ALL TABLES IN SCHEMA gs2 TO postgres", "GRANT"},
		{"GRANT SELECT, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN ON gs.t TO postgres", "GRANT"},
		{"GRANT SELECT ON gs.t TO CURRENT_USER, SESSION_USER, CURRENT_ROLE, pg_monitor GRANTED BY postgres", "GRANT"},
		{"GRANT SELECT ON gtmp TO postgres", "GRANT"},
		{"GRANT SELECT ON pg_class TO postgres", "GRANT"},
		{"REVOKE ALL ON gs.t FROM postgres", "REVOKE"},
		{"REVOKE GRANT OPTION FOR SELECT ON gs.t FROM postgres CASCADE", "REVOKE"},
		{"REVOKE ALL ON ALL TABLES IN SCHEMA gs FROM PUBLIC", "REVOKE"},
		{"REVOKE ALL ON DATABASE postgres FROM postgres", "REVOKE"},
	} {
		c1 := mustRun(t, s, c.sql)
		if len(c1.tags) != 1 || c1.tags[0] != c.tag || len(c1.notices) != 0 {
			t.Errorf("%s: tags %v and %d notices, want %s and none", c.sql, c1.tags, len(c1.notices), c.tag)
		}
	}

	// A sequence under GRANT ON TABLE warns about the privileges it lacks, and gets the others.
	c := mustRun(t, s, "GRANT INSERT ON gs.s TO postgres")
	if len(c.notices) != 1 || c.notices[0].Severity != "WARNING" || c.notices[0].Code != "0LP01" ||
		c.notices[0].Message != `sequence "s" only supports USAGE, SELECT, and UPDATE privileges` {
		t.Errorf("GRANT INSERT ON a sequence gave %+v", c.notices)
	}

	// The ACL columns stay as they were.
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 't' AND relacl IS NOT NULL", "0")

	for _, c := range []struct{ sql, code, msg string }{
		{"GRANT ALL ON gs.t TO nosuch", "42704", `role "nosuch" does not exist`},
		{"GRANT SELECT ON gs.t TO postgres, nosuch", "42704", `role "nosuch" does not exist`},
		{"REVOKE SELECT ON gs.t FROM nosuch", "42704", `role "nosuch" does not exist`},
		{"GRANT SELECT ON gs.t TO postgres GRANTED BY nosuch", "42704", `role "nosuch" does not exist`},
		{"GRANT SELECT ON gs.t TO postgres GRANTED BY pg_monitor", "0A000", "grantor must be current user"},
		{`GRANT SELECT ON gs.t TO "Postgres"`, "42704", `role "Postgres" does not exist`},
		{"GRANT SELECT ON gs.nosuch TO postgres", "42P01", `relation "gs.nosuch" does not exist`},
		{"REVOKE SELECT ON gs.nosuch FROM postgres", "42P01", `relation "gs.nosuch" does not exist`},
		{"GRANT SELECT ON nosuch.t TO postgres", "3F000", `schema "nosuch" does not exist`},
		{"GRANT SELECT ON gs.nosuch TO nosuch", "42P01", `relation "gs.nosuch" does not exist`},
		{"GRANT USAGE ON SCHEMA nosuch TO postgres", "3F000", `schema "nosuch" does not exist`},
		{"GRANT ALL ON ALL TABLES IN SCHEMA nosuch TO postgres", "3F000", `schema "nosuch" does not exist`},
		{"REVOKE ALL ON SCHEMA nosuch FROM postgres", "3F000", `schema "nosuch" does not exist`},
		{"GRANT ALL ON DATABASE nosuch TO postgres", "3D000", `database "nosuch" does not exist`},
		{"GRANT EXECUTE ON FUNCTION gs.nosuch(int) TO postgres", "42883", "function gs.nosuch(integer) does not exist"},
		{"GRANT EXECUTE ON FUNCTION gs.f(text) TO postgres", "42883", "function gs.f(text) does not exist"},
		{"GRANT SELECT ON SEQUENCE gs.t TO postgres", "42809", `"t" is not a sequence`},
		{"GRANT SELECT ON gs.gi TO postgres", "42809", `"gi" is an index`},
		{"GRANT SELECT ON gi TO postgres", "42P01", `relation "gi" does not exist`},
		{"GRANT USAGE ON gs.t TO postgres", "0LP01", "invalid privilege type USAGE for table"},
		{"GRANT SELECT, USAGE ON gs.t TO postgres", "0LP01", "invalid privilege type USAGE for table"},
		{"GRANT USAGE ON ALL TABLES IN SCHEMA gs TO postgres", "0LP01", "invalid privilege type USAGE for table"},
		{"GRANT CREATE ON gs.t TO postgres", "0LP01", "invalid privilege type CREATE for relation"},
		{"GRANT INSERT ON SEQUENCE gs.s TO postgres", "0LP01", "invalid privilege type INSERT for sequence"},
		{"GRANT SELECT ON SCHEMA gs TO postgres", "0LP01", "invalid privilege type SELECT for schema"},
		{"GRANT SELECT ON DATABASE postgres TO postgres", "0LP01", "invalid privilege type SELECT for database"},
		{"GRANT ALTER SYSTEM ON DATABASE postgres TO postgres", "0LP01", "invalid privilege type ALTER SYSTEM for database"},
		{"GRANT SELECT ON FUNCTION gs.f(int) TO postgres", "0LP01", "invalid privilege type SELECT for function"},
		{"GRANT SELECT ON ALL FUNCTIONS IN SCHEMA gs2 TO postgres", "0LP01", "invalid privilege type SELECT for function"},
		{"GRANT DELETE (a) ON gs.t TO postgres", "0LP01", "invalid privilege type DELETE for column"},
		{"GRANT SELECT (zz) ON gs.t TO postgres", "42703", `column "zz" of relation "t" does not exist`},
		{"GRANT SELECT (a) ON SEQUENCE gs.s TO postgres", "0LP01", "column privileges are only valid for relations"},
		{"GRANT FROB ON gs.t TO postgres", "42601", `unrecognized privilege type "frob"`},
		{"GRANT FROB ON SCHEMA gs TO postgres", "42601", `unrecognized privilege type "frob"`},
		// The objects are looked up before the roles, and the roles before the privileges.
		{"GRANT FROB ON gs.nosuch TO nosuch", "42P01", `relation "gs.nosuch" does not exist`},
		{"GRANT FROB ON gs.t TO nosuch", "42704", `role "nosuch" does not exist`},
		// The kinds of object that pqlite does not have stay 0A000.
		{"GRANT ALL ON TABLESPACE pg_default TO postgres", "0A000", "this form of GRANT is not supported in pqlite yet"},
		{"GRANT USAGE ON LANGUAGE sql TO postgres", "0A000", "this form of GRANT is not supported in pqlite yet"},
		{"GRANT nosuch TO pg_monitor", "42704", `role "nosuch" does not exist`},
	} {
		wantSQLErr(t, s, c.sql, c.code, c.msg)
	}
}

// TestRoleMigration: the role statements of a migration script run, and the role is a row of pg_authid that cannot
// log in or be set.
func TestRoleMigration(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rmt (a int)", "CREATE ROLE rmapp LOGIN PASSWORD 'x'", "GRANT SELECT ON rmt TO rmapp", "GRANT rmapp TO postgres")
	wantOne(t, s, "SELECT count(*) FROM pg_authid WHERE rolname = 'rmapp' AND rolcanlogin", "1")
	wantOne(t, s, "SELECT count(*) FROM pg_auth_members m JOIN pg_authid r ON r.oid = m.roleid WHERE r.rolname = 'rmapp'", "1")
	wantSQLErr(t, s, "SET ROLE rmapp", "0A000", "SET ROLE to a role other than the session user is not supported in pqlite yet")
	runAll(t, s, "REVOKE rmapp FROM postgres", "DROP ROLE rmapp")
	wantOne(t, s, "SELECT count(*) FROM pg_authid WHERE rolname = 'rmapp'", "0")
}

// TestAlterDefaultPrivileges: ALTER DEFAULT PRIVILEGES makes the checks of PostgreSQL 18.7 (the messages below were
// recorded on it) and stores nothing: pg_default_acl stays empty, as pqlite has no privileges to apply.
func TestAlterDefaultPrivileges(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE SCHEMA ads", "CREATE ROLE adp_r")
	for _, sql := range []string{
		"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO PUBLIC",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA ads GRANT SELECT, INSERT ON TABLES TO adp_r",
		"ALTER DEFAULT PRIVILEGES FOR ROLE postgres IN SCHEMA ads, public GRANT ALL ON SEQUENCES TO adp_r WITH GRANT OPTION",
		"ALTER DEFAULT PRIVILEGES FOR USER adp_r REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC",
		"ALTER DEFAULT PRIVILEGES REVOKE ALL ON ROUTINES FROM adp_r CASCADE",
		"ALTER DEFAULT PRIVILEGES GRANT USAGE ON TYPES TO adp_r",
		"ALTER DEFAULT PRIVILEGES GRANT CREATE ON SCHEMAS TO adp_r",
		"ALTER DEFAULT PRIVILEGES GRANT SELECT ON LARGE OBJECTS TO adp_r",
		"ALTER DEFAULT PRIVILEGES REVOKE GRANT OPTION FOR SELECT ON TABLES FROM adp_r",
	} {
		c := mustRun(t, s, sql)
		if len(c.tags) != 1 || c.tags[0] != "ALTER DEFAULT PRIVILEGES" || len(c.notices) != 0 {
			t.Errorf("%s: tags %v and %d notices, want ALTER DEFAULT PRIVILEGES and none", sql, c.tags, len(c.notices))
		}
	}
	wantOne(t, s, "SELECT count(*) FROM pg_default_acl", "0")

	for _, c := range []struct{ sql, code, msg string }{
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO nosuch", "42704", `role "nosuch" does not exist`},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE nosuch GRANT SELECT ON TABLES TO adp_r", "42704", `role "nosuch" does not exist`},
		{"ALTER DEFAULT PRIVILEGES IN SCHEMA nosuch GRANT SELECT ON TABLES TO adp_r", "3F000", `schema "nosuch" does not exist`},
		{"ALTER DEFAULT PRIVILEGES GRANT USAGE ON TABLES TO adp_r", "0LP01", "invalid privilege type USAGE for relation"},
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TYPES TO adp_r", "0LP01", "invalid privilege type SELECT for type"},
		{"ALTER DEFAULT PRIVILEGES GRANT EXECUTE ON SEQUENCES TO adp_r", "0LP01", "invalid privilege type EXECUTE for sequence"},
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT (a) ON TABLES TO adp_r", "0LP01", "default privileges cannot be set for columns"},
		{"ALTER DEFAULT PRIVILEGES GRANT FROB ON TABLES TO adp_r", "42601", `unrecognized privilege type "frob"`},
		{"ALTER DEFAULT PRIVILEGES IN SCHEMA ads GRANT USAGE ON SCHEMAS TO adp_r", "0LP01", "cannot use IN SCHEMA clause when using GRANT/REVOKE ON SCHEMAS"},
		{"ALTER DEFAULT PRIVILEGES IN SCHEMA ads GRANT SELECT ON LARGE OBJECTS TO adp_r", "0LP01", "cannot use IN SCHEMA clause when using GRANT/REVOKE ON LARGE OBJECTS"},
		{"ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO PUBLIC WITH GRANT OPTION", "0LP01", "grant options can only be granted to roles"},
		{"ALTER DEFAULT PRIVILEGES IN SCHEMA ads IN SCHEMA ads GRANT SELECT ON TABLES TO adp_r", "42601", "conflicting or redundant options"},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE adp_r FOR ROLE adp_r GRANT SELECT ON TABLES TO adp_r", "42601", "conflicting or redundant options"},
		// The grantees are looked up before the privileges, and the privileges before the roles and schemas.
		{"ALTER DEFAULT PRIVILEGES GRANT FROB ON TABLES TO nosuch", "42704", `role "nosuch" does not exist`},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE nosuch IN SCHEMA nosuch GRANT FROB ON TABLES TO adp_r", "42601", `unrecognized privilege type "frob"`},
	} {
		wantSQLErr(t, s, c.sql, c.code, c.msg)
	}
	// A repeated option is reported at its IN or FOR.
	for _, c := range []struct {
		sql string
		pos int
	}{
		{"ALTER DEFAULT PRIVILEGES IN SCHEMA ads IN SCHEMA ads GRANT SELECT ON TABLES TO adp_r", 40},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE adp_r FOR ROLE adp_r GRANT SELECT ON TABLES TO adp_r", 41},
	} {
		_, err := run(s, c.sql)
		if pe := errOf(t, err); pe.Position != c.pos {
			t.Errorf("%s: position %d, want %d", c.sql, pe.Position, c.pos)
		}
	}
	// A role named in default privileges can be dropped: none are stored.
	mustRun(t, s, "DROP ROLE adp_r")
}
