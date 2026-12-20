//go:build !pqlite_regress

package session

import "testing"

// The test-only functions exist only in a build with the pqlite_regress tag: elsewhere they are
// unknown names, as in PostgreSQL.
func TestTestFunctionsAreNotInTheNormalBuild(t *testing.T) {
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT pqlite_test_read(1)", "42883", "function pqlite_test_read(integer) does not exist"},
		{"SELECT pqlite_test_write(1)", "42883", "function pqlite_test_write(integer) does not exist"},
		{"SELECT pqlite_test_alloc(1)", "42883", "function pqlite_test_alloc(integer) does not exist"},
		{"SELECT session, started_us, ended_us FROM pqlite_test_writes", "42P01", `relation "pqlite_test_writes" does not exist`},
	} {
		_, err := run(open(t, nil), c.sql)
		wantErr(t, err, c.code, c.msg)
	}
	if Dispatch == nil {
		t.Error("Dispatch is nil: the pgi and pgv callbacks of production need it")
	}
}
