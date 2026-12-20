package session

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// leaf is a partition whose row triggers fire for the rows of a partitioned table that a statement changes, as PostgreSQL
// fires those of the partition that a row goes to or is in (the table itself has none: CREATE TRIGGER refuses it). run
// holds them for the event of the statement, and knows nothing of the other partitions.
type leaf struct {
	cl  *catalog.Class
	run *trigRun
	// del and ins are the triggers of DELETE and INSERT of the partition, for a row that an UPDATE moves out of it or into it.
	del, ins *trigRun
	// all is that the partition takes every row (it is the only one); known is that it has been looked at.
	all, known bool
}

// leafShift is where the number of a partition is in the number of a queued trigger, and leafKind the event: 0 for run, 1
// for del and 2 for ins. Those of the partition k are (k+1)<<leafShift | kind<<leafKind | their number, which FireRow takes apart.
const (
	leafShift = 24
	leafKind  = 22
)

// after says that an AFTER ROW trigger of the partition fires for the statement.
func (l *leaf) after() bool {
	return l.run.AfterRows() || l.del != nil && l.del.AfterRows() || l.ins != nil && l.ins.AfterRows()
}

// leaves finds the partitions that hold the rows of the partitioned table, at any depth, whose row triggers fire for the event
// tgop. An UPDATE may move a row to another partition, by its SET list assigning a partition key of the tree or by a BEFORE UPDATE trigger, which fires the triggers
// of INSERT and DELETE too (moves).
func (t *trigRun) leaves(ctx context.Context, tgop int16) error {
	keys, err := t.snap.KeyAttrsBelow(ctx, t.rel.OID)
	if err != nil || keys == nil {
		return err
	}
	parts, err := t.snap.LeavesOf(ctx, t.rel.OID)
	if err != nil {
		return err
	}
	trs := make([][]*catalog.Trigger, len(parts))
	t.moves = tgop == catalog.TriggerTypeUpdate && slices.ContainsFunc(t.set, func(n int16) bool { return slices.Contains(keys, n) })
	for i, cl := range parts {
		if trs[i], err = t.snap.TriggersOf(ctx, cl.OID); err != nil {
			return err
		}
		t.moves = t.moves || tgop == catalog.TriggerTypeUpdate && slices.ContainsFunc(trs[i], func(tr *catalog.Trigger) bool { return tr.MovesRow() })
	}
	ev := tgop
	if t.moves {
		ev = catalog.TriggerTypeInsert | catalog.TriggerTypeUpdate | catalog.TriggerTypeDelete
	}
	for i, cl := range parts {
		if !slices.ContainsFunc(trs[i], func(tr *catalog.Trigger) bool { return tr.Type&catalog.TriggerTypeRow != 0 && tr.Fires(ev) }) {
			continue
		}
		l := &leaf{cl: cl}
		if l.run, err = t.s.newTrigRun(ctx, t.conn, t.fctx, cl.OID, tgop, t.op, t.set, false); err != nil {
			return err
		}
		if t.moves {
			if l.del, err = t.s.newTrigRun(ctx, t.conn, t.fctx, cl.OID, catalog.TriggerTypeDelete, "DELETE", nil, false); err != nil {
				return err
			}
			if l.ins, err = t.s.newTrigRun(ctx, t.conn, t.fctx, cl.OID, catalog.TriggerTypeInsert, "INSERT", nil, false); err != nil {
				return err
			}
		}
		t.parts = append(t.parts, l)
	}
	return nil
}

// has says that the row, of the live columns of the table, is in the partition l: its bound holds for it.
func (t *trigRun) has(ctx context.Context, l *leaf, row []pgtypes.Datum) (bool, error) {
	if !l.known {
		q, err := analyze.PartitionRouteQuery(ctx, t.snap, l.cl)
		if err != nil {
			return false, err
		}
		l.all, l.known = q == nil, true
	}
	if l.all {
		return true, nil
	}
	plan, err := t.exprPlan(ctx, l.cl.OID, func() (*analyze.Query, error) { return analyze.PartitionRouteQuery(ctx, t.snap, l.cl) })
	if err != nil {
		return false, err
	}
	params := make([]pgtypes.Datum, t.width)
	for i, a := range t.attrs {
		params[a.Num-1] = row[i]
	}
	res, err := exec.Row(&rewrite.ExecCtx{Ctx: ctx, Conn: t.conn, Fn: t.fctx, Params: params}, plan)
	if err != nil || len(res) == 0 {
		return false, err
	}
	b, _ := res[0].(int64)
	return b != 0, nil
}

// route is the number in t.parts of the partition that has the row, -1 if none of them does.
func (t *trigRun) route(ctx context.Context, row []pgtypes.Datum) (int, error) {
	for i, l := range t.parts {
		if ok, err := t.has(ctx, l, row); err != nil || ok {
			return i, err
		}
	}
	return -1, nil
}

// rowOf is the row that decides the partition: the one that is there, or that goes in.
func rowOf(old, new []pgtypes.Datum) []pgtypes.Datum {
	if old != nil {
		return old
	}
	return new
}

// partitionError is the error of the row that the BEFORE INSERT triggers of the partition l gave the key of another one
// (ExecPartitionCheckEmitError).
func (t *trigRun) partitionError(ctx context.Context, l *leaf, row []pgtypes.Datum) error {
	ns, err := t.snap.Namespace(ctx, l.cl.Namespace)
	if err != nil {
		return err
	}
	pe := pgerr.New(pgerr.CheckViolation, `new row for relation "%s" violates partition constraint`, l.cl.Name)
	pe.Detail = "Failing row contains " + dml.RowDescription(t.fctx.Env, t.attrs, row) + "."
	pe.Schema, pe.Table = ns.Name, l.cl.Name
	return pe
}

// leafBefore is BeforeRow for a partitioned table: the BEFORE ROW triggers of the partition that has the row. As in
// PostgreSQL, a row that they give another partition's key is not kept: an INSERT fails the partition constraint, and an
// UPDATE moves it (leafMove).
func (t *trigRun) leafBefore(ctx context.Context, old, new []pgtypes.Datum) ([]pgtypes.Datum, bool, error) {
	t.deleted = false
	k, err := t.route(ctx, rowOf(old, new))
	if err != nil {
		return nil, false, err
	}
	row := new
	if k >= 0 {
		l := t.parts[k]
		var skip bool
		row, skip, err = l.run.BeforeRow(ctx, old, new)
		if err != nil || skip || new == nil {
			return row, skip, err
		}
		if old == nil && len(l.run.beforeRow) > 0 {
			if ok, err := t.has(ctx, l, row); err != nil || !ok {
				if err == nil {
					err = t.partitionError(ctx, l, row)
				}
				return nil, false, err
			}
		}
	}
	if !t.moves || old == nil {
		return row, false, nil
	}
	to, err := t.route(ctx, row)
	if err != nil || to == k {
		return row, false, err
	}
	return t.leafMove(ctx, k, to, old, row)
}

// leafMove is what an UPDATE does for the row old, which the partition from of t.parts has (-1 for none that has row
// triggers), when it gives it the key of the partition to: the BEFORE DELETE triggers of from, then the BEFORE INSERT
// triggers of to, whose result must still be in to (ExecCrossPartitionUpdate). The table is one in SQLite, so the write is
// that of the UPDATE.
func (t *trigRun) leafMove(ctx context.Context, from, to int, old, row []pgtypes.Datum) ([]pgtypes.Datum, bool, error) {
	if t.upsert {
		e := pgerr.New(pgerr.FeatureNotSupported, "invalid ON UPDATE specification")
		e.Detail = "The result tuple would appear in a different partition than the original tuple."
		return nil, false, e
	}
	if from >= 0 {
		if _, skip, err := t.parts[from].del.BeforeRow(ctx, old, nil); err != nil || skip {
			return nil, skip, err
		}
	}
	if to < 0 {
		return row, false, nil
	}
	l := t.parts[to]
	moved, skip, err := l.ins.BeforeRow(ctx, nil, row)
	if err != nil {
		return nil, false, err
	}
	if skip {
		// PostgreSQL has deleted the row then, and counts none.
		t.deleted = true
		return nil, true, nil
	}
	if len(l.ins.beforeRow) > 0 {
		if ok, err := t.has(ctx, l, moved); err != nil || !ok {
			if err == nil {
				err = t.partitionError(ctx, l, moved)
			}
			return nil, false, err
		}
	}
	return moved, false, nil
}

// leafQueue is QueueRow for a partitioned table: the AFTER ROW triggers of the partition that has the row. A row that an
// UPDATE has moved queues the AFTER DELETE triggers of the old partition and the AFTER INSERT triggers of the new one, not
// AFTER UPDATE.
func (t *trigRun) leafQueue(ctx context.Context, old, new []pgtypes.Datum) ([]int64, error) {
	k, err := t.route(ctx, rowOf(old, new))
	if err != nil {
		return nil, err
	}
	to := k
	if t.moves && old != nil && new == nil {
		// The row of an UPDATE that a BEFORE INSERT trigger skipped, after the move deleted it.
		if k < 0 {
			return nil, nil
		}
		ids, err := t.parts[k].del.QueueRow(ctx, old, nil)
		for i, id := range ids {
			ids[i] = int64(k+1)<<leafShift | 1<<leafKind | id
		}
		return ids, err
	}
	if t.moves && old != nil && new != nil {
		if to, err = t.route(ctx, new); err != nil {
			return nil, err
		}
	}
	var out []int64
	add := func(k, kind int, run *trigRun, old, new []pgtypes.Datum) error {
		ids, err := run.QueueRow(ctx, old, new)
		for _, i := range ids {
			out = append(out, int64(k+1)<<leafShift|int64(kind)<<leafKind|i)
		}
		return err
	}
	switch {
	case to == k && k >= 0:
		err = add(k, 0, t.parts[k].run, old, new)
	case to != k:
		if k >= 0 {
			err = add(k, 1, t.parts[k].del, old, nil)
		}
		if err == nil && to >= 0 {
			err = add(to, 2, t.parts[to].ins, nil, new)
		}
	}
	return out, err
}

// leafKeyFirst is KeyFirst for a partitioned table.
func (t *trigRun) leafKeyFirst() []int64 {
	var out []int64
	for k, l := range t.parts {
		for kind, run := range []*trigRun{l.run, l.del, l.ins} {
			if run == nil {
				continue
			}
			for _, i := range run.KeyFirst() {
				out = append(out, int64(k+1)<<leafShift|int64(kind)<<leafKind|i)
			}
		}
	}
	return out
}

// leafFire is FireRow for a partitioned table.
func (t *trigRun) leafFire(ctx context.Context, i int64, old, new []pgtypes.Datum) error {
	l := t.parts[i>>leafShift-1]
	n := i & (1<<leafKind - 1)
	switch i >> leafKind & 3 {
	case 1:
		return l.del.FireRow(ctx, n, old, nil)
	case 2:
		return l.ins.FireRow(ctx, n, nil, new)
	}
	return l.run.FireRow(ctx, n, old, new)
}
