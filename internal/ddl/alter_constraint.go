package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// addConstraintCmd is ATExecAddConstraint (tablecmds.c:10438) with the transformation that
// ATParseTransformCmd (tablecmds.c:5745) makes of it first: the constraint becomes a subcommand of the
// pass of its kind, which the statement then runs. What pqlite does not run is 0A000: exclusion
// constraints and a constraint that uses an index that exists.
func addConstraintCmd(ctx context.Context, x *Ctx, rel *catalog.Class, con *nodes.Constraint, st *alterState) error {
	switch con.Contype {
	case nodes.CONSTR_CHECK:
		st.queue = append(st.queue, &atCmd{pass: atPassAddOtherConstr, check: con})
	case nodes.CONSTR_NOTNULL:
		if !con.InitiallyValid {
			return notYetPlural("NOT VALID not-null constraints")
		}
		if rel.Kind == 'p' && con.IsNoInherit {
			return noInheritNotNullOnPartitioned()
		}
		col := con.Keys.Items[0].(*nodes.String).Str
		st.queue = append(st.queue, &atCmd{pass: atPassColAttrs, nn: &notNullCon{col: col, name: con.Conname, noInherit: con.IsNoInherit, explicit: true}})
	case nodes.CONSTR_PRIMARY, nodes.CONSTR_UNIQUE:
		if con.Indexname != "" {
			return unsupported()
		}
		if con.Contype == nodes.CONSTR_PRIMARY {
			st.primaryKeys = append(st.primaryKeys, con)
		}
		st.queue = append(st.queue, &atCmd{pass: atPassAddIndexConstr, ixcon: con})
	case nodes.CONSTR_FOREIGN:
		st.queue = append(st.queue, &atCmd{pass: atPassAddOtherConstr, fk: con})
	default:
		return unsupported()
	}
	return nil
}

// noInheritNotNullOnPartitioned is the error of transformTableConstraint (parse_utilcmd.c:1074) and transformColumnDefinition (:756).
func noInheritNotNullOnPartitioned() error {
	return pgerr.New(pgerr.FeatureNotSupported, "not-null constraints on partitioned tables cannot be NO INHERIT")
}

// addNotNullConstraint is ATAddCheckNNConstraint (tablecmds.c:10554) for the NOT NULL constraint nn that
// ADD CONSTRAINT names: the column must be a column of the table, and one that has a not-null constraint
// keeps it if the new one agrees with it, as AdjustNotNullInheritance (pg_constraint.c:745) says.
func addNotNullConstraint(ctx context.Context, x *Ctx, rel *catalog.Class, nn *notNullCon) error {
	a, err := columnByName(ctx, x, rel.OID, nn.col)
	if err != nil {
		return err
	}
	if a == nil {
		return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, nn.col, rel.Name)
	}
	if a.Num < 0 {
		return pgerr.New(pgerr.FeatureNotSupported, `cannot add not-null constraint on system column "%s"`, nn.col)
	}
	cons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'n' && slices.Contains(c.Key, a.Num) }); i >= 0 {
		old := cons[i]
		if nn.noInherit != old.NoInherit {
			pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot change NO INHERIT status of NOT NULL constraint "%s" on relation "%s"`, old.Name, rel.Name)
			pe.Hint = "You might need to make the existing constraint inheritable using ALTER TABLE ... ALTER CONSTRAINT ... INHERIT."
			return pe
		}
		if !old.Validated {
			pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `incompatible NOT VALID constraint "%s" on relation "%s"`, old.Name, rel.Name)
			pe.Hint = "You might need to validate it using ALTER TABLE ... VALIDATE CONSTRAINT."
			return pe
		}
		if nn.name != "" && nn.name != old.Name {
			pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot create not-null constraint "%s" on column "%s" of table "%s"`, nn.name, nn.col, rel.Name)
			pe.Detail = `A not-null constraint named "` + old.Name + `" already exists for this column.`
			return pe
		}
		return nil
	}
	return setNotNull(ctx, x, rel, nn.col, nn.name, nn.noInherit)
}

// primaryKeyNotNulls is ATPrepAddPrimaryKey (tablecmds.c:10135) for the PRIMARY KEY constraint pk of the
// table relid: a column that has a not-null constraint keeps it, if that is fit for a primary key, and
// any other gets the subcommand that makes one.
func primaryKeyNotNulls(ctx context.Context, x *Ctx, relid uint32, pk *nodes.Constraint) ([]*atCmd, error) {
	cons, err := x.Tx.ConstraintsOf(ctx, relid)
	if err != nil {
		return nil, err
	}
	var queue []*atCmd
	for _, it := range pk.Keys.Items {
		col := it.(*nodes.String).Str
		a, err := columnByName(ctx, x, relid, col)
		if err != nil {
			return nil, err
		}
		if a != nil {
			if i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'n' && slices.Contains(c.Key, a.Num) }); i >= 0 {
				if err := verifyNotNullPKCompatible(ctx, x, cons[i], col); err != nil {
					return nil, err
				}
				continue
			}
		}
		queue = append(queue, &atCmd{pass: atPassColAttrs, nn: &notNullCon{col: col}})
	}
	return queue, nil
}

// verifyNotNullPKCompatible is verifyNotNullPKCompatible (tablecmds.c:10216): a not-null constraint that
// is NO INHERIT or not valid is no good for a primary key.
func verifyNotNullPKCompatible(ctx context.Context, x *Ctx, con *catalog.Constraint, col string) error {
	var what, hint string
	switch {
	case con.NoInherit:
		what, hint = "NO INHERIT", "You might need to make the existing constraint inheritable using ALTER TABLE ... ALTER CONSTRAINT ... INHERIT."
	case !con.Validated:
		what, hint = "NOT VALID", "You might need to validate it using ALTER TABLE ... VALIDATE CONSTRAINT."
	default:
		return nil
	}
	rel, err := x.Tx.Class(ctx, con.RelID)
	if err != nil || rel == nil {
		return err
	}
	pe := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot create primary key on column "%s"`, col)
	pe.Detail = `The constraint "` + con.Name + `" on column "` + col + `" of table "` + rel.Name + `", marked ` + what + `, is incompatible with a primary key.`
	pe.Hint = hint
	return pe
}

// addIndexConstraint is ATExecAddIndex (tablecmds.c:9230) for a UNIQUE or PRIMARY KEY constraint, which
// transformIndexConstraint (parse_utilcmd.c:2352) has made an index definition of. A key must be a column
// of the table; a column that is missing is for DefineIndex to refuse, as it is not known here, and
// none may be named twice.
func addIndexConstraint(ctx context.Context, x *Ctx, rel *catalog.Class, con *nodes.Constraint, recurse bool) error {
	if con.WithoutOverlaps {
		return notYetPlural("WITHOUT OVERLAPS constraints")
	}
	if rel.IsPartition {
		return notYetPlural("unique and primary key constraints on a partition")
	}
	if rel.Kind == 'p' && !recurse {
		if parts, err := x.Tx.PartitionsOf(ctx, rel.OID); err != nil || len(parts) > 0 {
			if err != nil {
				return err
			}
			return notYetPlural("unique and primary key constraints on only a partitioned table that has partitions")
		}
	}
	primary := con.Contype == nodes.CONSTR_PRIMARY
	d := &indexDef{name: con.Conname, am: con.AccessMethod, tablespace: con.Indexspace, storageParams: con.Options != nil,
		unique: true, primary: primary, nullsNotDistinct: con.NullsNotDistinct, isconstraint: true, deferrable: con.Deferrable, initdeferred: con.Initdeferred}
	if d.am == "" {
		d.am = "btree"
	}
	if con.Keys != nil {
		for _, it := range con.Keys.Items {
			key := it.(*nodes.String).Str
			if slices.ContainsFunc(d.params, func(p *nodes.IndexElem) bool { return p.Name == key }) {
				what := "unique constraint"
				if primary {
					what = "primary key constraint"
				}
				pe := pgerr.New(pgerr.DuplicateColumn, `column "%s" appears twice in %s`, key, what)
				pe.Position = x.position(con.Loc.Start)
				return pe
			}
			d.params = append(d.params, &nodes.IndexElem{Name: key})
		}
	}
	if con.Including != nil {
		for _, it := range con.Including.Items {
			d.includes = append(d.includes, &nodes.IndexElem{Name: it.(*nodes.String).Str})
		}
	}
	d.exprs = make([]analyze.Expr, len(d.params))
	return defineIndex(ctx, x, rel, d)
}

// addForeignKeyConstraint is ATAddForeignKeyConstraint (tablecmds.c:10268): the foreign key, and every row of
// the table must have a key that the referenced table has, or a NULL in it (validateForeignKeyConstraint,
// tablecmds.c:14370). NOT VALID is not supported yet.
func addForeignKeyConstraint(ctx context.Context, x *Ctx, rel *catalog.Class, con *nodes.Constraint) error {
	if rel.IsPartition {
		return notYetPlural("foreign keys on a partition")
	}
	if con.IsEnforced && !con.InitiallyValid {
		return unsupported()
	}
	fk, err := addForeignKey(ctx, x, rel, con)
	if err != nil {
		return err
	}
	if fk.Enforced && fk.Validated {
		if err := checkForeignKeyRows(ctx, x, rel, fk); err != nil {
			return err
		}
	}
	return installDDL(ctx, x, rel.OID)
}

// checkForeignKeyRows is the scan of validateForeignKeyConstraint for the foreign key fk of the table rel.
func checkForeignKeyRows(ctx context.Context, x *Ctx, rel *catalog.Class, fk *catalog.Constraint) error {
	parent, err := x.Tx.Class(ctx, fk.FRelID)
	if err != nil {
		return err
	}
	if parent == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", fk.FRelID)
	}
	columns := func(cl *catalog.Class, nums []int16) ([]*catalog.Attribute, error) {
		attrs, err := x.Tx.Attributes(ctx, cl.OID)
		if err != nil {
			return nil, err
		}
		out := make([]*catalog.Attribute, len(nums))
		for i, n := range nums {
			if out[i] = attrByNum(attrs, n); out[i] == nil {
				return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", n, cl.OID)
			}
		}
		return out, nil
	}
	fkCols, err := columns(rel, fk.Key)
	if err != nil {
		return err
	}
	pkCols, err := columns(parent, fk.FKey)
	if err != nil {
		return err
	}
	return foreignKeyViolation(ctx, x, rel, fkCols, parent, pkCols, fk.Name)
}

// dropConstraint is ATExecDropConstraint (tablecmds.c:14664) with dropconstraint_internal (:14729): the
// constraint of the table that has the name, and with it what depends on it, which with RESTRICT must be
// nothing. A not-null constraint also makes its column NULL-able again.
func dropConstraint(ctx context.Context, x *Ctx, rel *catalog.Class, name string, missingOK bool, behavior nodes.DropBehavior, recurse bool) error {
	con, err := x.Tx.ConstraintByName(ctx, rel.OID, name)
	if err != nil {
		return err
	}
	if con == nil {
		if missingOK {
			x.notice(pgerr.SuccessfulCompletion, `constraint "%s" of relation "%s" does not exist, skipping`, name, rel.Name)
			return nil
		}
		return pgerr.New(pgerr.UndefinedObject, `constraint "%s" of relation "%s" does not exist`, name, rel.Name)
	}
	if isTree(rel) && (con.Type == 'c' || con.Type == 'n') {
		return dropConstraintTree(ctx, x, rel, con, behavior, recurse, false)
	}
	if con.Type == 'n' {
		attrs, err := x.Tx.Attributes(ctx, rel.OID)
		if err != nil {
			return err
		}
		a := attrByNum(attrs, con.Key[0])
		if a == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", con.Key[0], rel.OID)
		}
		return dropNotNullConstraint(ctx, x, rel, a, con, behavior)
	}
	if con.InhCount > 0 {
		return pgerr.New(pgerr.InvalidTableDefinition, `cannot drop inherited constraint "%s" of relation "%s"`, con.Name, rel.Name)
	}
	return performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: constraintRelationID, ObjectID: con.OID}}, behavior)
}

// validateConstraint is ATExecValidateConstraint (tablecmds.c:13557) for a table that has no children: the CHECK
// that was added NOT VALID is scanned for rows that break it and then is valid. The other constraints that
// pqlite can have are valid when they are made.
func validateConstraint(ctx context.Context, x *Ctx, rel *catalog.Class, name string, recurse bool) error {
	con, err := x.Tx.ConstraintByName(ctx, rel.OID, name)
	if err != nil {
		return err
	}
	if con == nil {
		return pgerr.New(pgerr.UndefinedObject, `constraint "%s" of relation "%s" does not exist`, name, rel.Name)
	}
	if con.Type != 'f' && con.Type != 'c' && con.Type != 'n' {
		pe := pgerr.New(pgerr.WrongObjectType, `cannot validate constraint "%s" of relation "%s"`, name, rel.Name)
		pe.Detail = "This operation is not supported for this type of constraint."
		return pe
	}
	if !con.Enforced {
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, "cannot validate NOT ENFORCED constraint")
	}
	if con.Validated {
		return nil
	}
	if isTree(rel) && con.Type == 'c' {
		return validateTree(ctx, x, rel, con, recurse)
	}
	if err := checkRows(ctx, x, rel, con); err != nil {
		return err
	}
	upd := *con
	upd.Validated = true
	return x.Tx.UpdateConstraint(ctx, &upd)
}
