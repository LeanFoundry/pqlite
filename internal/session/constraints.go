package session

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// SET CONSTRAINTS. SQLite decides when a foreign key is tested, from its declaration: DEFERRABLE INITIALLY
// DEFERRED at COMMIT, any other at the end of the statement. The mode that SET CONSTRAINTS gives a deferrable
// constraint for the rest of the transaction (Session.deferral) is carried out in three ways.
//
// A key that is declared immediate and is deferred now (a DEFERRABLE key that is INITIALLY IMMEDIATE): a statement
// that SQLite refuses for a foreign key, which the replay cannot blame on a key that is immediate now, runs again with
// PRAGMA defer_foreign_keys if SET CONSTRAINTS defers such a key (rerunDeferred). That pragma defers every key,
// the ones that are not DEFERRABLE too, so the statement is followed by a probe of every key that is immediate now.
//
// A key that is declared deferred and is immediate now is tested by a probe after each statement (checkImmediate),
// which runs when SQLite counts a deferred violation (sqlitex.Conn.DeferredFKs): a violation of such a key is always
// in that count.
//
// The pragma turned OFF resets both of SQLite's counters, those of the keys that are declared deferred too. A violation
// that was pending is lost to SQLite then, and the connection notes it (sqlitex.Conn.DeferForeignKeys, CountersLost: the
// statements that turn the pragma off are a rerun, COPY, and TRUNCATE). Once it is set, the transaction cannot trust the
// counters: the probe after each statement runs without them, SET CONSTRAINTS ... IMMEDIATE probes, and COMMIT probes
// every key that is deferred now, those that are declared deferred included (commitWrite). ROLLBACK TO puts SQLite's
// counters back, and the note with them.
//
// SET CONSTRAINTS ... IMMEDIATE probes the keys it names under the same conditions.

// countersLost says that the transaction has lost pending violations to a pragma defer_foreign_keys=OFF.
func (s *Session) countersLost() bool {
	return s.write != nil && s.write.Conn.CountersLost()
}

// execSetConstraints is AfterTriggerSetState (trigger.c:5781) for the foreign keys.
func (s *Session) execSetConstraints(ctx context.Context, n *nodes.ConstraintsSetStmt, single bool, w wire.Results) (string, error) {
	if !s.block && single {
		s.warn(w, "25P01", "SET CONSTRAINTS can only be used in transaction blocks") // WarnNoTransactionBlock, utility.c:957
	}
	d := s.deferral.Clone()
	if d == nil {
		d = &dml.Deferral{}
	}
	all := n.Constraints == nil || len(n.Constraints.Items) == 0
	var named []uint32
	if all {
		d.SetAll(n.Deferred)
	} else {
		var err error
		if named, err = s.namedConstraints(ctx, n); err != nil {
			return "", err
		}
		for _, oid := range named {
			d.Set(oid, n.Deferred)
		}
	}
	s.deferral = d
	// A constraint that is immediate now has its deferred checks made at once: every row of the child tables of the
	// keys that the statement names, so that it also finds a row from before the transaction. Only a transaction that
	// has written has any, and it has when SQLite counts a deferred violation or the counters were lost.
	if !n.Deferred && s.write != nil && (s.write.Conn.DeferredFKs() || s.countersLost()) {
		env, _ := s.env()
		rc := &dml.Ctx{Conn: s.write.Conn, Cat: s.ctx.Snapshot, Env: env, Defer: d}
		v, err := dml.Violation(ctx, rc, false, func(fk *catalog.Constraint) bool {
			return !d.Deferred(fk) && (all || slices.Contains(named, fk.OID))
		})
		if err != nil {
			return "", err
		}
		if v != nil {
			return "", v
		}
	}
	return "SET CONSTRAINTS", nil
}

// namedConstraints finds the constraints that the names of SET CONSTRAINTS give, as AfterTriggerSetState does
// (trigger.c:5833-5900): those of the schema that the name has, or else of the first schema of the search path
// that has any. A constraint that is not DEFERRABLE is an error if the statement defers it.
func (s *Session) namedConstraints(ctx context.Context, n *nodes.ConstraintsSetStmt) ([]uint32, error) {
	var oids []uint32
	err := s.withSnapshot(ctx, func(x *stmtEnv) error {
		_, path, err := s.livePath(ctx, x.snap)
		if err != nil {
			return err
		}
		for _, item := range n.Constraints.Items {
			name := item.(*nodes.RangeVar)
			if name.Catalogname != "" && name.Catalogname != s.database {
				return pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: "%s.%s.%s"`,
					name.Catalogname, name.Schemaname, name.Relname)
			}
			schemas := path.Schemas
			if name.Schemaname != "" {
				nsp := path.Temp // LookupExplicitNamespace, namespace.c:3555
				if name.Schemaname != "pg_temp" || nsp == 0 {
					ns, err := x.snap.NamespaceByName(ctx, name.Schemaname)
					if err != nil {
						return err
					}
					if ns == nil {
						return pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, name.Schemaname)
					}
					nsp = ns.OID
				}
				schemas = []uint32{nsp}
			}
			found := false
			for _, nsp := range schemas {
				cons, err := x.snap.ConstraintsByName(ctx, name.Relname, nsp)
				if err != nil {
					return err
				}
				for _, c := range cons {
					switch {
					case c.Deferrable:
						oids = append(oids, c.OID)
					case n.Deferred:
						return pgerr.New(pgerr.WrongObjectType, `constraint "%s" is not deferrable`, name.Relname)
					}
					found = true
				}
				if found {
					break
				}
			}
			if !found {
				return pgerr.New(pgerr.UndefinedObject, `constraint "%s" does not exist`, name.Relname)
			}
		}
		return nil
	})
	return oids, err
}

// rerunDeferred runs the DML plan again, in a savepoint of its own that the caller ends, with SQLite deferring the
// foreign keys to COMMIT, after SQLite has refused the statement for a foreign key that the replay did not find
// broken and SET CONSTRAINTS defers a key that SQLite tests at the end of the statement (deferImmediate). The pragma
// defers every key, also those that are not DEFERRABLE and that SET CONSTRAINTS cannot defer, and SQLite forgets
// what is pending when it is turned off. So the statement is followed by a probe of every key that is immediate
// now: one of them that is broken fails the statement, as it fails without the pragma. The keys that are deferred
// now are left to COMMIT, which probes them because the counters are lost (DeferForeignKeys).
//
// The first run has taken its advisory locks and sent its warnings, and PostgreSQL runs the statement once, so the lock
// functions of this run answer from locks, the copy of the session's locks that the first run began with, as a replay's
// do, and what they raise is not sent again.
func (s *Session) rerunDeferred(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, formats []int16, w wire.Results, mark seqState, locks advlock.Counts) (string, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return "", err
	}
	s.seqRestore(mark)
	prev, prevAt := s.replay, s.replayAt
	s.replay, s.replayAt = true, locks.Clone()
	defer func() { s.replay, s.replayAt = prev, prevAt }()
	return s.runDeferred(ctx, conn, fctx, plan, params, formats, w)
}

// runDeferred runs plan, in the statement savepoint that is open, with SQLite deferring the foreign keys, and tests
// the keys that are immediate now after it (see rerunDeferred). A statement of several parts that change tables that a
// key relates runs so (Plan.DeferKeys), and the error of a broken key is the referenced side's if the statement changed
// that side only. It rolls the statement back if it fails.
func (s *Session) runDeferred(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, formats []int16, w wire.Results) (string, error) {
	if err := conn.DeferForeignKeys(ctx, true); err != nil {
		s.stmtRollback(ctx)
		return "", err
	}
	defer conn.DeferForeignKeys(context.WithoutCancel(ctx), false)
	tag, err := exec.Run(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params, Formats: formats}, plan, w, s)
	if err != nil {
		err = s.lockWins(err)
		s.stmtRollback(ctx)
		return "", err
	}
	rc := &dml.Ctx{Conn: conn, Cat: s.ctx.Snapshot, Env: fctx.Env, Defer: s.deferral}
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
		// PostgreSQL reports the trigger that it queued first, that of the part that runs first of those that take rows from
		// the referenced table and those that add rows to the referencing one (a tie is the referencing side's).
		return parent != nil && parent.Leaves >= 0 && (child == nil || child.Enters < 0 || parent.Leaves < child.Enters)
	}
	v, err := dml.ViolationBy(ctx, rc, true, func(fk *catalog.Constraint) bool { return !s.deferral.Deferred(fk) }, asParent)
	if err != nil {
		s.stmtRollback(ctx)
		return "", err
	}
	if v != nil {
		s.stmtRollback(ctx)
		return "", v
	}
	return tag, nil
}

// rerunDeferredRow is rerunDeferred for a nested function DML statement (keeping limit rows via exec.Collect).
func (s *Session) rerunDeferredRow(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int, mark seqState, locks advlock.Counts) (exec.Result, error) {
	if err := s.stmtSavepoint(ctx); err != nil {
		return exec.Result{}, err
	}
	s.seqRestore(mark)
	prev, prevAt := s.replay, s.replayAt
	s.replay, s.replayAt = true, locks.Clone()
	defer func() { s.replay, s.replayAt = prev, prevAt }()
	return s.runDeferredRow(ctx, conn, fctx, plan, params, limit)
}

// runDeferredRow is runDeferred for a nested function DML statement (keeping limit rows via exec.Collect).
func (s *Session) runDeferredRow(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, limit int) (exec.Result, error) {
	if err := conn.DeferForeignKeys(ctx, true); err != nil {
		s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	defer conn.DeferForeignKeys(context.WithoutCancel(ctx), false)
	row, err := exec.Collect(&rewrite.ExecCtx{Ctx: ctx, Conn: conn, Fn: fctx, Params: params}, plan, limit)
	if err != nil {
		err = s.lockWins(err)
		s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	rc := &dml.Ctx{Conn: conn, Cat: s.ctx.Snapshot, Env: fctx.Env, Mem: fctx.Mem, Defer: s.deferral, TempDepth: s.callDepth}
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
	v, err := dml.ViolationBy(ctx, rc, true, func(fk *catalog.Constraint) bool { return !s.deferral.Deferred(fk) }, asParent)
	if err != nil {
		s.stmtRollback(ctx)
		return exec.Result{}, err
	}
	if v != nil {
		s.stmtRollback(ctx)
		return exec.Result{}, v
	}
	return row, nil
}

// deferImmediate says that SET CONSTRAINTS defers a foreign key that SQLite tests at the end of each statement.
func (s *Session) deferImmediate(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx) (bool, error) {
	return dml.ImmediateDeferred(ctx, &dml.Ctx{Conn: conn, Cat: s.ctx.Snapshot, Env: fctx.Env, Defer: s.deferral})
}

// checkImmediate tests the foreign keys that are declared DEFERRABLE INITIALLY DEFERRED and that SET CONSTRAINTS has made
// immediate, which SQLite leaves to COMMIT, for the statement that has just run, if SQLite counts a deferred violation
// or the counters were lost. The probe reads each child table (a difference from PostgreSQL, whose triggers see only the
// rows of the statement, docs/differences.md). It rolls the statement back if a key is broken.
func (s *Session) checkImmediate(ctx context.Context, conn *sqlitex.Conn, fctx *pgfunc.Ctx) error {
	if !s.deferral.Active() || !(conn.DeferredFKs() || conn.CountersLost()) {
		return nil
	}
	rc := &dml.Ctx{Conn: conn, Cat: s.ctx.Snapshot, Env: fctx.Env, Defer: s.deferral}
	v, err := dml.Violation(ctx, rc, false, func(fk *catalog.Constraint) bool { return fk.Deferred && !s.deferral.Deferred(fk) })
	if err != nil {
		s.stmtRollback(ctx)
		return err
	}
	if v != nil {
		s.stmtRollback(ctx)
		return v
	}
	return nil
}
