package session

import "testing"

// OLD.tableoid and NEW.tableoid of MERGE ... RETURNING are the partition of the old row and of the new one, NULL for the side that
// the action has not (OLD of an INSERT, NEW of a DELETE), also for a table that is no partition tree.
func TestMergeReturningTableoid(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ot (a integer, b integer) PARTITION BY RANGE (a);
		CREATE TABLE ot1 PARTITION OF ot FOR VALUES FROM (0) TO (10) PARTITION BY LIST (b);
		CREATE TABLE ot1x PARTITION OF ot1 FOR VALUES IN (1);
		CREATE TABLE ot1y PARTITION OF ot1 FOR VALUES IN (2);
		CREATE TABLE ot2 PARTITION OF ot FOR VALUES FROM (10) TO (20);
		CREATE TABLE ot_plain (a integer, b integer);
		CREATE TABLE ot_s (x integer);
		INSERT INTO ot_s VALUES (1), (2), (3), (4);
		INSERT INTO ot VALUES (1, 1), (2, 1), (3, 1), (4, 1);
		INSERT INTO ot_plain VALUES (1, 1), (2, 1), (3, 1)`)
	const ret = ` RETURNING merge_action(), t.a, old.tableoid::regclass, new.tableoid::regclass, t.tableoid::regclass`
	got := rowsText(t, s, `MERGE INTO ot t USING ot_s s ON t.a = s.x
		WHEN MATCHED AND s.x = 1 THEN UPDATE SET a = 12
		WHEN MATCHED AND s.x = 2 THEN UPDATE SET b = 2
		WHEN MATCHED AND s.x = 3 THEN DELETE
		WHEN MATCHED THEN UPDATE SET a = a + 1
		WHEN NOT MATCHED THEN DO NOTHING`+ret)
	assertRows(t, got, [][]string{
		{"UPDATE", "12", "ot1x", "ot2", "ot2"},
		{"UPDATE", "2", "ot1x", "ot1y", "ot1y"},
		{"DELETE", "3", "ot1x", "<NULL>", "ot1x"},
		{"UPDATE", "5", "ot1x", "ot1x", "ot1x"},
	})
	got = rowsText(t, s, `MERGE INTO ot t USING (VALUES (7)) s(x) ON t.a = s.x WHEN NOT MATCHED THEN INSERT VALUES (s.x, 2)`+ret)
	assertRows(t, got, [][]string{{"INSERT", "7", "<NULL>", "ot1y", "ot1y"}})
	got = rowsText(t, s, `MERGE INTO ot_plain t USING ot_s s ON t.a = s.x
		WHEN MATCHED AND s.x = 3 THEN DELETE WHEN MATCHED THEN UPDATE SET b = 5
		WHEN NOT MATCHED THEN INSERT VALUES (s.x, 9)`+ret)
	assertRows(t, got, [][]string{
		{"UPDATE", "1", "ot_plain", "ot_plain", "ot_plain"}, {"UPDATE", "2", "ot_plain", "ot_plain", "ot_plain"},
		{"DELETE", "3", "ot_plain", "<NULL>", "ot_plain"}, {"INSERT", "4", "<NULL>", "ot_plain", "ot_plain"},
	})
}
