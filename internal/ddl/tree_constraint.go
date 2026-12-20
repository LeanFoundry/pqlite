package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The constraints of a partitioned table and of its partitions. A tree has one SQLite table, the root's, so a CHECK or a
// NOT NULL that a partition has of its own is a CHECK of that table that holds for the rows the partition takes (guardedDDL),
// and what a partitioned table has is in its own constraints, which the partitions below it have as clones (coninhcount 1,
// not local) that the SQLite table does not repeat. These functions are the constraint subcommands of ALTER TABLE for
// a table that is in a tree: they change the catalog rows of the table and its partitions as PostgreSQL does, one level
// of partitions at a time, check the rows of each partition that is given a constraint, and write the SQLite table once.

// isTree reports whether rel is a partitioned table or a partition.
func isTree(rel *catalog.Class) bool { return rel.Kind == 'p' || rel.IsPartition }

// treeQual is the SQL that is true for the rows of the SQLite table that belong to rel, the rows of its partitions below it
// too; empty for a table that has the whole SQLite table, a root, and for a partition that takes every row.
func treeQual(ctx context.Context, x *Ctx, rel *catalog.Class) (string, error) {
	if !rel.IsPartition {
		return "", nil
	}
	q, err := analyze.PartitionQual(ctx, x.Tx.Snapshot, rel)
	if err != nil || q == nil {
		return "", err
	}
	return rewrite.RelExprSQL(ctx, x.Tx.Snapshot, rel, q)
}

// rowsHave reports whether a row of rel has cond, SQL over the columns of the SQLite table.
func rowsHave(ctx context.Context, x *Ctx, rel *catalog.Class, cond string) (bool, error) {
	qual, err := treeQual(ctx, x, rel)
	if err != nil {
		return false, err
	}
	if qual != "" {
		cond = "(" + qual + ") AND " + cond
	}
	return rowExists(ctx, x, `SELECT 1 FROM `+catalog.PhysTable(rel)+` WHERE `+cond+` LIMIT 1`)
}

// partsOf is the partitions of rel, none for a table that is not partitioned.
func partsOf(ctx context.Context, x *Ctx, rel *catalog.Class) ([]*catalog.Class, error) {
	if rel.Kind != 'p' {
		return nil, nil
	}
	return x.Tx.PartitionsOf(ctx, rel.OID)
}

// checkScan is a partition that has been given a CHECK whose rows ATRewriteTable (tablecmds.c:6000) will test.
type checkScan struct {
	rel *catalog.Class
	con *catalog.Constraint
}

// addCheckTree is ATAddCheckNNConstraint (tablecmds.c:10554) for a CHECK on a partitioned table or a partition: the
// constraint is stored on the table, local; and, unless it is NO INHERIT, on each partition, one level after the other,
// by the name that the table gave it, not local and inherited once, or merged with the constraint that the partition has
// of that name (MergeWithExistingConstraint, heap.c:3102). A constraint that is merged is not
// visited again, nor is anything below it. The rows of each partition that is given one are tested after all are.
func addCheckTree(ctx context.Context, x *Ctx, rel *catalog.Class, con *nodes.Constraint, recurse bool) error {
	e, err := x.Analyzer().CookCheck(ctx, "", con.RawExpr, rel)
	if err != nil {
		return err
	}
	cc := *con
	var scans []checkScan
	var add func(id uint32, recursing bool) error
	add = func(id uint32, recursing bool) error {
		r, err := x.Tx.Class(ctx, id)
		if err != nil {
			return err
		}
		if r == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", id)
		}
		if cc.Conname != "" {
			old, err := x.Tx.ConstraintByName(ctx, r.OID, cc.Conname)
			if err != nil {
				return err
			}
			if old != nil {
				return mergeCheck(ctx, x, r, old, e, &cc, recursing)
			}
		}
		if cc.IsNoInherit && r.Kind == 'p' {
			return pgerr.New(pgerr.InvalidTableDefinition, `cannot add NO INHERIT constraint to partitioned table "%s"`, r.Name)
		}
		name, err := storeCheck(ctx, x, r, &cc, e, nil)
		if err != nil {
			return err
		}
		cc.Conname = name
		stored, err := x.Tx.ConstraintByName(ctx, r.OID, name)
		if err != nil {
			return err
		}
		if recursing {
			stored = stored.Clone()
			stored.IsLocal, stored.InhCount = false, 1
			if err := x.Tx.UpdateConstraint(ctx, stored); err != nil {
				return err
			}
		}
		upd := *r
		upd.Checks++
		if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
			return err
		}
		if stored.Enforced && stored.Validated && r.Kind != 'p' {
			scans = append(scans, checkScan{&upd, stored})
		}
		if cc.IsNoInherit {
			return nil
		}
		parts, err := partsOf(ctx, x, r)
		if err != nil {
			return err
		}
		if !recurse && len(parts) > 0 {
			return pgerr.New(pgerr.InvalidTableDefinition, "constraint must be added to child tables too")
		}
		for _, p := range parts {
			if err := add(p.OID, true); err != nil {
				return err
			}
		}
		return nil
	}
	if err := add(rel.OID, false); err != nil {
		return err
	}
	for _, s := range scans {
		if err := checkRows(ctx, x, s.rel, s.con); err != nil {
			return err
		}
	}
	return installDDL(ctx, x, rel.OID)
}

// mergeCheck is MergeWithExistingConstraint (heap.c:3102): the CHECK con, which the table r has of the name that a constraint
// being added has, is the same constraint if it has the expression e, and it may be merged if the table is given the
// constraint by the table above it. A partition has one parent, so it takes the constraint as inherited, and
// is not local, whoever gave it.
func mergeCheck(ctx context.Context, x *Ctx, r *catalog.Class, old *catalog.Constraint, e analyze.Expr, con *nodes.Constraint, recursing bool) error {
	found := false
	if old.Type == 'c' {
		n, err := analyze.UnmarshalNode(old.Bin)
		if err != nil {
			return err
		}
		oe, ok := n.(analyze.Expr)
		found = ok && analyze.ExprEqual(oe, e)
	}
	if !found || !recursing {
		return pgerr.New(pgerr.DuplicateObject, `constraint "%s" for relation "%s" already exists`, old.Name, r.Name)
	}
	conflict := func(what string) error {
		return pgerr.New(pgerr.InvalidObjectDefinition, `constraint "%s" conflicts with %s on relation "%s"`, old.Name, what, r.Name)
	}
	switch {
	case old.NoInherit:
		return conflict("non-inherited constraint")
	case old.InhCount > 0 && con.IsNoInherit:
		return conflict("inherited constraint")
	case con.InitiallyValid && old.Enforced && !old.Validated:
		return conflict("NOT VALID constraint")
	case con.IsEnforced && !old.Enforced:
		return conflict("NOT ENFORCED constraint")
	}
	x.notice(pgerr.SuccessfulCompletion, `merging constraint "%s" with inherited definition`, old.Name)
	upd := old.Clone()
	if r.IsPartition {
		upd.InhCount, upd.IsLocal = 1, false
	} else {
		upd.InhCount++
	}
	return x.Tx.UpdateConstraint(ctx, upd)
}

// addNotNullTree is ATExecSetNotNull (tablecmds.c:8510), and with explicit, which is ADD CONSTRAINT ... NOT NULL, the
// part of ATAddCheckNNConstraint (tablecmds.c:10554) that is for it, for the column col of a partitioned table or a
// partition: the constraint is stored on the table, as AdjustNotNullInheritance (pg_constraint.c:745) allows if the
// column has one, and on each partition below it by the name the table gave it, and the rows of each partition that
// is given one are tested after all are.
func addNotNullTree(ctx context.Context, x *Ctx, rel *catalog.Class, col, name string, noInherit, explicit, recurse bool) error {
	var scans []*catalog.Class
	var add func(id uint32, name string, recursing bool) error
	add = func(id uint32, name string, recursing bool) error {
		r, err := x.Tx.Class(ctx, id)
		if err != nil {
			return err
		}
		if r == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", id)
		}
		a, err := columnByName(ctx, x, r.OID, col)
		if err != nil {
			return err
		}
		switch {
		case a == nil:
			return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, col, r.Name)
		case a.Num <= 0 && explicit:
			return pgerr.New(pgerr.FeatureNotSupported, `cannot add not-null constraint on system column "%s"`, col)
		case a.Num <= 0:
			return pgerr.New(pgerr.FeatureNotSupported, `cannot alter system column "%s"`, col)
		}
		cons, err := x.Tx.ConstraintsOf(ctx, r.OID)
		if err != nil {
			return err
		}
		parts, err := partsOf(ctx, x, r)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'n' && slices.Contains(c.Key, a.Num) }); i >= 0 {
			old := cons[i].Clone()
			if explicit {
				// AdjustNotNullInheritance
				if noInherit != old.NoInherit {
					pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot change NO INHERIT status of NOT NULL constraint "%s" on relation "%s"`, old.Name, r.Name)
					pe.Hint = "You might need to make the existing constraint inheritable using ALTER TABLE ... ALTER CONSTRAINT ... INHERIT."
					return pe
				}
				if !old.Validated {
					pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `incompatible NOT VALID constraint "%s" on relation "%s"`, old.Name, r.Name)
					pe.Hint = "You might need to validate it using ALTER TABLE ... VALIDATE CONSTRAINT."
					return pe
				}
				if !recursing && name != "" && name != old.Name {
					pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot create not-null constraint "%s" on column "%s" of table "%s"`, name, col, r.Name)
					pe.Detail = `A not-null constraint named "` + old.Name + `" already exists for this column.`
					return pe
				}
			} else if old.NoInherit && recurse {
				return pgerr.New(pgerr.FeatureNotSupported, `cannot change NO INHERIT status of NOT NULL constraint "%s" on relation "%s"`, old.Name, r.Name)
			}
			switch {
			case recursing:
				old.InhCount++
			case !old.IsLocal:
				old.IsLocal = true
			default:
				return nil
			}
			return x.Tx.UpdateConstraint(ctx, old)
		}
		if !explicit && !recurse && len(parts) > 0 && r.Kind == 'p' {
			pe := pgerr.New(pgerr.InvalidTableDefinition, "constraint must be added to child tables too")
			pe.Hint = "Do not specify the ONLY keyword."
			return pe
		}
		if !recursing {
			if name == "" {
				if name, err = chooseConstraintName(ctx, x, r.Name, col, "not_null", r.Namespace, nil); err != nil {
					return err
				}
			}
		}
		if err := insertNotNull(ctx, x, r, name, a.Num, noInherit); err != nil {
			return err
		}
		if recursing {
			stored, err := x.Tx.ConstraintByName(ctx, r.OID, name)
			if err != nil {
				return err
			}
			stored = stored.Clone()
			stored.IsLocal, stored.InhCount = false, 1
			if err := x.Tx.UpdateConstraint(ctx, stored); err != nil {
				return err
			}
		}
		if !a.NotNull {
			upd := *a
			upd.NotNull = true
			if err := x.Tx.UpdateAttribute(ctx, &upd); err != nil {
				return err
			}
		}
		if r.Kind != 'p' {
			scans = append(scans, r)
		}
		if noInherit {
			return nil
		}
		if explicit && !recurse && len(parts) > 0 {
			return pgerr.New(pgerr.InvalidTableDefinition, "constraint must be added to child tables too")
		}
		if !recurse {
			return nil
		}
		for _, p := range parts {
			if err := add(p.OID, name, true); err != nil {
				return err
			}
		}
		return nil
	}
	if err := add(rel.OID, name, false); err != nil {
		return err
	}
	for _, leaf := range scans {
		a, err := columnByName(ctx, x, leaf.OID, col)
		if err != nil {
			return err
		}
		nulls, err := rowsHave(ctx, x, leaf, catalog.PhysColumn(leaf, a)+" IS NULL")
		if err != nil {
			return err
		}
		if nulls {
			return notNullRowError(ctx, x, leaf, col)
		}
	}
	return installDDL(ctx, x, rel.OID)
}

// dropNotNullTree is ATExecDropNotNull (tablecmds.c:8343) for a partitioned table or a partition.
func dropNotNullTree(ctx context.Context, x *Ctx, rel *catalog.Class, col string, recurse bool) error {
	a, err := userColumn(ctx, x, rel, col)
	if err != nil {
		return err
	}
	if !a.NotNull {
		return nil
	}
	if a.Identity != 0 {
		return pgerr.New(pgerr.SyntaxError, `column "%s" of relation "%s" is an identity column`, col, rel.Name)
	}
	if rel.IsPartition {
		pa, err := columnByName(ctx, x, rel.Parent, col)
		if err != nil {
			return err
		}
		if pa != nil && pa.NotNull {
			return pgerr.New(pgerr.InvalidTableDefinition, `column "%s" is marked NOT NULL in parent table`, col)
		}
	}
	cons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'n' && slices.Contains(c.Key, a.Num) })
	if i < 0 {
		return pgerr.New(pgerr.InternalError, `could not find not-null constraint on column "%s", relation "%s"`, col, rel.Name)
	}
	return dropConstraintTree(ctx, x, rel, cons[i], nodes.DROP_RESTRICT, recurse, false)
}

// dropConstraintTree is dropconstraint_internal (tablecmds.c:14729) for the CHECK or NOT NULL constraint con of
// the partitioned table or partition rel: the constraint goes, and with it, unless it is NO INHERIT, the clone of
// each partition that has no other source, one level of partitions after the other; a partition that is given the constraint
// by another source, or whose constraint stays because the statement says ONLY, has one parent fewer. A constraint that
// the table inherits is not dropped, unless the table above it is dropping it.
func dropConstraintTree(ctx context.Context, x *Ctx, rel *catalog.Class, con *catalog.Constraint, behavior nodes.DropBehavior, recurse, recursing bool) error {
	if con.InhCount > 0 && !recursing {
		return pgerr.New(pgerr.InvalidTableDefinition, `cannot drop inherited constraint "%s" of relation "%s"`, con.Name, rel.Name)
	}
	var col string
	if con.Type == 'n' {
		attrs, err := x.Tx.Attributes(ctx, rel.OID)
		if err != nil {
			return err
		}
		a := attrByNum(attrs, con.Key[0])
		if a == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", con.Key[0], rel.OID)
		}
		col = a.Name
		if err := resetNotNull(ctx, x, rel, a); err != nil {
			return err
		}
	}
	var parts []*catalog.Class
	if (con.Type == 'c' || con.Type == 'n') && !con.NoInherit {
		var err error
		if parts, err = partsOf(ctx, x, rel); err != nil {
			return err
		}
	}
	for _, p := range parts {
		var child *catalog.Constraint
		if con.Type == 'n' {
			a, err := columnByName(ctx, x, p.OID, col)
			if err != nil {
				return err
			}
			cons, err := x.Tx.ConstraintsOf(ctx, p.OID)
			if err != nil {
				return err
			}
			if i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return a != nil && c.Type == 'n' && slices.Contains(c.Key, a.Num) }); i >= 0 {
				child = cons[i]
			}
			if child == nil {
				return pgerr.New(pgerr.InternalError, `cache lookup failed for not-null constraint on column "%s" of relation %d`, col, p.OID)
			}
		} else {
			var err error
			if child, err = x.Tx.ConstraintByName(ctx, p.OID, con.Name); err != nil {
				return err
			}
			if child == nil {
				return pgerr.New(pgerr.UndefinedObject, `constraint "%s" of relation "%s" does not exist`, con.Name, p.Name)
			}
		}
		if child.InhCount <= 0 {
			return pgerr.New(pgerr.InternalError, `relation %d has non-inherited constraint "%s"`, p.OID, child.Name)
		}
		if recurse && child.InhCount == 1 && !child.IsLocal {
			if err := dropConstraintTree(ctx, x, p, child, behavior, recurse, true); err != nil {
				return err
			}
			continue
		}
		upd := child.Clone()
		upd.InhCount--
		if !recurse && upd.InhCount == 0 {
			upd.IsLocal = true
		}
		if err := x.Tx.UpdateConstraint(ctx, upd); err != nil {
			return err
		}
	}
	return performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: constraintRelationID, ObjectID: con.OID}}, behavior)
}

// validateTree is ATExecValidateConstraint (tablecmds.c:13557) for the CHECK con of a partitioned table or a partition:
// every partition below it that has the constraint not valid is validated first, and then the table; a table whose constraint is
// valid already is left, and so is what is below it that is not. The rows of each partition that has one are tested
// in the order that find_all_inheritors gives, and the constraints are valid after all are.
func validateTree(ctx context.Context, x *Ctx, rel *catalog.Class, con *catalog.Constraint, recurse bool) error {
	var below []uint32
	if !con.NoInherit {
		var err error
		if below, err = levelOrder(ctx, x, rel.OID); err != nil {
			return err
		}
	}
	if len(below) > 0 && !recurse {
		return pgerr.New(pgerr.InvalidTableDefinition, "constraint must be validated on child tables too")
	}
	queue := []checkScan{}
	for _, id := range below {
		p, err := x.Tx.Class(ctx, id)
		if err != nil {
			return err
		}
		c, err := x.Tx.ConstraintByName(ctx, p.OID, con.Name)
		if err != nil {
			return err
		}
		if c == nil {
			return pgerr.New(pgerr.UndefinedObject, `constraint "%s" of relation "%s" does not exist`, con.Name, p.Name)
		}
		if c.Type != 'c' {
			pe := pgerr.New(pgerr.WrongObjectType, `cannot validate constraint "%s" of relation "%s"`, c.Name, p.Name)
			pe.Detail = "This operation is not supported for this type of constraint."
			return pe
		}
		if !c.Enforced {
			return pgerr.New(pgerr.ObjectNotInPrerequisiteState, "cannot validate NOT ENFORCED constraint")
		}
		if !c.Validated {
			queue = append(queue, checkScan{p, c})
		}
	}
	queue = append(queue, checkScan{rel, con})
	for _, s := range queue {
		if s.rel.Kind == 'p' {
			continue
		}
		if err := checkRows(ctx, x, s.rel, s.con); err != nil {
			return err
		}
	}
	for _, s := range queue {
		upd := s.con.Clone()
		upd.Validated = true
		if err := x.Tx.UpdateConstraint(ctx, upd); err != nil {
			return err
		}
	}
	return nil
}
