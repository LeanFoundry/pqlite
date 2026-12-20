package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/rowlock"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// Row locks. A session that holds the writer is alone: nobody else locks a row or writes while it does. A locking SELECT
// at the top of a READ COMMITTED statement therefore runs on the writer, notes the rows it returns in the table of
// rowlock, and gives the writer back (register mode); the writers of the other sessions look in that table (see
// internal/rowlock). Everything else that locks keeps the writer to the end of its transaction, as the session that
// holds it needs no registered lock, and only waits for the locks that others have registered (check mode).

// errRowLockConflict is what a statement of register mode returns for a row that another session holds: nothing has gone to
// the client, so runWithWriter gives the writer back, waits until the row is free (s.lockKey, s.lockMode) and runs the
// statement again. It never leaves runWithWriter.
//
// It is a *pgerr.Error, which the layers between SQLite and runWithWriter pass on as it is; if one leaks, the client sees
// 55P03 as a lock that could not be had.
var errRowLockConflict = pgerr.New(pgerr.LockNotAvailable, "could not obtain lock on row")

// rowLockBudget is the number of rows that one transaction registers: a locking SELECT of a transaction that holds more
// keeps the writer.
const rowLockBudget = 100000

// runWithWriter is the run of a statement that may need the writer, for run, which returns errNeedWriter when it does and
// the session has none: the writer is taken and run is called again, on what the writer sees. A statement that registers its
// row locks (register mode) lets the writer go when it is done; if it meets a row that another session holds, the writer
// goes at once, the statement waits for the row without it, and the whole statement runs again.
func (s *Session) runWithWriter(ctx context.Context, run func() (string, error)) (string, error) {
	for {
		tag, err := run()
		if err != errNeedWriter {
			return tag, err
		}
		fresh := s.write == nil && !s.pinning() // nothing is written, and no snapshot is kept: the writer may go again
		mark := s.handler.rowLocks.Mark(&s.rowOwner)
		if _, err := s.writer(ctx); err != nil {
			return "", err
		}
		s.lockFresh, s.lockDone, s.lockSent, s.lockReg = fresh, false, false, false
		tag, err = run()
		if errors.Is(err, errRowLockConflict) {
			s.hookErrs = s.hookErrs[:0]
		}
		s.lockFresh = false
		switch {
		case errors.Is(err, errRowLockConflict):
			s.handler.rowLocks.ReleaseTo(&s.rowOwner, mark)
			s.abortWrite()
			_, deadline := s.lockWait()
			wait := rowlock.Wait{Deadline: deadline, Cancel: func() error {
				if ctx.Err() != nil {
					return sqlitex.MapError(context.Cause(ctx))
				}
				return nil
			}}
			if err := s.handler.rowLocks.WaitFree(&s.rowOwner, s.lockKey, s.lockMode, wait); err != nil {
				return "", err
			}
		case err == nil && s.lockDone:
			s.lockDone = false
			s.abortWrite()
			return tag, nil
		default:
			if err != nil && fresh && s.lockReg {
				// The statement took the writer for itself and wrote nothing: a failure inside a savepoint (the transaction
				// goes on with ROLLBACK TO) does not keep the writer to the end of the transaction.
				s.abortWrite()
			}
			return tag, err
		}
	}
}

// sentTracker notes in s.lockSent that a statement that runs again if it meets a locked row has sent a RowDescription or a
// row: from then on the statement waits in place, because a second run would send them twice.
type sentTracker struct {
	wire.Results
	s *Session
}

func (t *sentTracker) RowDescription(cols []wire.Column) {
	t.s.lockSent = true
	t.Results.RowDescription(cols)
}

func (t *sentTracker) DataRow(values [][]byte) error {
	t.s.lockSent = true
	return t.Results.DataRow(values)
}

// lockOut holds what a statement sends until the client may see it. Three statements use it: a statement of register mode
// holds its output until its rows are locked, because the client must not see a row that the statement could still have to
// run again for; a statement with WITH items that have triggers (runParts) holds it until the AFTER triggers have run, as
// PostgreSQL sends no row before; and a statement without the writer that calls a user function holds it until it is
// done, because a call may ask for the writer, which the statement then runs again on (runPlan, hold). Its bytes count
// against statement_mem; when they do not fit, the output is sent and the statement goes on without holding (for register
// mode the locks are all taken already, as the rows come, so it goes on in check mode; a call that asks for the writer
// after that is refused).
type lockOut struct {
	wire.Results
	events    []lockEvent
	mem       *pgfunc.Accountant
	used      int64
	buffering bool
}

// lockEvent is a RowDescription, a DataRow or a Notice that lockOut keeps.
type lockEvent struct {
	cols   []wire.Column
	values [][]byte
	notice *pgerr.Error
	row    bool
}

func (o *lockOut) RowDescription(cols []wire.Column) {
	if o.buffering {
		o.events = append(o.events, lockEvent{cols: cols})
		return
	}
	o.Results.RowDescription(cols)
}

func (o *lockOut) DataRow(values [][]byte) error {
	if !o.buffering {
		return o.Results.DataRow(values)
	}
	size := int64(24 * len(values))
	for _, v := range values {
		size += int64(len(v))
	}
	if o.mem.Reserve(size) != nil {
		if err := o.flush(); err != nil {
			return err
		}
		return o.Results.DataRow(values)
	}
	o.used += size
	row := make([][]byte, len(values))
	for i, v := range values {
		if v != nil {
			row[i] = append([]byte{}, v...)
		}
	}
	o.events = append(o.events, lockEvent{values: row, row: true})
	return nil
}

func (o *lockOut) Notice(e *pgerr.Error) {
	if o.buffering {
		o.events = append(o.events, lockEvent{notice: e})
		return
	}
	o.Results.Notice(e)
}

// flush sends what was kept, and the rest goes straight through.
func (o *lockOut) flush() error {
	o.buffering = false
	events := o.events
	o.discard()
	for _, e := range events {
		switch {
		case e.row:
			if err := o.Results.DataRow(e.values); err != nil {
				return err
			}
		case e.notice != nil:
			o.Results.Notice(e.notice)
		default:
			o.Results.RowDescription(e.cols)
		}
	}
	return nil
}

// discard drops what was kept and gives its bytes back.
func (o *lockOut) discard() {
	o.mem.Release(o.used)
	o.events, o.used = nil, 0
}

// lockRow is ExecCtx.LockRow of a locking SELECT: ids are the rowids of the rows of refs that the statement is about to use.
// In register mode (lo is buffering) each row is noted in the table, and a row that another session holds ends the
// attempt with errRowLockConflict, or with 55P03 for NOWAIT. In check mode the row is only waited for, in place.
func (s *Session) lockRow(conn *sqlitex.Conn, lo *lockOut, refs []rewrite.RowLockRef, ids []driver.Value) error {
	for i, ref := range refs {
		id, ok := ids[i].(int64)
		if !ok {
			continue
		}
		k, m := rowlock.Key{Table: ref.Phys, Row: id}, rowlock.Mode(ref.Strength)
		if lo != nil && lo.buffering && s.handler.rowLocks.Held(&s.rowOwner) >= rowLockBudget {
			if err := lo.flush(); err != nil {
				return err
			}
		}
		if lo != nil && lo.buffering {
			got, err := s.handler.rowLocks.Acquire(&s.rowOwner, k, m, rowlock.Wait{Policy: rowlock.Skip})
			if err != nil || got || ref.Wait == 1 {
				if err != nil {
					return err
				}
				continue
			}
			if ref.Wait == 2 {
				return noWait(ref.Rel)
			}
			s.lockKey, s.lockMode = k, m
			return errRowLockConflict
		}
		if err := s.rowFree(conn, k, m, ref.Wait == 2, ref.Rel); err != nil {
			return err
		}
	}
	return nil
}

// rowFree waits, with the writer, until no other session holds row k against mode m; with nowait it fails instead.
func (s *Session) rowFree(conn *sqlitex.Conn, k rowlock.Key, m rowlock.Mode, nowait bool, rel string) error {
	tb := &s.handler.rowLocks
	if !tb.Conflicts(&s.rowOwner, k, m) {
		return nil
	}
	if nowait {
		return noWait(rel)
	}
	_, deadline := s.lockWait()
	return tb.WaitFree(&s.rowOwner, k, m, rowlock.Wait{Cancel: conn.CancelErr, Deadline: deadline})
}

// noWait is the error of NOWAIT for a row of rel (heapam.c:5213).
func noWait(rel string) error {
	return pgerr.New(pgerr.LockNotAvailable, "could not obtain lock on row in relation \"%s\"", rel)
}

// sqlRowLock is pqlite_rowlock of the writer connection conn: the clause of a SELECT that is not at the top asks it for
// every row of its level (the writer is kept, so nothing is noted), and SKIP LOCKED asks it in the WHERE.
func (s *Session) sqlRowLock(conn *sqlitex.Conn, table string, row, strength, wait int64) (bool, error) {
	k, m := rowlock.Key{Table: table, Row: row}, rowlock.Mode(strength)
	if wait == 1 {
		return !s.handler.rowLocks.Conflicts(&s.rowOwner, k, m), nil
	}
	return true, s.rowFree(conn, k, m, wait == 2, s.physName(table))
}

// physName is the name of the relation of a physical table "t<oid>", or the table's name when it cannot be found.
func (s *Session) physName(table string) string {
	if oid, err := strconv.ParseUint(table[min(1, len(table)):], 10, 32); err == nil && s.ctx != nil && s.stmtCtx != nil {
		if cl, err := s.ctx.Snapshot.Class(s.stmtCtx, uint32(oid)); err == nil && cl != nil {
			return cl.Name
		}
	}
	return table
}

// rowHook is the pre-update hook of the writer connection conn, set when another session holds a row lock as the session
// takes the writer. A row that the statement updates or deletes and that another session has locked is waited for, as
// FOR UPDATE would. In the first statement of a transaction the writer goes (errRowLockConflict, see runWithWriter);
// otherwise the session waits for the holder with the writer, and an error of the wait (lock_timeout, a deadlock, a cancel)
// is kept in hookErrs, for the call depth of the statement, for that statement to fail with, because the hook cannot fail
// it without ending the transaction. The first error of a statement stays, and it wins over an error that the statement
// has later.
func (s *Session) rowHook(conn *sqlitex.Conn) func(op int32, db, table string, oldRow int64) {
	const sqliteInsert = 18
	return func(op int32, db, table string, oldRow int64) {
		if op == sqliteInsert || db != "main" || s.hookFailed() != nil {
			return
		}
		k := rowlock.Key{Table: table, Row: oldRow}
		tb := &s.handler.rowLocks
		if !tb.Conflicts(&s.rowOwner, k, rowlock.Update) {
			return
		}
		if s.lockFresh && s.callDepth == 0 && !s.lockSent {
			s.lockKey, s.lockMode = k, rowlock.Update
			s.setHookErr(errRowLockConflict)
			conn.FailStatement(errRowLockConflict)
			return
		}
		_, deadline := s.lockWait()
		s.setHookErr(tb.WaitFree(&s.rowOwner, k, rowlock.Update, rowlock.Wait{Cancel: conn.CancelErr, Deadline: deadline}))
	}
}

// hookFailed returns the error that rowHook kept for the statements of the current call depth.
func (s *Session) hookFailed() error {
	if s.callDepth < len(s.hookErrs) {
		return s.hookErrs[s.callDepth]
	}
	return nil
}

func (s *Session) setHookErr(err error) {
	for len(s.hookErrs) <= s.callDepth {
		s.hookErrs = append(s.hookErrs, nil)
	}
	s.hookErrs[s.callDepth] = err
}

// takeHookErr returns the error that rowHook kept for the current call depth, once.
func (s *Session) takeHookErr() error {
	err := s.hookFailed()
	if err != nil {
		s.hookErrs[s.callDepth] = nil
	}
	return err
}

// lockWins returns the error of a wait for a locked row, if the statement of the current call depth met one, in place of
// err, which the statement failed with after it (PostgreSQL stops at the row) or, for a statement that has no savepoint to
// release, did not fail with.
func (s *Session) lockWins(err error) error {
	if he := s.takeHookErr(); he != nil {
		return he
	}
	return err
}
