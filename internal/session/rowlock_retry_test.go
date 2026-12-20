package session

import (
	"testing"
	"time"
)

// TestRowLockRetrySendsOnce: a statement whose data-modifying WITH item runs after the rows of the main query have gone
// out waits for the locked row in place and does not run again, which would send the RowDescription and the rows a second
// time.
func TestRowLockRetrySendsOnce(t *testing.T) {
	for _, q := range []string{
		"WITH d AS (UPDATE rlr SET b = 0 WHERE a = 1) SELECT k FROM rlf",
		"WITH d AS (DELETE FROM rlr WHERE a = 1) UPDATE rlf SET v = v + 1 RETURNING k",
	} {
		a, b := rowLockPair(t)
		runAll(t, a, "INSERT INTO rlf VALUES (1, 1), (2, 2)", "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
		done := make(chan *capture, 1)
		go func() {
			c, err := run(b, q)
			if err != nil {
				t.Error(err)
			}
			done <- c
		}()
		select {
		case <-done:
			t.Fatalf("%s did not wait", q)
		case <-time.After(150 * time.Millisecond):
		}
		mustRun(t, a, "COMMIT")
		select {
		case c := <-done:
			if len(c.sets) != 1 || len(c.sets[0].rows) != 2 || len(c.tags) != 1 {
				t.Errorf("%s sent %d sets %+v and tags %v, want one set of 2 rows and one tag", q, len(c.sets), c.sets, c.tags)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s still waits", q)
		}
	}
}
