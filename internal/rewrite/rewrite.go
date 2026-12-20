package rewrite

import (
	"context"
	"slices"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Rewriter builds plans from analyzed queries against one catalog snapshot.
type Rewriter struct {
	Cat *catalog.Snapshot
	// Fold is eval_const_expressions for the stored default of a column, which is not folded when it is
	// stored and reaches the rewriter after the query has been folded. Nil leaves the default as it is.
	Fold func(context.Context, analyze.Expr) (analyze.Expr, error)
	// ConflictTargets is ddl.PhysConflictTargets, which package ddl cannot give to a package that it imports: the
	// terms of the conflict targets of the SQLite indexes of the unique index ix of tbl, and its predicate, which
	// an ON CONFLICT clause repeats so that SQLite matches it with the index.
	ConflictTargets func(ctx context.Context, ix *catalog.Index, tbl *catalog.Class) ([][]string, string, error)
	// Scratch is ddl.ScratchDDL, which package ddl cannot give to a package that it imports: the CREATE TEMP TABLE of a
	// table called name with the columns of the relation relid, as the copy of a table that a WITH statement reads.
	Scratch func(ctx context.Context, relid uint32, name string) (string, error)
	// ScratchIndexes is ddl.ScratchIndexDDL: the CREATE INDEX statements of such a copy, which are made after it is filled.
	ScratchIndexes func(ctx context.Context, relid uint32, name string) ([]string, error)
	// TempDepth, when > 0, namespaces SQLite temp table names as pqlite_n<depth>_* so nested SQL
	// function calls do not collide with an outer statement's temp tables. At 0, names are pqlite_*.
	TempDepth int
	// RowLocks lets a locking SELECT at the top of the statement return the rowids of the rows it locks after its columns
	// (Plan.RowLocks), so that the session locks them without holding the writer. A caller that does not know the
	// hidden columns leaves it false, and the plan keeps the writer for the clause.
	RowLocks bool
	// ParamsAreValues says that the parameters are values of their types already, which the variables of a function are: a parameter of a
	// domain type is not tested again. A client's parameter is tested, as domain_in tests the value that is bound to it.
	ParamsAreValues bool
}

// tempName returns the temp table name for base ("w1", "i1", "d1", "s123", "k123", "r", "x"),
// namespaced by TempDepth when > 0.
func (e *emitter) tempName(base string) string {
	if e.r == nil || e.r.TempDepth == 0 {
		return "pqlite_" + base
	}
	return "pqlite_n" + strconv.Itoa(e.r.TempDepth) + "_" + base
}

// Query returns the plan of q: one ExecSQL for a SELECT, VALUES or set operation over catalog
// relations, the steps of an INSERT, UPDATE or DELETE (returning.go for those with RETURNING). A locking clause is rowMarks.
// Window functions are 0A000 until later parts of WP2.5.
func (r *Rewriter) Query(ctx context.Context, q *analyze.Query) (*Plan, error) {
	e := &emitter{ctx: ctx, r: r}
	if q.CommandType == analyze.CmdMerge {
		return e.mergePlan(q)
	}
	if q.CommandType == analyze.CmdSelect {
		e.top = q
	}
	var before, after []Step
	if q.HasModifyingCTE {
		var err error
		if before, after, err = e.modifyingCTEs(q); err != nil {
			return nil, err
		}
	}
	var emit func(*analyze.Query) ([]Step, error)
	var tag string
	switch q.CommandType {
	case analyze.CmdInsert:
		emit, tag = e.insert, "INSERT"
	case analyze.CmdUpdate:
		emit, tag = e.noPL(e.update), "UPDATE"
	case analyze.CmdDelete:
		emit, tag = e.noPL(e.delete), "DELETE"
	}
	if emit != nil {
		steps, err := emit(q)
		if err != nil {
			return nil, err
		}
		e.markReads(q)
		steps = append(e.pre, steps...)
		p := &Plan{Steps: e.ends(around(before, steps, after)), Parts: e.parts, ParamTypes: e.paramTypes, Tag: tag, Writes: true, Replay: e.replay, ModifyingCTE: q.HasModifyingCTE, DeferKeys: e.deferKeys, Changes: e.keyChanges}
		if q.HasModifyingCTE {
			p.Replay = nil
		} else if q.CommandType != analyze.CmdInsert {
			// The tables that the steps before made are gone once the statement is rolled back (an INSERT reads a Spool):
			// those of user functions are kept for the replay, the others are not.
			for _, s := range e.pre {
				if f, ok := s.(FuncScan); ok && p.Replay != nil {
					p.Replay.Temps = append(p.Replay.Temps, TempTable{f.Into, f.NCols})
				} else {
					p.Replay = nil
				}
			}
		}
		if len(q.ReturningList) > 0 {
			if p.Result, err = e.columns(q.ReturningList, nil); err != nil {
				return nil, err
			}
		}
		if err := e.driven(q, p, false); err != nil {
			return nil, err
		}
		return p, nil
	}
	sql, err := e.query(q)
	if err != nil {
		return nil, err
	}
	cols, err := e.columns(q.TargetList, q)
	if err != nil {
		return nil, err
	}
	e.markReads(q)
	return &Plan{
		Steps:        e.ends(around(before, append(e.pre, ExecSQL{SQL: sql, Args: e.args, Returns: true, Hidden: len(e.lockRefs)}), after)),
		Parts:        e.parts,
		Result:       cols,
		ParamTypes:   e.paramTypes,
		Tag:          "SELECT",
		Writes:       e.writes || q.HasModifyingCTE,
		Leader:       e.leader,
		CallsUser:    e.callsUser,
		RowLock:      e.rowLock,
		RowLocks:     e.lockRefs,
		ModifyingCTE: q.HasModifyingCTE,
		DeferKeys:    e.deferKeys,
		Changes:      e.keyChanges,
	}, nil
}

// markReads sets Reads of the FuncScan steps before q, if q reads a table other than the target of an INSERT.
func (e *emitter) markReads(q *analyze.Query) {
	if len(e.pre) == 0 {
		return
	}
	skip := 0
	if q.CommandType == analyze.CmdInsert {
		skip = q.ResultRelation
	}
	if !readsTable(q, skip) {
		return
	}
	for i, s := range e.pre {
		if f, ok := s.(FuncScan); ok {
			f.Reads = true
			e.pre[i] = f
		}
	}
}

// readsTable says that q, or a sub-select or WITH item of it, has a table in its range table, other than the entry skip
// (1-based, 0 for none) of q.
func readsTable(q *analyze.Query, skip int) bool {
	if slices.ContainsFunc(q.CTEList, func(cte *analyze.CommonTableExpr) bool { return readsTable(cte.Query, 0) }) {
		return true
	}
	for i, rte := range q.RTable {
		switch rte.Kind {
		case analyze.RTERelation:
			if i+1 != skip {
				return true
			}
		case analyze.RTESubquery:
			if readsTable(rte.Subquery, 0) {
				return true
			}
		}
	}
	return slices.ContainsFunc(queryExprs(q), func(x analyze.Expr) bool {
		found := false
		analyze.Walk(x, func(n analyze.Expr) bool {
			if s, ok := n.(*analyze.SubLink); ok {
				found = found || readsTable(s.Subselect, 0)
			}
			return !found
		})
		return found
	})
}

// ends is steps with the PartEnd of each WITH item that fires triggers after them.
func (e *emitter) ends(steps []Step) []Step {
	for _, p := range e.parts {
		steps = append(steps, PartEnd{p})
	}
	return steps
}

// around is the steps of the statement with the steps of its WITH items that run before it and after it. The tables
// that the statement made are dropped before the items after it run, which make their own of the same names.
func around(before, main, after []Step) []Step {
	steps := append(before, main...)
	if len(after) > 0 {
		steps = append(append(steps, dropMaterialized(main)...), after...)
	}
	return steps
}

// columns describes the result columns of a target list, a query's or a RETURNING list: its entries that are not
// junk. A type without a codec in package pgtypes cannot be sent to the client. A whole row is a column of the
// top-level SELECT q only (q is nil for a RETURNING list), where selectQuery writes it as a record.
func (e *emitter) columns(list []*analyze.TargetEntry, q *analyze.Query) ([]Column, error) {
	var cols []Column
	for _, te := range list {
		if te.ResJunk {
			continue
		}
		typ := analyze.ExprType(te.Expr)
		row, err := e.isRowType(typ)
		if err != nil {
			return nil, err
		}
		if row {
			err = e.checkRowColumn(te, q)
		} else {
			err = e.checkType(typ)
		}
		if err != nil {
			return nil, err
		}
		t, err := e.r.Cat.Type(e.ctx, typ)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", typ)
		}
		// A column of a domain type goes to the client as the base type and its typmod (printtup.c:208): Base and BaseMod.
		typmod := analyze.ExprTypMod(te.Expr)
		col := Column{
			Row:      row,
			Name:     te.ResName,
			Type:     typ,
			TypMod:   typmod,
			Coll:     analyze.ExprCollation(te.Expr),
			TypLen:   t.Len,
			TableOID: te.ResOrigTbl,
			AttNum:   te.ResOrigCol,
		}
		if t.Typtype == 'd' {
			for t.Typtype == 'd' {
				col.Base, col.BaseMod = t.BaseType, t.TypMod
				if t, err = e.r.Cat.Type(e.ctx, t.BaseType); err != nil {
					return nil, err
				}
			}
			col.TypLen = t.Len
		}
		cols = append(cols, col)
	}
	return cols, nil
}

// checkRowColumn gives 0A000 unless the result column te of the top-level SELECT q is a whole row that can be written
// as a record: that of a table, view, sub-select, WITH item or VALUES list of q itself. Any other whole row stays
// 0A000: that of a set operation, of an outer query and of a RETURNING list. An expression of a row type that is not a
// whole row has its record as its value.
func (e *emitter) checkRowColumn(te *analyze.TargetEntry, q *analyze.Query) error {
	v, ok := wholeRowVar(te.Expr)
	if !ok {
		return nil // any other expression is a record value already
	}
	if q == nil || q.SetOperations != nil || v.LevelsUp != 0 {
		return unsupported("a record value as a result column")
	}
	e.frames = append(e.frames, &frame{q: q, id: 1})
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()
	_, err := e.rowColumns(v)
	return err
}

// Columns describes the result of q as Query would put it in Plan.Result, without making the plan: the
// columns of the target list of a SELECT, VALUES or set operation, and of the RETURNING list of an INSERT,
// UPDATE or DELETE, which has none without one. Describe of a prepared statement answers with it (R1).
func (r *Rewriter) Columns(ctx context.Context, q *analyze.Query) ([]Column, error) {
	e := &emitter{ctx: ctx, r: r}
	if q.CommandType == analyze.CmdSelect {
		return e.columns(q.TargetList, q)
	}
	return e.columns(q.ReturningList, nil)
}
