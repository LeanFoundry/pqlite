package conc

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func ctxFor(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// wantError fails unless err is a server error with the SQLSTATE code and a
// message containing msg.
func wantError(t *testing.T, err error, code, msg string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("got %v (%T), want server error %s", err, err, code)
	}
	if pgErr.Code != code || !strings.Contains(pgErr.Message, msg) {
		t.Fatalf("got %s %q, want %s containing %q", pgErr.Code, pgErr.Message, code, msg)
	}
}

// setup creates the tables of the tests: counter holds one row n = 0, log is
// empty.
func setup(t *testing.T, c *pgconn.PgConn) {
	t.Helper()
	for _, sql := range []string{
		"CREATE TABLE counter (n integer)",
		"INSERT INTO counter VALUES (0)",
		"CREATE TABLE log (v integer)",
	} {
		if err := harness.Exec(ctxFor(t, 15*time.Second), c, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

// queryInt runs a query that returns one integer.
func queryInt(t *testing.T, c *pgconn.PgConn, sql string) int {
	t.Helper()
	results, err := c.Exec(ctxFor(t, 15*time.Second), sql).ReadAll()
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 {
		t.Fatalf("%s: want one row", sql)
	}
	n, err := strconv.Atoi(string(results[0].Rows[0][0]))
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// holdWriter starts a transaction on a new session that has written, so it
// holds the writer lock until the returned function rolls it back.
func holdWriter(t *testing.T, srv *harness.Server) (release func()) {
	t.Helper()
	c, err := srv.Connect(ctxFor(t, 15*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	for _, sql := range []string{"BEGIN", "INSERT INTO log VALUES (-1)"} {
		if err := harness.Exec(ctxFor(t, 15*time.Second), c, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	return func() {
		t.Helper()
		if err := harness.Exec(ctxFor(t, 15*time.Second), c, "ROLLBACK"); err != nil {
			t.Fatalf("ROLLBACK: %v", err)
		}
	}
}

func TestSession129Refused(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 128)
	c, err := srv.Connect(ctxFor(t, 15*time.Second))
	if err == nil {
		c.Close(context.Background())
		t.Fatal("session 129 connected")
	}
	wantError(t, err, "53300", "too many clients")

	// A closed session frees its place. The server notices the close on its
	// own, so the new connection may need a moment.
	conns[0].Close(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err = srv.Connect(ctxFor(t, 15*time.Second))
		if err == nil {
			c.Close(context.Background())
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no connection 5 s after a session closed: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestConcurrentWritesDoNotOverlap(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 128)
	setup(t, conns[0])
	start := make(chan struct{})
	errs := make([]error, len(conns))
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			// One implicit transaction: the INSERT logs the counter value that
			// this session's UPDATE made, so overlapping writers would log
			// the same value twice or lose an update.
			errs[i] = harness.Exec(ctxFor(t, 60*time.Second), c,
				"UPDATE counter SET n = n + 1; INSERT INTO log SELECT n FROM counter")
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("session %d: %v", i, err)
		}
	}
	if t.Failed() {
		return
	}

	if n := queryInt(t, conns[0], "SELECT n FROM counter"); n != len(conns) {
		t.Errorf("counter is %d, want %d: an update was lost", n, len(conns))
	}
	for q, want := range map[string]int{
		"SELECT count(*) FROM log":          len(conns),
		"SELECT count(DISTINCT v) FROM log": len(conns),
		"SELECT min(v) FROM log":            1,
		"SELECT max(v) FROM log":            len(conns),
	} {
		if n := queryInt(t, conns[0], q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

func TestLockTimeout(t *testing.T) {
	const limit = 2 * time.Second
	srv := harness.Start(t, "lock_timeout=2s")
	c, err := srv.Connect(ctxFor(t, 15*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) })
	setup(t, c)
	release := holdWriter(t, srv)

	begin := time.Now()
	err = harness.Exec(ctxFor(t, 30*time.Second), c, "UPDATE counter SET n = n + 1")
	elapsed := time.Since(begin)
	wantError(t, err, "55P03", "lock timeout")
	if elapsed < limit*9/10 || elapsed > limit*11/10 {
		t.Errorf("55P03 after %v, want within 10%% of %v", elapsed, limit)
	}

	release()
	if err := harness.Exec(ctxFor(t, 15*time.Second), c, "UPDATE counter SET n = n + 1"); err != nil {
		t.Errorf("write after the lock was released: %v", err)
	}
	// The timed-out waiter left the queue: only the update above ran.
	if n := queryInt(t, c, "SELECT n FROM counter"); n != 1 {
		t.Errorf("counter is %d, want 1: the timed-out write ran", n)
	}
}

func TestStatementTimeout(t *testing.T) {
	srv := harness.Start(t, "statement_timeout=1s")
	c := srv.ConnectN(t, 1)[0]
	begin := time.Now()
	err := harness.Exec(ctxFor(t, 30*time.Second), c, "SELECT pqlite_test_read(10000)")
	elapsed := time.Since(begin)
	wantError(t, err, "57014", "statement timeout")
	if elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
		t.Errorf("57014 after %v, want about 1s", elapsed)
	}
	if err := harness.Exec(ctxFor(t, 15*time.Second), c, "SELECT 1"); err != nil {
		t.Errorf("session after the timeout: %v", err)
	}
}

// cancelAfterDelay runs sql on c, sends a cancel request 500 ms later, and
// returns how long the cancel took to end it and the statement's error.
func cancelAfterDelay(t *testing.T, c *pgconn.PgConn, sql string) (time.Duration, error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- harness.Exec(ctxFor(t, 30*time.Second), c, sql) }()
	time.Sleep(500 * time.Millisecond)
	cancelled := time.Now()
	if err := c.CancelRequest(ctxFor(t, 15*time.Second)); err != nil {
		t.Fatalf("cancel request: %v", err)
	}
	select {
	case err := <-done:
		return time.Since(cancelled), err
	case <-time.After(10 * time.Second):
		t.Fatalf("%q still running 10 s after the cancel request", sql)
		return 0, nil
	}
}

func TestCancelRunningStatement(t *testing.T) {
	srv := harness.Start(t)
	c := srv.ConnectN(t, 1)[0]
	took, err := cancelAfterDelay(t, c, "SELECT pqlite_test_read(30000)")
	wantError(t, err, "57014", "user request")
	if took > 2*time.Second {
		t.Errorf("cancel took %v to end the statement", took)
	}
	if err := harness.Exec(ctxFor(t, 15*time.Second), c, "SELECT 1"); err != nil {
		t.Errorf("session after the cancel: %v", err)
	}
}

func TestCancelQueuedStatement(t *testing.T) {
	srv := harness.Start(t)
	c := srv.ConnectN(t, 1)[0]
	setup(t, c)
	release := holdWriter(t, srv)
	took, err := cancelAfterDelay(t, c, "UPDATE counter SET n = n + 1")
	wantError(t, err, "57014", "user request")
	if took > 2*time.Second {
		t.Errorf("cancel took %v to end the statement", took)
	}
	if err := harness.Exec(ctxFor(t, 15*time.Second), c, "SELECT 1"); err != nil {
		t.Errorf("session after the cancel: %v", err)
	}

	// A cancelled waiter has left the queue: once the lock is free, the
	// cancelled session writes at once, and only that write has run.
	release()
	if err := harness.Exec(ctxFor(t, 5*time.Second), c, "UPDATE counter SET n = n + 1"); err != nil {
		t.Errorf("write on the cancelled session after the lock was released: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := queryInt(t, c, "SELECT n FROM counter"); n != 1 {
		t.Errorf("counter is %d, want 1: the cancelled write ran as well", n)
	}
}
