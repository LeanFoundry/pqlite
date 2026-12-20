package session

import "testing"

// A feature that pqlite lacks says so in the message, and a statement form that the code cannot name gets the name
// of its statement.
func TestUnsupportedMessagesNamePqlite(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE unc AS (a int)")
	mustRun(t, s, "CREATE TABLE un1 (a int, b int GENERATED ALWAYS AS (a + 1) STORED)")
	for _, c := range []struct{ sql, want string }{
		{"ALTER TABLE un1 ALTER COLUMN b SET EXPRESSION AS (a)", "this form of ALTER TABLE is not supported in pqlite yet"},
		{"SET TRANSACTION SNAPSHOT 'x'", "this form of SET is not supported in pqlite yet"},
		{"COMMIT AND CHAIN", "COMMIT AND CHAIN is not supported in pqlite yet"},
		{"ROLLBACK AND CHAIN", "ROLLBACK AND CHAIN is not supported in pqlite yet"},
		{"CREATE TABLE un2 AS SELECT un1 FROM un1", "this form of CREATE TABLE AS is not supported in pqlite yet"},
		{"CREATE MATERIALIZED VIEW un3 AS SELECT 1", "CREATE MATERIALIZED VIEW is not supported in pqlite yet"},
		{"ALTER TYPE unc RENAME ATTRIBUTE a TO z", "ALTER TYPE ... RENAME ATTRIBUTE is not supported in pqlite yet"},
		{"ALTER TYPE unc OWNER TO postgres", "ALTER TYPE ... OWNER TO is not supported in pqlite yet"},
		{"ALTER TYPE unc SET SCHEMA public", "ALTER TYPE ... SET SCHEMA is not supported in pqlite yet"},
		{"CREATE TABLE un2 AS EXECUTE nosuch", "this form of CREATE TABLE AS is not supported in pqlite yet"},
		{"REFRESH MATERIALIZED VIEW un3", "REFRESH MATERIALIZED VIEW is not supported in pqlite yet"},
		{"CREATE SERVER un5 FOREIGN DATA WRAPPER w", "CREATE SERVER is not supported in pqlite yet"},
		{"CREATE AGGREGATE un6(int) (sfunc = f, stype = int)", "CREATE AGGREGATE is not supported in pqlite yet"},
		{"CREATE LANGUAGE un7", "CREATE LANGUAGE is not supported in pqlite yet"},
		{"EXPLAIN SELECT 1", "EXPLAIN is not supported in pqlite yet"},
		{"ALTER ROLE unr SET work_mem = '1MB'", "ALTER ROLE SET is not supported in pqlite yet"},
		{"INSERT INTO pg_class (relname) VALUES ('x')", "a change to the system catalog pg_class is not supported in pqlite yet"},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error, want %q", c.sql, c.want)
			continue
		}
		if pe := errOf(t, err); pe.Code != "0A000" || pe.Message != c.want {
			t.Errorf("%s: error %s %q, want 0A000 %q", c.sql, pe.Code, pe.Message, c.want)
		}
	}
}
