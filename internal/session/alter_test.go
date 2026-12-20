package session

import (
	"context"
	"testing"
)

// TestAlterAddColumnNextval: the volatile default of a new column, nextval of a sequence, is evaluated for each
// row of the table, in the order of the rows, and the session's currval is that of the last one. The rows
// are written through SQLite, as INSERT will.
func TestAlterAddColumnNextval(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE SEQUENCE ddl_an_s"},
		{sql: "CREATE TABLE ddl_an_t (a integer)"},
	})
	c, err := run(s, "SELECT oid FROM pg_class WHERE relname = 'ddl_an_t'")
	if err != nil || len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
		t.Fatalf("oid of the table: %v, %v", c.sets, err)
	}
	if _, err := s.write.Conn.Exec(context.Background(), "INSERT INTO t"+c.sets[0].rows[0][0]+" (c1) VALUES (10), (20), (30)"); err != nil {
		t.Fatal(err)
	}
	runSteps(t, s, []seqStep{
		{sql: "ALTER TABLE ddl_an_t ADD COLUMN d bigint DEFAULT nextval('ddl_an_s')"},
		{sql: "SELECT a, d FROM ddl_an_t ORDER BY a", rows: []string{"10|1", "20|2", "30|3"}},
		{sql: "SELECT currval('ddl_an_s')", rows: []string{"3"}},
		{sql: "ROLLBACK"},
	})
}

// ALTER COLUMN TYPE between int4, stored sign extended, and oid or a reg* type, stored unsigned, converts the stored
// value (a binary-coercible relabel is not the identity on the stored integer).
func TestAlterTypeInt4Oid(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ao_t (a int)"},
		{sql: "INSERT INTO ao_t VALUES (-1), (7)"},
		{sql: "ALTER TABLE ao_t ALTER a TYPE oid"},
		{sql: "SELECT a FROM ao_t ORDER BY a", rows: []string{"7", "4294967295"}},
		{sql: "ALTER TABLE ao_t ALTER a TYPE int"},
		{sql: "SELECT a FROM ao_t ORDER BY a", rows: []string{"-1", "7"}},
		{sql: "CREATE TABLE ao_u (a oid)"},
		{sql: "INSERT INTO ao_u VALUES (4294967295), (2147483648), (2147483647), (NULL)"},
		{sql: "ALTER TABLE ao_u ALTER a TYPE int"},
		{sql: "SELECT a FROM ao_u ORDER BY a", rows: []string{"-2147483648", "-1", "2147483647", "<null>"}},
		{sql: "CREATE TABLE ao_v (a oid)"},
		{sql: "INSERT INTO ao_v SELECT -1::int"},
		{sql: "SELECT a FROM ao_v", rows: []string{"4294967295"}},
		{sql: "SELECT (-1)::int::oid, 4294967295::oid::int, (a::int)::regclass::int FROM ao_v", rows: []string{"4294967295|-1|-1"}},
	})
}
