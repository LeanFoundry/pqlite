package session

import (
	"context"
	"time"

	"github.com/LeanFoundry/pqlite/internal/advlock"
)

// AdvisoryLock implements pgfunc.AdvisoryInfo: the lock goes in the table that every session of the server shares,
// under the database of the session. A transaction level lock is noted for the end of the transaction, or of the
// savepoint that rolls back. A request that waits ends when cancel, which the function passes, reports a cancel or
// the statement_timeout, or when lock_timeout, counted from the start of the wait as the lock manager does, is over.
//
// A statement that waits holds no read slot, which the session that would let the lock go may need (see
// sched.Scheduler.Park). A statement on the writer keeps the writer, as every statement of a write transaction does.
func (s *Session) AdvisoryLock(k advlock.Key, m advlock.Mode, lv advlock.Level, wait bool, cancel func() error) (bool, error) {
	k.DB = s.database
	if s.replay { // the statement has run once: answer from the copy of the locks, and take nothing
		if wait || s.replayAt.Holds(k, m) || s.handler.locks.Would(&s.advisory, k, m) {
			s.replayAt.Add(k, m, lv)
			return true, nil
		}
		return false, nil
	}
	w := advlock.Wait{Cancel: cancel}
	got, err := s.handler.locks.Acquire(&s.advisory, k, m, lv, w)
	if !got && err == nil && wait {
		w.Block = true
		d := time.Duration(s.intVal(lockTimeout)) * time.Millisecond
		if d > 0 {
			w.Deadline = time.Now().Add(d)
		}
		got, err = s.waitForLock(k, m, lv, w, d)
	}
	if got && lv == advlock.Xact {
		s.noteXactLock(k, m)
	}
	return got, err
}

// waitForLock is the blocking Acquire of a statement, with its read slot given up while it waits. If the slot
// cannot be had again (the statement is cancelled, or lock_timeout of d passes), the lock that was taken is given back.
func (s *Session) waitForLock(k advlock.Key, m advlock.Mode, lv advlock.Level, w advlock.Wait, d time.Duration) (bool, error) {
	l := s.stmtLease
	if l == nil || !s.sched.Park(l) {
		return s.handler.locks.Acquire(&s.advisory, k, m, lv, w)
	}
	got, err := s.handler.locks.Acquire(&s.advisory, k, m, lv, w)
	ctx := s.stmtCtx
	if ctx == nil {
		ctx = context.Background()
	}
	if uerr := s.sched.Unpark(ctx, s.sched.NewBudget(d), l); uerr != nil {
		if got {
			s.handler.locks.Release(&s.advisory, k, m, lv)
		}
		if err == nil {
			err = uerr
		}
		return false, err
	}
	return got, err
}

// noteXactLock notes a transaction level lock for the end of the transaction. A lock taken again right after
// itself, in the same savepoint, is one entry with a count.
func (s *Session) noteXactLock(k advlock.Key, m advlock.Mode) {
	floor := 0 // the entries before it belong to the savepoints that are open
	if n := len(s.frames); n > 0 {
		floor = s.frames[n-1].locks
	}
	if n := len(s.xactLocks); n > floor && s.xactLocks[n-1].Key == k && s.xactLocks[n-1].Mode == m {
		s.xactLocks[n-1].N++
		return
	}
	s.xactLocks = append(s.xactLocks, advlock.Held{Key: k, Mode: m, N: 1})
}

// AdvisoryUnlock implements pgfunc.AdvisoryInfo.
func (s *Session) AdvisoryUnlock(k advlock.Key, m advlock.Mode) bool {
	k.DB = s.database
	if s.replay {
		return s.replayAt.Drop(k, m, advlock.Session)
	}
	return s.handler.locks.Release(&s.advisory, k, m, advlock.Session)
}

// AdvisoryUnlockAll implements pgfunc.AdvisoryInfo.
func (s *Session) AdvisoryUnlockAll() {
	if s.replay {
		s.replayAt.DropAll(advlock.Session)
		return
	}
	s.handler.locks.ReleaseAll(&s.advisory, advlock.Session)
}

// releaseXactLocks gives up the transaction level locks taken after the first n entries: all of them (n = 0) at the
// end of the transaction, those of a savepoint's subtransaction (n = the count when it began) when it rolls back.
func (s *Session) releaseXactLocks(n int) {
	for _, h := range s.xactLocks[n:] {
		for range h.N {
			s.handler.locks.Release(&s.advisory, h.Key, h.Mode, advlock.Xact)
		}
	}
	s.xactLocks = s.xactLocks[:n]
}
