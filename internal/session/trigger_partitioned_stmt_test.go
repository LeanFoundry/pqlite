package session

import "testing"

// A statement trigger of a partitioned table fires for the INSERT, UPDATE, DELETE and TRUNCATE of the table, and is not cloned into
// the partitions; a row trigger of a partitioned table, which PostgreSQL clones into them, is 0A000.
func TestTriggerStatementOnPartitioned(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tsp (a int, b int) PARTITION BY LIST (a);
		CREATE TABLE tsp1 PARTITION OF tsp FOR VALUES IN (1, 2);
		CREATE TABLE tsp2 PARTITION OF tsp DEFAULT;
		CREATE TABLE tsp_log (n serial, line text);
		CREATE FUNCTION tsp_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO tsp_log (line) VALUES (TG_TABLE_NAME || ' ' || TG_WHEN || ' ' || TG_OP || ' ' || TG_LEVEL); RETURN NULL; END $$;
		CREATE TRIGGER tsp_b BEFORE INSERT OR UPDATE OR DELETE ON tsp FOR EACH STATEMENT EXECUTE FUNCTION tsp_fn();
		CREATE TRIGGER tsp_a AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON tsp FOR EACH STATEMENT EXECUTE FUNCTION tsp_fn()`)
	_, err := run(s, `CREATE TRIGGER tsp_r AFTER INSERT ON tsp FOR EACH ROW EXECUTE FUNCTION tsp_fn()`)
	wantErr(t, err, "0A000", "row triggers on partitioned tables are not supported in pqlite yet")
	mustRun(t, s, `INSERT INTO tsp VALUES (1, 1), (5, 5)`)
	mustRun(t, s, `UPDATE tsp SET b = 2`)
	mustRun(t, s, `UPDATE tsp SET a = 6 WHERE a = 1`)
	mustRun(t, s, `DELETE FROM tsp WHERE a = 5`)
	mustRun(t, s, `TRUNCATE tsp`)
	var got []string
	for _, r := range rowsText(t, s, `SELECT line FROM tsp_log ORDER BY n`) {
		got = append(got, r[0])
	}
	want := []string{
		"tsp BEFORE INSERT STATEMENT", "tsp AFTER INSERT STATEMENT",
		"tsp BEFORE UPDATE STATEMENT", "tsp AFTER UPDATE STATEMENT",
		"tsp BEFORE UPDATE STATEMENT", "tsp AFTER UPDATE STATEMENT",
		"tsp BEFORE DELETE STATEMENT", "tsp AFTER DELETE STATEMENT",
		"tsp AFTER TRUNCATE STATEMENT",
	}
	if len(got) != len(want) {
		t.Fatalf("log %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("log %v, want %v", got, want)
		}
	}
	assertRows(t, rowsText(t, s, `SELECT tgrelid::regclass, tgname FROM pg_trigger WHERE NOT tgisinternal ORDER BY tgname`), [][]string{{"tsp", "tsp_a"}, {"tsp", "tsp_b"}})
}
