package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A BEFORE UPDATE trigger of a partition that gives the row the key of another one fails the partition constraint of an
// UPDATE of the partition (ExecPartitionCheck), and the statement changes nothing; a trigger that keeps the key does not,
// and an UPDATE of the partitioned table moves the row.
func TestUpdatePartitionBeforeTriggerKey(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE upk (a int, b int) PARTITION BY LIST (a);
		CREATE TABLE upk1 PARTITION OF upk FOR VALUES IN (1, 2);
		CREATE TABLE upk2 PARTITION OF upk FOR VALUES IN (3, 4);
		INSERT INTO upk VALUES (1, 10), (2, 20), (3, 30);
		CREATE FUNCTION upk_k() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.a := 3; RETURN NEW; END $$;
		CREATE TRIGGER upk_k1 BEFORE UPDATE ON upk1 FOR EACH ROW WHEN (OLD.a = 1) EXECUTE FUNCTION upk_k()`)
	_, err := run(s, `UPDATE upk1 SET b = 5 WHERE a = 1`)
	pe := wantErr(t, err, pgerr.CheckViolation, `new row for relation "upk1" violates partition constraint`)
	if pe.Detail != "Failing row contains (3, 5)." {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, `UPDATE upk1 SET b = 5 WHERE a = 1 RETURNING *`)
	wantErr(t, err, pgerr.CheckViolation, `new row for relation "upk1" violates partition constraint`)
	want := [][]string{{"upk1", "1", "10"}, {"upk1", "2", "20"}, {"upk2", "3", "30"}}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, a, b FROM upk ORDER BY a`), want)
	if got := mustRun(t, s, `UPDATE upk1 SET b = 6 WHERE a = 2`); got.tags[0] != "UPDATE 1" {
		t.Errorf("tags %v, want UPDATE 1", got.tags)
	}
	mustRun(t, s, `UPDATE upk SET b = 7 WHERE a = 1`)
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, a, b FROM upk ORDER BY a, b`),
		[][]string{{"upk1", "2", "6"}, {"upk2", "3", "7"}, {"upk2", "3", "30"}})
}
