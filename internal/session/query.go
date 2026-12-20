package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

var (
	dateStyle           = index("datestyle")
	intervalStyle       = index("intervalstyle")
	timeZone            = index("timezone")
	tzAbbrevs           = index("timezone_abbreviations")
	extraFloatDigits    = index("extra_float_digits")
	byteaOutput         = index("bytea_output")
	searchPath          = index("search_path")
	checkFunctionBodies = index("check_function_bodies")
)

// stmt is the statement that a query string holds at index idx.
type stmt struct {
	sql  string
	idx  int
	node nodes.Node
}

// execQuery runs a SELECT, INSERT, UPDATE or DELETE as exec_simple_query does for a statement that
// has no plan yet (postgres.c:1012): parse analysis (pg_analyze_and_rewrite_fixedparams), the plan
// (the rewriter), and the run of the portal (PortalRun, pquery.c:689). A plan comes from the plan
// cache when the key matches, as GetCachedPlan (plancache.c:1288) does after RevalidateCachedQuery
// (plancache.c:675) has checked the search path and the catalog.
//
// A plan that writes (nextval, setval) needs the writer (R33). A session that holds none plans on a
// read snapshot, which runQuery ends when it sees that; the writer is taken, and the statement is
// analysed and planned again on what the writer sees, which a commit in between may have changed.
func (s *Session) execQuery(ctx context.Context, st stmt, w wire.Results) (string, error) {
	if sel, ok := st.node.(*nodes.SelectStmt); ok {
		if tag, handled, err := s.testSelect(ctx, sel, w); handled || err != nil {
			return tag, err
		}
	}
	return s.runWithWriter(ctx, func() (string, error) { return s.runQuery(ctx, st, w) })
}

// errNeedWriter is what runQuery returns for a plan that writes when the session holds no writer.
var errNeedWriter = errors.New("session: the plan writes and the session has no writer")

// runQuery is the analysis, the plan and the run of execQuery.
func (s *Session) runQuery(ctx context.Context, st stmt, w wire.Results) (tag string, err error) {
	err = s.withSnapshot(ctx, func(x *stmtEnv) error {
		plan, err := s.plan(ctx, x, st, nil)
		if err != nil {
			return err
		}
		tag, err = s.runPlan(ctx, x.conn, x.fctx, plan, nil, nil, w)
		return err
	})
	if err != nil && err != errNeedWriter {
		s.flushNotices(w) // the warnings of an analysis that failed after them
	}
	return tag, err
}

// stmtEnv is what one statement is analysed, planned and run against: the connection and the catalog
// snapshot that it sees, the search path and settings read from them, and the analyzer and function
// context made from those.
type stmtEnv struct {
	conn   *sqlitex.Conn
	snap   *catalog.Snapshot
	path   *catalog.SearchPath
	env    *pgtypes.Env
	envKey string
	a      *analyze.Analyzer
	fctx   *pgfunc.Ctx
}

// withSnapshot calls f with the connection and catalog snapshot of a statement, and with the analyzer set
// as the statement that runs, which RegName reads. The connection is the writer if the transaction has
// one, so that the statement sees what the transaction wrote; else the read slot that a REPEATABLE READ or
// SERIALIZABLE transaction has pinned (D5); else a read slot, which is released when f returns. With lookupOnly set
// it takes no snapshot of the transaction: it does not mark that one was taken and does not use or make the pin.
func (s *Session) withSnapshot(ctx context.Context, f func(*stmtEnv) error) error {
	if !s.lookupOnly {
		s.snapshotSet = true
	}
	s.notices = nil
	x := &stmtEnv{}
	onPin := false
	if s.write != nil {
		x.conn, x.snap = s.write.Conn, s.ctx.Snapshot
	} else if s.pinning() && !s.lookupOnly {
		if err := s.pinSnapshot(ctx); err != nil {
			return err
		}
		// A wait for an advisory lock that was cancelled could not take the pin's slot again (its context was done):
		// this statement does, so that it counts against the pool as the pin does.
		budget, _ := s.lockWait()
		if err := s.sched.Unpark(ctx, budget, s.pin); err != nil {
			return err
		}
		onPin = true
		x.conn, x.snap = s.pin.Conn, s.pinSnap
		s.stmtLease = s.pin
		defer func() { s.stmtLease = nil }()
	} else {
		if !s.lookupOnly {
			if err := s.beforeRead(ctx); err != nil {
				return err
			}
		}
		budget, _ := s.lockWait()
		l, err := s.sched.AcquireRead(ctx, budget)
		if err != nil {
			return err
		}
		defer s.releaseWriter(l) // a reader that SQLite still holds a transaction on is reopened first
		x.conn = l.Conn
		s.stmtLease = l
		defer func() { s.stmtLease = nil }()
		// The catalog version and the data come from one SQLite snapshot: the read transaction starts
		// before the catalog is read and ends after the run, so a DDL commit between them is invisible.
		if _, err := x.conn.Exec(ctx, "BEGIN"); err != nil {
			return err
		}
		defer endRead(context.WithoutCancel(ctx), x.conn)
		if x.snap, err = s.cat.Begin(ctx, x.conn); err != nil {
			return err
		}
		defer x.snap.Close()
		if afterBegin != nil {
			afterBegin(x.conn)
		}
	}
	var err error
	if _, x.path, err = s.livePath(ctx, x.snap); err != nil {
		return err
	}
	x.env, x.envKey = s.env()
	x.a, x.fctx = s.newAnalyzer(ctx, x.snap, x.path, x.env)
	prevA, prevCtx, prevConn, prevMem := s.analyzer, s.stmtCtx, s.stmtConn, s.stmtMem
	s.analyzer, s.stmtCtx, s.stmtConn, s.stmtMem, s.schemaValid = x.a, ctx, x.conn, x.fctx.Mem, false
	defer func() { s.analyzer, s.stmtCtx, s.stmtConn, s.stmtMem = prevA, prevCtx, prevConn, prevMem }()
	err = f(x)
	s.dropStaleCursors(x.conn)
	if onPin && err == errNeedWriter && !s.pinRead {
		// A plan that writes is made again on the writer, which sees the latest commit. Until a statement has
		// shown the client data from the pin, the transaction has no snapshot to keep, and a commit since is no
		// conflict.
		s.releasePin()
	}
	return err
}

// plan returns the plan of st on x: the one in the cache when the key matches, else the statement analysed,
// folded and rewritten, and stored. fixed are the types of its parameters, nil for a statement that has none
// and for a simple query, which has none either. st.node may be nil: the text is parsed when the plan is not cached.
func (s *Session) plan(ctx context.Context, x *stmtEnv, st stmt, fixed []uint32) (*rewrite.Plan, error) {
	snap := x.snap
	key := rewrite.Key{
		Src: st.sql, Index: st.idx, Database: s.database, Path: pathKey(x.path.Schemas, x.path.Creation, x.path.Temp),
		CatalogVersion: snap.Version(), Params: paramKey(fixed), Env: x.envKey,
	}
	// A Tx that has written has a catalog version of its own: a plan made on it would serve no one else
	// and a cached one never matches it.
	cacheable := s.ctx == nil || !s.ctx.Changed()
	if cacheable {
		if plan, ok := s.plans.Get(key); ok {
			return plan, nil
		}
	}
	// A literal that reads the clock ('now', 'today', 'tomorrow', 'yesterday') is folded into the plan
	// with the time of this transaction: the plan must not serve another one.
	s.clock.Used = false
	plan, err := s.buildPlan(ctx, x, st, fixed, nil)
	if err != nil {
		return nil, err
	}
	// A plan that warned is made again, so that the next statement warns too.
	if cacheable && !s.clock.Used && len(s.notices) == 0 {
		s.plans.Put(key, plan)
	}
	return plan, nil
}

// buildPlan is the plan of st on x without the cache: the statement analysed, folded and rewritten. See plan
// for fixed and st.node. checkQuery, if not nil, sees the analysed query before anything else is done to it.
func (s *Session) buildPlan(ctx context.Context, x *stmtEnv, st stmt, fixed []uint32, checkQuery func(*analyze.Query) error) (*rewrite.Plan, error) {
	a := x.a
	a.ParamTypes = fixed
	if st.node == nil { // a prepared statement keeps its text, not its tree
		var err error
		if st.node, err = reparse(st.sql); err != nil {
			return nil, err
		}
	}
	q, err := a.Statement(ctx, st.sql, st.node)
	if err != nil {
		return nil, err
	}
	if checkQuery != nil {
		if err := checkQuery(q); err != nil {
			return nil, err
		}
	}
	return s.planQuery(ctx, x, st.node, q)
}

// planQuery is the plan of q, the analysed query of the statement node, on x: folded and rewritten.
func (s *Session) planQuery(ctx context.Context, x *stmtEnv, node nodes.Node, q *analyze.Query) (*rewrite.Plan, error) {
	a, snap := x.a, x.snap
	// The rewriter has no plan for a catalog table and refuses it with 0A000, so a read-only transaction
	// is refused here, before it. Once the plan exists runPlan does it (R3), for a cache hit as well.
	if q.CommandType != analyze.CmdSelect {
		if err := s.refuseReadOnly(dmlTag(node)); err != nil {
			return nil, err
		}
	} else if q.HasModifyingCTE {
		if err := s.refuseReadOnly("SELECT"); err != nil { // execMain.c:823 reports the tag of the statement
			return nil, err
		}
	}
	// What Describe sent is the columns of the query as analysis gives them: folding may change a type modifier.
	described, err := (&rewrite.Rewriter{Cat: snap}).Columns(ctx, q)
	if err != nil {
		return nil, err
	}
	if err := a.FoldQuery(ctx, q); err != nil {
		return nil, err
	}
	plan, err := (&rewrite.Rewriter{Cat: snap, Fold: a.Fold, RowLocks: true, ConflictTargets: func(ctx context.Context, ix *catalog.Index, tbl *catalog.Class) ([][]string, string, error) {
		return ddl.PhysConflictTargets(ctx, snap, ix, tbl)
	}, Scratch: func(ctx context.Context, relid uint32, name string) (string, error) {
		return ddl.ScratchDDL(ctx, snap, relid, name)
	}, ScratchIndexes: func(ctx context.Context, relid uint32, name string) ([]string, error) {
		return ddl.ScratchIndexDDL(ctx, snap, relid, name)
	}}).Query(ctx, q)
	if err != nil {
		return nil, err
	}
	plan.Described = described
	return plan, nil
}

// paramKey is the Params of a plan's cache key: the parameter types, each followed by a comma.
func paramKey(types []uint32) string {
	var b strings.Builder
	for _, t := range types {
		b.WriteString(strconv.FormatUint(uint64(t), 10))
		b.WriteByte(',')
	}
	return b.String()
}

// runPlan runs a plan on conn with the values of its parameters and the result formats of its portal, which a simple
// query has none of.
// INSERT, UPDATE and DELETE need the writer, and a read-only transaction
// refuses them before they take it, as PreventCommandIfReadOnly does (utility.c:404), with the text of
// execUtility; the statement runs inside its own savepoint (runDML).
func (s *Session) runPlan(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, formats []int16, w wire.Results) (string, error) {
	tap := s.tap // a DECLARE asks for the rows of this plan only
	s.tap = nil
	if s.callDepth == 0 {
		defer s.dropScratchLeft(conn)
	}
	// A plan that needs the writer is made again on the writer's snapshot, so its warnings wait for that
	// run. A read-only transaction runs on the reader: nextval and setval fail at once with 25006,
	// without waiting for the writer, and a DML statement is refused below.
	if s.needsWriter(plan) && s.vars[txReadOnly].val != "on" {
		return "", errNeedWriter
	}
	if plan.Leader && s.callDepth == 0 {
		if err := s.route(ctx); err != nil {
			s.sticky = s.sticky || errors.Is(err, errRouted) // a session lock stays with the Backend
			return "", err
		}
	}
	if s.lockFresh && s.callDepth == 0 {
		w = &sentTracker{Results: w, s: s}
	}
	var lo *lockOut
	if len(plan.RowLocks) > 0 && s.write != nil && s.lockFresh && s.callDepth == 0 && !plan.Writes && s.handler.rowLocks.Held(&s.rowOwner) < rowLockBudget {
		lo = &lockOut{Results: w, mem: fctx.Mem, buffering: true}
		s.lockReg = true
		w = lo
		defer lo.discard()
	}
	// A statement that has no writer and calls a user function may find that the function needs one (nextval, a VOLATILE
	// function that writes, called by a STABLE or IMMUTABLE one, which a plan cannot tell): it holds what it sends until it
	// is done, and then runs again on the writer (errNeedWriter) if a call asked for it (noWriter). When the output does not
	// fit statement_mem it is sent, and the call that asks after that is refused. COPY has sent CopyOutResponse already.
	var hold *lockOut
	again := false // the statement is run again on the writer: nothing that this run changed stays
	pinRead := s.pinRead
	if _, sink := w.(*copySink); plan.CallsUser && s.write == nil && s.callDepth == 0 && !sink && s.vars[txReadOnly].val != "on" {
		hold = &lockOut{Results: w, mem: fctx.Mem, buffering: true}
		s.hold, s.restart, w = hold, false, hold
		first := s.beginFirstRun()
		defer func() { s.hold = nil; hold.discard(); s.endFirstRun(first, again) }()
	}
	s.flushNotices(w) // the warnings of analysis, which come before any row
	prevRunW := s.runW
	s.runW = w
	defer func() { s.runW = prevRunW }()
	if plan.Tag != "SELECT" || plan.ModifyingCTE {
		if err := s.refuseReadOnly(plan.Tag); err != nil {
			return "", err
		}
		return s.runDML(ctx, conn, fctx, plan, params, formats, w)
	}
	if plan.RowLock != "" {
		if err := s.refuseReadOnly(plan.RowLock); err != nil {
			return "", err
		}
	}
	if s.pin != nil && conn == s.pin.Conn {
		s.pinRead = true
	}
	x := &rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, Formats: formats, Tap: tap}
	if len(plan.RowLocks) > 0 && s.write != nil {
		x.LockRow = func(refs []rewrite.RowLockRef, ids []driver.Value) error { return s.lockRow(conn, lo, refs, ids) }
	}
	tag, err := exec.Run(x, plan, w, s)
	if hold != nil {
		if s.restart {
			s.restart, again = false, true
			s.pinRead = pinRead // the statement has shown nothing from the pin: it goes on to the writer
			return "", errNeedWriter
		}
		if hold.buffering { // what the statement sent before it failed goes out before the error, as it does without the hold
			if ferr := hold.flush(); err == nil {
				err = ferr
			}
		}
	}
	if err == nil {
		err = s.takeHookErr()
	}
	if err == nil && lo != nil && lo.buffering {
		// Every row is locked and nothing has been sent: the writer is not needed any more (runWithWriter lets it go).
		s.lockDone = true
		err = lo.flush()
	}
	return tag, err
}

// flushNotices sends the warnings that analysis queued.
func (s *Session) flushNotices(w wire.Results) {
	send := s.noticeTo(w)
	for _, n := range s.notices {
		send(n)
	}
	s.notices = nil
}

// notice is what a function raises while its statement runs, a warning of pg_advisory_unlock for one: while a plan
// runs it goes to the client at once, in the order of the rows; before that, in analysis, it waits for the plan with the
// warnings of analysis.
func (s *Session) notice(e *pgerr.Error) {
	if s.replay {
		return
	}
	if s.runW != nil {
		s.noticeTo(s.runW)(e)
		return
	}
	s.notices = append(s.notices, e)
}

// refuseReadOnly is the 25006 that a read-only transaction gives to a statement of the command tag tag,
// with the text of execUtility.
func (s *Session) refuseReadOnly(tag string) error {
	if s.vars[txReadOnly].val != "on" {
		return nil
	}
	return pgerr.New(pgerr.ReadOnlySqlTransaction, "cannot execute %s in a read-only transaction", tag)
}

// dmlTag is the command tag of an INSERT, UPDATE, DELETE or MERGE statement.
func dmlTag(n nodes.Node) string {
	switch n.(type) {
	case *nodes.InsertStmt:
		return "INSERT"
	case *nodes.UpdateStmt:
		return "UPDATE"
	case *nodes.MergeStmt:
		return "MERGE"
	}
	return "DELETE"
}

// runDML runs a DML plan inside the statement savepoint: released when the statement succeeds, rolled
// back when it fails. A failed rollback leaves the statement's own error to the caller, whose fail()
// ends the transaction.
//
// When SQLite rejects a row of an INSERT, UPDATE or DELETE for a constraint, the statement is rolled back, the
// sequences go back to where they were, and the statement runs again row by row (dml.Replay) to find the error that
// PostgreSQL reports. The replay is diagnostic only (R6): it ends with another rollback to the savepoint, and the
// statement fails with the error it found, or with SQLite's own if it found none. The sequences keep what
// the replay drew, which are the values up to the failing row, as PostgreSQL leaves them. They are in Go
// only: the rollbacks undid their rows in SQLite, and abortWrite writes them again (restoreSequences).
func (s *Session) runDML(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, formats []int16, w wire.Results) (string, error) {
	if len(plan.Parts) > 0 {
		return s.runParts(ctx, conn, fctx, plan, params, formats, w)
	}
	if plan.Merge != nil {
		res, err := s.runMerge(ctx, conn, fctx, plan, params)
		if err != nil {
			return "", err
		}
		return exec.Send(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Formats: formats}, plan, res, w, s)
	}
	if plan.Driven != nil {
		res, err := s.runTriggered(ctx, conn, fctx, plan, params, 0)
		if err != nil {
			return "", err
		}
		return exec.Send(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Formats: formats}, plan, res, w, s)
	}
	if err := s.stmtSavepoint(ctx); err != nil {
		return "", err
	}
	var mark seqState
	var locks advlock.Counts
	if plan.Replay != nil {
		mark = s.seqMark()
		locks = s.locksNow()
	}
	if plan.DeferKeys {
		// There is no replay of such a statement, and the keys are tested after its last part.
		tag, err := s.runDeferred(ctx, conn, fctx, plan, params, formats, w)
		if err != nil {
			return "", err
		}
		if err := s.checkImmediate(ctx, conn, fctx); err != nil {
			return "", err
		}
		if err := s.stmtRelease(ctx); err != nil {
			return "", err
		}
		return tag, nil
	}
	tag, err := exec.Run(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, Formats: formats, KeepSpool: true}, plan, w, s)
	if err != nil {
		if he := s.takeHookErr(); he != nil {
			s.stmtRollback(ctx)
			return "", he
		}
		kept, err := exec.TakeSpool(err)
		fk, ok := replayable(err)
		if s.stmtRollback(ctx) != nil || plan.Replay == nil || !ok {
			return "", err
		}
		found := s.replayDML(ctx, conn, fctx, plan.Replay, params, mark, locks, fk, err, kept)
		if found != err || !fk || !s.deferral.Active() {
			return "", found
		}
		// The replay found no broken key that is immediate now. If SET CONSTRAINTS defers a key that SQLite tests at
		// the end of the statement, that key is the one SQLite refused, and the statement runs again with SQLite
		// deferring the keys: a probe tests the keys that are immediate now, and COMMIT those that are deferred. Else
		// the key is one that the replay cannot follow to (a cascade), and SQLite's error stands.
		due, derr := s.deferImmediate(ctx, conn, fctx)
		if derr != nil || !due {
			return "", found
		}
		if tag, err = s.rerunDeferred(ctx, conn, fctx, plan, params, formats, w, mark, locks); err != nil {
			return "", err
		}
	}
	if err := s.checkImmediate(ctx, conn, fctx); err != nil {
		return "", err
	}
	if err := s.stmtRelease(ctx); err != nil {
		return "", err
	}
	return tag, nil
}

// locksNow copies the advisory locks of the session, for the replay of the statement that is about to run: a copy of
// the copy if this is itself a replay, which is what the rows of a COPY batch that is diagnosed see.
func (s *Session) locksNow() advlock.Counts {
	if s.replay {
		return s.replayAt.Clone()
	}
	return s.handler.locks.Counts(&s.advisory)
}

// replayable says that err is a constraint error that the replay of a statement can find a better message for, and
// whether it is a foreign key that SQLite found at the end of the statement (fk), which the replay checks for itself
// once it has applied every row.
func replayable(err error) (fk, ok bool) {
	var ce *sqlitex.ConstraintError
	if !errors.As(err, &ce) {
		return false, false
	}
	return ce.Code == sqlitex.CodeForeignKey, true
}

// remakeSpool makes the Spool table of a failed statement, and the tables of its user functions, again, from the rows that
// they had, for its replay: the statement's rollback took them away. The replay's savepoint takes them away again.
func (s *Session) remakeSpool(ctx context.Context, conn *sqlitex.Conn, kept *exec.SpoolRows) error {
	for _, t := range kept.Tables {
		cols := make([]string, t.NCols)
		marks := make([]string, t.NCols)
		for i := range cols {
			cols[i], marks[i] = "c"+strconv.Itoa(i+1), "?"
		}
		if _, err := conn.Exec(ctx, "CREATE TEMP TABLE "+t.Name+" ("+strings.Join(cols, ", ")+")"); err != nil {
			return err
		}
		insert := "INSERT INTO temp." + t.Name + " VALUES (" + strings.Join(marks, ", ") + ")"
		for _, row := range t.Rows {
			args := make([]driver.Value, len(row))
			for i, v := range row {
				args[i] = v
			}
			if _, err := conn.Exec(ctx, insert, args...); err != nil {
				return err
			}
		}
	}
	return nil
}

// replayDML runs the replay of an INSERT, UPDATE or DELETE that failed with err, in a savepoint of its own that it
// always rolls back, and returns the error it found, or err. fk is replayable's. locks are the advisory locks of the
// session when the statement began.
func (s *Session) replayDML(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, r *rewrite.Replay, params []pgtypes.Datum, mark seqState, locks advlock.Counts, fk bool, err error, kept *exec.SpoolRows) error {
	if s.stmtSavepoint(ctx) != nil {
		return err
	}
	s.seqRestore(mark)
	if kept != nil && s.remakeSpool(ctx, conn, kept) != nil {
		s.stmtRollback(ctx)
		return err
	}
	// The statement has run once, and its advisory locks and warnings stay as that run left them: PostgreSQL
	// runs it once. The lock functions answer from a copy of the locks that the run began with.
	prev, prevAt := s.replay, s.replayAt // a COPY that diagnoses a batch is a replay too
	s.replay, s.replayAt = true, locks
	_, path, _ := s.livePath(ctx, s.ctx.Snapshot) // a path that cannot be read is the default one
	found := dml.Replay(ctx, &dml.Ctx{Conn: conn, Cat: s.ctx.Snapshot, Env: fctx.Env, Mem: fctx.Mem, Defer: s.deferral, Path: path, TempDepth: s.callDepth}, fctx, r, fk, params)
	s.replay, s.replayAt = prev, prevAt
	s.stmtRollback(ctx)
	if found != nil {
		return found
	}
	return err
}

// afterBegin, if set, is called by tests once a read transaction has read the catalog version.
var afterBegin func(conn *sqlitex.Conn)

// newAnalyzer returns the analyzer of a statement over snap and path, and the function context that
// the run of the statement shares with it. A function with constant arguments runs while the statement is analyzed,
// before the connection watches ctx (Run then replaces Cancel with the connection's own check), so Cancel reads ctx.
func (s *Session) newAnalyzer(ctx context.Context, snap *catalog.Snapshot, path *catalog.SearchPath, env *pgtypes.Env) (*analyze.Analyzer, *pgfunc.Ctx) {
	mem := s.stmtMem
	if mem == nil {
		mem = pgfunc.NewAccountant(s.intVal(index("pqlite.statement_mem")) << 10)
	}
	fctx := &pgfunc.Ctx{
		Env: env, Session: s, Mem: mem,
		Sink: s.notice, User: s.callUserFunc, UserSet: s.callUserSet,
		Cancel: func() error {
			if ctx == nil || ctx.Err() == nil {
				return nil
			}
			if pe, ok := context.Cause(ctx).(*pgerr.Error); ok {
				return pe
			}
			return sqlitex.MapError(ctx.Err())
		},
	}
	return &analyze.Analyzer{Cat: snap, Path: path, Env: env, Call: fctx.Call, Database: s.database, Notice: s.notice}, fctx
}

// livePath is the search_path setting as it is now, split into names and resolved on snap, as
// fetch_search_path (namespace.c:4843) reads it: not the path a statement started with, so a
// set_config earlier in the statement shows (R30).
func (s *Session) livePath(ctx context.Context, snap *catalog.Snapshot) ([]string, *catalog.SearchPath, error) {
	names, _ := analyze.SplitIdentifierString(s.vars[searchPath].val, ',')
	tempNS, err := s.tempNamespace(ctx, snap)
	if err != nil {
		return nil, nil, err
	}
	path, err := snap.ResolveSearchPath(ctx, names, s.user, tempNS)
	return names, path, err
}

// pathKey writes the search path as the plan cache key holds it: the OIDs of its schemas in order,
// the one that creates objects, and the session's temp schema: its own temp tables are not refused, so a
// plan made for the session that owns a schema must not serve another that lists it in its path.
func pathKey(schemas []uint32, creation, temp uint32) string {
	var b strings.Builder
	for _, oid := range schemas {
		b.WriteString(strconv.FormatUint(uint64(oid), 10))
		b.WriteByte(',')
	}
	b.WriteByte(';')
	b.WriteString(strconv.FormatUint(uint64(creation), 10))
	b.WriteByte(';')
	b.WriteString(strconv.FormatUint(uint64(temp), 10))
	return b.String()
}

// env returns the settings that folding and the output functions read, and the text of them that
// is part of the plan cache key (D10).
func (s *Session) env() (*pgtypes.Env, string) {
	v := func(i int) string { return s.vars[i].val }
	e := &pgtypes.Env{
		DateStyle: v(dateStyle), IntervalStyle: v(intervalStyle), Zone: s.zone(v(timeZone)), Clock: &s.clock,
		Abbrevs:          v(tzAbbrevs),
		ExtraFloatDigits: int(s.intVal(extraFloatDigits)), ByteaOutput: v(byteaOutput), Enums: enumSource{s},
	}
	return e, fmt.Sprintf("%s|%s|%s|%s|%d|%s", e.DateStyle, e.IntervalStyle, v(timeZone), e.Abbrevs, e.ExtraFloatDigits, e.ByteaOutput)
}

// zone is the zone of a TimeZone setting, as check_timezone (variable.c:261) finds it: in the time
// zone database, or an offset or POSIX zone. checkTimeZone accepts only what LookupZone finds, so the
// UTC fallback is never taken for a stored setting.
func (s *Session) zone(name string) *pgdt.Zone {
	if s.tzName != name || s.tz == nil {
		z, ok := pgdt.LookupZone(name)
		if !ok {
			z = pgdt.UTC
		}
		s.tzName, s.tz = name, z
	}
	return s.tz
}

// User, Database and CurrentSchema implement pgfunc.SessionInfo. CurrentSchema is the schema that
// creates objects, fetch_search_path(false) (namespace.c:4843) as current_schema returns it
// (name.c:279), for the search_path the setting has when the function runs, so a set_config earlier
// in the same statement shows. The result is kept for that search_path text until the next
// statement, which may see another catalog. A catalog read that fails is the error.
func (s *Session) User() string     { return s.user }
func (s *Session) Database() string { return s.database }
func (s *Session) CurrentSchema() (string, bool, error) {
	val := s.vars[searchPath].val
	if s.schemaValid && s.schemaPath == val {
		return s.schema, s.hasSchema, nil
	}
	if s.analyzer == nil {
		return "", false, nil
	}
	names, _ := analyze.SplitIdentifierString(val, ',')
	tempNS, err := s.tempNamespace(s.stmtCtx, s.analyzer.Cat)
	if err != nil {
		return "", false, err
	}
	path, err := s.analyzer.Cat.ResolveSearchPath(s.stmtCtx, names, s.user, tempNS)
	if err != nil {
		return "", false, err
	}
	name, found := "", false
	if path.Creation != 0 {
		ns, err := s.analyzer.Cat.Namespace(s.stmtCtx, path.Creation)
		if err != nil {
			return "", false, err
		}
		if ns != nil {
			name, found = ns.Name, true
		}
	}
	s.schemaPath, s.schema, s.hasSchema, s.schemaValid = val, name, found, true
	return name, found, nil
}

// CurrentSchemas implements pgfunc.SessionInfo with current_schemas (name.c:294) over fetch_search_path
// (namespace.c:4843): the search path as it is now, with the implicit schemas (the session's temp schema
// and pg_catalog) if asked, or else from the schema that creates objects on.
func (s *Session) CurrentSchemas(includeImplicit bool) ([]string, error) {
	if s.analyzer == nil {
		return nil, nil
	}
	_, path, err := s.livePath(s.stmtCtx, s.analyzer.Cat)
	if err != nil {
		return nil, err
	}
	schemas := path.Schemas
	if !includeImplicit {
		i := slices.Index(schemas, path.Creation)
		if i < 0 {
			i = len(schemas)
		}
		schemas = schemas[i:]
	}
	var names []string
	for _, oid := range schemas {
		ns, err := s.analyzer.Cat.Namespace(s.stmtCtx, oid)
		if err != nil {
			return nil, err
		}
		if ns != nil { // a schema dropped since the path was resolved
			names = append(names, ns.Name)
		}
	}
	return names, nil
}

// RegName implements exec.Namer for regtype, regproc, regprocedure, regclass, regnamespace and regrole. regtypeout (regproc.c:1247) prints
// format_type_be; regprocout (regproc.c:136) prints the function's name, qualified by its schema
// when regprocin would not find this function alone by that name; regclassout (regproc.c:943) does
// the same for a relation. All read the search path the setting has now, as fetch_search_path does
// (R30), and print the number of an object that does not exist. The other reg* types print their
// numbers until a golden needs their names.
func (s *Session) RegName(ctx context.Context, regType, oid uint32) (string, bool, error) {
	if oid == 0 || s.analyzer == nil {
		return "", false, nil
	}
	switch regType {
	case pgoid.REGTYPEOID:
		t, err := s.analyzer.Cat.Type(ctx, oid)
		if err != nil || t == nil {
			return "", false, err
		}
		a := *s.analyzer // format_type_be qualifies a name that the search path does not show
		if _, a.Path, err = s.livePath(ctx, a.Cat); err != nil {
			return "", false, err
		}
		var name string
		name, err = a.FormatType(ctx, oid)
		return name, err == nil, err
	case pgoid.REGPROCOID:
		return s.procName(ctx, oid)
	case pgoid.REGCLASSOID:
		return s.className(ctx, oid)
	case pgoid.REGPROCEDUREOID:
		return s.procedureName(ctx, oid)
	case pgoid.REGNAMESPACEOID: // regnamespaceout, regproc.c:1676
		ns, err := s.analyzer.Cat.Namespace(ctx, oid)
		if err != nil || ns == nil {
			return "", false, err
		}
		return quoteIdentifier(ns.Name), true, nil
	case pgoid.REGROLEOID: // regroleout, regproc.c:1544
		name, found, err := s.analyzer.Cat.RoleName(ctx, oid)
		if err != nil || !found {
			return "", false, err
		}
		return quoteIdentifier(name), true, nil
	}
	return "", false, nil
}

// procedureName is format_procedure (regproc.c:316) for regprocedureout: the name and the argument types,
// qualified by its schema unless FunctionIsVisible (namespace.c:1954) finds this function.
func (s *Session) procedureName(ctx context.Context, oid uint32) (string, bool, error) {
	cat := s.analyzer.Cat
	p, err := cat.Proc(ctx, oid)
	if err != nil || p == nil {
		return "", false, err
	}
	a := *s.analyzer
	var path *catalog.SearchPath
	if _, path, err = s.livePath(ctx, cat); err != nil {
		return "", false, err
	}
	a.Path = path
	cands, err := cat.FuncCandidates(ctx, path, "", p.Name)
	if err != nil {
		return "", false, err
	}
	name := quoteIdentifier(p.Name)
	if !slices.ContainsFunc(catalog.DistinctProcs(cands), func(c *catalog.Proc) bool { return c.OID == oid }) {
		ns, err := cat.Namespace(ctx, p.Namespace)
		if err != nil || ns == nil {
			return "", false, err
		}
		name = quoteIdentifier(ns.Name) + "." + name
	}
	name += "("
	for i, t := range p.ArgTypes {
		if i > 0 {
			name += ","
		}
		tn, err := a.FormatType(ctx, t)
		if err != nil {
			return "", false, err
		}
		name += tn
	}
	return name + ")", true, nil
}

// FormatType implements pgfunc.SessionInfo for format_type (format_type.c:60): format_type_extended
// with FORMAT_TYPE_ALLOW_INVALID (format_type.c:112), and the typmod only if given, on the search
// path the setting has now.
func (s *Session) FormatType(oid uint32, typmod int32, typmodGiven bool) (string, error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return "", pgerr.New(pgerr.InternalError, "format_type ran outside a query")
	}
	if oid == 0 {
		return "-", nil
	}
	t, err := s.analyzer.Cat.Type(s.stmtCtx, oid)
	if err != nil {
		return "", err
	}
	if t == nil {
		return "???", nil
	}
	a := *s.analyzer
	if _, a.Path, err = s.livePath(s.stmtCtx, a.Cat); err != nil {
		return "", err
	}
	if typmodGiven {
		return a.FormatTypeWithTypmod(s.stmtCtx, oid, typmod)
	}
	return a.FormatType(s.stmtCtx, oid)
}

// className is regclassout: the name, qualified by its schema if the search path would not find
// the relation by that name alone (RelationIsVisible, namespace.c:925).
func (s *Session) className(ctx context.Context, oid uint32) (string, bool, error) {
	cat := s.analyzer.Cat
	cl, err := cat.Class(ctx, oid)
	if err != nil || cl == nil {
		return "", false, err
	}
	_, path, err := s.livePath(ctx, cat)
	if err != nil {
		return "", false, err
	}
	visible, err := cat.RelationID(ctx, path, "", cl.Name)
	if err != nil {
		return "", false, err
	}
	if visible == oid {
		return quoteIdentifier(cl.Name), true, nil
	}
	ns, err := cat.Namespace(ctx, cl.Namespace)
	if err != nil || ns == nil {
		return "", false, err
	}
	return quoteIdentifier(ns.Name) + "." + quoteIdentifier(cl.Name), true, nil
}

// procName is the name regprocout prints. FuncnameGetCandidates with nargs -1 (namespace.c:1192)
// lists the functions of that name on the search path, a function hidden by one with the same
// argument types earlier in the path left out. The path is the one the search_path setting has now,
// as fetch_search_path reads it, not the one the statement started with.
func (s *Session) procName(ctx context.Context, oid uint32) (string, bool, error) {
	cat := s.analyzer.Cat
	p, err := cat.Proc(ctx, oid)
	if err != nil || p == nil {
		return "", false, err
	}
	_, path, err := s.livePath(ctx, cat)
	if err != nil {
		return "", false, err
	}
	cands, err := cat.FuncCandidates(ctx, path, "", p.Name)
	if err != nil {
		return "", false, err
	}
	visible := catalog.DistinctProcs(cands)
	if len(visible) == 1 && visible[0].OID == oid {
		return quoteIdentifier(p.Name), true, nil
	}
	ns, err := cat.Namespace(ctx, p.Namespace)
	if err != nil || ns == nil {
		return "", false, err
	}
	return quoteIdentifier(ns.Name) + "." + quoteIdentifier(p.Name), true, nil
}
