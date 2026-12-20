package sched

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func (h *harness) isDraining() bool {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.draining
}

func (h *harness) isSkipped() bool {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.skipped
}

func (h *harness) slotsUsed() (read, write int) {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.read.used, h.s.write.used
}

// tick runs one checkpoint attempt in its own goroutine, as the reaper does.
func (h *harness) tick() chan struct{} {
	done := make(chan struct{})
	go func() { h.s.checkpoint(); close(done) }()
	return done
}

func mustRead(t *testing.T, h *harness, b Budget) *Lease[*fakeConn] {
	t.Helper()
	l, err := h.s.AcquireRead(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func notReady[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal(what)
	case <-time.After(20 * time.Millisecond):
	}
}

// startDrain holds one read lease, spends the grace tick and starts a drain.
func startDrain(t *testing.T, h *harness) (held *Lease[*fakeConn], drainDone chan struct{}) {
	t.Helper()
	w, _ := h.s.AcquireWrite(context.Background(), NoWait()) // creates the writer connection
	h.s.Release(w)
	held = mustRead(t, h, NoWait())
	recv(t, h.tick())
	if !h.isSkipped() {
		t.Fatal("first tick did not set skipped")
	}
	drainDone = h.tick()
	waitFor(t, "drain to start", h.isDraining)
	return held, drainDone
}

func TestFirstSkippedTickDoesNotDrain(t *testing.T) {
	var cps atomic.Int32
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.Release(w)
	held := mustRead(t, h, NoWait())
	recv(t, h.tick())
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran with a read held")
	}
	if h.isDraining() {
		t.Fatal("first tick started a drain")
	}
	r := mustRead(t, h, NoWait()) // served at once
	h.s.Release(r)
	h.s.Release(held)
}

func TestSecondTickDrainsThenCheckpointsThenServesQueuedRead(t *testing.T) {
	started, gate := make(chan struct{}, 1), make(chan struct{})
	var cps atomic.Int32
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1); started <- struct{}{}; <-gate }
	})
	held, drainDone := startDrain(t, h)

	q := h.async(kinds["read"].acquire, context.Background(), Budget{})
	waitFor(t, "read to queue", func() bool { return h.readQueued() == 1 })
	notReady(t, q, "a read was served during the drain")
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran with a read held")
	}

	h.s.Release(held)
	recv(t, started) // the checkpoint runs; the queued read must still wait
	notReady(t, q, "a read was served during the checkpoint")
	if r, w := h.slotsUsed(); r != 0 || w != 1 {
		t.Fatalf("during checkpoint read %d write %d, want 0 and 1", r, w)
	}
	close(gate)
	res := recv(t, q)
	if res.err != nil {
		t.Fatal(res.err)
	}
	recv(t, drainDone)
	if cps.Load() != 1 {
		t.Fatalf("checkpoint ran %d times, want 1", cps.Load())
	}
	if h.isDraining() || h.isSkipped() {
		t.Fatal("drain or skipped flag left set after the checkpoint")
	}
	h.s.Release(res.l)
	if r, w := h.slotsUsed(); r != 0 || w != 0 {
		t.Fatalf("slots leaked: read %d write %d", r, w)
	}
}

func TestDrainLimitEndsDrainWithoutCheckpoint(t *testing.T) {
	var cps atomic.Int32
	h := newHarness(t, 3, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	held, drainDone := startDrain(t, h) // 1 of 3 slots used, never released during the drain
	var qs []chan result
	for i := 0; i < 3; i++ {
		qs = append(qs, h.async(kinds["read"].acquire, context.Background(), Budget{}))
		waitFor(t, "read to queue", func() bool { return h.readQueued() == i+1 })
	}
	h.clk.Advance(99 * time.Millisecond)
	notReady(t, drainDone, "drain ended before DrainLimit")
	h.clk.Advance(time.Millisecond)
	recv(t, drainDone)

	if cps.Load() != 0 {
		t.Fatal("checkpoint ran with a read held")
	}
	if h.isDraining() || !h.isSkipped() {
		t.Fatalf("draining=%v skipped=%v, want false and true", h.isDraining(), h.isSkipped())
	}
	// two free slots go to the two oldest queued reads; the third keeps waiting
	r0, r1 := recv(t, qs[0]), recv(t, qs[1])
	if r0.err != nil || r1.err != nil {
		t.Fatal(r0.err, r1.err)
	}
	notReady(t, qs[2], "third read served beyond PoolSize")
	if n := h.readQueued(); n != 1 {
		t.Fatalf("%d reads queued, want 1", n)
	}

	// the next tick drains again
	drainDone = h.tick()
	waitFor(t, "second drain to start", h.isDraining)
	h.clk.Advance(100 * time.Millisecond)
	recv(t, drainDone)
	if cps.Load() != 0 || !h.isSkipped() {
		t.Fatal("second drain ran the checkpoint or cleared skipped")
	}

	h.s.Release(held)
	h.s.Release(r0.l)
	r2 := recv(t, qs[2])
	if r2.err != nil {
		t.Fatal(r2.err)
	}
	h.s.Release(r1.l)
	h.s.Release(r2.l)
	if r, w := h.slotsUsed(); r != 0 || w != 0 {
		t.Fatalf("slots leaked: read %d write %d", r, w)
	}
}

func TestQueuedReadBudgetAndCancelDuringDrain(t *testing.T) {
	h := newHarness(t, 1, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) {}
	})
	held, drainDone := startDrain(t, h)

	a := h.async(kinds["read"].acquire, context.Background(), h.s.NewBudget(30*time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	b := h.async(kinds["read"].acquire, ctx, Budget{})
	waitFor(t, "reads to queue", func() bool { return h.readQueued() == 2 })

	h.clk.Advance(30 * time.Millisecond)
	ra := recv(t, a)
	wantCode(t, ra.err, pgerr.LockNotAvailable)
	cancel()
	rb := recv(t, b)
	wantCode(t, rb.err, pgerr.QueryCanceled)
	if n := h.readQueued(); n != 0 {
		t.Fatalf("%d reads still queued", n)
	}
	if !h.isDraining() {
		t.Fatal("drain ended early")
	}
	h.s.Release(held)
	recv(t, drainDone)
	if r, w := h.slotsUsed(); r != 0 || w != 0 {
		t.Fatalf("slots leaked: read %d write %d", r, w)
	}
}

func TestBusyWriterDoesNotDrain(t *testing.T) {
	var cps atomic.Int32
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	for i := 0; i < 3; i++ {
		recv(t, h.tick()) // returns at once, or the test fails after 5 s
		if h.isDraining() {
			t.Fatal("drain started although no read is held")
		}
		r := mustRead(t, h, NoWait())
		h.s.Release(r)
	}
	if !h.isSkipped() || cps.Load() != 0 {
		t.Fatalf("skipped=%v checkpoints=%d, want true and 0", h.isSkipped(), cps.Load())
	}
	h.s.Release(w)
	recv(t, h.tick())
	if cps.Load() != 1 || h.isSkipped() {
		t.Fatalf("checkpoints=%d skipped=%v, want 1 and false", cps.Load(), h.isSkipped())
	}
}

func TestCloseDuringDrain(t *testing.T) {
	before := runtime.NumGoroutine()
	var cps atomic.Int32
	reaps := make(chan int, 16)
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
		c.AfterReap = func(n int) { reaps <- n }
	})
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.Release(w)
	held := mustRead(t, h, NoWait())
	h.s.Start()
	h.clk.Advance(10 * time.Second) // tick 1: grace
	recv(t, reaps)
	waitFor(t, "skipped", h.isSkipped)
	h.clk.Advance(10 * time.Second) // tick 2: drain
	waitFor(t, "drain to start", h.isDraining)
	q := h.async(kinds["read"].acquire, context.Background(), Budget{})
	waitFor(t, "read to queue", func() bool { return h.readQueued() == 1 })

	closed := make(chan struct{})
	go func() { h.s.Close(); close(closed) }()
	recv(t, closed)
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran during Close")
	}
	res := recv(t, q) // the drain ended, so the queued read got its slot
	if res.err != nil {
		t.Fatal(res.err)
	}
	h.s.Release(res.l)
	h.s.Release(held)
	waitFor(t, "goroutines to exit", func() bool { return runtime.NumGoroutine() <= before })
	if n := h.clk.active(); n != 0 {
		t.Fatalf("%d timers still active after Close", n)
	}
}

func TestReleaseTwiceReturnsError(t *testing.T) {
	for name, k := range kinds {
		t.Run(name, func(t *testing.T) {
			const pool = 3
			h := newHarness(t, pool, nil)
			l, err := k.acquire(h.s, context.Background(), NoWait())
			if err != nil {
				t.Fatal(err)
			}
			if err := h.s.Release(l); err != nil {
				t.Fatalf("first Release: %v", err)
			}
			err = h.s.Release(l)
			wantCode(t, err, pgerr.InternalError)
			if err.Error() != "lease released twice" {
				t.Fatalf("message = %q", err.Error())
			}

			n := 1
			if name == "read" {
				n = pool
			}
			var held []*Lease[*fakeConn]
			for i := 0; i < n; i++ {
				l, err := k.acquire(h.s, context.Background(), NoWait())
				if err != nil {
					t.Fatalf("acquire %d of %d: %v", i+1, n, err)
				}
				held = append(held, l)
			}
			_, err = k.acquire(h.s, context.Background(), NoWait())
			wantCode(t, err, pgerr.LockNotAvailable)
			conns := map[*fakeConn]bool{}
			for _, l := range held {
				if conns[l.Conn] {
					t.Fatal("two leases share a connection")
				}
				conns[l.Conn] = true
				h.s.Release(l)
			}
		})
	}
}

// A checkpoint that is not due neither runs nor drains, however often it is
// attempted.
func TestCheckpointNotDueDoesNothing(t *testing.T) {
	var cps atomic.Int32
	var due atomic.Bool
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
		c.CheckpointDue = due.Load
	})
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.Release(w)
	held := mustRead(t, h, NoWait())
	recv(t, h.tick())
	recv(t, h.tick()) // the second skipped tick would drain if the checkpoint were due
	if cps.Load() != 0 || h.isDraining() || h.isSkipped() {
		t.Fatalf("not due: %d checkpoints, draining %v, skipped %v", cps.Load(), h.isDraining(), h.isSkipped())
	}
	h.s.Release(held)
	recv(t, h.tick())
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran while not due")
	}
	due.Store(true)
	recv(t, h.tick())
	if cps.Load() != 1 {
		t.Fatalf("%d checkpoints once due, want 1", cps.Load())
	}
}

// A pinned lease keeps its read slot for the whole transaction, so a drain could never empty the pool: the tick
// does not hold new reads back, and the checkpoint runs once the pin ends.
func TestPinnedLeaseDoesNotDrain(t *testing.T) {
	var cps atomic.Int32
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.Release(w)
	pin, err := h.s.AcquirePinned(context.Background(), NoWait())
	if err != nil {
		t.Fatal(err)
	}
	recv(t, h.tick())
	if !h.isSkipped() {
		t.Fatal("first tick did not set skipped")
	}
	done := h.tick()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the second tick waits for a drain that cannot succeed")
	}
	if h.isDraining() || !h.isSkipped() {
		t.Fatalf("draining=%v skipped=%v, want false and true", h.isDraining(), h.isSkipped())
	}
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran with a pin held")
	}
	h.s.Release(pin)
	recv(t, h.tick())
	if cps.Load() != 1 || h.isSkipped() {
		t.Fatalf("after the pin ended: %d checkpoints, skipped=%v, want 1 and false", cps.Load(), h.isSkipped())
	}
}

// A pinned lease that is parked holds no read slot, so overlapping reads that keep the checkpoint from running can
// be drained, and the checkpoint runs when they are done; only an unparked pinned lease makes the drain pointless.
func TestParkedPinnedLeaseDoesNotStopDrain(t *testing.T) {
	var cps atomic.Int32
	h := newHarness(t, 3, func(c *Config[*fakeConn]) {
		parking(c)
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.Release(w)
	pin, err := h.s.AcquirePinned(context.Background(), NoWait())
	if err != nil {
		t.Fatal(err)
	}
	if !h.s.Park(pin) {
		t.Fatal("the pinned lease is not parked")
	}
	held := mustRead(t, h, NoWait())
	recv(t, h.tick())
	drainDone := h.tick()
	waitFor(t, "drain to start", h.isDraining)
	h.s.Release(held)
	recv(t, drainDone)
	if cps.Load() != 1 {
		t.Fatalf("checkpoint ran %d times, want 1", cps.Load())
	}
	h.s.Release(pin)
}
