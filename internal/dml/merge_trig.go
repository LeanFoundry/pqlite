package dml

import (
	"context"
	"database/sql/driver"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// MergeTriggers are the triggers that fire for a MERGE (Merge). On has those of each kind of action that the statement has
// (INSERT, UPDATE, DELETE), also when none of them fires: the statement and row triggers of the event. Owner holds what is the
// statement's own, the state of the foreign keys (Write, Settle, Written), and has no trigger.
type MergeTriggers struct {
	Owner Triggers
	On    map[analyze.CmdType]Triggers
}

// statements calls f of the triggers of each kind of action in the order given: BEFORE is INSERT, UPDATE, DELETE and AFTER
// the reverse (ExecModifyTable, nodeModifyTable.c:4042-4112). A kind that the statement has no action for is not in On.
func (mt *MergeTriggers) statements(ctx context.Context, order []analyze.CmdType, f func(Triggers, context.Context) error) error {
	for _, cmd := range order {
		if t := mt.On[cmd]; t != nil {
			if err := f(t, ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// mergeRun is the rows of a MERGE with triggers, which Merge runs after the join is in the worklist: each is a statement of SQLite of
// its own, so that the code of a trigger never runs while one is open. It uses the queue and the log of the writes that Driven does.
type mergeRun struct {
	g    *driven
	m    *rewrite.Merge
	mt   *MergeTriggers
	args []mergeArgs
	// touched are the target rows that an UPDATE or DELETE has written, 24 bytes of the statement's memory each.
	touched map[int64]bool
	table   string // temp.pqlite_t, the rows that the actions wrote, if the keys are tested row by row
}

// mergeArgs are the arguments that the texts of an action take after the ones that Merge gives them.
type mergeArgs struct{ row, apply, ret []driver.Value }

// newMergeRun starts the rows of m: the queue of the AFTER ROW triggers and the log of the writes of BEFORE ROW triggers.
func newMergeRun(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, m *rewrite.Merge, params []pgtypes.Datum, mt *MergeTriggers) (*mergeRun, error) {
	r := &rewrite.Replay{Rel: m.Rel, Cmd: analyze.CmdMerge, Old: m.KeyCols}
	p := &replay{rc: rc, r: r, fn: fn, wt: rc.tempTable("t")}
	g := &driven{replay: p, t: mt.Owner, d: &rewrite.Driven{Init: m.Init}, params: params, nret: m.Cols, ev: mt.On, merging: true}
	mr := &mergeRun{g: g, m: m, mt: mt, touched: map[int64]bool{}}
	var after, before bool
	for _, t := range mt.On {
		after, before = after || t.AfterRows(), before || t.BeforeRows()
	}
	if after {
		var err error
		if g.keyed, err = p.hasForeignKeys(ctx); err != nil {
			return nil, err
		}
	}
	if err := g.start(ctx); err != nil {
		mr.close()
		return nil, err
	}
	// The sub-selects that a BEFORE ROW trigger could change what they read are evaluated, and their tables copied, as the
	// statement starts (Begin does the same).
	if err := g.initPlans(ctx); err != nil {
		mr.close()
		return nil, err
	}
	if g.keyed {
		cols := "rowid INTEGER PRIMARY KEY, tid"
		for _, n := range m.KeyCols {
			cols += ", o" + strconv.Itoa(int(n))
		}
		mr.table = p.wt
		if _, err := rc.Conn.Exec(ctx, "CREATE TEMP TABLE "+mr.table+" ("+cols+")"); err != nil {
			mr.close()
			return nil, err
		}
	}
	// Code that a BEFORE trigger runs may write target rows that a later action reaches.
	if before {
		if err := g.logWrites(ctx); err != nil {
			mr.close()
			return nil, err
		}
	}
	for _, a := range m.Acts {
		var args mergeArgs
		var err error
		if args.row, err = exec.Args(params, a.RowArgs); err != nil {
			mr.close()
			return nil, err
		}
		if args.apply, err = exec.Args(params, a.ApplyArgs); err != nil {
			mr.close()
			return nil, err
		}
		if args.ret, err = exec.Args(params, a.ReturnArgs); err != nil {
			mr.close()
			return nil, err
		}
		mr.args = append(mr.args, args)
	}
	return mr, nil
}

// close drops the tables of the rows and gives back the memory that they hold, once the statement is over.
func (mr *mergeRun) close() {
	mr.g.finish()
	if mr.table != "" {
		dropTemp(mr.g.rc, mr.table)
	}
	mr.g.rc.release(mr.g.held + touchedBytes*int64(len(mr.touched)))
}

// rows runs the rows of the worklist a batch at a time. The result has the rows of RETURNING and the number of rows written.
func (mr *mergeRun) rows(ctx context.Context) (exec.Result, error) {
	g := mr.g
	work := g.rc.tempTable("r")
	var last driver.Value = int64(0)
	for {
		ids, err := g.query(ctx, 3, "SELECT rowid, tid, act FROM "+work+" WHERE act > 0 AND rowid > ? ORDER BY rowid LIMIT "+strconv.Itoa(driveBatch), last)
		if err != nil {
			return exec.Result{}, err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			tid, _ := id[1].(int64)
			if err := mr.row(ctx, id[0].(int64), tid, int(id[2].(int64))-1); err != nil {
				return exec.Result{}, err
			}
		}
		last = ids[len(ids)-1][0]
	}
	return exec.Result{Rows: g.rows, N: g.n}, nil
}

// end is what follows the last row, as Run.End does for a statement of one kind: the foreign keys, the AFTER ROW triggers in the
// order that the rows queued them, and the AFTER STATEMENT triggers.
func (mr *mergeRun) end(ctx context.Context) error {
	g := mr.g
	if g.keyed {
		var err error
		if g.check, err = g.t.Settle(ctx); err != nil {
			return err
		}
		if err := g.fire(ctx); err != nil {
			return err
		}
		if err := g.t.Written(ctx); err != nil {
			return err
		}
	} else {
		if err := g.t.Written(ctx); err != nil {
			return err
		}
		if err := g.fire(ctx); err != nil {
			return err
		}
	}
	return mr.mt.statements(ctx, []analyze.CmdType{analyze.CmdDelete, analyze.CmdUpdate, analyze.CmdInsert}, Triggers.AfterStatement)
}

// row runs the row id of the worklist, whose target row is tid, by its action ai.
func (mr *mergeRun) row(ctx context.Context, id, tid int64, ai int) error {
	switch act := mr.m.Acts[ai]; act.Cmd {
	case analyze.CmdNothing:
		return nil
	case analyze.CmdInsert:
		return mr.insert(ctx, id, ai)
	}
	return mr.change(ctx, id, tid, ai)
}

// insert runs an INSERT action: the row in temp.pqlite_x, the BEFORE INSERT triggers, which may change it or skip it, and the write.
func (mr *mergeRun) insert(ctx context.Context, id int64, ai int) error {
	g, m := mr.g, mr.m
	conn, act, args := g.rc.Conn, m.Acts[ai], mr.args[ai]
	g.cur = id
	if _, err := conn.Exec(ctx, act.Row, append([]driver.Value{id}, args.row...)...); err != nil {
		return err
	}
	new, err := g.readNew(ctx)
	if err != nil || new == nil {
		return err
	}
	if trig := g.ev[analyze.CmdInsert]; trig.BeforeRows() {
		row, skip, err := trig.BeforeRow(ctx, nil, new)
		if err != nil || skip {
			return err
		}
		if !reflect.DeepEqual(row, new) {
			if _, err := conn.Exec(ctx, g.writeX, g.writable(row)...); err != nil {
				return err
			}
		}
	}
	err = g.t.Write(ctx, func() error {
		_, err := conn.Exec(ctx, act.Apply, args.apply...)
		return err
	})
	if err != nil {
		return mergeFailed(ctx, g.rc, m, act, 0, err)
	}
	row, err := g.rc.first(ctx, 1, "SELECT last_insert_rowid()")
	if err != nil {
		return err
	}
	return mr.wrote(ctx, id, ai, row[0].(int64), nil)
}

// change runs an UPDATE or DELETE action on the target row tid. A row that the statement or the code of a trigger has changed
// before is an error, where a BEFORE trigger that returns NULL leaves it for a later row of the worklist.
func (mr *mergeRun) change(ctx context.Context, id, tid int64, ai int) error {
	g, m := mr.g, mr.m
	conn, act, args := g.rc.Conn, m.Acts[ai], mr.args[ai]
	trig := g.ev[act.Cmd]
	g.cur = id
	if mr.touched[tid] {
		return affectedTwice()
	}
	old, err := g.one(ctx, g.readT, tid)
	if err != nil {
		return err
	}
	// A row that the code of a trigger deleted or changed: the trigger of the event reports it as a change by a trigger, the
	// action as one by an operation triggered by the statement (GetTupleForTrigger, trigger.c:3412; ExecMergeMatched).
	if old == nil {
		return mergeModified(trig.BeforeRows())
	}
	if wrote, err := g.wrote(ctx, tid); err != nil || wrote {
		if err == nil {
			err = mergeModified(trig.BeforeRows())
		}
		return err
	}
	var new []pgtypes.Datum
	if act.Cmd == analyze.CmdUpdate {
		if _, err := conn.Exec(ctx, "DELETE FROM "+g.rc.tempTable("x")); err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, act.Row, append([]driver.Value{id}, args.row...)...); err != nil {
			return err
		}
		if new, err = g.readNew(ctx); err != nil || new == nil {
			return err
		}
	}
	changed := false
	if trig.BeforeRows() {
		row, skip, err := trig.BeforeRow(ctx, old, new)
		if err != nil || skip {
			return err
		}
		cur, err := g.one(ctx, g.readT, tid)
		if err != nil {
			return err
		}
		wrote, err := g.wrote(ctx, tid)
		if err != nil {
			return err
		}
		if cur == nil || wrote || !reflect.DeepEqual(cur, old) {
			return mergeModified(false)
		}
		if changed = act.Cmd == analyze.CmdUpdate && !reflect.DeepEqual(row, new); changed {
			if _, err := conn.Exec(ctx, g.writeX, g.writable(row)...); err != nil {
				return err
			}
		}
	}
	if act.Save != "" {
		if _, err := conn.Exec(ctx, act.Save, tid); err != nil {
			return err
		}
	}
	apply, applyArgs := act.Apply, append([]driver.Value{tid}, args.apply...)
	if changed {
		apply, applyArgs = g.applyAll, []driver.Value{tid}
	}
	err = g.t.Write(ctx, func() error {
		return g.quiet(ctx, func() error {
			_, err := conn.Exec(ctx, apply, applyArgs...)
			return err
		})
	})
	if err != nil {
		return mergeFailed(ctx, g.rc, m, act, tid, err)
	}
	if err := g.rc.reserve(touchedBytes); err != nil {
		return err
	}
	mr.touched[tid] = true
	return mr.wrote(ctx, id, ai, tid, old)
}

// wrote is what follows the write of the row id of the worklist by its action ai, as the target row rowid (old is the row that an
// UPDATE or DELETE replaced): the row is counted, RETURNING gives its row, which statement_mem counts until the statement is
// done, as it does of the rows of a statement with triggers, and the AFTER ROW triggers are queued.
func (mr *mergeRun) wrote(ctx context.Context, id int64, ai int, rowid int64, old []pgtypes.Datum) error {
	g, m := mr.g, mr.m
	act := m.Acts[ai]
	g.n++
	row, err := mergeReturned(ctx, g.rc, m, act, mr.args[ai].ret, id, rowid)
	if err != nil {
		return err
	}
	if row != nil {
		n := exec.RowBytes(row)
		if err := g.rc.reserve(n); err != nil {
			return err
		}
		g.held += n
		g.rows = append(g.rows, datums(row))
	}
	if g.queue == "" {
		return nil
	}
	var new []pgtypes.Datum
	if act.Cmd != analyze.CmdDelete {
		if new, err = g.one(ctx, g.readT, rowid); err != nil {
			return err
		}
	}
	return g.enqueue(ctx, act.Cmd, rowid, old, new)
}

// mergeWritten records the row wid of the worklist, written as the target row rowid, in temp.pqlite_t as fkCheck reads it: with
// the old values of the columns that the foreign keys use, which an UPDATE or DELETE has replaced.
func (g *driven) mergeWritten(ctx context.Context, wid, rowid int64, old []pgtypes.Datum) error {
	cols, args := "rowid, tid", []driver.Value{wid, rowid}
	for _, n := range g.r.Old {
		cols += ", o" + strconv.Itoa(int(n))
		var v driver.Value
		if i := slices.Index(g.attnums, n); old != nil && i >= 0 {
			v = old[i]
		}
		args = append(args, v)
	}
	_, err := g.rc.Conn.Exec(ctx, "INSERT INTO "+g.rc.tempTable("t")+" ("+cols+") VALUES (?"+strings.Repeat(", ?", len(args)-1)+")", args...)
	return err
}

// affectedTwice is the error of a target row that a second source row matches (ExecMergeMatched, nodeModifyTable.c:3364).
func affectedTwice() error {
	e := pgerr.New(pgerr.CardinalityViolation, "MERGE command cannot affect row a second time")
	e.Hint = "Ensure that not more than one source row matches any one target row."
	return e
}

// mergeModified is the error of a target row that an operation triggered by the statement has changed or deleted: the text of
// the BEFORE trigger of the event if there is one (modifiedRow), else that of the action (ExecMergeMatched, nodeModifyTable.c:3364).
func mergeModified(trigger bool) error {
	if trigger {
		return modifiedRow()
	}
	e := pgerr.New(pgerr.TriggeredDataChangeViolation, "tuple to be updated or deleted was already modified by an operation triggered by the current command")
	e.Hint = "Consider using an AFTER trigger instead of a BEFORE trigger to propagate changes to other rows."
	return e
}
