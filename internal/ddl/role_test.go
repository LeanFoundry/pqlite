package ddl

import (
	"fmt"
	"strings"
	"testing"
)

// roleRow is the pg_authid row of a role, by name, as "super inherit createrole createdb login replication bypassrls
// connlimit".
func (e *env) roleRow(name string) string {
	e.t.Helper()
	r := e.rows(`SELECT rolsuper, rolinherit, rolcreaterole, rolcreatedb, rolcanlogin, rolreplication, rolbypassrls, rolconnlimit, rolpassword IS NULL
		FROM pg_authid WHERE rolname = ?`, name)
	if len(r) != 1 {
		return ""
	}
	// SQLite stores booleans as 0 and 1.
	for i, v := range r[0] {
		if i != 7 {
			r[0][i] = map[string]string{"0": "false", "1": "true"}[v]
		}
	}
	return strings.Join(r[0], " ")
}

// members is the pg_auth_members rows of a role as "role>member/grantor adm inh set", by role name, sorted.
func (e *env) members() string {
	e.t.Helper()
	var out []string
	for _, r := range e.rows(`SELECT r.rolname, m.rolname, g.rolname, a.admin_option, a.inherit_option, a.set_option
		FROM pg_auth_members a JOIN pg_authid r ON r.oid = a.roleid JOIN pg_authid m ON m.oid = a.member JOIN pg_authid g ON g.oid = a.grantor
		WHERE r.rolname NOT LIKE 'pg\_%' ESCAPE '\' AND r.rolname NOT IN ('postgres') ORDER BY 1, 2, 3`) {
		b := map[string]string{"0": "false", "1": "true"}
		out = append(out, fmt.Sprintf("%s>%s/%s %s %s %s", r[0], r[1], r[2], b[r[3]], b[r[4]], b[r[5]]))
	}
	return strings.Join(out, ";")
}

// wantRoleErr runs a statement that must fail with the DETAIL and HINT, and is rolled back.
func (e *env) wantRoleErr(sql, code, msg, at, detail, hint string) {
	e.t.Helper()
	e.settle()
	pe := e.wantExec(sql, code, msg, at)
	if pe.Detail != detail || pe.Hint != hint {
		e.t.Errorf("%s:\n DETAIL %q, want %q\n HINT   %q, want %q", sql, pe.Detail, detail, pe.Hint, hint)
	}
	e.end("ROLLBACK")
	e.begin()
}

// TestRoleDDL: CREATE, ALTER, RENAME and DROP ROLE write pg_authid with the checks, SQLSTATEs and messages of user.c.
func TestRoleDDL(t *testing.T) {
	e := newEnv(t)
	e.settle()
	version := e.x.Tx.Version()

	// CreateRole: the defaults of ROLE, of USER and of GROUP, and the tag.
	if tag, err := e.exec(`CREATE ROLE ddl_r1`); err != nil || tag != "CREATE ROLE" {
		t.Fatalf("CREATE ROLE: %q, %v", tag, err)
	}
	if e.x.Tx.Version() == version {
		t.Error("the catalog version did not change")
	}
	if got := e.roleRow("ddl_r1"); got != "false true false false false false false -1 true" {
		t.Errorf("CREATE ROLE row %q", got)
	}
	if tag, err := e.exec(`CREATE USER ddl_u1`); err != nil || tag != "CREATE ROLE" {
		t.Fatalf("CREATE USER: %q, %v", tag, err)
	}
	if got := e.roleRow("ddl_u1"); got != "false true false false true false false -1 true" {
		t.Errorf("CREATE USER row %q", got)
	}
	if tag, err := e.exec(`CREATE GROUP ddl_g1`); err != nil || tag != "CREATE ROLE" {
		t.Fatalf("CREATE GROUP: %q, %v", tag, err)
	}
	if got := e.roleRow("ddl_g1"); got != "false true false false false false false -1 true" {
		t.Errorf("CREATE GROUP row %q", got)
	}
	e.run(`CREATE ROLE ddl_r2 SUPERUSER NOINHERIT CREATEROLE CREATEDB LOGIN REPLICATION BYPASSRLS CONNECTION LIMIT 5 PASSWORD 'secret'`)
	if got := e.roleRow("ddl_r2"); got != "true false true true true true true 5 true" {
		t.Errorf("row %q: the password is not stored", got)
	}
	e.run(`CREATE USER ddl_u2 NOLOGIN`)
	if got := e.roleRow("ddl_u2"); !strings.Contains(got, "false true false false false") {
		t.Errorf("row %q", got)
	}
	e.run(`CREATE ROLE ddl_r3 VALID UNTIL '2030-01-02 03:04:05+00'`)
	validUntil := e.scalar(`SELECT rolvaliduntil FROM pg_authid WHERE rolname = 'ddl_r3'`)
	if validUntil == "" || validUntil == "<nil>" {
		t.Errorf("rolvaliduntil %q", validUntil)
	}
	a := e.scalar(`SELECT oid FROM pg_authid WHERE rolname = 'ddl_r1'`)
	if a == "" || a == "10" {
		t.Errorf("OID %q", a)
	}
	if len(e.notices) != 0 {
		t.Fatalf("notices %v", e.notices)
	}

	// SYSID and an empty password are NOTICEs.
	e.run(`CREATE ROLE ddl_r4 SYSID 7 PASSWORD ''`)
	e.wantNotices(`CREATE ROLE ddl_r4`, "SYSID can no longer be specified", "empty string is not a valid password, clearing password")
	e.run(`CREATE ROLE ddl_r5 PASSWORD NULL`)
	e.wantNotices(`CREATE ROLE ddl_r5`)

	// The errors of CreateRole, in the order of user.c.
	e.wantRoleErr(`CREATE ROLE ddl_r1`, "42710", `role "ddl_r1" already exists`, "", "", "")
	e.wantRoleErr(`CREATE ROLE pg_ddl`, "42939", `role name "pg_ddl" is reserved`, "", `Role names starting with "pg_" are reserved.`, "")
	e.wantRoleErr(`CREATE ROLE pg_ddl CONNECTION LIMIT -2`, "22023", `invalid connection limit: -2`, "", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x CONNECTION LIMIT -2`, "22023", `invalid connection limit: -2`, "", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x CREATEDB NOCREATEDB`, "42601", `conflicting or redundant options`, "NOCREATEDB", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x LOGIN NOLOGIN`, "42601", `conflicting or redundant options`, "NOLOGIN", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x VALID UNTIL 'nonsense'`, "22007", `invalid input syntax for type timestamp with time zone: "nonsense"`, "", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x IN ROLE ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x ROLE ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x IN ROLE pg_database_owner`, "0A000", `role "pg_database_owner" cannot have explicit members`, "", "", "")
	e.wantRoleErr(`CREATE ROLE ddl_x ROLE pg_database_owner`, "0A000", `role "pg_database_owner" cannot be a member of any role`, "", "", "")
	if e.roleRow("ddl_x") != "" {
		t.Error("a failed CREATE ROLE left the row")
	}

	// IN ROLE, ROLE and ADMIN make memberships, granted by the bootstrap superuser.
	e.run(`CREATE ROLE ddl_m1 IN ROLE ddl_r1, ddl_r3 ROLE ddl_u1 ADMIN ddl_u2`)
	if got := e.members(); got != "ddl_m1>ddl_u1/postgres false true true;ddl_m1>ddl_u2/postgres true true true;ddl_r1>ddl_m1/postgres false true true;ddl_r3>ddl_m1/postgres false true true" {
		t.Errorf("members %q", got)
	}
	// ddl_r2 has NOINHERIT: its memberships get INHERIT false.
	e.run(`GRANT ddl_r1 TO ddl_r2`)
	if got := e.members(); !strings.Contains(got, "ddl_r1>ddl_r2/postgres false false true") {
		t.Errorf("members %q", got)
	}
	e.run(`REVOKE ddl_r1 FROM ddl_r2`)

	// AlterRole: only the options that are given change; the tag.
	if tag, err := e.exec(`ALTER ROLE ddl_r1 WITH CREATEDB CONNECTION LIMIT 3 NOINHERIT`); err != nil || tag != "ALTER ROLE" {
		t.Fatalf("ALTER ROLE: %q, %v", tag, err)
	}
	if got := e.roleRow("ddl_r1"); got != "false false false true false false false 3 true" {
		t.Errorf("ALTER ROLE row %q", got)
	}
	for _, sql := range []string{`ALTER USER ddl_r1 LOGIN`, `ALTER USER ddl_r1 NOLOGIN`} {
		if tag, err := e.exec(sql); err != nil || tag != "ALTER ROLE" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
	}
	e.run(`ALTER ROLE ddl_r3 VALID UNTIL 'infinity'`)
	if got := e.scalar(`SELECT rolvaliduntil FROM pg_authid WHERE rolname = 'ddl_r3'`); got == validUntil || got == "<nil>" {
		t.Errorf("rolvaliduntil %q after VALID UNTIL 'infinity', before %q", got, validUntil)
	}
	e.run(`ALTER ROLE ddl_r2 PASSWORD ''`)
	e.wantNotices(`ALTER ROLE`, "empty string is not a valid password, clearing password")
	e.run(`ALTER ROLE CURRENT_USER BYPASSRLS`)
	if got := e.roleRow("postgres"); !strings.Contains(got, " true -1") {
		t.Errorf("postgres %q", got)
	}
	e.run(`ALTER ROLE postgres NOBYPASSRLS`)

	e.wantRoleErr(`ALTER ROLE ddl_nosuch LOGIN`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`ALTER ROLE pg_monitor LOGIN`, "42939", `role name "pg_monitor" is reserved`, "", `Cannot alter reserved roles.`, "")
	e.wantRoleErr(`ALTER ROLE ddl_r1 CONNECTION LIMIT -5`, "22023", `invalid connection limit: -5`, "", "", "")
	e.wantRoleErr(`ALTER ROLE ddl_r1 LOGIN NOLOGIN`, "42601", `conflicting or redundant options`, "NOLOGIN", "", "")
	e.wantRoleErr(`ALTER ROLE postgres NOSUPERUSER`, "0A000", `permission denied to alter role`, "", "The bootstrap superuser must have the SUPERUSER attribute.", "")
	e.wantRoleErr(`ALTER GROUP ddl_g1 ADD USER ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")

	// ALTER GROUP ... ADD USER and DROP USER.
	e.run(`ALTER GROUP ddl_g1 ADD USER ddl_u1, ddl_u2`)
	if got := e.members(); !strings.Contains(got, "ddl_g1>ddl_u1/postgres false true true;ddl_g1>ddl_u2/postgres false true true") {
		t.Errorf("members %q", got)
	}
	e.run(`ALTER GROUP ddl_g1 ADD USER ddl_u1`)
	e.wantNotices(`ADD USER`, `role "ddl_u1" has already been granted membership in role "ddl_g1" by role "postgres"`)
	e.run(`ALTER GROUP ddl_g1 DROP USER ddl_u1`)
	if got := e.members(); strings.Contains(got, "ddl_g1>ddl_u1") || !strings.Contains(got, "ddl_g1>ddl_u2") {
		t.Errorf("members %q", got)
	}
	if _, err := e.exec(`ALTER GROUP ddl_g1 DROP USER ddl_u1`); err != nil {
		t.Fatal(err)
	}
	if n := e.notices; len(n) != 1 || n[0].Severity != "WARNING" || n[0].Code != "01000" || n[0].Message != `role "ddl_u1" has not been granted membership in role "ddl_g1" by role "postgres"` {
		t.Errorf("notices %+v", n)
	}
	e.notices = nil
	e.wantRoleErr(`ALTER GROUP ddl_g1 ADD USER ddl_g1`, "0LP01", `role "ddl_g1" is a member of role "ddl_g1"`, "", "", "")

	// RenameRole: the OID stays, and the memberships follow.
	oid := e.scalar(`SELECT oid FROM pg_authid WHERE rolname = 'ddl_g1'`)
	if tag, err := e.exec(`ALTER ROLE ddl_g1 RENAME TO ddl_g2`); err != nil || tag != "ALTER ROLE" {
		t.Fatalf("RENAME: %q, %v", tag, err)
	}
	if got := e.scalar(`SELECT oid FROM pg_authid WHERE rolname = 'ddl_g2'`); got != oid || e.roleRow("ddl_g1") != "" {
		t.Errorf("RENAME: OID %q, old row %q", got, e.roleRow("ddl_g1"))
	}
	if got := e.members(); !strings.Contains(got, "ddl_g2>ddl_u2") {
		t.Errorf("members %q", got)
	}
	e.run(`ALTER USER ddl_u1 RENAME TO ddl_u3`)
	e.run(`ALTER GROUP ddl_g2 RENAME TO ddl_g1`)
	e.wantRoleErr(`ALTER ROLE ddl_nosuch RENAME TO ddl_x`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`ALTER ROLE postgres RENAME TO ddl_x`, "0A000", `session user cannot be renamed`, "", "", "")
	e.wantRoleErr(`ALTER ROLE pg_monitor RENAME TO ddl_x`, "42939", `role name "pg_monitor" is reserved`, "", `Role names starting with "pg_" are reserved.`, "")
	e.wantRoleErr(`ALTER ROLE ddl_r1 RENAME TO pg_x`, "42939", `role name "pg_x" is reserved`, "", `Role names starting with "pg_" are reserved.`, "")
	e.wantRoleErr(`ALTER ROLE ddl_r1 RENAME TO ddl_r2`, "42710", `role "ddl_r2" already exists`, "", "", "")

	// GRANT and REVOKE of roles.
	e.run(`CREATE ROLE ddl_a`)
	e.run(`CREATE ROLE ddl_b`)
	e.run(`CREATE ROLE ddl_c`)
	if tag, err := e.exec(`GRANT ddl_a TO ddl_b`); err != nil || tag != "GRANT ROLE" {
		t.Fatalf("GRANT: %q, %v", tag, err)
	}
	if got := e.members(); !strings.Contains(got, "ddl_a>ddl_b/postgres false true true") {
		t.Errorf("members %q", got)
	}
	e.run(`GRANT ddl_a TO ddl_b`)
	e.wantNotices(`GRANT`, `role "ddl_b" has already been granted membership in role "ddl_a" by role "postgres"`)
	e.run(`GRANT ddl_a TO ddl_b WITH ADMIN OPTION, INHERIT FALSE, SET FALSE`)
	if got := e.members(); !strings.Contains(got, "ddl_a>ddl_b/postgres true false false") {
		t.Errorf("members %q", got)
	}
	e.run(`GRANT ddl_b, ddl_a TO ddl_c GRANTED BY postgres`)
	e.run(`GRANT ddl_a TO ddl_c, CURRENT_USER`)
	if got := e.members(); !strings.Contains(got, "ddl_a>postgres/postgres false") {
		t.Errorf("members %q", got)
	}
	e.wantRoleErr(`GRANT ddl_b TO ddl_a`, "0LP01", `role "ddl_b" is a member of role "ddl_a"`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a TO ddl_a`, "0LP01", `role "ddl_a" is a member of role "ddl_a"`, "", "", "")
	e.wantRoleErr(`GRANT ddl_nosuch TO ddl_a`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a TO ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a TO public`, "42704", `role "public" does not exist`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a TO ddl_b GRANTED BY ddl_c`, "0A000", `GRANTED BY a role other than the current user is not supported in pqlite yet`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a(c) TO ddl_b`, "0LP01", `column names cannot be included in GRANT/REVOKE ROLE`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a TO ddl_b WITH FOO TRUE`, "42601", `unrecognized role option "foo"`, "FOO", "", "")
	e.wantRoleErr(`GRANT pg_database_owner TO ddl_a`, "0A000", `role "pg_database_owner" cannot have explicit members`, "", "", "")
	e.wantRoleErr(`GRANT ddl_a TO pg_database_owner`, "0A000", `role "pg_database_owner" cannot be a member of any role`, "", "", "")

	// REVOKE: an option, the grant, and a grant that is not there.
	e.run(`REVOKE ADMIN OPTION FOR ddl_a FROM ddl_b`)
	e.run(`REVOKE INHERIT OPTION FOR ddl_a FROM ddl_b`)
	e.run(`REVOKE SET OPTION FOR ddl_a FROM ddl_b`)
	if got := e.members(); !strings.Contains(got, "ddl_a>ddl_b/postgres false false false") {
		t.Errorf("members %q", got)
	}
	if tag, err := e.exec(`REVOKE ddl_a FROM ddl_b`); err != nil || tag != "REVOKE ROLE" {
		t.Fatalf("REVOKE: %q, %v", tag, err)
	}
	if got := e.members(); strings.Contains(got, "ddl_a>ddl_b") {
		t.Errorf("members %q", got)
	}
	e.notices = nil
	if _, err := e.exec(`REVOKE ddl_a FROM ddl_b CASCADE`); err != nil {
		t.Fatal(err)
	}
	if n := e.notices; len(n) != 1 || n[0].Severity != "WARNING" || n[0].Message != `role "ddl_b" has not been granted membership in role "ddl_a" by role "postgres"` {
		t.Errorf("notices %+v", n)
	}
	e.notices = nil
	e.wantRoleErr(`REVOKE ddl_a FROM ddl_b GRANTED BY ddl_c`, "0A000", `GRANTED BY a role other than the current user is not supported in pqlite yet`, "", "", "")
	e.run(`REVOKE ddl_a, ddl_b FROM ddl_c, postgres`)
	e.notices = nil

	// DROP ROLE: the memberships of the role go with it, as the role and as the member.
	e.run(`GRANT ddl_a TO ddl_b`)
	e.run(`GRANT ddl_b TO ddl_c`)
	if tag, err := e.exec(`DROP ROLE ddl_b`); err != nil || tag != "DROP ROLE" {
		t.Fatalf("DROP ROLE: %q, %v", tag, err)
	}
	if got := e.members(); strings.Contains(got, "ddl_b") {
		t.Errorf("members %q", got)
	}
	if e.roleRow("ddl_b") != "" {
		t.Error("DROP ROLE left the row")
	}
	e.run(`DROP ROLE IF EXISTS ddl_nosuch, ddl_a`)
	e.wantNotices(`DROP ROLE IF EXISTS`, `role "ddl_nosuch" does not exist, skipping`)
	e.wantRoleErr(`DROP ROLE ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`DROP ROLE ddl_c, ddl_nosuch`, "42704", `role "ddl_nosuch" does not exist`, "", "", "")
	e.wantRoleErr(`DROP ROLE postgres`, "55006", `current user cannot be dropped`, "", "", "")
	e.wantRoleErr(`DROP ROLE CURRENT_USER`, "22023", `cannot use special role specifier in DROP ROLE`, "", "", "")
	// public is a special specifier too, quoted or not, and with IF EXISTS: the parser reads the name as PUBLIC.
	for _, sql := range []string{`DROP ROLE public`, `DROP ROLE "public"`, `DROP ROLE IF EXISTS public`, `DROP ROLE ddl_c, public`} {
		e.wantRoleErr(sql, "22023", `cannot use special role specifier in DROP ROLE`, "", "", "")
	}
	e.wantRoleErr(`DROP ROLE pg_monitor`, "2BP01", `cannot drop role pg_monitor because it is required by the database system`, "", "", "")
	e.wantRoleErr(`DROP ROLE ddl_c, pg_monitor`, "2BP01", `cannot drop role pg_monitor because it is required by the database system`, "", "", "")
	if e.roleRow("ddl_c") == "" {
		t.Error("a failed DROP ROLE dropped a role")
	}

	// A role that owns objects cannot be dropped.
	e.run(`CREATE ROLE ddl_o`)
	e.run(`CREATE TABLE ddl_ot (a int)`)
	e.run(`CREATE SEQUENCE ddl_os`)
	e.run(`CREATE INDEX ddl_oi ON ddl_ot (a)`)
	e.run(`CREATE SCHEMA ddl_osc AUTHORIZATION ddl_o`)
	e.run(`ALTER TABLE ddl_ot OWNER TO ddl_o`)
	e.run(`ALTER SEQUENCE ddl_os OWNER TO ddl_o`)
	e.settle()
	pe := e.wantExec(`DROP ROLE ddl_o`, "2BP01", `role "ddl_o" cannot be dropped because some objects depend on it`, "")
	lines := strings.Split(pe.Detail, "\n")
	for _, want := range []string{"owner of table ddl_ot", "owner of sequence ddl_os", "owner of schema ddl_osc"} {
		found := false
		for _, l := range lines {
			found = found || l == want
		}
		if !found {
			t.Errorf("DETAIL %q lacks %q", pe.Detail, want)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "index") || strings.Contains(l, "type") || len(lines) != 3 {
			t.Errorf("DETAIL has a line %q that PostgreSQL has not", l)
		}
	}
	e.end("ROLLBACK")
	e.begin()
	e.run(`CREATE ROLE ddl_o2`)
	e.run(`CREATE TABLE ddl_ot2 (a int)`)
	e.run(`ALTER TABLE ddl_ot2 OWNER TO ddl_o2`)
	e.settle()
	pe = e.wantExec(`DROP ROLE ddl_o2`, "2BP01", `role "ddl_o2" cannot be dropped because some objects depend on it`, "")
	if pe.Detail != "owner of table ddl_ot2" {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.end("ROLLBACK")
	e.begin()
	e.run(`ALTER TABLE ddl_ot2 OWNER TO postgres`)
	e.run(`DROP ROLE ddl_o2`)

	// More than 100 objects: the first 100 and the count of the rest.
	e.run(`CREATE ROLE ddl_many`)
	for i := 0; i < 102; i++ {
		e.run(fmt.Sprintf(`CREATE SCHEMA ddl_many_%03d AUTHORIZATION ddl_many`, i))
	}
	e.settle()
	pe = e.wantExec(`DROP ROLE ddl_many`, "2BP01", `role "ddl_many" cannot be dropped because some objects depend on it`, "")
	lines = strings.Split(pe.Detail, "\n")
	if len(lines) != 101 || lines[100] != "and 2 other objects (see server log for list)" {
		t.Errorf("%d DETAIL lines, last %q", len(lines), lines[len(lines)-1])
	}
	e.end("ROLLBACK")
	e.begin()

	// A failed statement is rolled back with its rows: every wantRoleErr above left the roles as they were.
	if got := e.scalar(`SELECT count(*) FROM pg_authid WHERE rolname LIKE 'ddl\_many%' ESCAPE '\'`); got != "1" {
		t.Errorf("%s ddl_many roles", got)
	}
}
