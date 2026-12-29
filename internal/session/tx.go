package session

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// busyRetry is the pause between attempts at a SQLite lock that is held
// elsewhere.
const busyRetry = 5 * time.Millisecond

// warning is a notice of severity WARNING.
func warning(code, msg string) *pgerr.Error {
	e := pgerr.New(code, "%s", msg)
	e.Severity = "WARNING"
	return e
}

// warn sends a WARNING if client_min_messages lets it through.
func (s *Session) warn(w wire.Results, code, msg string) {
	if s.shows("warning") {
		w.Notice(warning(code, msg))
	}
}

// isEnd reports whether n is COMMIT, END, ROLLBACK, ABORT, PREPARE TRANSACTION or ROLLBACK TO, which a failed
// transaction accepts (postgres.c:2862-2871).
func isEnd(n *nodes.TransactionStmt) bool {
	return n.Kind == nodes.TRANS_STMT_COMMIT || n.Kind == nodes.TRANS_STMT_ROLLBACK || n.Kind == nodes.TRANS_STMT_PREPARE ||
		n.Kind == nodes.TRANS_STMT_ROLLBACK_TO
}

// execTransaction is BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT, the savepoints and the PREPARE family, as
// ExecTransactionStmt and the transaction-block state machine of PostgreSQL run them: BEGIN in the implicit
// transaction of a query string turns it into a block, and COMMIT or ROLLBACK outside a block warns and ends
// the implicit transaction. single is true if the statement is the only one of its query string.
func (s *Session) execTransaction(ctx context.Context, n *nodes.TransactionStmt, single bool, w wire.Results) (string, error) {
	if n.Chain {
		verb := "COMMIT"
		if n.Kind == nodes.TRANS_STMT_ROLLBACK {
			verb = "ROLLBACK"
		}
		return "", pgerr.Unsupported("%s AND CHAIN", verb)
	}
	switch n.Kind {
	case nodes.TRANS_STMT_BEGIN, nodes.TRANS_STMT_START:
		if s.block {
			s.warn(w, "25001", "there is already a transaction in progress")
		}
		wasBlock := s.block
		s.BeginTx()
		if n.Options != nil {
			if err := s.setModes(n.Options, "", true); err != nil { // utility.c:607-631
				// A BEGIN that fails to start a block leaves the session idle (TBLOCK_BEGIN, xact.c:3527); in a
				// block it fails the block as any error does.
				s.block = wasBlock
				return "", err
			}
		}
		if n.Kind == nodes.TRANS_STMT_START {
			return "START TRANSACTION", nil
		}
		return "BEGIN", nil
	case nodes.TRANS_STMT_COMMIT, nodes.TRANS_STMT_ROLLBACK:
		if !s.block {
			s.warn(w, "25P01", "there is no transaction in progress")
		}
		commit := n.Kind == nodes.TRANS_STMT_COMMIT && s.tx != txFailed // COMMIT of a failed transaction rolls back
		if commit {
			if err := s.readyCommit(ctx); err != nil {
				return "", err
			}
		}
		if err := s.finish(context.WithoutCancel(ctx), commit); err != nil {
			return "", err
		}
		if commit {
			return "COMMIT", nil
		}
		return "ROLLBACK", nil
	case nodes.TRANS_STMT_SAVEPOINT, nodes.TRANS_STMT_RELEASE, nodes.TRANS_STMT_ROLLBACK_TO:
		return s.execSavepoint(ctx, n)
	case nodes.TRANS_STMT_PREPARE:
		return s.prepareTransaction(ctx, n.Gid, single, w)
	case nodes.TRANS_STMT_COMMIT_PREPARED, nodes.TRANS_STMT_ROLLBACK_PREPARED:
		// No transaction is ever prepared (max_prepared_transactions is 0, D14): the statement fails as
		// PostgreSQL's does for a gid it does not know, after PreventInTransactionBlock (xact.c:3674).
		verb := "COMMIT PREPARED"
		if n.Kind == nodes.TRANS_STMT_ROLLBACK_PREPARED {
			verb = "ROLLBACK PREPARED"
		}
		if s.inBlock(single) {
			return "", pgerr.New(pgerr.ActiveSqlTransaction, "%s cannot run inside a transaction block", verb)
		}
		return "", pgerr.New(pgerr.UndefinedObject, `prepared transaction with identifier "%s" does not exist`, n.Gid) // twophase.c:613
	}
	return "", errUnsupported
}

// prepareTransaction is PREPARE TRANSACTION with max_prepared_transactions = 0 (D14). A failed block ends as
// ROLLBACK does, and the statement answers ROLLBACK (PrepareTransactionBlock, xact.c:4017-4048;
// utility.c:642-649). Outside a block it warns and answers ROLLBACK too. In a block the commit of the
// statement fails in MarkAsPreparing (twophase.c:374): the transaction is rolled back and the session
// is idle. An implicit block of several statements warns first, as COMMIT does, and then fails. MarkAsPreparing
// checks the length of the identifier first (twophase.c:366-370): 200 bytes or more is 22023.
func (s *Session) prepareTransaction(ctx context.Context, gid string, single bool, w wire.Results) (string, error) {
	if s.tx == txFailed {
		if err := s.finish(context.WithoutCancel(ctx), false); err != nil {
			return "", err
		}
		return "ROLLBACK", nil
	}
	if !s.block {
		s.warn(w, "25P01", "there is no transaction in progress")
		if single {
			if err := s.finish(context.WithoutCancel(ctx), true); err != nil {
				return "", err
			}
			return "ROLLBACK", nil
		}
	}
	held := false // PreCommit_Portals (portalmem.c:784): a cursor WITH HOLD that this transaction made
	for _, c := range s.sqlCursors {
		held = held || c.hold && !c.kept
	}
	s.AbortTx()
	if len(gid) >= 200 { // GIDSIZE, xact.h:31
		return "", pgerr.New(pgerr.InvalidParameterValue, `transaction identifier "%s" is too long`, gid)
	}
	if held {
		return "", pgerr.New(pgerr.FeatureNotSupported, "cannot PREPARE a transaction that has created a cursor WITH HOLD")
	}
	e := pgerr.New(pgerr.ObjectNotInPrerequisiteState, "prepared transactions are disabled")
	e.Hint = `Set "max_prepared_transactions" to a nonzero value.`
	return "", e
}

// setModes sets the transaction modes that the DefElems of BEGIN, SET TRANSACTION and SET SESSION CHARACTERISTICS
// name, in the order written, each as SET of the setting prefix+name (SetPGVariable, utility.c:607).
func (s *Session) setModes(modes *nodes.List, prefix string, local bool) error {
	for _, item := range modes.Items {
		d := item.(*nodes.DefElem)
		name := prefix + d.Defname
		n := &nodes.VariableSetStmt{Kind: nodes.VAR_SET_VALUE, Name: name, Args: &nodes.List{Items: []nodes.Node{d.Arg}}}
		val, err := s.flatten(n)
		if err != nil {
			return err
		}
		if _, err := s.setVar(name, &val, local, modeSQL); err != nil {
			return err
		}
	}
	return nil
}

// subDepth is the number of subtransactions that the transaction has open, one for each savepoint; the check
// hooks below refuse in a subtransaction what they refuse at depth > 0.
func (s *Session) subDepth() int { return len(s.frames) }

// activeTx is the 25001 that a check hook of the transaction settings gives.
func activeTx(msg string) *pgerr.Error { return pgerr.New(pgerr.ActiveSqlTransaction, "%s", msg) }

// checkTransactionReadOnly is check_transaction_read_only (variable.c:551): a read-only transaction may become
// read-write only in the top level and before the first snapshot. Going to read-only is always allowed.
func checkTransactionReadOnly(s *Session, v *gucVar, val string) *pgerr.Error {
	if val != "off" || v.val != "on" || s.tx == txNone {
		return nil
	}
	if s.subDepth() > 0 {
		return activeTx("cannot set transaction read-write mode inside a read-only transaction")
	}
	if s.snapshotSet {
		return activeTx("transaction read-write mode must be set before any query")
	}
	if s.recovery() { // variable.c:565
		return pgerr.New(pgerr.FeatureNotSupported, "cannot set transaction read-write mode during recovery")
	}
	return nil
}

// checkTransactionIsolation is check_transaction_isolation (variable.c:593): the same level is always accepted;
// another only before the first snapshot and in the top level.
func checkTransactionIsolation(s *Session, v *gucVar, val string) *pgerr.Error {
	if val == v.val || s.tx == txNone {
		return nil
	}
	if s.snapshotSet {
		return activeTx("SET TRANSACTION ISOLATION LEVEL must be called before any query")
	}
	if s.subDepth() > 0 {
		return activeTx("SET TRANSACTION ISOLATION LEVEL must not be called in a subtransaction")
	}
	return nil
}

// checkTransactionDeferrable is check_transaction_deferrable (variable.c:630): not in a subtransaction and not
// after the first snapshot, whatever the value.
func checkTransactionDeferrable(s *Session, v *gucVar, val string) *pgerr.Error {
	if s.subDepth() > 0 {
		return activeTx("SET TRANSACTION [NOT] DEFERRABLE cannot be called within a subtransaction")
	}
	if s.snapshotSet {
		return activeTx("SET TRANSACTION [NOT] DEFERRABLE must be called before any query")
	}
	return nil
}

// finish ends the transaction, committing the writer's SQLite transaction
// first. If that commit fails, the transaction is rolled back and the error
// returned. ctx should not end with the statement: see run.
func (s *Session) finish(ctx context.Context, commit bool) error {
	var err error
	committed := false
	if commit {
		committed, err = s.commitWrite(ctx)
		if !committed {
			s.keepListenIfUnknown(err)
		}
	}
	if committed {
		s.commitTx()
	} else {
		s.AbortTx()
	}
	return err
}

// startWait starts the wait budget of a statement: lock_timeout from now. One
// budget covers every queue the statement waits in, and the retries of a busy
// SQLite lock.
func (s *Session) startWait() {
	if s.sched == nil {
		return
	}
	d := time.Duration(s.intVal(lockTimeout)) * time.Millisecond
	s.waitBudget, s.waitDeadline = s.sched.NewBudget(d), time.Time{}
	if d > 0 {
		s.waitDeadline = time.Now().Add(d)
	}
}

// lockWait returns the wait budget of the statement and the time it runs out
// (zero for none).
func (s *Session) lockWait() (sched.Budget, time.Time) { return s.waitBudget, s.waitDeadline }

// retryBusy runs f until it does not fail with SQLITE_BUSY, pausing busyRetry
// between attempts, until the deadline (zero for none) or the end of ctx.
func retryBusy(ctx context.Context, deadline time.Time, f func() error) error {
	for {
		err := f()
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.LockNotAvailable {
			return err
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return pgerr.New(pgerr.LockNotAvailable, "canceling statement due to lock timeout")
		}
		select {
		case <-ctx.Done():
			return sqlitex.MapError(context.Cause(ctx))
		case <-time.After(busyRetry):
		}
	}
}

// errSnapshotLost is what a statement of a pinned transaction gets when SQLite has ended the read transaction
// of the pin: the snapshot is gone, and a new one would show another state than the earlier statements saw.
func errSnapshotLost() *pgerr.Error {
	return pgerr.New(pgerr.TRSerializationFailure, "could not serialize access: the snapshot of the transaction ended")
}

// pinning reports whether the statement that runs keeps its snapshot to the end of the transaction: the
// isolation level is REPEATABLE READ or SERIALIZABLE, whose transaction snapshot is the first one it takes
// (GetTransactionSnapshot, snapmgr.c:271-293; IsolationUsesXactSnapshot, xact.h:51). READ UNCOMMITTED is READ
// COMMITTED, as in PostgreSQL. Outside a transaction there is nothing to end the pin.
func (s *Session) pinning() bool {
	if s.tx == txNone {
		return false
	}
	level := s.vars[txIsolation].val
	return level == "repeatable read" || level == "serializable"
}

// pinSnapshot makes sure that the transaction has its read slot, a SQLite read transaction and the catalog
// snapshot read on it, which every read statement of the transaction runs on until it writes or ends. The
// commit count is read before the read transaction starts, so that a commit that the snapshot may miss is
// always counted: writer compares it. If SQLite has ended the read transaction since, the statement fails.
func (s *Session) pinSnapshot(ctx context.Context) error {
	if s.pin != nil {
		if !s.pin.Conn.InTransaction() {
			return errSnapshotLost()
		}
		return nil
	}
	if err := s.beforeRead(ctx); err != nil {
		return err
	}
	budget, _ := s.lockWait()
	l, err := s.sched.AcquirePinned(ctx, budget)
	if err != nil {
		return err
	}
	commits := s.sched.Commits()
	if _, err = l.Conn.Exec(ctx, "BEGIN"); err == nil {
		var snap *catalog.Snapshot
		if snap, err = s.cat.Begin(ctx, l.Conn); err == nil {
			s.pin, s.pinSnap, s.pinCommits = l, snap, commits
			return nil
		}
	}
	s.releaseWriter(l) // reopens a connection that still holds the read transaction
	return err
}

// releasePin ends the read transaction of the pin and gives its slot back.
func (s *Session) releasePin() {
	if s.pin == nil {
		return
	}
	s.pinSnap.Close()
	endRead(context.Background(), s.pin.Conn)
	s.releaseWriter(s.pin)
	s.pin, s.pinSnap, s.pinRead = nil, nil, false
}

// writer returns the writer connection. The first call of a transaction takes
// the writer lock, starts the SQLite transaction and the catalog Tx; the lock
// stays with the session until the transaction ends.
//
// A transaction that has a pinned snapshot has read a state that the writer may no longer see. If any commit
// has happened since the pin, the write fails with 40001 as a write of a row that another transaction has
// changed does (nodeModifyTable.c:1715; the check is coarser than PostgreSQL's, D6). Otherwise the writer sees
// what the pin saw, and the pin is released.
func (s *Session) writer(ctx context.Context) (*sqlitex.Conn, error) {
	if s.write != nil {
		return s.write.Conn, nil
	}
	if err := s.route(ctx); err != nil {
		return nil, err
	}
	return s.openWriter(ctx)
}

// openWriter is writer for a session that has been told to run here: it takes the writer lock and starts the transaction.
func (s *Session) openWriter(ctx context.Context) (*sqlitex.Conn, error) {
	budget, deadline := s.lockWait()
	done, err := s.handler.rowLocks.WaitWriter(&s.rowOwner)
	if err != nil {
		return nil, err
	}
	l, err := s.sched.AcquireWrite(ctx, budget)
	done()
	if err != nil {
		return nil, err
	}
	s.handler.rowLocks.SetWriter(&s.rowOwner)
	if s.pin != nil && s.sched.Commits() != s.pinCommits {
		s.handler.rowLocks.SetWriter(nil)
		s.releaseWriter(l)
		return nil, pgerr.New(pgerr.TRSerializationFailure, "could not serialize access due to concurrent update")
	}
	err = retryBusy(ctx, deadline, func() error {
		_, err := l.Conn.Exec(ctx, "BEGIN IMMEDIATE")
		return err
	})
	if err == nil && s.handler.commit != nil {
		err = l.Conn.StartCapture(s.handler.cat.IsTemp)
	}
	if err == nil {
		l.Conn.SetCountersLost(false) // a new transaction has lost nothing
		err = s.replayFrames(ctx, l.Conn)
	}
	if err != nil {
		s.handler.rowLocks.SetWriter(nil)
		s.releaseWriter(l)
		return nil, err
	}
	tx, err := s.cat.BeginWrite(ctx, l.Conn)
	if err != nil {
		l.Conn.Exec(context.Background(), "ROLLBACK")
		s.handler.rowLocks.SetWriter(nil)
		s.releaseWriter(l)
		return nil, err
	}
	s.write, s.ctx = l, tx
	l.Conn.RowLock = func(table string, row, strength, wait int64) (bool, error) {
		return s.sqlRowLock(l.Conn, table, row, strength, wait)
	}
	s.hookErrs = s.hookErrs[:0]
	if s.handler.rowLocks.OthersHold(&s.rowOwner) {
		// Nobody can take a lock while this session holds the writer, so the locks there are now are all the rows can meet.
		l.Conn.SetPreUpdateHook(s.rowHook(l.Conn))
	}
	s.releasePin()
	return l.Conn, nil
}

// commitWrite commits the writer's SQLite transaction, if the session has one,
// and releases the writer. On failure the writer stays held, for abortWrite. It tells whether the transaction
// committed, which it did when the Commit hook committed it and then failed: err is then the hook's.
func (s *Session) commitWrite(ctx context.Context) (committed bool, err error) {
	s.preCommitNotify()
	if s.write == nil {
		// A transaction that only notifies still goes through the hook, which replicates the notifications.
		if err := s.readyNotes(ctx); err != nil {
			return false, err
		}
	}
	if s.write == nil {
		return true, nil
	}
	// The deferred checks come first (CommitTransaction, xact.c:2276). SQLite makes them for the keys that are
	// declared deferred, if its counters are right. If a pragma defer_foreign_keys=OFF has dropped violations that were
	// pending (countersLost), every key that is deferred now is tested here, those that are declared deferred too.
	if s.countersLost() {
		env, _ := s.env()
		v, err := dml.DeferredViolation(ctx, &dml.Ctx{Conn: s.write.Conn, Cat: s.ctx.Snapshot, Env: env, Defer: s.deferral})
		if err != nil {
			return false, err
		}
		if v != nil {
			return false, v
		}
	}
	gone, err := s.runOnCommit(ctx)
	if err != nil {
		return false, err
	}
	_, deadline := s.lockWait()
	commit := func() error {
		return retryBusy(ctx, deadline, func() error {
			_, err := s.write.Conn.Exec(ctx, "COMMIT")
			return err
		})
	}
	if s.handler.commit == nil || s.write.Conn.DeferredFKs() {
		// Violations that SQLite still counts fail its COMMIT, which must not come after the hook has replicated the
		// transaction.
		err = commit()
		committed = err == nil
	} else if segs, cerr := s.write.Conn.EndCapture(); cerr != nil && !errors.Is(cerr, sqlitex.ErrCaptureLost) {
		err = cerr
	} else if cerr != nil {
		err = pgerr.New(pgerr.FeatureNotSupported, "cannot commit a transaction that rolled back to a savepoint set before a schema change it then undid")
	} else {
		var notes []wire.Notification
		if s.handler.replicate {
			notes = s.pendingNotifications()
		}
		committed, err = s.handler.callCommit(ctx, s.write.Conn, segs, notes, commit)
	}
	var ce *sqlitex.ConstraintError
	if errors.As(err, &ce) && ce.Code == sqlitex.CodeForeignKey {
		// A deferred foreign key is still broken: SQLite leaves the transaction open and says no more than 787, and the
		// error that PostgreSQL gives is that of the key (R14).
		env, _ := s.env()
		if found, _ := dml.DeferredViolation(ctx, &dml.Ctx{Conn: s.write.Conn, Cat: s.ctx.Snapshot, Env: env, Defer: s.deferral}); found != nil {
			err = found
		}
	}
	if err != nil && !committed {
		return false, err
	}
	hookErr := err
	s.sched.NoteCommit()
	s.forgetOnCommit(gone)
	s.seqSaved = nil
	s.endCatalogTx()
	s.handler.rowLocks.SetWriter(nil)
	s.write.Conn.RowLock = nil
	s.write.Conn.SetPreUpdateHook(nil)
	s.sched.Release(s.write)
	s.write = nil
	return true, hookErr
}

// releaseWriter gives the writer, or a reader, back to the scheduler. A connection SQLite still
// holds a transaction on would hand it to the next session, so that one is
// reopened first, which ends the transaction. If the reopen fails the connection
// goes back closed: its users fail, and the next release tries the reopen again.
func (s *Session) releaseWriter(l *sched.Lease[*sqlitex.Conn]) {
	if l.Conn.InTransaction() {
		l.Conn.Reopen()
	}
	s.sched.Release(l)
}

// abortWrite rolls the writer's SQLite transaction back, if the session has
// one, and releases the writer.
func (s *Session) abortWrite() {
	if s.write == nil {
		return
	}
	s.write.Conn.DropCapture()
	s.write.Conn.Exec(context.Background(), "ROLLBACK") // fails if SQLite already rolled back
	s.restoreSequences()
	s.endCatalogTx()
	s.handler.rowLocks.SetWriter(nil)
	s.write.Conn.RowLock = nil
	s.write.Conn.SetPreUpdateHook(nil)
	s.releaseWriter(s.write)
	s.write = nil
}

// stmtSavepointName returns the SQLite savepoint name for the current nesting depth.
func (s *Session) stmtSavepointName() string {
	if s.callDepth == 0 {
		return "pqlite_s"
	}
	return "pqlite_s_" + strconv.Itoa(s.callDepth)
}

// stmtSavepoint opens the savepoint of one DML statement on the writer, so that stmtRollback can undo
// the statement alone. The writer is held.
func (s *Session) stmtSavepoint(ctx context.Context) error {
	_, err := s.write.Conn.Exec(ctx, "SAVEPOINT "+s.stmtSavepointName())
	return err
}

// stmtRelease ends the savepoint of a statement that succeeded; its work stays in the transaction. If a row that the
// statement changed was locked by another session and the wait for it failed (rowHook), the work is undone instead and the
// error of the wait returned, as for a statement that failed.
func (s *Session) stmtRelease(ctx context.Context) error {
	if err := s.takeHookErr(); err != nil {
		s.stmtRollback(ctx)
		return err
	}
	_, err := s.write.Conn.Exec(ctx, "RELEASE "+s.stmtSavepointName())
	return err
}

// stmtRollback undoes the statement's work and ends its savepoint. It fails if SQLite has already left
// the transaction (an interrupt does that, and takes the savepoint with it); the caller then goes to
// fail(). ctx must not end with the statement: the rollback has to run after a cancel.
func (s *Session) stmtRollback(ctx context.Context) error {
	s.takeHookErr()
	conn := s.write.Conn
	if !conn.InTransaction() {
		return pgerr.New(pgerr.InternalError, "the transaction ended before the statement's savepoint was rolled back")
	}
	ctx = context.WithoutCancel(ctx)
	sp := s.stmtSavepointName()
	if _, err := conn.Exec(ctx, "ROLLBACK TO "+sp); err != nil {
		return err
	}
	// The catalog Tx may have cached rows that the rollback undid.
	s.ctx.Invalidate()
	_, err := conn.Exec(ctx, "RELEASE "+sp)
	return err
}

// endRead ends the read transaction that execQuery began on conn. ctx must not end with the statement:
// a COMMIT that a cancel interrupts would leave the transaction open. If the COMMIT fails the
// transaction is rolled back, and if that fails releaseWriter reopens the connection.
func endRead(ctx context.Context, conn *sqlitex.Conn) {
	if _, err := conn.Exec(ctx, "COMMIT"); err != nil {
		conn.Exec(ctx, "ROLLBACK")
	}
}
