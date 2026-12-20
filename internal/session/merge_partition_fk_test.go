package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The foreign keys of a partition are those of its table: a MERGE into a partition that a key references or that has a key
// tests them as the same statement of the table does, with the same error as an UPDATE or DELETE of the partition, and refuses
// a sub-select of a table that the cascades of its keys change.
func TestMergePartitionForeignKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE fk_p (a integer PRIMARY KEY, b integer) PARTITION BY LIST (a);
		CREATE TABLE fk_p1 PARTITION OF fk_p FOR VALUES IN (1, 2);
		CREATE TABLE fk_p2 PARTITION OF fk_p FOR VALUES IN (3, 4);
		CREATE TABLE fk_c (a integer REFERENCES fk_p ON DELETE CASCADE);
		CREATE TABLE fk_c2 (a integer REFERENCES fk_p);
		CREATE TABLE fk_q (a integer, f integer REFERENCES fk_p (a)) PARTITION BY LIST (a);
		CREATE TABLE fk_q1 PARTITION OF fk_q FOR VALUES IN (1, 2, 3);
		INSERT INTO fk_p VALUES (1, 10), (2, 20), (3, 30);
		INSERT INTO fk_c VALUES (1), (1), (2);
		INSERT INTO fk_c2 VALUES (3);
		INSERT INTO fk_q VALUES (1, 1)`)
	mustRun(t, s, `CREATE TABLE mp_x (a integer); INSERT INTO mp_x VALUES (1), (2), (3)`)
	for _, target := range []string{"fk_p", "fk_p1"} {
		_, err := run(s, `MERGE INTO `+target+` t USING mp_x s ON t.a = s.a WHEN MATCHED AND s.a = 1 THEN DELETE WHEN MATCHED THEN UPDATE SET b = (SELECT count(*) FROM fk_c)`)
		wantErr(t, err, pgerr.FeatureNotSupported, "a sub-select of a table that a foreign key of the target changes in a MERGE action is not supported in pqlite yet")
	}
	sameError := func(merge, plain string) {
		t.Helper()
		_, err := run(s, plain)
		want := errOf(t, err)
		_, err = run(s, merge)
		got := errOf(t, err)
		if got.Code != want.Code || got.Message != want.Message || got.Detail != want.Detail {
			t.Errorf("%s\n got %s %q %q\nwant %s %q %q", merge, got.Code, got.Message, got.Detail, want.Code, want.Message, want.Detail)
		}
	}
	sameError(`MERGE INTO fk_p2 t USING mp_x s ON t.a = s.a WHEN MATCHED THEN DELETE`, `DELETE FROM fk_p2 WHERE a = 3`)
	sameError(`MERGE INTO fk_q1 t USING mp_x s ON t.a = s.a WHEN MATCHED THEN UPDATE SET f = 7`, `UPDATE fk_q1 SET f = 7`)
	sameError(`MERGE INTO fk_q1 t USING mp_x s ON t.a = s.a WHEN MATCHED THEN UPDATE SET f = 7`, `UPDATE fk_q SET f = 7`)
}
