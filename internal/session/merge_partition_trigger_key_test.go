package session

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A BEFORE UPDATE trigger of a partition that gives the row the key of another one fails the partition constraint of a MERGE
// into the partition (ExecPartitionCheck), and the statement changes nothing; a trigger that keeps the key does not.
func TestMergePartitionBeforeTriggerKey(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, mpSetup)
	mustRun(t, s, `
		CREATE FUNCTION mp_k() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.id := 3; RETURN NEW; END $$;
		CREATE TRIGGER mp_k1 BEFORE UPDATE ON mp_l1 FOR EACH ROW WHEN (OLD.id = 1) EXECUTE FUNCTION mp_k()`)
	_, err := run(s, `MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid AND s.sid = 1 WHEN MATCHED THEN UPDATE SET n = 5`)
	pe := wantErr(t, err, pgerr.CheckViolation, `new row for relation "mp_l1" violates partition constraint`)
	if pe.Detail != "Failing row contains (3, 5, a)." {
		t.Errorf("detail %q", pe.Detail)
	}
	assertRows(t, rowsText(t, s, `SELECT tableoid::regclass, id, n FROM mp_l ORDER BY id`), [][]string{{"mp_l1", "1", "10"}, {"mp_l1", "2", "20"}, {"mp_l2", "3", "30"}, {"mp_l3", "7", "70"}})
	got := mustRun(t, s, `MERGE INTO mp_l1 t USING mp_s s ON t.id = s.sid AND s.sid = 2 WHEN MATCHED THEN UPDATE SET n = 5`)
	if got.tags[0] != "MERGE 1" {
		t.Errorf("tags %v, want MERGE 1", got.tags)
	}
}
