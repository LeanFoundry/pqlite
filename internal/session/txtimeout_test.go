package session

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	txTimeoutMsg = "terminating connection due to transaction timeout"
	slowQuery    = "SELECT count(*) FROM tt_t x, tt_t y, tt_t z, tt_t w, tt_t v" // 10^10 rows: far longer than any timeout here
)

// openSlow opens a session and creates tt_t, 100 rows for slowQuery.
func openSlow(t *testing.T) *Session {
	t.Helper()
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE tt_t (a integer)")
	var rows []string
	for i := 0; i < 100; i++ {
		rows = append(rows, fmt.Sprintf("(%d)", i))
	}
	mustRun(t, s, "INSERT INTO tt_t VALUES "+strings.Join(rows, ","))
	return s
}

// runSlow runs sql with a cancel after 3 s, so that a timeout that does not work shows as the wrong error and
// not as a hung test.
func runSlow(s *Session, sql string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.Simple(ctx, sql, &capture{})
}

// wantTxTimeout checks that err is the FATAL of transaction_timeout and that it came about want after start, the
// time before the statement that started the timer. A late start of the test cannot fail the lower bound.
func wantTxTimeout(t *testing.T, start time.Time, err error, want time.Duration) {
	t.Helper()
	pe := wantErr(t, err, "25P04", txTimeoutMsg)
	if pe.Severity != "FATAL" {
		t.Errorf("severity %s, want FATAL", pe.Severity)
	}
	if took := time.Since(start); took < want-10*time.Millisecond || took > want+2*time.Second {
		t.Errorf("the timeout came after %v, want about %v", took, want)
	}
}

// wantIdle checks IdleTimeout: its wait is between lo and hi, and tx says which timeout it is.
func wantIdle(t *testing.T, s *Session, what string, lo, hi time.Duration, tx bool) {
	t.Helper()
	d, gotTx := s.IdleTimeout()
	if d < lo || d > hi || gotTx != tx {
		t.Errorf("%s: IdleTimeout = %v, %v; want between %v and %v, %v", what, d, gotTx, lo, hi, tx)
	}
}

// The timer of a transaction block runs from BEGIN, and a statement that is still running at the deadline ends
// the connection with FATAL 25P04 (postgres.c:3495-3505). The transaction is rolled back and the writer freed.
func TestTransactionTimeoutRunningStatement(t *testing.T) {
	s := openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 150")
	start := time.Now()
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO tt_t VALUES (1000)")
	if s.write == nil {
		t.Fatal("the INSERT did not take the writer")
	}
	wantTxTimeout(t, start, runSlow(s, slowQuery), 150*time.Millisecond)
	s.Close()
	if s.write != nil || s.pin != nil || s.unnamedPortal != nil || len(s.portals) != 0 {
		t.Errorf("after Close: writer %v, pin %v, portals %v %d", s.write != nil, s.pin != nil, s.unnamedPortal != nil, len(s.portals))
	}
}

// The deadline is that of the transaction, not of the statement: time spent in earlier statements counts.
func TestTransactionTimeoutCountsFromBegin(t *testing.T) {
	s := openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 300")
	start := time.Now()
	mustRun(t, s, "BEGIN")
	time.Sleep(200 * time.Millisecond)
	wantTxTimeout(t, start, runSlow(s, slowQuery), 300*time.Millisecond)
}

// Idle in a block: IdleTimeout gives the time left and says that it is the transaction's.
func TestTransactionTimeoutIdleInBlock(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 400")
	wantIdle(t, s, "outside a transaction", 0, 0, false)
	mustRun(t, s, "BEGIN")
	wantIdle(t, s, "idle in a block", 100*time.Millisecond, 400*time.Millisecond, true)
	time.Sleep(100 * time.Millisecond)
	wantIdle(t, s, "after 100 ms", time.Nanosecond, 300*time.Millisecond, true)
	time.Sleep(300 * time.Millisecond)
	wantIdle(t, s, "past the deadline", time.Nanosecond, time.Nanosecond, true)
}

// An error in a block without savepoints aborts the transaction (AbortTransaction, xact.c:3545), which stops the
// timer (xact.c:2836): the failed block lives on until ROLLBACK, under the idle-in-transaction timeout (the
// timer is armed as that is shorter than transaction_timeout).
func TestTransactionTimeoutFailedBlock(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 300")
	mustRun(t, s, "SET idle_in_transaction_session_timeout = 200")
	mustRun(t, s, "BEGIN")
	run(s, "SELECT 1/0")
	if s.TxStatus() != 'E' {
		t.Fatalf("status %c, want E", s.TxStatus())
	}
	wantIdle(t, s, "in a failed block", 100*time.Millisecond, 200*time.Millisecond, false)
	time.Sleep(400 * time.Millisecond)
	wantIdle(t, s, "in a failed block past the deadline", 100*time.Millisecond, 200*time.Millisecond, false)
	mustRun(t, s, "ROLLBACK")
}

// With a savepoint the error aborts only the subtransaction: the timer of the transaction runs on, also after
// ROLLBACK TO has ended the failed state.
func TestTransactionTimeoutFailedBlockWithSavepoint(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 400")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	run(s, "SELECT 1/0")
	if s.TxStatus() != 'E' {
		t.Fatalf("status %c, want E", s.TxStatus())
	}
	wantIdle(t, s, "in a failed subtransaction", time.Nanosecond, 400*time.Millisecond, true)
	mustRun(t, s, "ROLLBACK TO a")
	wantIdle(t, s, "after ROLLBACK TO", time.Nanosecond, 400*time.Millisecond, true)
}

// COMMIT and ROLLBACK stop the timer; the next transaction starts its own.
func TestTransactionTimeoutStopsAtEnd(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 300")
	for _, end := range []string{"COMMIT", "ROLLBACK"} {
		mustRun(t, s, "BEGIN")
		time.Sleep(100 * time.Millisecond)
		mustRun(t, s, end)
		wantIdle(t, s, "after "+end, 0, 0, false)
	}
	mustRun(t, s, "BEGIN")
	wantIdle(t, s, "a new block", 150*time.Millisecond, 300*time.Millisecond, true)
}

// An implicit transaction has the timer too: one simple Query, a string of statements, and an extended-protocol
// group up to Sync (xact.c:2230).
func TestTransactionTimeoutImplicit(t *testing.T) {
	s := openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 150")
	start := time.Now()
	wantTxTimeout(t, start, runSlow(s, slowQuery), 150*time.Millisecond)

	s = openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 150")
	start = time.Now()
	wantTxTimeout(t, start, runSlow(s, "SELECT 1; SELECT 2; "+slowQuery), 150*time.Millisecond)

	s = openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 300")
	start = time.Now()
	mustParse(t, s, "fast", "SELECT 1")
	mustParse(t, s, "slow", slowQuery)
	mustBind(t, s, "", "fast")
	mustExec(t, s, "")
	wantIdle(t, s, "between Executes", 50*time.Millisecond, 300*time.Millisecond, true)
	time.Sleep(100 * time.Millisecond)
	mustBind(t, s, "", "slow")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := s.Execute(ctx, "", 0, &capture{})
	wantTxTimeout(t, start, err, 300*time.Millisecond)
	s.Close()
}

// SET inside a transaction starts the timer from the SET if none runs, leaves a running one alone and stops it
// with 0 (assign_transaction_timeout, postgres.c:3602).
func TestTransactionTimeoutSetInTransaction(t *testing.T) {
	s := openSlow(t)
	mustRun(t, s, "BEGIN")
	wantIdle(t, s, "no timeout set", 59*time.Second, 61*time.Second, false) // idle_in_transaction_session_timeout
	mustRun(t, s, "SET transaction_timeout = 400")
	wantIdle(t, s, "started by SET", 200*time.Millisecond, 400*time.Millisecond, true)
	time.Sleep(100 * time.Millisecond)
	mustRun(t, s, "SET transaction_timeout = 5000")
	wantIdle(t, s, "a running timer is not restarted", time.Nanosecond, 300*time.Millisecond, true)
	mustRun(t, s, "SET transaction_timeout = 0")
	wantIdle(t, s, "stopped by 0", 59*time.Second, 61*time.Second, false)
	start := time.Now()
	mustRun(t, s, "SET transaction_timeout = 150")
	wantTxTimeout(t, start, runSlow(s, slowQuery), 150*time.Millisecond)
}

// A SET in the implicit transaction of a query string starts the timer for the rest of the string, and COMMIT stops
// it.
func TestTransactionTimeoutSetInImplicit(t *testing.T) {
	s := openSlow(t)
	start := time.Now()
	wantTxTimeout(t, start, runSlow(s, "SET transaction_timeout = 150; "+slowQuery), 150*time.Millisecond)
	s = open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 150")
	wantIdle(t, s, "after the string", 0, 0, false)
}

// ROLLBACK TO restores the settings in the aborted state of the subtransaction, so assign_transaction_timeout does
// nothing (postgres.c:3607): it neither starts a timer nor stops one. A timer that SET 0 stopped stays stopped when
// ROLLBACK TO brings the old value back, and a timer that a SET started in the savepoint runs on, ignored while the
// value is 0 (postgres.c:3499).
func TestTransactionTimeoutRollbackToSavepoint(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 300")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	mustRun(t, s, "SET transaction_timeout = 0")
	wantIdle(t, s, "after SET 0", 59*time.Second, 61*time.Second, false)
	mustRun(t, s, "ROLLBACK TO a")
	if got := show(t, s, "transaction_timeout"); got != "300ms" {
		t.Errorf("transaction_timeout = %q after ROLLBACK TO, want 300ms", got)
	}
	time.Sleep(400 * time.Millisecond)
	wantIdle(t, s, "after ROLLBACK TO", 0, 0, false) // the idle timer is not armed under transaction_timeout = 300
	mustRun(t, s, "COMMIT")

	mustRun(t, s, "SET transaction_timeout = 0")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	mustRun(t, s, "SET transaction_timeout = 100")
	mustRun(t, s, "ROLLBACK TO a")
	time.Sleep(200 * time.Millisecond)
	wantIdle(t, s, "a timer that runs under the value 0", 59*time.Second, 61*time.Second, false)
	mustRun(t, s, "SET transaction_timeout = 5000")
	wantIdle(t, s, "the timer that runs on", time.Nanosecond, time.Nanosecond, true)
}

// The error undoes the settings of the savepoint in the aborted state of the subtransaction, so
// assign_transaction_timeout does nothing there either (postgres.c:3607): a timer that SET 0 stopped stays stopped
// when the error brings the old value back, and a timer that a SET started in the savepoint is ignored while the
// value is 0 again.
func TestTransactionTimeoutErrorInSavepoint(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 300")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	mustRun(t, s, "SET transaction_timeout = 0")
	run(s, "SELECT 1/0")
	if got := s.intVal(transactionTimeout); got != 300 {
		t.Errorf("transaction_timeout = %d after the error, want 300", got)
	}
	wantIdle(t, s, "after the error", 0, 0, false) // stopped by SET 0, and not started by the undo
	mustRun(t, s, "ROLLBACK TO a")
	mustRun(t, s, "COMMIT")

	mustRun(t, s, "SET transaction_timeout = 0")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	mustRun(t, s, "SET transaction_timeout = 100")
	run(s, "SELECT 1/0")
	time.Sleep(200 * time.Millisecond)
	wantIdle(t, s, "a timer that runs under the value 0", 59*time.Second, 61*time.Second, false)
}

// idle_in_transaction_session_timeout and statement_timeout are armed only when shorter than a transaction_timeout
// that is not 0 (postgres.c:4582, 5218).
func TestTransactionTimeoutAgainstOtherTimeouts(t *testing.T) {
	s := openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 1000")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET idle_in_transaction_session_timeout = 300")
	wantIdle(t, s, "idle timeout shorter", 200*time.Millisecond, 300*time.Millisecond, false)
	mustRun(t, s, "SET idle_in_transaction_session_timeout = 1000")
	wantIdle(t, s, "idle timeout equal", 500*time.Millisecond, 1000*time.Millisecond, true)
	mustRun(t, s, "SET idle_in_transaction_session_timeout = 5000")
	wantIdle(t, s, "idle timeout longer", 500*time.Millisecond, 1000*time.Millisecond, true)
	mustRun(t, s, "SET transaction_timeout = 0")
	wantIdle(t, s, "no transaction timeout", 4*time.Second, 5*time.Second, false)
	mustRun(t, s, "ROLLBACK")

	// Armed, as it is shorter than the timeout, but the time left of the transaction is shorter still.
	mustRun(t, s, "SET idle_in_transaction_session_timeout = 600")
	mustRun(t, s, "SET transaction_timeout = 700")
	mustRun(t, s, "BEGIN")
	time.Sleep(300 * time.Millisecond)
	wantIdle(t, s, "idle timeout shorter than the timeout", time.Nanosecond, 400*time.Millisecond, true)
	mustRun(t, s, "ROLLBACK")

	mustRun(t, s, "SET transaction_timeout = 1000")
	mustRun(t, s, "SET statement_timeout = 150")
	start := time.Now()
	wantErr(t, runSlow(s, slowQuery), "57014", "canceling statement due to statement timeout")
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("statement_timeout took %v", took)
	}
	mustRun(t, s, "SET statement_timeout = 1000")
	start = time.Now()
	wantTxTimeout(t, start, runSlow(s, slowQuery), 1000*time.Millisecond)

	s = openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 150")
	mustRun(t, s, "SET statement_timeout = 5000")
	start = time.Now()
	wantTxTimeout(t, start, runSlow(s, slowQuery), 150*time.Millisecond)
}

// A block with a savepoint keeps the writer after an error; the FATAL's Close frees it.
func TestTransactionTimeoutCloseReleasesWriter(t *testing.T) {
	s := openSlow(t)
	mustRun(t, s, "SET transaction_timeout = 150")
	start := time.Now()
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SAVEPOINT a")
	mustRun(t, s, "INSERT INTO tt_t VALUES (1000)")
	wantTxTimeout(t, start, runSlow(s, slowQuery), 150*time.Millisecond)
	if s.write == nil {
		t.Fatal("the failed block with a savepoint does not hold the writer, so the test proves nothing")
	}
	s.Close()
	if s.write != nil {
		t.Error("Close left the writer held")
	}
}

// A statement that finds the deadline passed ends the connection with the FATAL before it runs, also one that never
// looks at its context: SET, SHOW, the end of the block, and a statement that a failed block refuses. The statements
// would fail with other errors if they ran (invalid values, an unknown setting), and a refused one with 25P02.
func TestTransactionTimeoutExpiredBeforeStatement(t *testing.T) {
	for _, sql := range []string{"SET work_mem = 'bogus'", "SHOW no_such_setting", "SELECT 1", "ROLLBACK", "COMMIT"} {
		t.Run(sql, func(t *testing.T) {
			s, start := openExpired(t, "BEGIN")
			_, err := run(s, sql)
			wantTxTimeout(t, start, err, 100*time.Millisecond)
		})
	}

	// With a savepoint the timer runs on in a failed block (see TestTransactionTimeoutFailedBlockWithSavepoint).
	t.Run("failed block", func(t *testing.T) {
		s, start := openExpired(t, "BEGIN", "SAVEPOINT a", "SELECT 1/0")
		_, err := run(s, "SELECT 1")
		wantTxTimeout(t, start, err, 100*time.Millisecond)
	})

	// A string of statements checks before each: the first one that finds the deadline passed ends the string.
	t.Run("string", func(t *testing.T) {
		s, start := openExpired(t, "BEGIN")
		c, err := run(s, "SET work_mem = '8MB'; SELECT 1")
		wantTxTimeout(t, start, err, 100*time.Millisecond)
		if len(c.tags) != 0 {
			t.Errorf("tags %v, want none", c.tags)
		}
	})

	// Before the deadline a SET runs.
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 5000")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET work_mem = '8MB'")
}

// openExpired opens a session with transaction_timeout = 100 ms, runs the statements (each may fail) and waits until
// the deadline has passed. It returns the time before the first statement.
func openExpired(t *testing.T, stmts ...string) (*Session, time.Time) {
	t.Helper()
	s := open(t, nil)
	mustRun(t, s, "SET transaction_timeout = 100")
	start := time.Now()
	for _, st := range stmts {
		run(s, st)
	}
	time.Sleep(200 * time.Millisecond)
	return s, start
}

// Parse, Bind and Execute check the deadline too.
func TestTransactionTimeoutExpiredExtended(t *testing.T) {
	t.Run("Parse", func(t *testing.T) {
		s, start := openExpired(t, "BEGIN")
		wantTxTimeout(t, start, parse(s, "late", "SHOW work_mem"), 100*time.Millisecond)
	})
	t.Run("Bind", func(t *testing.T) {
		s := open(t, nil)
		mustRun(t, s, "SET transaction_timeout = 100")
		start := time.Now()
		mustRun(t, s, "BEGIN")
		mustParse(t, s, "show", "SHOW work_mem")
		time.Sleep(200 * time.Millisecond)
		wantTxTimeout(t, start, bindTo(s, "p", "show"), 100*time.Millisecond)
	})
	t.Run("Execute", func(t *testing.T) {
		s := open(t, nil)
		mustRun(t, s, "SET transaction_timeout = 100")
		start := time.Now()
		mustRun(t, s, "BEGIN")
		mustParse(t, s, "set", "SET work_mem = 'bogus'")
		mustBind(t, s, "p", "set")
		time.Sleep(200 * time.Millisecond)
		_, err := execPortal(s, "p")
		wantTxTimeout(t, start, err, 100*time.Millisecond)
	})
}
