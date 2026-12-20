package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// domainFrozenRules is what ALTER DOMAIN of a domain that refuseDomainFrozenRules finds is called when it is refused.
const domainFrozenRules = "ALTER DOMAIN of a domain that a CHECK constraint, a generated column or an index of a table uses"

// alterDomain is ProcessUtilitySlow's AlterDomainStmt (utility.c:1700): the subtype picks the command, as typecmds.c has them.
func alterDomain(ctx context.Context, x *Ctx, n *nodes.AlterDomainStmt) error {
	names := dropNames(n.Typname)
	oid, err := typeIDByNames(ctx, x, names)
	if err != nil {
		return err
	}
	typ, err := checkDomainOwner(ctx, x, oid)
	if err != nil {
		return err
	}
	d := &domainDef{oid: oid, name: typ.Name, nsp: typ.Namespace, base: typ.BaseType, baseMod: typ.TypMod}
	switch n.Subtype {
	case 'N', 'O', 'C', 'X':
		if err := refuseDomainFrozenRules(ctx, x, oid); err != nil {
			return err
		}
	}
	switch n.Subtype {
	case 'T':
		return alterDomainDefault(ctx, x, typ, n.Def)
	case 'N', 'O':
		return alterDomainNotNull(ctx, x, typ, d, n.Subtype == 'O')
	case 'C':
		return alterDomainAddConstraint(ctx, x, typ, d, n.Def)
	case 'X':
		return alterDomainDropConstraint(ctx, x, typ, nameListToString(names), n)
	case 'V':
		return alterDomainValidateConstraint(ctx, x, typ, nameListToString(names), n.Name)
	}
	return pgerr.New(pgerr.InternalError, "unrecognized alter domain type: %d", int(n.Subtype))
}

// checkDomainOwner is checkDomainOwner (typecmds.c:3519): the type must be a domain; the owner check passes.
func checkDomainOwner(ctx context.Context, x *Ctx, oid uint32) (*catalog.Type, error) {
	typ, err := x.Tx.Type(ctx, oid)
	if err != nil {
		return nil, err
	}
	if typ == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	if typ.Typtype != 'd' {
		name, err := x.Analyzer().FormatType(ctx, oid)
		if err != nil {
			return nil, err
		}
		return nil, pgerr.New(pgerr.WrongObjectType, "%s is not a domain", name)
	}
	return typ, nil
}

// alterDomainDefault is AlterDomainDefault (typecmds.c:2657): SET DEFAULT with the expression def, DROP DEFAULT without; a default
// of NULL is none. The dependencies of the type are made anew, for what the new default refers to.
func alterDomainDefault(ctx context.Context, x *Ctx, typ *catalog.Type, def nodes.Node) error {
	var value, bin string
	if def != nil {
		var err error
		if value, bin, err = cookDomainDefault(ctx, x, "", def, typ.BaseType, typ.TypMod, typ.Name); err != nil {
			return err
		}
	}
	upd := *typ
	upd.Default, upd.DefaultBin = value, bin
	if err := x.Tx.UpdateType(ctx, &upd); err != nil {
		return err
	}
	addr := catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: typ.OID}
	if _, err := x.Tx.DeleteDependencies(ctx, addr); err != nil {
		return err
	}
	return recordDomainDeps(ctx, x, addr, typ.Namespace, typ.BaseType, typ.Collation, bin)
}

// alterDomainNotNull is AlterDomainNotNull (typecmds.c:2792): SET NOT NULL tests the values that exist and adds the constraint, DROP NOT
// NULL removes it; a domain that is as asked stays.
func alterDomainNotNull(ctx context.Context, x *Ctx, typ *catalog.Type, d *domainDef, notNull bool) error {
	if typ.NotNull == notNull {
		return nil
	}
	if notNull {
		if err := refuseDomainKeyActions(ctx, x, typ.OID); err != nil {
			return err
		}
		if err := domainAddNotNull(ctx, x, d, &nodes.Constraint{}); err != nil {
			return err
		}
		if err := validateDomainNotNull(ctx, x, typ.OID); err != nil {
			return err
		}
	} else {
		con, err := domainNotNullConstraint(ctx, x, typ.OID)
		if err != nil {
			return err
		}
		if con == nil {
			return pgerr.New(pgerr.InternalError, `could not find not-null constraint on domain "%s"`, typ.Name)
		}
		if err := performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: constraintRelationID, ObjectID: con.OID}}, nodes.DROP_RESTRICT); err != nil {
			return err
		}
	}
	return setDomainNotNull(ctx, x, typ.OID, notNull)
}

// setDomainNotNull sets typnotnull of the domain oid, as the type is after the statements before this one.
func setDomainNotNull(ctx context.Context, x *Ctx, oid uint32, notNull bool) error {
	typ, err := x.Tx.Type(ctx, oid)
	if err != nil {
		return err
	}
	upd := *typ
	upd.NotNull = notNull
	return x.Tx.UpdateType(ctx, &upd)
}

// domainNotNullConstraint is findDomainNotNullConstraint (pg_constraint.c:891): the NOT NULL constraint of the domain, or nil.
func domainNotNullConstraint(ctx context.Context, x *Ctx, oid uint32) (*catalog.Constraint, error) {
	cons, err := x.Tx.DomainConstraints(ctx, oid)
	if err != nil {
		return nil, err
	}
	for _, c := range cons {
		if c.Type == 'n' {
			return c, nil
		}
	}
	return nil, nil
}

// refuseDomainKeyActions gives 0A000 for a domain that a column of a foreign key has, if the key has an action that writes the column:
// the domain is to get a constraint, which SQLite would not test when it writes the column.
func refuseDomainKeyActions(ctx context.Context, x *Ctx, domain uint32) error {
	rels, err := relsWithDomain(ctx, x, domain)
	if err != nil {
		return err
	}
	for _, dc := range rels {
		cons, err := x.Tx.ConstraintsOf(ctx, dc.rel.OID)
		if err != nil {
			return err
		}
		for _, c := range cons {
			if c.Type != 'f' || !foreignKeyWrites(c.UpdType, c.DelType) {
				continue
			}
			for _, a := range dc.atts {
				if slices.Contains(c.Key, a.Num) {
					return notYet(domainKeyAction)
				}
			}
		}
	}
	return nil
}

// refuseDomainFrozenRules gives 0A000 for a domain, or a domain over it, that a CHECK constraint, a generated column or an index of a table
// uses: the rules of the domain are written into the SQLite text of those when the table is made, and the new rules would not be tested.
func refuseDomainFrozenRules(ctx context.Context, x *Ctx, domain uint32) error {
	deps, err := x.Tx.Dependents(ctx, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: domain})
	if err != nil {
		return err
	}
	for _, dep := range deps {
		switch dep.Obj.ClassID {
		case typeRelationID:
			t, err := x.Tx.Type(ctx, dep.Obj.ObjectID)
			if err != nil {
				return err
			}
			if t != nil && t.Typtype == 'd' && t.OID != domain {
				if err := refuseDomainFrozenRules(ctx, x, t.OID); err != nil {
					return err
				}
			}
		case attrDefRelationID:
			ad, err := x.Tx.AttrDefByOID(ctx, dep.Obj.ObjectID)
			if err != nil {
				return err
			}
			if ad == nil {
				continue
			}
			atts, err := x.Tx.Attributes(ctx, ad.RelID)
			if err != nil {
				return err
			}
			for _, a := range atts {
				if a.Num == ad.Num && a.Generated != 0 {
					return notYet(domainFrozenRules)
				}
			}
		case constraintRelationID:
			c, err := x.Tx.Constraint(ctx, dep.Obj.ObjectID)
			if err != nil {
				return err
			}
			if c != nil && c.RelID != 0 && c.Type == 'c' {
				return notYet(domainFrozenRules)
			}
		case relationRelationID:
			if dep.Obj.SubID != 0 {
				continue
			}
			ix, err := x.Tx.Index(ctx, dep.Obj.ObjectID)
			if err != nil {
				return err
			}
			if ix != nil && (ix.Exprs != "" || ix.Pred != "") {
				return notYet(domainFrozenRules)
			}
		}
	}
	return nil
}

// alterDomainAddConstraint is AlterDomainAddConstraint (typecmds.c:2984): a CHECK is tested on the values that exist unless it is NOT
// VALID; NOT NULL is as SET NOT NULL, and is nothing for a domain that has it.
func alterDomainAddConstraint(ctx context.Context, x *Ctx, typ *catalog.Type, d *domainDef, def nodes.Node) error {
	con, ok := def.(*nodes.Constraint)
	if !ok {
		return pgerr.New(pgerr.InternalError, "unrecognized node type: %T", def)
	}
	if err := refuseDomainKeyActions(ctx, x, typ.OID); err != nil {
		return err
	}
	switch con.Contype {
	case nodes.CONSTR_CHECK:
		e, err := domainAddCheck(ctx, x, d, con, !con.SkipValidation)
		if err != nil || con.SkipValidation {
			return err
		}
		return validateDomainCheck(ctx, x, typ.OID, e)
	case nodes.CONSTR_NOTNULL:
		if typ.NotNull {
			return nil
		}
		if err := domainAddNotNull(ctx, x, d, con); err != nil {
			return err
		}
		if !con.SkipValidation {
			if err := validateDomainNotNull(ctx, x, typ.OID); err != nil {
				return err
			}
		}
		return setDomainNotNull(ctx, x, typ.OID, true)
	}
	return pgerr.New(pgerr.InternalError, "unrecognized constraint subtype: %d", int(con.Contype))
}

// alterDomainDropConstraint is AlterDomainDropConstraint (typecmds.c:2878); written is the name of the domain as the statement has it.
func alterDomainDropConstraint(ctx context.Context, x *Ctx, typ *catalog.Type, written string, n *nodes.AlterDomainStmt) error {
	cons, err := x.Tx.DomainConstraints(ctx, typ.OID)
	if err != nil {
		return err
	}
	for _, c := range cons {
		if c.Name != n.Name {
			continue
		}
		if c.Type == 'n' {
			if err := setDomainNotNull(ctx, x, typ.OID, false); err != nil {
				return err
			}
		}
		return performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: constraintRelationID, ObjectID: c.OID}}, nodes.DropBehavior(n.Behavior))
	}
	if !n.MissingOk {
		return pgerr.New(pgerr.UndefinedObject, `constraint "%s" of domain "%s" does not exist`, n.Name, written)
	}
	x.notice(pgerr.SuccessfulCompletion, `constraint "%s" of domain "%s" does not exist, skipping`, n.Name, written)
	return nil
}

// alterDomainValidateConstraint is AlterDomainValidateConstraint (typecmds.c:3082): the CHECK is tested on the values that exist, and
// is valid.
func alterDomainValidateConstraint(ctx context.Context, x *Ctx, typ *catalog.Type, written, name string) error {
	cons, err := x.Tx.DomainConstraints(ctx, typ.OID)
	if err != nil {
		return err
	}
	for _, c := range cons {
		if c.Name != name {
			continue
		}
		if c.Type != 'c' {
			return pgerr.New(pgerr.WrongObjectType, `constraint "%s" of domain "%s" is not a check constraint`, name, written)
		}
		e, err := checkExpr(c)
		if err != nil {
			return err
		}
		if err := validateDomainCheck(ctx, x, typ.OID, e); err != nil {
			return err
		}
		valid := c.Clone()
		valid.Validated = true
		return x.Tx.UpdateConstraint(ctx, valid)
	}
	return pgerr.New(pgerr.UndefinedObject, `constraint "%s" of domain "%s" does not exist`, name, written)
}

// checkExpr is the expression of the CHECK c of a domain.
func checkExpr(c *catalog.Constraint) (analyze.Expr, error) {
	n, err := analyze.UnmarshalNode(c.Bin)
	if err != nil {
		return nil, err
	}
	e, ok := n.(analyze.Expr)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", c.OID, n)
	}
	return e, nil
}

// domainColumns are the columns of one table that have a type that the domain constraints bear on.
type domainColumns struct {
	rel  *catalog.Class
	atts []*catalog.Attribute
}

// relsWithDomain is get_rels_with_domain (typecmds.c:3366): the tables and materialized views that have a column of the domain, or of a
// domain over it. A relation of another kind is no table to scan; a composite type that a table uses is 0A000.
func relsWithDomain(ctx context.Context, x *Ctx, domain uint32) ([]*domainColumns, error) {
	deps, err := x.Tx.Dependents(ctx, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: domain})
	if err != nil {
		return nil, err
	}
	var out []*domainColumns
	for _, dep := range deps {
		switch {
		case dep.Obj.ClassID == typeRelationID:
			t, err := x.Tx.Type(ctx, dep.Obj.ObjectID)
			if err != nil {
				return nil, err
			}
			if t == nil || t.Typtype != 'd' {
				continue
			}
			sub, err := relsWithDomain(ctx, x, t.OID)
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
		case dep.Obj.ClassID == relationRelationID && dep.Obj.SubID > 0:
			var dc *domainColumns
			for _, o := range out {
				if o.rel.OID == dep.Obj.ObjectID {
					dc = o
				}
			}
			if dc == nil {
				cl, err := x.Tx.Class(ctx, dep.Obj.ObjectID)
				if err != nil {
					return nil, err
				}
				if cl.Kind != 'r' && cl.Kind != 'm' {
					if cl.Kind == 'c' {
						if err := compositeNotUsed(ctx, x, cl); err != nil {
							return nil, err
						}
					}
					continue
				}
				dc = &domainColumns{rel: cl}
				out = append(out, dc)
			}
			atts, err := x.Tx.Attributes(ctx, dc.rel.OID)
			if err != nil {
				return nil, err
			}
			for _, a := range atts {
				if int32(a.Num) == dep.Obj.SubID && !a.IsDropped && a.TypeID == domain {
					dc.atts = append(dc.atts, a)
				}
			}
		}
	}
	return out, nil
}

// compositeNotUsed is the part of find_composite_type_dependencies (tablecmds.c:6753) that matters here: a composite type with an
// attribute of the domain has to be searched for the tables that have a column of it, which pqlite does not do.
func compositeNotUsed(ctx context.Context, x *Ctx, cl *catalog.Class) error {
	if cl.Type == 0 {
		return nil
	}
	deps, err := x.Tx.Dependents(ctx, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: cl.Type})
	if err != nil {
		return err
	}
	for _, dep := range deps {
		if dep.Obj.ClassID == relationRelationID && dep.Obj.SubID > 0 {
			return notYet("a domain constraint on an attribute of a composite type that a table uses")
		}
	}
	return nil
}

// firstBadColumn runs the scan of one table for the domain constraint tests: bad gives, for a column, the text that is true of a row that
// breaks it. It returns the column of the first row that has one, or nil.
func firstBadColumn(ctx context.Context, x *Ctx, dc *domainColumns, bad func(col string) (string, error)) (*catalog.Attribute, error) {
	var whens, any []string
	for i, a := range dc.atts {
		b, err := bad(catalog.PhysColumn(dc.rel, a))
		if err != nil {
			return nil, err
		}
		whens = append(whens, " WHEN "+b+" THEN "+strconv.Itoa(i))
		any = append(any, b)
	}
	r, err := x.Conn.Query(ctx, `SELECT CASE`+strings.Join(whens, "")+` END FROM `+catalog.PhysTable(dc.rel)+` WHERE `+strings.Join(any, " OR ")+` LIMIT 1`)
	if err != nil {
		return nil, err
	}
	row := make([]driver.Value, 1)
	err = r.Next(row)
	if err == io.EOF {
		err = nil
		row = nil
	}
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	if err != nil || row == nil {
		return nil, err
	}
	i, _ := row[0].(int64)
	return dc.atts[i], nil
}

// scanDomainColumns is the scan of validateDomainNotNullConstraint and validateDomainCheckConstraint (typecmds.c:3181) over the
// columns of the domain: a row that bad is true of is the error pe, of the table and the column.
func scanDomainColumns(ctx context.Context, x *Ctx, domain uint32, bad func(col string) (string, error), code, msg string) error {
	rels, err := relsWithDomain(ctx, x, domain)
	if err != nil {
		return err
	}
	for _, dc := range rels {
		if dc.rel.Persistence == 't' && dc.rel.Namespace != x.Path.Temp {
			return pgerr.New(pgerr.FeatureNotSupported, "cannot access temporary tables of other sessions") // the scan reads a buffer (bufmgr.c:662)
		}
		a, err := firstBadColumn(ctx, x, dc, bad)
		if err != nil {
			return err
		}
		if a != nil {
			pe := pgerr.New(code, msg, a.Name, dc.rel.Name)
			pe.Column = a.Name
			return inTable(ctx, x, dc.rel, pe)
		}
	}
	return nil
}

// validateDomainNotNull is validateDomainNotNullConstraint (typecmds.c:3181).
func validateDomainNotNull(ctx context.Context, x *Ctx, domain uint32) error {
	return scanDomainColumns(ctx, x, domain, func(col string) (string, error) { return col + " IS NULL", nil },
		pgerr.NotNullViolation, `column "%s" of table "%s" contains null values`)
}

// validateDomainCheck is validateDomainCheckConstraint (typecmds.c:3246): the CHECK e, which a NULL result passes.
func validateDomainCheck(ctx context.Context, x *Ctx, domain uint32, e analyze.Expr) error {
	return scanDomainColumns(ctx, x, domain, func(col string) (string, error) {
		c, err := rewrite.DomainCheckSQL(ctx, x.Tx.Snapshot, e, col)
		return "(" + c + ") IS FALSE", err
	}, pgerr.CheckViolation, `column "%s" of table "%s" contains values that violate the new constraint`)
}

// renameDomainConstraint is RenameConstraint (tablecmds.c:4178) with rename_constraint_internal (:4069) for ALTER DOMAIN ... RENAME CONSTRAINT.
func renameDomainConstraint(ctx context.Context, x *Ctx, n *nodes.RenameStmt) error {
	oid, err := typeIDByNames(ctx, x, dropNames(n.Object))
	if err != nil {
		return err
	}
	if _, err := checkDomainOwner(ctx, x, oid); err != nil {
		return err
	}
	if err := refuseDomainFrozenRules(ctx, x, oid); err != nil {
		return err
	}
	con, err := domainConstraint(ctx, x, oid, n.Subname)
	if err != nil {
		return err
	}
	return renameConstraintByID(ctx, x, con, n.Newname)
}

// setDomainSchema is AlterTypeNamespace (typecmds.c:4112) for ALTER DOMAIN ... SET SCHEMA: the domain, its array type and its constraints move to
// the schema, and the dependency of the domain on its schema with them.
func setDomainSchema(ctx context.Context, x *Ctx, n *nodes.AlterObjectSchemaStmt) error {
	oid, err := typeIDByNames(ctx, x, dropNames(n.Object))
	if err != nil {
		return err
	}
	typ, err := checkDomainOwner(ctx, x, oid)
	if err != nil {
		return err
	}
	nsp, err := targetNamespace(ctx, x, n.Newschema)
	if err != nil {
		return err
	}
	if typ.Namespace == nsp {
		return nil
	}
	// AlterTypeNamespaceInternal (typecmds.c:4213) for the domain and then for its array type, which has no dependency on the schema.
	for _, id := range []uint32{typ.OID, typ.Array} {
		t, err := x.Tx.Type(ctx, id)
		if err != nil {
			return err
		}
		if t == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", id)
		}
		if err := checkSetNamespace(ctx, x, t.Namespace, nsp); err != nil {
			return err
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
		if id != typ.OID {
			continue
		}
		cons, err := x.Tx.DomainConstraints(ctx, id)
		if err != nil {
			return err
		}
		for _, c := range cons {
			if c.Namespace != typ.Namespace {
				continue
			}
			mc := c.Clone()
			mc.Namespace = nsp
			if err := x.Tx.UpdateConstraint(ctx, mc); err != nil {
				return err
			}
		}
		cnt, err := x.Tx.ChangeDependency(ctx, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: id}, namespaceRelationID, typ.Namespace, nsp)
		if err != nil {
			return err
		}
		if cnt != 1 {
			name, err := x.Analyzer().FormatType(ctx, id)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.InternalError, `could not change schema dependency for type "%s"`, name)
		}
	}
	return nil
}
