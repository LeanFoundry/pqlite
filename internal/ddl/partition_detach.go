package ddl

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// detachPartition is ATExecDetachPartition (tablecmds.c:21662) and ATExecDetachPartitionFinalize (:22179): the partition
// that cmd names becomes a table of its own, with the SQLite table that it has no longer in the tree's, which has its rows
// moved into it. Every check is made before anything is written. The catalog rows are those of RemoveInheritance
// (tablecmds.c:18673) and DetachPartitionFinalize (:21845), and the table is given the indexes and foreign keys that a
// partition has by those of the root (D7, D8). CONCURRENTLY is not concurrent, as pqlite has one writer, but gives the
// table the CHECK that PostgreSQL gives it, which takes the place of the partition constraint. FINALIZE is for a detach
// that is pending, which pqlite never leaves.
func detachPartition(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.PartitionCmd, finalize bool) error {
	if x.Fn != nil {
		saved := x.Conn.Data
		x.Conn.Data = x.Fn
		defer func() { x.Conn.Data = saved }()
	}
	key, err := x.Tx.PartitionedTable(ctx, rel.OID)
	if err != nil {
		return err
	}
	if !finalize && cmd.Concurrent && key != nil && key.DefID != 0 {
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, "cannot detach partitions concurrently when a default partition exists")
	}
	p, err := openRelation(ctx, x, cmd.Name)
	if err != nil {
		return err
	}
	if err := validateRelationKind(p); err != nil { // table_openrv (tablecmds.c:21706, :22183)
		return err
	}
	if !p.IsPartition || p.Parent != rel.OID {
		return pgerr.New(pgerr.UndefinedTable, `relation "%s" is not a partition of relation "%s"`, p.Name, rel.Name)
	}
	if finalize {
		pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot complete detaching partition "%s"`, p.Name)
		pe.Detail = "There's no pending concurrent detach."
		return pe
	}
	root, err := x.Tx.Class(ctx, rel.TreeRoot())
	if err != nil {
		return err
	}
	qual, err := analyze.PartitionQual(ctx, x.Tx.Snapshot, p)
	if err != nil {
		return err
	}
	var cond string // the rows of the root that are the partition's; empty for all of them
	if qual != nil {
		if cond, err = rewrite.RelExprSQL(ctx, x.Tx.Snapshot, root, qual); err != nil {
			return err
		}
	}
	if err := checkDetachReferences(ctx, x, root, p, cond); err != nil {
		return err
	}

	indexes, err := x.Tx.IndexesOf(ctx, p.OID)
	if err != nil {
		return err
	}
	attached := map[uint32]bool{} // the indexes of the root that an index of the partition is attached to
	for _, ix := range indexes {
		cl, err := x.Tx.Class(ctx, ix.IndexRelID)
		if err != nil {
			return err
		}
		if cl.IsPartition {
			attached[cl.Parent] = true
		}
	}
	if err := removeInheritance(ctx, x, rel, p, key); err != nil {
		return err
	}
	for _, ix := range indexes {
		if err := detachIndex(ctx, x, p, ix); err != nil {
			return err
		}
	}
	if err := cloneIndexes(ctx, x, rel, p, attached); err != nil {
		return err
	}
	if err := cloneForeignKeys(ctx, x, root, p); err != nil {
		return err
	}
	if cmd.Concurrent {
		if err := detachAddCheck(ctx, x, p, qual); err != nil {
			return err
		}
	}
	return detachTable(ctx, x, root, p, cond)
}

// removeInheritance is RemoveInheritance (tablecmds.c:18673) and what DetachPartitionFinalize writes of the class: the
// columns and the constraints that the partition has of the partitioned table rel are its own, it is no partition of it,
// and no default partition if it was that.
func removeInheritance(ctx context.Context, x *Ctx, rel, p *catalog.Class, key *catalog.PartitionedTable) error {
	parentAttrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return err
	}
	attrs, err := x.Tx.Attributes(ctx, p.OID)
	if err != nil {
		return err
	}
	for _, a := range attrs {
		if a.IsDropped || a.InhCount <= 0 || !slices.ContainsFunc(parentAttrs, func(o *catalog.Attribute) bool { return !o.IsDropped && o.Name == a.Name }) {
			continue
		}
		upd := *a
		upd.InhCount--
		upd.IsLocal = upd.IsLocal || upd.InhCount == 0
		if err := x.Tx.UpdateAttribute(ctx, &upd); err != nil {
			return err
		}
	}
	parentCons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, p.OID)
	if err != nil {
		return err
	}
	for _, pc := range parentCons {
		if (pc.Type != 'c' && pc.Type != 'n') || pc.NoInherit {
			continue
		}
		var col string // the column of a NOT NULL, by name: the partition has its numbers
		if pc.Type == 'n' {
			col = attrByNum(parentAttrs, pc.Key[0]).Name
		}
		for _, cc := range cons {
			if cc.Type != pc.Type || pc.Type == 'c' && cc.Name != pc.Name {
				continue
			}
			if pc.Type == 'n' {
				if a := attrByNum(attrs, cc.Key[0]); a == nil || a.Name != col {
					continue
				}
			}
			if cc.InhCount > 0 {
				upd := cc.Clone()
				upd.InhCount--
				upd.IsLocal = upd.IsLocal || upd.InhCount == 0
				if err := x.Tx.UpdateConstraint(ctx, upd); err != nil {
					return err
				}
			}
			break
		}
	}
	if err := x.Tx.DeleteInherits(ctx, p.OID); err != nil {
		return err
	}
	if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND refclassid = ? AND refobjid = ? AND deptype = 'a'`,
		int64(relationRelationID), int64(p.OID), int64(relationRelationID), int64(rel.OID)); err != nil {
		return err
	}
	cl, err := x.Tx.Class(ctx, p.OID)
	if err != nil {
		return err
	}
	upd := *cl
	upd.IsPartition, upd.PartBound = false, ""
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	if key != nil && key.DefID == p.OID {
		return x.Tx.UpdatePartDefault(ctx, rel.OID, 0)
	}
	return nil
}

// dropDependenciesOn deletes the pg_depend rows of the object obj of the kind deptype that reference an object of the catalog refClass
// (deleteDependencyRecordsForClass, pg_depend.c:380).
func dropDependenciesOn(ctx context.Context, x *Ctx, obj catalog.ObjectAddress, refClass uint32, deptype catalog.DepType) error {
	_, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND refclassid = ? AND deptype = ?`,
		int64(obj.ClassID), int64(obj.ObjectID), int64(refClass), string(rune(deptype)))
	return err
}

// detachIndex is IndexSetParentIndex (indexcmds.c:4525) with no parent, and for the index of a constraint ConstraintSetParentConstraint
// (pg_constraint.c:1127) with none: the index ix of p that is an index of the partitioned table's is an index of its own,
// and so is its constraint.
func detachIndex(ctx context.Context, x *Ctx, p *catalog.Class, ix *catalog.Index) error {
	cl, err := x.Tx.Class(ctx, ix.IndexRelID)
	if err != nil {
		return err
	}
	if !cl.IsPartition {
		return nil
	}
	if err := x.Tx.DeleteInherits(ctx, ix.IndexRelID); err != nil {
		return err
	}
	upd := *cl
	upd.IsPartition = false
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	idx := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: ix.IndexRelID}
	if err := dropDependenciesOn(ctx, x, idx, relationRelationID, catalog.DepPartitionPri); err != nil {
		return err
	}
	if err := dropDependenciesOn(ctx, x, idx, relationRelationID, catalog.DepPartitionSec); err != nil {
		return err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, p.OID)
	if err != nil {
		return err
	}
	for _, c := range cons {
		if c.IndID != ix.IndexRelID || c.ParentID == 0 || (c.Type != 'p' && c.Type != 'u' && c.Type != 'x') {
			continue
		}
		con := c.Clone()
		con.ParentID, con.IsLocal, con.InhCount = 0, true, 0
		if err := x.Tx.UpdateConstraint(ctx, con); err != nil {
			return err
		}
		obj := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: c.OID}
		if err := dropDependenciesOn(ctx, x, obj, constraintRelationID, catalog.DepPartitionPri); err != nil {
			return err
		}
		if err := dropDependenciesOn(ctx, x, obj, relationRelationID, catalog.DepPartitionSec); err != nil {
			return err
		}
	}
	return nil
}

// copyDependencies records for the object to the dependencies of the object from, with the table root replaced by p where
// the object depends on it automatically (on its columns: the dependencies that a column of another table, or of the root
// that a key of the tree to itself references, has stay as they are) and the constraint of from, if there is one, by that of to.
func copyDependencies(ctx context.Context, x *Ctx, from, to catalog.ObjectAddress, root, p uint32, fromCon, toCon uint32) error {
	deps, err := x.Tx.References(ctx, from)
	if err != nil {
		return err
	}
	for _, d := range deps {
		ref := d.Ref
		switch {
		case ref.ClassID == relationRelationID && ref.ObjectID == root && d.Type == catalog.DepAuto:
			ref.ObjectID = p
		case ref.ClassID == constraintRelationID && ref.ObjectID == fromCon:
			ref.ObjectID = toCon
		}
		if err := x.Tx.RecordDependencies(ctx, to, d.Type, ref); err != nil {
			return err
		}
	}
	return nil
}

// cloneIndexes gives p the indexes that a partition has of the tables above it, as DefineIndex gives them to a partition that is
// made or attached (D7: pqlite has them for no partition of a tree): those of rel, the table that p is detached from, and of each
// table above it up to the root, except those that an index of p was attached to or that one of them is the same as: each with the
// name that ChooseIndexName gives it for p, its constraint if it has one, and its SQLite indexes.
func cloneIndexes(ctx context.Context, x *Ctx, rel, p *catalog.Class, attached map[uint32]bool) error {
	type source struct {
		ix   *catalog.Index
		cl   *catalog.Class
		anc  uint32
		cons []*catalog.Constraint
	}
	var all []source
	for anc := rel; anc != nil; {
		indexes, err := x.Tx.IndexesOf(ctx, anc.OID)
		if err != nil {
			return err
		}
		cons, err := x.Tx.ConstraintsOf(ctx, anc.OID)
		if err != nil {
			return err
		}
		for _, ix := range indexes {
			cl, err := x.Tx.Class(ctx, ix.IndexRelID)
			if err != nil {
				return err
			}
			all = append(all, source{ix, cl, anc.OID, cons})
		}
		if !anc.IsPartition {
			break
		}
		if anc, err = x.Tx.Class(ctx, anc.Parent); err != nil {
			return err
		}
	}
	slices.SortFunc(all, func(a, b source) int { return int(a.ix.IndexRelID) - int(b.ix.IndexRelID) })
	var have []source // the indexes that p has, or is given
	for _, src := range all {
		if attached[src.ix.IndexRelID] {
			have = append(have, src)
		}
	}
	var cloned bool
	for _, src := range all {
		ix, cl, cons := src.ix, src.cl, src.cons
		if attached[ix.IndexRelID] {
			continue
		}
		same := false
		for _, h := range have {
			var err error
			if same, err = sameIndex(ctx, x, ix, cl, h.ix, h.cl); err != nil || same {
				if err != nil {
					return err
				}
				break
			}
		}
		if same {
			continue
		}
		have = append(have, src)
		attrs, err := x.Tx.Attributes(ctx, ix.IndexRelID)
		if err != nil {
			return err
		}
		var elems []*nodes.IndexElem
		for _, a := range attrs {
			elems = append(elems, &nodes.IndexElem{Indexcolname: a.Name})
		}
		var con *catalog.Constraint
		for _, c := range cons {
			if c.IndID == ix.IndexRelID && (c.Type == 'p' || c.Type == 'u' || c.Type == 'x') {
				con = c
			}
		}
		name, err := chooseIndexName(ctx, x, p.Name, p.Namespace, chooseIndexColumnNames(elems), ix.Primary, con != nil)
		if err != nil {
			return err
		}
		oid, err := x.Tx.NewOID(ctx)
		if err != nil {
			return err
		}
		idx := *cl
		idx.OID, idx.Name, idx.Namespace, idx.Owner, idx.Persistence = oid, name, p.Namespace, p.Owner, p.Persistence
		idx.Kind, idx.FileNode, idx.IsPartition, idx.HasSubclass, idx.PartBound = 'i', oid, false, false, ""
		if p.Kind == 'p' {
			idx.Kind, idx.FileNode = 'I', 0
		}
		if err := x.Tx.InsertClass(ctx, &idx); err != nil {
			return err
		}
		for _, a := range attrs {
			c := *a
			c.RelID = oid
			if err := x.Tx.InsertAttribute(ctx, &c); err != nil {
				return err
			}
		}
		nix := ix.Clone()
		nix.IndexRelID, nix.RelID, nix.Clustered, nix.ReplIdent = oid, p.OID, false, false
		if err := x.Tx.InsertIndex(ctx, nix); err != nil {
			return err
		}
		var conOID, fromCon uint32
		if con != nil {
			fromCon = con.OID
			if conOID, err = x.Tx.NewOID(ctx); err != nil {
				return err
			}
			c := con.Clone()
			c.OID, c.Name, c.IndID, c.ParentID, c.InhCount, c.NoInherit = conOID, name, oid, 0, 0, false
			if err := addConstraint(ctx, x, p, c); err != nil {
				return err
			}
			if err := copyDependencies(ctx, x, catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: con.OID},
				catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: conOID}, src.anc, p.OID, 0, 0); err != nil {
				return err
			}
		}
		if err := copyDependencies(ctx, x, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: ix.IndexRelID},
			catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: oid}, src.anc, p.OID, fromCon, conOID); err != nil {
			return err
		}
		cloned = true
	}
	if !cloned {
		return nil
	}
	// index_update_stats (index.c:2827): the table has an index.
	tbl, err := x.Tx.Class(ctx, p.OID)
	if err != nil || tbl.HasIndex {
		return err
	}
	upd := *tbl
	upd.HasIndex = true
	return x.Tx.UpdateClass(ctx, &upd)
}

// cloneForeignKeys gives p the foreign keys of the tree's root, which a partition has by the root's (D8) and a table of its
// own by its own: a constraint of the name of the root's, or the next name that p has none of (tablecmds.c:11395), which is
// no part of the tree.
func cloneForeignKeys(ctx context.Context, x *Ctx, root, p *catalog.Class) error {
	cons, err := x.Tx.ConstraintsOf(ctx, root.OID)
	if err != nil {
		return err
	}
	for _, fk := range cons {
		if fk.Type != 'f' {
			continue
		}
		name := fk.Name
		if old, err := x.Tx.ConstraintByName(ctx, p.OID, name); err != nil {
			return err
		} else if old != nil {
			if name, err = chooseConstraintName(ctx, x, name, "", "", p.Namespace, nil); err != nil {
				return err
			}
		}
		oid, err := x.Tx.NewOID(ctx)
		if err != nil {
			return err
		}
		c := fk.Clone()
		c.OID, c.Name, c.ParentID, c.InhCount, c.NoInherit = oid, name, 0, 0, false
		if err := addConstraint(ctx, x, p, c); err != nil {
			return err
		}
		if err := copyDependencies(ctx, x, catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: fk.OID},
			catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: oid}, root.OID, p.OID, 0, 0); err != nil {
			return err
		}
	}
	return nil
}

// checkDetachReferences is ATDetachCheckNoForeignKeyRefs (tablecmds.c:22761) and RI_PartitionRemove_Check
// (ri_triggers.c:1837): no row of a table that a foreign key of the tree's root has refers to a row of the partition p, whose
// rows are those of the root that meet cond. The key has the name of the constraint that PostgreSQL makes of the root's for p, the
// root's name and a number, which pqlite works out from the order of the OIDs of the partitions, as it has not made it.
func checkDetachReferences(ctx context.Context, x *Ctx, root, p *catalog.Class, cond string) error {
	fks, err := x.Tx.AllReferencingFKs(ctx, root.OID)
	if err != nil {
		return err
	}
	for _, fk := range fks {
		child, err := x.Tx.Class(ctx, fk.RelID)
		if err != nil {
			return err
		}
		childAttrs, err := x.Tx.Attributes(ctx, fk.RelID)
		if err != nil {
			return err
		}
		rootAttrs, err := x.Tx.Attributes(ctx, root.OID)
		if err != nil {
			return err
		}
		var sel, nonnull, join []string
		var names []string
		var types []uint32
		for i, num := range fk.Key {
			a := attrByNum(childAttrs, num)
			col := "fk." + catalog.PhysColumn(child, a)
			sel = append(sel, col)
			nonnull = append(nonnull, col+" IS NOT NULL")
			join = append(join, "pk."+catalog.PhysColumn(root, attrByNum(rootAttrs, fk.FKey[i]))+" = "+col)
			names = append(names, a.Name)
			types = append(types, a.TypeID)
		}
		sep := " AND "
		if fk.MatchType == 'f' {
			sep = " OR "
		}
		where := strings.Join(join, " AND ")
		if cond != "" {
			where = "(" + cond + ") AND " + where
		}
		rows, err := rawRows(ctx, x, len(sel), `SELECT `+strings.Join(sel, ", ")+` FROM `+catalog.PhysTable(child)+` AS fk WHERE (`+strings.Join(nonnull, sep)+
			`) AND EXISTS (SELECT 1 FROM `+catalog.PhysTable(root)+` AS pk WHERE `+where+`) LIMIT 1`)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			continue
		}
		name, err := detachedKeyName(ctx, x, root, p, fk)
		if err != nil {
			return err
		}
		pe := pgerr.New(pgerr.ForeignKeyViolation, `removing partition "%s" violates foreign key constraint "%s"`, p.Name, name)
		pe.Detail = "Key " + KeyDescription(x.env(), names, types, rows[0]) + ` is still referenced from table "` + child.Name + `".`
		pe.Constraint = name
		return inTable(ctx, x, child, pe)
	}
	return nil
}

// detachedKeyName is the name of the foreign key fk, which references the root, as it is of the partition p: the one that
// addFkConstraint gives the clone for p (tablecmds.c:11398), which is the supplied name and the first number that no constraint
// of the schema has. PostgreSQL makes the clones when the key is made, for the partitions that the table has then, depth first in
// the order of the partition descriptors (addFkRecurseReferenced, :11541), and for each partition made or attached later,
// when it is. pqlite keeps no clone and no time, so the partitions that have an OID below that of the key are those of the
// first kind, and the others are taken in the order of their OIDs. A number that a detach or a drop freed is not used again.
func detachedKeyName(ctx context.Context, x *Ctx, root, p *catalog.Class, fk *catalog.Constraint) (string, error) {
	var first, later []*catalog.Class
	var walk func(cl *catalog.Class) error
	walk = func(cl *catalog.Class) error {
		parts, err := orderedPartitions(ctx, x, cl)
		if err != nil {
			return err
		}
		for _, d := range parts {
			if d.OID < fk.OID {
				first = append(first, d)
			} else {
				later = append(later, d)
			}
			if d.Kind == 'p' {
				if err := walk(d); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return "", err
	}
	slices.SortFunc(later, func(a, b *catalog.Class) int { return int(a.OID) - int(b.OID) })
	var taken []string
	for _, d := range append(first, later...) {
		name, err := chooseConstraintName(ctx, x, fk.Name, "", "", fk.Namespace, taken)
		if err != nil || d.OID == p.OID {
			return name, err
		}
		taken = append(taken, name)
	}
	return fk.Name, nil
}

// detachAddCheck is DetachAddConstraintIfNeeded (tablecmds.c:22214): a CHECK for the partition constraint qual, with the
// name that a CHECK is given, unless a constraint of p implies it already. PostgreSQL tests that by proof; pqlite finds each
// of the conditions of qual in a CHECK of p or, for a NOT NULL test, in a column that is NOT NULL, which is less.
func detachAddCheck(ctx context.Context, x *Ctx, p *catalog.Class, qual analyze.Expr) error {
	if qual == nil {
		return nil
	}
	qual, err := x.Analyzer().Fold(ctx, qual)
	if err != nil {
		return err
	}
	attrs, err := x.Tx.Attributes(ctx, p.OID)
	if err != nil {
		return err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, p.OID)
	if err != nil {
		return err
	}
	var have []analyze.Expr
	for _, c := range cons {
		if c.Type != 'c' || !c.Enforced || !c.Validated {
			continue
		}
		n, err := analyze.UnmarshalNode(c.Bin)
		if err != nil {
			return err
		}
		if e, ok := n.(analyze.Expr); ok {
			have = append(have, conjuncts(e)...)
		}
	}
	implied := true
	for _, q := range conjuncts(qual) {
		if slices.ContainsFunc(have, func(h analyze.Expr) bool { return analyze.ExprEqual(h, q) }) {
			continue
		}
		if nt, ok := q.(*analyze.NullTest); ok && nt.Test == analyze.IsNotNull {
			if v, ok := nt.Arg.(*analyze.Var); ok && v.LevelsUp == 0 {
				if a := attrByNum(attrs, v.Att); a != nil && a.NotNull {
					continue
				}
			}
		}
		implied = false
		break
	}
	if implied {
		return nil
	}
	name, err := storeCheck(ctx, x, p, &nodes.Constraint{IsEnforced: true, InitiallyValid: true}, qual, nil)
	if err != nil {
		return err
	}
	if err := addCheckCount(ctx, x, p.OID); err != nil {
		return err
	}
	return addCheckBelow(ctx, x, p, qual, name)
}

// addCheckCount counts one more CHECK in relchecks of the table relid.
func addCheckCount(ctx context.Context, x *Ctx, relid uint32) error {
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	upd := *cl
	upd.Checks++
	return x.Tx.UpdateClass(ctx, &upd)
}

// addCheckBelow gives each partition below the partitioned table r the CHECK qual that r has been given as name: not local and
// inherited once, as the recursion of ATAddCheckNNConstraint (tablecmds.c:10554) leaves it. A partition that has a constraint of
// that name is left as it is (PostgreSQL merges them).
func addCheckBelow(ctx context.Context, x *Ctx, r *catalog.Class, qual analyze.Expr, name string) error {
	parts, err := partsOf(ctx, x, r)
	if err != nil {
		return err
	}
	for _, c := range parts {
		old, err := x.Tx.ConstraintByName(ctx, c.OID, name)
		if err != nil {
			return err
		}
		if old == nil {
			if _, err := storeCheck(ctx, x, c, &nodes.Constraint{Conname: name, IsEnforced: true, InitiallyValid: true}, qual, nil); err != nil {
				return err
			}
			stored, err := x.Tx.ConstraintByName(ctx, c.OID, name)
			if err != nil {
				return err
			}
			stored = stored.Clone()
			stored.IsLocal, stored.InhCount = false, 1
			if err := x.Tx.UpdateConstraint(ctx, stored); err != nil {
				return err
			}
			if err := addCheckCount(ctx, x, c.OID); err != nil {
				return err
			}
		}
		if err := addCheckBelow(ctx, x, c, qual, name); err != nil {
			return err
		}
	}
	return nil
}

// conjuncts is the conditions that e is the AND of.
func conjuncts(e analyze.Expr) []analyze.Expr {
	if and, ok := e.(*analyze.BoolExpr); ok && and.Op == analyze.AndExpr {
		var out []analyze.Expr
		for _, a := range and.Args {
			out = append(out, conjuncts(a)...)
		}
		return out
	}
	return []analyze.Expr{e}
}

// detachTable is the SQLite side of the detach: the table of the root without the routing to p, the table of p with the rows
// of the root that meet cond, and the SQLite indexes of every index of p, which has had none (D7).
func detachTable(ctx context.Context, x *Ctx, root, p *catalog.Class, cond string) error {
	if err := createPhys(ctx, x, p.OID); err != nil {
		return err
	}
	attrs, err := x.Tx.Attributes(ctx, root.OID)
	if err != nil {
		return err
	}
	var cols []string
	for _, a := range attrs {
		if !a.IsDropped && a.Generated == 0 {
			cols = append(cols, "c"+strconv.Itoa(int(a.Num)))
		}
	}
	list := strings.Join(cols, ", ")
	where := ""
	if cond != "" {
		where = " WHERE " + cond
	}
	// The rows that a CHECK that is NOT VALID was never tested on move with it, as PostgreSQL moves no row.
	if _, err := x.Conn.Exec(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
		return err
	}
	_, err = x.Conn.Exec(ctx, `INSERT INTO t`+strconv.FormatUint(uint64(p.OID), 10)+` (`+list+`) SELECT `+list+` FROM `+catalog.PhysTable(root)+where+` ORDER BY rowid`)
	if _, perr := x.Conn.Exec(ctx, `PRAGMA ignore_check_constraints = OFF`); err == nil {
		err = perr
	}
	if err != nil {
		return err
	}
	if _, err := x.Conn.Exec(ctx, `DELETE FROM `+catalog.PhysTable(root)+where); err != nil {
		return err
	}
	if err := installDDL(ctx, x, root.OID); err != nil {
		return err
	}
	indexes, err := x.Tx.IndexesOf(ctx, p.OID)
	if err != nil {
		return err
	}
	for _, ix := range indexes {
		if err := buildIndex(ctx, x, ix.IndexRelID); err != nil {
			return err
		}
	}
	return nil
}
