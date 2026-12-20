package session

import (
	"context"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plexec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// runTriggered runs an INSERT, UPDATE or DELETE whose table has triggers that fire for it (Plan.Driven) inside the
// statement's savepoint, and returns the rows that it returned (the first limit of them, all if limit is 0): the statement
// triggers around it, and for a row trigger the rows one at a time (dml.Driven). The caller sends the rows, which
// PostgreSQL holds until the AFTER triggers have run.
func (s *Session) runTriggered(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int) (exec.Result, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return exec.Result{}, err
	}
	res, err := s.fireAround(ctx, conn, fctx, plan, params, limit)
	if err != nil {
		err = s.lockWins(err)
		_ = s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	if plan.Driven.Row {
		if err := s.checkImmediate(ctx, conn, fctx); err != nil {
			_ = s.stmtRollback(ctx)
			return exec.Result{}, err
		}
	}
	if err := s.stmtRelease(ctx); err != nil {
		return exec.Result{}, err
	}
	return res, nil
}

// fireAround is runTriggered inside the savepoint.
func (s *Session) fireAround(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int) (exec.Result, error) {
	t, err := s.planTriggers(ctx, conn, fctx, plan, plan.Driven.Row)
	if err != nil {
		return exec.Result{}, err
	}
	var res exec.Result
	if !plan.Driven.Row {
		// The statement triggers of an upsert: BEFORE INSERT, BEFORE UPDATE, the rows, AFTER UPDATE, AFTER INSERT.
		if err := t.BeforeStatement(ctx); err != nil {
			return exec.Result{}, err
		}
		if t.up != nil {
			if err := t.up.BeforeStatement(ctx); err != nil {
				return exec.Result{}, err
			}
		}
		if res, err = s.runNestedPlain(ctx, conn, fctx, plan, params, limit, false); err != nil {
			return exec.Result{}, err
		}
		if t.up != nil {
			if err := t.up.AfterStatement(ctx); err != nil {
				return exec.Result{}, err
			}
		}
		return res, t.AfterStatement(ctx)
	}
	if err := t.deferKeys(ctx); err != nil {
		return exec.Result{}, err
	}
	defer t.releaseKeys(ctx)
	if res, err = dml.Driven(ctx, t.rc, fctx, plan, params, t); err != nil {
		return exec.Result{}, err
	}
	if limit > 0 && len(res.Rows) > limit {
		res.Rows = res.Rows[:limit]
	}
	return res, nil
}

// planTriggers are the triggers that fire for the INSERT, UPDATE or DELETE of plan, which has a Driven; with those of the
// UPDATE of an ON CONFLICT DO UPDATE in t.up, whose UPDATE OF triggers are those that name a column of its SET list.
func (s *Session) planTriggers(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, row bool) (*trigRun, error) {
	tgop, op := triggerOp(plan.Tag)
	var set []int16
	if plan.Replay != nil {
		set = plan.Replay.Set
	}
	t, err := s.newTrigRun(ctx, conn, fctx, plan.Driven.Rel, tgop, op, set, row)
	if err != nil {
		return nil, err
	}
	t.partUpdate = tgop == catalog.TriggerTypeUpdate && t.rel.IsPartition
	if plan.Driven.Upsert {
		if t.up, err = s.newTrigRun(ctx, conn, fctx, plan.Driven.Rel, catalog.TriggerTypeUpdate, "UPDATE", set, row); err != nil {
			return nil, err
		}
		t.up.upsert = true
	}
	return t, nil
}

// deferKeys puts the foreign keys off for the loop of the rows when no code of a trigger runs between them. With BEFORE
// ROW triggers each write puts them off for itself (Write), as the code of a trigger tests its own statements at their end.
func (t *trigRun) deferKeys(ctx context.Context) error {
	if !t.hasFK || t.BeforeRows() || (t.up != nil && t.up.BeforeRows()) || slices.ContainsFunc(t.peers, (*trigRun).BeforeRows) {
		return nil
	}
	if err := t.conn.DeferForeignKeys(ctx, true); err != nil {
		return err
	}
	t.deferred = true
	return nil
}

// releaseKeys stops putting the keys off, if Written has not.
func (t *trigRun) releaseKeys(ctx context.Context) {
	if t.deferred {
		t.conn.DeferForeignKeys(context.WithoutCancel(ctx), false)
	}
}

// trigRun is the triggers that fire for one statement (dml.Triggers): the live columns of the table, the triggers by
// when and level, in the order of their names, and what a call needs.
type trigRun struct {
	s     *Session
	conn  *sqlitex.Conn
	fctx  *pgfunc.Ctx
	snap  *catalog.Snapshot
	rc    *dml.Ctx
	rel   *catalog.Class
	op    string
	set   []int16 // the attnums that the SET list of an UPDATE assigns
	width int     // the highest attnum of the table
	attrs []*catalog.Attribute
	cols  []plexec.Col
	// beforeStmt, afterStmt, beforeRow and afterRow are the triggers that fire, by name.
	beforeStmt, afterStmt, beforeRow, afterRow []*firing
	// hasFK is that the table has a foreign key or is referenced; deferred that the keys are put off for the whole loop;
	// pending that a write left a violation that Written tests.
	hasFK, deferred, pending bool
	// up is the triggers of the UPDATE of an ON CONFLICT DO UPDATE, nil for any other statement.
	up *trigRun
	// parts are the partitions whose row triggers fire for the rows of a partitioned table, with moves that an UPDATE that
	// assigns the partition key may make (trigger_part.go).
	parts []*leaf
	moves bool
	// deleted is that the last BeforeRow skipped a row that an UPDATE moved, which is deleted (Deleted).
	deleted bool
	// upsert is that this is the UPDATE of an ON CONFLICT DO UPDATE.
	upsert bool
	// partUpdate is that this is the UPDATE of a partition, also that of a MERGE into it, whose row must still be in the
	// partition after the BEFORE triggers (ExecPartitionCheck).
	partUpdate bool
	// plan is the MERGE that this trigRun is the owner of the keys for, whose triggers are those of peers, one for each
	// kind of action; the keys are put off for the rows unless the code of one of them runs between the rows.
	plan  *rewrite.Plan
	peers []*trigRun
}

// firing is a trigger that fires for the statement.
type firing struct {
	tr   *catalog.Trigger
	proc *catalog.Proc
	args []string
}

// triggerOp is the event of the command tag of a plan.
func triggerOp(tag string) (int16, string) {
	switch tag {
	case "INSERT":
		return catalog.TriggerTypeInsert, "INSERT"
	case "UPDATE":
		return catalog.TriggerTypeUpdate, "UPDATE"
	}
	return catalog.TriggerTypeDelete, "DELETE"
}

// newTrigRun finds the triggers of relid that fire for a statement of the event tgop (named op in TG_OP): an enabled
// trigger of the event, and for UPDATE OF columns one that names a column of set, the attnums that the SET list assigns.
// row is true when the rows are driven, which the foreign keys and the queue need.
func (s *Session) newTrigRun(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, relid uint32, tgop int16, op string, set []int16, row bool) (*trigRun, error) {
	snap := s.ctx.Snapshot
	rel, err := snap.Class(ctx, relid)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	t := &trigRun{s: s, conn: conn, fctx: fctx, snap: snap, rel: rel, op: op, set: set}
	attrs, err := snap.Attributes(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	for _, a := range attrs {
		t.width = max(t.width, int(a.Num))
		if !a.IsDropped {
			t.attrs = append(t.attrs, a)
			t.cols = append(t.cols, plexec.Col{Name: a.Name, Type: a.TypeID, TypMod: a.TypMod})
		}
	}
	trs, err := snap.TriggersOf(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	for _, tr := range trs {
		if !tr.Fires(tgop) {
			continue
		}
		if len(tr.Attr) > 0 && tgop == catalog.TriggerTypeUpdate {
			if !slices.ContainsFunc(tr.Attr, func(n int16) bool { return slices.Contains(set, n) }) {
				continue
			}
		}
		f, err := t.firing(ctx, tr)
		if err != nil {
			return nil, err
		}
		switch before, row := tr.Type&catalog.TriggerTypeBefore != 0, tr.Type&catalog.TriggerTypeRow != 0; {
		case before && row:
			t.beforeRow = append(t.beforeRow, f)
		case row:
			t.afterRow = append(t.afterRow, f)
		case before:
			t.beforeStmt = append(t.beforeStmt, f)
		default:
			t.afterStmt = append(t.afterStmt, f)
		}
	}
	if row && rel.Kind == 'p' {
		if err := t.leaves(ctx, tgop); err != nil {
			return nil, err
		}
	}
	if row {
		cons, err := snap.ConstraintsOf(ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		refs, err := snap.ReferencingFKs(ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		t.hasFK = len(refs) > 0 || slices.ContainsFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'f' })
		_, path, _ := s.livePath(ctx, snap)
		t.rc = &dml.Ctx{Conn: conn, Cat: snap, Env: fctx.Env, Mem: fctx.Mem, Defer: s.deferral, Path: path, TempDepth: s.callDepth, Left: func() { s.scratchLeft = true }}
	}
	return t, nil
}

// firing is the function of tr, and the arguments of the trigger as strings (tgargs).
func (t *trigRun) firing(ctx context.Context, tr *catalog.Trigger) (*firing, error) {
	proc, err := t.snap.Proc(ctx, tr.Foid)
	if err != nil {
		return nil, err
	}
	if proc == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", tr.Foid)
	}
	f := &firing{tr: tr, proc: proc}
	if len(tr.Args) > 0 {
		f.args = strings.Split(strings.TrimSuffix(string(tr.Args), "\x00"), "\x00")
	}
	return f, nil
}

// Updates is up as a dml.Triggers, which is nil when there is none.
func (t *trigRun) Updates() dml.Triggers {
	if t.up == nil {
		return nil
	}
	return t.up
}

func (t *trigRun) BeforeRows() bool {
	// BeforeRow is where a move of the SET list is found, before it writes.
	return len(t.beforeRow) > 0 || t.moves && len(t.parts) > 0 || slices.ContainsFunc(t.parts, func(l *leaf) bool { return l.run.BeforeRows() })
}

func (t *trigRun) AfterRows() bool {
	return len(t.afterRow) > 0 || slices.ContainsFunc(t.parts, (*leaf).after)
}

// BeforeStatement and AfterStatement call the statement triggers of their stage.
func (t *trigRun) BeforeStatement(ctx context.Context) error {
	return t.statement(ctx, "BEFORE", t.beforeStmt)
}

func (t *trigRun) AfterStatement(ctx context.Context) error {
	return t.statement(ctx, "AFTER", t.afterStmt)
}

func (t *trigRun) statement(ctx context.Context, when string, list []*firing) error {
	for _, f := range list {
		if ok, err := t.when(ctx, f, nil, nil); err != nil || !ok {
			if err != nil {
				return err
			}
			continue
		}
		if _, err := t.call(ctx, f, when, "STATEMENT", nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// BeforeRow calls the BEFORE ROW triggers in the order of their names (ExecBRInsertTriggers, ExecBRUpdateTriggers
// and ExecBRDeleteTriggers): each sees the row that the one before returned, and one that returns NULL skips the row.
func (t *trigRun) BeforeRow(ctx context.Context, old, new []pgtypes.Datum) ([]pgtypes.Datum, bool, error) {
	if t.parts != nil {
		return t.leafBefore(ctx, old, new)
	}
	cur := new
	for _, f := range t.beforeRow {
		if ok, err := t.when(ctx, f, old, cur); err != nil || !ok {
			if err != nil {
				return nil, false, err
			}
			continue
		}
		ret, err := t.call(ctx, f, "BEFORE", "ROW", old, cur)
		if err != nil {
			return nil, false, err
		}
		if ret.Rec == nil {
			return nil, true, nil
		}
		if t.op != "DELETE" {
			cur = ret.Rec.Vals
		}
	}
	if t.partUpdate && old != nil && len(t.beforeRow) > 0 {
		l := &leaf{cl: t.rel}
		if ok, err := t.has(ctx, l, cur); err != nil || !ok {
			if err == nil {
				err = t.partitionError(ctx, l, cur)
			}
			return nil, false, err
		}
	}
	return cur, false, nil
}

// Deleted is that the skip of the last BeforeRow is of a row that an UPDATE moved to a partition that skipped it.
func (t *trigRun) Deleted() bool { return t.deleted }

// QueueRow says which of the AFTER ROW triggers the row queues: those whose WHEN condition holds, which PostgreSQL
// tests when it queues the event (AfterTriggerSaveEvent, trigger.c:6571).
func (t *trigRun) QueueRow(ctx context.Context, old, new []pgtypes.Datum) ([]int64, error) {
	if t.parts != nil {
		return t.leafQueue(ctx, old, new)
	}
	var out []int64
	for i, f := range t.afterRow {
		ok, err := t.when(ctx, f, old, new)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, int64(i))
		}
	}
	return out, nil
}

// KeyFirst are the AFTER ROW triggers whose names sort before those of the foreign key tests, which PostgreSQL fires
// in the order of their names (strcmp), "RI_ConstraintTrigger_a_<oid>" and "..._c_<oid>".
func (t *trigRun) KeyFirst() []int64 {
	if t.parts != nil {
		return t.leafKeyFirst()
	}
	var out []int64
	for i, f := range t.afterRow {
		if f.tr.Name < "RI_ConstraintTrigger_" {
			out = append(out, int64(i))
		}
	}
	return out
}

// FireRow calls the queued AFTER ROW trigger i.
func (t *trigRun) FireRow(ctx context.Context, i int64, old, new []pgtypes.Datum) error {
	if t.parts != nil {
		return t.leafFire(ctx, i, old, new)
	}
	_, err := t.call(ctx, t.afterRow[i], "AFTER", "ROW", old, new)
	return err
}

// Write runs the write of a row. With BEFORE ROW triggers the keys are put off for the write only, and the violation
// that it leaves is noted (pending), because the code of a trigger runs with the keys tested at the end of its statements,
// and turning the pragma off drops the count of SQLite.
func (t *trigRun) Write(ctx context.Context, write func() error) error {
	if !t.hasFK || t.deferred {
		return write()
	}
	if err := t.conn.DeferForeignKeys(ctx, true); err != nil {
		return err
	}
	err := write()
	t.pending = t.pending || t.conn.DeferredFKs()
	if off := t.conn.DeferForeignKeys(context.WithoutCancel(ctx), false); err == nil {
		err = off
	}
	return err
}

// Settle stops putting the keys off for the loop of the rows before the AFTER triggers run, which test the keys of each row
// among them (dml.Run.End), and says whether the rows left a violation, which SQLite counted. Turning the pragma off drops
// the count, so that Written has to be told.
func (t *trigRun) Settle(ctx context.Context) (bool, error) {
	if !t.hasFK {
		return false, nil
	}
	t.pending = t.pending || t.conn.DeferredFKs()
	if !t.deferred {
		return t.pending, nil
	}
	t.deferred = false
	return t.pending, t.conn.DeferForeignKeys(ctx, false)
}

// Written tests the foreign keys of the table that the statement has changed, which SQLite has put off until now (the
// code of a trigger can see the table between rows, as it would in PostgreSQL), and stops putting them off, so that the
// triggers' own statements are tested at their end. It leaves the deferral of a statement that runs this one alone.
func (t *trigRun) Written(ctx context.Context) error {
	if !t.hasFK {
		return nil
	}
	if t.pending || t.conn.DeferredFKs() {
		var v *pgerr.Error
		var err error
		if t.plan != nil {
			v, err = t.s.mergeViolation(ctx, t.rc, t.plan)
		} else {
			v, err = t.violation(ctx)
		}
		if err != nil {
			return err
		}
		if v != nil {
			return v
		}
	}
	if !t.deferred {
		return nil
	}
	t.deferred = false
	return t.conn.DeferForeignKeys(ctx, false)
}

// violation is the first foreign key of the table that the statement has left broken.
func (t *trigRun) violation(ctx context.Context) (*pgerr.Error, error) {
	s := t.s
	return dml.ViolationBy(ctx, t.rc, true, func(fk *catalog.Constraint) bool {
		return (fk.RelID == t.rel.OID || fk.FRelID == t.rel.OID) && !s.deferral.Deferred(fk)
	}, func(fk *catalog.Constraint) bool {
		// The rows that an UPDATE or DELETE takes from the referenced table are tested by the triggers that PostgreSQL
		// names RI_ConstraintTrigger_a_, which sort before the referencing side's _c_. A table that references itself and
		// an UPDATE that leaves its referenced columns alone has only the referencing side's.
		if fk.FRelID != t.rel.OID || t.op == "INSERT" {
			return false
		}
		return t.op == "DELETE" || fk.RelID != t.rel.OID || t.set == nil || slices.ContainsFunc(fk.FKey, func(n int16) bool { return slices.Contains(t.set, n) })
	})
}

// call runs the trigger function of f for the row old, new (nil for none), as plpgsql_exec_trigger does.
func (t *trigRun) call(ctx context.Context, f *firing, when, level string, old, new []pgtypes.Datum) (plexec.Ret, error) {
	s := t.s
	if s.callDepth >= maxFuncCallDepth {
		e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
		e.Hint = pgerr.StackDepthHint
		return plexec.Ret{}, e
	}
	isPL, err := s.isPL(ctx, t.snap, f.proc.Lang)
	if err != nil {
		return plexec.Ret{}, err
	}
	if !isPL {
		return plexec.Ret{}, pgerr.New(pgerr.FeatureNotSupported, "trigger function %s is not in the language plpgsql", f.proc.Name)
	}
	ns, err := t.snap.Namespace(ctx, t.rel.Namespace)
	if err != nil {
		return plexec.Ret{}, err
	}
	td := &plexec.TriggerData{
		Name: f.tr.Name, When: when, Level: level, Op: t.op, RelID: t.rel.OID, RelName: t.rel.Name, Schema: ns.Name, Args: f.args,
		New: t.record(new), Old: t.record(old),
	}
	s.callDepth++
	defer func() { s.callDepth-- }()
	h, err := s.newPLHost(ctx, t.conn, t.snap, f.proc.Name)
	if err != nil {
		return plexec.Ret{}, err
	}
	prevA, prevCtx, prevNotices := s.analyzer, s.stmtCtx, s.notices
	s.analyzer, s.stmtCtx, s.notices, s.schemaValid = h.a, ctx, nil, false
	defer func() {
		s.analyzer, s.stmtCtx, s.notices, s.schemaValid = prevA, prevCtx, prevNotices, false
	}()
	fn, err := s.plFunc(ctx, h, f.proc)
	if err != nil {
		return plexec.Ret{}, err
	}
	return fn.Call(ctx, h, nil, td)
}

// record is the row vals as a record variable of the table's type: a copy, which the trigger function may change.
// Without a row (OLD of an INSERT, both of a statement trigger) it is an empty record of the type, which reads as NULL.
func (t *trigRun) record(vals []pgtypes.Datum) *plexec.Record {
	if vals == nil {
		return &plexec.Record{Cols: t.cols, Vals: make([]pgtypes.Datum, len(t.cols)), Empty: true, Type: t.rel.Type}
	}
	return &plexec.Record{Cols: t.cols, Vals: slices.Clone(vals), Type: t.rel.Type}
}

// when says that the WHEN condition of f holds for the rows old and new: a condition that is NULL does not
// (ExecQual). A trigger without one always fires.
func (t *trigRun) when(ctx context.Context, f *firing, old, new []pgtypes.Datum) (bool, error) {
	if f.tr.Qual == "" {
		return true, nil
	}
	plan, err := t.whenPlan(ctx, f.tr)
	if err != nil {
		return false, err
	}
	params := make([]pgtypes.Datum, 2*t.width)
	for i, a := range t.attrs {
		if old != nil {
			params[a.Num-1] = old[i]
		}
		if new != nil {
			params[t.width+int(a.Num)-1] = new[i]
		}
	}
	row, err := exec.Row(&rewrite.ExecCtx{Ctx: ctx, Conn: t.conn, Fn: t.fctx, Params: params}, plan)
	if err != nil {
		return false, err
	}
	if len(row) == 0 {
		return false, nil
	}
	b, _ := row[0].(int64)
	return b != 0, nil
}

// whenPlan is the plan of the WHEN condition of tr (analyze.TriggerWhenQuery), which the session keeps for the catalog
// version that it was made on.
func (t *trigRun) whenPlan(ctx context.Context, tr *catalog.Trigger) (*rewrite.Plan, error) {
	return t.exprPlan(ctx, tr.OID, func() (*analyze.Query, error) { return analyze.TriggerWhenQuery(tr.Qual, t.width) })
}

// exprPlan is the plan of the query that mk makes, which the session keeps under oid, that of the trigger or the
// partition, for the catalog version that it was made on.
func (t *trigRun) exprPlan(ctx context.Context, oid uint32, mk func() (*analyze.Query, error)) (*rewrite.Plan, error) {
	s := t.s
	keep := s.ctx == nil || !s.ctx.Changed()
	if keep {
		if s.whenVer != t.snap.Version() {
			s.whenPlans, s.whenVer = nil, t.snap.Version()
		}
		if p, ok := s.whenPlans[oid]; ok {
			return p, nil
		}
	}
	q, err := mk()
	if err != nil {
		return nil, err
	}
	_, path, err := s.livePath(ctx, t.snap)
	if err != nil {
		return nil, err
	}
	env, _ := s.env()
	a, _ := s.newAnalyzer(ctx, t.snap, path, env)
	if err := a.FoldQuery(ctx, q); err != nil {
		return nil, err
	}
	plan, err := (&rewrite.Rewriter{Cat: t.snap, Fold: a.Fold, ParamsAreValues: true, TempDepth: s.callDepth}).Query(ctx, q)
	if err != nil {
		return nil, err
	}
	if keep && !s.clock.Used {
		if s.whenPlans == nil {
			s.whenPlans = map[uint32]*rewrite.Plan{}
		}
		s.whenPlans[oid] = plan
	}
	return plan, nil
}

// fireTruncate runs the AFTER TRUNCATE statement triggers of the tables that a TRUNCATE emptied, table by table in the
// order of the statement (ExecuteTruncateGuts, tablecmds.c:2007, calls ExecASTruncateTriggers for each). An error fails
// the statement, and with it the emptied tables come back.
func (s *Session) fireTruncate(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, relids []uint32) error {
	for _, relid := range relids {
		t, err := s.newTrigRun(ctx, conn, fctx, relid, catalog.TriggerTypeTruncate, "TRUNCATE", nil, false)
		if err != nil {
			return err
		}
		if err := t.AfterStatement(ctx); err != nil {
			return err
		}
	}
	return nil
}
