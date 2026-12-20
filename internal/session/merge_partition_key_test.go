package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A MERGE into a partition that is partitioned moves a row between its own partitions when an UPDATE action sets its key, as for a
// partitioned table; a key of the partitions above it that would make the row leave it is 23514.
func TestMergePartitionedPartitionKey(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ok (a integer, b integer) PARTITION BY RANGE (a);
		CREATE TABLE ok1 PARTITION OF ok FOR VALUES FROM (0) TO (10) PARTITION BY LIST (b);
		CREATE TABLE ok1x PARTITION OF ok1 FOR VALUES IN (1);
		CREATE TABLE ok1y PARTITION OF ok1 FOR VALUES IN (2);
		INSERT INTO ok VALUES (1, 1), (2, 1)`)
	got := mustRun(t, s, `MERGE INTO ok1 t USING (VALUES (1)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 2`)
	if got.tags[0] != "MERGE 1" {
		t.Errorf("tags %v, want MERGE 1", got.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, a, b FROM ok ORDER BY a`), [][]string{{"ok1y", "1", "2"}, {"ok1x", "2", "1"}})
	_, err := run(s, `MERGE INTO ok1 t USING (VALUES (1)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 7`)
	pe := wantErr(t, err, pgerr.CheckViolation, `no partition of relation "ok1" found for row`)
	if pe.Detail != "Partition key of the failing row contains (b) = (7)." {
		t.Errorf("detail %q", pe.Detail)
	}
	// A key of the partition above it that the row keeps within the bound is an update in place, and one that leaves it fails.
	got = mustRun(t, s, `MERGE INTO ok1 t USING (VALUES (1)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET a = 3`)
	if got.tags[0] != "MERGE 1" {
		t.Errorf("tags %v, want MERGE 1", got.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, a, b FROM ok ORDER BY a`), [][]string{{"ok1x", "2", "1"}, {"ok1y", "3", "2"}})
	_, err = run(s, `MERGE INTO ok1 t USING (VALUES (3)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET a = 30`)
	pe = wantErr(t, err, pgerr.CheckViolation, `new row for relation "ok1" violates partition constraint`)
	if pe.Detail != "Failing row contains (30, 2)." {
		t.Errorf("detail %q", pe.Detail)
	}
}
