package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// btreeEqualStrategy is BTEqualStrategyNumber, the strategy of the equality operator of a btree
// operator family.
const btreeEqualStrategy = 3

// fkColumns is transformColumnNameList (tablecmds.c:10146): the columns of rel that names gives, in
// order. A column that is not there or is a system column is an error.
func fkColumns(attrs []*catalog.Attribute, names []string) ([]*catalog.Attribute, error) {
	var out []*catalog.Attribute
	for _, n := range names {
		a := indexColumn(attrs, n)
		if a == nil {
			return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" referenced in foreign key constraint does not exist`, n)
		}
		if a.Num < 0 {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "system columns cannot be used in foreign keys")
		}
		if len(out) >= maxIndexKeys {
			return nil, pgerr.New(pgerr.TooManyColumns, "cannot have more than %d keys in a foreign key", maxIndexKeys)
		}
		out = append(out, a)
	}
	return out, nil
}

// refuseForeignKeyClauses gives 0A000 for the parts of a foreign key that SQLite cannot enforce as
// PostgreSQL does or that pqlite does not have yet.
func refuseForeignKeyClauses(con *nodes.Constraint) error {
	switch {
	case con.FkMatchtype == 'f':
		return notYetPlural("MATCH FULL foreign keys")
	case con.FkDelaction == 'd':
		return notYet("ON DELETE SET DEFAULT")
	case con.FkUpdaction == 'd':
		return notYet("ON UPDATE SET DEFAULT")
	case con.FkDelsetcols != nil:
		return notYetPlural("column lists in ON DELETE SET actions")
	case con.FkWithPeriod || con.PkWithPeriod:
		return notYetPlural("foreign keys with PERIOD")
	}
	return nil
}

// domainKeyAction is what a foreign key action that writes a column of a domain that has constraints is called when it is refused:
// SQLite writes the column itself, so that the tests of the domain would not run.
const domainKeyAction = "a foreign key action that writes a column of a domain that has constraints"

// foreignKeyWrites is whether an action ON UPDATE upd or ON DELETE del writes the columns of the referencing table.
func foreignKeyWrites(upd, del byte) bool {
	return upd == 'c' || upd == 'n' || upd == 'd' || del == 'n' || del == 'd'
}

// addForeignKey is ATAddForeignKeyConstraint (tablecmds.c:10268) for a foreign key of a table that is
// being created, which has no rows to check, and for a referenced table that is not partitioned: the
// referenced unique index (transformFkeyCheckAttrs, tablecmds.c:13810, or transformFkeyGetPrimaryKey,
// tablecmds.c:13701), the equality operators of each pair of columns, and the pg_constraint row, which it
// returns, with its dependencies. The constraint is in SQLite once installDDL has rewritten the table, unless it is NOT
// ENFORCED, which PhysDDL leaves out. The RI triggers that PostgreSQL has are not there: SQLite
// enforces the key, as its parent key must be a unique index of the same columns.
func addForeignKey(ctx context.Context, x *Ctx, rel *catalog.Class, con *nodes.Constraint) (*catalog.Constraint, error) {
	if err := refuseForeignKeyClauses(con); err != nil {
		return nil, err
	}
	fkNames, pkNames := stringsOf(con.FkAttrs), stringsOf(con.PkAttrs)

	// The name of the constraint comes first (tablecmds.c:10330).
	name := con.Conname
	if name != "" {
		old, err := x.Tx.ConstraintByName(ctx, rel.OID, name)
		if err != nil {
			return nil, err
		}
		if old != nil {
			return nil, pgerr.New(pgerr.DuplicateObject, `constraint "%s" for relation "%s" already exists`, name, rel.Name)
		}
	} else {
		var err error
		if name, err = chooseConstraintName(ctx, x, rel.Name, chooseIndexNameAddition(fkNames), "fkey", rel.Namespace, nil); err != nil {
			return nil, err
		}
	}

	pk, err := openRelation(ctx, x, con.Pktable)
	if err != nil {
		return nil, err
	}
	if pk.Kind != 'r' && pk.Kind != 'p' {
		return nil, pgerr.New(pgerr.WrongObjectType, `referenced relation "%s" is not a table`, pk.Name)
	}
	if isSystemClass(pk) {
		return nil, pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, pk.Name)
	}
	if pk.IsPartition {
		return nil, notYetPlural("foreign keys that reference a partition")
	}
	if rel.Persistence == 'p' && pk.Persistence != 'p' {
		return nil, pgerr.New(pgerr.InvalidTableDefinition, "constraints on permanent tables may reference only permanent tables")
	}
	if rel.Persistence == 'u' && pk.Persistence != 'p' && pk.Persistence != 'u' {
		return nil, pgerr.New(pgerr.InvalidTableDefinition, "constraints on unlogged tables may reference only permanent or unlogged tables")
	}
	if rel.Persistence == 't' {
		if pk.Persistence != 't' {
			return nil, pgerr.New(pgerr.InvalidTableDefinition, "constraints on temporary tables may reference only temporary tables")
		}
		if x.Path.Temp == 0 || pk.Namespace != x.Path.Temp || rel.Namespace != x.Path.Temp {
			return nil, pgerr.New(pgerr.InvalidTableDefinition, "constraints on temporary tables must involve temporary tables of this session")
		}
	}

	fkAttrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	pkAttrs, err := x.Tx.Attributes(ctx, pk.OID)
	if err != nil {
		return nil, err
	}
	fkCols, err := fkColumns(fkAttrs, fkNames)
	if err != nil {
		return nil, err
	}
	pkCols, class, index, err := foreignKeyTarget(ctx, x, pk, pkAttrs, pkNames)
	if err != nil {
		return nil, err
	}
	if len(fkCols) != len(pkCols) {
		return nil, pgerr.New(pgerr.InvalidForeignKey, "number of referencing and referenced columns for foreign key disagree")
	}
	for _, a := range fkCols {
		constrained, err := x.Tx.DomainConstrained(ctx, a.TypeID)
		if err != nil {
			return nil, err
		}
		if constrained && foreignKeyWrites(con.FkUpdaction, con.FkDelaction) {
			return nil, notYet(domainKeyAction)
		}
	}
	// The restrictions on the actions of a key with a generated column, per the SQL standard (tablecmds.c:10880).
	if slices.ContainsFunc(fkCols, func(a *catalog.Attribute) bool { return a.Generated != 0 }) {
		if a := con.FkUpdaction; a == 'n' || a == 'd' || a == 'c' {
			return nil, pgerr.New(pgerr.SyntaxError, "invalid %s action for foreign key constraint containing generated column", "ON UPDATE")
		}
		if a := con.FkDelaction; a == 'n' || a == 'd' {
			return nil, pgerr.New(pgerr.SyntaxError, "invalid %s action for foreign key constraint containing generated column", "ON DELETE")
		}
	}

	// The equality operators of each pair of columns.
	var pfeq, ppeq, ffeq []uint32
	for i, fk := range fkCols {
		pkc := pkCols[i]
		opc, err := opclassByOID(ctx, x, class[i])
		if err != nil {
			return nil, err
		}
		ppeqop, err := x.Tx.Snapshot.AmopOperator(ctx, opc.family, opc.intype, opc.intype, btreeEqualStrategy)
		if err != nil {
			return nil, err
		}
		if ppeqop == 0 {
			return nil, pgerr.New(pgerr.InternalError, "missing operator %d(%d,%d) in opfamily %d", btreeEqualStrategy, opc.intype, opc.intype, opc.family)
		}
		var pfeqop, ffeqop uint32
		if pfeqop, err = x.Tx.Snapshot.AmopOperator(ctx, opc.family, opc.intype, fk.TypeID, btreeEqualStrategy); err != nil {
			return nil, err
		}
		if pfeqop != 0 {
			if ffeqop, err = x.Tx.Snapshot.AmopOperator(ctx, opc.family, fk.TypeID, fk.TypeID, btreeEqualStrategy); err != nil {
				return nil, err
			}
		}
		if pfeqop == 0 || ffeqop == 0 {
			// Both column types must come to the operator class type by an implicit cast, together, since
			// that type can be polymorphic (can_coerce_type of both, tablecmds.c:11055).
			ok, err := x.Analyzer().CanCoerceImplicitPair(ctx, pkc.TypeID, fk.TypeID, opc.intype)
			if err != nil {
				return nil, err
			}
			if ok {
				pfeqop, ffeqop = ppeqop, ppeqop
			}
		}
		if pfeqop == 0 || ffeqop == 0 {
			fkType, err := x.Analyzer().FormatType(ctx, fk.TypeID)
			if err != nil {
				return nil, err
			}
			pkType, err := x.Analyzer().FormatType(ctx, pkc.TypeID)
			if err != nil {
				return nil, err
			}
			pe := pgerr.New(pgerr.DatatypeMismatch, `foreign key constraint "%s" cannot be implemented`, name)
			pe.Detail = `Key columns "` + fk.Name + `" of the referencing table and "` + pkc.Name + `" of the referenced table are of incompatible types: ` + fkType + " and " + pkType + "."
			return nil, pe
		}
		pfeq, ppeq, ffeq = append(pfeq, pfeqop), append(ppeq, ppeqop), append(ffeq, ffeqop)
	}
	// SQLite compares a column of a type that it cannot compare as PostgreSQL does in a way that its
	// foreign key could not follow; a numeric one has the PGNUM collation, which does.
	for _, a := range slices.Concat(fkCols, pkCols) {
		t, ok, err := x.Tx.Codec(ctx, a.TypeID)
		if err != nil {
			return nil, err
		}
		if !ok || (t.Compare() != pgtypes.Native && t.Compare() != pgtypes.NativeRTrim && a.TypeID != pgoid.NUMERICOID) {
			tn, err := x.Analyzer().FormatType(ctx, a.TypeID)
			if err != nil {
				return nil, err
			}
			return nil, pgerr.UnsupportedPlural("foreign keys on columns of type %s", tn)
		}
	}
	// A char(n) column and one of another type are compared by different rules in SQLite (RTRIM or
	// BINARY, which a foreign key takes from the parent), and PostgreSQL's cast of the value is not
	// SQLite's: the foreign key would reject keys that PostgreSQL accepts, and copy padded values.
	// So is a numeric column with an integer one, which PostgreSQL accepts (QK4), and a date, time, timetz,
	// timestamp or timestamptz column with one of another of these types (S6): they store days, microseconds or
	// bytes, which SQLite would compare as numbers.
	for i, fk := range fkCols {
		tf, _, err := x.Tx.Codec(ctx, fk.TypeID)
		if err != nil {
			return nil, err
		}
		tp, _, err := x.Tx.Codec(ctx, pkCols[i].TypeID)
		if err != nil {
			return nil, err
		}
		if tf.Compare() != tp.Compare() || fk.TypeID != pkCols[i].TypeID && (isDateTime(fk.TypeID) || isDateTime(pkCols[i].TypeID)) {
			fkType, err := x.Analyzer().FormatType(ctx, fk.TypeID)
			if err != nil {
				return nil, err
			}
			pkType, err := x.Analyzer().FormatType(ctx, pkCols[i].TypeID)
			if err != nil {
				return nil, err
			}
			return nil, pgerr.UnsupportedPlural("foreign keys between columns of types %s and %s", fkType, pkType)
		}
	}

	conOID, err := x.Tx.NewOID(ctx)
	if err != nil {
		return nil, err
	}
	keys, fkeys := make([]int16, len(fkCols)), make([]int16, len(pkCols))
	for i := range fkCols {
		keys[i], fkeys[i] = fkCols[i].Num, pkCols[i].Num
	}
	fk := &catalog.Constraint{OID: conOID, Name: name, Type: 'f', Deferrable: con.Deferrable, Deferred: con.Initdeferred,
		Enforced: con.IsEnforced, Validated: con.InitiallyValid, IndID: index.IndexRelID, FRelID: pk.OID, UpdType: con.FkUpdaction, DelType: con.FkDelaction, MatchType: 's',
		NoInherit: rel.Kind != 'p', Key: keys, FKey: fkeys, PFEqOp: pfeq, PPEqOp: ppeq, FFEqOp: ffeq}
	if err := addConstraint(ctx, x, rel, fk); err != nil {
		return nil, err
	}

	// The dependencies of CreateConstraintEntry (pg_constraint.c:259): on the columns of the table, and
	// of the referenced table, and on the unique index; the operators are pinned.
	obj := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: conOID}
	if err := recordOnColumns(ctx, x, obj, rel.OID, keys); err != nil {
		return nil, err
	}
	var refs []catalog.ObjectAddress
	for _, k := range fkeys {
		refs = append(refs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: pk.OID, SubID: int32(k)})
	}
	refs = append(refs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: index.IndexRelID})
	for _, op := range slices.Concat(pfeq, ppeq, ffeq) {
		refs = append(refs, catalog.ObjectAddress{ClassID: operatorRelationID, ObjectID: op})
	}
	return fk, x.Tx.RecordDependencies(ctx, obj, catalog.DepNormal, dedupRefs(refs)...)
}

// isDateTime reports whether oid is date, time, timetz, timestamp or timestamptz.
func isDateTime(oid uint32) bool {
	return oid == pgoid.DATEOID || oid == pgoid.TIMEOID || oid == pgoid.TIMETZOID || oid == pgoid.TIMESTAMPOID || oid == pgoid.TIMESTAMPTZOID
}

func stringsOf(l *nodes.List) []string {
	if l == nil {
		return nil
	}
	out := make([]string, len(l.Items))
	for i, it := range l.Items {
		out[i] = it.(*nodes.String).Str
	}
	return out
}

// foreignKeyTarget finds what a foreign key references in the table pk: the columns, the operator class
// of each, and the unique index that has them. Without a column list it is the primary key
// (transformFkeyGetPrimaryKey); with one it is the first valid unique index of those columns in any
// order that is not partial and has no expressions (transformFkeyCheckAttrs). A deferrable one cannot
// be referenced.
func foreignKeyTarget(ctx context.Context, x *Ctx, pk *catalog.Class, attrs []*catalog.Attribute, names []string) ([]*catalog.Attribute, []uint32, *catalog.Index, error) {
	indexes, err := x.Tx.IndexesOf(ctx, pk.OID)
	if err != nil {
		return nil, nil, nil, err
	}
	byNum := func(num int16) *catalog.Attribute { return attrByNum(attrs, num) }
	if names == nil {
		for _, ix := range indexes {
			if !ix.Primary || !ix.Valid {
				continue
			}
			if !ix.Immediate {
				return nil, nil, nil, pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot use a deferrable primary key for referenced table "%s"`, pk.Name)
			}
			var cols []*catalog.Attribute
			for _, num := range ix.Key[:ix.NKeyAtts] {
				cols = append(cols, byNum(num))
			}
			return cols, ix.Class, ix, nil
		}
		return nil, nil, nil, pgerr.New(pgerr.UndefinedObject, `there is no primary key for referenced table "%s"`, pk.Name)
	}

	cols, err := fkColumns(attrs, names)
	if err != nil {
		return nil, nil, nil, err
	}
	for i, c := range cols {
		if slices.ContainsFunc(cols[:i], func(o *catalog.Attribute) bool { return o.Num == c.Num }) {
			return nil, nil, nil, pgerr.New(pgerr.InvalidForeignKey, "foreign key referenced-columns list must not contain duplicates")
		}
	}
	foundDeferrable := false
	for _, ix := range indexes {
		if int(ix.NKeyAtts) != len(cols) || !ix.Unique || !ix.Valid || ix.Pred != "" || ix.Exprs != "" {
			continue
		}
		class := make([]uint32, len(cols))
		all := true
		for i, c := range cols {
			j := slices.Index(ix.Key[:ix.NKeyAtts], c.Num)
			if j < 0 {
				all = false
				break
			}
			class[i] = ix.Class[j]
		}
		if !all {
			continue
		}
		if !ix.Immediate {
			foundDeferrable = true
			continue
		}
		return cols, class, ix, nil
	}
	if foundDeferrable {
		return nil, nil, nil, pgerr.New(pgerr.ObjectNotInPrerequisiteState, `cannot use a deferrable unique constraint for referenced table "%s"`, pk.Name)
	}
	return nil, nil, nil, pgerr.New(pgerr.InvalidForeignKey, `there is no unique constraint matching given keys for referenced table "%s"`, pk.Name)
}
