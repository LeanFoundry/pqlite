package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// inTable is the error pe with the schema and table of rel, which errtablecol and errtableconstraint put on the errors
// that name a column or a constraint of the table (the caller sets pe.Column or pe.Constraint).
func inTable(ctx context.Context, x *Ctx, rel *catalog.Class, pe *pgerr.Error) error {
	nsp, err := x.Tx.Namespace(ctx, rel.Namespace)
	if err != nil {
		return err
	}
	if nsp == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", rel.Namespace)
	}
	pe.Schema, pe.Table = nsp.Name, rel.Name
	return pe
}

// notNullRowError is the error of the column col of rel that a row has no value in (ATRewriteTable, tablecmds.c:6000).
func notNullRowError(ctx context.Context, x *Ctx, rel *catalog.Class, col string) error {
	pe := pgerr.New(pgerr.NotNullViolation, `column "%s" of relation "%s" contains null values`, col, rel.Name)
	pe.Column = col
	return inTable(ctx, x, rel, pe)
}

// rowExists reports whether the query sql, on the writer, returns a row.
func rowExists(ctx context.Context, x *Ctx, sql string) (bool, error) {
	r, err := x.Conn.Query(ctx, sql)
	if err != nil {
		return false, err
	}
	err = r.Next(make([]driver.Value, 1))
	found := err == nil
	if err == io.EOF {
		err = nil
	}
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return found, err
}

// checkColumnNameCollision is check_for_column_name_collision (tablecmds.c:8265): the name of a new or renamed
// column of rel must not be that of a system column or another column. With ifNotExists a column
// that exists is a NOTICE, and skip is true.
func checkColumnNameCollision(ctx context.Context, x *Ctx, rel *catalog.Class, name string, ifNotExists bool) (skip bool, err error) {
	if slices.ContainsFunc(systemColumns, func(s sysColumn) bool { return s.name == name }) {
		return false, pgerr.New(pgerr.DuplicateColumn, `column name "%s" conflicts with a system column name`, name)
	}
	old, err := columnByName(ctx, x, rel.OID, name)
	if err != nil || old == nil {
		return false, err
	}
	if ifNotExists {
		x.notice(pgerr.DuplicateColumn, `column "%s" of relation "%s" already exists, skipping`, name, rel.Name)
		return true, nil
	}
	return false, pgerr.New(pgerr.DuplicateColumn, `column "%s" of relation "%s" already exists`, name, rel.Name)
}

// addColumn is ATExecAddColumn (tablecmds.c:7100) for the column c, which transformColumn has made from
// the definition: a column with a number after the last one, which has the default, if any, in the
// rows that the table has. PostgreSQL stores a default that is not volatile as the column's missing
// value and rewrites the table for a volatile one; pqlite writes the value of the first, or the
// default for each row of the second, into the SQLite table that installDDL has widened.
func addColumn(ctx context.Context, x *Ctx, rel *catalog.Class, c *column, inh bool) error {
	if int(rel.NAtts)+1 > maxColumns {
		return pgerr.New(pgerr.TooManyColumns, "tables can have at most %d columns", maxColumns)
	}
	if c.setof {
		return pgerr.New(pgerr.InvalidTableDefinition, `column "%s" cannot be declared SETOF`, c.name)
	}
	if err := checkAttributeType(ctx, x, c.name, c.typ, []uint32{rel.Type}); err != nil {
		return err
	}
	if _, ok, err := x.Tx.Codec(ctx, c.typ.OID); err != nil {
		return err
	} else if !ok && c.typ.Typtype != 'c' {
		return unsupportedTypeErr(ctx, x.Tx, c.typ)
	}
	// ATExecAddColumn (tablecmds.c:8228) refuses ONLY on a table that has children, after the checks of the column.
	if rel.Kind == 'p' && !inh {
		if parts, err := x.Tx.PartitionsOf(ctx, rel.OID); err != nil {
			return err
		} else if len(parts) > 0 {
			return pgerr.New(pgerr.InvalidTableDefinition, "column must be added to child tables too")
		}
	}
	if rel.Kind == 'p' && c.identity != 0 {
		return notYet("ADD COLUMN with an identity on a partitioned table")
	}

	att := &catalog.Attribute{RelID: rel.OID, Name: c.name, TypeID: c.typ.OID, Len: c.typ.Len, Num: rel.NAtts + 1, TypMod: c.typmod, NDims: c.ndims,
		ByVal: c.typ.ByVal, Align: c.typ.Align, Storage: c.typ.Storage, Identity: c.identity, IsLocal: true, Collation: c.coll}
	if err := x.Tx.InsertAttribute(ctx, att); err != nil {
		return err
	}
	upd := *rel
	upd.NAtts++
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	if err := recordColumnDependencies(ctx, x, att); err != nil {
		return err
	}
	if c.gen != nil {
		if err := addGeneratedColumn(ctx, x, &upd, c, att); err != nil {
			return err
		}
		return addColumnToPartitions(ctx, x, &upd, att, true)
	}
	if c.def != nil {
		if err := storeDefault(ctx, x, &upd, att, c.def.RawExpr, ""); err != nil {
			return err
		}
	}
	if err := addColumnToPartitions(ctx, x, &upd, att, false); err != nil {
		return err
	}
	if err := installDDL(ctx, x, rel.OID); err != nil {
		return err
	}
	// The default of the new column in the rows that are there.
	e, err := newColumnDefault(ctx, x, rel, c, att)
	if err != nil || e == nil {
		return err
	}
	sql, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, &upd, e)
	if err != nil {
		return err
	}
	set := `UPDATE ` + catalog.PhysTable(&upd) + ` SET ` + catalog.PhysColumn(&upd, att) + ` = `
	// A coercion to a domain that has constraints counts as volatile here, or it would fail when the table is empty (tablecmds.c:8131).
	constrained, err := x.Tx.DomainConstrained(ctx, att.TypeID)
	if err != nil {
		return err
	}
	if analyze.Volatility(e) == 'v' || constrained {
		_, err = x.Conn.Exec(ctx, set+sql)
		return err
	}
	// ATExecAddColumn (tablecmds.c:8131) evaluates a default that is not volatile once, whether or not
	// the table has rows, and stores the value as the missing value of the column.
	v, err := evalOnce(ctx, x, sql)
	if err != nil {
		return err
	}
	_, err = x.Conn.Exec(ctx, set+`?`, v)
	return err
}

// addColumnToPartitions is the recursion of ATExecAddColumn (tablecmds.c:8228) for the column att of the partitioned
// table rel: each partition, depth first, gets the column with the number that it has in rel, as a column that it inherits
// once, with the default of rel. The SQLite table of the tree is the root's, so only the catalog changes here.
func addColumnToPartitions(ctx context.Context, x *Ctx, rel *catalog.Class, att *catalog.Attribute, generated bool) error {
	if rel.Kind != 'p' {
		return nil
	}
	var e analyze.Expr
	if def, err := x.Tx.AttrDef(ctx, rel.OID, att.Num); err != nil {
		return err
	} else if def != nil {
		n, err := analyze.UnmarshalNode(def.Bin)
		if err != nil {
			return err
		}
		var ok bool
		if e, ok = n.(analyze.Expr); !ok {
			return pgerr.New(pgerr.InternalError, "adbin of attribute %d of relation %d is a %T", att.Num, rel.OID, n)
		}
	}
	parts, err := x.Tx.PartitionsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	for _, p := range parts {
		child := *att
		child.RelID, child.IsLocal, child.InhCount, child.HasDef = p.OID, false, 1, false
		if generated {
			child.Generated = 's'
		}
		if err := x.Tx.InsertAttribute(ctx, &child); err != nil {
			return err
		}
		upd := *p
		upd.NAtts++
		if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
			return err
		}
		if err := recordColumnDependencies(ctx, x, &child); err != nil {
			return err
		}
		if e != nil {
			if err := insertDefault(ctx, x, &upd, &child, e); err != nil {
				return err
			}
		}
		if err := addColumnToPartitions(ctx, x, &upd, &child, generated); err != nil {
			return err
		}
	}
	return nil
}

// addGeneratedColumn is ATExecAddColumn (tablecmds.c:7100) for a STORED generated column att, which addColumn has
// inserted as a plain column of the table rel (with the column counted). SQLite cannot add a generated column to a table
// that has rows, so the column is added plain, filled with the value of the expression (which is immutable) in each row, and
// then declared generated, which only changes the text of the table in sqlite_schema: a plain and a STORED column are stored alike.
func addGeneratedColumn(ctx context.Context, x *Ctx, rel *catalog.Class, c *column, att *catalog.Attribute) error {
	attrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return err
	}
	e, err := x.Analyzer().CookGenerated(ctx, "", c.gen.RawExpr, rel, att.TypeID, att.TypMod, att.Name, func(num int16) bool {
		a := attrByNum(attrs, num)
		return num == att.Num || (a != nil && a.Generated != 0)
	})
	if err != nil {
		return err
	}
	if err := installDDL(ctx, x, rel.OID); err != nil {
		return err
	}
	sql, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, rel, e)
	if err != nil {
		return err
	}
	if _, err := x.Conn.Exec(ctx, `UPDATE `+catalog.PhysTable(rel)+` SET `+catalog.PhysColumn(rel, att)+` = `+sql); err != nil {
		return err
	}
	gen := *att
	gen.Generated = 's'
	if err := insertDefault(ctx, x, rel, &gen, e); err != nil {
		return err
	}
	return installDDL(ctx, x, rel.OID)
}

// newColumnDefault is the default of the column att that addColumn has added to the table rel, which gives the
// value in the rows that are there, or nil if it has none. The default of an identity column is nextval of its
// sequence, which is not owned by the column yet, so it is found by name as ATExecAddColumn (tablecmds.c:8075) does.
func newColumnDefault(ctx context.Context, x *Ctx, rel *catalog.Class, c *column, att *catalog.Attribute) (analyze.Expr, error) {
	if c.identity != 0 {
		nsp, err := x.Tx.NamespaceByName(ctx, c.serial.nsp)
		if err != nil {
			return nil, err
		}
		seq, err := x.Tx.ClassByName(ctx, c.serial.name, nsp.OID)
		if err != nil {
			return nil, err
		}
		return rewrite.IdentityDefault(seq.OID, att.TypeID), nil
	}
	def, err := x.Tx.AttrDef(ctx, rel.OID, att.Num)
	if err != nil {
		return nil, err
	}
	if def == nil {
		// The default of a domain, which a NOT NULL domain without one refuses in the rows that are there (tablecmds.c:8113).
		return rewrite.DomainDefault(ctx, x.Tx.Snapshot, att)
	}
	n, err := analyze.UnmarshalNode(def.Bin)
	if err != nil {
		return nil, err
	}
	e, ok := n.(analyze.Expr)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "adbin of attribute %d of relation %d is a %T", att.Num, rel.OID, n)
	}
	return e, nil
}

// evalOnce is the value of the expression sql, which names no column.
func evalOnce(ctx context.Context, x *Ctx, sql string) (driver.Value, error) {
	r, err := x.Conn.Query(ctx, `SELECT `+sql)
	if err != nil {
		return nil, err
	}
	dest := make([]driver.Value, 1)
	err = r.Next(dest)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return dest[0], err
}

// addCheck is ATAddCheckNNConstraint (tablecmds.c:10106) for a CHECK: the constraint is stored, and
// unless it is NOT VALID or NOT ENFORCED the rows of the table, which for a new column have its default,
// must satisfy it (ATRewriteTable, tablecmds.c:6000).
func addCheck(ctx context.Context, x *Ctx, rel *catalog.Class, con *nodes.Constraint) error {
	names, err := storeChecks(ctx, x, rel, []*nodes.Constraint{con}, "")
	if err != nil {
		return err
	}
	stored, err := x.Tx.ConstraintByName(ctx, rel.OID, names[0])
	if err != nil {
		return err
	}
	upd := *rel
	upd.Checks++
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	if stored.Enforced && stored.Validated {
		if err := checkRows(ctx, x, &upd, stored); err != nil {
			return err
		}
	}
	return installDDL(ctx, x, rel.OID)
}

// checkRows is the scan of ATRewriteTable (tablecmds.c:6000) for the CHECK con of the table rel: no row
// may break it.
func checkRows(ctx context.Context, x *Ctx, rel *catalog.Class, con *catalog.Constraint) error {
	n, err := analyze.UnmarshalNode(con.Bin)
	if err != nil {
		return err
	}
	e, ok := n.(analyze.Expr)
	if !ok {
		return pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", con.OID, n)
	}
	sql, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, rel, e)
	if err != nil {
		return err
	}
	bad, err := rowsHave(ctx, x, rel, `NOT (`+sql+`)`)
	if err != nil {
		return err
	}
	if bad {
		pe := pgerr.New(pgerr.CheckViolation, `check constraint "%s" of relation "%s" is violated by some row`, con.Name, rel.Name)
		pe.Constraint = con.Name
		return inTable(ctx, x, rel, pe)
	}
	return nil
}

// setNotNull is ATExecSetNotNull (tablecmds.c:7760) for the column col: a column that has a NOT NULL
// constraint already is left as it is, and for one that has none the rows must have a value in it
// (ATRewriteTable, tablecmds.c:6000) before it gets the constraint, named name if that is given.
func setNotNull(ctx context.Context, x *Ctx, rel *catalog.Class, col, name string, noInherit bool) error {
	a, err := userColumn(ctx, x, rel, col)
	if err != nil {
		return err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'n' && slices.Contains(c.Key, a.Num) }) {
		return nil
	}
	nulls, err := rowExists(ctx, x, `SELECT 1 FROM `+catalog.PhysTable(rel)+` WHERE `+catalog.PhysColumn(rel, a)+` IS NULL LIMIT 1`)
	if err != nil {
		return err
	}
	if nulls {
		return notNullRowError(ctx, x, rel, col)
	}
	if name == "" {
		if name, err = chooseConstraintName(ctx, x, rel.Name, col, "not_null", rel.Namespace, nil); err != nil {
			return err
		}
	}
	if err := insertNotNull(ctx, x, rel, name, a.Num, noInherit); err != nil {
		return err
	}
	upd := *a
	upd.NotNull = true
	if err := x.Tx.UpdateAttribute(ctx, &upd); err != nil {
		return err
	}
	return installDDL(ctx, x, rel.OID)
}

// dropNotNull is ATExecDropNotNull (tablecmds.c:7501): the column col may be NULL again, unless it
// is in the primary key of the table. A column that is not NOT NULL is left as it is.
func dropNotNull(ctx context.Context, x *Ctx, rel *catalog.Class, col string) error {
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
	cons, err := x.Tx.ConstraintsOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'n' && slices.Contains(c.Key, a.Num) })
	if i < 0 {
		return pgerr.New(pgerr.InternalError, `could not find not-null constraint on column "%s", relation "%s"`, col, rel.Name)
	}
	return dropNotNullConstraint(ctx, x, rel, a, cons[i], nodes.DROP_RESTRICT)
}

// dropNotNullConstraint is the part of dropconstraint_internal (tablecmds.c:14729) for the not-null constraint
// con of the column a: a column of the primary key keeps it, and any other is NULL-able again.
func dropNotNullConstraint(ctx context.Context, x *Ctx, rel *catalog.Class, a *catalog.Attribute, con *catalog.Constraint, behavior nodes.DropBehavior) error {
	if err := resetNotNull(ctx, x, rel, a); err != nil {
		return err
	}
	// RemoveConstraintById writes the SQLite table again without the NOT NULL.
	return performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: constraintRelationID, ObjectID: con.OID}}, behavior)
}

// resetNotNull is what dropconstraint_internal does to the column a before it drops its not-null constraint: a column of the
// primary key keeps it, and any other is NULL-able again.
func resetNotNull(ctx context.Context, x *Ctx, rel *catalog.Class, a *catalog.Attribute) error {
	idxs, err := x.Tx.IndexesOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	for _, ix := range idxs {
		if ix.Primary && slices.Contains(ix.Key, a.Num) {
			return pgerr.New(pgerr.InvalidTableDefinition, `column "%s" is in a primary key`, a.Name)
		}
	}
	if a.Identity != 0 {
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `column "%s" of relation "%s" is an identity column`, a.Name, rel.Name)
	}
	upd := *a
	upd.NotNull = false
	return x.Tx.UpdateAttribute(ctx, &upd)
}

// dropColumn is ATExecDropColumn (tablecmds.c:9926): the column, and with it what depends on it, which
// with RESTRICT must be nothing but what goes with a column of its own. On a partitioned table, whose partitions have the
// column as their own, it is the column of each partition as well, deepest first (the order of the list that
// performMultipleDeletions gets from the recursion), unless inh is false, which tablecmds.c:10021 refuses when the table has
// partitions.
func dropColumn(ctx context.Context, x *Ctx, rel *catalog.Class, col string, missingOK bool, behavior nodes.DropBehavior, inh bool) error {
	var targets []catalog.ObjectAddress
	var walk func(r *catalog.Class, top bool) error
	walk = func(r *catalog.Class, top bool) error {
		a, err := columnByName(ctx, x, r.OID, col)
		if err != nil {
			return err
		}
		if a == nil {
			if missingOK {
				x.notice(pgerr.SuccessfulCompletion, `column "%s" of relation "%s" does not exist, skipping`, col, r.Name)
				return nil
			}
			return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, col, r.Name)
		}
		if a.Num <= 0 {
			return pgerr.New(pgerr.FeatureNotSupported, `cannot drop system column "%s"`, col)
		}
		if a.InhCount > 0 && top {
			return pgerr.New(pgerr.InvalidTableDefinition, `cannot drop inherited column "%s"`, col)
		}
		if r.Kind == 'p' {
			if inKey, err := inPartitionKey(ctx, x, r, a.Num); err != nil {
				return err
			} else if inKey {
				return pgerr.New(pgerr.InvalidTableDefinition, `cannot drop column "%s" because it is part of the partition key of relation "%s"`, col, r.Name)
			}
			parts, err := x.Tx.PartitionsOf(ctx, r.OID)
			if err != nil {
				return err
			}
			if top && !inh && len(parts) > 0 {
				pe := pgerr.New(pgerr.InvalidTableDefinition, "cannot drop column from only the partitioned table when partitions exist")
				pe.Hint = "Do not specify the ONLY keyword."
				return pe
			}
			for _, p := range parts {
				if err := walk(p, false); err != nil {
					return err
				}
			}
		}
		targets = append(targets, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: r.OID, SubID: int32(a.Num)})
		return nil
	}
	if err := walk(rel, true); err != nil || len(targets) == 0 {
		return err
	}
	return performMultipleDeletions(ctx, x, targets, behavior)
}

// inPartitionKey is has_partition_attrs (partition.c:2514) for one column: the partitioned table rel has it in its key.
func inPartitionKey(ctx context.Context, x *Ctx, rel *catalog.Class, num int16) (bool, error) {
	key, err := x.Tx.PartitionedTable(ctx, rel.OID)
	if err != nil || key == nil {
		return false, err
	}
	return slices.Contains(key.Attrs, num), nil
}
