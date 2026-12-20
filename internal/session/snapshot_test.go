package session

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// openN opens n sessions on one handler whose pool has two read slots.
func openN(t *testing.T, n int) []*Session {
	t.Helper()
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	out := make([]*Session, n)
	for i := range out {
		sess, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(sess.Close)
		out[i] = sess.(*Session)
	}
	return out
}

// freeReadSlots counts the read slots that s's scheduler gives at once; the pool has two.
func freeReadSlots(t *testing.T, s *Session) int {
	t.Helper()
	var held []*sched.Lease[*sqlitex.Conn]
	for {
		l, err := s.sched.AcquireRead(context.Background(), sched.NoWait())
		if err != nil {
			break
		}
		held = append(held, l)
	}
	for _, l := range held {
		s.sched.Release(l)
	}
	return len(held)
}

func wantSlots(t *testing.T, s *Session, when string, want int) {
	t.Helper()
	if got := freeReadSlots(t, s); got != want {
		t.Errorf("%s: %d free read slots, want %d", when, got, want)
	}
}

// rrCount is the one value of SELECT count(*) FROM rr_t.
func rrCount(t *testing.T, s *Session) string {
	t.Helper()
	return rowsOf(t, s, "SELECT count(*) FROM rr_t")[0]
}

// openRR opens two sessions and a table of one row.
func openRR(t *testing.T) (a, b *Session) {
	t.Helper()
	s := openN(t, 2)
	mustRun(t, s[0], "CREATE TABLE rr_t (a integer); INSERT INTO rr_t VALUES (1)")
	return s[0], s[1]
}

// A READ UNCOMMITTED or READ COMMITTED transaction takes a snapshot per statement; a REPEATABLE READ or
// SERIALIZABLE one keeps the snapshot of its first, as GetTransactionSnapshot does (snapmgr.c:271-293).
func TestRepeatableReadSnapshot(t *testing.T) {
	for _, c := range []struct {
		level string
		want  string // the count the second query sees, after another session inserted a row
	}{
		{"READ UNCOMMITTED", "2"},
		{"READ COMMITTED", "2"},
		{"REPEATABLE READ", "1"},
		{"SERIALIZABLE", "1"},
	} {
		t.Run(c.level, func(t *testing.T) {
			a, b := openRR(t)
			mustRun(t, a, "BEGIN ISOLATION LEVEL "+c.level)
			if got := rrCount(t, a); got != "1" {
				t.Fatalf("first query: %s, want 1", got)
			}
			mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
			if got := rrCount(t, a); got != c.want {
				t.Errorf("after the other commit: %s, want %s", got, c.want)
			}
			if got := rrCount(t, a); got != c.want {
				t.Errorf("a third query: %s, want %s", got, c.want)
			}
			mustRun(t, a, "COMMIT")
			if got := rrCount(t, a); got != "2" {
				t.Errorf("after COMMIT: %s, want 2", got)
			}
		})
	}
}

// Until the first query the transaction has no snapshot: SET, SHOW and BEGIN take none (U6).
func TestRepeatableReadBeforeFirstQuery(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	mustRun(t, a, "SET application_name = 'x'")
	mustRun(t, a, "SHOW work_mem")
	mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
	if got := rrCount(t, a); got != "2" {
		t.Errorf("first query after the other commit: %s, want 2", got)
	}
	mustRun(t, b, "INSERT INTO rr_t VALUES (3)")
	if got := rrCount(t, a); got != "2" {
		t.Errorf("second query: %s, want 2", got)
	}
	mustRun(t, a, "COMMIT")
}

// The catalog is pinned with the data: a table created after the first query does not exist in the
// transaction.
func TestRepeatableReadCatalog(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	rrCount(t, a)
	mustRun(t, b, "CREATE TABLE rr_new (a integer)")
	_, err := run(a, "SELECT * FROM rr_new")
	wantErr(t, err, "42P01", `relation "rr_new" does not exist`)
	mustRun(t, a, "ROLLBACK")
	mustRun(t, a, "SELECT * FROM rr_new")
}

// The extended protocol takes the same snapshot: Execute of two portals in one block sees one state.
func TestRepeatableReadExtended(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	mustParse(t, a, "s", "SELECT count(*) FROM rr_t")
	mustBind(t, a, "p1", "s")
	if got := mustExec(t, a, "p1").sets[0].rows[0][0]; got != "1" {
		t.Fatalf("first Execute: %s, want 1", got)
	}
	mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
	mustBind(t, a, "p2", "s")
	if got := mustExec(t, a, "p2").sets[0].rows[0][0]; got != "1" {
		t.Errorf("second Execute: %s, want 1", got)
	}
	mustRun(t, a, "ROLLBACK")
}

// A write after a snapshot that another commit has left behind fails with 40001, and the block is failed. The
// read slot goes with the end of the block.
func TestRepeatableReadStaleUpgrade(t *testing.T) {
	for _, level := range []string{"REPEATABLE READ", "SERIALIZABLE"} {
		t.Run(level, func(t *testing.T) {
			a, b := openRR(t)
			mustRun(t, a, "BEGIN ISOLATION LEVEL "+level)
			rrCount(t, a)
			wantSlots(t, a, "pinned", 1)
			mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
			_, err := run(a, "INSERT INTO rr_t VALUES (3)")
			wantErr(t, err, "40001", "could not serialize access due to concurrent update")
			if a.TxStatus() != 'E' || a.write != nil {
				t.Errorf("status %c, writer held %v, want E and false", a.TxStatus(), a.write != nil)
			}
			_, err = run(a, "SELECT 1")
			wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
			wantSlots(t, a, "after the error", 2)
			mustRun(t, a, "ROLLBACK")
			if got := rrCount(t, a); got != "2" {
				t.Errorf("after ROLLBACK: %s, want 2 (the insert of the other session only)", got)
			}
			// The writer is free: both sessions write.
			mustRun(t, a, "INSERT INTO rr_t VALUES (4)")
			mustRun(t, b, "INSERT INTO rr_t VALUES (5)")
		})
	}
}

// DDL takes the same stale check, and so does a SELECT that writes (nextval).
func TestRepeatableReadStaleUpgradeKinds(t *testing.T) {
	for _, write := range []string{"UPDATE rr_t SET a = 9", "DELETE FROM rr_t", "CREATE TABLE rr_x (a integer)", "SELECT nextval('rr_seq')"} {
		t.Run(write, func(t *testing.T) {
			a, b := openRR(t)
			mustRun(t, a, "CREATE SEQUENCE rr_seq")
			mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
			rrCount(t, a)
			mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
			_, err := run(a, write)
			wantErr(t, err, "40001", "could not serialize access due to concurrent update")
			mustRun(t, a, "ROLLBACK")
		})
	}
}

// A write that no other commit has overtaken takes the writer: the transaction sees its own rows, and the
// read slot is free again.
func TestRepeatableReadUpgrade(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	if got := rrCount(t, a); got != "1" {
		t.Fatalf("first query: %s, want 1", got)
	}
	if a.pin == nil {
		t.Fatal("the first query did not pin a read slot")
	}
	mustRun(t, a, "INSERT INTO rr_t VALUES (2)")
	if a.pin != nil || a.write == nil {
		t.Errorf("after the write: pin %v, writer held %v, want no pin and the writer", a.pin != nil, a.write != nil)
	}
	wantSlots(t, a, "after the upgrade", 2)
	if got := rrCount(t, a); got != "2" {
		t.Errorf("the transaction's own row: %s, want 2", got)
	}
	// The writer is held: the other session sees nothing yet.
	if got := rrCount(t, b); got != "1" {
		t.Errorf("the other session before COMMIT: %s, want 1", got)
	}
	mustRun(t, a, "COMMIT")
	if got := rrCount(t, b); got != "2" {
		t.Errorf("the other session after COMMIT: %s, want 2", got)
	}
}

// A write that is the first statement of the transaction plans on a snapshot that no client has seen, so a
// commit that came between BEGIN and it is no conflict; neither is one that overtakes its wait for the writer.
func TestRepeatableReadWriteFirst(t *testing.T) {
	for _, first := range []string{"INSERT INTO rr_t VALUES (3)", "CREATE TABLE rr_x (a integer)"} {
		t.Run(first, func(t *testing.T) {
			a, b := openRR(t)
			mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
			mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
			mustRun(t, a, first)
			if a.pin != nil || a.write == nil {
				t.Errorf("pin %v, writer held %v, want no pin and the writer", a.pin != nil, a.write != nil)
			}
			wantSlots(t, a, "after the write", 2)
			if first[0] == 'I' && rrCount(t, a) != "3" {
				t.Errorf("the writer's view: %s, want 3", rrCount(t, a))
			}
			mustRun(t, a, "COMMIT")
		})
	}
}

// A read-only transaction never takes the writer, at any level.
func TestRepeatableReadReadOnly(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY")
	for i := 0; i < 3; i++ {
		if got := rrCount(t, a); got != "1" {
			t.Errorf("query %d: %s, want 1", i, got)
		}
		if a.write != nil {
			t.Fatalf("query %d took the writer", i)
		}
		mustRun(t, b, fmt.Sprintf("INSERT INTO rr_t VALUES (%d)", i+10))
	}
	_, err := run(a, "INSERT INTO rr_t VALUES (99)")
	wantErr(t, err, "25006", "cannot execute INSERT in a read-only transaction")
	if a.write != nil {
		t.Error("the refused INSERT took the writer")
	}
	mustRun(t, a, "ROLLBACK")
	wantSlots(t, a, "after ROLLBACK", 2)
}

// DEFERRABLE changes nothing (D5).
func TestRepeatableReadDeferrable(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL SERIALIZABLE READ ONLY DEFERRABLE")
	rrCount(t, a)
	mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
	if got := rrCount(t, a); got != "1" {
		t.Errorf("after the other commit: %s, want 1", got)
	}
	mustRun(t, a, "COMMIT")
}

// The read slot is free after every end of the transaction.
func TestRepeatableReadReleasesSlot(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(t *testing.T, a *Session)
	}{
		{"COMMIT", func(t *testing.T, a *Session) { mustRun(t, a, "COMMIT") }},
		{"ROLLBACK", func(t *testing.T, a *Session) { mustRun(t, a, "ROLLBACK") }},
		{"error then ROLLBACK", func(t *testing.T, a *Session) {
			if _, err := run(a, "SELECT 1/0"); err == nil {
				t.Fatal("no error")
			}
			wantSlots(t, a, "after the error", 2)
			mustRun(t, a, "ROLLBACK")
		}},
		{"error then COMMIT", func(t *testing.T, a *Session) {
			run(a, "SELECT 1/0")
			mustRun(t, a, "COMMIT")
		}},
		{"AbortTx", func(t *testing.T, a *Session) { a.AbortTx() }},
		{"Close", func(t *testing.T, a *Session) { a.Close() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, _ := openRR(t)
			mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
			rrCount(t, a)
			wantSlots(t, a, "pinned", 1)
			c.end(t, a)
			wantSlots(t, a, "after the end", 2)
			if a.pin != nil || a.pinSnap != nil {
				t.Error("the pin is still set")
			}
		})
	}
}

// An implicit transaction pins too, and the slot is free when its statement string ends, by commit or error.
func TestRepeatableReadImplicit(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "SET default_transaction_isolation = 'repeatable read'")
	mustRun(t, a, "SELECT count(*) FROM rr_t")
	wantSlots(t, a, "after a query", 2)
	// Two statements are one transaction: the second sees the snapshot of the first.
	beforeCommit = func(*Session) { wantSlots(t, a, "before the implicit commit", 1) }
	defer func() { beforeCommit = nil }()
	if got := mustRun(t, a, "SELECT count(*) FROM rr_t; SELECT count(*) FROM rr_t"); len(got.sets) != 2 {
		t.Errorf("%d result sets", len(got.sets))
	}
	beforeCommit = nil
	if _, err := run(a, "SELECT count(*) FROM rr_t; SELECT 1/0"); err == nil {
		t.Fatal("no error")
	}
	wantSlots(t, a, "after an error", 2)
	// A write after a read in one string is stale if another session committed between: no, here
	// nothing commits in between, so it works.
	mustRun(t, a, "SELECT count(*) FROM rr_t; INSERT INTO rr_t VALUES (7)")
	if got := rrCount(t, b); got != "2" {
		t.Errorf("after the implicit transaction: %s, want 2", got)
	}
}

// ROLLBACK TO does not drop the snapshot of the transaction, and an error inside a savepoint keeps it for the
// ROLLBACK TO that follows (the failed block of D3 holds what it has).
func TestRepeatableReadSavepoint(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	rrCount(t, a)
	mustRun(t, a, "SAVEPOINT sp")
	mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
	if got := rrCount(t, a); got != "1" {
		t.Errorf("in the savepoint: %s, want 1", got)
	}
	mustRun(t, a, "ROLLBACK TO sp")
	if got := rrCount(t, a); got != "1" {
		t.Errorf("after ROLLBACK TO: %s, want 1", got)
	}
	if _, err := run(a, "SELECT 1/0"); err == nil {
		t.Fatal("no error")
	}
	if a.TxStatus() != 'E' || a.pin == nil {
		t.Fatalf("status %c, pinned %v, want E and the pin kept", a.TxStatus(), a.pin != nil)
	}
	mustRun(t, a, "ROLLBACK TO sp")
	if got := rrCount(t, a); got != "1" {
		t.Errorf("after the error and ROLLBACK TO: %s, want 1", got)
	}
	// The stale write fails again and again, until the transaction ends.
	_, err := run(a, "INSERT INTO rr_t VALUES (3)")
	wantErr(t, err, "40001", "could not serialize access due to concurrent update")
	if a.pin == nil {
		t.Error("the 40001 in a block with a savepoint dropped the pin")
	}
	mustRun(t, a, "ROLLBACK TO sp")
	_, err = run(a, "INSERT INTO rr_t VALUES (3)")
	wantErr(t, err, "40001", "could not serialize access due to concurrent update")
	mustRun(t, a, "ROLLBACK")
	wantSlots(t, a, "after ROLLBACK", 2)
}

// A savepoint that is made before the snapshot and rolled back after the upgrade works on the writer.
func TestRepeatableReadSavepointUpgrade(t *testing.T) {
	a, _ := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	mustRun(t, a, "SAVEPOINT sp")
	rrCount(t, a)
	mustRun(t, a, "INSERT INTO rr_t VALUES (2)")
	mustRun(t, a, "ROLLBACK TO sp")
	if got := rrCount(t, a); got != "1" {
		t.Errorf("after ROLLBACK TO: %s, want 1", got)
	}
	mustRun(t, a, "COMMIT")
}

// A transaction that needs a pin waits for one when the pool's pins (all slots but one) are taken, and obeys
// lock_timeout, statement_timeout and a cancel as any wait for a slot does (U8). The slot that is not for pins
// serves the statements of every other session meanwhile.
func TestRepeatableReadPinLimit(t *testing.T) {
	s := openN(t, 3)
	mustRun(t, s[0], "CREATE TABLE rr_t (a integer)")
	p, q, c := s[0], s[1], s[2]
	mustRun(t, p, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	rrCount(t, p)
	mustRun(t, q, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	wantSlots(t, c, "one pin", 1)

	mustRun(t, q, "SET lock_timeout = 50")
	start := time.Now()
	_, err := run(q, "SELECT 1 FROM rr_t")
	wantErr(t, err, "55P03", "canceling statement due to lock timeout")
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("lock_timeout took %v", d)
	}
	mustRun(t, q, "ROLLBACK")
	mustRun(t, q, "SET lock_timeout = 0")

	mustRun(t, q, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	mustRun(t, q, "SET statement_timeout = 50")
	_, err = run(q, "SELECT 1 FROM rr_t")
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	mustRun(t, q, "ROLLBACK")
	mustRun(t, q, "SET statement_timeout = 0")

	mustRun(t, q, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	err = q.Simple(ctx, "SELECT 1 FROM rr_t", &capture{})
	wantErr(t, err, "57014", "canceling statement due to user request")
	mustRun(t, q, "ROLLBACK")

	// The statements of a third session, which plan on a read slot, run.
	mustRun(t, c, "SELECT 1 FROM rr_t")
	mustRun(t, c, "INSERT INTO rr_t VALUES (1)")

	// The pin comes with the end of the pinned transaction.
	mustRun(t, q, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	done := make(chan error, 1)
	go func() { _, err := run(q, "SELECT 1 FROM rr_t"); done <- err }()
	time.Sleep(50 * time.Millisecond)
	mustRun(t, p, "COMMIT")
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the waiting query: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting query did not get the released pin")
	}
	mustRun(t, q, "ROLLBACK")
	wantSlots(t, c, "after both ended", 2)
}

// A statement that Describe or Parse analysed on the pinned catalog is checked again once the pin has ended:
// the DDL that came after the pin is what the statement meets then (RevalidateCachedQuery, plancache.c:1780).
func TestRepeatableReadRevalidateAfterPin(t *testing.T) {
	a, b := openRR(t)
	mustParse(t, a, "s", "SELECT * FROM rr_t")
	mustSync(t, a)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	rrCount(t, a)
	mustRun(t, b, "ALTER TABLE rr_t ADD COLUMN c integer")
	if got := describe(t, a, "s"); len(got.cols) != 1 {
		t.Errorf("Describe in the pinned snapshot: %v, want one column", got.cols)
	}
	mustRun(t, a, "COMMIT")
	_, _, _, err := a.DescribeStatement(context.Background(), "s")
	wantErr(t, err, "0A000", "cached plan must not change result type")
}

// A write whose transaction has read no data on the pin is no conflict: Parse, Describe and the lookups of the
// catalog take the pin but show the client nothing. Once a statement has read, a commit since is.
func TestRepeatableReadParseThenWrite(t *testing.T) {
	for _, c := range []struct {
		name  string
		read  bool
		stale bool
	}{
		{"parse only", false, false},
		{"after a query", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, b := openRR(t)
			mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
			if c.read {
				rrCount(t, a)
			}
			mustParse(t, a, "u", "UPDATE rr_t SET a = a + 1")
			describe(t, a, "u")
			if a.pin == nil {
				t.Fatal("Parse did not pin")
			}
			mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
			mustBind(t, a, "", "u")
			_, err := execPortal(a, "")
			if c.stale {
				wantErr(t, err, "40001", "could not serialize access due to concurrent update")
				mustRun(t, a, "ROLLBACK")
				return
			}
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if a.pin != nil || a.write == nil {
				t.Errorf("pin %v, writer held %v, want no pin and the writer", a.pin != nil, a.write != nil)
			}
			mustRun(t, a, "COMMIT")
		})
	}
}

// Statements that cannot run in a block say so before the stale check of the writer does.
func TestRepeatableReadPreventInBlock(t *testing.T) {
	for _, c := range []struct{ sql, msg string }{
		{"VACUUM rr_t", "VACUUM cannot run inside a transaction block"},
		{"CREATE INDEX CONCURRENTLY rr_i ON rr_t (a)", "CREATE INDEX CONCURRENTLY cannot run inside a transaction block"},
	} {
		t.Run(c.sql, func(t *testing.T) {
			a, b := openRR(t)
			mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
			rrCount(t, a)
			mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
			_, err := run(a, c.sql)
			wantErr(t, err, "25001", c.msg)
			mustRun(t, a, "ROLLBACK")
		})
	}
}

// U2: a SELECT that a cancel interrupts leaves the read transaction of the pin open; the snapshot is the same
// for the next statement.
func TestRepeatableReadCancelKeepsSnapshot(t *testing.T) {
	a, b := openRR(t)
	var rows []string
	for i := 0; i < 100; i++ {
		rows = append(rows, fmt.Sprintf("(%d)", i))
	}
	mustRun(t, a, "INSERT INTO rr_t VALUES "+strings.Join(rows, ","))
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	if got := rrCount(t, a); got != "101" {
		t.Fatalf("first query: %s, want 101", got)
	}
	mustRun(t, a, "SAVEPOINT sp") // a block without one drops the pin at the error
	mustRun(t, b, "INSERT INTO rr_t VALUES (500)")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	err := a.Simple(ctx, "SELECT count(*) FROM rr_t x, rr_t y, rr_t z, rr_t w", &capture{})
	wantErr(t, err, "57014", "canceling statement due to user request")
	if a.pin == nil || !a.pin.Conn.InTransaction() {
		t.Fatal("the cancel ended the read transaction of the pin")
	}
	mustRun(t, a, "ROLLBACK TO sp")
	if got := rrCount(t, a); got != "101" {
		t.Errorf("after ROLLBACK TO: %s, want 101", got)
	}
	mustRun(t, a, "ROLLBACK")
	if got := rrCount(t, a); got != "102" {
		t.Errorf("after ROLLBACK: %s, want 102", got)
	}
}

// If SQLite ended the read transaction anyway, the snapshot is gone and the transaction fails: no later statement
// takes a new snapshot in silence.
func TestRepeatableReadSnapshotLost(t *testing.T) {
	a, b := openRR(t)
	mustRun(t, a, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	rrCount(t, a)
	mustRun(t, b, "INSERT INTO rr_t VALUES (2)")
	if _, err := a.pin.Conn.Exec(context.Background(), "COMMIT"); err != nil {
		t.Fatalf("ending the read transaction: %v", err)
	}
	_, err := run(a, "SELECT count(*) FROM rr_t")
	wantErr(t, err, "40001", "could not serialize access: the snapshot of the transaction ended")
	if a.TxStatus() != 'E' {
		t.Errorf("status %c, want E", a.TxStatus())
	}
	mustRun(t, a, "ROLLBACK")
	wantSlots(t, a, "after ROLLBACK", 2)
	if got := rrCount(t, a); got != "2" {
		t.Errorf("after ROLLBACK: %s, want 2", got)
	}
}
