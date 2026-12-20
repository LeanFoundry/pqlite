package session

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// runParts runs a statement that has WITH items that change tables with triggers (Plan.Parts) inside the statement's
// savepoint. Each item runs as the rows of its Replay (PartRun) with its BEFORE triggers, and its AFTER triggers fire
// in the last steps of the plan (PartEnd), when the main statement is done.
func (s *Session) runParts(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, formats []int16, w wire.Results) (string, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return "", err
	}
	r := &partRunner{s: s, conn: conn, fctx: fctx, params: params, parts: map[*rewrite.DrivenPart]*partState{}}
	// PostgreSQL completes the statement, with the AFTER triggers, before it sends a row: lo holds the rows until then.
	lo := &lockOut{Results: w, mem: fctx.Mem, buffering: true}
	defer lo.discard()
	tag, err := exec.Run(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, Formats: formats, Parts: r}, plan, lo, s)
	r.close(ctx)
	if err == nil {
		err = s.checkImmediate(ctx, conn, fctx)
	}
	if err != nil {
		err = s.lockWins(err)
		_ = s.stmtRollback(ctx)
		return "", err
	}
	if err := s.stmtRelease(ctx); err != nil {
		return "", err
	}
	return tag, lo.flush()
}

// runNestedParts is runParts for a statement of a function: the rows go to the caller, not to a client.
func (s *Session) runNestedParts(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int) (exec.Result, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return exec.Result{}, err
	}
	r := &partRunner{s: s, conn: conn, fctx: fctx, params: params, parts: map[*rewrite.DrivenPart]*partState{}}
	res, err := exec.Collect(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, Parts: r}, plan, limit)
	r.close(ctx)
	if err == nil {
		err = s.checkImmediate(ctx, conn, fctx)
	}
	if err != nil {
		_ = s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	if err := s.stmtRelease(ctx); err != nil {
		return exec.Result{}, err
	}
	return res, nil
}

// partRunner is the rewrite.PartRunner of one statement.
type partRunner struct {
	s      *Session
	conn   *sqlitex.Conn
	fctx   *pgfunc.Ctx
	params []pgtypes.Datum
	parts  map[*rewrite.DrivenPart]*partState
}

// partState is an item that has run its rows and waits for the end of the statement.
type partState struct {
	t     *trigRun
	rest  *dml.Rest
	merge *dml.MergeRest
}

// runMerge runs a WITH item that is a MERGE (Plan.Merge) as the statement of its own, up to the AFTER triggers if it has
// triggers; those run at the end of the statement (End). Its foreign keys are tested at the end of the item, as for an item that
// has no trigger.
func (r *partRunner) runMerge(x *rewrite.ExecCtx, p *rewrite.DrivenPart) ([][]pgtypes.Datum, error) {
	plan := p.Plan
	if !plan.Merge.Triggers {
		res, err := r.s.mergeRows(x.Ctx, r.conn, r.fctx, plan, r.params)
		return res.Rows, err
	}
	owner, mt, err := r.s.mergeTriggers(x.Ctx, r.conn, r.fctx, plan)
	if err != nil {
		return nil, err
	}
	st := &partState{t: owner}
	r.parts[p] = st
	if err := owner.deferKeys(x.Ctx); err != nil {
		return nil, err
	}
	snap := r.s.ctx.Snapshot
	_, path, _ := r.s.livePath(x.Ctx, snap)
	rc := &dml.Ctx{Conn: r.conn, Cat: snap, Env: r.fctx.Env, Mem: r.fctx.Mem, Defer: r.s.deferral, Path: path, TempDepth: r.s.callDepth, Left: func() { r.s.scratchLeft = true }}
	res, rest, err := dml.MergePart(x.Ctx, rc, r.fctx, plan.Merge, r.params, mt)
	st.merge = rest
	return res.Rows, r.s.scratchLeftErr(err)
}

func (r *partRunner) Run(x *rewrite.ExecCtx, p *rewrite.DrivenPart) ([][]pgtypes.Datum, error) {
	if p.Plan.Merge != nil {
		return r.runMerge(x, p)
	}
	t, err := r.s.planTriggers(x.Ctx, r.conn, r.fctx, p.Plan, true)
	if err != nil {
		return nil, err
	}
	if err := t.deferKeys(x.Ctx); err != nil {
		return nil, err
	}
	st := &partState{t: t}
	r.parts[p] = st
	res, rest, err := dml.Part(x.Ctx, t.rc, r.fctx, p.Plan, r.params, t)
	if err != nil {
		return nil, err
	}
	st.rest = rest
	return res.Rows, nil
}

func (r *partRunner) End(x *rewrite.ExecCtx, p *rewrite.DrivenPart) error {
	st := r.parts[p]
	switch {
	case st == nil:
		return nil // a MERGE with no trigger has nothing after its rows
	case st.merge != nil:
		return st.merge.End(x.Ctx)
	}
	return st.rest.End(x.Ctx)
}

// close gives back what the items hold: the tables of their runs and the deferral of the foreign keys.
func (r *partRunner) close(ctx context.Context) {
	for _, st := range r.parts {
		if st.rest != nil {
			st.rest.Close()
		}
		if st.merge != nil {
			st.merge.Close()
		}
		st.t.releaseKeys(ctx)
	}
}
