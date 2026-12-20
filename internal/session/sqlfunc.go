package session

import (
	"context"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// maxFuncCallDepth is the maximum nested user-defined function call depth (SQLSTATE 54001). PostgreSQL limits the
// depth by max_stack_depth, which a PL/pgSQL function of a few lines reaches at about 800 calls.
const maxFuncCallDepth = 1000

// errNoWriter is the refusal of a write in a function that a statement calls without the writer: the statement took no
// writer because the function that it calls is STABLE or IMMUTABLE, which may still call nextval or a function that writes.
// It is raised only when the statement could not run again on the writer, because it had sent output (noWriter).
func errNoWriter() *pgerr.Error {
	e := pgerr.New(pgerr.FeatureNotSupported, "nextval or a VOLATILE function that writes cannot run in a STABLE or IMMUTABLE function here: the statement holds no writer")
	e.Hint = "Declare the function that the statement calls VOLATILE, or run the statement in a transaction that has written."
	return e
}

// noWriter is the error of a write that a function makes where the statement holds no writer. If the statement still holds
// what it sent (s.hold), the call fails with NeedWriter and runPlan runs the statement again on the writer, what the
// function does with the error notwithstanding; else the call is refused (errNoWriter).
func (s *Session) noWriter() error {
	e := errNoWriter()
	if s.hold != nil && s.hold.buffering {
		s.restart = true
		e.Code = pgerr.NeedWriter
	}
	return e
}

// firstRun is what a statement that may run again on the writer (runPlan, hold) notes when it begins, to undo what its
// first run changed if it does: the nest level of the settings, the advisory locks and the transaction level ones, and
// the notifications and the LISTEN actions that the transaction has queued.
type firstRun struct {
	level int
	locks advlock.Counts
	xact  int
	notes int
	acts  int
}

// beginFirstRun opens a nest level of the settings, as a call of a function with a SET clause does.
func (s *Session) beginFirstRun() firstRun {
	s.fnLevels++
	return firstRun{level: len(s.frames) + s.fnLevels + 1, locks: s.handler.locks.Counts(&s.advisory), xact: len(s.xactLocks), notes: len(s.notify.notes), acts: len(s.notify.acts)}
}

// endFirstRun ends that nest level. If the statement runs again, the settings that a function changed with set_config or
// SET go back to what they were, and so do the advisory locks: the ones that the run took are given up, the ones it gave
// up taken again (a lock that another session took in between is lost), and the notifications and LISTEN actions that the
// run queued are forgotten; else the settings stay as they are.
func (s *Session) endFirstRun(f firstRun, again bool) {
	s.endSub(!again, f.level)
	s.fnLevels--
	s.schemaValid = false
	if !again {
		return
	}
	s.releaseXactLocks(f.xact)
	s.rewindNotify(f.notes, f.acts)
	now, locks := s.handler.locks.Counts(&s.advisory), &s.handler.locks
	for k := range f.locks {
		if _, ok := now[k]; !ok {
			now[k] = [2][2]int{}
		}
	}
	for k, n := range now {
		for m := range n {
			for have, want := n[m][advlock.Session], f.locks[k][m][advlock.Session]; have != want; {
				if have > want {
					locks.Release(&s.advisory, k, advlock.Mode(m), advlock.Session)
					have--
				} else if got, _ := locks.Acquire(&s.advisory, k, advlock.Mode(m), advlock.Session, advlock.Wait{}); got {
					have++
				} else {
					break
				}
			}
		}
	}
}

// callUserFunc implements pgfunc.Ctx.User for user-defined LANGUAGE sql scalar functions.
func (s *Session) callUserFunc(oid uint32, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return s.callUser(oid, args, nil)
}

// callUserSet implements pgfunc.Ctx.UserSet: the function is a row source whose rows go to row.
func (s *Session) callUserSet(oid uint32, args []pgtypes.Datum, row func([]pgtypes.Datum) error) (bool, error) {
	before := s.nestedWrites
	_, err := s.callUser(oid, args, row)
	return s.nestedWrites != before, err
}

// callUser calls the function oid. With emit, the function is a row source: it gives its rows to emit and returns nil.
func (s *Session) callUser(oid uint32, args []pgtypes.Datum, emit func([]pgtypes.Datum) error) (pgtypes.Datum, error) {
	if s.callDepth >= maxFuncCallDepth {
		e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
		e.Hint = pgerr.StackDepthHint
		return nil, e
	}
	s.callDepth++
	defer func() { s.callDepth-- }()

	ctx := s.stmtCtx
	if ctx == nil {
		ctx = context.Background()
	}
	conn := s.stmtConn
	if conn == nil || s.analyzer == nil || s.analyzer.Cat == nil {
		return nil, pgerr.New(pgerr.InternalError, "no active statement context for user function %d", oid)
	}
	snap := s.analyzer.Cat

	proc, err := snap.Proc(ctx, oid)
	if err != nil {
		return nil, err
	}
	if proc == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", oid)
	}
	isPL, err := s.isPL(ctx, snap, proc.Lang)
	if err != nil {
		return nil, err
	}
	if proc.Lang != pgoid.SQLlanguageId && !isPL {
		return nil, pgerr.Unsupported("function with OID %d", oid)
	}

	if proc.Strict {
		for _, a := range args {
			if a == nil {
				if emit == nil || proc.RetSet {
					return nil, nil
				}
				return nil, emit(make([]pgtypes.Datum, max(1, len(proc.ArgModes)-strings.Count(string(proc.ArgModes), "i"))))
			}
		}
	}

	// A non-volatile function's own statements are read-only; a volatile function that it calls is not (CommandIsReadOnly).
	prevNonVol := s.nonVolatile
	s.nonVolatile = proc.Volatile != 'v'
	defer func() { s.nonVolatile = prevNonVol }()

	// Apply any function-level SET search_path from proconfig in a GUC nest level of its own, which ends with the
	// call (fmgr_security_definer, fmgr.c:700-760): what SET LOCAL or set_config does inside the call is undone
	// with it, what a plain SET does stays.
	hasCustomPath := false
	for _, entry := range proc.Config {
		if val, ok := strings.CutPrefix(entry, "search_path="); ok {
			if !hasCustomPath {
				s.fnLevels++
				hasCustomPath = true
				defer func() {
					s.endSub(true, len(s.frames)+s.fnLevels+1)
					s.fnLevels--
					s.schemaValid = false
				}()
			}
			v := &s.vars[searchPath]
			s.push(v, true)
			v.stack.state = stSave
			v.val, v.touched = val, true
			s.schemaValid = false
		}
	}

	if isPL {
		return s.callPL(ctx, conn, snap, proc, args, emit)
	}
	stmts, err := parser.Parse(proc.Src)
	if err != nil {
		return nil, attachFuncExecContext(parserErrorToPg(err), proc.Name, 1, proc.Src)
	}
	if len(stmts) == 0 {
		if proc.RetType == pgoid.VOIDOID {
			return "", nil
		}
		retName, ferr := s.analyzer.FormatType(ctx, proc.RetType)
		if ferr != nil {
			return nil, ferr
		}
		e := pgerr.New(pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return %s", retName)
		e.Detail = "Function's final statement must be SELECT or INSERT/UPDATE/DELETE/MERGE RETURNING."
		return nil, attachFuncExecContext(e, proc.Name, 1, "")
	}

	_, path, err := s.livePath(ctx, snap)
	if err != nil {
		return nil, err
	}
	env, _ := s.env()
	a, fctx := s.newAnalyzer(ctx, snap, path, env)
	a.ParamTypes = proc.ArgTypes
	a.VarParams = false
	a.ColumnRefHook = analyze.SQLFuncParamHook(ctx, snap, proc.Name, proc.ArgNames, proc.ArgTypes)

	prevA, prevCtx, prevNotices := s.analyzer, s.stmtCtx, s.notices
	s.analyzer, s.stmtCtx, s.notices, s.schemaValid = a, ctx, nil, false
	defer func() {
		s.analyzer, s.stmtCtx, s.notices, s.schemaValid = prevA, prevCtx, prevNotices, false
	}()

	var lastRow []pgtypes.Datum
	var lastRows [][]pgtypes.Datum
	for i, st := range stmts {
		stmtNum := i + 1
		isLast := i == len(stmts)-1

		switch n := st.Node.(type) {
		case *nodes.SelectStmt:
			if n.IntoClause != nil {
				return nil, attachFuncExecContext(pgerr.New(pgerr.FeatureNotSupported, "SELECT ... INTO is not supported in SQL functions yet"), proc.Name, stmtNum, "")
			}
		case *nodes.InsertStmt, *nodes.UpdateStmt, *nodes.DeleteStmt, *nodes.MergeStmt:
		default:
			return nil, attachFuncExecContext(pgerr.UnsupportedPlural("utility statements in SQL functions"), proc.Name, stmtNum, "")
		}

		q, err := a.AnalyzeSQLFuncStmt(ctx, proc.Src, st.Node, proc.RetType, isLast)
		if err != nil {
			return nil, attachFuncExecContext(err, proc.Name, stmtNum, proc.Src)
		}

		isWriteStmt := q.CommandType != analyze.CmdSelect || q.HasModifyingCTE
		if isWriteStmt {
			tag := "SELECT"
			if q.CommandType != analyze.CmdSelect {
				tag = dmlTag(st.Node)
			}
			if s.nonVolatile {
				return nil, attachFuncExecContext(pgerr.New(pgerr.FeatureNotSupported, "%s is not allowed in a non-volatile function", tag), proc.Name, stmtNum, "")
			}
			if err := s.refuseReadOnly(tag); err != nil {
				return nil, attachFuncExecContext(err, proc.Name, stmtNum, "")
			}
		}

		if err := a.FoldQuery(ctx, q); err != nil {
			return nil, attachFuncExecContext(err, proc.Name, stmtNum, "")
		}
		plan, err := (&rewrite.Rewriter{Cat: snap, Fold: a.Fold, ParamsAreValues: true, ConflictTargets: func(ctx context.Context, ix *catalog.Index, tbl *catalog.Class) ([][]string, string, error) {
			return ddl.PhysConflictTargets(ctx, snap, ix, tbl)
		}, Scratch: func(ctx context.Context, relid uint32, name string) (string, error) {
			return ddl.ScratchDDL(ctx, snap, relid, name)
		}, ScratchIndexes: func(ctx context.Context, relid uint32, name string) ([]string, error) {
			return ddl.ScratchIndexDDL(ctx, snap, relid, name)
		}, TempDepth: s.callDepth}).Query(ctx, q)
		if err != nil {
			return nil, attachFuncExecContext(err, proc.Name, stmtNum, "")
		}

		if plan.Writes && s.write == nil && s.vars[txReadOnly].val != "on" { // a read-only transaction has no writer: what writes in it is refused where it writes
			return nil, attachFuncExecContext(s.noWriter(), proc.Name, stmtNum, "")
		}

		limit := 1
		if emit != nil && proc.RetSet && isLast {
			limit = 0
		}
		res, err := s.runNestedPlan(ctx, conn, fctx, plan, args, limit, false)
		if err != nil {
			err = mapNestedSQLiteErr(err, "SQL function", proc.Name)
			return nil, attachFuncExecContext(err, proc.Name, stmtNum, "")
		}
		if isLast {
			lastRow, lastRows = res.First(), res.Rows
		}
	}

	if emit != nil {
		if proc.RetSet {
			var held int64
			for _, r := range lastRows {
				held += rowBytes(r)
			}
			if err := fctx.Mem.Reserve(held); err != nil {
				return nil, err
			}
			defer fctx.Mem.Release(held)
			for _, r := range lastRows {
				if err := emit(r); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}
		if len(lastRow) == 0 || proc.RetType == pgoid.VOIDOID {
			lastRow = []pgtypes.Datum{nil}
		}
		return nil, emit(lastRow)
	}
	if proc.RetType == pgoid.VOIDOID {
		return "", nil
	}
	if len(lastRow) == 0 {
		return nil, nil
	}
	return lastRow[0], nil
}

// runNestedPlan executes a compiled plan inside a function call, reusing conn and wrapping DML statements in a
// nested savepoint with diagnostic replay on constraint failure. It keeps the first limit rows of the result (all of
// them for 0); early stops the reading of a SELECT once it has them.
func (s *Session) runNestedPlan(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int, early bool) (exec.Result, error) {
	if plan.Tag == "SELECT" && !plan.ModifyingCTE {
		if s.pin != nil && conn == s.pin.Conn {
			s.pinRead = true
		}
		return exec.Collect(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, Early: early}, plan, limit)
	}
	s.nestedWrites++
	if len(plan.Parts) > 0 {
		return s.runNestedParts(ctx, conn, fctx, plan, params, limit)
	}
	if plan.Merge != nil {
		return s.runMerge(ctx, conn, fctx, plan, params)
	}
	if plan.Driven != nil {
		return s.runTriggered(ctx, conn, fctx, plan, params, limit)
	}
	return s.runNestedPlain(ctx, conn, fctx, plan, params, limit, early)
}

// runNestedPlain is runNestedPlan for a statement that has no trigger to fire, or whose triggers the caller fires.
func (s *Session) runNestedPlain(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int, early bool) (exec.Result, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return exec.Result{}, err
	}
	var mark seqState
	var locks advlock.Counts
	if plan.Replay != nil {
		mark = s.seqMark()
		locks = s.locksNow()
	}
	if plan.DeferKeys {
		res, err := s.runDeferredRow(ctx, conn, fctx, plan, params, limit)
		if err != nil {
			return exec.Result{}, err
		}
		if err := s.checkImmediate(ctx, conn, fctx); err != nil {
			_ = s.stmtRollback(ctx)
			return exec.Result{}, err
		}
		if err := s.stmtRelease(ctx); err != nil {
			return exec.Result{}, err
		}
		return res, nil
	}
	res, err := exec.Collect(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, KeepSpool: true, Account: plan.Driven != nil}, plan, limit)
	if err != nil {
		if he := s.takeHookErr(); he != nil {
			_ = s.stmtRollback(ctx)
			return exec.Result{}, he
		}
		kept, err := exec.TakeSpool(err)
		fk, ok := replayable(err)
		if s.stmtRollback(ctx) != nil || plan.Replay == nil || !ok {
			return exec.Result{}, err
		}
		found := s.replayDML(ctx, conn, fctx, plan.Replay, params, mark, locks, fk, err, kept)
		if found != err || !fk || !s.deferral.Active() {
			return exec.Result{}, found
		}
		due, derr := s.deferImmediate(ctx, conn, fctx)
		if derr != nil || !due {
			return exec.Result{}, found
		}
		if res, err = s.rerunDeferredRow(ctx, conn, fctx, plan, params, limit, mark, locks); err != nil {
			return exec.Result{}, err
		}
	}
	if err := s.checkImmediate(ctx, conn, fctx); err != nil {
		_ = s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	if err := s.stmtRelease(ctx); err != nil {
		return exec.Result{}, err
	}
	return res, nil
}

// mapNestedSQLiteErr translates SQLite's "SQL statements in progress" (and same-connection table
// lock when a nested DML runs inside an outer DML) into 0A000 naming the function; kind is "SQL function" or
// "PL/pgSQL function" (plan A6).
func mapNestedSQLiteErr(err error, kind, funcName string) error {
	pe, ok := err.(*pgerr.Error)
	if !ok {
		return err
	}
	if strings.Contains(pe.Message, "SQL statements in progress") || pe.Code == pgerr.ObjectInUse {
		return pgerr.New(pgerr.FeatureNotSupported, `%s "%s" cannot execute DML while an outer statement is in progress`, kind, funcName)
	}
	return err
}

// parserErrorToPg converts a *parser.Error into a *pgerr.Error.
func parserErrorToPg(err error) error {
	if pe, ok := err.(*parser.Error); ok {
		return &pgerr.Error{Severity: "ERROR", Code: pe.Code, Message: pe.Message, Position: pe.Pos}
	}
	return err
}

// attachFuncExecContext appends PostgreSQL's sql_exec_error_callback CONTEXT line
// (`SQL function "<name>" statement <N>`) to a *pgerr.Error, and sets InternalQuery/InternalPosition
// when src is non-empty (parse/analysis errors).
func attachFuncExecContext(err error, funcName string, stmtNum int, src string) error {
	pe, ok := err.(*pgerr.Error)
	if !ok {
		return err
	}
	if src != "" && pe.InternalQuery == "" {
		if pe.Position > 0 {
			pe.InternalPosition = pe.Position
			pe.Position = 0
		}
		pe.InternalQuery = src
	}
	ctx := `SQL function "` + funcName + `" statement ` + itoa(stmtNum)
	if pe.Where != "" {
		pe.Where += "\n" + ctx
	} else {
		pe.Where = ctx
	}
	return pe
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
