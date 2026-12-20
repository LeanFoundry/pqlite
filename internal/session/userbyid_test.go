package session

import "testing"

// TestPgGetUserByID: pg_get_userbyid names a role, and a role that is not there "unknown (OID=n)", as PostgreSQL 18.7
// prints. The pg_tables probe of Zitadel needs system_views.sql, so it is in tests/golden/catalog/pg_get_userbyid.sql.
func TestPgGetUserByID(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, want string }{
		{"SELECT pg_get_userbyid(10)", "postgres"},
		{"SELECT pg_get_userbyid(3373)", "pg_monitor"},
		{"SELECT pg_get_userbyid(99999)", "unknown (OID=99999)"},
		{"SELECT pg_get_userbyid(0)", "unknown (OID=0)"},
		{"SELECT pg_get_userbyid(-1)", "unknown (OID=4294967295)"},
		{"SELECT pg_get_userbyid(4294967295::oid)", "unknown (OID=4294967295)"},
		{"SELECT pg_typeof(pg_get_userbyid(10))", "name"},
		{"SELECT pg_get_userbyid(NULL) IS NULL", "t"},
		{"SELECT pg_get_userbyid(r.oid) FROM pg_authid r WHERE r.rolname = 'postgres'", "postgres"},
		{"SELECT pg_get_userbyid(relowner) FROM pg_class WHERE relname = 'pg_class'", "postgres"},
	} {
		wantOne(t, s, c.sql, c.want)
	}
}
