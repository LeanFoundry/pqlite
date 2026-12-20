package rewrite

import (
	"maps"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
)

// driven sets p.Driven when the target of the INSERT, UPDATE or DELETE q has a trigger that fires for it. A row
// trigger means that the statement runs row by row in Go (dml.Driven) instead of by its Steps: the code of a trigger
// must not run while a write statement of SQLite is open (Part 0), so each row is a statement of its own, which the
// Replay describes already. What that cannot do yet is 0A000 here, where a table without triggers still has its plan.
// A WITH item (item) runs row by row for statement triggers too, which fire around its rows (PartRun), so it gets the
// RETURNING list of Driven as a statement with a row trigger does; the other statements run by their Steps then.
func (e *emitter) driven(q *analyze.Query, p *Plan, item bool) error {
	rel, err := e.resultRelation(q)
	if err != nil {
		return err
	}
	trs, err := e.r.Cat.TriggersOf(e.ctx, rel.OID)
	if err != nil {
		return err
	}
	op := map[analyze.CmdType]int16{analyze.CmdInsert: catalog.TriggerTypeInsert, analyze.CmdUpdate: catalog.TriggerTypeUpdate, analyze.CmdDelete: catalog.TriggerTypeDelete}[q.CommandType]
	// An ON CONFLICT DO UPDATE fires the triggers of the UPDATE too.
	upsert := q.OnConflict != nil && q.OnConflict.Action == analyze.OnConflictUpdate
	if upsert {
		op |= catalog.TriggerTypeUpdate
	}
	var fires, row bool
	for _, tr := range trs {
		if tr.Fires(op) {
			fires = true
			row = row || tr.Type&catalog.TriggerTypeRow != 0
		}
	}
	// A statement on a partitioned table fires the row triggers of the partition that each row goes to or is in (the table
	// itself has none: CREATE TRIGGER refuses it). An UPDATE may move a row, by its SET list assigning the partition key or by
	// a BEFORE UPDATE trigger: the triggers of INSERT and DELETE fire for that too.
	if rel.Kind == 'p' {
		keys, err := e.r.Cat.KeyAttrsBelow(e.ctx, rel.OID)
		if err != nil {
			return err
		}
		parts, err := e.r.Cat.LeavesOf(e.ctx, rel.OID)
		if err != nil {
			return err
		}
		var ptrs []*catalog.Trigger
		for _, part := range parts {
			trs, err := e.r.Cat.TriggersOf(e.ctx, part.OID)
			if err != nil {
				return err
			}
			ptrs = append(ptrs, trs...)
		}
		ev := op
		if op&catalog.TriggerTypeUpdate != 0 && (p.Replay != nil && slices.ContainsFunc(p.Replay.Set, func(n int16) bool { return slices.Contains(keys, n) }) ||
			slices.ContainsFunc(ptrs, func(tr *catalog.Trigger) bool { return tr.MovesRow() })) {
			ev |= catalog.TriggerTypeInsert | catalog.TriggerTypeUpdate | catalog.TriggerTypeDelete
		}
		if slices.ContainsFunc(ptrs, func(tr *catalog.Trigger) bool { return tr.Type&catalog.TriggerTypeRow != 0 && tr.Fires(ev) }) {
			fires, row = true, true
		}
	}
	if !fires {
		return nil
	}
	d := &Driven{Rel: rel.OID, Row: row, Upsert: upsert}
	p.Driven = d
	if q.HasModifyingCTE {
		return unsupported("a trigger on a table that a statement with a WITH item changes")
	}
	if !row && !item {
		return nil
	}
	switch r := p.Replay; {
	case !row:
		// part checks what the item needs of its Replay.
	case r == nil:
		return unsupported("a row trigger on a statement that has no row by row form")
	case r.Spool != "":
		return unsupported("a row trigger on an INSERT whose source calls a PL/pgSQL function")
	case len(r.Temps) > 0:
		return unsupported("a row trigger on a statement that calls a user function in FROM or in a sub-select")
	case r.Upsert && r.Conflict == nil:
		return unsupported("a row trigger on INSERT ... ON CONFLICT DO UPDATE")
	}
	if len(q.ReturningList) == 0 {
		return nil
	}
	trigger := "a row trigger"
	if !row {
		trigger = "a statement trigger"
	}
	if q.CommandType != analyze.CmdInsert && len(q.JoinTree.FromList) > 1 {
		return unsupported("RETURNING of a statement with a FROM or USING list on a table that has " + trigger)
	}
	f := &frame{q: q, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()
	exprs := make([]analyze.Expr, len(q.ReturningList))
	for i, te := range q.ReturningList {
		exprs[i] = te.Expr
	}
	if d.Init, err = e.returningInit(exprs, rel); err != nil {
		return err
	}
	outer := e.snap
	defer func() { e.snap = outer }() // the copies of a WITH statement are the next part's too
	snaps, err := e.returningSnaps(exprs, rel)
	if err != nil {
		return err
	}
	d.Init = append(d.Init, snaps...)
	var xs []string
	var pre []Step
	d.ReturnArgs, err = e.scopedFrom(1, func() (err error) {
		xs, pre, err = e.returning(q, f, rel)
		return err
	})
	if err != nil {
		return err
	}
	if len(pre) > 0 {
		return unsupported("a sub-select over the target table in RETURNING on a table that has " + trigger)
	}
	d.ReturningCols = strings.Join(xs, ", ")
	d.Returning = "SELECT " + d.ReturningCols + " FROM " + catalog.PhysTable(rel) + " WHERE rowid = ?1"
	return nil
}

// returningInit is the Materialize steps of the sub-selects of the expressions exprs (the RETURNING list of a statement of the
// target rel) that do not use the target row and do not read the target: PostgreSQL's InitPlan sees the tables as the statement
// found them, and the list of Driven is read after the triggers of each row, so Driven evaluates them first (R21).
func (e *emitter) returningInit(exprs []analyze.Expr, rel *catalog.Class) ([]Materialize, error) {
	p := &initPlans{rels: map[uint32]bool{rel.OID: true}}
	e.initPlans = p
	defer func() { e.initPlans = nil }()
	var err error
	for _, x := range exprs {
		analyze.Walk(x, func(x analyze.Expr) bool {
			sl, ok := x.(*analyze.SubLink)
			if !ok || err != nil || outsideRefs(sl.Subselect, 0) || queryReads(sl.Subselect, rel.OID, e.scope()) {
				return err == nil
			}
			// The text that initPlan gives for the sub-link is not used here, and its arguments are not either.
			_, err = e.scoped(func() error {
				_, err := e.initPlan(sl)
				return err
			})
			return false
		})
	}
	init := make([]Materialize, len(p.steps))
	for i, s := range p.steps {
		init[i] = s.(Materialize)
	}
	return init, err
}

// returningSnaps is the steps that copy the tables, other than the target, that a sub-select of the expressions exprs (the
// RETURNING list of a statement of the target rel) reads and that uses the row, which the list of Driven reads in place of
// the tables (e.snap): the code of a trigger may write them before the list is read for a row, and PostgreSQL's snapshot, the
// statement's command id, does not show what it wrote.
func (e *emitter) returningSnaps(exprs []analyze.Expr, rel *catalog.Class) ([]Materialize, error) {
	rels := map[uint32]bool{}
	for _, x := range exprs {
		analyze.Walk(x, func(x analyze.Expr) bool {
			if sl, ok := x.(*analyze.SubLink); ok && outsideRefs(sl.Subselect, 0) {
				readRels(sl.Subselect, rels)
			}
			return true
		})
	}
	// A table that a WITH statement has copied already is read from that copy, as the statement found it.
	outer := e.snap
	e.snap = maps.Clone(outer)
	if e.snap == nil {
		e.snap = map[uint32]string{}
	}
	var out []Materialize
	for _, relid := range slices.Sorted(maps.Keys(rels)) {
		cl, err := e.r.Cat.Class(e.ctx, relid)
		if err != nil {
			return nil, err
		}
		if _, ok := outer[relid]; ok || cl == nil || relid == rel.OID || relid < firstUserOID || cl.Kind != 'r' || cl.IsPartition || e.r.Scratch == nil {
			continue
		}
		s, err := e.preImage(relid)
		if err != nil {
			return nil, err
		}
		out = append(out, s.(Materialize))
	}
	return out, nil
}

// readRels adds to into the tables that q reads: those of its range table, and of its sub-selects and WITH items.
func readRels(q *analyze.Query, into map[uint32]bool) {
	for _, rte := range q.RTable {
		switch rte.Kind {
		case analyze.RTERelation:
			into[rte.RelID] = true
		case analyze.RTESubquery:
			readRels(rte.Subquery, into)
		}
	}
	for _, cte := range q.CTEList {
		readRels(cte.Query, into)
	}
	for _, x := range queryExprs(q) {
		analyze.Walk(x, func(n analyze.Expr) bool {
			if sl, ok := n.(*analyze.SubLink); ok {
				readRels(sl.Subselect, into)
			}
			return true
		})
	}
}
