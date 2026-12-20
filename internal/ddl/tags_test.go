package ddl

import "testing"

// CreateCommandTag (utility.c:2378) for the statements WP2.7 handles.
func TestCommandTags(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"CREATE SCHEMA s", "CREATE SCHEMA"},
		{"CREATE TABLE t (a int)", "CREATE TABLE"},
		{"CREATE VIEW v AS SELECT 1", "CREATE VIEW"},
		{"CREATE INDEX i ON t (a)", "CREATE INDEX"},
		{"CREATE SEQUENCE s", "CREATE SEQUENCE"},
		{"CREATE TABLESPACE ts LOCATION '/x'", "CREATE TABLESPACE"},
		{"DROP TABLE t", "DROP TABLE"},
		{"DROP VIEW v", "DROP VIEW"},
		{"DROP INDEX i", "DROP INDEX"},
		{"DROP SEQUENCE s", "DROP SEQUENCE"},
		{"DROP SCHEMA s", "DROP SCHEMA"},
		{"DROP MATERIALIZED VIEW m", "DROP MATERIALIZED VIEW"},
		{"DROP FOREIGN TABLE f", "DROP FOREIGN TABLE"},
		{"DROP TABLESPACE ts", "DROP TABLESPACE"},
		{"ALTER TABLE t ADD COLUMN b int", "ALTER TABLE"},
		{"ALTER INDEX i SET TABLESPACE ts", "ALTER INDEX"},
		{"ALTER SEQUENCE s RESTART", "ALTER SEQUENCE"},
		{"ALTER VIEW v ALTER COLUMN a SET DEFAULT 1", "ALTER VIEW"},
		{"ALTER TABLESPACE ts SET (random_page_cost = 1)", "ALTER TABLESPACE"},
		{"ALTER SCHEMA s RENAME TO u", "ALTER SCHEMA"},
		{"ALTER TABLE t RENAME TO u", "ALTER TABLE"},
		{"ALTER TABLE t RENAME COLUMN a TO b", "ALTER TABLE"},
		{"ALTER TABLE t RENAME CONSTRAINT a TO b", "ALTER TABLE"},
		{"ALTER INDEX i RENAME TO j", "ALTER INDEX"},
		{"ALTER SEQUENCE s RENAME TO r", "ALTER SEQUENCE"},
		{"ALTER VIEW v RENAME TO w", "ALTER VIEW"},
		{"ALTER VIEW v RENAME COLUMN a TO b", "ALTER VIEW"},
		{"ALTER TABLESPACE ts RENAME TO us", "ALTER TABLESPACE"},
		{"ALTER TABLE t SET SCHEMA s", "ALTER TABLE"},
		{"ALTER SEQUENCE q SET SCHEMA s", "ALTER SEQUENCE"},
		{"ALTER TABLE t OWNER TO postgres", "ALTER TABLE"},
		{"ALTER VIEW v OWNER TO postgres", "ALTER VIEW"},
		{"VACUUM", "VACUUM"},
		{"VACUUM t", "VACUUM"},
		{"ANALYZE t", "ANALYZE"},
		{"COMMENT ON TABLE t IS 'x'", "COMMENT"},
		{"DISCARD ALL", "DISCARD ALL"},
		{"DISCARD PLANS", "DISCARD PLANS"},
		{"DISCARD SEQUENCES", "DISCARD SEQUENCES"},
		{"DISCARD TEMP", "DISCARD TEMP"},
		{"DISCARD TEMPORARY", "DISCARD TEMP"},
	} {
		if got := CommandTag(parseOne(t, c.sql)); got != c.want {
			t.Errorf("%s: tag %q, want %q", c.sql, got, c.want)
		}
	}
}

func TestHandles(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want bool
	}{
		{"CREATE SCHEMA s", true},
		{"ALTER SCHEMA s RENAME TO u", true},
		{"ALTER TABLE t RENAME TO u", true},
		{"ALTER TYPE t RENAME TO u", true},
		{"ALTER COLLATION t RENAME TO u", false},
		{"CREATE TABLE t (a int)", true},
		{"CREATE TABLE t AS SELECT 1", false},
		{"CREATE INDEX i ON t (a)", true},
		{"DISCARD TEMP", true},
		{"SELECT 1", false},
	} {
		if got := Handles(parseOne(t, c.sql)); got != c.want {
			t.Errorf("Handles(%s) = %v, want %v", c.sql, got, c.want)
		}
	}
	e := newEnv(t)
	_, err := e.exec("CREATE TABLE t AS SELECT 1")
	wantErr(t, err, "0A000", "this form of the statement is not supported in pqlite yet")
}
