package dml

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"strings"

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

// Merge runs the MERGE that m describes and returns the number of rows that an INSERT,
// UPDATE or DELETE action changed (the count of the tag) and, for RETURNING, the row that each of them gave, which
// statement_mem counts until Merge returns. The join of the target and the source is read into the worklist
// first, so that what the actions write cannot change which rows they take; then each row of it is a statement of SQLite
// for its action, in the order that the join gave the rows, as ExecMerge does one row of the join after another. A row that
// SQLite refuses for a constraint is diagnosed as PostgreSQL would report it (diagnose), with the foreign keys left to the
// caller, which tests them after the last row. A target row that two source rows match is changed once: a second UPDATE or
// DELETE of it is 21000 (ExecMergeMatched, nodeModifyTable.c:3364).
//
// mt holds the triggers that fire for the kinds of action that m has, nil for none: the statement is then run a row at a time
// by a mergeRun, with the triggers around the rows.
//
// fn is the function context of the statement, which Conn.Data holds while the rows run. The caller has the statement's
// savepoint and rolls it back on an error; the temporary tables of the statement are dropped on every exit all the same.
func Merge(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, m *rewrite.Merge, params []pgtypes.Datum, mt *MergeTriggers) (exec.Result, error) {
	return merge(ctx, rc, fn, m, params, mt, nil)
}

// scratchTable makes the temporary table name with the DDL create. While another statement of the connection is reading (a SQL
// function that a SELECT calls for each row), SQLite cannot drop a table, so the table of an earlier call may still be there: if
// it has the columns that create gives it is emptied and used again, else it is dropped, and the call is refused when it
// cannot be.
func scratchTable(ctx context.Context, conn *sqlitex.Conn, name, create string) error {
	bare := strings.TrimPrefix(name, "temp.")
	rows, err := conn.Query(ctx, "SELECT sql FROM temp.sqlite_master WHERE type = 'table' AND name = ?", bare)
	if err != nil {
		return err
	}
	dest := make([]driver.Value, 1)
	err = rows.Next(dest)
	rows.Close()
	switch {
	case err == io.EOF:
		_, err = conn.Exec(ctx, create)
		return err
	case err != nil:
		return err
	}
	// sqlite_master has the text of the statement as written, from the columns on.
	have, _ := dest[0].(string)
	if strings.HasPrefix(have, "CREATE TABLE") && have[strings.Index(have, "("):] == create[strings.Index(create, "("):] {
		_, err = conn.Exec(ctx, "DELETE FROM "+name)
		return err
	}
	if _, err := conn.Exec(ctx, "DROP TABLE "+name); err != nil {
		return pgerr.New(pgerr.FeatureNotSupported, "a MERGE that needs other scratch tables than an earlier MERGE of the statement, which is still reading, is not supported in pqlite yet")
	}
	_, err = conn.Exec(ctx, create)
	return err
}

// dropScratch drops a table of scratchTable, or empties it where SQLite cannot drop it, and tells rc.Left, whose caller drops
// it when no statement is reading any more.
func dropScratch(ctx context.Context, rc *Ctx, name string) {
	ctx = context.WithoutCancel(ctx)
	if _, err := rc.Conn.Exec(ctx, "DROP TABLE IF EXISTS "+name); err != nil {
		rc.Conn.Exec(ctx, "DELETE FROM "+name)
		if rc.Left != nil {
			rc.Left()
		}
	}
}

// MergeRest is what follows the rows of a MergePart: the foreign keys, the AFTER ROW and the AFTER STATEMENT triggers, which
// End runs. Close gives back the tables and the memory that the run holds, whether the statement succeeded or not.
type MergeRest struct {
	mr     *mergeRun
	close  func()
	closed bool
}

// End runs the rest, for the caller that has done the statement.
func (r *MergeRest) End(ctx context.Context) error {
	return r.mr.end(ctx)
}

// Close ends the run, once.
func (r *MergeRest) Close() {
	if !r.closed {
		r.closed = true
		r.close()
	}
}

// MergePart is Merge up to the end of the rows of a MERGE that has triggers: the BEFORE STATEMENT triggers and the rows. It is for
// a WITH item, whose AFTER triggers fire when the whole statement is done (MergeRest.End). The caller closes the rest,
// also when the rows fail (the error comes with no rest then, and the run is over). A MERGE with no triggers runs as Merge does.
func MergePart(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, m *rewrite.Merge, params []pgtypes.Datum, mt *MergeTriggers) (exec.Result, *MergeRest, error) {
	var rest *MergeRest
	res, err := merge(ctx, rc, fn, m, params, mt, &rest)
	return res, rest, err
}

// merge is Merge; with rest it stops after the rows of a MERGE with triggers and leaves the tables of the run to *rest.
func merge(ctx context.Context, rc *Ctx, fn *pgfunc.Ctx, m *rewrite.Merge, params []pgtypes.Datum, mt *MergeTriggers, rest **MergeRest) (exec.Result, error) {
	conn := rc.Conn
	saved := conn.Data
	conn.Data = fn
	var undo []func()
	kept := false
	closeAll := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		conn.Data = saved
	}
	defer func() {
		if !kept {
			closeAll()
		}
	}()
	table := func(name, create string) error {
		if err := scratchTable(ctx, conn, name, create); err != nil {
			return err
		}
		undo = append(undo, func() { dropScratch(ctx, rc, name) })
		return nil
	}
	if m.Insert || m.Update {
		x := rc.tempTable("x")
		create, err := ddl.ScratchDDL(ctx, rc.Cat, m.Rel, x)
		if err != nil {
			return exec.Result{}, err
		}
		if err := table(x, create); err != nil {
			return exec.Result{}, err
		}
	}
	if m.Old {
		o := rc.tempTable("o")
		create, err := ddl.ScratchDDL(ctx, rc.Cat, m.Rel, o)
		if err != nil {
			return exec.Result{}, err
		}
		if err := table(o, create); err != nil {
			return exec.Result{}, err
		}
	}
	work := rc.tempTable("r")
	if err := table(work, "CREATE TEMP TABLE "+work+" ("+m.Create+")"); err != nil {
		return exec.Result{}, err
	}
	var mr *mergeRun
	if mt != nil {
		var err error
		if mr, err = newMergeRun(ctx, rc, fn, m, params, mt); err != nil {
			return exec.Result{}, err
		}
		undo = append(undo, mr.close)
		// The BEFORE STATEMENT triggers run before the join is read (ExecModifyTable, nodeModifyTable.c:4042).
		if err := mt.statements(ctx, []analyze.CmdType{analyze.CmdInsert, analyze.CmdUpdate, analyze.CmdDelete}, Triggers.BeforeStatement); err != nil {
			return exec.Result{}, err
		}
	}
	fill, err := exec.Args(params, m.FillArgs)
	if err != nil {
		return exec.Result{}, err
	}
	if _, err := conn.Exec(ctx, m.Fill, fill...); err != nil {
		return exec.Result{}, err
	}
	if m.Unmatched != "" {
		unmatched, err := exec.Args(params, m.UnmatchedArgs)
		if err != nil {
			return exec.Result{}, err
		}
		if _, err := conn.Exec(ctx, m.Unmatched, unmatched...); err != nil {
			return exec.Result{}, err
		}
	}
	if mr != nil && rest != nil {
		res, err := mr.rows(ctx)
		if err == nil {
			kept, *rest = true, &MergeRest{mr: mr, close: closeAll}
		}
		return res, err
	}
	if mr != nil {
		res, err := mr.rows(ctx)
		if err == nil {
			err = mr.end(ctx)
		}
		return res, err
	}
	rows, err := conn.Query(ctx, "SELECT rowid, tid, act FROM "+work+" WHERE act > 0 ORDER BY rowid")
	if err != nil {
		return exec.Result{}, err
	}
	defer rows.Close()
	rowArgs := make([][]driver.Value, len(m.Acts))
	applyArgs := make([][]driver.Value, len(m.Acts))
	returnArgs := make([][]driver.Value, len(m.Acts))
	for i, a := range m.Acts {
		if rowArgs[i], err = exec.Args(params, a.RowArgs); err != nil {
			return exec.Result{}, err
		}
		if applyArgs[i], err = exec.Args(params, a.ApplyArgs); err != nil {
			return exec.Result{}, err
		}
		if returnArgs[i], err = exec.Args(params, a.ReturnArgs); err != nil {
			return exec.Result{}, err
		}
	}
	// The rowids of the target rows that an UPDATE or DELETE has changed, 24 bytes of the statement's memory each as for
	// DO UPDATE (upsertRowBytes).
	touched := map[int64]bool{}
	defer func() { rc.release(touchedBytes * int64(len(touched))) }()
	var res exec.Result
	dest := make([]driver.Value, 3)
	for {
		if err := rows.Next(dest); err != nil {
			if err == io.EOF {
				return res, nil
			}
			return exec.Result{}, err
		}
		id, act := dest[0].(int64), m.Acts[dest[2].(int64)-1]
		if act.Cmd == analyze.CmdNothing {
			continue
		}
		tid, _ := dest[1].(int64)
		if act.Cmd != analyze.CmdInsert {
			if touched[tid] {
				return exec.Result{}, affectedTwice()
			}
			if err := rc.reserve(touchedBytes); err != nil {
				return exec.Result{}, err
			}
			touched[tid] = true
		}
		row, err := mergeRow(ctx, rc, m, act, rowArgs[dest[2].(int64)-1], applyArgs[dest[2].(int64)-1], returnArgs[dest[2].(int64)-1], id, tid)
		if err != nil {
			return exec.Result{}, err
		}
		res.N++
		if row != nil {
			// The rows of RETURNING are not counted against statement_mem, as those of an INSERT, UPDATE or DELETE
			// without triggers are not (exec.Collect): they are the statement's result, which is sent once it has succeeded.
			res.Rows = append(res.Rows, datums(row))
		}
	}
}

// touchedBytes is what a target row of the set of those that MERGE has changed reserves: the key and the share of the map's bucket.
const touchedBytes = 24

// mergeRow writes the row id of the worklist, whose target row is tid, by the action act, and returns the row that RETURNING
// gives for it, nil without RETURNING.
func mergeRow(ctx context.Context, rc *Ctx, m *rewrite.Merge, act rewrite.MergeAct, rowArgs, applyArgs, returnArgs []driver.Value, id, tid int64) ([]driver.Value, error) {
	conn := rc.Conn
	if act.Row != "" {
		if _, err := conn.Exec(ctx, act.Row, append([]driver.Value{id}, rowArgs...)...); err != nil {
			return nil, err
		}
	}
	if act.Save != "" {
		if _, err := conn.Exec(ctx, act.Save, tid); err != nil {
			return nil, err
		}
	}
	args := applyArgs
	if act.Cmd != analyze.CmdInsert {
		args = append([]driver.Value{tid}, applyArgs...)
	}
	_, err := conn.Exec(ctx, act.Apply, args...)
	if err == nil {
		return mergeReturned(ctx, rc, m, act, returnArgs, id, tid)
	}
	return nil, mergeFailed(ctx, rc, m, act, tid, err)
}

// mergeFailed is the error of the write of the target row tid (of an INSERT, none) that SQLite refused with err: a constraint
// is diagnosed as PostgreSQL reports it, with the foreign keys left to the caller, and err stands if the diagnosis finds none.
func mergeFailed(ctx context.Context, rc *Ctx, m *rewrite.Merge, act rewrite.MergeAct, tid int64, err error) error {
	var ce *sqlitex.ConstraintError
	if !errors.As(err, &ce) {
		return err
	}
	if act.Cmd != analyze.CmdDelete {
		var self *int64
		if act.Cmd == analyze.CmdUpdate {
			self = &tid
		}
		if found := diagnose(ctx, rc, m.Rel, m.Part, self, nil); found != nil {
			return found
		}
	}
	// A target whose keys are not put off has no key that SQLite refuses but a RESTRICT one.
	if pe, ferr := restrictViolation(ctx, rc, m.Rel, tid, act.Cmd == analyze.CmdDelete); pe != nil || ferr != nil {
		if ferr != nil {
			return ferr
		}
		return pe
	}
	return err
}

// mergeReturned is the row of RETURNING for the row id of the worklist that act has written, which Return reads from the
// worklist, the target and the copy of the row that Save made.
func mergeReturned(ctx context.Context, rc *Ctx, m *rewrite.Merge, act rewrite.MergeAct, returnArgs []driver.Value, id, tid int64) ([]driver.Value, error) {
	if act.Return == "" {
		return nil, nil
	}
	args := []driver.Value{id}
	if act.Cmd == analyze.CmdUpdate {
		args = append(args, tid)
	}
	row, err := rc.first(ctx, m.Cols, act.Return, append(args, returnArgs...)...)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, pgerr.New(pgerr.InternalError, "the RETURNING of MERGE found no row for row %d of the worklist", id)
	}
	for i, v := range row {
		if b, ok := v.([]byte); ok {
			row[i] = append([]byte(nil), b...)
		}
	}
	return row, nil
}

// restrictViolation is the error of PostgreSQL for the DELETE or UPDATE of the row tid of the table rel that SQLite refused
// for a key with RESTRICT that a row of another table still has (ri_restrict, ri_triggers.c:733): 23001 and "is referenced",
// where NO ACTION is 23503. An UPDATE breaks the key only if it has changed the referenced columns, which temp.pqlite_x
// has as the row that the UPDATE would write. nil is no such key.
func restrictViolation(ctx context.Context, rc *Ctx, rel uint32, tid int64, del bool) (*pgerr.Error, error) {
	fks, err := rc.Cat.ReferencingFKs(ctx, rel)
	if err != nil {
		return nil, err
	}
	parent, err := rc.Cat.Class(ctx, rel)
	if err != nil || parent == nil {
		return nil, err
	}
	pattrs, err := rc.Cat.Attributes(ctx, rel)
	if err != nil {
		return nil, err
	}
	for _, fk := range fks {
		action := fk.UpdType
		if del {
			action = fk.DelType
		}
		if action != 'r' {
			continue
		}
		child, err := rc.Cat.Class(ctx, fk.RelID)
		if err != nil || child == nil {
			return nil, err
		}
		cattrs, err := rc.Cat.Attributes(ctx, child.OID)
		if err != nil {
			return nil, err
		}
		var sel, nonnull, referenced, changed, names []string
		var types []uint32
		for i, n := range fk.FKey {
			pa, ca := attrByNum(pattrs, n), attrByNum(cattrs, fk.Key[i])
			if pa == nil || ca == nil {
				return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for the key of constraint %d", fk.OID)
			}
			pc := "p." + catalog.PhysColumn(parent, pa)
			sel, nonnull = append(sel, pc), append(nonnull, pc+" IS NOT NULL")
			referenced = append(referenced, "c."+catalog.PhysColumn(child, ca)+" = "+pc)
			changed = append(changed, "x."+catalog.PhysColumn(parent, pa)+" IS NOT "+pc)
			names, types = append(names, pa.Name), append(types, pa.TypeID)
		}
		where := "p.rowid = ?1 AND " + strings.Join(nonnull, " AND ") + " AND EXISTS (SELECT 1 FROM " + catalog.PhysTable(child) + " AS c WHERE " + strings.Join(referenced, " AND ") + ")"
		if !del {
			where += " AND EXISTS (SELECT 1 FROM " + rc.tempTable("x") + " AS x WHERE " + strings.Join(changed, " OR ") + ")"
		}
		row, err := rc.first(ctx, len(sel), "SELECT "+strings.Join(sel, ", ")+" FROM "+catalog.PhysTable(parent)+" AS p WHERE "+where, tid)
		if err != nil {
			return nil, err
		}
		if row == nil {
			continue
		}
		nsp, err := rc.Cat.Namespace(ctx, child.Namespace)
		if err != nil || nsp == nil {
			return nil, err
		}
		pe := pgerr.New(pgerr.RestrictViolation, `update or delete on table "%s" violates RESTRICT setting of foreign key constraint "%s" on table "%s"`, parent.Name, fk.Name, child.Name)
		pe.Detail = "Key " + ddl.KeyDescription(rc.Env, names, types, row) + ` is referenced from table "` + child.Name + `".`
		pe.Schema, pe.Table, pe.Constraint = nsp.Name, child.Name, fk.Name
		return pe, nil
	}
	return nil, nil
}
