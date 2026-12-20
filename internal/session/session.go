package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plexec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/rowlock"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Config is what the server sets for every session.
type Config struct {
	// Settings gives built-in settings other values than the defaults of
	// builtins, in the text SET accepts. They are the reset values of every
	// session, and a session may still change those it is allowed to.
	Settings map[string]string
	// Version is the pqlite build. With it, server_version is "<PostgreSQL version> (pqlite <Version>)", as a
	// distribution adds its name ("18.7 (Debian 18.7-1.pgdg12+5)"); an entry of Settings still wins.
	Version string
	// SpoolDir is where the portals of row-limited Executes keep the rows that they have not sent (D6): the
	// server clears it at start (spool.Clear). With none, a spool that needs a file fails.
	SpoolDir string
	// Log receives the events worth a log line, such as a temp schema that a session could not drop. With
	// none they are not logged.
	Log func(format string, args ...any)
	// Commit, if set, commits each write transaction in place of COMMIT. See CommitHook.
	Commit CommitHook
	// ReadOnly, if set and true when a transaction starts, makes it read-only for good, as recovery does in
	// PostgreSQL: its writes fail with 25006.
	ReadOnly func() bool
	// InRecovery, if set and true, makes pg_is_in_recovery() true; Promote is what pg_promote() runs. See
	// server.Config.
	InRecovery func() bool
	Promote    func(ctx context.Context, wait bool, waitSeconds int) (bool, error)
	// Route, if set, is asked for a Backend whenever a transaction needs the writer. See Route.
	Route Route
	// BeforeRead, if set, runs before a statement reads from a snapshot of its own: each statement of a READ COMMITTED
	// transaction, and the first read of a REPEATABLE READ or SERIALIZABLE one, which keeps its snapshot. It does not
	// run for the writer. setting gives the session's value of a setting, placeholders included, "" for one that does
	// not exist. Its error is the statement's.
	BeforeRead func(ctx context.Context, setting func(name string) string) error
	// ReplicateNotify makes the Commit hook carry the notifications of a transaction (Writer.Notifications) and
	// deliver them, on every node, once the change applies (Handler.DeliverNotifications): a commit delivers none
	// itself. A transaction that only notifies takes the writer at COMMIT, or sends its notifications to the node that
	// writes (Route), so that the hook sees it.
	ReplicateNotify bool
}

// CommitHook gets the change of a write transaction, as the segments that sqlitex.Conn.StartCapture records, and
// the transaction's Writer, whose Commit runs SQLite's COMMIT. It commits when it chooses, before or after it records
// the segments, and returns the error. An error with no commit leaves the transaction to roll back, and the client gets the error. Returning nil
// without a commit is an error too, and an error after the commit tells the client that the transaction committed. It
// runs on the session's goroutine while the session holds the writer, so it delays every other write.
type CommitHook func(ctx context.Context, segs []sqlitex.Segment, w *Writer) error

// Handler implements wire.Handler.
type Handler struct {
	defaults  []gucVar
	sched     *sched.Scheduler[*sqlitex.Conn]
	cat       *catalog.Cache
	plans     *rewrite.Cache
	retain    *retained // the budget of the prepared statements of every session
	spoolDir  string
	temps     tempNumbers   // the numbers of the temp schemas in use, see temp.go
	locks     advlock.Table // the advisory locks of every session, see advisory.go
	rowLocks  rowlock.Table // the row locks of every session, see internal/rowlock
	notes     notifyHub     // the sessions that listen, see notify.go
	log       func(format string, args ...any)
	commit    CommitHook
	readOnly  func() bool
	inRecov   func() bool                                                         // Config.InRecovery
	promote   func(ctx context.Context, wait bool, waitSeconds int) (bool, error) // Config.Promote
	route     Route
	replicate bool // Config.ReplicateNotify
	// before is Config.BeforeRead.
	before func(ctx context.Context, setting func(name string) string) error
}

func (h *Handler) logf(format string, args ...any) {
	if h.log != nil {
		h.log(format, args...)
	}
}

// SetScheduler gives the handler the scheduler its sessions take SQLite
// connections from. Call it before the first Open; the scheduler needs the
// pool size, which comes from the handler's settings.
func (h *Handler) SetScheduler(s *sched.Scheduler[*sqlitex.Conn]) { h.sched = s }

// SetCaches gives the handler the catalog cache and the plan cache its sessions share. Call it
// before the first Open, with SetScheduler.
func (h *Handler) SetCaches(cat *catalog.Cache, plans *rewrite.Cache) { h.cat, h.plans = cat, plans }

// NewHandler checks cfg and builds the settings every session starts from.
func NewHandler(cfg Config) (*Handler, error) {
	s := &Session{vars: make([]gucVar, len(builtins))}
	for i := range builtins {
		d := &builtins[i]
		s.vars[i] = gucVar{def: d, name: d.name}
	}
	for i := range builtins {
		if d := &builtins[i]; d.boot != "" {
			if _, err := s.setVar(d.name, &d.boot, false, modeConfig); err != nil {
				return nil, fmt.Errorf("session: default of %s: %w", d.name, err)
			}
		}
	}
	if cfg.Version != "" {
		i := index("server_version")
		v := builtins[i].boot + " (pqlite " + cfg.Version + ")"
		if _, err := s.setVar("server_version", &v, false, modeConfig); err != nil {
			return nil, fmt.Errorf("session: server_version: %w", err)
		}
	}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range cfg.Settings {
			if !yield(k) {
				return
			}
		}
	}) {
		if _, err := s.setVar(name, ptr(cfg.Settings[name]), false, modeConfig); err != nil {
			return nil, fmt.Errorf("session: setting %s: %w", name, err)
		}
	}
	h := &Handler{defaults: s.vars, spoolDir: cfg.SpoolDir, log: cfg.Log, commit: cfg.Commit, readOnly: cfg.ReadOnly, inRecov: cfg.InRecovery, promote: cfg.Promote, route: cfg.Route, replicate: cfg.ReplicateNotify, before: cfg.BeforeRead}
	h.retain = newRetained(max(retainBudget, 2*h.Int("pqlite.max_message_size")<<10))
	return h, nil
}

// Int returns the configured value of the integer setting name in its base
// unit (ms, s, kB, or none), or 0 if there is no such setting.
func (h *Handler) Int(name string) int64 {
	i := index(lower(name))
	if i < 0 {
		return 0
	}
	n, _ := strconv.ParseInt(h.defaults[i].val, 10, 64)
	return n
}

// transaction states of a Session.
const (
	txNone   = iota // no transaction: each query string is its own
	txOpen          // inside a transaction
	txFailed        // inside a transaction after an error: only the end is accepted
)

// Session implements wire.Session. A connection calls it from one goroutine.
type Session struct {
	vars    []gucVar // indexed like builtins
	ph      map[string]*gucVar
	stacked []*gucVar // settings with a stack entry, in the order they got it
	tx      int
	block   bool // the open transaction is a block: BEGIN started it, so only its own end ends it
	piped   bool // an Execute has completed in the implicit transaction, see runUtilityPortal
	user    string

	// txDeadline is when transaction_timeout ends the transaction; zero if its timer does not run (TRANSACTION_TIMEOUT,
	// postgres.c:3495). begin and assignTxTimeout start it; commitTx, AbortTx and fail stop it. It counts only
	// while transaction_timeout is above 0 (postgres.c:3499): see txTimer.
	txDeadline time.Time

	// frames are the savepoints of the block, outermost first (see savepoint.go). spLost says that SQLite ended
	// its transaction under them, so that ROLLBACK TO cannot undo anything (D4).
	frames []frame
	spLost bool
	undone int // the ROLLBACK TOs that took catalog changes back, see revalidate

	// backend runs the transaction that Config.Route moved, and every statement until it ends; sticky keeps it for
	// the session's life. routable says that a query string runs: only it can move (see route).
	backend  Backend
	sticky   bool
	routable bool
	// thereGen counts the statements that are not queries that went to the Backend: any of them may have changed the
	// result of a statement that was prepared there (prepared.thereGen).
	thereGen int
	// catGen counts the catalog writes of the transactions that have ended on this session, see CatalogGen; thereCat is
	// the count that the Backend last reported.
	catGen   uint64
	thereCat uint64
	// sentPrepared are the prepared statements of this session that prepareThere has given the Backend.
	sentPrepared map[string]bool

	// snapshotSet is FirstSnapshotSet (snapmgr.c:332): a statement that needs a snapshot has run in the
	// transaction. withSnapshot and execUtility set it; SHOW, SET and transaction control do not take one
	// (PortalRunUtility, pquery.c:1740).
	snapshotSet bool
	lookupOnly  bool            // withSnapshot is a catalog lookup that takes no snapshot of the transaction, see execLock
	setCtx      context.Context // of the SET statement that runs, for the role lookup of session_authorization

	sched *sched.Scheduler[*sqlitex.Conn]
	write *sched.Lease[*sqlitex.Conn] // the writer, held from the first write of a transaction to its end
	ctx   *catalog.Tx                 // the catalog Tx of the writer: set and cleared with write

	// pin is the read slot that a REPEATABLE READ or SERIALIZABLE transaction keeps from its first snapshot
	// until it writes or ends, with the catalog snapshot read on it and the commit count at that time (see
	// pinSnapshot). Parse, Describe and the lookups of the catalog take the pin without reading data from it.
	pin        *sched.Lease[*sqlitex.Conn]
	pinSnap    *catalog.Snapshot
	pinCommits uint64
	pinRead    bool // a statement has run on the pin and shown the client data from it

	database string
	cat      *catalog.Cache
	plans    *rewrite.Cache
	handler  *Handler // the numbers of the temp schemas come from it

	// tempNS is the OID of the session's temp schema, 0 if it has none. Creating the schema sets it;
	// each statement checks it against its catalog (tempNamespace). tempNum is the number the
	// schema is named after, valid when hasTempNum.
	tempNS     uint32
	tempNum    int
	hasTempNum bool
	onCommits  []onCommit // the ON COMMIT actions of temp tables, see temp.go

	retain  *retained            // see retain.go
	stmts   map[string]*prepared // the named prepared statements, see extended.go
	unnamed *prepared            // the unnamed one

	portals       map[string]*portal // the named portals, see portal.go
	sqlCursors    map[string]*cursor // the cursors that DECLARE made, see cursor.go
	portalSeq     int                // the number of the last cursor that a function opened without a name
	plActive      *cursor            // the cursor that a function read last, whose spool file stays open between reads
	unnamedPortal *portal            // the unnamed one
	spoolDir      string             // where their spools keep rows, see Config

	// tap takes the rows of the next runPlan, see rewrite.ExecCtx.Tap.
	tap func([]driver.Value) error

	waitBudget   sched.Budget // see startWait
	waitDeadline time.Time
	testID       int64 // see testfuncs.go

	tzName      string // the TimeZone setting that tz was made from, see zone
	tz          *pgdt.Zone
	clock       pgdt.Clock                  // the time stamps of the message that runs and of its transaction, see stamp
	notices     []*pgerr.Error              // the warnings of the analysis of the statement that runs, which runPlan sends
	runW        wire.Results                // the output of the plan that runs, where notice sends what functions raise
	running     *portal                     // the portal whose statement exec runs: its result formats are the rows of an EXECUTE, its values the parameters of CREATE TABLE AS
	replay      bool                        // a failed statement runs again to find its error: notice says nothing, see replayDML
	replayAt    advlock.Counts              // in a replay, the advisory locks that the session holds as the statement's first run saw them: see AdvisoryLock
	stmtLease   *sched.Lease[*sqlitex.Conn] // the read slot that the statement runs on, if it has one: see AdvisoryLock
	analyzer    *analyze.Analyzer           // of the statement that runs: RegName reads its catalog snapshot
	stmtCtx     context.Context             // of the statement that runs, for the catalog reads of CurrentSchema
	stmtConn    *sqlitex.Conn               // active SQLite connection of the running statement, for nested SQL functions
	cursors     int                         // PL/pgSQL loop cursors opened, which numbers their temporary tables
	stmtMem     *pgfunc.Accountant          // shared statement_mem accountant for nested SQL function calls
	callDepth   int                         // nesting depth of user-defined function calls
	scratchLeft bool                        // a MERGE in a function left empty scratch tables that only a statement that reads nothing can drop
	nonVolatile bool                        // true while inside a STABLE or IMMUTABLE function call
	fnLevels    int                         // GUC nest levels of the running calls of functions with a SET clause: they come above the savepoints'
	plFuncs     map[uint32]*plexec.Func     // the PL/pgSQL functions compiled by this session, by OID, for the catalog version plVer
	plVer       int64
	whenPlans   map[uint32]*rewrite.Plan // the plans of the WHEN conditions of triggers, by trigger OID, for the catalog version whenVer
	whenVer     int64
	plLang      uint32 // OID of the language plpgsql, 0 until looked up

	nestedWrites uint64 // statements that changed data, run by functions: a function in FROM that wrote is told by it

	staleCursors []staleCursor // closed PL/pgSQL cursors whose tables SQLite would not drop while a statement was active
	plCTAS       *plCTAS       // the variables and values of the PL/pgSQL statement that runs a CREATE TABLE AS

	schemaPath  string // the search_path text that schema and hasSchema are for, see CurrentSchema
	schema      string
	hasSchema   bool
	schemaValid bool

	allowSystemTableMods bool // initdb's -O, see SetAllowSystemTableMods

	seqs     map[uint32]*seqElm  // the sequences the session has used, by OID: see sequence.go
	lastSeq  *seqElm             // the one nextval used last, for lastval
	seqSaved map[uint32]*seqSave // what the transaction of the writer changed in sequences, see seqSave

	deferral *dml.Deferral // what SET CONSTRAINTS has set in the transaction, nil if nothing: see constraints.go

	advisory  advlock.Owner // the session's advisory locks in the handler's table, see advisory.go
	rowOwner  rowlock.Owner // the session's row locks in the handler's rowLocks
	lockFresh bool          // runWithWriter took the writer for this statement and nothing is written or pinned: see rowlock.go
	lockSent  bool          // the statement has sent a RowDescription or a row, so it cannot run again
	lockReg   bool          // the statement runs in register mode
	lockDone  bool          // the statement has registered its row locks and the writer can go
	lockKey   rowlock.Key   // the row that the statement met, held by another session, when it returns errRowLockConflict
	lockMode  rowlock.Mode
	hold      *lockOut       // what a statement without the writer that calls a user function sends until it is done, see runPlan
	restart   bool           // a call has asked for the writer that the statement holding hold has not, see noWriter
	hookErrs  []error        // by call depth, why the rows that the statement changed cannot stand: a wait for a row lock that failed, see rowHook
	xactLocks []advlock.Held // the transaction level ones that the transaction holds, in the order it took them

	notify notifyState // NOTIFY and LISTEN, see notify.go
}

var (
	reportOrder []int // indexes of the settings sent in ParameterStatus
	txReadOnly  = index("transaction_read_only")
	defReadOnly = index("default_transaction_read_only")
	sessionAuth = index("session_authorization")
	appName     = index("application_name")

	txIsolation   = index("transaction_isolation")
	defIsolation  = index("default_transaction_isolation")
	txDeferrable  = index("transaction_deferrable")
	defDeferrable = index("default_transaction_deferrable")

	lockTimeout        = index("lock_timeout")
	statementTimeout   = index("statement_timeout")
	idleTimeout        = index("idle_in_transaction_session_timeout")
	transactionTimeout = index("transaction_timeout")

	clientMinMessages = index("client_min_messages")
	allowInPlace      = index("allow_in_place_tablespaces")
)

func init() {
	for _, p := range wire.DefaultParams("") {
		if i := index(lower(p.Name)); i >= 0 {
			reportOrder = append(reportOrder, i)
		}
	}
}

// Open starts a session for the startup packet: the server's settings, the
// session user, and then the startup parameters and options. A bad one
// refuses the connection.
func (h *Handler) Open(ctx context.Context, st wire.Startup) (wire.Session, error) {
	s := &Session{vars: slices.Clone(h.defaults), ph: map[string]*gucVar{}, user: st.User, database: st.Database, sched: h.sched, cat: h.cat, plans: h.plans, retain: h.retain, spoolDir: h.spoolDir, handler: h}
	s.notify.wake = make(chan struct{}, 1)
	if st.Forwarded && h.replicate {
		s.notify.forwarded, s.notify.pid = true, st.PID
	}
	v := &s.vars[sessionAuth]
	v.val, v.reset = st.User, st.User
	if err := s.applyStartup(st.Params); err != nil {
		return nil, err
	}
	s.stamp()
	return s, nil
}

// Params returns the settings reported to the client, as ParameterStatus
// shows them: without units.
func (s *Session) Params() []wire.Param {
	ps := make([]wire.Param, len(reportOrder))
	for i, idx := range reportOrder {
		v := &s.vars[idx]
		ps[i] = wire.Param{Name: v.def.name, Value: showValue(v, v.val, false)}
	}
	return ps
}

func (s *Session) TxStatus() byte {
	switch s.tx {
	case txOpen:
		return 'T'
	case txFailed:
		return 'E'
	}
	return 'I'
}

// IdleTimeout implements wire.IdleTimer: a session in a transaction may wait
// idle_in_transaction_session_timeout for its next message, and not past the end of the transaction that
// transaction_timeout sets; txTimeout says which of the two ends the wait first. PostgreSQL arms the idle timer
// only if it is shorter than transaction_timeout, or that is 0 (postgres.c:4580); the timer of the transaction
// runs on from its start. A deadline that has passed gives 1 ns, so that the connection ends at once.
func (s *Session) IdleTimeout() (d time.Duration, txTimeout bool) {
	if s.tx == txNone {
		return 0, false
	}
	if idle, tx := s.intVal(idleTimeout), s.intVal(transactionTimeout); idle > 0 && (tx == 0 || idle < tx) {
		d = time.Duration(idle) * time.Millisecond
	}
	if deadline := s.txTimer(); !deadline.IsZero() {
		if left := max(time.Until(deadline), time.Nanosecond); d == 0 || left < d {
			return left, true
		}
	}
	return d, false
}

// intVal returns the value of an integer setting in its base unit.
func (s *Session) intVal(i int) int64 {
	n, _ := strconv.ParseInt(s.vars[i].val, 10, 64)
	return n
}

// SetAllowSystemTableMods lets the session create relations in pg_catalog, as the backend of initdb
// does with -O (allow_system_table_mods). It is not a setting: only initdb calls it.
func (s *Session) SetAllowSystemTableMods(on bool) { s.allowSystemTableMods = on }

// Close rolls back the open transaction, releases the writer and the pinned read slot, drops the portals and
// the prepared statements, and drops the session's temp schema with its tables (D10). The last waits for the
// writer as long as it takes, so Close can wait behind another session's transaction; it logs a failure and
// returns nothing.
func (s *Session) Close() {
	s.releaseXactLocks(0) // a client that leaves inside a transaction
	s.handler.rowLocks.ReleaseAll(&s.rowOwner)
	s.handler.locks.ReleaseAll(&s.advisory, advlock.Session)
	s.leaveNotify()
	s.abortWrite()
	s.releasePin()
	s.dropPortals()
	s.endCursors(false)
	for name := range s.sqlCursors {
		s.dropCursor(name)
	}
	s.dropStatements()
	s.dropTempSchema()
	if s.backend != nil {
		s.unbind()
	}
}

// BeginTx starts a transaction block, or turns the implicit transaction of a
// query string into one.
func (s *Session) BeginTx() {
	s.begin()
	s.block = true
}

// stamp takes the statement start time of a protocol message that has just arrived, as the Query,
// Parse, Bind, Execute, Describe and FunctionCall cases of PostgresMain do with
// SetCurrentStatementStartTimestamp (postgres.c:4763-4936). Every statement of a query string shares it.
func (s *Session) stamp() { s.clock.Stmt = pgdt.Now() }

// beforeRead runs Config.BeforeRead with the session's settings.
func (s *Session) beforeRead(ctx context.Context) error {
	if s.handler.before == nil {
		return nil
	}
	return s.handler.before(ctx, func(name string) string {
		if v, err := s.find(name, false); err == nil {
			return v.val
		}
		return ""
	})
}

// recovery is RecoveryInProgress (xlog.c:6368) for Config.ReadOnly.
func (s *Session) recovery() bool { return s.handler.readOnly != nil && s.handler.readOnly() }

// InRecovery implements pgfunc.SessionInfo: pg_is_in_recovery, Config.InRecovery.
func (s *Session) InRecovery() bool { return s.handler.inRecov != nil && s.handler.inRecov() }

// Promote implements pgfunc.SessionInfo: pg_promote runs Config.Promote; with none, recovery is not in progress.
func (s *Session) Promote(wait bool, waitSeconds int) (bool, error) {
	if s.handler.promote == nil {
		return false, pgerr.NoRecovery()
	}
	return s.handler.promote(s.stmtCtx, wait, waitSeconds)
}

// begin starts a transaction, with the modes the default_* settings say (StartTransaction, xact.c:2146).
// Its start time is the statement start time of the message that began it (xact.c:2207).
func (s *Session) begin() {
	if s.tx != txNone {
		return
	}
	s.tx = txOpen
	s.clock.Xact = s.clock.Stmt
	s.snapshotSet = false
	s.vars[txReadOnly].val = s.vars[defReadOnly].val
	if s.recovery() { // xact.c:2138
		s.vars[txReadOnly].val = "on"
	}
	s.vars[txIsolation].val = s.vars[defIsolation].val
	s.vars[txDeferrable].val = s.vars[defDeferrable].val
	s.assignTxTimeout() // the timer starts with the transaction, an implicit one too (xact.c:2230)
}

// txTimer returns the deadline of the transaction, or zero if the timer does not count: it does not run, or
// transaction_timeout is 0 now, as when a ROLLBACK TO brought the old value back (postgres.c:3499).
func (s *Session) txTimer() time.Time {
	if s.intVal(transactionTimeout) <= 0 {
		return time.Time{}
	}
	return s.txDeadline
}

// assignTxTimeout is assign_transaction_timeout (postgres.c:3602): inside a transaction a positive value starts the
// timer if none runs, from now, and leaves a running one alone; 0 stops it.
func (s *Session) assignTxTimeout() {
	if s.tx == txNone {
		return
	}
	switch d := s.intVal(transactionTimeout); {
	case d <= 0:
		s.txDeadline = time.Time{}
	case s.txDeadline.IsZero():
		s.txDeadline = time.Now().Add(time.Duration(d) * time.Millisecond)
	}
}

// commitTx ends the transaction; one that failed is rolled back. The writer's
// SQLite transaction is not touched: finish commits it first.
func (s *Session) commitTx() {
	s.txDeadline = time.Time{} // xact.c:2372
	s.releaseXactLocks(0)
	s.handler.rowLocks.ReleaseAll(&s.rowOwner)
	s.commitNotify()
	s.releasePin()
	s.dropPortals() // PreCommit_Portals: every portal ends with the transaction
	s.endCursors(true)
	s.endTx(s.tx == txOpen)
	s.tx, s.block, s.piped = txNone, false, false
	s.frames, s.spLost = nil, false
}

// AbortTx rolls the transaction back.
func (s *Session) AbortTx() {
	s.txDeadline = time.Time{} // xact.c:2837
	s.releaseXactLocks(0)
	s.handler.rowLocks.ReleaseAll(&s.rowOwner)
	s.rewindNotify(0, 0)
	s.undoListen()
	s.abortWrite()
	s.releasePin()
	s.dropPortals()
	s.endCursors(false)
	s.endTx(false)
	s.tx, s.block, s.piped = txNone, false, false
	s.frames, s.spLost = nil, false
}

// fail marks the open transaction as aborted by an error and releases the writer. A block with savepoints keeps
// the writer and its SQLite transaction, which ROLLBACK TO goes back into (D3); if SQLite ended the
// transaction itself, as it does for an interrupted write, the savepoints are lost with it (D4). The settings
// of the aborted (sub)transaction go back at once, for the ParameterStatus before ReadyForQuery
// (AtEOXact_GUC in AbortSubTransaction and AbortTransaction, xact.c:5374, 3002; ReportChangedGUCOptions,
// postgres.c:4657). No assign hook runs, so the timer of transaction_timeout is left alone (postgres.c:3607).
func (s *Session) fail() {
	s.hookErrs = s.hookErrs[:0]
	if len(s.frames) == 0 {
		s.txDeadline = time.Time{} // AbortTransaction stops the timer (xact.c:2836); a subtransaction abort does not
		s.endTx(false)
		s.releaseXactLocks(0)
		s.handler.rowLocks.ReleaseAll(&s.rowOwner)
		s.rewindNotify(0, 0)
	} else {
		s.endSub(false, len(s.frames)+1) // ROLLBACK TO and ROLLBACK find these entries gone
		f := s.frames[len(s.frames)-1]
		s.releaseXactLocks(f.locks)
		s.handler.rowLocks.ReleaseTo(&s.rowOwner, f.rowLocks)
		s.rewindNotify(f.notes, f.acts)
	}
	if len(s.frames) > 0 && s.write != nil && !s.write.Conn.InTransaction() {
		s.spLost = true
	}
	keep := len(s.frames) > 0 && !s.spLost
	if !keep {
		s.abortWrite()
		s.releasePin() // only a ROLLBACK TO could go on with it (PostgreSQL keeps the snapshot across one)
	}
	if s.tx == txOpen {
		s.tx = txFailed
	}
	if keep {
		s.failPortals(len(s.frames))
	} else {
		s.failPortals(0)
	}
}

var errUnsupported = pgerr.UnsupportedForm()

// Simple runs the statements of one query string. The statements are parsed
// before any runs. Outside a transaction block they run in one implicit
// transaction, which an error undoes.
func (s *Session) Simple(ctx context.Context, sql string, w wire.Results) error {
	s.stamp()
	if err := pgtypes.VerifyUTF8(sql); err != nil {
		return s.endOnError(err)
	}
	s.dropUnnamed() // exec_simple_query drops the unnamed statement (postgres.c:1054) and replaces the unnamed portal (:1216)
	s.dropPortal(&s.unnamedPortal)
	stmts, err := parseQuery(sql)
	if err != nil {
		return s.endOnError(err)
	}
	if len(stmts) == 0 {
		w.Empty()
		return nil
	}
	s.routable = true
	defer func() { s.routable = false }()
	return s.endOnError(s.run(ctx, sql, stmts, w))
}

// parseQuery parses a query string, with the position of a syntax error.
func parseQuery(sql string) ([]parser.Stmt, error) {
	stmts, err := parser.Parse(sql)
	var pe *parser.Error
	if errors.As(err, &pe) {
		e := pgerr.New(pe.Code, "%s", pe.Message)
		e.Position = pe.Pos
		err = e
	}
	return stmts, err
}

// endOnError ends the transaction that err failed, as Simple and every method of the extended protocol
// do: a block is marked failed, and the implicit transaction is rolled back. It returns err.
func (s *Session) endOnError(err error) error {
	if err != nil && s.backend != nil {
		s.backend.Fail(err) // the transaction there ends or fails as this one does
	}
	switch {
	case err != nil && s.block:
		s.fail()
	case err != nil:
		s.AbortTx()
	}
	return err
}

// Fail implements wire.Failer: the connection sent err for a message that it could not decode, and the transaction
// ends or fails as for any other error. A transaction that has failed already stays as it is.
func (s *Session) Fail(err error) {
	if s.tx != txFailed {
		s.endOnError(err)
	}
}

// errFailedTx is what a failed transaction answers to anything but its end.
func errFailedTx() *pgerr.Error {
	return pgerr.New(pgerr.InFailedSqlTransaction, "current transaction is aborted, commands ignored until end of transaction block")
}

// beforeCommit, if set, is called by tests just before the implicit
// transaction of a query string commits.
var beforeCommit func(*Session)

// run runs the statements in order and stops at the first error. A COMMIT or
// ROLLBACK that ends the implicit transaction makes the next statement start
// another one. The implicit transaction commits before the CommandComplete of
// the last statement, so that a commit error is reported instead of it. The
// commit ignores a cancel request that arrives once the statement has ended.
func (s *Session) run(ctx context.Context, sql string, stmts []parser.Stmt, w wire.Results) (err error) {
	defer s.recoverStmt(&err)
	for i := 0; i < len(stmts); i++ {
		st := stmts[i]
		if err := s.checkTxTimeout(); err != nil {
			return err
		}
		if tx, ok := st.Node.(*nodes.TransactionStmt); s.tx == txFailed && !(ok && isEnd(tx)) {
			return errFailedTx()
		}
		if s.tx == txNone {
			s.begin()
		}
		if s.backend != nil && !s.localCursorOp(st.Node) {
			j, err := s.forwardUpTo(ctx, sql, stmts, i, w)
			if err != nil {
				return err
			}
			i = j - 1
			continue
		}
		sctx, cancel := s.stmtContext(ctx)
		s.startWait()
		tag, err := s.exec(sctx, stmt{sql, i, st.Node}, len(stmts) == 1, w)
		cancel()
		if errors.Is(err, errRouted) {
			j, err := s.forwardUpTo(ctx, sql, stmts, i, w)
			if err != nil {
				return err
			}
			i = j - 1
			continue
		}
		if err != nil {
			return err
		}
		if i == len(stmts)-1 && s.tx == txOpen && !s.block {
			if beforeCommit != nil {
				beforeCommit(s)
			}
			if err := s.readyCommit(ctx); err != nil {
				return err
			}
			if err := s.finish(context.WithoutCancel(ctx), true); err != nil {
				return err
			}
		}
		w.Complete(tag)
	}
	return nil
}

// recoverStmt, deferred by the methods that analyse, plan and run a statement, turns a panic of that statement into the
// XX000 error that any failure inside pqlite is, so that one statement that trips a bug does not end the server and every
// session in it: the session goes on and the caller ends the transaction as it does for any error (endOnError). The
// stack goes to the server log.
func (s *Session) recoverStmt(err *error) {
	if r := recover(); r != nil {
		s.handler.logf("panic in a statement: %v\n%s", r, debug.Stack())
		*err = pgerr.PqliteInternal("%v", r)
	}
}

// errTransactionTimeout is what ends a transaction that outlives transaction_timeout: FATAL, so that the
// connection closes (postgres.c:3495-3505). Each statement gets its own, as the analyzer may write into an error.
func errTransactionTimeout() *pgerr.Error {
	e := pgerr.New(pgerr.TransactionTimeout, "terminating connection due to transaction timeout")
	e.Severity = "FATAL"
	return e
}

// checkTxTimeout is the check of a statement that is about to run: if the deadline of the transaction has passed,
// the connection ends with the FATAL before the statement does anything. A statement that waits on nothing, such
// as SET and SHOW, never looks at its context, so stmtContext cannot end it (postgres.c:3495-3505).
func (s *Session) checkTxTimeout() error {
	if d := s.txTimer(); !d.IsZero() && !time.Now().Before(d) {
		return errTransactionTimeout()
	}
	return nil
}

// stmtContext bounds one statement by statement_timeout, which covers the
// time it waits in queues too, and by the deadline of the transaction, whose cause is the FATAL error. As in
// PostgreSQL statement_timeout counts only if it is shorter than a transaction_timeout that is not 0
// (postgres.c:5218).
func (s *Session) stmtContext(ctx context.Context) (context.Context, context.CancelFunc) {
	var cancel context.CancelFunc
	if d, tx := s.intVal(statementTimeout), s.intVal(transactionTimeout); d > 0 && (tx == 0 || d < tx) {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(d)*time.Millisecond)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	deadline := s.txTimer()
	if deadline.IsZero() {
		return ctx, cancel
	}
	ctx, cancelTx := context.WithDeadlineCause(ctx, deadline, errTransactionTimeout())
	return ctx, func() { cancelTx(); cancel() }
}

// exec runs one statement and returns its command tag. single is true if it is
// the only statement of its query string. A form of the statement that pqlite does not run is named in the error,
// and so is the psql meta-command whose catalog query fails.
func (s *Session) exec(ctx context.Context, st stmt, single bool, w wire.Results) (string, error) {
	tag, err := s.execStmt(ctx, st, single, w)
	return tag, s.psqlError(st.sql, pgerr.NameStatement(err, stmtName(st.node)))
}

func (s *Session) execStmt(ctx context.Context, st stmt, single bool, w wire.Results) (string, error) {
	switch n := st.node.(type) {
	case *nodes.VariableSetStmt:
		if n.IsLocal && (n.Kind == nodes.VAR_SET_VALUE || n.Kind == nodes.VAR_SET_CURRENT) && !s.block && single {
			s.warn(w, "25P01", "SET LOCAL can only be used in transaction blocks")
		}
		if n.Kind == nodes.VAR_SET_MULTI && n.Name == "TRANSACTION" && !s.block && single {
			s.warn(w, "25P01", "SET TRANSACTION can only be used in transaction blocks") // WarnNoTransactionBlock, guc_funcs.c:82
		}
		err := s.execSet(ctx, n)
		s.flushNotices(w) // the WARNING of an interval typmod, before an error
		if err != nil {
			return "", err
		}
		return setTag(n), nil
	case *nodes.VariableShowStmt:
		return s.execShow(n, w)
	case *nodes.SelectStmt, *nodes.InsertStmt, *nodes.UpdateStmt, *nodes.DeleteStmt, *nodes.MergeStmt:
		if sel, ok := st.node.(*nodes.SelectStmt); ok && sel.IntoClause != nil {
			return s.execCreateTableAs(ctx, st, single, w)
		}
		return s.execQuery(ctx, st, w)
	case *nodes.CreateTableAsStmt:
		return s.execCreateTableAs(ctx, st, single, w)
	case *nodes.TransactionStmt:
		return s.execTransaction(ctx, n, single, w)
	case *nodes.CopyStmt:
		return s.execCopy(ctx, st, n, w)
	case *nodes.PrepareStmt:
		return s.execPrepare(ctx, st, n)
	case *nodes.ExecuteStmt:
		return s.execExecute(ctx, st, n, w)
	case *nodes.DeallocateStmt:
		return s.execDeallocate(n)
	case *nodes.DiscardStmt:
		return s.execDiscard(ctx, st, n, single, w)
	case *nodes.ConstraintsSetStmt:
		return s.execSetConstraints(ctx, n, single, w)
	case *nodes.LockStmt:
		return s.execLock(ctx, n, single)
	case *nodes.NotifyStmt:
		if err := s.route(ctx); err != nil {
			return "", err
		}
		return s.execNotify(n)
	case *nodes.ListenStmt:
		// With ReplicateNotify the node that writes delivers to every node, so the session listens where it is.
		if !s.handler.replicate {
			if err := s.route(ctx); err != nil {
				return "", err
			}
		}
		return s.execListen(n)
	case *nodes.UnlistenStmt:
		return s.execUnlisten(n)
	case *nodes.DoStmt:
		return s.execDo(ctx, st, n, w)
	case *nodes.DeclareCursorStmt:
		return s.execDeclare(ctx, st, n, single, w)
	case *nodes.FetchStmt:
		return s.execFetch(ctx, n, w)
	case *nodes.ClosePortalStmt:
		return s.execClose(n)
	}
	if ddl.Handles(st.node) {
		return s.execUtility(ctx, st, single, w)
	}
	return "", unsupportedStmt(st.node)
}

func setTag(n *nodes.VariableSetStmt) string {
	if n.Kind == nodes.VAR_RESET || n.Kind == nodes.VAR_RESET_ALL {
		return "RESET"
	}
	return "SET"
}

// execSet is ExecSetVariableStmt.
func (s *Session) execSet(ctx context.Context, n *nodes.VariableSetStmt) error {
	s.setCtx = ctx
	defer func() { s.setCtx = nil }()
	var value *string
	switch n.Kind {
	case nodes.VAR_SET_MULTI:
		// TRANSACTION sets the modes of this transaction, SESSION CHARACTERISTICS their defaults
		// (guc_funcs.c:77-122); TRANSACTION SNAPSHOT is not supported (D15).
		switch n.Name {
		case "TRANSACTION":
			return s.setModes(n.Args, "", n.IsLocal)
		case "SESSION CHARACTERISTICS":
			return s.setModes(n.Args, "default_", n.IsLocal)
		}
		return errUnsupported
	case nodes.VAR_RESET_ALL:
		s.resetAll()
		return nil
	case nodes.VAR_SET_VALUE:
		val, err := s.flatten(n)
		if err != nil {
			return err
		}
		value = &val
	case nodes.VAR_SET_CURRENT:
		v, err := s.find(n.Name, false)
		if err != nil {
			return err
		}
		value = ptr(showValue(v, v.val, true))
	}
	_, err := s.setVar(n.Name, value, n.IsLocal, modeSQL)
	return err
}

// flatten is flatten_set_variable_args: the arguments of SET as the one string
// the setting's parser reads.
func (s *Session) flatten(n *nodes.VariableSetStmt) (string, error) {
	var fl flags
	if v, err := s.find(n.Name, false); err == nil {
		fl = v.def.fl
	}
	var parts []string
	for i, arg := range n.Args.Items {
		if i > 0 && fl&fListInput == 0 {
			return "", pgerr.New("22023", "SET %s takes only one argument", n.Name)
		}
		// An A_Const within a TypeCast is a ConstInterval argument of SET TIME ZONE.
		var typeName *nodes.TypeName
		if tc, ok := arg.(*nodes.TypeCast); ok {
			arg, typeName = tc.Arg, tc.TypeName
		}
		c, ok := arg.(*nodes.A_Const)
		if !ok {
			return "", errUnsupported
		}
		if str, ok := c.Val.(*nodes.String); ok && typeName != nil {
			// Coerce to interval and back to normalize the value and account for any typmod.
			text, err := s.flattenInterval(str.Str, typeName)
			if err != nil {
				return "", err
			}
			parts = append(parts, text)
			continue
		}
		switch val := c.Val.(type) {
		case *nodes.Integer:
			parts = append(parts, strconv.FormatInt(val.Ival, 10))
		case *nodes.Float:
			parts = append(parts, val.Fval)
		case *nodes.String:
			if fl&fListQuote != 0 {
				parts = append(parts, quoteIdentifier(val.Str))
			} else {
				parts = append(parts, val.Str)
			}
		default:
			return "", errUnsupported
		}
	}
	return strings.Join(parts, ", "), nil
}

// flattenInterval is the ConstInterval case of flatten_set_variable_args (guc_funcs.c:274): interval_in
// of the text with the typmod of the type name, and interval_out of the result.
func (s *Session) flattenInterval(val string, tn *nodes.TypeName) (string, error) {
	typmod := int32(-1)
	if tn.Typmods != nil && len(tn.Typmods.Items) > 0 {
		var tl []int32
		for _, m := range tn.Typmods.Items {
			if ac, ok := m.(*nodes.A_Const); ok {
				if n, ok := ac.Val.(*nodes.Integer); ok {
					tl = append(tl, int32(n.Ival))
				}
			}
		}
		var perr *pgerr.Error
		var reduced bool
		if typmod, reduced, perr = pgdt.IntervalTypmodIn(tl); perr != nil {
			return "", perr
		}
		if reduced {
			w := pgerr.New(pgerr.InvalidParameterValue, "INTERVAL(%d) precision reduced to maximum allowed, %d", tl[1], pgdt.MaxIntervalPrecision)
			w.Severity = "WARNING"
			s.notices = append(s.notices, w)
		}
	}
	style := pgdt.IntervalStyleOf(s.vars[intervalStyle].val)
	span, perr := pgdt.IntervalIn(val, typmod, style)
	if perr != nil {
		return "", perr
	}
	return "INTERVAL '" + pgdt.IntervalOut(span, style) + "'", nil
}

// textColumn describes a column of type text, which is what SHOW returns.
func textColumn(name string) wire.Column {
	return wire.Column{Name: []byte(name), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1}
}

func (s *Session) execShow(n *nodes.VariableShowStmt, w wire.Results) (string, error) {
	if lower(n.Name) == "all" {
		w.RowDescription([]wire.Column{textColumn("name"), textColumn("setting"), textColumn("description")})
		for i := range s.vars {
			v := &s.vars[i]
			if v.def.fl&fNoShowAll != 0 {
				continue
			}
			if err := w.DataRow([][]byte{[]byte(v.def.name), []byte(showValue(v, v.val, true)), []byte(v.def.desc)}); err != nil {
				return "", err
			}
		}
	} else {
		v, err := s.find(n.Name, false)
		if err != nil {
			return "", err
		}
		w.RowDescription([]wire.Column{textColumn(v.name)})
		if err := w.DataRow([][]byte{[]byte(showValue(v, v.val, true))}); err != nil {
			return "", err
		}
	}
	return "SHOW", nil
}

// CurrentSetting is current_setting(name, missing_ok): the value as SHOW prints
// it. found is false, with no error, for an unknown name when missingOK.
func (s *Session) CurrentSetting(name string, missingOK bool) (value string, found bool, err error) {
	v, err := s.find(name, false)
	if err != nil {
		if missingOK {
			return "", false, nil
		}
		return "", false, err
	}
	return showValue(v, v.val, true), true, nil
}

// SetConfig is set_config(name, value, is_local): a nil value is RESET. It
// returns the new value as SHOW prints it. It runs inside the transaction of
// the statement around the function, so is_local = true lasts until that
// transaction ends: outside a block, until the end of the query string.
func (s *Session) SetConfig(name string, value *string, local bool) (string, error) {
	v, err := s.setVar(name, value, local, modeSQL)
	if err != nil {
		return "", err
	}
	return showValue(v, v.val, true), nil
}
