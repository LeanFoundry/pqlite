package sqlitex

import (
	"container/list"
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// StmtCacheSize is the number of prepared statements kept per connection.
const StmtCacheSize = 32

// StmtCacheBytes is the most bytes of SQL that the statements kept per connection have together; a longer statement is
// not kept. SQLite holds the text of a statement and its literals in its heap, which all connections share.
const StmtCacheBytes = 256 << 10

// maxKeptArgs is the most bytes of text and BLOB arguments that a statement goes back to the cache with: it holds them
// in SQLite's heap until it runs again.
const maxKeptArgs = 32 << 10

// Conn is one SQLite connection. It is not safe for concurrent use, with one
// exception: cancelling the context of a running statement is seen by its
// callbacks from any goroutine.
type Conn struct {
	// Data is for the layer above: the dispatcher reads it, for the state of the statement. The
	// goroutine that holds the lease of the connection owns it; sqlitex never touches it.
	Data any

	// RowLock answers pqlite_rowlock(table, rowid, strength, wait) for a row of a locking SELECT: false skips the
	// row, an error ends the statement. Nil keeps every row. The goroutine that holds the lease sets it.
	RowLock func(table string, row, strength, wait int64) (bool, error)

	raw     driver.Conn
	h       *raw.Conn // the SQLite connection behind raw; nil once closed, guarded by dbMu
	dbMu    sync.Mutex
	call    Dispatch
	agg     AggDispatch
	slot    *slot
	closed  bool   // guarded by DB.mu
	writer  bool   // opened as the writer connection
	reopens uint64 // number of closes; a Rows from before one is stale

	// Statement state, touched only by the goroutine that owns the connection.
	active  int             // statements and row sets in progress; callbacks nest inside
	ctx     context.Context // context of the outermost statement in progress
	pending error           // Go error a callback returned, waiting to replace SQLite's text
	pinned  bool            // the callback that runs is pgg and a capture records: see Pinned
	stopCtx func()          // ends the watch on ctx, see begin

	capture  *capture // the change of the writer's transaction, see StartCapture
	spare    sessions // the sessions of the last capture, kept for the next one
	prepDDL  bool     // the statement being prepared changes the schema of main (the authorizer of the writer)
	prepTemp bool     // the statement being prepared creates a temp trigger, whatever else the authorizer saw

	countersLost bool // see CountersLost
	preUpdate    bool // a pre-update hook is set, see SetPreUpdateHook
	checksOff    bool // a PRAGMA turned a check of SQLite off: see Exec

	cancel atomic.Bool // set by context.AfterFunc when ctx ends
	// rolledBack counts the rollbacks of the SQLite connections that this one had before the present one.
	rolledBack uint64

	stmts map[string]*stmtEntry
	lru   *list.List // of *stmtEntry, most recently used first
	// stmtBytes is the length of the SQL of stmts together.
	stmtBytes int

	// Row sets not yet closed; closeLocked closes them.
	rows map[*Rows]struct{}
}

type stmtEntry struct {
	sql      string
	st       driver.Stmt
	busy     bool // a row set is open on st, so another call must not reuse it
	cached   bool
	ddl      bool // the statement changes the schema of main
	lruEntry *list.Element
	argBytes int // the text and BLOB arguments of the last run
}

// errClosed is the error of a call on a connection that is closed, as one is
// after a Reopen that failed.
var errClosed = errors.New("sqlitex: connection is closed")

// Rollbacks returns how many times SQLite has rolled a transaction back on this
// connection: explicit ROLLBACK, and the automatic rollback after an interrupted
// write or SQLITE_NOMEM, SQLITE_FULL and I/O errors (S9). A caller that sees the
// count change across a failed statement knows the connection is in autocommit
// mode again. An interrupted read leaves the transaction open and does not count.
func (c *Conn) Rollbacks() uint64 {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.h == nil {
		return c.rolledBack
	}
	return c.rolledBack + uint64(c.h.Rollbacks())
}

// InTransaction reports whether SQLite has a transaction open on the connection,
// that is, whether it is not in autocommit mode. It also says true when it
// cannot tell, because the connection is closed.
func (c *Conn) InTransaction() bool {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.h == nil {
		return true
	}
	return !c.h.AutoCommit()
}

// SetPreUpdateHook sets the function that SQLite calls before it changes a row of an UPDATE or a DELETE (and of an
// INSERT, whose oldRow is the new rowid): op is SQLITE_UPDATE (23), SQLITE_DELETE (9) or SQLITE_INSERT (18), db is
// "main" or "temp". A DELETE without WHERE is not a truncate while the hook is set. nil removes the hook and the cost.
// The hook runs on the goroutine that runs the statement and may block. It must not use the connection.
func (c *Conn) SetPreUpdateHook(fn func(op int32, db, table string, oldRow int64)) {
	if fn == nil && !c.preUpdate {
		return
	}
	// SQLite decides at prepare time whether a DELETE without WHERE is a truncate, which has no hook: a statement that was
	// prepared before the hook is set is prepared again. One that was prepared with the hook is right without it (it only
	// deletes row by row), so removing the hook keeps the statements.
	if fn != nil && !c.preUpdate {
		c.dropStmts()
	}
	var h func(raw.PreUpdate)
	if fn != nil {
		h = func(d raw.PreUpdate) { fn(int32(d.Op), d.DB, d.Table, d.OldRowID) }
	}
	c.h.SetPreUpdateHook(h)
	c.preUpdate = fn != nil
}

// FailStatement ends the statement that runs on c with err, which Exec or the rows return: for a function or a hook
// that the statement calls, which cannot return one. SQLite rolls the transaction back if the statement writes.
func (c *Conn) FailStatement(err error) {
	c.pending = err
	c.interrupt()
}

// dropStmts closes the cached statements that no row set is using.
func (c *Conn) dropStmts() {
	for _, e := range c.stmts {
		if !e.busy {
			c.uncache(e)
			e.st.Close()
		}
	}
}

// PreUpdateHookSet says whether SetPreUpdateHook set a hook that is still there.
func (c *Conn) PreUpdateHookSet() bool { return c.preUpdate }

// DeferForeignKeys is PRAGMA defer_foreign_keys = ON or OFF, and the only way to give it: turned OFF, the pragma
// resets both of SQLite's counters of the violations that are pending in the transaction (the one of the keys that are
// declared DEFERRABLE INITIALLY DEFERRED too, not only the one of the violations that the pragma put off), so the
// transaction loses them, and the connection notes that (CountersLost) if there was any.
func (c *Conn) DeferForeignKeys(ctx context.Context, on bool) error {
	sql := "PRAGMA defer_foreign_keys=OFF"
	if on {
		sql = "PRAGMA defer_foreign_keys=ON"
	} else if c.DeferredFKs() {
		c.countersLost = true
	}
	_, err := c.Exec(ctx, sql)
	return err
}

// CountersLost says that a DeferForeignKeys(OFF) of the transaction has dropped violations that were pending. ROLLBACK TO
// a savepoint puts SQLite's counters back, and the caller sets the flag back with SetCountersLost; it ends with the
// transaction, which the caller says by SetCountersLost(false) when one begins.
func (c *Conn) CountersLost() bool { return c.countersLost }

// SetCountersLost sets what CountersLost says.
func (c *Conn) SetCountersLost(lost bool) { c.countersLost = lost }

// DeferredFKs reports whether the open transaction has foreign key violations that SQLite has counted and
// not yet resolved (sqlite3_db_status, SQLITE_DBSTATUS_DEFERRED_FKS): those of a key that is declared
// DEFERRABLE INITIALLY DEFERRED, and those that PRAGMA defer_foreign_keys put off. Turning the pragma off
// resets the count of both (DeferForeignKeys). It also says true when it cannot tell, because the connection is closed.
func (c *Conn) DeferredFKs() bool {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.h == nil {
		return true
	}
	return c.h.DeferredFKs()
}

// Reopen replaces the SQLite connection with a new one on the same file, which
// ends any transaction open on the old one. Row sets of the old connection fail
// with errReopened. If it fails, the connection stays closed and InTransaction
// says true.
func (c *Conn) Reopen() error {
	db := c.slot.db
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return errors.New("sqlitex: database is closed")
	}
	if c.stopCtx != nil {
		c.stopCtx()
		c.stopCtx = nil
	}
	c.active = 0
	c.countersLost = false
	c.preUpdate = false
	c.checksOff = false
	c.closeLocked()
	c.closed = false
	if err := c.open(); err != nil {
		c.closeLocked()
		return err
	}
	return nil
}

// checkOpen returns errClosed if the SQLite connection is closed.
func (c *Conn) checkOpen() error {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.h == nil {
		return errClosed
	}
	return nil
}

// dropHandle forgets the SQLite connection of c, which closes with its driver connection, and keeps its rollbacks.
func (c *Conn) dropHandle() {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.h != nil {
		c.rolledBack += uint64(c.h.Rollbacks())
		c.h = nil
	}
}

// CancelErr returns the error to raise when the context of the running statement
// has ended, or nil. Every long-running callback must call it between steps. It reads the
// context as well as the flag that context.AfterFunc sets from another goroutine, which can
// lag: the first call after the cancel already sees it.
func (c *Conn) CancelErr() error {
	if !c.cancel.Load() && (c.active == 0 || c.ctx.Err() == nil) {
		return nil
	}
	return cancelErr(c.ctx)
}

// interrupt makes the statements running on the connection stop with
// SQLITE_INTERRUPT. It runs on the goroutine that watches the context, while the
// statement runs on another one. Holding dbMu keeps closeLocked from closing the
// connection meanwhile.
func (c *Conn) interrupt() {
	c.dbMu.Lock()
	defer c.dbMu.Unlock()
	if c.h == nil {
		return
	}
	c.h.Interrupt()
}

// begin marks the start of a statement. The outermost one resets the cancel
// flag and the pending-error slot and starts watching ctx; nested ones (from
// callbacks) share them. When ctx ends, the watch sets the flag for callbacks and
// interrupts SQLite, also between two steps of a read whose matching rows are far
// apart.
func (c *Conn) begin(ctx context.Context) {
	if c.active == 0 {
		c.ctx = ctx
		c.cancel.Store(false)
		c.pending = nil
		c.stopCtx = nil
		if ctx.Done() != nil {
			done := make(chan struct{})
			stop := context.AfterFunc(ctx, func() {
				c.cancel.Store(true)
				c.interrupt()
				close(done)
			})
			// If the function already started, wait for it so a late flag
			// cannot leak into the next statement.
			c.stopCtx = func() {
				if !stop() {
					<-done
				}
			}
		}
	}
	c.active++
}

func (c *Conn) end() {
	c.active--
	if c.active == 0 && c.stopCtx != nil {
		c.stopCtx()
		c.stopCtx = nil
	}
}

// fail converts an error from the driver: the pending Go error of a callback
// first, then an interrupt becomes the cause recorded in the context, then the
// SQLite code table.
func (c *Conn) fail(err error) error {
	// Out of memory, an I/O error and a full disk end the statement and no more: the driver would retire the connection.
	c.dbMu.Lock()
	if c.h != nil {
		c.h.ClearSpent()
	}
	c.dbMu.Unlock()
	if p := c.pending; p != nil {
		c.pending = nil
		return p
	}
	if c.ctx != nil && c.ctx.Err() != nil {
		// The driver reports the cancellation either as an interrupt or as ctx.Err().
		var se *sqlite.Error
		if errors.Is(err, c.ctx.Err()) || errors.As(err, &se) && se.Code() == codeInterrupt {
			return cancelErr(c.ctx)
		}
	}
	pe := MapError(err)
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch code := se.ExtendedCode(); code {
		case codeConstraintCheck, codeConstraintFK, codeConstraintNotNul, codeConstraintPK, codeConstraintTrig, codeConstraintUnique:
			return &ConstraintError{Code: code, Text: sqliteText(se), Err: pe}
		}
	}
	return pe
}

func named(args []driver.Value) []driver.NamedValue {
	nv := make([]driver.NamedValue, len(args))
	for i, a := range args {
		nv[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return nv
}

// prepare returns a statement for sql from the cache. When the cached statement
// has a row set open, the cache is full of busy statements, or sql is longer
// than StmtCacheBytes, it returns an uncached one that release closes.
func (c *Conn) prepare(ctx context.Context, sql string) (*stmtEntry, error) {
	e, ok := c.stmts[sql]
	if ok && !e.busy {
		e.busy = true
		c.lru.MoveToFront(e.lruEntry)
		return e, nil
	}
	c.prepDDL, c.prepTemp = false, false
	st, err := c.raw.(driver.ConnPrepareContext).PrepareContext(ctx, sql)
	if err != nil {
		return nil, err
	}
	e = &stmtEntry{sql: sql, st: st, busy: true, ddl: c.prepDDL && !c.prepTemp}
	if ok || len(sql) > StmtCacheBytes {
		return e, nil // cached copy is in use, or too long to keep
	}
	for c.lru.Len() >= StmtCacheSize || c.stmtBytes+len(sql) > StmtCacheBytes {
		victim := c.lru.Back()
		for victim != nil && victim.Value.(*stmtEntry).busy {
			victim = victim.Prev()
		}
		if victim == nil {
			return e, nil // every cached statement is in use
		}
		v := victim.Value.(*stmtEntry)
		c.uncache(v)
		v.st.Close()
	}
	e.cached = true
	e.lruEntry = c.lru.PushFront(e)
	c.stmts[sql] = e
	c.stmtBytes += len(sql)
	return e, nil
}

// uncache takes e out of the cache. The caller closes it.
func (c *Conn) uncache(e *stmtEntry) {
	c.lru.Remove(e.lruEntry)
	delete(c.stmts, e.sql)
	c.stmtBytes -= len(e.sql)
	e.cached = false
}

// argBytes is the length of the text and BLOB values of args together.
func argBytes(args []driver.Value) int {
	n := 0
	for _, a := range args {
		switch v := a.(type) {
		case string:
			n += len(v)
		case []byte:
			n += len(v)
		}
	}
	return n
}

func (c *Conn) release(e *stmtEntry) {
	e.busy = false
	if e.argBytes > maxKeptArgs && c.stmts[e.sql] == e {
		c.uncache(e)
	}
	if !e.cached {
		e.st.Close()
	}
}

// Exec runs one statement or a script and returns the rows affected by its last
// statement. The count is meaningful for INSERT, UPDATE and DELETE only: after
// SELECT or DDL SQLite keeps the count of the last one of those.
//
// PRAGMA ignore_check_constraints and writable_schema belong to the connection, not to its transaction, and the
// writer is shared by every session. A statement that turns either on is a safety hazard if its OFF never runs
// (a cancelled context skips it), so both go off again when the transaction that turned them on has ended, by COMMIT,
// ROLLBACK or SQLite's own rollback of an interrupted write.
func (c *Conn) Exec(ctx context.Context, sql string, args ...driver.Value) (int64, error) {
	if err := c.checkOpen(); err != nil {
		return 0, err
	}
	c.begin(ctx)
	defer c.end()
	defer c.endChecksOff(ctx, sql)
	e, err := c.prepare(ctx, sql)
	if err != nil {
		return 0, c.fail(err)
	}
	defer c.release(e)
	if e.ddl && c.capture == nil {
		c.spare.delete() // their columns may change
	}
	if c.capture != nil {
		if err := c.capture.before(c, e, args); err != nil {
			return 0, c.fail(err)
		}
	}
	e.argBytes = argBytes(args)
	res, err := e.st.(driver.StmtExecContext).ExecContext(ctx, named(args))
	if c.capture != nil {
		if cerr := c.capture.after(c, e, err == nil); err == nil && cerr != nil {
			err = cerr
		}
	}
	if err != nil {
		return 0, c.fail(err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// endChecksOff turns the PRAGMAs that switch a check off back off if the outermost Exec has left the connection in
// autocommit mode, and notes that sql turned one on.
func (c *Conn) endChecksOff(ctx context.Context, sql string) {
	if sql == "PRAGMA ignore_check_constraints = ON" || sql == "PRAGMA writable_schema = ON" {
		c.checksOff = true
		return
	}
	if !c.checksOff || c.active != 1 || c.InTransaction() {
		return
	}
	c.checksOff = false
	ctx = context.WithoutCancel(ctx)
	c.Exec(ctx, "PRAGMA ignore_check_constraints = OFF")
	c.Exec(ctx, "PRAGMA writable_schema = OFF")
}

// Query starts a statement and returns its rows. The caller must Close them;
// until then the context stays watched and the statement busy.
func (c *Conn) Query(ctx context.Context, sql string, args ...driver.Value) (*Rows, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	c.begin(ctx)
	e, err := c.prepare(ctx, sql)
	if err != nil {
		err = c.fail(err)
		c.end()
		return nil, err
	}
	if c.capture != nil && e.ddl {
		c.release(e)
		err = c.fail(errCaptureQuery)
		c.end()
		return nil, err
	}
	e.argBytes = argBytes(args)
	r, err := e.st.(driver.StmtQueryContext).QueryContext(ctx, named(args))
	if err != nil {
		err = c.fail(err)
		c.release(e)
		c.end()
		return nil, err
	}
	rows := &Rows{c: c, r: r, e: e, reopens: c.reopens}
	c.rows[rows] = struct{}{}
	return rows, nil
}

// Rows is the result of Query.
type Rows struct {
	c      *Conn
	r      driver.Rows
	e      *stmtEntry
	closed bool
	failed bool // Next returned an error, so Close must not report it again

	reopens uint64 // c.reopens when the statement started
}

// errReopened is the error of a Rows whose connection was closed or reopened:
// its statement went with the old SQLite connection.
var errReopened = errors.New("sqlitex: connection was closed or reopened, the row set is gone")

// Columns returns the column names, none if the connection was closed or reopened.
func (r *Rows) Columns() []string {
	if r.reopens != r.c.reopens {
		return nil
	}
	return r.r.Columns()
}

// Next fills dest with the next row. It returns io.EOF after the last row.
func (r *Rows) Next(dest []driver.Value) error {
	if r.reopens != r.c.reopens {
		return errReopened
	}
	if err := r.c.CancelErr(); err != nil {
		return err
	}
	err := r.r.Next(dest)
	if err == nil || err == io.EOF {
		return err
	}
	r.failed = true
	return r.c.fail(err)
}

// Close ends the statement. It is safe to call twice. After the connection was
// closed or reopened it only returns errReopened, the first time.
func (r *Rows) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.reopens != r.c.reopens {
		return errReopened
	}
	delete(r.c.rows, r)
	err := r.r.Close()
	if r.failed {
		err = nil
	} else if err != nil {
		err = r.c.fail(err)
	}
	r.c.release(r.e)
	r.c.end()
	return err
}

// Close closes the SQLite connection and frees its slot. It is safe to call
// twice, and after DB.Close.
func (c *Conn) Close() error {
	c.slot.db.mu.Lock()
	defer c.slot.db.mu.Unlock()
	return c.closeLocked()
}

// closeLocked closes the row sets, the statements and the SQLite connection.
// It needs DB.mu. A statement left alive would keep SQLite from closing the
// connection, so it would stay open with its transaction and its lock.
func (c *Conn) closeLocked() error {
	if c.closed {
		return nil
	}
	c.closed = true
	c.reopens++
	c.DropCapture()
	c.dropHandle()
	for r := range c.rows {
		r.r.Close()
		if !r.e.cached {
			r.e.st.Close()
		}
	}
	for _, e := range c.stmts {
		e.st.Close()
	}
	c.stmts = nil
	c.lru = nil
	c.rows = nil
	err := c.raw.Close()
	c.slot.conn = nil
	return err
}
