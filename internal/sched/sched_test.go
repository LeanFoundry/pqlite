package sched

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

type fakeConn struct {
	id     int
	closed atomic.Bool
}

func (c *fakeConn) Close() error { c.closed.Store(true); return nil }

type harness struct {
	t       *testing.T
	clk     *fakeClock
	s       *Scheduler[*fakeConn]
	opened  atomic.Int32
	writers atomic.Int32
}

func newHarness(t *testing.T, pool int, mod func(*Config[*fakeConn])) *harness {
	t.Helper()
	h := &harness{t: t, clk: newFakeClock()}
	cfg := Config[*fakeConn]{
		PoolSize:  pool,
		Clock:     h.clk,
		OpenRead:  func() (*fakeConn, error) { return &fakeConn{id: int(h.opened.Add(1))}, nil },
		OpenWrite: func() (*fakeConn, error) { h.writers.Add(1); return &fakeConn{}, nil },
	}
	if mod != nil {
		mod(&cfg)
	}
	h.s = New(cfg)
	return h
}

func (h *harness) readQueued() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.read.q.Len()
}

func (h *harness) pinQueued() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.pin.q.Len()
}

func (h *harness) writeQueued() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.write.q.Len()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
		time.Sleep(50 * time.Microsecond)
	}
}

// recv receives from ch or fails the test after 5 s.
func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a channel receive")
		panic("unreachable")
	}
}

// waitGroup waits for wg or fails the test after 10 s.
func waitGroup(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for goroutines")
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error = %v, want *pgerr.Error with code %s", err, code)
	}
	if pe.Code != code {
		t.Fatalf("code = %s (%s), want %s", pe.Code, pe.Message, code)
	}
}

type acquirer func(*Scheduler[*fakeConn], context.Context, Budget) (*Lease[*fakeConn], error)

var kinds = map[string]struct {
	acquire acquirer
	queued  func(*harness) int
}{
	"read": {func(s *Scheduler[*fakeConn], ctx context.Context, b Budget) (*Lease[*fakeConn], error) {
		return s.AcquireRead(ctx, b)
	}, (*harness).readQueued},
	"write": {func(s *Scheduler[*fakeConn], ctx context.Context, b Budget) (*Lease[*fakeConn], error) {
		return s.AcquireWrite(ctx, b)
	}, (*harness).writeQueued},
}

type result struct {
	l   *Lease[*fakeConn]
	err error
}

func (h *harness) async(a acquirer, ctx context.Context, b Budget) chan result {
	ch := make(chan result, 1)
	go func() {
		l, err := a(h.s, ctx, b)
		ch <- result{l, err}
	}()
	return ch
}

func TestFIFOOf128Waiters(t *testing.T) {
	for name, k := range kinds {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 1, nil)
			first, err := k.acquire(h.s, context.Background(), Budget{})
			if err != nil {
				t.Fatal(err)
			}
			const n = 128
			order := make(chan int, n)
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					l, err := k.acquire(h.s, context.Background(), Budget{})
					if err != nil {
						t.Errorf("waiter %d: %v", i, err)
						return
					}
					order <- i
					h.s.Release(l)
				}()
				waitFor(t, "waiter to queue", func() bool { return k.queued(h) == i+1 })
			}
			h.s.Release(first)
			waitGroup(t, &wg)
			close(order)
			want := 0
			for got := range order {
				if got != want {
					t.Fatalf("waiter %d was served at position %d", got, want)
				}
				want++
			}
			if want != n {
				t.Fatalf("served %d waiters, want %d", want, n)
			}
		})
	}
}

func TestDeadlineReturns55P03(t *testing.T) {
	for name, k := range kinds {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 1, nil)
			held, _ := k.acquire(h.s, context.Background(), Budget{})
			ch := h.async(k.acquire, context.Background(), h.s.NewBudget(30*time.Second))
			waitFor(t, "waiter to queue", func() bool { return k.queued(h) == 1 })
			h.clk.Advance(29 * time.Second)
			select {
			case r := <-ch:
				t.Fatalf("returned before the deadline: %v", r.err)
			case <-time.After(20 * time.Millisecond):
			}
			h.clk.Advance(time.Second)
			r := recv(t, ch)
			wantCode(t, r.err, pgerr.LockNotAvailable)
			if r.l != nil {
				t.Fatal("lease returned with error")
			}
			if q := k.queued(h); q != 0 {
				t.Fatalf("%d waiters still queued", q)
			}
			// the slot is still held by the first owner and then reusable
			h.s.Release(held)
			l, err := k.acquire(h.s, context.Background(), NoWait())
			if err != nil {
				t.Fatal(err)
			}
			h.s.Release(l)
		})
	}
}

func TestCancelWhileQueuedReturns57014(t *testing.T) {
	for name, k := range kinds {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 1, nil)
			held, _ := k.acquire(h.s, context.Background(), Budget{})
			ctx, cancel := context.WithCancel(context.Background())
			ch := h.async(k.acquire, ctx, Budget{})
			waitFor(t, "waiter to queue", func() bool { return k.queued(h) == 1 })
			cancel()
			r := recv(t, ch)
			wantCode(t, r.err, pgerr.QueryCanceled)
			if q := k.queued(h); q != 0 {
				t.Fatalf("%d waiters still queued", q)
			}
			h.s.Release(held)

			done, cancel2 := context.WithCancel(context.Background())
			cancel2()
			_, err := k.acquire(h.s, done, Budget{})
			wantCode(t, err, pgerr.QueryCanceled)
		})
	}
}

func TestReleasedSlotGoesToOldestWaiter(t *testing.T) {
	for name, k := range kinds {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 1, nil)
			held, _ := k.acquire(h.s, context.Background(), Budget{})
			a := h.async(k.acquire, context.Background(), Budget{})
			waitFor(t, "a to queue", func() bool { return k.queued(h) == 1 })
			b := h.async(k.acquire, context.Background(), Budget{})
			waitFor(t, "b to queue", func() bool { return k.queued(h) == 2 })
			h.s.Release(held)
			// a newcomer cannot take the slot ahead of the queued waiters
			_, err := k.acquire(h.s, context.Background(), NoWait())
			wantCode(t, err, pgerr.LockNotAvailable)
			ra := recv(t, a)
			if ra.err != nil {
				t.Fatal(ra.err)
			}
			select {
			case <-b:
				t.Fatal("second waiter served while the first holds the slot")
			case <-time.After(20 * time.Millisecond):
			}
			h.s.Release(ra.l)
			rb := recv(t, b)
			if rb.err != nil {
				t.Fatal(rb.err)
			}
			h.s.Release(rb.l)
		})
	}
}

func TestReaderServedWhileWritersQueued(t *testing.T) {
	h := newHarness(t, 4, nil)
	w, err := h.s.AcquireWrite(context.Background(), Budget{})
	if err != nil {
		t.Fatal(err)
	}
	var queued []chan result
	for i := 0; i < 3; i++ {
		queued = append(queued, h.async(kinds["write"].acquire, context.Background(), Budget{}))
		waitFor(t, "writer to queue", func() bool { return h.writeQueued() == i+1 })
	}
	r, err := h.s.AcquireRead(context.Background(), NoWait())
	if err != nil {
		t.Fatalf("reader not served at once: %v", err)
	}
	h.s.Release(r)
	h.s.Release(w)
	for _, ch := range queued {
		res := recv(t, ch)
		if res.err != nil {
			t.Fatal(res.err)
		}
		h.s.Release(res.l)
	}
}

func TestZeroWaitFailsAtOnce(t *testing.T) {
	for name, k := range kinds {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 1, nil)
			l, err := k.acquire(h.s, context.Background(), NoWait())
			if err != nil {
				t.Fatalf("free resource refused: %v", err)
			}
			_, err = k.acquire(h.s, context.Background(), NoWait())
			wantCode(t, err, pgerr.LockNotAvailable)
			if n := h.clk.created(); n != 0 {
				t.Fatalf("zero-wait created %d timers", n)
			}
			if q := k.queued(h); q != 0 {
				t.Fatalf("%d waiters queued", q)
			}
			h.s.Release(l)
		})
	}
}

func TestOneBudgetPerStatement(t *testing.T) {
	h := newHarness(t, 1, nil)
	w, _ := h.s.AcquireWrite(context.Background(), Budget{})
	r, _ := h.s.AcquireRead(context.Background(), Budget{})
	b := h.s.NewBudget(30 * time.Second)

	// 20 s in the writer queue ...
	wch := h.async(kinds["write"].acquire, context.Background(), b)
	waitFor(t, "writer to queue", func() bool { return h.writeQueued() == 1 })
	h.clk.Advance(20 * time.Second)
	h.s.Release(w)
	res := recv(t, wch)
	if res.err != nil {
		t.Fatal(res.err)
	}
	// ... leave only 10 s for the read queue.
	rch := h.async(kinds["read"].acquire, context.Background(), b)
	waitFor(t, "reader to queue", func() bool { return h.readQueued() == 1 })
	h.clk.Advance(9 * time.Second)
	select {
	case x := <-rch:
		t.Fatalf("returned after 29 s of a 30 s budget: %v", x.err)
	case <-time.After(20 * time.Millisecond):
	}
	h.clk.Advance(time.Second)
	wantCode(t, recv(t, rch).err, pgerr.LockNotAvailable)
	h.s.Release(res.l)

	// an exhausted budget fails at once, without queueing, if the slot is busy
	_, err := h.s.AcquireRead(context.Background(), b)
	wantCode(t, err, pgerr.LockNotAvailable)
	if q := h.readQueued(); q != 0 {
		t.Fatalf("%d waiters queued", q)
	}
	h.s.Release(r)
}

func TestNoGoroutineLeftAfter10000Cycles(t *testing.T) {
	var writers atomic.Int32
	h := newHarness(t, 4, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { // the reaper's checkpoint and drains share the clock moves below
			if writers.Add(1) > 1 {
				t.Error("checkpoint ran beside another writer")
			}
			runtime.Gosched()
			writers.Add(-1)
		}
	})
	h.s.Start()
	defer h.s.Close()
	before := runtime.NumGoroutine()
	const workers, cycles = 8, 10000
	var wg, ticking sync.WaitGroup
	var n, readers, served, failed atomic.Int32
	stop := make(chan struct{})
	ticking.Add(1)
	go func() { // moves the fake clock so short budgets expire and the reaper runs
		defer ticking.Done()
		for {
			select {
			case <-stop:
				return
			default:
				h.clk.Advance(500 * time.Millisecond)
				runtime.Gosched()
			}
		}
	}()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := n.Add(1)
				if i > cycles {
					return
				}
				ctx, cancel := context.WithCancel(context.Background())
				b := h.s.NewBudget(time.Hour)
				switch {
				case i%5 == 0: // cancelled while it may be queued
					go func() { runtime.Gosched(); cancel() }()
				case i%7 == 0: // short budget on the fake clock
					b = h.s.NewBudget(time.Second)
				}
				var l *Lease[*fakeConn]
				var err error
				write := i%3 == 0
				if write {
					l, err = h.s.AcquireWrite(ctx, b)
				} else {
					l, err = h.s.AcquireRead(ctx, b)
				}
				if err != nil {
					var pe *pgerr.Error
					if !errors.As(err, &pe) || (pe.Code != pgerr.LockNotAvailable && pe.Code != pgerr.QueryCanceled) {
						cancel()
						t.Error(err)
						return
					}
					failed.Add(1)
					cancel()
					continue
				}
				served.Add(1)
				c, limit := &readers, int32(4)
				if write {
					c, limit = &writers, 1
				}
				if c.Add(1) > limit {
					t.Error("more holders than slots")
				}
				runtime.Gosched()
				c.Add(-1)
				h.s.Release(l)
				cancel()
			}
		}()
	}
	waitGroup(t, &wg)
	close(stop)
	ticking.Wait()
	waitFor(t, "goroutines to exit", func() bool { return runtime.NumGoroutine() <= before })
	waitFor(t, "reaper to settle", func() bool { // a last tick may still be draining or checkpointing
		r, w := h.slotsUsed()
		return !h.isDraining() && r == 0 && w == 0 && h.clk.active() == 1
	})
	if served.Load()+failed.Load() != cycles {
		t.Fatalf("served %d + failed %d != %d", served.Load(), failed.Load(), cycles)
	}
	t.Logf("served %d, cancelled or timed out %d", served.Load(), failed.Load())
	if got := h.writers.Load(); got != 1 {
		t.Fatalf("opened %d writer connections, want 1", got)
	}
	if r, w := h.slotsUsed(); r != 0 || w != 0 {
		t.Fatalf("slots leaked: read %d write %d", r, w)
	}
	if h.readQueued() != 0 || h.writeQueued() != 0 {
		t.Fatal("waiters left in a queue")
	}
	if h.clk.active() != 1 { // the reaper ticker only
		t.Fatalf("%d timers still active", h.clk.active())
	}
}

// A slot granted to a waiter at the moment it gives up (cancel or timer) must
// pass to the next waiter. Holding s.mu while the give-up fires makes the
// waiter block in the cleanup, so the grant lands first.
func TestGrantWhileGivingUpPassesSlotOn(t *testing.T) {
	for _, viaTimer := range []bool{false, true} {
		for name, k := range kinds {
			t.Run(fmt.Sprintf("timer=%v/%s", viaTimer, name), func(t *testing.T) {
				gaveUp := 0
				for i := 0; i < 50; i++ {
					h := newHarness(t, 1, nil)
					held, _ := k.acquire(h.s, context.Background(), Budget{})
					ctx, cancel := context.WithCancel(context.Background())
					b := Budget{}
					if viaTimer {
						b = h.s.NewBudget(time.Second)
					}
					a := h.async(k.acquire, ctx, b)
					waitFor(t, "a to queue", func() bool { return k.queued(h) == 1 })
					c := h.async(k.acquire, context.Background(), Budget{})
					waitFor(t, "c to queue", func() bool { return k.queued(h) == 2 })

					h.s.mu.Lock()
					if viaTimer {
						h.clk.Advance(time.Second)
					} else {
						cancel()
					}
					time.Sleep(time.Millisecond) // a wakes and blocks on mu
					if held.write {
						h.s.release(&h.s.write)
					} else {
						h.s.idle = append(h.s.idle, idleConn[*fakeConn]{held.Conn, h.clk.Now()})
						h.s.release(&h.s.read)
					}
					h.s.mu.Unlock()

					ra := recv(t, a)
					if ra.err != nil {
						gaveUp++
					} else {
						h.s.Release(ra.l)
					}
					rc := recv(t, c)
					if rc.err != nil {
						t.Fatal(rc.err)
					}
					h.s.Release(rc.l)
					cancel()
					if h.s.read.used != 0 || h.s.write.used != 0 {
						t.Fatalf("iteration %d: slots leaked: read %d write %d", i, h.s.read.used, h.s.write.used)
					}
				}
				if gaveUp == 0 {
					t.Fatal("the give-up path never ran")
				}
			})
		}
	}
}

func TestContextCauseAndMessages(t *testing.T) {
	h := newHarness(t, 1, nil)
	held, _ := h.s.AcquireRead(context.Background(), Budget{})

	cause := pgerr.New(pgerr.AdminShutdown, "terminating connection due to administrator command")
	ctx, cancel := context.WithCancelCause(context.Background())
	ch := h.async(kinds["read"].acquire, ctx, Budget{})
	waitFor(t, "waiter to queue", func() bool { return h.readQueued() == 1 })
	cancel(cause)
	if r := recv(t, ch); r.err != cause {
		t.Fatalf("queued waiter error = %v, want the context cause", r.err)
	}
	if _, err := h.s.AcquireRead(ctx, Budget{}); err != cause {
		t.Fatalf("pre-cancelled error = %v, want the context cause", err)
	}

	plain, cancel2 := context.WithCancel(context.Background())
	cancel2()
	_, err := h.s.AcquireRead(plain, Budget{})
	wantCode(t, err, pgerr.QueryCanceled)
	if got := err.Error(); got != "canceling statement due to user request" {
		t.Fatalf("message = %q", got)
	}
	expired, cancel3 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel3()
	_, err = h.s.AcquireRead(expired, Budget{})
	wantCode(t, err, pgerr.QueryCanceled)
	if got := err.Error(); got != "canceling statement due to statement timeout" {
		t.Fatalf("message = %q", got)
	}
	h.s.Release(held)
}

func TestOpenFailureReturnsSlot(t *testing.T) {
	boom := errors.New("boom")
	fail := true
	h := newHarness(t, 1, func(c *Config[*fakeConn]) {
		c.OpenRead = func() (*fakeConn, error) {
			if fail {
				return nil, boom
			}
			return &fakeConn{}, nil
		}
		c.OpenWrite = func() (*fakeConn, error) {
			if fail {
				return nil, boom
			}
			return &fakeConn{}, nil
		}
	})
	if _, err := h.s.AcquireRead(context.Background(), NoWait()); !errors.Is(err, boom) {
		t.Fatalf("read err = %v", err)
	}
	if _, err := h.s.AcquireWrite(context.Background(), NoWait()); !errors.Is(err, boom) {
		t.Fatalf("write err = %v", err)
	}
	fail = false
	for _, k := range kinds {
		l, err := k.acquire(h.s, context.Background(), NoWait())
		if err != nil {
			t.Fatal(err)
		}
		h.s.Release(l)
	}
}

func TestCommitCounter(t *testing.T) {
	h := newHarness(t, 1, nil)
	if got := h.s.Commits(); got != 0 {
		t.Fatalf("Commits = %d", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); h.s.NoteCommit() }()
	}
	waitGroup(t, &wg)
	if got := h.s.Commits(); got != 50 {
		t.Fatalf("Commits = %d, want 50", got)
	}
}

func TestReapClosesIdleDownToOne(t *testing.T) {
	var shrunk []*fakeConn
	var reaped []int
	h := newHarness(t, 4, func(c *Config[*fakeConn]) {
		c.Shrink = func(fc *fakeConn) { shrunk = append(shrunk, fc) }
		c.AfterReap = func(n int) { reaped = append(reaped, n) }
	})
	var ls []*Lease[*fakeConn]
	for i := 0; i < 4; i++ {
		l, err := h.s.AcquireRead(context.Background(), NoWait())
		if err != nil {
			t.Fatal(err)
		}
		ls = append(ls, l)
	}
	// release three; the fourth stays in use
	h.s.Release(ls[0])
	h.s.Release(ls[1])
	h.clk.Advance(15 * time.Second)
	h.s.Release(ls[2])
	h.clk.Advance(10 * time.Second) // ls[0], ls[1] idle 25 s, ls[2] idle 10 s

	h.s.reap()
	if !ls[0].Conn.closed.Load() || !ls[1].Conn.closed.Load() {
		t.Fatal("connections idle for 25 s were not closed")
	}
	if ls[2].Conn.closed.Load() || ls[3].Conn.closed.Load() {
		t.Fatal("a recently used or busy connection was closed")
	}
	if len(shrunk) != 1 || shrunk[0] != ls[2].Conn {
		t.Fatalf("shrink called on %v, want only the remaining idle connection", shrunk)
	}
	if len(reaped) != 1 || reaped[0] != 2 {
		t.Fatalf("AfterReap calls = %v, want [2]", reaped)
	}

	// release the last, let everything go stale: one connection stays open
	h.s.Release(ls[3])
	h.clk.Advance(time.Minute)
	h.s.reap()
	closed := 0
	for _, l := range ls {
		if l.Conn.closed.Load() {
			closed++
		}
	}
	if closed != 3 {
		t.Fatalf("%d connections closed, want 3 (one stays open)", closed)
	}
	if len(reaped) != 2 || reaped[1] != 1 {
		t.Fatalf("AfterReap calls = %v, want [2 1]", reaped)
	}
	h.s.reap()
	if len(reaped) != 3 || reaped[2] != 0 {
		t.Fatalf("AfterReap calls = %v, want [2 1 0]: it runs after every reap", reaped)
	}
}

func TestReapTickerRunsCheckpointAfterReap(t *testing.T) {
	var cps atomic.Int32
	reaps := make(chan int, 16)
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.AfterReap = func(n int) { reaps <- n }
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	a, _ := h.s.AcquireRead(context.Background(), NoWait())
	b, _ := h.s.AcquireRead(context.Background(), NoWait())
	h.s.Release(a)
	h.s.Release(b)
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.Release(w)

	h.s.Start()
	if n := h.clk.active(); n != 1 {
		t.Fatalf("%d tickers, want 1: the checkpoint rides on the reap tick", n)
	}
	h.clk.Advance(10 * time.Second) // first tick: nothing idle for 20 s yet
	if n := recv(t, reaps); n != 0 {
		t.Fatalf("first reap closed %d connections, want 0", n)
	}
	waitFor(t, "first checkpoint", func() bool { return cps.Load() == 1 })
	h.clk.Advance(10 * time.Second) // connections now idle for 20 s: one closes
	if n := recv(t, reaps); n != 1 {
		t.Fatalf("second reap closed %d connections, want 1", n)
	}
	waitFor(t, "second checkpoint", func() bool { return cps.Load() == 2 })
	h.s.Close()
	if !w.Conn.closed.Load() {
		t.Fatal("Close left the writer connection open")
	}
	h.clk.Advance(time.Minute)
	select {
	case <-reaps:
		t.Fatal("reap ran after Close")
	case <-time.After(20 * time.Millisecond):
	}
	if cps.Load() != 2 {
		t.Fatal("checkpoint ran after Close")
	}
}

func TestCheckpointSkipsWhenBusy(t *testing.T) {
	var cps atomic.Int32
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		c.Checkpoint = func(*fakeConn) { cps.Add(1) }
	})
	h.s.checkpoint()
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran before the writer connection existed")
	}
	w, _ := h.s.AcquireWrite(context.Background(), NoWait())
	h.s.checkpoint()
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran while a writer is active")
	}
	h.s.Release(w)
	r, _ := h.s.AcquireRead(context.Background(), NoWait())
	h.s.skipped = false // the first attempt with a read held only skips; drains are tested in drain_test.go
	h.s.checkpoint()
	if cps.Load() != 0 {
		t.Fatal("checkpoint ran while a read snapshot is pinned")
	}
	h.s.Release(r)
	h.s.checkpoint()
	if cps.Load() != 1 {
		t.Fatalf("checkpoint ran %d times, want 1", cps.Load())
	}
	if h.s.write.used != 0 {
		t.Fatal("checkpoint left the writer lock held")
	}
}

// A pinned lease is a read slot, and at most PoolSize-1 of them (one if the pool has one slot) exist at once: the
// last slot stays for reads that do not pin. A pin that cannot be had waits as for any slot.
func TestPinnedLeasesLeaveOneSlot(t *testing.T) {
	for _, c := range []struct{ pool, pins int }{{1, 1}, {2, 1}, {4, 3}} {
		t.Run(fmt.Sprintf("pool %d", c.pool), func(t *testing.T) {
			h := newHarness(t, c.pool, nil)
			var pins []*Lease[*fakeConn]
			for i := 0; i < c.pins; i++ {
				l, err := h.s.AcquirePinned(context.Background(), NoWait())
				if err != nil {
					t.Fatalf("pin %d: %v", i, err)
				}
				pins = append(pins, l)
			}
			_, err := h.s.AcquirePinned(context.Background(), NoWait())
			wantCode(t, err, pgerr.LockNotAvailable)
			if c.pool > 1 {
				l, err := h.s.AcquireRead(context.Background(), NoWait())
				if err != nil {
					t.Fatalf("read beside the pins: %v", err)
				}
				h.s.Release(l)
			}
			// A released pin goes to the waiter for one.
			ch := h.async(func(s *Scheduler[*fakeConn], ctx context.Context, b Budget) (*Lease[*fakeConn], error) {
				return s.AcquirePinned(ctx, b)
			}, context.Background(), Budget{})
			waitFor(t, "waiter to queue", func() bool { return h.pinQueued() == 1 })
			h.s.Release(pins[0])
			r := recv(t, ch)
			if r.err != nil {
				t.Fatal(r.err)
			}
			h.s.Release(r.l)
			for _, l := range pins[1:] {
				h.s.Release(l)
			}
			h.s.mu.Lock()
			defer h.s.mu.Unlock()
			if h.s.pin.used != 0 || h.s.read.used != 0 {
				t.Errorf("pins in use %d, read slots in use %d, want 0 and 0", h.s.pin.used, h.s.read.used)
			}
		})
	}
}

// A pin whose read connection cannot be opened gives its pin slot back.
func TestPinnedOpenFailureReturnsSlot(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	h := newHarness(t, 2, func(c *Config[*fakeConn]) {
		open := c.OpenRead
		c.OpenRead = func() (*fakeConn, error) {
			if fail.Load() {
				return nil, errors.New("open failed")
			}
			return open()
		}
	})
	if _, err := h.s.AcquirePinned(context.Background(), NoWait()); err == nil {
		t.Fatal("no error")
	}
	fail.Store(false)
	l, err := h.s.AcquirePinned(context.Background(), NoWait())
	if err != nil {
		t.Fatalf("after the failure: %v", err)
	}
	h.s.Release(l)
}
