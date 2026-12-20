package dml

import (
	"context"
	"database/sql/driver"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// violation is a foreign key that a row of the statement breaks: its row in temp.pqlite_r and the error.
type violation struct {
	rowid int64
	err   *pgerr.Error
}

// fkCheck is the test of the foreign keys at the end of the statement, which PostgreSQL does with the AFTER triggers
// that it queued row by row (AfterTriggerSaveEvent, trigger.c:6183; afterTriggerInvokeEvents, trigger.c:4712): the
// first error is that of the first row, in the order of the worklist, that breaks one, and of a row's keys the one
// whose trigger comes first, those of the foreign keys that reference the table (RI_ConstraintTrigger_a_<oid>) before the
// table's own (_c_), each in the order of the constraint OIDs (U14). The rows are those of temp.pqlite_r up to the one
// that the replay has applied, which defers every foreign key, RESTRICT actions too (SQLite 3.54 defers those under
// PRAGMA defer_foreign_keys). A foreign key that is deferred is tested at COMMIT only (DeferredViolation). nil is no violation, and the caller reports the error of
// the statement.
func (p *replay) fkCheck(ctx context.Context) error {
	var best *violation
	better := func(v *violation) {
		if v != nil && (best == nil || v.rowid < best.rowid) {
			best = v
		}
	}
	if p.r.Cmd != analyze.CmdInsert || p.r.Upsert {
		refs, err := p.rc.Cat.ReferencingFKs(ctx, p.r.Rel)
		if err != nil {
			return err
		}
		for _, fk := range refs {
			v, err := p.parentSide(ctx, fk)
			if err != nil {
				return err
			}
			better(v)
		}
	}
	if p.r.Cmd != analyze.CmdDelete {
		cons, err := p.rc.Cat.ConstraintsOf(ctx, p.r.Rel)
		if err != nil {
			return err
		}
		cl, err := p.rc.Cat.Class(ctx, p.r.Rel)
		if err != nil || cl == nil {
			return err
		}
		attrs, err := p.rc.Cat.Attributes(ctx, cl.OID)
		if err != nil {
			return err
		}
		from, where := p.written(), p.rows()
		for _, fk := range cons {
			if fk.Type != 'f' || !fk.Enforced || p.rc.Defer.Deferred(fk) {
				continue
			}
			where := where
			if p.r.Cmd == analyze.CmdUpdate || p.r.Upsert {
				// An UPDATE that leaves the key as it was needs no check (RI_FKey_fk_upd_check_required,
				// ri_triggers.c:1505-1517).
				var moved []string
				for _, n := range fk.Key {
					if a := attrByNum(attrs, n); a != nil {
						moved = append(moved, "c."+catalog.PhysColumn(cl, a)+" IS NOT w.o"+strconv.Itoa(int(n)))
					}
				}
				if p.r.Upsert {
					// A row that the statement inserted is tested whatever its key.
					moved = []string{"w.upd IS NULL", strings.Join(moved, " OR ")}
				}
				where += " AND (" + strings.Join(moved, " OR ") + ")"
			}
			v, err := p.rc.childViolation(ctx, fk, false, "w.rowid", from+" AS w JOIN "+catalog.PhysTable(cl)+" AS c ON c.rowid = w.tid",
				where, " ORDER BY w.rowid", p.done)
			if err != nil {
				return err
			}
			better(v)
		}
	}
	if best == nil {
		return nil
	}
	return best.err
}

// written is the table of the rows that the statement wrote, with the rowid of each in the table: temp.pqlite_r for an
// UPDATE or DELETE, whose rows are its target rows, and temp.pqlite_t for an INSERT (and for every action of a MERGE: wt).
func (p *replay) written() string {
	if p.wt != "" {
		return p.wt
	}
	if p.r.Cmd == analyze.CmdInsert {
		return p.rc.tempTable("t")
	}
	return p.rc.tempTable("r")
}

// rows is the condition on the rows of the worklist that fkCheck tests: those up to the one that the replay has applied, or
// that one only for the test of a single row (Driven).
func (p *replay) rows() string {
	if p.exact {
		return "w.rowid = ?1"
	}
	return "w.rowid <= ?1"
}

// parentSide is the test of the foreign key fk, which references the table, for the rows that the statement has
// changed or deleted: the key that a row had, w.o<attnum>, is still referenced by a row of the child table (ri_restrict,
// ri_triggers.c:733). With NO ACTION the key must also be missing from the table now, so that another row that took it
// over is no orphan, and a deferred one waits for COMMIT; with RESTRICT, which is never deferred, the key must have
// changed, which the row of the table tells. Other actions have nothing to test.
// ri_ReportViolation (ri_triggers.c:2841-2846, 2855-2860) gives the error: with RESTRICT 23001 and "is referenced", otherwise 23503
// and "is still referenced".
func (p *replay) parentSide(ctx context.Context, fk *catalog.Constraint) (*violation, error) {
	action := fk.UpdType
	if p.r.Cmd == analyze.CmdDelete {
		action = fk.DelType
	}
	restrict := action == 'r'
	if !restrict && (action != 'a' || p.rc.Defer.Deferred(fk)) {
		return nil, nil
	}
	if p.done == 0 {
		return nil, nil
	}
	parent, err := p.rc.Cat.Class(ctx, p.r.Rel)
	if err != nil || parent == nil {
		return nil, err
	}
	child, err := p.rc.Cat.Class(ctx, fk.RelID)
	if err != nil || child == nil {
		return nil, err
	}
	pattrs, err := p.rc.Cat.Attributes(ctx, parent.OID)
	if err != nil {
		return nil, err
	}
	cattrs, err := p.rc.Cat.Attributes(ctx, child.OID)
	if err != nil {
		return nil, err
	}
	var old, nonnull, referenced, held, same []string
	var names []string
	var types []uint32
	for i, n := range fk.FKey {
		pa, ca := attrByNum(pattrs, n), attrByNum(cattrs, fk.Key[i])
		if pa == nil || ca == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for the key of constraint %d", fk.OID)
		}
		o, pc := "w.o"+strconv.Itoa(int(n)), catalog.PhysColumn(parent, pa)
		old, nonnull = append(old, o), append(nonnull, o+" IS NOT NULL")
		referenced = append(referenced, "c."+catalog.PhysColumn(child, ca)+" = "+o)
		held = append(held, "p."+pc+" = "+o)
		same = append(same, "p."+pc+" IS "+o)
		names, types = append(names, pa.Name), append(types, pa.TypeID)
	}
	changed := "NOT EXISTS (SELECT 1 FROM " + catalog.PhysTable(parent) + " AS p WHERE " + strings.Join(held, " AND ") + ")"
	if restrict {
		changed = "NOT EXISTS (SELECT 1 FROM " + catalog.PhysTable(parent) + " AS p WHERE p.rowid = w.tid AND " + strings.Join(same, " AND ") + ")"
	}
	row, err := p.rc.first(ctx, 1+len(old), "SELECT w.rowid, "+strings.Join(old, ", ")+" FROM "+p.written()+" AS w WHERE "+p.rows()+" AND "+
		strings.Join(nonnull, " AND ")+" AND EXISTS (SELECT 1 FROM "+catalog.PhysTable(child)+" AS c WHERE "+strings.Join(referenced, " AND ")+
		") AND "+changed+" ORDER BY w.rowid LIMIT 1", p.done)
	if err != nil || row == nil {
		return nil, err
	}
	nsp, err := p.rc.Cat.Namespace(ctx, child.Namespace)
	if err != nil || nsp == nil {
		return nil, err
	}
	var pe *pgerr.Error
	key := ddl.KeyDescription(p.rc.Env, names, types, row[1:])
	if restrict {
		pe = pgerr.New(pgerr.RestrictViolation, `update or delete on table "%s" violates RESTRICT setting of foreign key constraint "%s" on table "%s"`, parent.Name, fk.Name, child.Name)
		pe.Detail = "Key " + key + ` is referenced from table "` + child.Name + `".`
	} else {
		pe = pgerr.New(pgerr.ForeignKeyViolation, `update or delete on table "%s" violates foreign key constraint "%s" on table "%s"`, parent.Name, fk.Name, child.Name)
		pe.Detail = "Key " + key + ` is still referenced from table "` + child.Name + `".`
	}
	pe.Schema, pe.Table, pe.Constraint = nsp.Name, child.Name, fk.Name
	return &violation{row[0].(int64), pe}, nil
}

// childViolation is the first row of the child table of the foreign key fk, among those that from and where select
// (from has the child as c and rowid is the text of the row's number), whose key is not in the referenced table (MATCH
// SIMPLE: a key with a NULL is not tested), as ri_ReportViolation reports it on the foreign key side. order and args
// are the rest of the query. nil is no violation.
//
// asParent gives the error as the referenced side reports it, for the row that its key was taken from: "update or
// delete on table ... still referenced", as parentSide does.
func (rc *Ctx) childViolation(ctx context.Context, fk *catalog.Constraint, asParent bool, rowid, from, where, order string, args ...driver.Value) (*violation, error) {
	child, err := rc.Cat.Class(ctx, fk.RelID)
	if err != nil || child == nil {
		return nil, err
	}
	parent, err := rc.Cat.Class(ctx, fk.FRelID)
	if err != nil || parent == nil {
		return nil, err
	}
	cattrs, err := rc.Cat.Attributes(ctx, child.OID)
	if err != nil {
		return nil, err
	}
	pattrs, err := rc.Cat.Attributes(ctx, parent.OID)
	if err != nil {
		return nil, err
	}
	var sel, nonnull, join, names []string
	var types []uint32
	for i, n := range fk.Key {
		ca, pa := attrByNum(cattrs, n), attrByNum(pattrs, fk.FKey[i])
		if pa == nil || ca == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for the key of constraint %d", fk.OID)
		}
		c := "c." + catalog.PhysColumn(child, ca)
		sel, nonnull = append(sel, c), append(nonnull, c+" IS NOT NULL")
		join = append(join, "p."+catalog.PhysColumn(parent, pa)+" = "+c)
		if asParent {
			names, types = append(names, pa.Name), append(types, pa.TypeID)
		} else {
			names, types = append(names, ca.Name), append(types, ca.TypeID)
		}
	}
	row, err := rc.first(ctx, 1+len(sel), "SELECT "+rowid+", "+strings.Join(sel, ", ")+" FROM "+from+" WHERE "+where+" AND "+strings.Join(nonnull, " AND ")+
		" AND NOT EXISTS (SELECT 1 FROM "+catalog.PhysTable(parent)+" AS p WHERE "+strings.Join(join, " AND ")+")"+order+" LIMIT 1", args...)
	if err != nil || row == nil {
		return nil, err
	}
	nsp, err := rc.Cat.Namespace(ctx, child.Namespace)
	if err != nil || nsp == nil {
		return nil, err
	}
	pe := ddl.ForeignKeyError(rc.Env, child.Name, parent.Name, fk.Name, names, types, row[1:])
	if asParent {
		pe = pgerr.New(pgerr.ForeignKeyViolation, `update or delete on table "%s" violates foreign key constraint "%s" on table "%s"`, parent.Name, fk.Name, child.Name)
		pe.Detail = "Key " + ddl.KeyDescription(rc.Env, names, types, row[1:]) + ` is still referenced from table "` + child.Name + `".`
	}
	pe.Schema, pe.Table, pe.Constraint = nsp.Name, child.Name, fk.Name
	return &violation{row[0].(int64), pe}, nil
}

// Deferral is the state that SET CONSTRAINTS leaves in a transaction (AfterTriggerSetState, trigger.c:5781): the
// mode of every deferrable constraint if ALL was set, and the mode that a name set for one constraint, which
// overrides it. The nil Deferral is the state at the start of a transaction, where each constraint is as it was
// declared.
type Deferral struct {
	All  *bool           // SET CONSTRAINTS ALL: deferred or immediate, for the constraints that no name set
	Keys map[uint32]bool // the constraints that a name set, by OID: true for deferred
}

// Active says that a SET CONSTRAINTS has changed the state.
func (d *Deferral) Active() bool { return d != nil && (d.All != nil || len(d.Keys) > 0) }

// Deferred says whether the foreign key fk is deferred now: never if it is not DEFERRABLE, otherwise as the
// state of the transaction says, and as it was declared if that says nothing.
func (d *Deferral) Deferred(fk *catalog.Constraint) bool {
	if !fk.Deferrable {
		return false
	}
	if d != nil {
		if v, ok := d.Keys[fk.OID]; ok {
			return v
		}
		if d.All != nil {
			return *d.All
		}
	}
	return fk.Deferred
}

// SetAll is SET CONSTRAINTS ALL: it forgets what names set before.
func (d *Deferral) SetAll(deferred bool) {
	d.All, d.Keys = &deferred, nil
}

// Set is SET CONSTRAINTS for the constraint oid.
func (d *Deferral) Set(oid uint32, deferred bool) {
	if d.Keys == nil {
		d.Keys = map[uint32]bool{}
	}
	d.Keys[oid] = deferred
}

// Clone is a copy that a savepoint keeps, which ROLLBACK TO puts back (SetConstraintStateCopy, trigger.c:5594).
func (d *Deferral) Clone() *Deferral {
	if d == nil {
		return nil
	}
	c := &Deferral{Keys: maps.Clone(d.Keys)}
	if d.All != nil {
		c.All = new(bool)
		*c.All = *d.All
	}
	return c
}

// Probes counts the calls of Violation and ImmediateDeferred, for the tests that show that a transaction without
// deferred violations does not probe.
var Probes atomic.Int64

// foreignKeys returns the OIDs of the enforced foreign keys in the order of the OIDs, the DEFERRABLE ones only
// unless all is set.
func foreignKeys(ctx context.Context, rc *Ctx, all bool) ([]uint32, error) {
	Probes.Add(1)
	sql := "SELECT oid FROM pg_constraint WHERE contype = 'f' AND conenforced"
	if !all {
		sql += " AND condeferrable"
	}
	r, err := rc.Conn.Query(ctx, sql+" ORDER BY oid")
	if err != nil {
		return nil, err
	}
	var oids []uint32
	dest := make([]driver.Value, 1)
	for {
		if err := r.Next(dest); err != nil {
			r.Close()
			if err != io.EOF {
				return nil, err
			}
			return oids, nil
		}
		oids = append(oids, uint32(dest[0].(int64)))
	}
}

// ImmediateDeferred says that SET CONSTRAINTS (rc.Defer) defers a foreign key that SQLite tests at the end of each
// statement, which is a DEFERRABLE key that is declared INITIALLY IMMEDIATE.
func ImmediateDeferred(ctx context.Context, rc *Ctx) (bool, error) {
	oids, err := foreignKeys(ctx, rc, false)
	if err != nil {
		return false, err
	}
	for _, oid := range oids {
		fk, err := rc.Cat.Constraint(ctx, oid)
		if err != nil {
			return false, err
		}
		if fk != nil && !fk.Deferred && rc.Defer.Deferred(fk) {
			return true, nil
		}
	}
	return false, nil
}

// Violation is the error of the first foreign key that want selects, in the order of the constraint OIDs, that has
// a row in its child table whose key is not in the referenced table. It is the child side's error, whichever
// side a statement changed, and it is the first row in table order and not in the order of the statements (a
// difference from PostgreSQL, docs/differences.md). want sees the enforced foreign keys that are DEFERRABLE, or all
// of them if all is set. nil is no violation. The probe reads the whole child table of each key that want selects,
// what rc.Conn has written in the transaction that is still open.
func Violation(ctx context.Context, rc *Ctx, all bool, want func(*catalog.Constraint) bool) (violation *pgerr.Error, err error) {
	return ViolationBy(ctx, rc, all, want, nil)
}

// ViolationBy is Violation with the error of a key for which asParent says true given as the referenced side reports
// it: the statement changed the referenced rows and not the referencing ones, so that the rows of the child table that
// have lost their key are those that the statement left. A nil asParent says false for every key.
func ViolationBy(ctx context.Context, rc *Ctx, all bool, want func(*catalog.Constraint) bool, asParent func(*catalog.Constraint) bool) (violation *pgerr.Error, err error) {
	oids, err := foreignKeys(ctx, rc, all)
	if err != nil {
		return nil, err
	}
	for _, oid := range oids {
		fk, err := rc.Cat.Constraint(ctx, oid)
		if err != nil {
			return nil, err
		}
		if fk == nil || !want(fk) {
			continue
		}
		child, err := rc.Cat.Class(ctx, fk.RelID)
		if err != nil {
			return nil, err
		}
		if child == nil {
			continue
		}
		v, err := rc.childViolation(ctx, fk, asParent != nil && asParent(fk), "0", catalog.PhysTable(child)+" AS c", "1", "")
		if err != nil {
			return nil, err
		}
		if v != nil {
			return v.err, nil
		}
	}
	return nil, nil
}

// DeferredViolation is the error that COMMIT gives for a foreign key that is deferred and broken, once SQLite has
// refused the commit with its own (R14): the Violation of the foreign keys that are deferred (rc.Defer). A failure of the probe itself is reported in err, and the caller
// keeps SQLite's error then. The transaction is still open, as the failed COMMIT leaves it.
func DeferredViolation(ctx context.Context, rc *Ctx) (violation *pgerr.Error, err error) {
	return Violation(ctx, rc, false, rc.Defer.Deferred)
}

// attrByNum is the column of attrs with the number num, or nil.
func attrByNum(attrs []*catalog.Attribute, num int16) *catalog.Attribute {
	if i := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num == num }); i >= 0 {
		return attrs[i]
	}
	return nil
}
