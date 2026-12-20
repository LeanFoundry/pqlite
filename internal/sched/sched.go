// Package sched decides which statement runs on which SQLite connection:
// readers share a small pool, writers take turns on the single writer
// connection, and every wait is first-in first-out and bounded by the
// statement's wait budget.
//
// The scheduler does not know the connection type. It holds values of type C
// and is given functions to open, shrink and checkpoint them.
package sched

import (
	"container/list"
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Clock is the time source; tests replace it with a fake.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
	NewTicker(d time.Duration) Timer
}

// Timer is a one-shot timer or a ticker.
type Timer interface {
	C() <-chan time.Time
	Stop()
}

type realClock struct{}

func (realClock) Now() time.Time                  { return time.Now() }
func (realClock) NewTimer(d time.Duration) Timer  { return realTimer{time.NewTimer(d)} }
func (realClock) NewTicker(d time.Duration) Timer { return realTicker{time.NewTicker(d)} }

type realTimer struct{ t *time.Timer }

func (t realTimer) C() <-chan time.Time { return t.t.C }
func (t realTimer) Stop()               { t.t.Stop() }

type realTicker struct{ t *time.Ticker }

func (t realTicker) C() <-chan time.Time { return t.t.C }
func (t realTicker) Stop()               { t.t.Stop() }

// Config describes a Scheduler. Zero values take the defaults in brackets.
type Config[C io.Closer] struct {
	PoolSize      int // read slots [4]
	ParkLimit     int // most leases that Park lets give up their slot at once [0: none]
	OpenRead      func() (C, error)
	OpenWrite     func() (C, error)
	Shrink        func(C)          // run on each idle read connection that survives a reap (PRAGMA shrink_memory); must not block
	AfterReap     func(closed int) // called after every reap with the number of connections it closed
	Checkpoint    func(w C)        // run on the idle writer connection after each reap; nil disables it
	CheckpointDue func() bool      // reports whether a checkpoint is wanted now; nil means always
	IdleAfter     time.Duration    // read connection idle time before it is closed [20 s]
	ReapEvery     time.Duration    // [10 s]
	DrainLimit    time.Duration    // longest time new reads are held so a due checkpoint can run [100 ms]
	Clock         Clock            // [real time]
}

// Budget is one statement's wait allowance, shared by every queue the
// statement waits in. The zero value waits forever.
type Budget struct {
	deadline time.Time
	nowait   bool
}

// NoWait is the zero-wait budget (NOWAIT): a busy resource fails at once.
func NoWait() Budget { return Budget{nowait: true} }

// Lease is a read slot or the writer lock together with its connection.
type Lease[C io.Closer] struct {
	Conn     C
	write    bool
	pinned   bool // a read slot that also holds one of the pins
	released bool
	parked   bool // a read slot given up while the holder waits: see Park
}

type waiter struct {
	ready   chan struct{}
	granted bool
}

// sem is a counting semaphore with a FIFO queue. A released slot is handed
// straight to the oldest waiter. Guarded by Scheduler.mu.
type sem struct {
	cap, used int
	q         list.List
}

type idleConn[C io.Closer] struct {
	conn  C
	since time.Time
}

// Scheduler hands out read slots and the writer lock.
type Scheduler[C io.Closer] struct {
	cfg     Config[C]
	clock   Clock
	commits atomic.Uint64

	mu        sync.Mutex
	read      sem
	pin       sem // the read slots that sessions keep for a transaction, at most PoolSize-1: see AcquirePinned
	write     sem
	idle      []idleConn[C] // free read connections, oldest first
	writer    C
	hasWriter bool
	parked    int           // the read leases that gave up their slot: see Park
	pinSlots  int           // the pinned leases that hold their read slot, which a drain cannot empty: those not parked
	skipped   bool          // the last checkpoint attempt could not run
	draining  bool          // new reads queue until the readers have left
	drained   chan struct{} // closed when the last reader leaves during a drain

	stop chan struct{}
	done chan struct{}
}

// New returns a Scheduler. Call Start to run the reaper and checkpoint.
func New[C io.Closer](cfg Config[C]) *Scheduler[C] {
	if cfg.PoolSize <= 0 {
		cfg.PoolSize = 4
	}
	if cfg.IdleAfter <= 0 {
		cfg.IdleAfter = 20 * time.Second
	}
	if cfg.ReapEvery <= 0 {
		cfg.ReapEvery = 10 * time.Second
	}
	if cfg.DrainLimit <= 0 {
		cfg.DrainLimit = 100 * time.Millisecond
	}
	s := &Scheduler[C]{cfg: cfg, clock: cfg.Clock}
	if s.clock == nil {
		s.clock = realClock{}
	}
	s.read.cap = cfg.PoolSize
	s.pin.cap = max(1, cfg.PoolSize-1)
	s.write.cap = 1
	return s
}

// NewBudget starts a wait budget of d for one statement; 0 waits forever.
func (s *Scheduler[C]) NewBudget(d time.Duration) Budget {
	if d <= 0 {
		return Budget{}
	}
	return Budget{deadline: s.clock.Now().Add(d)}
}

// NoteCommit records a commit on the writer connection.
func (s *Scheduler[C]) NoteCommit() { s.commits.Add(1) }

// Commits returns the process-wide commit count.
func (s *Scheduler[C]) Commits() uint64 { return s.commits.Load() }

// AcquireRead waits for a read slot and returns it with a pooled connection.
func (s *Scheduler[C]) AcquireRead(ctx context.Context, b Budget) (*Lease[C], error) {
	if err := s.acquire(ctx, b, &s.read); err != nil {
		return nil, err
	}
	var c C
	have := false
	s.mu.Lock()
	if n := len(s.idle); n > 0 {
		c, have = s.idle[n-1].conn, true
		s.idle[n-1] = idleConn[C]{}
		s.idle = s.idle[:n-1]
	}
	s.mu.Unlock()
	if !have {
		var err error
		if c, err = s.cfg.OpenRead(); err != nil {
			s.releaseSem(&s.read)
			return nil, err
		}
	}
	return &Lease[C]{Conn: c}, nil
}

// AcquirePinned is AcquireRead for a slot that its holder keeps across statements, which a REPEATABLE READ
// transaction does. Pinned slots are at most PoolSize-1, or one for a pool of one: the slot that is left serves
// the statements of every other session, which would otherwise wait for the end of a transaction that sits
// idle. The wait for a pin is first-in first-out and bounded by b as any other. Release returns both.
func (s *Scheduler[C]) AcquirePinned(ctx context.Context, b Budget) (*Lease[C], error) {
	if err := s.acquire(ctx, b, &s.pin); err != nil {
		return nil, err
	}
	l, err := s.AcquireRead(ctx, b)
	if err != nil {
		s.releaseSem(&s.pin)
		return nil, err
	}
	s.mu.Lock()
	l.pinned = true
	s.pinSlots++
	s.mu.Unlock()
	return l, nil
}

// Park gives up the read slot of l, and keeps its connection, while the holder waits for something that another
// session has to finish: sessions that wait for each other's progress, as those of an advisory lock do, would
// otherwise fill the slots and keep the one that could let them go from running. A pinned lease keeps its pin.
// The connection is the holder's and stays open, so the owner of the connections must have ParkLimit more than
// PoolSize. Unpark takes a slot again. Park does nothing for a writer lease, a parked one, or when ParkLimit leases
// are parked; it reports whether l is parked.
func (s *Scheduler[C]) Park(l *Lease[C]) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.write || l.released || l.parked || s.parked >= s.cfg.ParkLimit {
		return l.parked
	}
	l.parked = true
	s.parked++
	if l.pinned {
		s.pinSlots--
	}
	s.release(&s.read)
	return true
}

// Unpark waits for a read slot for l, which Park gave up. On an error the lease stays parked, and Release still
// works.
func (s *Scheduler[C]) Unpark(ctx context.Context, b Budget, l *Lease[C]) error {
	s.mu.Lock()
	parked := l.parked
	s.mu.Unlock()
	if !parked {
		return nil
	}
	if err := s.acquire(ctx, b, &s.read); err != nil {
		return err
	}
	s.mu.Lock()
	l.parked = false
	s.parked--
	if l.pinned {
		s.pinSlots++
	}
	s.mu.Unlock()
	return nil
}

// AcquireWrite waits for the writer lock, then returns the writer
// connection. It holds no read slot while queued.
func (s *Scheduler[C]) AcquireWrite(ctx context.Context, b Budget) (*Lease[C], error) {
	if err := s.acquire(ctx, b, &s.write); err != nil {
		return nil, err
	}
	s.mu.Lock()
	c, have := s.writer, s.hasWriter
	s.mu.Unlock()
	if !have {
		var err error
		if c, err = s.cfg.OpenWrite(); err != nil {
			s.releaseSem(&s.write)
			return nil, err
		}
		s.mu.Lock()
		s.writer, s.hasWriter = c, true
		s.mu.Unlock()
	}
	return &Lease[C]{Conn: c, write: true}, nil
}

// Release returns a lease. The next waiter, if any, gets the slot at once.
func (s *Scheduler[C]) Release(l *Lease[C]) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.released {
		return pgerr.New(pgerr.InternalError, "lease released twice")
	}
	l.released = true
	if l.write {
		s.release(&s.write)
		return nil
	}
	s.idle = append(s.idle, idleConn[C]{l.Conn, s.clock.Now()})
	if l.parked {
		s.parked--
	} else {
		s.release(&s.read)
		if l.pinned {
			s.pinSlots--
		}
	}
	if l.pinned {
		s.release(&s.pin)
	}
	return nil
}

func (s *Scheduler[C]) releaseSem(m *sem) {
	s.mu.Lock()
	s.release(m)
	s.mu.Unlock()
}

// release hands the slot to the oldest waiter or frees it. During a drain a
// read slot is only freed, and the last one wakes the reaper. Caller holds mu.
func (s *Scheduler[C]) release(m *sem) {
	if s.draining && m == &s.read {
		if m.used--; m.used == 0 {
			close(s.drained)
		}
		return
	}
	if el := m.q.Front(); el != nil {
		w := m.q.Remove(el).(*waiter)
		w.granted = true
		close(w.ready)
		return
	}
	m.used--
}

func (s *Scheduler[C]) acquire(ctx context.Context, b Budget, m *sem) error {
	if ctx.Err() != nil {
		return cancelErr(ctx)
	}
	s.mu.Lock()
	if m.used < m.cap && m.q.Len() == 0 && !(s.draining && m == &s.read) {
		m.used++
		s.mu.Unlock()
		return nil
	}
	if b.nowait {
		s.mu.Unlock()
		return pgerr.New(pgerr.LockNotAvailable, "could not obtain lock at once")
	}
	var expire <-chan time.Time
	if !b.deadline.IsZero() {
		rem := b.deadline.Sub(s.clock.Now())
		if rem <= 0 {
			s.mu.Unlock()
			return lockTimeoutErr()
		}
		t := s.clock.NewTimer(rem)
		defer t.Stop()
		expire = t.C()
	}
	w := &waiter{ready: make(chan struct{})}
	el := m.q.PushBack(w)
	s.mu.Unlock()

	var err error
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		err = cancelErr(ctx)
	case <-expire:
		err = lockTimeoutErr()
	}
	s.mu.Lock()
	if w.granted {
		s.release(m) // granted while giving up: pass the slot on
	} else {
		m.q.Remove(el)
	}
	s.mu.Unlock()
	return err
}

func lockTimeoutErr() error {
	return pgerr.New(pgerr.LockNotAvailable, "canceling statement due to lock timeout")
}

// cancelErr maps a finished context to its error: the context's cause if it
// is a *pgerr.Error, else 57014.
func cancelErr(ctx context.Context) error {
	if pe, ok := context.Cause(ctx).(*pgerr.Error); ok {
		return pe
	}
	if ctx.Err() == context.DeadlineExceeded {
		return pgerr.New(pgerr.QueryCanceled, "canceling statement due to statement timeout")
	}
	return pgerr.New(pgerr.QueryCanceled, "canceling statement due to user request")
}

// reap closes read connections idle for IdleAfter, keeping at least one
// connection open, and shrinks the idle ones that remain.
func (s *Scheduler[C]) reap() {
	now := s.clock.Now()
	var closing []C
	s.mu.Lock()
	i := 0
	for i < len(s.idle) && now.Sub(s.idle[i].since) >= s.cfg.IdleAfter && s.read.used+len(s.idle)-i > 1 {
		closing = append(closing, s.idle[i].conn)
		i++
	}
	n := copy(s.idle, s.idle[i:])
	clear(s.idle[n:])
	s.idle = s.idle[:n]
	if s.cfg.Shrink != nil {
		for _, ic := range s.idle {
			s.cfg.Shrink(ic.conn)
		}
	}
	s.mu.Unlock()
	for _, c := range closing {
		c.Close()
	}
	if s.cfg.AfterReap != nil {
		s.cfg.AfterReap(len(closing))
	}
}

// checkpoint runs the checkpoint action on the writer connection when it is
// due (Config.CheckpointDue), the writer lock is free and no read snapshot is
// pinned. Overlapping reads must not starve it: if it could not run on the previous attempt either and reads
// are the cause, it drains. New reads queue and the readers get up to
// Config.DrainLimit to finish; then, if nothing is pinned, the checkpoint
// runs with the reads still held back. A tick that cannot run only because
// the writer is busy, or while a pinned lease holds its read slot, never drains.
func (s *Scheduler[C]) checkpoint() {
	if s.cfg.CheckpointDue != nil && !s.cfg.CheckpointDue() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.canCheckpoint() {
		s.checkpointNow()
		return
	}
	if !s.skipped || s.read.used == 0 || s.pinSlots > 0 { // a pinned lease keeps its read slot, so the drain would end at its limit
		s.skipped = true
		return
	}
	s.draining, s.drained = true, make(chan struct{})
	drained := s.drained
	t := s.clock.NewTimer(s.cfg.DrainLimit)
	s.mu.Unlock()
	stopped := false
	select {
	case <-drained:
	case <-t.C():
	case <-s.stop:
		stopped = true
	}
	t.Stop()
	s.mu.Lock()
	if !stopped && s.canCheckpoint() {
		s.checkpointNow()
	}
	s.draining = false
	for s.read.used < s.read.cap {
		el := s.read.q.Front()
		if el == nil {
			break
		}
		w := s.read.q.Remove(el).(*waiter)
		w.granted = true
		close(w.ready)
		s.read.used++
	}
}

// canCheckpoint reports whether the checkpoint may run now. Caller holds mu.
func (s *Scheduler[C]) canCheckpoint() bool {
	return s.hasWriter && s.write.used == 0 && s.read.used == 0
}

// checkpointNow holds the writer lock while it runs the checkpoint with mu
// unlocked. Caller holds mu, which is held again on return.
func (s *Scheduler[C]) checkpointNow() {
	s.write.used++
	w := s.writer
	s.mu.Unlock()
	s.cfg.Checkpoint(w)
	s.mu.Lock()
	s.release(&s.write)
	s.skipped = false
}

// Start runs the idle reaper in one background goroutine until Close. After
// each reap it runs Config.Checkpoint, if set.
func (s *Scheduler[C]) Start() {
	s.stop, s.done = make(chan struct{}), make(chan struct{})
	reap := s.clock.NewTicker(s.cfg.ReapEvery)
	go func() {
		defer close(s.done)
		defer reap.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-reap.C():
				s.reap()
				if s.cfg.Checkpoint != nil {
					s.checkpoint()
				}
			}
		}
	}()
}

// Close stops the background goroutine and closes the idle read connections
// and the writer connection. Call it once, after every lease is released and
// with no waiters queued and no later acquires; it does not check.
func (s *Scheduler[C]) Close() {
	if s.stop != nil {
		close(s.stop)
		<-s.done
	}
	s.mu.Lock()
	idle, w, hasW := s.idle, s.writer, s.hasWriter
	s.idle, s.hasWriter = nil, false
	s.mu.Unlock()
	for _, ic := range idle {
		ic.conn.Close()
	}
	if hasW {
		w.Close()
	}
}
