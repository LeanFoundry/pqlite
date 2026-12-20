package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// renameRelation is RenameRelation (tablecmds.c:4228): ALTER TABLE, INDEX, SEQUENCE, VIEW, FOREIGN TABLE and MATERIALIZED VIEW ... RENAME TO.
func renameRelation(ctx context.Context, x *Ctx, n *nodes.RenameStmt) error {
	cl, err := alterRelation(ctx, x, n.Relation, n.MissingOk, n)
	if err != nil || cl == nil {
		return err
	}
	return renameRelationInternal(ctx, x, cl, n.Newname)
}

// renameRelationInternal is RenameRelationInternal (tablecmds.c:4292): the relation, its row type and array
// type, and for an index the constraint that it belongs to, get the new name. The SQLite names of the
// relation are those of its OID, so they stay.
func renameRelationInternal(ctx context.Context, x *Ctx, cl *catalog.Class, name string) error {
	old, err := x.Tx.ClassByName(ctx, name, cl.Namespace)
	if err != nil {
		return err
	}
	if old != nil {
		return pgerr.New(pgerr.DuplicateTable, `relation "%s" already exists`, name)
	}
	renamed := *cl
	renamed.Name = name
	if err := x.Tx.UpdateClass(ctx, &renamed); err != nil {
		return err
	}
	if cl.Type != 0 {
		if err := renameType(ctx, x, cl.Type, name, cl.Namespace); err != nil {
			return err
		}
	}
	if cl.Kind != 'i' && cl.Kind != 'I' {
		return nil
	}
	// get_index_constraint (pg_depend.c:1113): the constraint that the index implements.
	ix, err := x.Tx.Index(ctx, cl.OID)
	if err != nil || ix == nil {
		return err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, ix.RelID)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool {
		return c.IndID == cl.OID && (c.Type == 'p' || c.Type == 'u' || c.Type == 'x')
	}); i >= 0 {
		return renameConstraintByID(ctx, x, cons[i], name)
	}
	return nil
}

// renameType is RenameTypeInternal (pg_type.c:771) for a type of the schema nsp: a type of the new name
// that is the array type of another gives way, and its own array type is renamed after it.
func renameType(ctx context.Context, x *Ctx, oid uint32, name string, nsp uint32) error {
	typ, err := x.Tx.Type(ctx, oid)
	if err != nil {
		return err
	}
	if typ == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	clash, err := x.Tx.TypeByName(ctx, name, nsp)
	if err != nil {
		return err
	}
	if clash != nil {
		auto := false
		if clash.IsDefined {
			if auto, err = isAutoArrayType(ctx, x, clash); err != nil {
				return err
			}
		}
		if !auto {
			return pgerr.New(pgerr.DuplicateObject, `type "%s" already exists`, name)
		}
		if err := moveArrayType(ctx, x, name, nsp, clash); err != nil {
			return err
		}
	}
	renamed := *typ
	renamed.Name = name
	if err := x.Tx.UpdateType(ctx, &renamed); err != nil {
		return err
	}
	if typ.Array == 0 || (clash != nil && typ.Array == clash.OID) {
		return nil
	}
	arrayName, err := makeArrayTypeName(ctx, x, name, nsp)
	if err != nil {
		return err
	}
	return renameType(ctx, x, typ.Array, arrayName, nsp)
}

// renameConstraintByID is RenameConstraintById (pg_constraint.c:772): the name must be free among the
// constraints of the table, or of the domain.
func renameConstraintByID(ctx context.Context, x *Ctx, con *catalog.Constraint, name string) error {
	if con.TypID != 0 {
		cons, err := x.Tx.DomainConstraints(ctx, con.TypID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(cons, func(c *catalog.Constraint) bool { return c.Name == name }) {
			typName, err := x.Analyzer().FormatType(ctx, con.TypID)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.DuplicateObject, `constraint "%s" for domain %s already exists`, name, typName)
		}
	}
	if con.RelID != 0 {
		old, err := x.Tx.ConstraintByName(ctx, con.RelID, name)
		if err != nil {
			return err
		}
		if old != nil {
			rel, err := x.Tx.Class(ctx, con.RelID)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.DuplicateObject, `constraint "%s" for relation "%s" already exists`, name, rel.Name)
		}
	}
	renamed := con.Clone()
	renamed.Name = name
	return x.Tx.UpdateConstraint(ctx, renamed)
}

// relationForRename is RangeVarGetRelidExtended with RangeVarCallbackForRenameAttribute
// (tablecmds.c:3992) as its callback: the relation of a RENAME COLUMN or RENAME CONSTRAINT, which
// must be of a kind whose columns and constraints may be renamed and no system catalog, or nil.
func relationForRename(ctx context.Context, x *Ctx, n *nodes.RenameStmt) (*catalog.Class, error) {
	cl, err := alterRelation(ctx, x, n.Relation, n.MissingOk, n)
	if err != nil || cl == nil {
		return nil, err
	}
	if (cl.Kind == 'p' || cl.IsPartition) && n.RenameType != nodes.OBJECT_COLUMN && n.RenameType != nodes.OBJECT_TABCONSTRAINT {
		return nil, notYet("ALTER TABLE on partitioned tables") // D9
	}
	// renameatt_check (tablecmds.c:3817): its kind check comes before its system catalog check, which
	// alterRelation has made already; the two differ only for a relation that is both.
	if cl.Kind != 'r' && cl.Kind != 'p' && cl.Kind != 'v' && cl.Kind != 'i' && cl.Kind != 'I' && cl.Kind != 'c' {
		pe := pgerr.New(pgerr.WrongObjectType, `cannot rename columns of relation "%s"`, cl.Name)
		pe.Detail = notSupportedDetail(cl.Kind)
		return nil, pe
	}
	return cl, nil
}

// renameColumn is renameatt (tablecmds.c:4031) with renameatt_internal (:3866). The partitions of a partitioned table,
// level by level, rename their column first, each of which has the parent's as its only parent, and then the table does.
func renameColumn(ctx context.Context, x *Ctx, n *nodes.RenameStmt) error {
	cl, err := relationForRename(ctx, x, n)
	if err != nil || cl == nil {
		return err
	}
	if cl.Kind == 'p' {
		parts, err := levelOrder(ctx, x, cl.OID)
		if err != nil {
			return err
		}
		if !n.Relation.Inh && len(parts) > 0 {
			return pgerr.New(pgerr.InvalidTableDefinition, `inherited column "%s" must be renamed in child tables too`, n.Subname)
		}
		for _, id := range parts {
			part, err := x.Tx.Class(ctx, id)
			if err != nil {
				return err
			}
			if err := renameColumnOf(ctx, x, part, n, 1); err != nil {
				return err
			}
		}
	}
	return renameColumnOf(ctx, x, cl, n, 0)
}

// renameColumnOf renames the column of the table cl, which may have up to parents parents of it (renameatt_internal).
func renameColumnOf(ctx context.Context, x *Ctx, cl *catalog.Class, n *nodes.RenameStmt, parents int16) error {
	a, err := columnByName(ctx, x, cl.OID, n.Subname)
	if err != nil {
		return err
	}
	if a == nil {
		return pgerr.New(pgerr.UndefinedColumn, `column "%s" does not exist`, n.Subname)
	}
	if a.Num <= 0 {
		return pgerr.New(pgerr.FeatureNotSupported, `cannot rename system column "%s"`, n.Subname)
	}
	if a.InhCount > parents {
		return pgerr.New(pgerr.InvalidTableDefinition, `cannot rename inherited column "%s"`, n.Subname)
	}
	if _, err := checkColumnNameCollision(ctx, x, cl, n.Newname, false); err != nil {
		return err
	}
	renamed := *a
	renamed.Name = n.Newname
	return x.Tx.UpdateAttribute(ctx, &renamed)
}

// renameConstraint is RenameConstraint (tablecmds.c:4178) with rename_constraint_internal (:4069): the
// constraint of a table, or if an index implements it, that index.
func renameConstraint(ctx context.Context, x *Ctx, n *nodes.RenameStmt) error {
	cl, err := relationForRename(ctx, x, n)
	if err != nil || cl == nil {
		return err
	}
	con, err := x.Tx.ConstraintByName(ctx, cl.OID, n.Subname)
	if err != nil {
		return err
	}
	if con == nil {
		return pgerr.New(pgerr.UndefinedObject, `constraint "%s" for table "%s" does not exist`, n.Subname, cl.Name)
	}
	if isTree(cl) && (con.Type == 'c' || con.Type == 'n') && !con.NoInherit {
		return renameConstraintTree(ctx, x, cl, con, n)
	}
	if con.IndID != 0 && (con.Type == 'p' || con.Type == 'u' || con.Type == 'x') {
		ix, err := x.Tx.Class(ctx, con.IndID)
		if err != nil {
			return err
		}
		return renameRelationInternal(ctx, x, ix, n.Newname)
	}
	return renameConstraintByID(ctx, x, con, n.Newname)
}

// renameConstraintTree is rename_constraint_internal (tablecmds.c:4069) for a CHECK or NOT NULL constraint that a partitioned table or
// a partition has and that is not NO INHERIT: the partitions below rename theirs first, in the order of find_all_inheritors,
// each of which has one parent, and then the table does; a statement with ONLY needs a table that has no partitions; and a table
// that has more parents than it expects has the constraint from another table, which it cannot rename. Each is
// renamed by name, so a partition that has the constraint by another name does not have it.
func renameConstraintTree(ctx context.Context, x *Ctx, cl *catalog.Class, con *catalog.Constraint, n *nodes.RenameStmt) error {
	parts, err := levelOrder(ctx, x, cl.OID)
	if err != nil {
		return err
	}
	if !n.Relation.Inh && len(parts) > 0 {
		return pgerr.New(pgerr.InvalidTableDefinition, `inherited constraint "%s" must be renamed in child tables too`, n.Subname)
	}
	if n.Relation.Inh {
		for _, id := range parts {
			part, err := x.Tx.Class(ctx, id)
			if err != nil {
				return err
			}
			pc, err := x.Tx.ConstraintByName(ctx, id, n.Subname)
			if err != nil {
				return err
			}
			if pc == nil {
				return pgerr.New(pgerr.UndefinedObject, `constraint "%s" for table "%s" does not exist`, n.Subname, part.Name)
			}
			if pc.InhCount > 1 {
				return pgerr.New(pgerr.InvalidTableDefinition, `cannot rename inherited constraint "%s"`, n.Subname)
			}
			if err := renameConstraintByID(ctx, x, pc, n.Newname); err != nil {
				return err
			}
		}
	}
	if con.InhCount > 0 {
		return pgerr.New(pgerr.InvalidTableDefinition, `cannot rename inherited constraint "%s"`, n.Subname)
	}
	return renameConstraintByID(ctx, x, con, n.Newname)
}

// setSchema is AlterTableNamespace (tablecmds.c:19696): ALTER TABLE, SEQUENCE, VIEW, FOREIGN TABLE and MATERIALIZED VIEW ... SET SCHEMA, and ALTER DOMAIN.
func setSchema(ctx context.Context, x *Ctx, n *nodes.AlterObjectSchemaStmt) error {
	if n.ObjectType == nodes.OBJECT_DOMAIN {
		return setDomainSchema(ctx, x, n)
	}
	cl, err := alterRelation(ctx, x, n.Relation, n.MissingOk, n)
	if err != nil || cl == nil {
		return err
	}
	if cl.Kind == 'S' {
		table, err := sequenceOwner(ctx, x, cl.OID, false)
		if err != nil {
			return err
		}
		if table != 0 {
			tbl, err := x.Tx.Class(ctx, table)
			if err != nil {
				return err
			}
			pe := pgerr.New(pgerr.FeatureNotSupported, "cannot move an owned sequence into another schema")
			pe.Detail = `Sequence "` + cl.Name + `" is linked to table "` + tbl.Name + `".`
			return pe
		}
	}
	nsp, err := targetNamespace(ctx, x, n.Newschema)
	if err != nil {
		return err
	}
	if err := checkSetNamespace(ctx, x, cl.Namespace, nsp); err != nil {
		return err
	}
	return alterTableNamespace(ctx, x, cl, nsp)
}

// targetNamespace is the schema that SET SCHEMA names, found as RangeVarGetCreationNamespace finds it, but a temp schema only fails, so
// the persistence of the relation is not adjusted to it.
func targetNamespace(ctx context.Context, x *Ctx, name string) (uint32, error) {
	if name == "pg_temp" {
		return tempNamespace(ctx, x)
	}
	return x.Tx.LookupNamespace(ctx, name)
}

// checkSetNamespace is CheckSetNamespace (namespace.c:3462): no object moves into or out of a temporary or the TOAST schema.
func checkSetNamespace(ctx context.Context, x *Ctx, old, nsp uint32) error {
	for _, s := range []uint32{old, nsp} {
		temp, err := isTempSchema(ctx, x, s)
		if err != nil {
			return err
		}
		if temp {
			return pgerr.New(pgerr.FeatureNotSupported, "cannot move objects into or out of temporary schemas")
		}
	}
	if nsp == pgToastNSP || old == pgToastNSP {
		return pgerr.New(pgerr.FeatureNotSupported, "cannot move objects into or out of TOAST schema")
	}
	return nil
}

// alterTableNamespace is AlterTableNamespaceInternal (tablecmds.c:19767): the relation, its row type
// and array type, its indexes, the sequences that its columns own and its constraints move to the
// schema nsp. A relation already there stays.
func alterTableNamespace(ctx context.Context, x *Ctx, cl *catalog.Class, nsp uint32) error {
	if cl.Namespace == nsp {
		return nil
	}
	old := cl.Namespace
	if err := moveRelation(ctx, x, cl, nsp, true); err != nil {
		return err
	}
	if cl.Type != 0 {
		// AlterTypeNamespaceInternal (typecmds.c:4213): a table's row type and array type have no
		// dependency on the schema.
		row, err := x.Tx.Type(ctx, cl.Type)
		if err != nil {
			return err
		}
		if row == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", cl.Type)
		}
		for _, oid := range []uint32{cl.Type, row.Array} {
			if oid == 0 {
				continue
			}
			t, err := x.Tx.Type(ctx, oid)
			if err != nil {
				return err
			}
			if t == nil {
				return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
			}
			clash, err := x.Tx.TypeByName(ctx, t.Name, nsp)
			if err != nil {
				return err
			}
			if clash != nil {
				ns, err := x.Tx.Namespace(ctx, nsp)
				if err != nil {
					return err
				}
				return pgerr.New(pgerr.DuplicateObject, `type "%s" already exists in schema "%s"`, t.Name, ns.Name)
			}
			moved := *t
			moved.Namespace = nsp
			if err := x.Tx.UpdateType(ctx, &moved); err != nil {
				return err
			}
		}
	}
	idxs, err := x.Tx.IndexesOf(ctx, cl.OID)
	if err != nil {
		return err
	}
	for _, ix := range idxs {
		ixc, err := x.Tx.Class(ctx, ix.IndexRelID)
		if err != nil {
			return err
		}
		if err := moveRelation(ctx, x, ixc, nsp, false); err != nil {
			return err
		}
	}
	seqs, err := ownedSequences(ctx, x, cl.OID)
	if err != nil {
		return err
	}
	for _, s := range seqs {
		sc, err := x.Tx.Class(ctx, s)
		if err != nil {
			return err
		}
		if err := moveRelation(ctx, x, sc, nsp, true); err != nil {
			return err
		}
	}
	// AlterConstraintNamespaces (pg_constraint.c:869).
	cons, err := x.Tx.ConstraintsOf(ctx, cl.OID)
	if err != nil {
		return err
	}
	for _, c := range cons {
		if c.Namespace != old {
			continue
		}
		moved := c.Clone()
		moved.Namespace = nsp
		if err := x.Tx.UpdateConstraint(ctx, moved); err != nil {
			return err
		}
	}
	return nil
}

// moveRelation is AlterRelationNamespaceInternal (tablecmds.c:19804): the relation cl gets the schema
// nsp, and with hasDependEntry its dependency on the old schema becomes one on the new one.
func moveRelation(ctx context.Context, x *Ctx, cl *catalog.Class, nsp uint32, hasDependEntry bool) error {
	clash, err := x.Tx.ClassByName(ctx, cl.Name, nsp)
	if err != nil {
		return err
	}
	if clash != nil {
		ns, err := x.Tx.Namespace(ctx, nsp)
		if err != nil {
			return err
		}
		return pgerr.New(pgerr.DuplicateTable, `relation "%s" already exists in schema "%s"`, cl.Name, ns.Name)
	}
	moved := *cl
	moved.Namespace = nsp
	if err := x.Tx.UpdateClass(ctx, &moved); err != nil {
		return err
	}
	if !hasDependEntry {
		return nil
	}
	n, err := x.Tx.ChangeDependency(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}, namespaceRelationID, cl.Namespace, nsp)
	if err != nil {
		return err
	}
	if n != 1 {
		return pgerr.New(pgerr.InternalError, `could not change schema dependency for relation "%s"`, cl.Name)
	}
	return nil
}
