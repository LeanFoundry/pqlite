// Package advlock is the table of advisory locks of the server (lock.c and lmgr.c of PostgreSQL, lock tags of type
// LOCKTAG_ADVISORY): one table for every session of the process, whose locks are the keys that applications choose.
//
// A lock is held by an Owner, a session, at one of two levels: the session level, which lasts until it is released
// or the session ends, and the transaction level, which the transaction ends. Both are counted: a lock taken twice
// is held until it is released twice. Shared locks conflict only with exclusive ones; an exclusive lock conflicts
// with every lock of another owner. An owner never conflicts with itself. A request that conflicts waits in the
// order of arrival, and a request does not pass a waiter that it conflicts with, unless its owner holds a lock that
// that waiter waits for (place).
//
// Deadlock detection is only that of JoinWaitQueue: sessions that wait for each other in any other way wait until
// one of them is cancelled or its lock_timeout or statement_timeout ends the wait.
package advlock

import (
	"sync"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Key is the tag of an advisory lock: the database and the key of the application. A bigint key and a pair of
// integers are different locks even when their bits agree (the tag's fourth field, 1 and 2, in lockfuncs.c).
type Key struct {
	DB   string
	A, B uint32
	Pair bool
}

// Int8Key is the key of the bigint forms of the functions: the high half and the low half of the number.
func Int8Key(db string, k int64) Key { return Key{DB: db, A: uint32(uint64(k) >> 32), B: uint32(k)} }

// Int4Key is the key of the forms with two integers.
func Int4Key(db string, a, b int32) Key { return Key{DB: db, A: uint32(a), B: uint32(b), Pair: true} }

// Mode is the lock mode: ShareLock or ExclusiveLock.
type Mode uint8

const (
	Share Mode = iota
	Exclusive
)

// String is the name of the lock type that lock_timeout and the warnings of unlock show.
func (m Mode) String() string {
	if m == Share {
		return "ShareLock"
	}
	return "ExclusiveLock"
}

// Level is the length of a hold.
type Level uint8

const (
	Session Level = iota
	Xact
)

// Held is a lock that an owner took, as the transaction notes it for its end.
type Held struct {
	Key  Key
	Mode Mode
	N    int // how many times it was taken in a row
}

// Owner is the holder of locks, one for each session. The zero value is ready; it must not be copied.
type Owner struct {
	keys map[Key]struct{} // the locks it holds or has held, guarded by the table's mutex
}

// Wait says how a request may wait.
type Wait struct {
	// Block makes a request that conflicts wait; without it the request fails with false.
	Block bool
	// Cancel, if not nil, is polled while waiting: an error ends the wait with it (CHECK_FOR_INTERRUPTS).
	Cancel func() error
	// Deadline, if not zero, is when the wait ends with lock_timeout's error.
	Deadline time.Time
}

type hold struct{ n [2][2]int } // by mode and level

func (h *hold) total() (n int) {
	for _, m := range h.n {
		n += m[0] + m[1]
	}
	return n
}

func (h *hold) has(m Mode) bool { return h.n[m][Session]+h.n[m][Xact] > 0 }

type waiter struct {
	o       *Owner
	mode    Mode
	level   Level
	ready   chan struct{}
	granted bool
}

type lock struct {
	holds map[*Owner]*hold
	queue []*waiter
}

// Table is the table of locks of the server. The zero value is ready.
type Table struct {
	mu    sync.Mutex
	locks map[Key]*lock
}

func conflicts(a, b Mode) bool { return a == Exclusive || b == Exclusive }

// conflictsWithHolders says that mode m of o conflicts with a lock that another owner holds.
func (l *lock) conflictsWithHolders(o *Owner, m Mode) bool {
	for p, h := range l.holds {
		if p == o {
			continue
		}
		for pm := range h.n {
			if h.has(Mode(pm)) && conflicts(m, Mode(pm)) {
				return true
			}
		}
	}
	return false
}

func (l *lock) grant(k Key, o *Owner, m Mode, lv Level) {
	if l.holds == nil {
		l.holds = map[*Owner]*hold{}
	}
	h := l.holds[o]
	if h == nil {
		h = &hold{}
		l.holds[o] = h
	}
	h.n[m][lv]++
	if o.keys == nil {
		o.keys = map[Key]struct{}{}
	}
	o.keys[k] = struct{}{}
}

// wake grants the waiters that can have the lock now, in the order of the queue: one that conflicts with a lock held
// or with a waiter ahead of it stays.
func (l *lock) wake(k Key) {
	var ahead []Mode
	kept := l.queue[:0]
	for _, w := range l.queue {
		ok := !l.conflictsWithHolders(w.o, w.mode)
		for _, a := range ahead {
			ok = ok && !conflicts(w.mode, a)
		}
		if ok {
			l.grant(k, w.o, w.mode, w.level)
			w.granted = true
			close(w.ready)
			continue
		}
		ahead = append(ahead, w.mode)
		kept = append(kept, w)
	}
	clear(l.queue[len(kept):])
	l.queue = kept
}

func (t *Table) lockFor(k Key) *lock {
	if t.locks == nil {
		t.locks = map[Key]*lock{}
	}
	l := t.locks[k]
	if l == nil {
		l = &lock{}
		t.locks[k] = l
	}
	return l
}

// drop forgets the lock when nobody holds or waits for it.
func (t *Table) drop(k Key, l *lock) {
	if len(l.holds) == 0 && len(l.queue) == 0 {
		delete(t.locks, k)
	}
}

// pollInterval is how often a waiting request looks at its cancel and its deadline.
const pollInterval = 10 * time.Millisecond

// lockTimeout is the error of a wait that reached its deadline.
func lockTimeout() error {
	return pgerr.New(pgerr.LockNotAvailable, "canceling statement due to lock timeout")
}

// modeSet is a set of lock modes, the masks of lock.c.
type modeSet uint8

func (s modeSet) with(m Mode) modeSet { return s | 1<<m }

// conflictsWith says that mode m conflicts with a mode of s.
func (m Mode) conflictsWith(s modeSet) bool { return s&(1<<Exclusive) != 0 || m == Exclusive && s != 0 }

// modes is what the owner holds of the lock; a nil hold holds nothing.
func (h *hold) modes() (s modeSet) {
	if h == nil {
		return 0
	}
	for m := range h.n {
		if h.has(Mode(m)) {
			s = s.with(Mode(m))
		}
	}
	return s
}

// place says where a request that conflicts joins the queue, and whether it may have the lock at once instead
// (JoinWaitQueue, proc.c:1243-1300). A request goes before the first waiter that must wait for what its owner
// holds already, since that waiter cannot go on until the owner has finished: if nothing ahead of that point
// conflicts with the request, it is granted; if the waiter also holds what the request conflicts with, the two wait
// for each other, which PostgreSQL reports as a deadlock.
func (l *lock) place(o *Owner, m Mode) (at int, grant, deadlock bool) {
	at = len(l.queue)
	mine := l.holds[o].modes()
	if mine == 0 {
		return at, false, false
	}
	var ahead modeSet
	for i, q := range l.queue {
		if q.mode.conflictsWith(mine) {
			if m.conflictsWith(l.holds[q.o].modes()) {
				return i, false, true
			}
			return i, !m.conflictsWith(ahead) && !l.conflictsWithHolders(o, m), false
		}
		ahead = ahead.with(q.mode)
	}
	return at, false, false
}

// Acquire takes the lock k in mode m at level lv for o. It returns false, with no wait, when it conflicts and
// w.Block is not set. A wait ends with the error of w.Cancel or of the deadline, and takes nothing. A request that
// would wait for an owner that waits for it, with only the two of them in the queue's way, is a deadlock (40P01),
// or false without w.Block; deadlocks of more owners are not found.
func (t *Table) Acquire(o *Owner, k Key, m Mode, lv Level, w Wait) (bool, error) {
	t.mu.Lock()
	l := t.lockFor(k)
	var waiting modeSet
	for _, q := range l.queue {
		waiting = waiting.with(q.mode)
	}
	if !m.conflictsWith(waiting) && !l.conflictsWithHolders(o, m) {
		l.grant(k, o, m, lv)
		t.mu.Unlock()
		return true, nil
	}
	at, grant, deadlock := l.place(o, m)
	if grant {
		l.grant(k, o, m, lv)
		t.mu.Unlock()
		return true, nil
	}
	if !w.Block || deadlock {
		t.drop(k, l)
		t.mu.Unlock()
		if deadlock && w.Block {
			return false, pgerr.New(pgerr.TRDeadlockDetected, "deadlock detected")
		}
		return false, nil
	}
	q := &waiter{o: o, mode: m, level: lv, ready: make(chan struct{})}
	l.queue = append(l.queue, nil)
	copy(l.queue[at+1:], l.queue[at:])
	l.queue[at] = q
	t.mu.Unlock()

	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-q.ready:
			return true, nil
		case <-tick.C:
		}
		var err error
		if w.Cancel != nil {
			err = w.Cancel()
		}
		if err == nil && !w.Deadline.IsZero() && !time.Now().Before(w.Deadline) {
			err = lockTimeout()
		}
		if err != nil {
			t.mu.Lock()
			defer t.mu.Unlock()
			if q.granted { // it came with the cancel: give it back
				t.release(o, k, m, lv)
				return false, err
			}
			l := t.locks[k]
			for i, x := range l.queue {
				if x == q {
					l.queue = append(l.queue[:i], l.queue[i+1:]...)
					break
				}
			}
			l.wake(k) // a waiter behind it may go on now
			t.drop(k, l)
			return false, err
		}
	}
}

// release lowers the count of one hold; the caller holds the mutex. It reports whether there was one.
func (t *Table) release(o *Owner, k Key, m Mode, lv Level) bool {
	l := t.locks[k]
	if l == nil {
		return false
	}
	h := l.holds[o]
	if h == nil || h.n[m][lv] == 0 {
		return false
	}
	h.n[m][lv]--
	if h.total() == 0 {
		delete(l.holds, o)
		delete(o.keys, k)
	}
	l.wake(k)
	t.drop(k, l)
	return true
}

// Release gives up one hold of the lock that o took at level lv in mode m, and reports whether it held one.
func (t *Table) Release(o *Owner, k Key, m Mode, lv Level) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.release(o, k, m, lv)
}

// Would says whether Acquire of m for o would grant the lock k at once, and changes nothing.
func (t *Table) Would(o *Owner, k Key, m Mode) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.locks[k]
	if l == nil {
		return true
	}
	var waiting modeSet
	for _, q := range l.queue {
		waiting = waiting.with(q.mode)
	}
	if !m.conflictsWith(waiting) && !l.conflictsWithHolders(o, m) {
		return true
	}
	_, grant, _ := l.place(o, m)
	return grant
}

// Counts is a copy of what an owner holds, by mode and level, for a statement that is run again and must be answered
// by the locks that its first run saw: the replay changes the copy and never the table.
type Counts map[Key][2][2]int

// Counts copies the holds of o.
func (t *Table) Counts(o *Owner) Counts {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := make(Counts, len(o.keys))
	for k := range o.keys {
		c[k] = t.locks[k].holds[o].n
	}
	return c
}

// Clone copies c.
func (c Counts) Clone() Counts {
	d := make(Counts, len(c))
	for k, n := range c {
		d[k] = n
	}
	return d
}

// Holds says whether c has the lock k in mode m at either level.
func (c Counts) Holds(k Key, m Mode) bool { return c[k][m][Session]+c[k][m][Xact] > 0 }

// Add counts one more hold of the lock k in mode m at level lv.
func (c Counts) Add(k Key, m Mode, lv Level) {
	n := c[k]
	n[m][lv]++
	c[k] = n
}

// Drop gives up one hold of the lock k in mode m at level lv, and says whether there was one.
func (c Counts) Drop(k Key, m Mode, lv Level) bool {
	n := c[k]
	if n[m][lv] == 0 {
		return false
	}
	n[m][lv]--
	c[k] = n
	return true
}

// DropAll gives up every hold at level lv.
func (c Counts) DropAll(lv Level) {
	for k, n := range c {
		n[Share][lv], n[Exclusive][lv] = 0, 0
		c[k] = n
	}
}

// ReleaseAll gives up every hold of o at level lv.
func (t *Table) ReleaseAll(o *Owner, lv Level) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range o.keys {
		l := t.locks[k]
		h := l.holds[o]
		h.n[Share][lv], h.n[Exclusive][lv] = 0, 0
		if h.total() == 0 {
			delete(l.holds, o)
			delete(o.keys, k)
		}
		l.wake(k)
		t.drop(k, l)
	}
}
