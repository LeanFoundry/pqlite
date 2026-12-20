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

// attachPartition is ATExecAttachPartition (tablecmds.c:21000): the table that cmd names becomes a partition of rel with
// the bound of cmd, and its rows go to the SQLite table of the root of rel's tree, which has the table of the partition
// no more. Every check is made before anything is written, in the order of PostgreSQL, whose phase 3 (the rows against the
// partition constraint and the foreign keys) is part of it. What pqlite cannot do is 0A000, but is returned after the last
// check of PostgreSQL, as an error that PostgreSQL gives for the table would come first.
func attachPartition(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.PartitionCmd) error {
	if x.Fn != nil {
		saved := x.Conn.Data
		x.Conn.Data = x.Fn
		defer func() { x.Conn.Data = saved }()
	}
	p, err := loadPartParent(ctx, x, rel)
	if err != nil {
		return err
	}
	bound, err := transformPartitionBound(ctx, x, p, cmd.Bound)
	if err != nil {
		return err
	}
	src, err := openRelation(ctx, x, cmd.Name)
	if err != nil {
		return err
	}
	if err := checkAttachSource(ctx, x, rel, src); err != nil {
		return err
	}
	srcAttrs, err := x.Tx.Attributes(ctx, src.OID)
	if err != nil {
		return err
	}
	if err := checkAttachColumns(p, src, srcAttrs); err != nil {
		return err
	}
	if err := checkNewPartitionBound(ctx, x, src.Name, p, bound); err != nil {
		return err
	}
	plan := &attachPlan{}
	if err := plan.mergeAttributes(ctx, x, p, src, srcAttrs); err != nil {
		return err
	}
	if err := plan.mergeConstraints(ctx, x, rel, src, srcAttrs); err != nil {
		return err
	}
	if err := plan.matchIndexes(ctx, x, rel, src); err != nil {
		return err
	}
	fks, err := plan.checkKeys(ctx, x, rel, src)
	if err != nil {
		return err
	}
	if !plan.renumbered {
		if err := validateAttachedRows(ctx, x, rel, src, bound); err != nil {
			return err
		}
	}
	if err := checkDefaultPartitionContents(ctx, x, p, bound); err != nil {
		return err
	}
	if !plan.renumbered {
		if err := checkAttachOrphans(ctx, x, src, srcAttrs, fks); err != nil {
			return err
		}
	}
	if plan.refusal != nil {
		return plan.refusal
	}
	return plan.write(ctx, x, rel, src, bound)
}

// checkAttachSource is what ATExecAttachPartition checks of the table src before it looks at its columns: that it is a
// table that can become a partition of rel.
func checkAttachSource(ctx context.Context, x *Ctx, rel, src *catalog.Class) error {
	if !(atTable | atPartTable).allows(src.Kind) {
		pe := pgerr.New(pgerr.WrongObjectType, `ALTER action ATTACH PARTITION cannot be performed on relation "%s"`, src.Name)
		pe.Detail = notSupportedDetail(src.Kind)
		return pe
	}
	if src.IsPartition {
		return pgerr.New(pgerr.WrongObjectType, `"%s" is already a partition`, src.Name)
	}
	if src.OfType != 0 {
		return pgerr.New(pgerr.WrongObjectType, "cannot attach a typed table as partition")
	}
	below, err := x.Tx.DescendantsOf(ctx, src.OID)
	if err != nil {
		return err
	}
	if src.OID == rel.OID || slices.ContainsFunc(below, func(c *catalog.Class) bool { return c.OID == rel.OID }) {
		pe := pgerr.New(pgerr.DuplicateTable, "circular inheritance not allowed")
		pe.Detail = `"` + rel.Name + `" is already a child of "` + src.Name + `".`
		return pe
	}
	switch {
	case rel.Persistence != 't' && src.Persistence == 't':
		return pgerr.New(pgerr.WrongObjectType, `cannot attach a temporary relation as partition of permanent relation "%s"`, rel.Name)
	case rel.Persistence == 't' && src.Persistence != 't':
		return pgerr.New(pgerr.WrongObjectType, `cannot attach a permanent relation as partition of temporary relation "%s"`, rel.Name)
	case src.Persistence == 't' && src.Namespace != x.Path.Temp:
		return pgerr.New(pgerr.WrongObjectType, "cannot attach temporary relation of another session as partition")
	}
	return nil
}

// checkAttachColumns is the loop of ATExecAttachPartition (tablecmds.c:21127) over the columns of src: none is an identity
// column, and each is a column of the partitioned table.
func checkAttachColumns(p *partParent, src *catalog.Class, srcAttrs []*catalog.Attribute) error {
	for _, a := range srcAttrs {
		if a.IsDropped {
			continue
		}
		if a.Identity != 0 {
			pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `table "%s" being attached contains an identity column "%s"`, src.Name, a.Name)
			pe.Detail = "The new partition may not contain an identity column."
			return pe
		}
		if !slices.ContainsFunc(p.attrs, func(o *catalog.Attribute) bool { return !o.IsDropped && o.Name == a.Name }) {
			pe := pgerr.New(pgerr.DatatypeMismatch, `table "%s" contains column "%s" not found in parent "%s"`, src.Name, a.Name, p.cl.Name)
			pe.Detail = "The new partition may contain only the columns present in parent."
			return pe
		}
	}
	return nil
}

// attachMatch is an index of the partitioned table and the index of the source that is attached to it, with the
// constraints that they are the indexes of.
type attachMatch struct {
	parent, child *catalog.Index
	pcon, ccon    *catalog.Constraint
}

// attachPlan is what the checks of an ATTACH PARTITION have found to write: the columns and constraints of the source that
// the partitioned table gives, as they are after it, and the indexes that are attached.
type attachPlan struct {
	attrs   []*catalog.Attribute
	cons    []*catalog.Constraint
	indexes []attachMatch
	slots   []*catalog.Attribute // the dropped columns of the partitioned table that src has no slot for yet
	// refusal is what pqlite cannot do for the table, 0A000, which is returned after every check of PostgreSQL has passed. It is the
	// first that the checks found.
	refusal error
	// renumbered is set when the columns of src have other numbers than those of the partitioned table, whose partition
	// constraint and foreign keys the rows of src cannot be tested against by number.
	renumbered bool
}

// refuse keeps err, unless an earlier refusal is kept already.
func (pl *attachPlan) refuse(err error) {
	if pl.refusal == nil {
		pl.refusal = err
	}
}

// mergeAttributes is MergeAttributesIntoExisting (tablecmds.c:18223): each column of the partitioned table has a column of
// src of the name, the type, the modifier, the collation, the NOT NULL and the generated kind that it has, which is
// then inherited, not local. The columns have the same numbers in both (D6), as the tree is one SQLite table that
// names them by number; a generated column has the expression of the partitioned table's, as that is the one that the
// table computes (R4).
func (pl *attachPlan) mergeAttributes(ctx context.Context, x *Ctx, p *partParent, src *catalog.Class, srcAttrs []*catalog.Attribute) error {
	parentCons, err := x.Tx.ConstraintsOf(ctx, p.cl.OID)
	if err != nil {
		return err
	}
	var gen bool
	for _, pa := range p.attrs {
		if pa.IsDropped {
			continue
		}
		i := slices.IndexFunc(srcAttrs, func(a *catalog.Attribute) bool { return !a.IsDropped && a.Name == pa.Name })
		if i < 0 {
			return pgerr.New(pgerr.DatatypeMismatch, `child table is missing column "%s"`, pa.Name)
		}
		ca := srcAttrs[i]
		switch {
		case pa.TypeID != ca.TypeID || pa.TypMod != ca.TypMod:
			return pgerr.New(pgerr.DatatypeMismatch, `child table "%s" has different type for column "%s"`, src.Name, pa.Name)
		case pa.Collation != ca.Collation:
			return pgerr.New(pgerr.CollationMismatch, `child table "%s" has different collation for column "%s"`, src.Name, pa.Name)
		case pa.NotNull && !ca.NotNull && slices.ContainsFunc(parentCons, func(c *catalog.Constraint) bool {
			return c.Type == 'n' && slices.Contains(c.Key, pa.Num) && !c.NoInherit
		}):
			return pgerr.New(pgerr.DatatypeMismatch, `column "%s" in child table "%s" must be marked NOT NULL`, pa.Name, src.Name)
		case pa.Generated != 0 && ca.Generated == 0:
			return pgerr.New(pgerr.DatatypeMismatch, `column "%s" in child table must be a generated column`, pa.Name)
		case ca.Generated != 0 && pa.Generated == 0:
			return pgerr.New(pgerr.DatatypeMismatch, `column "%s" in child table must not be a generated column`, pa.Name)
		}
		if ca.Num != pa.Num {
			pl.refuse(notYet("ATTACH PARTITION of a table whose columns are not in the order of those of the partitioned table"))
			pl.renumbered = true
		}
		if pa.Generated != 0 && !gen {
			same, err := sameGeneration(ctx, x, p.cl.OID, pa.Num, src.OID, ca.Num)
			if err != nil {
				return err
			}
			if !same {
				pl.refuse(notYet("ATTACH PARTITION of a table whose generated column has another expression than the partitioned table's"))
				gen = true
			}
		}
		upd := *ca
		upd.IsLocal, upd.InhCount = false, 1
		pl.attrs = append(pl.attrs, &upd)
	}
	switch {
	case len(srcAttrs) > len(p.attrs):
		pl.refuse(notYet("ATTACH PARTITION of a table with more column slots, dropped columns included, than the partitioned table"))
	case len(srcAttrs) < len(p.attrs):
		pl.slots = p.attrs[len(srcAttrs):]
	}
	return nil
}

// sameGeneration reports whether the generated column anum of the table a and the column bnum of the table b have the
// same generation expression.
func sameGeneration(ctx context.Context, x *Ctx, a uint32, anum int16, b uint32, bnum int16) (bool, error) {
	exprOf := func(relid uint32, num int16) (analyze.Expr, error) {
		defs, err := x.Tx.AttrDefs(ctx, relid)
		if err != nil {
			return nil, err
		}
		for _, d := range defs {
			if d.Num != num {
				continue
			}
			n, err := analyze.UnmarshalNode(d.Bin)
			if err != nil {
				return nil, err
			}
			e, _ := n.(analyze.Expr)
			return e, nil
		}
		return nil, nil
	}
	ea, err := exprOf(a, anum)
	if err != nil {
		return false, err
	}
	eb, err := exprOf(b, bnum)
	if err != nil {
		return false, err
	}
	return ea != nil && eb != nil && analyze.ExprEqual(ea, eb), nil
}

// mergeConstraints is MergeConstraintsIntoExisting (tablecmds.c:18361): each CHECK and NOT NULL of the partitioned table
// that is not NO INHERIT, in the order of the names, has one of src, a CHECK by its name and the same expression and a
// NOT NULL by its column, which becomes inherited, not local. A NOT VALID constraint of src, in it or a partition below it,
// is 0A000: the rows that it has not been tested against would be new rows of the SQLite table of the root.
func (pl *attachPlan) mergeConstraints(ctx context.Context, x *Ctx, rel, src *catalog.Class, srcAttrs []*catalog.Attribute) error {
	parentCons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	srcCons, err := x.Tx.ConstraintsOf(ctx, src.OID)
	if err != nil {
		return err
	}
	parentAttrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return err
	}
	// The number in src of the column of rel that has the number num, which is the same unless the columns are in another order.
	srcNum := func(num int16) int16 {
		pa := attrByNum(parentAttrs, num)
		if i := slices.IndexFunc(srcAttrs, func(a *catalog.Attribute) bool { return !a.IsDropped && pa != nil && a.Name == pa.Name }); i >= 0 {
			return srcAttrs[i].Num
		}
		return 0
	}
	parentCons = slices.Clone(parentCons)
	slices.SortStableFunc(parentCons, func(a, b *catalog.Constraint) int { return strings.Compare(a.Name, b.Name) })
	for _, pc := range parentCons {
		if (pc.Type != 'c' && pc.Type != 'n') || pc.NoInherit {
			continue
		}
		var found *catalog.Constraint
		for _, cc := range srcCons {
			if cc.Type != pc.Type {
				continue
			}
			if pc.Type == 'c' && cc.Name != pc.Name || pc.Type == 'n' && cc.Key[0] != srcNum(pc.Key[0]) {
				continue
			}
			if pc.Type == 'c' {
				same, err := sameCheck(pc, cc)
				if err != nil {
					return err
				}
				// With other column numbers the expressions differ in the numbers of their columns, whatever they say.
				if !same && !pl.renumbered {
					return pgerr.New(pgerr.DatatypeMismatch, `child table "%s" has different definition for check constraint "%s"`, src.Name, pc.Name)
				}
			}
			switch {
			case cc.NoInherit:
				return pgerr.New(pgerr.InvalidObjectDefinition, `constraint "%s" conflicts with non-inherited constraint on child table "%s"`, cc.Name, src.Name)
			case pc.Validated && cc.Enforced && !cc.Validated:
				return pgerr.New(pgerr.InvalidObjectDefinition, `constraint "%s" conflicts with NOT VALID constraint on child table "%s"`, cc.Name, src.Name)
			case pc.Enforced && !cc.Enforced:
				return pgerr.New(pgerr.InvalidObjectDefinition, `constraint "%s" conflicts with NOT ENFORCED constraint on child table "%s"`, cc.Name, src.Name)
			}
			found = cc
			break
		}
		if found == nil {
			if pc.Type == 'n' {
				a := attrByNum(parentAttrs, pc.Key[0])
				return pgerr.New(pgerr.DatatypeMismatch, `column "%s" in child table "%s" must be marked NOT NULL`, a.Name, src.Name)
			}
			return pgerr.New(pgerr.DatatypeMismatch, `child table is missing constraint "%s"`, pc.Name)
		}
		upd := found.Clone()
		upd.IsLocal, upd.InhCount = false, 1
		pl.cons = append(pl.cons, upd)
	}
	tree, err := x.Tx.DescendantsOf(ctx, src.OID)
	if err != nil {
		return err
	}
	for _, t := range append([]*catalog.Class{src}, tree...) {
		cons, err := x.Tx.ConstraintsOf(ctx, t.OID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(cons, func(c *catalog.Constraint) bool {
			return (c.Type == 'c' || c.Type == 'n') && c.Enforced && !c.Validated
		}) {
			pl.refuse(notYet("ATTACH PARTITION of a table with a NOT VALID constraint"))
			return nil
		}
	}
	return nil
}

// sameCheck is constraints_equivalent (tablecmds.c:18158): the CHECK constraints a and b are deferrable alike and have
// the same expression. The columns have the same numbers in both tables, which mergeAttributes has checked.
func sameCheck(a, b *catalog.Constraint) (bool, error) {
	if a.Deferrable != b.Deferrable || a.Deferred != b.Deferred {
		return false, nil
	}
	var es [2]analyze.Expr
	for i, c := range []*catalog.Constraint{a, b} {
		n, err := analyze.UnmarshalNode(c.Bin)
		if err != nil {
			return false, err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return false, pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", c.OID, n)
		}
		es[i] = e
	}
	return analyze.ExprEqual(es[0], es[1]), nil
}

// matchIndexes is AttachPartitionEnsureIndexes (tablecmds.c:21323): the first valid index of src that is not attached
// yet and that CompareIndexInfo (index.c) finds equal to a partitioned index of rel is attached to it, if the partitioned
// index is that of a constraint then the index of src must be one of a constraint of the same type. PostgreSQL makes an index
// of the partition for each index of the partitioned table that has no match; pqlite does not, as the index of the root's
// SQLite table is the one that holds the rows of every partition (D7). The key of each partitioned table of src is in
// each unique index of the tree, as DefineIndex (indexcmds.c:1065) requires for the index that it makes (R5), and a unique
// index or constraint of src that no index of rel matches is 0A000: the SQLite table of src goes, and with it the index.
func (pl *attachPlan) matchIndexes(ctx context.Context, x *Ctx, rel, src *catalog.Class) error {
	parents, err := x.Tx.IndexesOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	children, err := x.Tx.IndexesOf(ctx, src.OID)
	if err != nil {
		return err
	}
	parentCons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	srcCons, err := x.Tx.ConstraintsOf(ctx, src.OID)
	if err != nil {
		return err
	}
	conOf := func(cons []*catalog.Constraint, ix *catalog.Index) *catalog.Constraint {
		for _, c := range cons {
			if c.IndID == ix.IndexRelID && (c.Type == 'p' || c.Type == 'u' || c.Type == 'x') {
				return c
			}
		}
		return nil
	}
	tables, err := partitionedInOrder(ctx, x, src)
	if err != nil {
		return err
	}
	for _, t := range tables {
		key, err := x.Tx.PartitionedTable(ctx, t.OID)
		if err != nil {
			return err
		}
		attrs, err := x.Tx.Attributes(ctx, t.OID)
		if err != nil {
			return err
		}
		cols := make([]*column, len(attrs))
		for i, a := range attrs {
			cols[i] = &column{name: a.Name}
		}
		if err := checkNewKeyInIndexes(ctx, x, t.Name, key, cols, rel); err != nil {
			return err
		}
	}
	attached := map[uint32]bool{}
	for _, pi := range parents {
		pcl, err := x.Tx.Class(ctx, pi.IndexRelID)
		if err != nil {
			return err
		}
		if pcl == nil || pcl.Kind != 'I' {
			continue
		}
		pcon := conOf(parentCons, pi)
		for _, ci := range children {
			ccl, err := x.Tx.Class(ctx, ci.IndexRelID)
			if err != nil {
				return err
			}
			if ccl == nil || ccl.IsPartition || !ci.Valid || attached[ci.IndexRelID] {
				continue
			}
			same, err := sameIndex(ctx, x, ci, ccl, pi, pcl)
			if err != nil {
				return err
			}
			if !same {
				continue
			}
			ccon := conOf(srcCons, ci)
			if pcon != nil && (ccon == nil || ccon.Type != pcon.Type) {
				continue
			}
			attached[ci.IndexRelID] = true
			pl.indexes = append(pl.indexes, attachMatch{pi, ci, pcon, ccon})
			break
		}
	}
	for _, ci := range children {
		if (ci.Unique || ci.Primary) && !attached[ci.IndexRelID] {
			pl.refuse(notYet("ATTACH PARTITION of a table with a unique index or constraint that the partitioned table has no matching index for"))
			break
		}
	}
	return nil
}

// sameIndex is CompareIndexInfo (index.c, 18.7): the index c of a table and the index p of the partitioned table, whose
// columns have the same numbers, are alike if they have the same uniqueness, access method, columns, collations, operator
// families, expressions and predicate.
func sameIndex(ctx context.Context, x *Ctx, c *catalog.Index, ccl *catalog.Class, p *catalog.Index, pcl *catalog.Class) (bool, error) {
	if c.Unique != p.Unique || c.NullsNotDistinct != p.NullsNotDistinct || ccl.AM != pcl.AM || c.NAtts != p.NAtts || c.NKeyAtts != p.NKeyAtts ||
		c.Exclusion || p.Exclusion || !slices.Equal(c.Key, p.Key) || !slices.Equal(c.Collation, p.Collation) {
		return false, nil
	}
	for i := range c.Class {
		cf, err := opclassByOID(ctx, x, c.Class[i])
		if err != nil {
			return false, err
		}
		pf, err := opclassByOID(ctx, x, p.Class[i])
		if err != nil {
			return false, err
		}
		if cf.family != pf.family {
			return false, nil
		}
	}
	if (c.Exprs == "") != (p.Exprs == "") || (c.Pred == "") != (p.Pred == "") {
		return false, nil
	}
	if c.Exprs != "" {
		ce, err := analyze.UnmarshalExprs(c.Exprs)
		if err != nil {
			return false, err
		}
		pe, err := analyze.UnmarshalExprs(p.Exprs)
		if err != nil {
			return false, err
		}
		if len(ce) != len(pe) {
			return false, nil
		}
		for i := range ce {
			if !analyze.ExprEqual(ce[i], pe[i]) {
				return false, nil
			}
		}
	}
	if c.Pred != "" {
		var es [2]analyze.Expr
		for i, s := range []string{c.Pred, p.Pred} {
			n, err := analyze.UnmarshalNode(s)
			if err != nil {
				return false, err
			}
			es[i], _ = n.(analyze.Expr)
		}
		if es[0] == nil || es[1] == nil || !analyze.ExprEqual(es[0], es[1]) {
			return false, nil
		}
	}
	return true, nil
}

// checkAttachKeys is CloneForeignKeyConstraints (tablecmds.c:11858) of the foreign keys of the tree of rel, and what pqlite
// leaves out of it: the table that a foreign key of the tree references is refused (tablecmds.c:12111); a table that
// another one references would keep its rows in PostgreSQL, where pqlite has no table to keep them in (R1); the foreign keys of
// src itself would be those of a partition, which pqlite keeps on the root alone (D7, D8). It returns the foreign keys of the root
// whose rows src has to meet, which are enforced.
func (pl *attachPlan) checkKeys(ctx context.Context, x *Ctx, rel, src *catalog.Class) ([]*catalog.Constraint, error) {
	rootCons, err := x.Tx.ConstraintsOf(ctx, rel.TreeRoot())
	if err != nil {
		return nil, err
	}
	var fks []*catalog.Constraint
	for _, c := range rootCons {
		if c.Type != 'f' {
			continue
		}
		if c.FRelID == src.OID {
			return nil, pgerr.New(pgerr.FeatureNotSupported, `cannot attach table "%s" as a partition because it is referenced by foreign key "%s"`, src.Name, c.Name)
		}
		if c.Enforced {
			fks = append(fks, c)
		}
	}
	refs, err := x.Tx.AllReferencingFKs(ctx, src.OID)
	if err != nil {
		return nil, err
	}
	if len(refs) > 0 {
		pl.refuse(notYet("ATTACH PARTITION of a table that a foreign key references"))
	}
	srcCons, err := x.Tx.ConstraintsOf(ctx, src.OID)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(srcCons, func(c *catalog.Constraint) bool { return c.Type == 'f' }) {
		pl.refuse(notYet("ATTACH PARTITION of a table that has foreign keys"))
	}
	if len(fks) > 0 && src.Kind == 'p' {
		pl.refuse(notYet("ATTACH PARTITION of a partitioned table to a table that has foreign keys"))
	}
	if slices.ContainsFunc(fks, func(c *catalog.Constraint) bool { return c.FRelID == rel.TreeRoot() }) {
		pl.refuse(notYet("ATTACH PARTITION to a table with a foreign key that references itself"))
	}
	return fks, nil
}

// leavesInOrder is the tables that hold the rows of cl: cl itself, or the partitions below it that are not partitioned,
// depth first in the order of the partition descriptors, as QueuePartitionConstraintValidation (tablecmds.c:20927) meets them.
func leavesInOrder(ctx context.Context, x *Ctx, cl *catalog.Class) ([]*catalog.Class, error) {
	if cl.Kind != 'p' {
		return []*catalog.Class{cl}, nil
	}
	parts, err := orderedPartitions(ctx, x, cl)
	if err != nil {
		return nil, err
	}
	var out []*catalog.Class
	for _, p := range parts {
		sub, err := leavesInOrder(ctx, x, p)
		if err != nil {
			return nil, err
		}
		out = append(out, sub...)
	}
	return out, nil
}

// validateAttachedRows is phase 3 of ATExecAttachPartition for the rows of src, which are those of the SQLite table of its
// partitions too: each table that holds rows has to meet the partition constraint that src has once it is attached, and
// the first that has a row that does not, which the constraint does not make NULL, is the error.
func validateAttachedRows(ctx context.Context, x *Ctx, rel, src *catalog.Class, bound *analyze.PartitionBoundSpec) error {
	as := *src
	as.IsPartition, as.Parent, as.Root = true, rel.OID, rel.TreeRoot()
	bin, err := analyze.MarshalNode(bound)
	if err != nil {
		return err
	}
	as.PartBound = bin
	qual, err := analyze.PartitionQual(ctx, x.Tx.Snapshot, &as)
	if err != nil || qual == nil {
		return err
	}
	cond, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, src, qual)
	if err != nil {
		return err
	}
	leaves, err := leavesInOrder(ctx, x, src)
	if err != nil {
		return err
	}
	for _, leaf := range leaves {
		where := "NOT (" + cond + ")"
		if leaf.OID != src.OID {
			lq, err := analyze.PartitionQual(ctx, x.Tx.Snapshot, leaf)
			if err != nil {
				return err
			}
			if lq != nil {
				lsql, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, src, lq)
				if err != nil {
					return err
				}
				where = "(" + lsql + ") AND " + where
			}
		}
		bad, err := rowExists(ctx, x, `SELECT 1 FROM `+catalog.PhysTable(src)+` WHERE `+where+` LIMIT 1`)
		if err != nil {
			return err
		}
		if bad {
			return inTable(ctx, x, leaf, pgerr.New(pgerr.CheckViolation, `partition constraint of relation "%s" is violated by some row`, leaf.Name))
		}
	}
	return nil
}

// checkAttachOrphans is the last pass of ATRewriteTables (tablecmds.c:6350), which tests the rows of src against the
// foreign keys that the partitioned table's tree has, as the table of the partition would be given them by
// CloneFkReferencing. The key has the name of the one of the root, or the next name that src has none of (tablecmds.c:11395).
func checkAttachOrphans(ctx context.Context, x *Ctx, src *catalog.Class, srcAttrs []*catalog.Attribute, fks []*catalog.Constraint) error {
	for _, c := range fks {
		ref, err := x.Tx.Class(ctx, c.FRelID)
		if err != nil {
			return err
		}
		refAttrs, err := x.Tx.Attributes(ctx, c.FRelID)
		if err != nil {
			return err
		}
		var fk, pk []*catalog.Attribute
		for i, num := range c.Key {
			fk = append(fk, attrByNum(srcAttrs, num))
			pk = append(pk, attrByNum(refAttrs, c.FKey[i]))
		}
		name := c.Name
		if old, err := x.Tx.ConstraintByName(ctx, src.OID, name); err != nil {
			return err
		} else if old != nil {
			if name, err = chooseConstraintName(ctx, x, name, "", "", src.Namespace, nil); err != nil {
				return err
			}
		}
		if err := foreignKeyViolation(ctx, x, src, fk, ref, pk, name); err != nil {
			return err
		}
	}
	return nil
}

// write makes src a partition of rel: the catalog rows of CreateInheritance (tablecmds.c:18097), StorePartitionBound,
// AttachPartitionEnsureIndexes and the dependency that StoreCatalogInheritance records, then the SQLite table of the
// root again, with the routing of the new partition, and the rows of src moved into it. The generated columns are left out of
// the rows, as the table computes them.
func (pl *attachPlan) write(ctx context.Context, x *Ctx, rel, src *catalog.Class, bound *analyze.PartitionBoundSpec) error {
	oldTable, newTable := catalog.PhysTable(src), catalog.PhysTable(rel)
	for _, a := range pl.attrs {
		a.RelID = src.OID
		if err := x.Tx.UpdateAttribute(ctx, a); err != nil {
			return err
		}
	}
	for _, c := range pl.cons {
		if err := x.Tx.UpdateConstraint(ctx, c); err != nil {
			return err
		}
	}
	if err := pl.addSlots(ctx, x, src); err != nil {
		return err
	}
	if err := x.Tx.InsertInherits(ctx, src.OID, rel.OID, 1); err != nil {
		return err
	}
	bin, err := analyze.MarshalNode(bound)
	if err != nil {
		return err
	}
	srcRow, err := x.Tx.Class(ctx, src.OID)
	if err != nil {
		return err
	}
	upd := *srcRow
	upd.IsPartition, upd.PartBound = true, bin
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	if err := setHasSubclass(ctx, x, rel.OID); err != nil {
		return err
	}
	if bound.IsDefault {
		if err := x.Tx.UpdatePartDefault(ctx, rel.OID, src.OID); err != nil {
			return err
		}
	}
	rels := func(oid uint32) catalog.ObjectAddress {
		return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: oid}
	}
	if err := x.Tx.RecordDependencies(ctx, rels(src.OID), catalog.DepAuto, rels(rel.OID)); err != nil {
		return err
	}
	for _, m := range pl.indexes {
		if err := attachIndex(ctx, x, src, m); err != nil {
			return err
		}
	}
	if err := installDDL(ctx, x, rel.OID); err != nil {
		return err
	}
	root, err := x.Tx.Attributes(ctx, rel.TreeRoot())
	if err != nil {
		return err
	}
	var cols []string
	for _, a := range root {
		if !a.IsDropped && a.Generated == 0 {
			cols = append(cols, "c"+strconv.Itoa(int(a.Num)))
		}
	}
	list := strings.Join(cols, ", ")
	if _, err := x.Conn.Exec(ctx, `INSERT INTO `+newTable+` (`+list+`) SELECT `+list+` FROM `+oldTable); err != nil {
		return err
	}
	_, err = x.Conn.Exec(ctx, `DROP TABLE `+oldTable)
	return err
}

// addSlots gives src, and each partition below it, the dropped columns that it lacks of those of the partitioned table, as
// CREATE TABLE ... PARTITION OF gives them: a slot of the partitioned table's own, inherited, so that a column that is added
// later has the same number in every table of the tree.
func (pl *attachPlan) addSlots(ctx context.Context, x *Ctx, src *catalog.Class) error {
	if len(pl.slots) == 0 {
		return nil
	}
	below, err := x.Tx.DescendantsOf(ctx, src.OID)
	if err != nil {
		return err
	}
	for _, t := range append([]*catalog.Class{src}, below...) {
		for _, s := range pl.slots {
			d := *s
			d.RelID, d.IsLocal, d.InhCount = t.OID, false, 1
			if err := x.Tx.InsertAttribute(ctx, &d); err != nil {
				return err
			}
		}
		cl, err := x.Tx.Class(ctx, t.OID)
		if err != nil {
			return err
		}
		upd := *cl
		upd.NAtts = pl.slots[len(pl.slots)-1].Num
		if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
			return err
		}
	}
	return nil
}

// setHasSubclass sets relhassubclass of the table relid, from the row as it is now.
func setHasSubclass(ctx context.Context, x *Ctx, relid uint32) error {
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	if cl.HasSubclass {
		return nil
	}
	upd := *cl
	upd.HasSubclass = true
	return x.Tx.UpdateClass(ctx, &upd)
}

// attachIndex is IndexSetParentIndex (index.c:4408) and, for the index of a constraint, ConstraintSetParentConstraint
// (pg_constraint.c:1078): the index m.child of src is a partition of m.parent, and depends on it as a partition does, and
// on src as the index of one.
func attachIndex(ctx context.Context, x *Ctx, src *catalog.Class, m attachMatch) error {
	if err := x.Tx.InsertInherits(ctx, m.child.IndexRelID, m.parent.IndexRelID, 1); err != nil {
		return err
	}
	cl, err := x.Tx.Class(ctx, m.child.IndexRelID)
	if err != nil {
		return err
	}
	upd := *cl
	upd.IsPartition = true
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	if err := setHasSubclass(ctx, x, m.parent.IndexRelID); err != nil {
		return err
	}
	idx := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: m.child.IndexRelID}
	if err := x.Tx.RecordDependencies(ctx, idx, catalog.DepPartitionPri, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: m.parent.IndexRelID}); err != nil {
		return err
	}
	if err := x.Tx.RecordDependencies(ctx, idx, catalog.DepPartitionSec, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: src.OID}); err != nil {
		return err
	}
	if m.pcon == nil {
		return nil
	}
	con := m.ccon.Clone()
	con.ParentID, con.IsLocal, con.InhCount = m.pcon.OID, false, 1
	if err := x.Tx.UpdateConstraint(ctx, con); err != nil {
		return err
	}
	obj := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: con.OID}
	if err := x.Tx.RecordDependencies(ctx, obj, catalog.DepPartitionPri, catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: m.pcon.OID}); err != nil {
		return err
	}
	return x.Tx.RecordDependencies(ctx, obj, catalog.DepPartitionSec, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: src.OID})
}
