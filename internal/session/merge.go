package session

import (
	"context"
	"database/sql/driver"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// runMerge runs a MERGE (Plan.Merge) inside the statement's savepoint, released when it succeeds and rolled back when it
// fails, and returns the number of rows that its actions changed and the rows of its RETURNING list. A table with
// foreign keys has them put off for the rows and tested after the last one, as PostgreSQL tests them at the end of the statement; the error of one that is broken
// is the referenced side's if the statement only took rows from it (Plan.Changes), as for a WITH statement (runDeferred).
func (s *Session) runMerge(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum) (exec.Result, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return exec.Result{}, err
	}
	res, err := s.mergeRows(ctx, conn, fctx, plan, params)
	if err != nil {
		err = s.lockWins(err)
		_ = s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	if err := s.checkImmediate(ctx, conn, fctx); err != nil {
		return exec.Result{}, err
	}
	if err := s.stmtRelease(ctx); err != nil {
		return exec.Result{}, err
	}
	return res, nil
}

// mergeRows is runMerge inside the savepoint, up to the tests of the keys that SET CONSTRAINTS made immediate.
func (s *Session) mergeRows(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum) (exec.Result, error) {
	snap := s.ctx.Snapshot
	_, path, _ := s.livePath(ctx, snap)
	rc := &dml.Ctx{Conn: conn, Cat: snap, Env: fctx.Env, Mem: fctx.Mem, Defer: s.deferral, Path: path, TempDepth: s.callDepth, Left: func() { s.scratchLeft = true }}
	m := plan.Merge
	if m.Triggers {
		return s.mergeTriggered(ctx, conn, fctx, plan, rc, params)
	}
	if m.Keys {
		if err := conn.DeferForeignKeys(ctx, true); err != nil {
			return exec.Result{}, err
		}
		defer conn.DeferForeignKeys(context.WithoutCancel(ctx), false)
	}
	res, err := dml.Merge(ctx, rc, fctx, m, params, nil)
	// SQLite counted no violation of a key that it put off: there is none to find.
	if err != nil || !m.Keys || !conn.DeferredFKs() {
		return res, err
	}
	v, err := s.mergeViolation(ctx, rc, plan)
	if err != nil {
		return exec.Result{}, err
	}
	if v != nil {
		return exec.Result{}, v
	}
	return res, nil
}

// mergeTriggered is mergeRows for a MERGE that has triggers (Merge.Triggers): the triggers of each kind of action that it has, and
// an owner of the keys, which dml.Merge asks to put them off and to test them (trigRun, Merge.Keys).
func (s *Session) mergeTriggered(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, rc *dml.Ctx, params []pgtypes.Datum) (exec.Result, error) {
	owner, mt, err := s.mergeTriggers(ctx, conn, fctx, plan)
	if err != nil {
		return exec.Result{}, err
	}
	if err := owner.deferKeys(ctx); err != nil {
		return exec.Result{}, err
	}
	defer owner.releaseKeys(ctx)
	res, err := dml.Merge(ctx, rc, fctx, plan.Merge, params, mt)
	return res, s.scratchLeftErr(err)
}

// scratchLeftErr is the 0A000 for the failure of a MERGE with triggers in a function to make a scratch table that an earlier
// call of the function left: SQLite cannot drop it while the statement that calls the function is reading.
func (s *Session) scratchLeftErr(err error) error {
	if pe, ok := err.(*pgerr.Error); ok && s.callDepth > 0 && strings.HasSuffix(pe.Message, " already exists") && strings.Contains(pe.Message, "pqlite_n") {
		return pgerr.New(pgerr.FeatureNotSupported, "a MERGE on a table with triggers that a statement that is still reading calls more than once is not supported in pqlite yet")
	}
	return err
}

// mergeTriggers is the triggers of a MERGE that has them: the owner of the keys and the triggers of each kind of action.
func (s *Session) mergeTriggers(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan) (*trigRun, *dml.MergeTriggers, error) {
	m := plan.Merge
	owner, err := s.newTrigRun(ctx, conn, fctx, m.Rel, catalog.TriggerTypeInsert, "MERGE", nil, true)
	if err != nil {
		return nil, nil, err
	}
	owner.beforeStmt, owner.afterStmt, owner.beforeRow, owner.afterRow = nil, nil, nil, nil
	owner.hasFK, owner.plan = m.Keys, plan
	mt := &dml.MergeTriggers{Owner: owner, On: map[analyze.CmdType]dml.Triggers{}}
	for _, k := range []struct {
		present bool
		cmd     analyze.CmdType
		tgop    int16
		op      string
		set     []int16
	}{
		{m.Insert, analyze.CmdInsert, catalog.TriggerTypeInsert, "INSERT", nil},
		{m.Update, analyze.CmdUpdate, catalog.TriggerTypeUpdate, "UPDATE", m.Set},
		{m.Drop, analyze.CmdDelete, catalog.TriggerTypeDelete, "DELETE", nil},
	} {
		if !k.present {
			continue
		}
		t, err := s.newTrigRun(ctx, conn, fctx, m.Rel, k.tgop, k.op, k.set, true)
		if err != nil {
			return nil, nil, err
		}
		t.partUpdate = k.cmd == analyze.CmdUpdate && t.rel.IsPartition
		mt.On[k.cmd] = t
		owner.peers = append(owner.peers, t)
	}
	return owner, mt, nil
}

// mergeViolation is the first foreign key that a MERGE has left broken, of the tables that its actions changed, the target
// and those that its cascades reach.
func (s *Session) mergeViolation(ctx context.Context, rc *dml.Ctx, plan *rewrite.Plan) (*pgerr.Error, error) {
	asParent := func(fk *catalog.Constraint) bool {
		var child, parent *rewrite.Change
		for i, c := range plan.Changes {
			if c.Rel == fk.RelID {
				child = &plan.Changes[i]
			}
			if c.Rel == fk.FRelID {
				parent = &plan.Changes[i]
			}
		}
		return parent != nil && parent.Leaves >= 0 && (child == nil || child.Enters < 0 || parent.Leaves < child.Enters)
	}
	return dml.ViolationBy(ctx, rc, true, func(fk *catalog.Constraint) bool {
		return (slices.Contains(plan.Merge.Tables, fk.RelID) || slices.Contains(plan.Merge.Tables, fk.FRelID)) && !s.deferral.Deferred(fk)
	}, asParent)
}

// dropScratchLeft drops the scratch tables of the MERGEs that functions ran while a statement was reading (dml.Ctx.Left), once
// that statement is over, so that a later statement whose MERGE has other columns finds the names free.
func (s *Session) dropScratchLeft(conn *sqlitex.Conn) {
	if !s.scratchLeft || conn == nil {
		return
	}
	s.scratchLeft = false
	ctx := context.Background()
	rows, err := conn.Query(ctx, "SELECT name FROM temp.sqlite_master WHERE type = 'table' AND name LIKE 'pqlite\\_n%' ESCAPE '\\'")
	if err != nil {
		return
	}
	var names []string
	dest := make([]driver.Value, 1)
	for rows.Next(dest) == nil {
		names = append(names, dest[0].(string))
	}
	rows.Close()
	for _, n := range names {
		if _, err := conn.Exec(ctx, "DROP TABLE IF EXISTS temp."+n); err != nil {
			s.scratchLeft = true
		}
	}
}
