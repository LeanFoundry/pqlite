package dml

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// Triggers is what Driven asks of the session around the rows of a statement. A row is the values of the live columns
// of the table in the order of their attnums; old is nil for an INSERT and new is nil for a DELETE.
type Triggers interface {
	// BeforeStatement and AfterStatement fire the statement triggers of their stage.
	BeforeStatement(ctx context.Context) error
	AfterStatement(ctx context.Context) error
	// BeforeRows and AfterRows say that a BEFORE or an AFTER row trigger fires for the statement.
	BeforeRows() bool
	AfterRows() bool
	// BeforeRow fires the BEFORE ROW triggers for a row: the row to write, or skip when a trigger returned NULL.
	BeforeRow(ctx context.Context, old, new []pgtypes.Datum) (row []pgtypes.Datum, skip bool, err error)
	// Deleted says that the skip of the last BeforeRow is of an UPDATE's row that PostgreSQL has already deleted, to move it
	// to another partition, and then not inserted: the statement deletes the row and counts none.
	Deleted() bool
	// QueueRow says which AFTER ROW triggers the row queues, by the number that FireRow takes: those whose WHEN holds.
	QueueRow(ctx context.Context, old, new []pgtypes.Datum) ([]int64, error)
	// FireRow runs a queued AFTER ROW trigger.
	FireRow(ctx context.Context, trigger int64, old, new []pgtypes.Datum) error
	// Write runs the write of a row of the statement, with the foreign keys put off until Written when the code of a
	// BEFORE ROW trigger runs between the rows, and not for that code.
	Write(ctx context.Context, write func() error) error
	// KeyFirst are the AFTER ROW triggers, by the number that FireRow takes, whose names sort before the triggers that test the
	// foreign keys (RI_ConstraintTrigger_...): PostgreSQL fires them first for a row.
	KeyFirst() []int64
	// Settle stops putting the foreign keys off for the rows, and says whether the rows left a violation to look for.
	Settle(ctx context.Context) (pending bool, err error)
	// Written runs once the rows are written and before the other AFTER triggers: the foreign keys are tested then.
	Written(ctx context.Context) error
	// Updates are the triggers of the UPDATE that an ON CONFLICT DO UPDATE fires, nil if the statement is not one.
	Updates() Triggers
}

// evKey names a trigger of the queue: the AFTER ROW trigger i of the triggers of the event cmd.
type evKey struct {
	cmd analyze.CmdType
	i   int64
}

// riEvent is the trig of a row of the queue that stands for the tests of the foreign keys of a row, which PostgreSQL queues
// as AFTER triggers of the row (RI_ConstraintTrigger_...) and fires with the others in the order of their names.
const riEvent = math.MaxInt64

// driveBatch is how many rows of the worklist or of the queue of the AFTER triggers are read at once: the code of a trigger
// runs between batches, with no statement of SQLite open on the connection.
const driveBatch = 64

// Driven runs the INSERT, UPDATE or DELETE of plan row by row, from its Replay, as the code of the triggers of its
// table needs (Part 11): BEFORE STATEMENT, then for each row the BEFORE ROW triggers and the write, then the foreign keys, the
// AFTER ROW triggers in the order in which the rows queued them, and AFTER STATEMENT. The rows are those of the RETURNING list,
// which are held until then, and N is the number of rows written. Each row is a statement of SQLite of its own, so
// the code of a trigger never runs while one is open; the worklist, the row in temp.pqlite_x and the queue are temporary
// tables, which are dropped before the function returns. A row that SQLite refuses for a constraint is diagnosed where it
// stands, as the replay of a failed statement does (Replay), and the caller rolls the statement back.
// The foreign keys are the caller's: it defers them for the statement, and Written tests them.
func Driven(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, t Triggers) (exec.Result, error) {
	res, rest, err := Part(ctx, rc, fn, plan, params, t)
	if err != nil {
		return exec.Result{}, err
	}
	defer rest.Close()
	return res, rest.End(ctx)
}

// Rest is what follows the rows of a Part: the foreign keys, the AFTER ROW and the AFTER STATEMENT triggers.
type Rest struct {
	run    *Run
	t      Triggers
	closed bool
}

// End runs the rest, for the caller that has done the statement.
func (r *Rest) End(ctx context.Context) error {
	if err := r.run.End(ctx); err != nil {
		return err
	}
	if u := r.run.g.u; u != nil {
		if err := u.AfterStatement(ctx); err != nil {
			return err
		}
	}
	return r.t.AfterStatement(ctx)
}

// Close gives back what the run holds, the tables and the memory of the rows, once; the caller does so whether the
// statement succeeded or not.
func (r *Rest) Close() {
	if !r.closed {
		r.closed = true
		r.run.Close()
	}
}

// Part is Driven up to the end of the rows: it runs the statement triggers that come before them and the rows, and
// returns the rows that the RETURNING list gave with the Rest. It is for a WITH item, whose AFTER triggers fire when
// the whole statement is done. On an error the run is over.
func Part(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, t Triggers) (exec.Result, *Rest, error) {
	run, err := Begin(ctx, rc, fn, plan, params, t)
	if err != nil {
		return exec.Result{}, nil, err
	}
	g := run.g
	if err := t.BeforeStatement(ctx); err != nil {
		run.Close()
		return exec.Result{}, nil, err
	}
	if g.u != nil {
		if err := g.u.BeforeStatement(ctx); err != nil {
			run.Close()
			return exec.Result{}, nil, err
		}
	}
	if g.r.Source == "" {
		err = g.row(ctx, 1, nil)
	} else {
		err = g.each(ctx)
	}
	if err != nil {
		run.Close()
		return exec.Result{}, nil, err
	}
	return exec.Result{Rows: g.rows, N: g.n}, &Rest{run: run, t: t}, nil
}

// Run is the rows of one INSERT, UPDATE or DELETE that Driven runs, for a caller that feeds them itself and fires the
// statement triggers around them: a COPY, whose rows come one at a time (Row), where Driven reads the source of the
// plan. Begin makes it, End runs what follows the last row, and Close ends it.
type Run struct {
	g *driven
}

// Begin is the start of Driven, up to the BEFORE STATEMENT triggers.
func Begin(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, plan *rewrite.Plan, params []pgtypes.Datum, t Triggers) (*Run, error) {
	r := *plan.Replay
	u := t.Updates()
	keyed := false
	if t.AfterRows() || u != nil && u.AfterRows() {
		var err error
		if keyed, err = (&replay{rc: rc, r: &r}).hasForeignKeys(ctx); err != nil {
			return nil, err
		}
	}
	if r.Conflict != nil {
		// A row that conflicts is found by the probe, and updated by Driven, where the triggers of the UPDATE run.
		r.Apply, r.ApplyArgs = r.Conflict.Probe, nil
	}
	if r.Cmd == analyze.CmdInsert && !r.OnConflict {
		r.Apply += " RETURNING rowid" // the rowid of the row that was written, for RETURNING and the AFTER triggers
		r.OnConflict = true
	}
	// With keys to test row by row an INSERT records the rowid of each row in temp.pqlite_t, which fkCheck reads.
	p, done, err := newReplay(ctx, rc, fn, &r, keyed, false, params)
	if err != nil {
		return nil, err
	}
	g := &driven{replay: p, t: t, u: u, keyed: keyed, d: plan.Driven, params: params, nret: len(plan.Result), ev: map[analyze.CmdType]Triggers{r.Cmd: t}}
	if u != nil {
		g.ev[analyze.CmdUpdate] = u
	}
	g.end = done
	if r.Conflict != nil {
		if g.updateArgs, err = exec.Args(params, r.Conflict.UpdateArgs); err != nil {
			done()
			return nil, err
		}
	}
	if err := g.start(ctx); err != nil {
		done()
		return nil, err
	}
	if err := g.initPlans(ctx); err != nil {
		g.finish()
		done()
		return nil, err
	}
	return &Run{g}, nil
}

// Row runs the row of a plan with no source (one row of VALUES) for the parameters params.
func (r *Run) Row(ctx context.Context, params []pgtypes.Datum) error {
	g := r.g
	var err error
	if g.rowArgs, err = exec.Args(params, g.r.RowArgs); err != nil {
		return err
	}
	return g.row(ctx, 1, nil)
}

// N is the number of rows written so far.
func (r *Run) N() int64 { return r.g.n }

// End runs the AFTER ROW triggers that the rows queued, row by row in the order of their names, with the tests of the foreign keys
// of each row among them when the table has keys, and tests the foreign keys that the rows left.
func (r *Run) End(ctx context.Context) error {
	g := r.g
	if g.keyed {
		var err error
		if g.check, err = g.t.Settle(ctx); err != nil {
			return err
		}
		if err := g.fire(ctx); err != nil {
			return err
		}
		return g.t.Written(ctx)
	}
	if err := g.t.Written(ctx); err != nil {
		return err
	}
	return g.fire(ctx)
}

// Close drops the tables of the run and gives back what it holds.
func (r *Run) Close() {
	r.g.finish()
	r.g.rc.release(r.g.held) // the rows are the caller's once Driven returns
	r.g.end()
}

// driven is the state of one call of Driven: the texts that read and write the rows of the table, which are made from
// its live columns.
type driven struct {
	*replay
	t Triggers
	u Triggers // the triggers of the UPDATE of an ON CONFLICT DO UPDATE, nil if none
	// ev are the triggers of each event whose rows the statement writes: the statement's own, and for an upsert the UPDATE's
	// (u). A MERGE has one for each kind of action.
	ev map[analyze.CmdType]Triggers
	// updateArgs are the arguments of Conflict.Update after the rowid.
	updateArgs []driver.Value
	d          *rewrite.Driven
	params     []pgtypes.Datum
	nret       int // the columns of the RETURNING list
	table      string
	ncols      int
	generated  []int          // the positions of the generated columns among the ncols
	readX      string         // the row in temp.pqlite_x
	writeX     string         // puts a row there
	readT      string         // a row of the table, by rowid ?1
	readS      string         // a row of the table as the statement found it, by rowid ?1, in temp.pqlite_s; empty if none is kept
	wlog       string         // asks if the table row ?1 was written by code that a BEFORE trigger ran, in temp.pqlite_w; empty if none is kept
	applyAll   string         // an UPDATE of every column from temp.pqlite_x, by rowid ?1
	queue      string         // the temp table of the queued AFTER ROW triggers; empty if none fires
	early      map[evKey]bool // the AFTER ROW triggers that fire before the foreign keys of their row
	inits      []string       // the temp tables of Driven.Init
	rows       [][]pgtypes.Datum
	list       string // the live columns, as the texts that read the table name them
	n          int64
	attnums    []int16 // the attnums of the ncols
	cur        int64   // the row of the worklist that row runs
	keyed      bool    // the table has foreign keys and AFTER ROW triggers: the queue holds the tests of the keys of each row
	check      bool    // the rows left a violation, so the tests of the queue look for it
	held       int64   // the bytes of rows that statement_mem counts while Driven runs
	end        func()  // ends the replay that the run is part of
	// selfCascade is that a DELETE takes other rows of the table with a row, by a key of the table to itself with ON DELETE
	// CASCADE.
	selfCascade bool
	// merging is that the rows are those of a MERGE, whose actions are of every kind: the queue holds the row of the worklist as
	// the id of each event, and temp.pqlite_t the rows that the actions wrote, for the tests of the keys.
	merging bool
}

func (g *driven) start(ctx context.Context) error {
	rc, r := g.rc, g.r
	rel, err := rc.Cat.Class(ctx, r.Rel)
	if err != nil {
		return err
	}
	if rel == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", r.Rel)
	}
	attrs, err := rc.Cat.Attributes(ctx, r.Rel)
	if err != nil {
		return err
	}
	refs, err := rc.Cat.ReferencingFKs(ctx, r.Rel)
	if err != nil {
		return err
	}
	for _, fk := range refs {
		if fk.RelID != r.Rel {
			continue
		}
		switch r.Cmd {
		case analyze.CmdDelete:
			g.selfCascade = g.selfCascade || fk.DelType == 'c'
		}
	}
	var names, sets, puts []string
	for _, a := range attrs {
		if a.IsDropped {
			continue
		}
		c := catalog.PhysColumn(rel, a)
		names = append(names, c)
		g.attnums = append(g.attnums, a.Num)
		if a.Generated != 0 {
			// SQLite computes it from the other columns; a BEFORE trigger sees NULL for it in NEW.
			g.generated = append(g.generated, len(names)-1)
			continue
		}
		puts = append(puts, c+" = ?")
		sets = append(sets, c+" = (SELECT "+c+" FROM "+rc.tempTable("x")+")")
	}
	g.ncols, g.table = len(names), catalog.PhysTable(rel)
	list := strings.Join(names, ", ")
	g.readX = "SELECT " + list + " FROM " + rc.tempTable("x") + " WHERE rowid = 1"
	g.writeX = "UPDATE " + rc.tempTable("x") + " SET " + strings.Join(puts, ", ") + " WHERE rowid = 1"
	g.readT = "SELECT " + list + " FROM " + g.table + " WHERE rowid = ?1"
	g.list = list
	g.applyAll = "UPDATE " + g.table + " SET " + strings.Join(sets, ", ") + " WHERE rowid = ?1"
	if !slices.ContainsFunc(slices.Collect(maps.Values(g.ev)), Triggers.AfterRows) {
		return nil
	}
	cols := "seq INTEGER PRIMARY KEY, trig, cmd, wid"
	for _, p := range []string{"o", "n"} {
		for i := range names {
			cols += ", " + p + strconv.Itoa(i)
		}
	}
	g.queue = rc.tempTable("q")
	if _, err := rc.Conn.Exec(ctx, "CREATE TEMP TABLE "+g.queue+" ("+cols+")"); err != nil {
		return err
	}
	g.early = map[evKey]bool{}
	for cmd, t := range g.ev {
		for _, i := range t.KeyFirst() {
			g.early[evKey{cmd, i}] = true
		}
	}
	return nil
}

// initPlans evaluates the sub-selects of the RETURNING list that Driven.Init holds, and copies the tables that it names, into their
// temporary tables.
func (g *driven) initPlans(ctx context.Context) error {
	for _, m := range g.d.Init {
		args, err := exec.Args(g.params, m.Args)
		if err != nil {
			return err
		}
		g.inits = append(g.inits, m.Into)
		if m.Create != "" {
			// The copy of a table, which has its columns.
			if _, err := g.rc.Conn.Exec(ctx, m.Create); err != nil {
				return err
			}
			if _, err := g.rc.Conn.Exec(ctx, "INSERT INTO temp."+m.Into+" "+m.SQL, args...); err != nil {
				return err
			}
			continue
		}
		if _, err := g.rc.Conn.Exec(ctx, "CREATE TEMP TABLE "+m.Into+" AS "+m.SQL, args...); err != nil {
			return err
		}
	}
	return nil
}

// finish drops the queue, the log of the writes and the tables of the sub-selects.
func (g *driven) finish() {
	for _, name := range g.inits {
		dropTemp(g.rc, "temp."+name)
	}
	if g.readS != "" {
		dropTemp(g.rc, g.rc.tempTable("s"))
	}
	if g.wlog != "" {
		for _, name := range []string{"wu", "wd"} {
			g.rc.Conn.Exec(context.Background(), "DROP TRIGGER IF EXISTS "+g.rc.tempTable(name))
		}
		for _, name := range []string{"w", "wm"} {
			dropTemp(g.rc, g.rc.tempTable(name))
		}
	}
	if g.queue != "" {
		dropTemp(g.rc, g.queue)
	}
}

// each reads the source rows of the statement into temp.pqlite_r, which a row that the triggers of other rows have
// changed does not change, and then runs them by their row number, a batch at a time.
func (g *driven) each(ctx context.Context) error {
	conn, src := g.rc.Conn, g.rc.tempTable("r")
	if _, err := conn.Exec(ctx, "CREATE UNIQUE INDEX "+g.rc.scratchName("ru")+" ON "+g.rc.tempBare("r")+" (tid)"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "INSERT OR IGNORE INTO "+src+" "+g.r.Source, g.sourceArgs...); err != nil {
		return err
	}
	if g.r.Cmd != analyze.CmdInsert && g.selfCascade {
		// A key of the table to itself with ON DELETE CASCADE removes target rows, which a DELETE then takes from here
		// as the statement found them (deleteRow).
		s := g.rc.tempTable("s")
		if _, err := conn.Exec(ctx, "CREATE TEMP TABLE "+g.rc.tempBare("s")+" (tid INTEGER PRIMARY KEY, "+g.list+")"); err != nil {
			return err
		}
		g.readS = "SELECT " + g.list + " FROM " + s + " WHERE tid = ?1"
		if _, err := conn.Exec(ctx, "INSERT INTO "+s+" SELECT rowid, "+g.list+" FROM "+g.table+" WHERE rowid IN (SELECT tid FROM "+src+")"); err != nil {
			return err
		}
	}
	if g.r.Cmd != analyze.CmdInsert && g.t.BeforeRows() {
		if err := g.logWrites(ctx); err != nil {
			return err
		}
	}
	var last driver.Value = int64(0)
	for {
		ids, err := g.query(ctx, 2, "SELECT rowid, tid FROM "+src+" WHERE rowid > ? ORDER BY rowid LIMIT "+strconv.Itoa(driveBatch), last)
		if err != nil || len(ids) == 0 {
			return err
		}
		for _, id := range ids {
			if err := g.row(ctx, id[0].(int64), id[1]); err != nil {
				return err
			}
		}
		last = ids[len(ids)-1][0]
	}
}

// logWrites starts the log of the writes that the code of a BEFORE trigger makes to the table, which seen asks.
func (g *driven) logWrites(ctx context.Context) error {
	conn := g.rc.Conn
	// The writes that the code of a BEFORE trigger makes to the table are logged by SQLite triggers, whatever values
	// they leave: a target row that the statement reaches after one is an error (seen). The statement's own writes
	// are not logged (quiet), nor what their foreign key actions change.
	w, m := g.rc.tempTable("w"), g.rc.tempTable("wm")
	for _, sql := range []string{
		"CREATE TEMP TABLE " + g.rc.tempBare("w") + " (tid INTEGER PRIMARY KEY)",
		"CREATE TEMP TABLE " + g.rc.tempBare("wm") + " (quiet INTEGER)",
		"INSERT INTO " + m + " VALUES (0)",
		g.writeLog("wu", "UPDATE"),
		g.writeLog("wd", "DELETE"),
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	g.wlog = "SELECT tid FROM " + w + " WHERE tid = ?1"
	return nil
}

// writeLog is the temporary trigger that logs the rows of the table that an event of op writes, unless quiet is on.
func (g *driven) writeLog(name, op string) string {
	return "CREATE TEMP TRIGGER " + g.rc.tempBare(name) + " AFTER " + op + " ON " + g.table + " WHEN (SELECT quiet FROM " + g.rc.tempBare("wm") +
		") = 0 BEGIN INSERT OR IGNORE INTO " + g.rc.tempBare("w") + " VALUES (old.rowid); END"
}

// quiet runs the write of a row of the statement, which the log of the writes does not take.
func (g *driven) quiet(ctx context.Context, write func() error) error {
	if g.wlog == "" {
		return write()
	}
	m := g.rc.tempTable("wm")
	if _, err := g.rc.Conn.Exec(ctx, "UPDATE "+m+" SET quiet = 1"); err != nil {
		return err
	}
	err := write()
	if _, off := g.rc.Conn.Exec(context.WithoutCancel(ctx), "UPDATE "+m+" SET quiet = 0"); err == nil {
		err = off
	}
	return err
}

// query runs sql and returns all its rows, of ncols columns, which it owns. Nothing is open on the connection after it.
func (g *driven) query(ctx context.Context, ncols int, sql string, args ...driver.Value) ([][]driver.Value, error) {
	rows, err := g.rc.Conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]driver.Value
	for {
		dest := make([]driver.Value, ncols)
		if err := rows.Next(dest); err != nil {
			if err == io.EOF {
				return out, nil
			}
			return nil, err
		}
		for i, v := range dest {
			if b, ok := v.([]byte); ok {
				dest[i] = append([]byte(nil), b...)
			}
		}
		out = append(out, dest)
	}
}

// one is the row of sql, nil if it has none.
func (g *driven) one(ctx context.Context, sql string, args ...driver.Value) ([]pgtypes.Datum, error) {
	rows, err := g.query(ctx, g.ncols, sql, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return datums(rows[0]), nil
}

// readNew is the row in temp.pqlite_x as a BEFORE trigger sees it as NEW: the generated columns are NULL, as PostgreSQL
// computes them after the triggers.
func (g *driven) readNew(ctx context.Context) ([]pgtypes.Datum, error) {
	row, err := g.one(ctx, g.readX)
	if row != nil {
		for _, i := range g.generated {
			row[i] = nil
		}
	}
	return row, err
}

// writable is the values of row that writeX takes: those of the columns that are not generated.
func (g *driven) writable(row []pgtypes.Datum) []driver.Value {
	out := make([]driver.Value, 0, len(row))
	for i, v := range row {
		if !slices.Contains(g.generated, i) {
			out = append(out, v)
		}
	}
	return out
}

// datums is a row of SQLite as the triggers see it, and values the other way round.
func datums(row []driver.Value) []pgtypes.Datum {
	out := make([]pgtypes.Datum, len(row))
	for i, v := range row {
		out[i] = v
	}
	return out
}

func values(row []pgtypes.Datum) []driver.Value {
	out := make([]driver.Value, len(row))
	for i, v := range row {
		out[i] = v
	}
	return out
}

// row runs the row id of temp.pqlite_r, whose target row is tid for an UPDATE or a DELETE (replay.row does the same).
func (g *driven) row(ctx context.Context, id int64, tid driver.Value) error {
	conn, r := g.rc.Conn, g.r
	g.cur = id
	if r.Cmd == analyze.CmdDelete {
		return g.deleteRow(ctx, tid)
	}
	args := g.rowArgs
	if r.Source != "" {
		args = append([]driver.Value{id}, args...)
	}
	if r.Cmd == analyze.CmdUpdate {
		// The row of the worklist may be gone, taken by the trigger of an earlier row.
		if _, err := conn.Exec(ctx, "DELETE FROM "+g.rc.tempTable("x")); err != nil {
			return err
		}
	}
	if r.Row != "" {
		if _, err := conn.Exec(ctx, r.Row, args...); err != nil {
			return err
		}
	}
	var old []pgtypes.Datum
	if r.Cmd == analyze.CmdUpdate {
		var err error
		if old, err = g.one(ctx, g.readT, tid); err != nil || old == nil {
			return g.gone(err)
		}
		if err := g.seen(ctx, tid); err != nil {
			return err
		}
	}
	new, err := g.readNew(ctx)
	if err != nil || new == nil {
		return err
	}
	changed := false
	if g.t.BeforeRows() {
		row, skip, err := g.t.BeforeRow(ctx, old, new)
		if err == nil && skip && g.t.Deleted() {
			return g.removed(ctx, tid, old)
		}
		if err != nil || skip {
			return err
		}
		if r.Cmd == analyze.CmdUpdate {
			if err := g.untouched(ctx, tid, old); err != nil {
				return err
			}
		}
		if changed = !reflect.DeepEqual(row, new); changed {
			if _, err := conn.Exec(ctx, g.writeX, g.writable(row)...); err != nil {
				return err
			}
		}
	}
	var rowid int64
	if r.Conflict != nil {
		return g.upsert(ctx)
	}
	if r.Cmd == analyze.CmdInsert {
		var written bool
		err = g.t.Write(ctx, func() (err error) {
			rowid, written, err = g.apply(ctx, g.applyArgs)
			return err
		})
		if !written && err == nil {
			return nil // ON CONFLICT DO NOTHING left the row out
		}
	} else {
		rowid = tid.(int64)
		apply, applyArgs := r.Apply, append([]driver.Value{tid}, g.applyArgs...)
		if changed {
			apply, applyArgs = g.applyAll, []driver.Value{tid}
		}
		err = g.t.Write(ctx, func() error {
			return g.quiet(ctx, func() error {
				_, err := conn.Exec(ctx, apply, applyArgs...)
				return err
			})
		})
	}
	if err != nil {
		return g.refused(ctx, err, tid)
	}
	g.n++
	if err := g.returning(ctx, rowid); err != nil {
		return err
	}
	if g.queue == "" {
		return nil
	}
	if new, err = g.one(ctx, g.readT, rowid); err != nil {
		return err
	}
	return g.enqueue(ctx, r.Cmd, rowid, old, new)
}

// removed is row for an UPDATE whose row the BEFORE triggers moved to a partition that skipped it: the row is deleted, its
// AFTER DELETE triggers are queued, and it is neither counted nor returned.
func (g *driven) removed(ctx context.Context, tid driver.Value, old []pgtypes.Datum) error {
	err := g.t.Write(ctx, func() error {
		return g.quiet(ctx, func() error {
			_, err := g.rc.Conn.Exec(ctx, "DELETE FROM "+g.table+" WHERE rowid = ?1", tid)
			return err
		})
	})
	if err != nil {
		return g.refused(ctx, err, tid)
	}
	if g.queue == "" {
		return nil
	}
	return g.enqueue(ctx, g.r.Cmd, tid.(int64), old, nil)
}

// upsert writes the row in temp.pqlite_x, which the BEFORE INSERT triggers have seen, of an INSERT ... ON CONFLICT DO UPDATE.
// The probe inserts it, or finds the row that it conflicts with (the rowid is pgfunc.UpsertState.Probe) and leaves it
// alone: DO UPDATE then runs here, as an UPDATE does for a row: the row that its SET list makes, the BEFORE UPDATE triggers,
// which may change it, the write of the row that they gave, and the AFTER UPDATE triggers, queued. The AFTER INSERT triggers
// are for the row that was inserted (ExecOnConflictUpdate, nodeModifyTable.c:2700).
func (g *driven) upsert(ctx context.Context) error {
	conn, r := g.rc.Conn, g.r
	g.fn.Upsert.Probe = 0
	var rowid int64
	var written bool
	err := g.t.Write(ctx, func() (err error) {
		rowid, written, err = g.apply(ctx, nil)
		return err
	})
	if err != nil {
		return g.refused(ctx, err, nil)
	}
	if written {
		// A trigger that deleted the highest rowid lets the new row have one that is not above the mark of the statement.
		if rowid <= g.fn.Upsert.Mark {
			if err := g.fn.UpsertSee(rowid); err != nil {
				return err
			}
		}
		g.n++
		if err := g.returning(ctx, rowid); err != nil {
			return err
		}
		if g.queue == "" {
			return nil
		}
		new, err := g.one(ctx, g.readT, rowid)
		if err != nil {
			return err
		}
		return g.enqueue(ctx, analyze.CmdInsert, rowid, nil, new)
	}
	if rowid = g.fn.Upsert.Probe; rowid == 0 {
		return nil
	}
	// The existing row, changed as DO UPDATE says unless its WHERE is false.
	n, err := conn.Exec(ctx, r.Conflict.Update, append([]driver.Value{rowid}, g.updateArgs...)...)
	if err != nil || n == 0 {
		return err
	}
	old, err := g.one(ctx, g.readT, rowid)
	if err != nil || old == nil {
		return err
	}
	new, err := g.readNew(ctx)
	if err != nil || new == nil {
		return err
	}
	if g.u != nil && g.u.BeforeRows() {
		row, skip, err := g.u.BeforeRow(ctx, old, new)
		if err != nil || skip {
			return err
		}
		if err := g.untouched(ctx, rowid, old); err != nil {
			return err
		}
		if !reflect.DeepEqual(row, new) {
			if _, err := conn.Exec(ctx, g.writeX, g.writable(row)...); err != nil {
				return err
			}
		}
	}
	err = g.t.Write(ctx, func() error {
		_, err := conn.Exec(ctx, g.applyAll, rowid)
		return err
	})
	if err != nil {
		return g.refusedAs(ctx, err, &rowid, nil)
	}
	if err := g.fn.UpsertSee(rowid); err != nil {
		return err
	}
	g.n++
	if err := g.returning(ctx, rowid); err != nil {
		return err
	}
	if g.queue == "" {
		return nil
	}
	if new, err = g.one(ctx, g.readT, rowid); err != nil {
		return err
	}
	return g.enqueue(ctx, analyze.CmdUpdate, rowid, old, new)
}

// deleteRow is row for a DELETE of the target row tid. A row that the cascade of a key of the table to itself has taken
// is a row of the statement all the same, as PostgreSQL's cascade runs when the statement is done: it is the row that the
// statement found (readS), and is counted, returned and queued for the AFTER triggers, and not deleted again.
func (g *driven) deleteRow(ctx context.Context, tid driver.Value) error {
	old, err := g.one(ctx, g.readT, tid)
	if err != nil {
		return err
	}
	cascaded := old == nil && g.selfCascade
	if cascaded {
		if old, err = g.one(ctx, g.readS, tid); err != nil {
			return err
		}
	}
	if old == nil {
		return g.gone(nil)
	}
	if !cascaded {
		if err := g.seen(ctx, tid); err != nil {
			return err
		}
	}
	if g.t.BeforeRows() {
		if _, skip, err := g.t.BeforeRow(ctx, old, nil); err != nil || skip {
			return err
		}
		if !cascaded {
			if err := g.untouched(ctx, tid, old); err != nil {
				return err
			}
		}
	}
	// The row that RETURNING shows is the one that the statement deletes.
	if cascaded {
		err = g.returningFound(ctx, tid.(int64))
	} else {
		err = g.returning(ctx, tid.(int64))
	}
	if err != nil {
		return err
	}
	if !cascaded {
		var n int64
		err = g.t.Write(ctx, func() error {
			return g.quiet(ctx, func() (err error) {
				n, err = g.rc.Conn.Exec(ctx, g.r.Apply, tid)
				return err
			})
		})
		if err != nil {
			return g.refused(ctx, err, tid)
		}
		if n == 0 {
			return modifiedRow()
		}
	}
	g.n++
	if g.queue == "" {
		return nil
	}
	return g.enqueue(ctx, analyze.CmdDelete, tid.(int64), old, nil)
}

// modifiedRow is the error of a row that an operation triggered by the statement has changed or deleted, which the
// statement then updates or deletes (GetTupleForTrigger, trigger.c:3412: a BEFORE trigger reports it as an update, also
// of a delete).
func modifiedRow() error {
	e := pgerr.New(pgerr.TriggeredDataChangeViolation, "tuple to be updated was already modified by an operation triggered by the current command")
	e.Hint = "Consider using an AFTER trigger instead of a BEFORE trigger to propagate changes to other rows."
	return e
}

// gone is the result of a target row of the worklist that is not in the table: err if there is one, else the error of
// a row that the code of a BEFORE trigger deleted.
func (g *driven) gone(err error) error {
	if err != nil || !g.t.BeforeRows() {
		return err
	}
	return modifiedRow()
}

// seen is nil if the target row tid is as the statement found it, and the error of modifiedRow if the code of a BEFORE
// trigger has written to it, also with the values that it had (ExecUpdate and ExecDelete, TM_SelfModified).
func (g *driven) seen(ctx context.Context, tid driver.Value) error {
	if wrote, err := g.wrote(ctx, tid); err != nil || wrote {
		if err == nil {
			err = modifiedRow()
		}
		return err
	}
	return nil
}

// wrote says that the code of a BEFORE trigger has written to the target row tid, which the log of the writes tells.
func (g *driven) wrote(ctx context.Context, tid driver.Value) (bool, error) {
	if g.wlog == "" {
		return false, nil
	}
	rows, err := g.query(ctx, 1, g.wlog, tid)
	return len(rows) > 0, err
}

// untouched is nil if the row tid of the table is as it was when the BEFORE triggers were given it, and the error of
// modifiedRow if their code has changed or deleted it. A write that leaves the values as they were is seen only when the
// writes are logged (an UPDATE or DELETE).
func (g *driven) untouched(ctx context.Context, tid driver.Value, old []pgtypes.Datum) error {
	cur, err := g.one(ctx, g.readT, tid)
	if err != nil {
		return err
	}
	if cur == nil || !reflect.DeepEqual(cur, old) {
		return modifiedRow()
	}
	return g.seen(ctx, tid)
}

// refused is the error of a row that SQLite did not write: a constraint is diagnosed on the row in temp.pqlite_x, as the
// replay of a failed statement does, and the error that SQLite gave stands if the diagnosis finds none.
func (g *driven) refused(ctx context.Context, err error, tid driver.Value) error {
	if g.r.Cmd == analyze.CmdDelete {
		return err
	}
	var self *int64
	if g.r.Cmd == analyze.CmdUpdate {
		rowid := tid.(int64)
		self = &rowid
	}
	exclude := make(map[uint32]bool, len(g.r.Arbiters))
	for _, id := range g.r.Arbiters {
		exclude[id] = true
	}
	return g.refusedAs(ctx, err, self, exclude)
}

// refusedAs is refused with the row that the diagnosis takes for the old one, and the unique indexes that it leaves out.
// DO UPDATE diagnoses the row that it makes as an UPDATE of the existing row, with every index tested.
func (g *driven) refusedAs(ctx context.Context, err error, self *int64, exclude map[uint32]bool) error {
	var ce *sqlitex.ConstraintError
	if !errors.As(err, &ce) {
		return err
	}
	if found := diagnose(ctx, g.rc, g.r.Rel, g.r.Part, self, exclude); found != nil {
		return found
	}
	return err
}

// returning keeps the row of the RETURNING list of the table row rowid.
func (g *driven) returning(ctx context.Context, rowid int64) error {
	return g.keep(ctx, g.d.Returning, rowid)
}

// returningFound is returning for a row that is no longer in the table: the list is read from the row as the statement found it
// (readS), where the columns of the table keep their names.
func (g *driven) returningFound(ctx context.Context, rowid int64) error {
	return g.keep(ctx, "SELECT "+g.d.ReturningCols+" FROM "+g.rc.tempTable("s")+" AS "+g.table+" WHERE tid = ?1", rowid)
}

// keep runs the text sql of the RETURNING list for the row rowid and keeps the row that it gives.
func (g *driven) keep(ctx context.Context, sql string, rowid int64) error {
	if g.d.Returning == "" {
		return nil
	}
	// The statement's own parameters follow the rowid.
	args, err := exec.Args(g.params, g.d.ReturnArgs)
	if err != nil {
		return err
	}
	rows, err := g.query(ctx, g.nret, sql, append([]driver.Value{rowid}, args...)...)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		n := exec.RowBytes(rows[0])
		if err := g.rc.reserve(n); err != nil {
			return err
		}
		g.held += n
		g.rows = append(g.rows, datums(rows[0]))
	}
	return nil
}

// enqueue queues the AFTER ROW triggers that the row fires, with the row as it is now: the table changes under them. rowid is
// the row's rowid in the table. cmd is the event of the row: the statement's own, or that of the UPDATE of a DO UPDATE, or
// the action of a MERGE, whose triggers the queue holds with it. With keys to test (keyed) the row also queues the test of its
// keys, riEvent, at the place that RI_ConstraintTrigger_ has among the names of its triggers.
func (g *driven) enqueue(ctx context.Context, cmd analyze.CmdType, rowid int64, old, new []pgtypes.Datum) error {
	trigs, err := g.ev[cmd].QueueRow(ctx, old, new)
	if err != nil || len(trigs) == 0 && !g.keyed {
		return err
	}
	wid := g.cur
	switch {
	case g.merging:
		if g.keyed {
			if err := g.mergeWritten(ctx, wid, rowid, old); err != nil {
				return err
			}
		}
	case g.r.Cmd == analyze.CmdInsert:
		wid = g.n
		if g.keyed {
			if err := g.written(ctx, wid, rowid, cmd == analyze.CmdUpdate, old); err != nil {
				return err
			}
		}
	}
	var events []int64
	for _, tr := range trigs {
		if g.keyed && !g.early[evKey{cmd, tr}] && !slices.Contains(events, riEvent) {
			events = append(events, riEvent)
		}
		events = append(events, tr)
	}
	if g.keyed && !slices.Contains(events, riEvent) {
		events = append(events, riEvent)
	}
	marks := strings.Repeat(", ?", 2*g.ncols)
	insert := "INSERT INTO " + g.queue + " VALUES (NULL, ?, ?, ?" + marks + ")"
	for _, ev := range events {
		args := make([]driver.Value, 3, 3+2*g.ncols)
		args[0], args[1], args[2] = ev, int64(cmd), wid
		for _, row := range [][]pgtypes.Datum{old, new} {
			if row == nil || ev == riEvent {
				row = make([]pgtypes.Datum, g.ncols)
			}
			args = append(args, values(row)...)
		}
		if _, err := g.rc.Conn.Exec(ctx, insert, args...); err != nil {
			return err
		}
	}
	return nil
}

// written records the INSERT row wid, written as the table's row rowid, in temp.pqlite_t as the replay does for the keys
// (fkCheck): an update of a DO UPDATE also holds the old values of the columns that the keys use.
func (g *driven) written(ctx context.Context, wid, rowid int64, update bool, old []pgtypes.Datum) error {
	cols, args := "rowid, tid", []driver.Value{wid, rowid}
	if update {
		cols += ", upd"
		args = append(args, int64(1))
		for _, n := range g.r.Old {
			cols += ", o" + strconv.Itoa(int(n))
			var v driver.Value
			if i := slices.Index(g.attnums, n); i >= 0 {
				v = old[i]
			}
			args = append(args, v)
		}
	}
	_, err := g.rc.Conn.Exec(ctx, "INSERT INTO "+g.rc.tempTable("t")+" ("+cols+") VALUES (?"+strings.Repeat(", ?", len(args)-1)+")", args...)
	return err
}

// keys tests the foreign keys of the row wid of the worklist, as the AFTER triggers of PostgreSQL that queued for it do. A MERGE
// tests the row as the kind of action cmd that wrote it, from the rows of the actions that temp.pqlite_t holds.
func (g *driven) keys(ctx context.Context, cmd analyze.CmdType, wid int64) error {
	p := g.replay
	if g.merging {
		r := *p.r
		r.Cmd, r.Upsert = cmd, false
		p = &replay{rc: p.rc, r: &r, fn: p.fn, wt: p.rc.tempTable("t")}
	}
	p.done, p.exact = wid, true
	return p.fkCheck(ctx)
}

// fire runs the queued AFTER ROW triggers in the order that the rows queued them, a batch at a time, and the tests of the keys
// of a row where it queued them, if the rows left a violation to look for.
func (g *driven) fire(ctx context.Context) error {
	if g.queue == "" {
		return nil
	}
	var last driver.Value = int64(0)
	for {
		batch, err := g.query(ctx, 4+2*g.ncols, "SELECT * FROM "+g.queue+" WHERE seq > ? ORDER BY seq LIMIT "+strconv.Itoa(driveBatch), last)
		if err != nil || len(batch) == 0 {
			return err
		}
		for _, ev := range batch {
			var old, new []pgtypes.Datum
			trig, cmd := ev[1].(int64), analyze.CmdType(ev[2].(int64))
			if trig == riEvent {
				if g.check {
					if err := g.keys(ctx, cmd, ev[3].(int64)); err != nil {
						return err
					}
				}
				continue
			}
			if cmd != analyze.CmdInsert {
				old = datums(ev[4 : 4+g.ncols])
			}
			if cmd != analyze.CmdDelete {
				new = datums(ev[4+g.ncols:])
			}
			if err := g.ev[cmd].FireRow(ctx, trig, old, new); err != nil {
				return err
			}
		}
		last = batch[len(batch)-1][0]
	}
}
