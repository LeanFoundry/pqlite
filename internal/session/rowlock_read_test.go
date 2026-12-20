package session

import (
	"strconv"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// rowLockPair is two sessions over a table rlr (a int primary key, b int) with rows 1, 2 and 3, and a table rlf.
func rowLockPair(t *testing.T) (a, b *Session) {
	t.Helper()
	a, b = openTwo(t)
	runAll(t, a, "CREATE TABLE rlr (a int PRIMARY KEY, b int)", "INSERT INTO rlr VALUES (1, 10), (2, 20), (3, 30)",
		"CREATE TABLE rlf (k int PRIMARY KEY, v int)")
	return a, b
}

// TestRowLockLetsOtherTablesWrite: a top-level SELECT ... FOR NO KEY UPDATE in a READ COMMITTED transaction keeps the
// writer for itself only while it runs: another session writes other tables at once (Zitadel's projection handler locks its
// row in current_states and writes eventstore.fields on a second connection while it waits for that one), and the first
// session goes on to write its own row and commit.
func TestRowLockLetsOtherTablesWrite(t *testing.T) {
	a, b := rowLockPair(t)
	mustRun(t, b, "SET lock_timeout = '2s'")
	mustRun(t, a, "BEGIN")
	wantOne(t, a, "SELECT b FROM rlr WHERE a = 1 FOR NO KEY UPDATE", "10")
	if a.write != nil {
		t.Fatal("the locking SELECT kept the writer")
	}
	start := time.Now()
	runAll(t, b, "BEGIN ISOLATION LEVEL READ COMMITTED", "INSERT INTO rlf VALUES (1, 1) ON CONFLICT (k) DO UPDATE SET v = 2", "COMMIT")
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("the other session wrote in %v while the first held a row lock", d)
	}
	runAll(t, a, "INSERT INTO rlr VALUES (1, 11) ON CONFLICT (a) DO UPDATE SET b = excluded.b", "COMMIT")
	wantOne(t, a, "SELECT b FROM rlr WHERE a = 1", "11")
}

// TestRowLockNowait: NOWAIT fails for a row that another transaction has locked, naming the relation, and takes other rows.
func TestRowLockNowait(t *testing.T) {
	a, b := rowLockPair(t)
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	mustRun(t, b, "BEGIN")
	wantSQLErr(t, b, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE NOWAIT", "55P03", `could not obtain lock on row in relation "rlr"`)
	mustRun(t, b, "ROLLBACK")
	mustRun(t, b, "BEGIN")
	wantOne(t, b, "SELECT b FROM rlr WHERE a = 2 FOR UPDATE NOWAIT", "20")
	if b.write != nil {
		t.Error("the NOWAIT SELECT kept the writer")
	}
	mustRun(t, b, "ROLLBACK")
	// A weaker lock of the first does not stop a weaker one of the second: FOR KEY SHARE and FOR NO KEY UPDATE.
	mustRun(t, a, "ROLLBACK")
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 1 FOR KEY SHARE")
	mustRun(t, b, "BEGIN")
	mustRun(t, b, "SELECT * FROM rlr WHERE a = 1 FOR NO KEY UPDATE NOWAIT")
	wantSQLErr(t, b, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE NOWAIT", "55P03", `could not obtain lock on row in relation "rlr"`)
}

// TestRowLockSkipLocked: the rows that another transaction holds are not there, and LIMIT counts the rows that are left.
func TestRowLockSkipLocked(t *testing.T) {
	a, b := rowLockPair(t)
	const q = "SELECT a FROM rlr ORDER BY a LIMIT 1 FOR UPDATE SKIP LOCKED"
	mustRun(t, a, "BEGIN")
	wantOne(t, a, q, "1")
	mustRun(t, b, "BEGIN")
	wantOne(t, b, q, "2")
	if a.write != nil || b.write != nil {
		t.Error("a SKIP LOCKED SELECT kept the writer")
	}
	mustRun(t, a, "ROLLBACK")
	wantOne(t, b, q, "1") // the row that the first gave up
	mustRun(t, b, "ROLLBACK")
}

// TestRowLockWaits: a lock read of a locked row waits, without the writer, until the holder ends, and then returns the row; with
// lock_timeout it fails.
func TestRowLockWaits(t *testing.T) {
	a, b := rowLockPair(t)
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	mustRun(t, b, "BEGIN")
	type result struct {
		c   *capture
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := run(b, "SELECT b FROM rlr WHERE a = 1 FOR SHARE")
		done <- result{c, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("the read did not wait: %+v, %v", r.c, r.err)
	case <-time.After(150 * time.Millisecond):
	}
	// The waiter holds no writer: the holder writes and commits.
	runAll(t, a, "UPDATE rlr SET b = 11 WHERE a = 1", "COMMIT")
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		if got := r.c.sets[0].rows; len(got) != 1 || got[0][0] != "11" {
			t.Errorf("rows %v, want the row the holder wrote", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read still waits after the holder committed")
	}
	if b.write != nil {
		t.Error("the lock read kept the writer")
	}
	mustRun(t, b, "ROLLBACK")

	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 2 FOR UPDATE")
	mustRun(t, b, "SET lock_timeout = '100ms'")
	wantSQLErr(t, b, "SELECT * FROM rlr WHERE a = 2 FOR UPDATE", "55P03", "canceling statement due to lock timeout")
	mustRun(t, a, "ROLLBACK")
}

// TestRowLockReleased: the locks of a statement end with the savepoint that rolls back, with the transaction, and with an error that
// a savepoint catches; the ones before the savepoint stay.
func TestRowLockReleased(t *testing.T) {
	a, b := rowLockPair(t)
	free := func(n string) bool {
		t.Helper()
		_, err := run(b, "SELECT * FROM rlr WHERE a = "+n+" FOR UPDATE NOWAIT")
		if err == nil {
			return true
		}
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "55P03" {
			t.Fatal(err)
		}
		return false
	}
	runAll(t, a, "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE", "SAVEPOINT x", "SELECT * FROM rlr WHERE a = 2 FOR UPDATE")
	if free("1") || free("2") {
		t.Fatal("rows 1 and 2 are free while the transaction holds them")
	}
	mustRun(t, a, "ROLLBACK TO x")
	if free("1") || !free("2") {
		t.Error("ROLLBACK TO x did not release row 2 alone")
	}
	mustRun(t, a, "COMMIT")
	if !free("1") {
		t.Error("COMMIT did not release row 1")
	}
}

// TestRowLockKeepsWriter: the cases that keep the writer to the end of the transaction, which need no registered lock: a snapshot
// that REPEATABLE READ keeps, and a clause that is not at the top of the statement.
func TestRowLockKeepsWriter(t *testing.T) {
	a, _ := rowLockPair(t)
	for _, c := range []struct{ begin, sql string }{
		{"BEGIN ISOLATION LEVEL REPEATABLE READ", "SELECT b FROM rlr WHERE a = 1 FOR UPDATE"},
		{"BEGIN", "SELECT b FROM (SELECT * FROM rlr FOR UPDATE) q WHERE a = 1"},
	} {
		mustRun(t, a, c.begin)
		mustRun(t, a, c.sql)
		if a.write == nil {
			t.Errorf("%s; %s: no writer", c.begin, c.sql)
		}
		mustRun(t, a, "ROLLBACK")
	}
}

// TestRowLockSpill: a locking SELECT whose rows do not fit in statement_mem sends them and keeps the writer; so does one that
// locks more rows than a transaction registers. Both return every row.
func TestRowLockSpill(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rls (a int PRIMARY KEY, b text)", "INSERT INTO rls WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 2000) SELECT n, repeat('x', 100) FROM g")
	mustRun(t, s, "SET pqlite.statement_mem = '64kB'")
	mustRun(t, s, "BEGIN")
	if c := mustRun(t, s, "SELECT * FROM rls FOR UPDATE"); len(c.sets[0].rows) != 2000 {
		t.Fatalf("%d rows, want 2000", len(c.sets[0].rows))
	}
	if s.write == nil {
		t.Error("a SELECT that does not fit in statement_mem gave the writer back")
	}
	mustRun(t, s, "ROLLBACK")

	mustRun(t, s, "RESET pqlite.statement_mem")
	runAll(t, s, "CREATE TABLE rlb (a int)", "INSERT INTO rlb WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 100100) SELECT n FROM g")
	mustRun(t, s, "BEGIN")
	if c := mustRun(t, s, "SELECT a FROM rlb FOR SHARE"); len(c.sets[0].rows) != 100100 {
		t.Fatalf("%d rows, want 100100", len(c.sets[0].rows))
	}
	if s.write == nil {
		t.Error("a SELECT over the budget gave the writer back")
	}
	mustRun(t, s, "ROLLBACK")
}

// blocked runs sql on s in a goroutine, and fails the test if it ends within 150 ms. The result comes on the channel.
func blocked(t *testing.T, s *Session, sql string) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := run(s, sql)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("%s did not wait: %v", sql, err)
	case <-time.After(150 * time.Millisecond):
	}
	return done
}

// ends fails the test if the statement of blocked does not end, without an error, within 5 s.
func ends(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the statement still waits")
	}
}

// TestRowLockWriterWaits: an UPDATE or a DELETE of a row that another session has locked waits for it, as FOR UPDATE does; one of
// another row does not. A transaction that has written nothing gives the writer back while it waits, so the holder can write.
func TestRowLockWriterWaits(t *testing.T) {
	a, b := rowLockPair(t)
	for i, c := range []struct{ name, lock, sql string }{
		{"update", "SELECT * FROM rlr WHERE a = 1 FOR SHARE", "UPDATE rlr SET b = 0 WHERE a = 1"},
		{"delete", "SELECT * FROM rlr WHERE a = 1 FOR NO KEY UPDATE", "DELETE FROM rlr WHERE a = 1"},
		{"delete all", "SELECT * FROM rlr WHERE a = 3 FOR UPDATE", "DELETE FROM rlr"},
		{"upsert", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE", "INSERT INTO rlr VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET b = 5"},
	} {
		mustRun(t, a, "BEGIN")
		mustRun(t, a, c.lock)
		if c.name != "delete all" {
			mustRun(t, b, "UPDATE rlr SET b = b WHERE a = 2") // another row: no wait
		}
		mustRun(t, b, "BEGIN")
		done := blocked(t, b, c.sql)
		// b waits without the writer: a writes another table meanwhile.
		mustRun(t, a, "INSERT INTO rlf VALUES ("+strconv.Itoa(i)+", 1)")
		mustRun(t, a, "COMMIT")
		ends(t, done)
		mustRun(t, b, "ROLLBACK")
		runAll(t, a, "DELETE FROM rlr", "INSERT INTO rlr VALUES (1, 10), (2, 20), (3, 30)")
	}
}

// TestRowLockWriterWaitsInPlace: a transaction that has written keeps the writer while it waits for a row, and the wait ends with the
// holder's commit; with lock_timeout it fails with 55P03, and the savepoint that the statement ran in goes back and the
// transaction goes on without the change.
func TestRowLockWriterWaitsInPlace(t *testing.T) {
	a, b := rowLockPair(t)
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	runAll(t, b, "BEGIN", "INSERT INTO rlf VALUES (1, 1)")
	if b.write == nil {
		t.Fatal("no writer")
	}
	done := blocked(t, b, "UPDATE rlr SET b = 0 WHERE a = 1")
	mustRun(t, a, "COMMIT")
	ends(t, done)
	wantOne(t, b, "SELECT b FROM rlr WHERE a = 1", "0")
	mustRun(t, b, "ROLLBACK")

	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 2 FOR UPDATE")
	runAll(t, b, "SET lock_timeout = '100ms'", "BEGIN", "INSERT INTO rlf VALUES (2, 2)", "SAVEPOINT x")
	wantSQLErr(t, b, "UPDATE rlr SET b = 0 WHERE a = 2 OR a = 3", "55P03", "canceling statement due to lock timeout")
	runAll(t, b, "ROLLBACK TO x", "INSERT INTO rlf VALUES (3, 3)", "COMMIT")
	wantOne(t, b, "SELECT b FROM rlr WHERE a = 3", "30") // the statement that timed out changed nothing
	mustRun(t, a, "COMMIT")
}

// TestRowLockHookOnlyWhileHeld: the writer watches the rows it changes only when another session holds a row lock when it takes it.
func TestRowLockHookOnlyWhileHeld(t *testing.T) {
	a, b := rowLockPair(t)
	mustRun(t, b, "BEGIN")
	mustRun(t, b, "UPDATE rlr SET b = b WHERE a = 1")
	if b.write.Conn.PreUpdateHookSet() {
		t.Error("the writer watches the rows while no row lock is held")
	}
	mustRun(t, b, "COMMIT")
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 3 FOR UPDATE")
	mustRun(t, b, "BEGIN")
	mustRun(t, b, "UPDATE rlr SET b = b WHERE a = 1")
	if !b.write.Conn.PreUpdateHookSet() {
		t.Error("the writer does not watch the rows while a row lock is held")
	}
	mustRun(t, b, "COMMIT")
	mustRun(t, a, "COMMIT")
}

// TestRowLockDeadlock: a session that has written waits, with the writer, for a row that another session holds, and the holder then
// needs the writer to write: the holder gets 40P01, its locks go, and the waiter goes on. A holder that waits for the
// row of a second session that waits for the first is a deadlock too, found at the wait that closes it.
func TestRowLockDeadlock(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	runAll(t, b, "BEGIN", "INSERT INTO rlf VALUES (1, 1)")
	done := blocked(t, b, "UPDATE rlr SET b = 0 WHERE a = 1")
	wantSQLErr(t, a, "INSERT INTO rlf VALUES (2, 2)", "40P01", "deadlock detected")
	ends(t, done)
	runAll(t, b, "COMMIT")
	mustRun(t, a, "ROLLBACK")
	wantOne(t, b, "SELECT b FROM rlr WHERE a = 1", "0")

	// Two lock reads that each wait for the row that the other holds.
	runAll(t, a, "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	runAll(t, b, "BEGIN", "SELECT * FROM rlr WHERE a = 2 FOR UPDATE")
	first := blocked(t, a, "SELECT * FROM rlr WHERE a = 2 FOR UPDATE")
	wantSQLErr(t, b, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE", "40P01", "deadlock detected")
	ends(t, first)
	mustRun(t, a, "COMMIT")
	mustRun(t, b, "ROLLBACK")
}

// TestRowLockNested: a clause that is not at the top of its statement (River's job fetch, a subquery, a view) keeps the writer, and
// still looks at the rows that other sessions hold: SKIP LOCKED passes them by, NOWAIT fails for them, and the others wait.
func TestRowLockNested(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "CREATE VIEW rlv AS SELECT * FROM rlr", "BEGIN", "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")

	runAll(t, b, "BEGIN")
	wantOne(t, b, "WITH locked AS (SELECT a FROM rlr ORDER BY a LIMIT 1 FOR UPDATE SKIP LOCKED) UPDATE rlr SET b = -1 FROM locked WHERE rlr.a = locked.a RETURNING rlr.a", "2")
	mustRun(t, b, "ROLLBACK")

	mustRun(t, b, "BEGIN")
	wantSQLErr(t, b, "SELECT a FROM (SELECT * FROM rlr WHERE a = 1 FOR UPDATE NOWAIT) q", "55P03", `could not obtain lock on row in relation "rlr"`)
	mustRun(t, b, "ROLLBACK")
	mustRun(t, b, "BEGIN")
	wantOne(t, b, "SELECT a FROM (SELECT * FROM rlr WHERE a = 3 FOR UPDATE NOWAIT) q", "3")
	if b.write == nil {
		t.Error("the nested clause gave the writer back")
	}
	mustRun(t, b, "ROLLBACK")

	mustRun(t, b, "BEGIN")
	done := blocked(t, b, "SELECT a FROM rlv WHERE a = 1 FOR UPDATE")
	mustRun(t, a, "COMMIT")
	ends(t, done)
	mustRun(t, b, "ROLLBACK")
}

// TestRowLockDrivenStatement: an UPDATE of a table with a trigger, which runs row by row in the driven loop, waits for a locked row
// as a plain UPDATE does, and the trigger's own write to another table waits in place.
func TestRowLockDrivenStatement(t *testing.T) {
	a, b := rowLockPair(t)
	runAll(t, a, "CREATE FUNCTION rl_trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.b := NEW.b + 1; INSERT INTO rlf VALUES (NEW.a, NEW.b); RETURN NEW; END $$",
		"CREATE TRIGGER rl_t BEFORE UPDATE ON rlr FOR EACH ROW EXECUTE FUNCTION rl_trg()")
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "SELECT * FROM rlr WHERE a = 1 FOR UPDATE")
	mustRun(t, b, "UPDATE rlr SET b = 0 WHERE a = 2") // another row
	mustRun(t, b, "BEGIN")
	done := blocked(t, b, "UPDATE rlr SET b = 0 WHERE a = 1")
	mustRun(t, a, "INSERT INTO rlf VALUES (100, 1)") // b gave the writer back
	mustRun(t, a, "COMMIT")
	ends(t, done)
	mustRun(t, b, "COMMIT")
	wantOne(t, b, "SELECT b FROM rlr WHERE a = 1", "1")
}
