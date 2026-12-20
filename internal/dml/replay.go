package dml

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// Replay runs the INSERT, UPDATE or DELETE that r describes again, one row at a time, after SQLite rejected a row of
// it for a constraint, and returns the error that PostgreSQL reports for that row (diagnose). If the failure was a
// foreign key (fkFailed), or the statement is an UPDATE or DELETE, whose RESTRICT action SQLite refuses at the row,
// PostgreSQL's executor has tested the other constraints of every row first, and the foreign keys follow at the end
// of the statement (P10): the loop runs to its end, with the foreign keys deferred, and fkCheck reports the first row
// that breaks one. Replay returns nil if it finds no error: a row is applied that SQLite had refused, or the constraint
// is one that diagnose and fkCheck do not test. The caller then reports the error of the statement. An INSERT with ON CONFLICT
// leaves out of the diagnosis of its proposed row the unique indexes in Arbiters, and a DO UPDATE starts the check of D5 anew.
// A row that DO UPDATE fails to change is diagnosed as the row that it would make, with every unique index tested, and
// for the foreign keys it is an UPDATE of that row (old, in the table of the rows that were written).
//
// The replay is diagnostic only. It writes rows into the table and the caller rolls them back to the savepoint
// that holds the statement, which also undoes its temporary tables; Replay drops them on every exit all the
// same. fn is the function context of the statement, which Conn.Data holds while the replay runs (R31). The
// rows are never sent to the client.
//
// An INSERT source that does not read the target is read one row at a time, so the replay evaluates, and a nextval of it
// draws, no row after the failing one. One that reads the target is read to the end before the first row is
// inserted (R11), which is the one difference from PostgreSQL: a later row's error, or its draws, come first. The
// source of an UPDATE or DELETE always reads the target and so is read to the end, with the SET list evaluated for every row,
// and so is the source of a statement that failed on a foreign key, which needs the rowid of every row that it inserted.
//
// params are the values of the statement's parameters $1, $2 and so on. Each text of r is run with the row id, where it
// takes one as ?1, and then the values that its ArgRefs name.
func Replay(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, r *rewrite.Replay, fkFailed bool, params []pgtypes.Datum) error {
	p, done, err := newReplay(ctx, rc, fn, r, fkFailed, true, params)
	if err != nil {
		return err
	}
	defer done()
	// One row of VALUES has no source: the replay gives it the row number 1.
	if r.Source == "" {
		_, err = p.row(ctx, 1, nil)
	} else if r.Materialize || fkFailed {
		err = p.materialized(ctx)
	} else {
		err = p.streamed(ctx)
	}
	if err != nil {
		return err
	}
	if !p.stopped && (fkFailed || r.Cmd != analyze.CmdInsert) {
		return p.fkCheck(ctx)
	}
	return nil
}

// newReplay is the start of a replay of r: the arguments that its texts take, and the temporary tables that it
// uses, which done drops, with everything else that it set up (Conn.Data, the deferral of the foreign keys). deferKeys says
// that the replay defers the foreign keys itself (see Replay); dml.Driven leaves that to its caller.
func newReplay(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, r *rewrite.Replay, fkFailed, deferKeys bool, params []pgtypes.Datum) (p *replay, done func(), err error) {
	saved := rc.Conn.Data
	rc.Conn.Data = fn
	var undo []func()
	finish := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		rc.Conn.Data = saved
	}
	done = finish
	defer func() {
		if err != nil {
			finish() // not done, which the return of the error has set to nil
		}
	}()
	drop := func(table string) {
		undo = append(undo, func() { dropTemp(rc, table) })
	}
	p = &replay{rc: rc, r: r, fn: fn, fk: fkFailed}
	if p.sourceArgs, err = exec.Args(params, r.SourceArgs); err != nil {
		return nil, nil, err
	}
	if p.rowArgs, err = exec.Args(params, r.RowArgs); err != nil {
		return nil, nil, err
	}
	if p.applyArgs, err = exec.Args(params, r.ApplyArgs); err != nil {
		return nil, nil, err
	}
	if p.updatedArgs, err = exec.Args(params, r.UpdatedArgs); err != nil {
		return nil, nil, err
	}
	// A row may refer to a row that the statement inserts later, and a parent row may go together with the child
	// that refers to it. PostgreSQL tests foreign keys after the statement, so a row that fails one is no reason
	// to stop the replay, which PRAGMA defer_foreign_keys gives: turned OFF, it drops the violations that are
	// still pending, all of the transaction's: the caller's rollback to its savepoint puts them back, which is why
	// this does not use Conn.DeferForeignKeys, as a statement that goes on does.
	if deferKeys {
		has, err := p.hasForeignKeys(ctx)
		if err != nil {
			return nil, nil, err
		}
		if has {
			if _, err := rc.Conn.Exec(ctx, "PRAGMA defer_foreign_keys=ON"); err != nil {
				return nil, nil, err
			}
			undo = append(undo, func() { rc.Conn.Exec(context.WithoutCancel(ctx), "PRAGMA defer_foreign_keys=OFF") })
		}
	}
	if r.Upsert {
		cl, err := rc.Cat.Class(ctx, r.Rel)
		if err != nil {
			return nil, nil, err
		}
		if cl == nil {
			return nil, nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", r.Rel)
		}
		if err := rewrite.StartUpsert(ctx, rc.Conn, fn, catalog.PhysTable(cl)); err != nil {
			return nil, nil, err
		}
	}
	sc := rc.tempTable("x")
	td := rc.tempTable("t")
	src := rc.tempTable("r")
	if r.Cmd != analyze.CmdDelete {
		create, err := ddl.ScratchDDL(ctx, rc.Cat, r.Rel, sc)
		if err != nil {
			return nil, nil, err
		}
		if _, err := rc.Conn.Exec(ctx, create); err != nil {
			return nil, nil, err
		}
		drop(sc)
	}
	if fkFailed && r.Cmd == analyze.CmdInsert {
		cols := "tid"
		if r.Upsert {
			cols += ", upd"
			for _, n := range r.Old {
				cols += ", o" + strconv.Itoa(int(n))
			}
		}
		if _, err := rc.Conn.Exec(ctx, "CREATE TEMP TABLE "+td+" ("+cols+")"); err != nil {
			return nil, nil, err
		}
		drop(td)
	}
	if r.Source != "" {
		if _, err := rc.Conn.Exec(ctx, "CREATE TEMP TABLE "+src+" ("+r.Cols+")"); err != nil {
			return nil, nil, err
		}
		drop(src)
	}
	return p, done, nil
}

// leftSeq numbers the names that dropTemp gives to a table that stays.
var leftSeq atomic.Uint64

// scratchName is a name in the temp schema for an object that no earlier call has used, whose table dropTemp may have left.
func (c *Ctx) scratchName(base string) string {
	return "temp.pqlite_n" + strconv.Itoa(c.TempDepth) + "_" + base + strconv.FormatUint(leftSeq.Add(1), 10)
}

// dropTemp drops the temporary table name (with its schema). Where SQLite cannot, because another statement of the connection
// is reading (a function that the statement calls for each row), it renames the table, so that the next call finds the name
// free, and tells rc.Left, whose caller drops what stays when that statement is over.
func dropTemp(rc *Ctx, name string) {
	ctx := context.Background()
	if _, err := rc.Conn.Exec(ctx, "DROP TABLE IF EXISTS "+name); err == nil {
		return
	}
	if _, err := rc.Conn.Exec(ctx, "ALTER TABLE "+name+" RENAME TO "+strings.TrimPrefix(rc.scratchName("g"), "temp.")); err == nil && rc.Left != nil {
		rc.Left()
	}
}

// hasForeignKeys says that the target has a foreign key, or that one references it.
func (p *replay) hasForeignKeys(ctx context.Context) (bool, error) {
	cons, err := p.rc.Cat.ConstraintsOf(ctx, p.r.Rel)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'f' }) {
		return true, nil
	}
	refs, err := p.rc.Cat.ReferencingFKs(ctx, p.r.Rel)
	return len(refs) > 0, err
}

// replay is the state of one call of Replay. fk says that the statement failed on a foreign key. done is the last
// row of temp.pqlite_r that was applied. stopped says that the loop ended at a row that failed. The args are the values
// that the ArgRefs of the texts of r name.
type replay struct {
	rc                                          *Ctx
	r                                           *rewrite.Replay
	fn                                          *pgfunc.Ctx
	fk                                          bool
	done                                        int64
	stopped                                     bool
	exact                                       bool   // fkCheck tests the row done only, and not the rows up to it
	wt                                          string // the table of the rows that were written, if it is not by the command (MERGE)
	sourceArgs, rowArgs, applyArgs, updatedArgs []driver.Value
}

// row replays the row id of temp.pqlite_r, whose target row is tid: the new row in temp.pqlite_x, which Row
// replaces as its row 1, then its change to the table. The rowid that an INSERT writes goes into temp.pqlite_t when the
// foreign keys need it.
// The row that the replay stops at is the one that fails: stop is true, and err is what diagnose found.
func (p *replay) row(ctx context.Context, id int64, tid driver.Value) (stop bool, err error) {
	conn := p.rc.Conn
	args, apply := p.rowArgs, p.applyArgs
	if p.r.Source != "" {
		args = append([]driver.Value{id}, args...)
	}
	if p.r.Cmd != analyze.CmdInsert {
		apply = append([]driver.Value{tid}, apply...)
	}
	if p.r.Row != "" {
		if _, err := conn.Exec(ctx, p.r.Row, args...); err != nil {
			return false, err
		}
	}
	if p.fn.Upsert != nil {
		p.fn.Upsert.Hit = nil
	}
	rowid, written, err := p.apply(ctx, apply)
	var ce *sqlitex.ConstraintError
	if errors.As(err, &ce) {
		p.stopped = true
		if p.r.Cmd == analyze.CmdDelete {
			return true, nil
		}
		var self *int64
		if p.r.Cmd == analyze.CmdUpdate {
			rowid := tid.(int64)
			self = &rowid
		}
		exclude := make(map[uint32]bool, len(p.r.Arbiters))
		for _, id := range p.r.Arbiters {
			exclude[id] = true
		}
		// DO UPDATE found the existing row and failed to change it: that row, as the SET list would make it, is
		// diagnosed like an UPDATE's, with no index left out, and not the proposed one.
		if hit := p.hit(); hit != nil {
			existing := hit[0].(int64)
			if _, err := conn.Exec(ctx, p.r.Updated, append([]driver.Value{existing}, p.updatedArgs...)...); err != nil {
				return false, err
			}
			self, exclude = &existing, nil
		}
		return true, diagnose(ctx, p.rc, p.r.Rel, p.r.Part, self, exclude)
	}
	if err != nil {
		return false, err
	}
	if p.fk && p.r.Cmd == analyze.CmdInsert {
		if err := p.record(ctx, id, rowid, written); err != nil {
			return false, err
		}
	}
	p.done = id
	return false, nil
}

// apply runs Apply with args. An INSERT with ON CONFLICT answers with the rowid of the row that it wrote, as written,
// and with none if it wrote no row.
func (p *replay) apply(ctx context.Context, args []driver.Value) (rowid int64, written bool, err error) {
	if !p.r.OnConflict {
		_, err = p.rc.Conn.Exec(ctx, p.r.Apply, args...)
		return 0, false, err
	}
	rows, err := p.rc.Conn.Query(ctx, p.r.Apply, args...)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	for {
		if err := rows.Next(dest); err != nil {
			if err == io.EOF {
				return rowid, written, nil
			}
			return 0, false, err
		}
		rowid, written = dest[0].(int64), true
	}
}

// hit is the arguments of the -45 call of the row that DO UPDATE changed last (the rowid, then the old values of
// Replay.Old), nil if it changed none.
func (p *replay) hit() []pgtypes.Datum {
	if p.fn.Upsert == nil {
		return nil
	}
	return p.fn.Upsert.Hit
}

// record records the row id of temp.pqlite_r in temp.pqlite_t, with the rowid that its INSERT wrote: the one that
// SQLite last inserted, or with ON CONFLICT the one that Apply returned, none for a row that DO NOTHING or a WHERE that
// is false skipped. A row that DO UPDATE updated has its old values too.
func (p *replay) record(ctx context.Context, id, rowid int64, written bool) error {
	conn := p.rc.Conn
	td := p.rc.tempTable("t")
	var err error
	switch hit := p.hit(); {
	case !p.r.OnConflict:
		_, err = conn.Exec(ctx, "INSERT INTO "+td+" (rowid, tid) VALUES (?, last_insert_rowid())", id)
	case !written:
	case hit == nil:
		_, err = conn.Exec(ctx, "INSERT INTO "+td+" (rowid, tid) VALUES (?, ?)", id, rowid)
	default:
		cols := "rowid, tid, upd"
		for _, n := range p.r.Old {
			cols += ", o" + strconv.Itoa(int(n))
		}
		args := []driver.Value{id, hit[0], int64(1)}
		for _, v := range hit[1:] {
			args = append(args, v)
		}
		_, err = conn.Exec(ctx, "INSERT INTO "+td+" ("+cols+") VALUES (?"+strings.Repeat(", ?", len(args)-1)+")", args...)
	}
	return err
}

// materialized reads Source into temp.pqlite_r first and then replays its rows in rowid order. A target row that
// Source finds twice is its first row only, as PostgreSQL's UPDATE and DELETE leave the later matches (tid is
// unique; an INSERT's is NULL).
func (p *replay) materialized(ctx context.Context) error {
	conn := p.rc.Conn
	src := p.rc.tempTable("r")
	if _, err := conn.Exec(ctx, "CREATE UNIQUE INDEX "+p.rc.scratchName("ru")+" ON "+p.rc.tempBare("r")+" (tid)"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "INSERT OR IGNORE INTO "+src+" "+p.r.Source, p.sourceArgs...); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, "SELECT rowid, tid FROM "+src+" ORDER BY rowid")
	if err != nil {
		return err
	}
	defer rows.Close()
	id := make([]driver.Value, 2)
	for {
		if err := rows.Next(id); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if stop, err := p.row(ctx, id[0].(int64), id[1]); stop || err != nil {
			return err
		}
	}
}

// streamed steps through Source and replays each row as it comes, the row going into temp.pqlite_r first as its
// row 1, which each row replaces: the table does not grow with the statement.
func (p *replay) streamed(ctx context.Context) error {
	conn := p.rc.Conn
	rows, err := conn.Query(ctx, p.r.Source, p.sourceArgs...)
	if err != nil {
		return err
	}
	defer rows.Close()
	vals := make([]driver.Value, len(rows.Columns()))
	insert := "INSERT OR REPLACE INTO " + p.rc.tempTable("r") + " (rowid, " + p.r.Cols + ") VALUES (1, ?" + strings.Repeat(", ?", len(vals)-1) + ")"
	for {
		if err := rows.Next(vals); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		n := size(vals)
		if err := p.rc.reserve(n); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, insert, vals...)
		p.rc.release(n)
		if err != nil {
			return err
		}
		if stop, err := p.row(ctx, 1, nil); stop || err != nil {
			return err
		}
	}
}
