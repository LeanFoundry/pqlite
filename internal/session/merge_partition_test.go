package session

import (
	"context"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// mpSetup makes the trees of the tests: mp_l, LIST with a DEFAULT partition, and mp_r, RANGE of a timestamp with a LIST
// level below it, each with a source of ten rows.
const mpSetup = `
	CREATE TABLE mp_l (id integer, n integer, v text) PARTITION BY LIST (id);
	CREATE TABLE mp_l1 PARTITION OF mp_l FOR VALUES IN (1, 2);
	CREATE TABLE mp_l2 PARTITION OF mp_l FOR VALUES IN (3, 4);
	CREATE TABLE mp_l3 PARTITION OF mp_l DEFAULT;
	CREATE TABLE mp_s (sid integer, d integer);
	INSERT INTO mp_s SELECT i, i * 10 FROM generate_series(1, 10) AS i;
	INSERT INTO mp_l VALUES (1, 10, 'a'), (2, 20, 'b'), (3, 30, 'c'), (7, 70, 'g')`

// MERGE into a partitioned table writes each row to the partition of its key, an UPDATE that changes the key moves the row, and
// tableoid of the rows that RETURNING gives is the partition of the new row (of the old one for DELETE).
func TestMergePartitionedTarget(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	got := mustRun(t, s, `MERGE INTO mp_l t USING mp_s s ON t.id = s.sid
		WHEN MATCHED AND s.sid = 1 THEN UPDATE SET id = 4
		WHEN MATCHED AND s.sid = 3 THEN DELETE
		WHEN MATCHED THEN UPDATE SET n = t.n + s.d
		WHEN NOT MATCHED AND s.sid < 6 THEN INSERT VALUES (s.sid, s.d, 'new')
		RETURNING merge_action(), t.tableoid::regclass, t.id, t.n`)
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, id, n, v FROM mp_l ORDER BY id, n`), [][]string{
		{"mp_l1", "2", "40", "b"}, {"mp_l2", "4", "10", "a"}, {"mp_l2", "4", "40", "new"}, {"mp_l3", "5", "50", "new"}, {"mp_l3", "7", "140", "g"},
	})
	if got.tags[0] != "MERGE 6" {
		t.Errorf("tags %v, want MERGE 6", got.tags)
	}
	// The rows of RETURNING are in the order of the source; DELETE gives the partition that the row was in.
	var rows [][]string
	for _, r := range got.sets[0].rows {
		rows = append(rows, append([]string(nil), r...))
	}
	assertRows(t, rows, [][]string{
		{"UPDATE", "mp_l2", "4", "10"}, {"UPDATE", "mp_l1", "2", "40"}, {"DELETE", "mp_l2", "3", "30"},
		{"INSERT", "mp_l2", "4", "40"}, {"INSERT", "mp_l3", "5", "50"}, {"UPDATE", "mp_l3", "7", "140"},
	})
}

// A row that no partition takes is 23514 with PostgreSQL's DETAIL, whether an INSERT action or an UPDATE action that changes the
// key gives it, and the statement changes nothing. A tree with a level below names the level that has no partition for the row.
func TestMergePartitionedNoPartition(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mn (a integer, b integer) PARTITION BY RANGE (a);
		CREATE TABLE mn1 PARTITION OF mn FOR VALUES FROM (0) TO (10) PARTITION BY LIST (b);
		CREATE TABLE mn11 PARTITION OF mn1 FOR VALUES IN (1, 2);
		INSERT INTO mn VALUES (1, 1), (2, 2)`)
	for _, c := range []struct{ sql, rel, detail string }{
		{`MERGE INTO mn t USING (VALUES (5, 5)) s(x, y) ON false WHEN NOT MATCHED THEN INSERT VALUES (s.x, s.y)`, "mn1", "(b) = (5)"},
		{`MERGE INTO mn t USING (VALUES (5, 5)) s(x, y) ON false WHEN NOT MATCHED THEN INSERT VALUES (s.x + 10, 1)`, "mn", "(a) = (15)"},
		{`MERGE INTO mn t USING (VALUES (1)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 3`, "mn1", "(b) = (3)"},
		{`MERGE INTO mn t USING (VALUES (1)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET a = 20`, "mn", "(a) = (20)"},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, pgerr.CheckViolation, `no partition of relation "`+c.rel+`" found for row`)
		if want := "Partition key of the failing row contains " + c.detail + "."; pe.Detail != want {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, want)
		}
	}
	assertRows(t, rowsText(t, s, `SELECT a, b FROM mn ORDER BY a`), [][]string{{"1", "1"}, {"2", "2"}})
}

// A unique key of the partitioned table is the one index of the tree: an UPDATE action that moves a row to a key that another
// partition holds is 23505, naming the index of the partitioned table (PostgreSQL names that of the partition).
func TestMergePartitionedUnique(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mu (a integer PRIMARY KEY, b text) PARTITION BY RANGE (a);
		CREATE TABLE mu1 PARTITION OF mu FOR VALUES FROM (0) TO (10);
		CREATE TABLE mu2 PARTITION OF mu FOR VALUES FROM (10) TO (20);
		INSERT INTO mu VALUES (1, 'a'), (12, 'b')`)
	_, err := run(s, `MERGE INTO mu t USING (VALUES (1)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET a = 12`)
	pe := wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "mu_pkey"`)
	if pe.Detail != "Key (a)=(12) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
}

// A partition as the target has the rows of the partition only: the clauses for NOT MATCHED BY SOURCE take no row of the other
// partitions, and what the actions write stays in the partition: an INSERT action, and an UPDATE action that sets a key of the
// tree, are 23514 for a row that the partition does not take.
func TestMergePartitionAsTarget(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	mustRun(t, s, `
		CREATE TABLE mp_r (ts timestamp, id integer, v text) PARTITION BY RANGE (ts);
		CREATE TABLE mp_r1 PARTITION OF mp_r FOR VALUES FROM ('2017-01-01') TO ('2017-02-01') PARTITION BY LIST (id);
		CREATE TABLE mp_r1a PARTITION OF mp_r1 FOR VALUES IN (1, 2, 3);
		CREATE TABLE mp_r1b PARTITION OF mp_r1 DEFAULT;
		CREATE TABLE mp_r2 PARTITION OF mp_r FOR VALUES FROM ('2017-02-01') TO ('2017-03-01');
		INSERT INTO mp_r VALUES ('2017-01-05', 1, 'x'), ('2017-01-06', 9, 'y'), ('2017-02-05', 1, 'z')`)
	got := mustRun(t, s, `MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid
		WHEN MATCHED THEN UPDATE SET v = t.v || s.d
		WHEN NOT MATCHED BY SOURCE THEN DELETE
		RETURNING merge_action(), t.tableoid::regclass, t.id, t.v`)
	if got.tags[0] != "MERGE 2" {
		t.Errorf("tags %v, want MERGE 2", got.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, id, v FROM mp_l ORDER BY id`), [][]string{
		{"mp_l1", "1", "a10"}, {"mp_l1", "2", "b20"}, {"mp_l2", "3", "c"}, {"mp_l3", "7", "g"},
	})
	// A partition that is partitioned itself, and the partition of a partition.
	got = mustRun(t, s, `MERGE INTO mp_r1 t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET v = 'u' WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = 'by source'`)
	if got.tags[0] != "MERGE 2" {
		t.Errorf("tags %v, want MERGE 2", got.tags)
	}
	got = mustRun(t, s, `MERGE INTO mp_r1b t USING (VALUES (1)) s(x) ON t.id = s.x WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = 'by source'`)
	if got.tags[0] != "MERGE 1" {
		t.Errorf("tags %v, want MERGE 1", got.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, id, v FROM mp_r ORDER BY ts`), [][]string{
		{"mp_r1a", "1", "u"}, {"mp_r1b", "9", "by source"}, {"mp_r2", "1", "z"},
	})
	// The rows that an INSERT action puts into a partition, and that an UPDATE action gives a key above it, meet its partition constraint.
	for _, c := range []struct{ sql, rel string }{
		{`MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid WHEN NOT MATCHED THEN INSERT VALUES (s.sid, 1, 'x')`, "mp_l1"},
		{`MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET id = 3`, "mp_l1"},
		{`MERGE INTO mp_r1a t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET ts = '2018-01-01'`, "mp_r1a"},
		{`MERGE INTO mp_r1b t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET id = 1`, "mp_r1b"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.CheckViolation, `new row for relation "`+c.rel+`" violates partition constraint`)
	}
	// A DO NOTHING clause for NOT MATCHED is no INSERT action, and the other columns of a partition can be changed.
	got = mustRun(t, s, `MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = 0 WHEN NOT MATCHED THEN DO NOTHING`)
	if got.tags[0] != "MERGE 2" {
		t.Errorf("tags %v, want MERGE 2", got.tags)
	}
	// A row that the partition takes is written to it, by either action.
	got = mustRun(t, s, `MERGE INTO mp_l1 t USING (VALUES (1), (5)) s(x) ON t.id = s.x WHEN MATCHED THEN UPDATE SET id = 2 WHEN NOT MATCHED THEN INSERT VALUES (2, 7, 'ins')`)
	if got.tags[0] != "MERGE 2" {
		t.Errorf("tags %v, want MERGE 2", got.tags)
	}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, id, n, v FROM mp_l WHERE id = 2 ORDER BY n, v`), [][]string{{"mp_l1", "2", "0", "a10"}, {"mp_l1", "2", "0", "b20"}, {"mp_l1", "2", "7", "ins"}})
}

// The row triggers of the partitions fire for the rows of a MERGE on the partitioned table, those of the partition that has the
// row; an UPDATE action that changes the key fires those of DELETE and INSERT, and a BEFORE trigger that returns NULL skips the
// row. The statement triggers of the table fire for each kind of action.
func TestMergePartitionedTriggers(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	mustRun(t, s, `
		CREATE TABLE mp_log (n serial, line text);
		CREATE FUNCTION mp_fn() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO mp_log (line) VALUES (TG_TABLE_NAME || ' ' || TG_WHEN || ' ' || TG_OP || ' ' || TG_LEVEL);
			IF TG_LEVEL = 'ROW' AND TG_WHEN = 'BEFORE' AND TG_OP <> 'DELETE' AND NEW.v = 'skip' THEN RETURN NULL; END IF;
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER mp_s1 BEFORE INSERT OR UPDATE ON mp_l FOR EACH STATEMENT EXECUTE FUNCTION mp_fn();
		CREATE TRIGGER mp_s2 AFTER DELETE ON mp_l FOR EACH STATEMENT EXECUTE FUNCTION mp_fn();
		CREATE TRIGGER mp_b1 BEFORE INSERT OR UPDATE OR DELETE ON mp_l1 FOR EACH ROW EXECUTE FUNCTION mp_fn();
		CREATE TRIGGER mp_a2 AFTER INSERT OR UPDATE OR DELETE ON mp_l2 FOR EACH ROW EXECUTE FUNCTION mp_fn()`)
	log := func() []string {
		var out []string
		for _, r := range rowsText(t, s, `SELECT line FROM mp_log ORDER BY n`) {
			out = append(out, r[0])
		}
		mustRun(t, s, `DELETE FROM mp_log`)
		return out
	}
	eq := func(got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("log %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("log %v, want %v", got, want)
			}
		}
	}
	// The key of the row of mp_l1 changes: DELETE of mp_l1 and INSERT of mp_l2 take the place of its UPDATE.
	mustRun(t, s, `MERGE INTO mp_l t USING (VALUES (2)) s(x) ON t.id = s.x WHEN MATCHED THEN UPDATE SET id = 3`)
	eq(log(), []string{
		"mp_l BEFORE UPDATE STATEMENT", "mp_l1 BEFORE UPDATE ROW", "mp_l1 BEFORE DELETE ROW", "mp_l2 AFTER INSERT ROW",
	})
	// A row that a BEFORE trigger skips is not counted.
	got := mustRun(t, s, `MERGE INTO mp_l t USING (VALUES (1)) s(x) ON t.id = s.x WHEN MATCHED THEN UPDATE SET v = 'skip'`)
	if got.tags[0] != "MERGE 0" {
		t.Errorf("tags %v, want MERGE 0", got.tags)
	}
	eq(log(), []string{"mp_l BEFORE UPDATE STATEMENT", "mp_l1 BEFORE UPDATE ROW"})
	// A MERGE that takes no row still fires the statement triggers of each kind of action it has, BEFORE in the order INSERT, UPDATE,
	// AFTER in the order DELETE, UPDATE, INSERT.
	mustRun(t, s, `MERGE INTO mp_l t USING (SELECT 1 WHERE false) s(x) ON t.id = s.x WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (1, 1, 'x')`)
	eq(log(), []string{"mp_l BEFORE INSERT STATEMENT", "mp_l AFTER DELETE STATEMENT"})
	mustRun(t, s, `MERGE INTO mp_l t USING (VALUES (3), (7)) s(x) ON t.id = s.x WHEN MATCHED THEN DELETE`)
	eq(log(), []string{"mp_l2 AFTER DELETE ROW", "mp_l2 AFTER DELETE ROW", "mp_l AFTER DELETE STATEMENT"})
	// A row trigger on a partition that is the target.
	mustRun(t, s, `MERGE INTO mp_l1 t USING (VALUES (1)) s(x) ON t.id = s.x WHEN MATCHED THEN DELETE`)
	eq(log(), []string{"mp_l1 BEFORE DELETE ROW"})
}

// The row triggers of a partition fire when the partitioned table has no trigger of its own, and a row that a BEFORE trigger of
// a partition gives the key of another partition fails the partition constraint of the partition.
func TestMergePartitionedBeforeTriggerKey(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	mustRun(t, s, `
		CREATE FUNCTION mp_k() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.id := 3; RETURN NEW; END $$;
		CREATE TRIGGER mp_k1 BEFORE INSERT ON mp_l3 FOR EACH ROW EXECUTE FUNCTION mp_k()`)
	_, err := run(s, `MERGE INTO mp_l t USING (VALUES (9)) s(x) ON t.id = s.x WHEN NOT MATCHED THEN INSERT VALUES (s.x, 1, 'x')`)
	pe := wantErr(t, err, pgerr.CheckViolation, `new row for relation "mp_l3" violates partition constraint`)
	if pe.Detail != "Failing row contains (3, 1, x)." {
		t.Errorf("detail %q", pe.Detail)
	}
}

// The rows that a MERGE on a partitioned table has changed are kept for the 21000 test within pqlite.statement_mem, 24 bytes each
// as for a table of one piece, and a MERGE that fails changes nothing.
func TestMergePartitionedMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mq (a integer, b text) PARTITION BY RANGE (a);
		CREATE TABLE mq1 PARTITION OF mq FOR VALUES FROM (0) TO (4096);
		CREATE TABLE mq2 PARTITION OF mq FOR VALUES FROM (4096) TO (8192);
		INSERT INTO mq SELECT i, 'x' FROM generate_series(0, 8191) AS i`)
	const merge = "MERGE INTO mq t USING mq s ON t.a = s.a WHEN MATCHED THEN UPDATE SET b = s.b || 'y'"
	mustRun(t, s, "SET pqlite.statement_mem = '64kB'")
	_, err := run(s, merge)
	wantErr(t, err, pgerr.OutOfMemory, "out of memory")
	if got := mustRun(t, s, "SELECT count(*) FROM mq WHERE b = 'x'").sets[0].rows[0][0]; got != "8192" {
		t.Errorf("rows unchanged after the failure: %s, want 8192", got)
	}
	mustRun(t, s, "RESET pqlite.statement_mem")
	if got := mustRun(t, s, merge); got.tags[0] != "MERGE 8192" {
		t.Errorf("tags %v with the default limit, want MERGE 8192", got.tags)
	}
}

// A cancel ends a MERGE on a partitioned table that runs its rows one at a time (a row trigger of a partition), and the rows that it
// has written are rolled back.
func TestMergePartitionedCancel(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE mc (a integer, b integer) PARTITION BY LIST (a);
		CREATE TABLE mc1 PARTITION OF mc FOR VALUES IN (1);
		CREATE TABLE mc2 PARTITION OF mc DEFAULT;
		CREATE FUNCTION mc_fn() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.01); RETURN NEW; END $$;
		CREATE TRIGGER mc_t BEFORE UPDATE ON mc1 FOR EACH ROW EXECUTE FUNCTION mc_fn();
		INSERT INTO mc SELECT 1, i FROM generate_series(1, 300) AS i`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	err := s.Simple(ctx, `MERGE INTO mc t USING mc s ON t.b = s.b WHEN MATCHED THEN UPDATE SET a = 1, b = t.b + 1000`, &capture{})
	wantErr(t, err, "57014", "canceling statement due to user request")
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM mc WHERE b > 1000`), [][]string{{"0"}})
}

// The tables of a tree are one table of SQLite, so what an action writes would show in a sub-select of another partition, or of the
// partitioned table, where PostgreSQL's snapshot shows the rows as the statement found them: the SET list, the INSERT values and
// RETURNING are 0A000 for such a sub-select (as for one of the target), and a condition, which is read before the first write, is not.
func TestMergePartitionedSubselect(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	for _, c := range []struct{ sql, where string }{
		{`MERGE INTO mp_l t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = (SELECT sum(n) FROM mp_l3)`, "a MERGE action"},
		{`MERGE INTO mp_l t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = (SELECT sum(n) FROM mp_l)`, "a MERGE action"},
		{`MERGE INTO mp_l3 t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = (SELECT sum(n) FROM mp_l1)`, "a MERGE action"},
		{`MERGE INTO mp_l t USING mp_s s ON t.id = s.sid WHEN MATCHED THEN UPDATE SET n = 0 RETURNING (SELECT sum(n) FROM mp_l2)`, "the RETURNING list of a MERGE"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, "a sub-select of the target in "+c.where+" is not supported in pqlite yet")
	}
	got := mustRun(t, s, `MERGE INTO mp_l t USING mp_s s ON t.id = s.sid WHEN MATCHED AND t.n > (SELECT count(*) FROM mp_l3) THEN UPDATE SET n = 0`)
	if got.tags[0] != "MERGE 4" {
		t.Errorf("tags %v, want MERGE 4", got.tags)
	}
}
