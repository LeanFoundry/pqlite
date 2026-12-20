// Package rowlock is the table of row locks of the server (FOR KEY SHARE, FOR SHARE, FOR NO KEY UPDATE and FOR UPDATE
// of heapam.c): one table for every session of the process, whose keys are a row of a physical table. A session that
// locks rows does not hold SQLite's one writer for it; the writers that would change a locked row look here.
//
// A lock is held by an Owner, a session, until its transaction ends, or until a savepoint is rolled back to or a
// statement fails. The owner keeps a log of what it acquired, so that ReleaseTo undoes a part of it, upgrades
// included. An owner never conflicts with itself, and a request that is weaker than what the owner holds takes
// nothing. The modes follow the conflict table of PostgreSQL (explicit-locking, Table 13.3); the set of conflicts of
// each mode contains that of the mode below it, so an owner has one mode for a row, the strongest it asked for.
//
// The table also knows which owner holds the writer and which wait for it. Owners that wait for each other, for a
// row or for the writer, are a deadlock, which the owner that closes the cycle gets as 40P01. Deadlocks that go
// through advisory locks are not found; those waits end at lock_timeout.
package rowlock

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Key is a row: the physical table (the SQLite name, which a partition shares with its parent) and its rowid.
type Key struct {
	Table string
	Row   int64
}

// Mode is a lock strength, the numbers of analyze.LockStrength.
type Mode uint8

const (
	KeyShare Mode = 1 + iota
	Share
	NoKeyUpdate
	Update
)

// conflict is the conflict table: bit n of conflict[m] says that m conflicts with Mode n.
var conflict = [5]uint8{
	KeyShare:    1 << Update,
	Share:       1<<NoKeyUpdate | 1<<Update,
	NoKeyUpdate: 1<<Share | 1<<NoKeyUpdate | 1<<Update,
	Update:      1<<KeyShare | 1<<Share | 1<<NoKeyUpdate | 1<<Update,
}

// Conflict says that a lock of mode a and one of mode b, held by two owners, cannot both be held.
func Conflict(a, b Mode) bool { return conflict[a]&(1<<b) != 0 }

// Policy says what a request does when the row is locked by another owner.
type Policy uint8

const (
	// Block waits.
	Block Policy = iota
	// NoWait fails with 55P03 and names Wait.Rel.
	NoWait
	// Skip returns false and no error.
	Skip
)

// Wait says how a request may wait.
type Wait struct {
	Policy Policy
	// Rel is the relation that the NOWAIT error names.
	Rel string
	// Cancel, if not nil, is polled while waiting: an error ends the wait with it (CHECK_FOR_INTERRUPTS).
	Cancel func() error
	// Deadline, if not zero, is when the wait ends with lock_timeout's error.
	Deadline time.Time
}

type hold struct {
	o *Owner
	m Mode
}

type lock struct{ holds []hold }

func (l *lock) mode(o *Owner) Mode {
	for _, h := range l.holds {
		if h.o == o {
			return h.m
		}
	}
	return 0
}

// blocker is a holder other than o of a lock that conflicts with m, or nil.
func (l *lock) blocker(o *Owner, m Mode) *Owner {
	for _, h := range l.holds {
		if h.o != o && Conflict(m, h.m) {
			return h.o
		}
	}
	return nil
}

func (l *lock) set(o *Owner, m Mode) {
	for i := range l.holds {
		if l.holds[i].o == o {
			l.holds[i].m = m
			return
		}
	}
	l.holds = append(l.holds, hold{o, m})
}

func (l *lock) remove(o *Owner) {
	for i := range l.holds {
		if l.holds[i].o == o {
			l.holds = append(l.holds[:i], l.holds[i+1:]...)
			return
		}
	}
}

// entry is one change of an owner's locks: the mode it had of the row before (0 for none).
type entry struct {
	k    Key
	prev Mode
}

// Owner is the holder of locks, one for each session. The zero value is ready; it must not be copied.
type Owner struct {
	log []entry // guarded by the table's mutex
	n   atomic.Int64

	// what the owner waits for now, guarded by the table's mutex
	waitKey    Key
	waitMode   Mode // 0 when not waiting for a row
	waitWriter bool
}

// Table is the table of row locks of the server. The zero value is ready.
type Table struct {
	mu      sync.Mutex
	locks   map[Key]*lock
	writer  *Owner
	waiting int           // the waits that listen to changed
	changed chan struct{} // closed when a lock is released, while someone waits
	total   atomic.Int64  // the rows locked, by any owner
}

// pollInterval is how often a waiting request looks at its cancel and its deadline.
const pollInterval = 10 * time.Millisecond

func lockTimeout() error {
	return pgerr.New(pgerr.LockNotAvailable, "canceling statement due to lock timeout")
}

func deadlock() error { return pgerr.New(pgerr.TRDeadlockDetected, "deadlock detected") }

// OthersHold says that an owner other than o holds a lock. It is cheap: writers ask it at the start of each statement.
func (t *Table) OthersHold(o *Owner) bool { return t.total.Load() > o.n.Load() }

// Held is the number of rows that o holds a lock on.
func (t *Table) Held(o *Owner) int64 { return o.n.Load() }

// Conflicts says that Acquire of m for o would have to wait for another owner.
func (t *Table) Conflicts(o *Owner, k Key, m Mode) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.locks[k]
	return l != nil && l.blocker(o, m) != nil
}

// SetWriter notes the owner that holds the writer; nil says that nobody does.
func (t *Table) SetWriter(o *Owner) {
	t.mu.Lock()
	t.writer = o
	t.mu.Unlock()
}

// IsWriter says that o is the owner that SetWriter noted last.
func (t *Table) IsWriter(o *Owner) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writer == o
}

// edges are the owners that o waits for now.
func (t *Table) edges(o *Owner) (out []*Owner) {
	if o.waitMode != 0 {
		if l := t.locks[o.waitKey]; l != nil {
			for _, h := range l.holds {
				if h.o != o && Conflict(o.waitMode, h.m) {
					out = append(out, h.o)
				}
			}
		}
	}
	if o.waitWriter && t.writer != nil && t.writer != o {
		out = append(out, t.writer)
	}
	return out
}

// cycle says that o, which has just started to wait, waits for itself.
func (t *Table) cycle(o *Owner) bool {
	seen := map[*Owner]bool{}
	stack := t.edges(o)
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if p == o {
			return true
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		stack = append(stack, t.edges(p)...)
	}
	return false
}

// block waits once, until a lock is released or the poll interval passes, for the row k that o cannot lock in mode
// m. The caller holds the mutex, which block gives up while it sleeps. It fails with the error of the cancel or the
// deadline, or with 40P01 when the wait closes a cycle.
func (t *Table) block(o *Owner, k Key, m Mode, w Wait) error {
	o.waitKey, o.waitMode = k, m
	if t.cycle(o) {
		return deadlock()
	}
	if t.changed == nil {
		t.changed = make(chan struct{})
	}
	ch := t.changed
	t.waiting++
	t.mu.Unlock()
	timer := time.NewTimer(pollInterval)
	select {
	case <-ch:
	case <-timer.C:
	}
	timer.Stop()
	t.mu.Lock()
	t.waiting--
	var err error
	if w.Cancel != nil {
		err = w.Cancel()
	}
	if err == nil && !w.Deadline.IsZero() && !time.Now().Before(w.Deadline) {
		err = lockTimeout()
	}
	return err
}

// Acquire takes the row lock k in mode m for o. It returns false, with no error, when another owner holds a
// conflicting lock and w.Policy is Skip. A wait ends with the error of w.Cancel or of the deadline, with 40P01 when
// the owners wait for each other, and takes nothing.
func (t *Table) Acquire(o *Owner, k Key, m Mode, w Wait) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() { o.waitMode = 0 }()
	for {
		l := t.locks[k]
		var prev Mode
		if l != nil {
			if prev = l.mode(o); prev >= m {
				return true, nil
			}
			if l.blocker(o, m) != nil {
				switch w.Policy {
				case Skip:
					return false, nil
				case NoWait:
					return false, pgerr.New(pgerr.LockNotAvailable, "could not obtain lock on row in relation \"%s\"", w.Rel)
				}
				if err := t.block(o, k, m, w); err != nil {
					return false, err
				}
				continue
			}
		}
		if l == nil {
			if t.locks == nil {
				t.locks = map[Key]*lock{}
			}
			l = &lock{}
			t.locks[k] = l
		}
		l.set(o, m)
		o.log = append(o.log, entry{k, prev})
		if prev == 0 {
			o.n.Add(1)
			t.total.Add(1)
		}
		return true, nil
	}
}

// WaitFree waits until Acquire of m for o would not wait, and takes nothing. It fails like a blocking Acquire.
func (t *Table) WaitFree(o *Owner, k Key, m Mode, w Wait) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() { o.waitMode = 0 }()
	for {
		l := t.locks[k]
		if l == nil || l.blocker(o, m) == nil {
			return nil
		}
		if err := t.block(o, k, m, w); err != nil {
			return err
		}
	}
}

// WaitWriter says that o is about to wait for the writer, which SetWriter names: it fails with 40P01 when the
// holder of the writer waits, through rows or the writer, for o. The returned function ends the wait.
func (t *Table) WaitWriter(o *Owner) (done func(), err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o.waitWriter = true
	if t.cycle(o) {
		o.waitWriter = false
		return nil, deadlock()
	}
	return func() {
		t.mu.Lock()
		o.waitWriter = false
		t.mu.Unlock()
	}, nil
}

// Mark is a point of o's locks that ReleaseTo goes back to.
func (t *Table) Mark(o *Owner) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(o.log)
}

// ReleaseTo undoes what o acquired after mark: a lock taken is released, an upgrade goes back to the mode before.
func (t *Table) ReleaseTo(o *Owner, mark int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if mark >= len(o.log) {
		return
	}
	for i := len(o.log) - 1; i >= mark; i-- {
		e := o.log[i]
		l := t.locks[e.k]
		if e.prev != 0 {
			l.set(o, e.prev)
			continue
		}
		l.remove(o)
		if len(l.holds) == 0 {
			delete(t.locks, e.k)
		}
		o.n.Add(-1)
		t.total.Add(-1)
	}
	clear(o.log[mark:])
	o.log = o.log[:mark]
	if mark == 0 {
		o.log = nil
	}
	if t.waiting > 0 && t.changed != nil {
		close(t.changed)
		t.changed = nil
	}
}

// ReleaseAll gives up every lock of o.
func (t *Table) ReleaseAll(o *Owner) { t.ReleaseTo(o, 0) }
