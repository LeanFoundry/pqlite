package sqlitex

import (
	"context"
	"database/sql/driver"
	"fmt"
	"math/rand"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

const interruptLimit = 100 * time.Millisecond

// skipLatency makes cancelRun check only that each cancel works, not how fast.
var skipLatency bool

var epoch = time.Now()

func nowNs() int64 { return int64(time.Since(epoch)) }

// cancelRun runs fn(ctx) runs times; fire(cancel) must cancel ctx at some point
// during fn (either from a timer started here when delay >= 0, or from inside fn
// via the returned trigger). It returns the largest time from cancel() to the return of fn.
func cancelRun(t *testing.T, name string, c *Conn, runs int, delay func(i int) time.Duration,
	fn func(ctx context.Context, trigger func()) error) time.Duration {
	t.Helper()
	var worst time.Duration
	var all []time.Duration
	for i := 0; i < runs; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		var firedAt atomic.Int64
		trigger := func() {
			firedAt.CompareAndSwap(0, nowNs())
			cancel()
		}
		if d := delay(i); d >= 0 {
			time.AfterFunc(d, trigger)
		}
		err := fn(ctx, trigger)
		returned := nowNs()
		cancel()
		fa := firedAt.Load()
		if fa == 0 {
			t.Fatalf("%s run %d: finished before it was cancelled (err=%v)", name, i, err)
		}
		wantErr(t, err, pgerr.QueryCanceled)
		lat := time.Duration(returned - fa)
		all = append(all, lat)
		if lat > worst {
			worst = lat
		}
		if got := scalar(t, c, "SELECT 1"); got != "1" {
			t.Fatalf("%s run %d: connection unusable after cancel", name, i)
		}
	}
	t.Logf("%s: cancel-to-return over %d runs: max %.2f ms %v", name, runs, float64(worst.Microseconds())/1000, all)
	if worst > interruptLimit && !skipLatency {
		t.Errorf("%s: interrupt took %v, limit %v", name, worst, interruptLimit)
	}
	return worst
}

func randDelay(rng *rand.Rand) func(int) time.Duration {
	return func(int) time.Duration { return time.Duration(50+rng.Intn(200)) * time.Millisecond }
}

// The four workloads of the work-package row: a scan, a callback loop, a write
// and a sort of 4,000,000 rows.

func TestInterruptScan(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	rng := rand.New(rand.NewSource(1))
	q := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<1000000000) SELECT count(*) FROM c"
	cancelRun(t, "scan", w, 5, randDelay(rng), func(ctx context.Context, _ func()) error {
		_, err := queryAll2(ctx, w, q)
		return err
	})
}

// A streaming scan: Next itself must notice the cancel.
func TestInterruptStreamingNext(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	q := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<3000000) SELECT x FROM c"
	cancelRun(t, "streaming Next", w, 5, func(int) time.Duration { return -1 },
		func(ctx context.Context, trigger func()) error {
			rows, err := w.Query(ctx, q)
			if err != nil {
				return err
			}
			defer rows.Close()
			dest := make([]driver.Value, 1)
			if err := rows.Next(dest); err != nil {
				return err
			}
			trigger()
			for {
				if err := rows.Next(dest); err != nil {
					return err
				}
			}
		})
}

func TestInterruptCallbackLoop(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE big(n INTEGER)")
	exec(t, w, "INSERT INTO big SELECT value FROM gs(1, 100000)")
	rng := rand.New(rand.NewSource(2))
	// 100,000 callbacks of 200 us would take 20 s uninterrupted.
	cancelRun(t, "many short callbacks", w, 5, randDelay(rng), func(ctx context.Context, _ func()) error {
		_, err := queryAll2(ctx, w, "SELECT sum(pgv(3, n)) FROM big")
		return err
	})
	// One callback that runs for 10 s unless it sees the cancel flag.
	cancelRun(t, "one polling callback", w, 5, randDelay(rng), func(ctx context.Context, _ func()) error {
		_, err := queryAll2(ctx, w, "SELECT pgv(7)")
		return err
	})
	// A loop of polling callbacks, one per row.
	cancelRun(t, "polling callback per row", w, 5, randDelay(rng), func(ctx context.Context, _ func()) error {
		_, err := queryAll2(ctx, w, "SELECT sum(pgv(7)) FROM big")
		return err
	})
}

func TestInterruptWrite(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE ins(k INTEGER)")
	rng := rand.New(rand.NewSource(3))
	q := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<1000000000) INSERT INTO ins SELECT x FROM c"
	cancelRun(t, "write", w, 5, randDelay(rng), func(ctx context.Context, _ func()) error {
		_, err := w.Exec(ctx, q)
		return err
	})
	if got := scalar(t, w, "SELECT count(*) FROM ins"); got != "0" {
		t.Errorf("rows left by interrupted writes: %s", got)
	}
}

func TestInterruptSort4M(t *testing.T) {
	if raceEnabled {
		// The race detector slows the final merge past the 100 ms limit (465 ms measured).
		skipLatency = true
		defer func() { skipLatency = false }()
	}
	f := open(t)
	w := f.db.Writer()
	const rows = 4000000
	exec(t, w, "CREATE TABLE s(v TEXT)")
	start := time.Now()
	exec(t, w, fmt.Sprintf("INSERT INTO s SELECT hex(randomblob(16)) FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<%d) SELECT x FROM c)", rows))
	if got := scalar(t, w, "SELECT count(*) FROM s"); got != fmt.Sprint(rows) {
		t.Fatalf("rows = %s", got)
	}
	t.Logf("built %d rows in %v", rows, time.Since(start).Round(time.Millisecond))

	f.sortLast = rows
	// Worst case: cancel 1 ms after the sorter has consumed its last input row,
	// so the interrupt lands in the final merge.
	var trigger func()
	f.onLast = func() { go func() { time.Sleep(time.Millisecond); trigger() }() }
	sortStart := time.Now()
	cancelRun(t, "sort of 4,000,000 rows", w, 3, func(int) time.Duration { return -1 },
		func(ctx context.Context, tr func()) error {
			trigger = tr
			f.sortCalls.Store(0)
			_, err := queryAll2(ctx, w, "SELECT v FROM s ORDER BY pgi(4, v)")
			return err
		})
	t.Logf("sort workload took %v", time.Since(sortStart).Round(time.Millisecond))
}

// A read whose matching rows are far apart: SQLite steps through millions of
// rows between two result rows, so only sqlite3_interrupt can stop it.
func TestInterruptSparseRead(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	const rows = 4000000
	exec(t, w, "CREATE TABLE sparse(n INTEGER, s TEXT)")
	exec(t, w, fmt.Sprintf("INSERT INTO sparse SELECT x, 'row ' || x FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<%d) SELECT x FROM c)", rows))
	// Only the first and the last row match, so the second Next steps through
	// 4,000,000 rows; the predicate cannot use an index.
	q := fmt.Sprintf("SELECT n FROM sparse WHERE n = 1 OR length(upper(lower(hex(s || s || s || s || s || s || s || s)))) - 16 * length(s) + n = %d", rows)
	start := time.Now()
	got, err := queryAll(w, q)
	full := time.Since(start)
	t.Logf("uncancelled scan: %v, rows %v, err %v", full.Round(time.Millisecond), got, err)
	if err != nil || len(got) != 2 {
		t.Fatalf("scan: rows %v err %v", got, err)
	}
	if full < time.Second {
		t.Fatalf("scan took %v; enlarge the table so it takes at least 1 s", full)
	}
	cancelRun(t, "sparse read", w, 3, func(int) time.Duration { return 50 * time.Millisecond },
		func(ctx context.Context, _ func()) error {
			_, err := queryAll2(ctx, w, q)
			return err
		})
}

// An interrupt that fires after the connection closed must not touch the
// freed SQLite handle, and one that fires while idle must not fail the next
// statement.
func TestInterruptAfterCloseAndWhileIdle(t *testing.T) {
	f := open(t)
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.begin(ctx)
	r.Close()
	cancel() // the watch is still armed; the handle is gone
	time.Sleep(20 * time.Millisecond)
	r.interrupt()

	// An interrupt that finds no statement running is a no-op for the next one,
	// also when that one still has to be prepared.
	w := f.db.Writer()
	w.interrupt()
	exec(t, w, "CREATE TABLE idle(a INTEGER)")
	w.interrupt()
	if got := scalar(t, w, "SELECT 2"); got != "2" {
		t.Errorf("statement after an idle interrupt returned %s", got)
	}
}

// The Next after cancel() fails: it does not wait for the goroutine of context.AfterFunc to set the
// flag, but reads the context itself. The cause of the context is the error, as for the flag.
func TestNextSeesCancelAtOnce(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	q := "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<3000000) SELECT x FROM c"
	for i := 0; i < 200; i++ {
		ctx, cancel := context.WithCancelCause(context.Background())
		rows, err := w.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		dest := make([]driver.Value, 1)
		if err := rows.Next(dest); err != nil {
			t.Fatal(err)
		}
		cause := pgerr.New(pgerr.AdminShutdown, "terminating connection")
		cancel(cause)
		err = rows.Next(dest)
		rows.Close()
		if err != error(cause) {
			t.Fatalf("run %d: the Next after cancel gave %v, want the cause", i, err)
		}
	}
}
