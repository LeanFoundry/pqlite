package session

import "testing"

// TestHashText: hashtext and hashtextextended answer as PostgreSQL 18.7 does, and take the advisory lock calls
// that Zitadel makes with them.
func TestHashText(t *testing.T) {
	s := open(t, nil)
	wantOne(t, s, "SELECT hashtext('eventstore.events2'), hashtext(''), hashtextextended('abc', 0), hashtextextended('abc', 7)",
		"-1794709255|-1477818771|-6747756470228489321|1967049030278966041")
	wantOne(t, s, "SELECT pg_typeof(hashtext('a')), pg_typeof(hashtextextended('a', 0)), hashtext(NULL) IS NULL", "integer|bigint|t")
	mustRun(t, s, "CREATE SCHEMA eventstore")
	mustRun(t, s, "CREATE TABLE eventstore.events2 (a int)")
	mustRun(t, s, "BEGIN")
	if err := parse(s, "", "SELECT pg_try_advisory_xact_lock(hashtext($1), hashtext($2))"); err != nil {
		t.Fatal(err)
	}
	mustBind(t, s, "", "", "projections", "users")
	if got := mustExec(t, s, "").sets[0].rows[0][0]; got != "t" {
		t.Errorf("pg_try_advisory_xact_lock = %q, want t", got)
	}
	if err := parse(s, "", "SELECT pg_advisory_xact_lock_shared('eventstore.events2'::REGCLASS::OID::INTEGER, hashtext($1))"); err != nil {
		t.Fatal(err)
	}
	mustBind(t, s, "", "", "instance")
	if c := mustExec(t, s, ""); len(c.sets[0].rows) != 1 {
		t.Errorf("pg_advisory_xact_lock_shared returned %d rows, want 1", len(c.sets[0].rows))
	}
	mustSync(t, s)
	mustRun(t, s, "COMMIT")
}
