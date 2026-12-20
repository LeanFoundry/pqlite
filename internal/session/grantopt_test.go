package session

import "testing"

// TestGrantOptionToPublic: WITH GRANT OPTION to PUBLIC is refused for each object that the statement reaches
// (merge_acl_with_grant, aclchk.c:207), after the checks of the object; PostgreSQL 18.7 gave these answers.
func TestGrantOptionToPublic(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE SCHEMA gp", "CREATE SCHEMA gpe", "CREATE TABLE gp.t (a int, b int)", "CREATE SEQUENCE gp.q",
		"CREATE FUNCTION gp.f() RETURNS int LANGUAGE sql AS 'select 1'")
	const msg = "grant options can only be granted to roles"
	for _, sql := range []string{
		"GRANT SELECT ON gp.t TO PUBLIC WITH GRANT OPTION",
		"GRANT SELECT (a) ON gp.t TO PUBLIC WITH GRANT OPTION",
		"GRANT SELECT ON gp.t TO postgres, PUBLIC WITH GRANT OPTION",
		"GRANT ALL ON gp.t TO PUBLIC WITH GRANT OPTION",
		"GRANT USAGE ON SEQUENCE gp.q TO PUBLIC WITH GRANT OPTION",
		"GRANT USAGE ON SCHEMA gp TO PUBLIC WITH GRANT OPTION",
		"GRANT CONNECT ON DATABASE postgres TO PUBLIC WITH GRANT OPTION",
		"GRANT EXECUTE ON FUNCTION gp.f() TO PUBLIC WITH GRANT OPTION",
		"GRANT SELECT ON ALL TABLES IN SCHEMA gp TO PUBLIC WITH GRANT OPTION",
		"GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA gp TO PUBLIC WITH GRANT OPTION",
	} {
		wantSQLErr(t, s, sql, "0LP01", msg)
	}
	// Nothing to reach in an empty schema; REVOKE and a named role are fine.
	for _, sql := range []string{
		"GRANT SELECT ON ALL TABLES IN SCHEMA gpe TO PUBLIC WITH GRANT OPTION",
		"GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA gpe TO PUBLIC WITH GRANT OPTION",
		"GRANT SELECT ON gp.t TO postgres WITH GRANT OPTION",
		"REVOKE GRANT OPTION FOR SELECT ON gp.t FROM PUBLIC",
		"REVOKE SELECT ON gp.t FROM PUBLIC",
	} {
		mustRun(t, s, sql)
	}
	// The other checks come first.
	wantSQLErr(t, s, "GRANT USAGE ON gp.t TO PUBLIC WITH GRANT OPTION", "0LP01", "invalid privilege type USAGE for table")
	wantSQLErr(t, s, "GRANT SELECT ON nosuch TO PUBLIC WITH GRANT OPTION", "42P01", `relation "nosuch" does not exist`)
}

// TestGrantOptionToPublicBeforeColumns: the privileges of the relation are merged into its ACL, where the grant
// option to PUBLIC is refused, before the column privileges are expanded and a missing column is found.
func TestGrantOptionToPublicBeforeColumns(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE gpc (a int, b int)")
	wantSQLErr(t, s, "GRANT SELECT, UPDATE (nope) ON gpc TO PUBLIC WITH GRANT OPTION", "0LP01", "grant options can only be granted to roles")
	wantSQLErr(t, s, "GRANT UPDATE (nope) ON gpc TO PUBLIC WITH GRANT OPTION", "42703", `column "nope" of relation "gpc" does not exist`)
	wantSQLErr(t, s, "GRANT UPDATE (a) ON gpc TO PUBLIC WITH GRANT OPTION", "0LP01", "grant options can only be granted to roles")
}
