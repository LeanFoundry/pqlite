package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// withoutPosition clears the position of err: DefineCompositeType runs without a parse state, so what it calls for
// the name of the type and the types of its fields reports no position, where CREATE TABLE's does.
func withoutPosition(err error) error {
	if pe, ok := err.(*pgerr.Error); ok {
		pe.Position = 0
	}
	return err
}

// defineCompositeType is DefineCompositeType (typecmds.c:2599): CREATE TYPE ... AS (columns). It makes a relation of
// kind 'c' with its row type and array type, as DefineRelation and heap_create_with_catalog (heap.c:1432) do. The
// relation has no SQLite table, no system columns and no dependency on its schema: the row type has that.
func defineCompositeType(ctx context.Context, x *Ctx, n *nodes.CompositeTypeStmt) error {
	named := *n.Typevar
	rv := &named
	nsp, err := creationNamespace(ctx, x, rv)
	if err != nil {
		return withoutPosition(err)
	}
	// A type of that name is refused before a relation of it is looked for, unless it is the array type of another,
	// which moveArrayType renames.
	old, err := x.Tx.TypeByName(ctx, rv.Relname, nsp)
	if err != nil {
		return err
	}
	if old != nil {
		auto, err := isAutoArrayType(ctx, x, old)
		if err != nil {
			return err
		}
		if !auto {
			return pgerr.New(pgerr.DuplicateObject, `type "%s" already exists`, rv.Relname)
		}
	}
	existing, err := x.Tx.ClassByName(ctx, rv.Relname, nsp)
	if err != nil {
		return err
	}

	var cols []*column
	if n.Coldeflist != nil {
		for _, el := range n.Coldeflist.Items {
			cd := el.(*nodes.ColumnDef)
			if cd.Constraints != nil {
				return unsupported()
			}
			// DefineCompositeType does not transform the column definitions, so serial names no type here; its
			// lookup has no parse state, so the error has no position.
			if serialType(cd.TypeName) != 0 {
				if _, _, err := x.Analyzer().TypenameType(ctx, "", cd.TypeName); err != nil {
					return err
				}
			}
			c, err := transformColumn(ctx, x, rv.Relname, nsp, rv.Relpersistence, cd, new([]*nodes.Constraint), new([]*notNullCon), new([]*nodes.Constraint), new([]*nodes.Constraint))
			if err != nil {
				return withoutPosition(err)
			}
			cols = append(cols, c)
		}
	}
	seen := map[string]bool{}
	for _, c := range cols {
		if seen[c.name] {
			return pgerr.New(pgerr.DuplicateColumn, `column "%s" specified more than once`, c.name)
		}
		seen[c.name] = true
	}
	for _, c := range cols {
		if err := checkAttributeType(ctx, x, c.name, c.typ, nil); err != nil {
			return err
		}
	}
	oldType, err := checkRelationName(ctx, x, rv.Relname, nsp, existing)
	if err != nil {
		return err
	}
	if err := checkCreationNamespace(x, nsp, rv.Relname); err != nil {
		return err
	}
	// A field needs a codec for its values: a type with one, a composite type, or an array of a composite type.
	for _, c := range cols {
		ok := c.typ.Typtype == 'c'
		if !ok {
			if _, ok, err = x.Tx.Codec(ctx, c.typ.OID); err != nil {
				return err
			}
		}
		if !ok && c.typ.Elem != 0 && c.typ.Len == -1 {
			et, err := x.Tx.Type(ctx, c.typ.Elem)
			if err != nil {
				return err
			}
			ok = et != nil && et.Typtype == 'c'
		}
		if !ok {
			return unsupportedTypeErr(ctx, x.Tx, c.typ)
		}
	}

	// From here on the statement writes. The OIDs come in the order of createTable's.
	relid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	arrayOID, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	rowOID, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	if err := moveArrayType(ctx, x, rv.Relname, nsp, oldType); err != nil {
		return err
	}
	if err := insertRelationTypes(ctx, x, rv.Relname, nsp, relid, rowOID, arrayOID); err != nil {
		return err
	}
	if err := x.Tx.InsertClass(ctx, &catalog.Class{OID: relid, Name: rv.Relname, Namespace: nsp, Type: rowOID, Owner: x.Owner, Kind: 'c',
		Persistence: rv.Relpersistence, NAtts: int16(len(cols)), ReplIdent: 'n'}); err != nil {
		return err
	}
	atts := make([]*catalog.Attribute, len(cols))
	for i, c := range cols {
		atts[i] = &catalog.Attribute{RelID: relid, Name: c.name, TypeID: c.typ.OID, Len: c.typ.Len, Num: int16(i + 1), TypMod: c.typmod, NDims: c.ndims,
			ByVal: c.typ.ByVal, Align: c.typ.Align, Storage: c.typ.Storage, IsLocal: true, Collation: c.coll}
		if err := x.Tx.InsertAttribute(ctx, atts[i]); err != nil {
			return err
		}
	}

	// GenerateTypeDependencies (pg_type.c:619) and heap_create_with_catalog (heap.c:1784): the row type depends on its
	// schema and owns the relation; the array type and the columns' dependencies are as for a table's.
	rel := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid}
	row := catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: rowOID}
	if err := x.Tx.RecordDependencies(ctx, row, catalog.DepNormal, catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: nsp}); err != nil {
		return err
	}
	if err := x.Tx.RecordDependencies(ctx, rel, catalog.DepInternal, row); err != nil {
		return err
	}
	if err := x.Tx.RecordDependencies(ctx, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: arrayOID}, catalog.DepInternal, row); err != nil {
		return err
	}
	for _, a := range atts {
		if err := recordColumnDependencies(ctx, x, a); err != nil {
			return err
		}
	}
	return nil
}
