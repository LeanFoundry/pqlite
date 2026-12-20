package ddl

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// typeChange is an ALTER COLUMN TYPE as ATPrepAlterColumnType (tablecmds.c:15025) leaves it: the column as it
// was, its new type, typmod, number of array dimensions and collation, and the expression that gives
// the new value from the row. Once the subcommand has run, sql is that expression for SQLite, and
// indexes are the indexes of the table that the column is in.
type typeChange struct {
	att       *catalog.Attribute
	typ       *catalog.Type
	typmod    int32
	ndims     int32
	coll      uint32
	transform analyze.Expr
	sql       string
	indexes   []uint32
}

// prepAlterColumnType is ATPrepAlterColumnType for the subcommand cmd of a table, with the transformation
// of its USING expression (parse_utilcmd.c:3653): the column must exist and be no system column, the type
// must be one that a column can have, and the value of a row must have an assignment cast to it, or its
// USING expression, which is using as transformAlterTableStmt made it, must give one.
func prepAlterColumnType(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd, using analyze.Expr, inh bool) (*typeChange, error) {
	cd := cmd.Def.(*nodes.ColumnDef)
	a, err := columnByName(ctx, x, rel.OID, cmd.Name)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, cmd.Name, rel.Name)
	}
	if a.Num <= 0 {
		pe := pgerr.New(pgerr.FeatureNotSupported, `cannot alter system column "%s"`, cmd.Name)
		pe.Position = x.position(cd.Loc.Start)
		return nil, pe
	}
	// ATPrepAlterColumnType (tablecmds.c:15076). Without USING PostgreSQL computes the column again, which pqlite does not.
	if a.Generated != 0 {
		if using != nil {
			pe := pgerr.New(pgerr.InvalidColumnDefinition, "cannot specify USING when altering type of generated column")
			pe.Detail = `Column "` + cmd.Name + `" is a generated column.`
			pe.Position = x.position(cd.Loc.Start)
			return nil, pe
		}
		return nil, notYet("ALTER COLUMN TYPE of a generated column")
	}
	// A column that a partition has from its parent is changed with the parent's, and the key columns are not changed
	// (tablecmds.c:15091, :15100).
	if a.InhCount > 0 {
		pe := pgerr.New(pgerr.InvalidTableDefinition, `cannot alter inherited column "%s"`, cmd.Name)
		pe.Position = x.position(cd.Loc.Start)
		return nil, pe
	}
	keyError := func(r *catalog.Class) error {
		pe := pgerr.New(pgerr.InvalidTableDefinition, `cannot alter column "%s" because it is part of the partition key of relation "%s"`, cmd.Name, r.Name)
		pe.Position = x.position(cd.Loc.Start)
		return pe
	}
	if rel.Kind == 'p' {
		if inKey, err := inPartitionKey(ctx, x, rel, a.Num); err != nil {
			return nil, err
		} else if inKey {
			return nil, keyError(rel)
		}
	}
	oid, typmod, err := x.Analyzer().TypenameType(ctx, x.SQL, cd.TypeName)
	if err != nil {
		return nil, err
	}
	typ, err := x.Tx.Type(ctx, oid)
	if err != nil {
		return nil, err
	}
	if typ == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	tc := &typeChange{att: a, typ: typ, typmod: typmod, coll: typ.Collation}
	if cd.TypeName.ArrayBounds != nil {
		tc.ndims = int32(len(cd.TypeName.ArrayBounds.Items))
	}
	if cc := cd.CollClause; cc != nil {
		if tc.coll, err = columnCollation(ctx, x, typ, cc); err != nil {
			return nil, err
		}
	}
	if err := checkAttributeType(ctx, x, cmd.Name, typ, []uint32{rel.Type}); err != nil {
		return nil, err
	}
	if _, ok, err := x.Tx.Codec(ctx, typ.OID); err != nil {
		return nil, err
	} else if !ok && typ.Typtype != 'c' {
		return nil, unsupportedTypeErr(ctx, x.Tx, typ)
	}
	// The conversion would store a composite value, which a table does not hold yet.
	if typ.Typtype == 'c' {
		return nil, pgerr.Unsupported("changing a column to the composite type %s", typ.Name)
	}
	if tc.transform, err = x.Analyzer().CoerceColumnTransform(ctx, using, a, oid, typmod); err != nil {
		return nil, err
	}
	// The partitions have the column, which ATSimpleRecursion prepares for each (a key column of one is refused), or ONLY
	// would leave them with the old type.
	if rel.Kind == 'p' {
		parts, err := levelOrder(ctx, x, rel.OID)
		if err != nil {
			return nil, err
		}
		if !inh && len(parts) > 0 {
			return nil, pgerr.New(pgerr.InvalidTableDefinition, `type of inherited column "%s" must be changed in child tables too`, cmd.Name)
		}
		for _, id := range parts {
			part, err := x.Tx.Class(ctx, id)
			if err != nil {
				return nil, err
			}
			if part.Kind != 'p' {
				continue
			}
			pa, err := columnByName(ctx, x, id, cmd.Name)
			if err != nil {
				return nil, err
			}
			if inKey, err := inPartitionKey(ctx, x, part, pa.Num); err != nil {
				return nil, err
			} else if inKey {
				return nil, keyError(part)
			}
		}
	}
	return tc, nil
}

// indexRetype is what an ALTER COLUMN TYPE changes of an index that has the column: the index, its relation and
// the operator class of each key column that has the column.
type indexRetype struct {
	ix      *catalog.Index
	rel     *catalog.Class
	classes map[int]uint32
	recook  bool // its expressions or predicate are analyzed again over the new type
}

// exprRule says which of the expressions that stay over the old type of the column still give the same
// answers over the new one: all of them if the stored values and the functions on them are the same
// (rep), and else only those that use the column as an operand of a comparison that SQLite makes on the
// stored values (cmp), which holds if the two types compare alike and have the same category. The others
// are analyzed again over the new type, as PostgreSQL does for all.
type exprRule struct{ rep, cmp bool }

// allows says that the expression e, which has the old type for the column num, gives the same answers.
func (r exprRule) allows(e analyze.Expr, num int16) bool {
	if r.rep {
		return true
	}
	isCol := func(n analyze.Expr) bool {
		for {
			rt, ok := n.(*analyze.RelabelType)
			if !ok {
				break
			}
			n = rt.Arg
		}
		v, ok := n.(*analyze.Var)
		return ok && v.Att == num && v.LevelsUp == 0
	}
	uses, direct := 0, 0
	analyze.Walk(e, func(n analyze.Expr) bool {
		switch n := n.(type) {
		case *analyze.Var:
			if isCol(n) {
				uses++
			}
		case *analyze.OpExpr:
			if rewrite.IsNativeComparison(n) {
				for _, arg := range n.Args {
					if isCol(arg) {
						direct++
					}
				}
			}
		}
		return true
	})
	return uses == 0 || (r.cmp && uses == direct)
}

// newExprRule is the exprRule for the change of the column of type old to tc: the values stay as they
// are if the type is the same (a new typmod) or the types are binary coercible both ways, and a
// comparison gives the same answer if the types compare alike (CompareKind) and are of one category that is neither enum
// nor date/time, whose types store a day count, microseconds of the day, a blob and local or UTC microseconds.
func newExprRule(ctx context.Context, x *Ctx, old *catalog.Type, tc *typeChange) (exprRule, error) {
	var r exprRule
	if old.OID == tc.typ.OID {
		r.rep = true
		return r, nil
	}
	fwd, err := x.Analyzer().IsBinaryCoercible(ctx, old.OID, tc.typ.OID)
	if err != nil {
		return r, err
	}
	back, err := x.Analyzer().IsBinaryCoercible(ctx, tc.typ.OID, old.OID)
	if err != nil {
		return r, err
	}
	r.rep = fwd && back
	o, ok1, err := x.Tx.Codec(ctx, old.OID)
	if err != nil {
		return r, err
	}
	n, ok2, err := x.Tx.Codec(ctx, tc.typ.OID)
	if err != nil {
		return r, err
	}
	// Two enum types have operators of their own: a comparison over the one does not take the other.
	r.cmp = ok1 && ok2 && o.Compare() == n.Compare() && old.Category == tc.typ.Category && old.Category != 'E' && old.Category != 'D'
	return r, nil
}

// alterColumnType is ATExecAlterColumnType (tablecmds.c:15378) for the column of tc: what depends on the
// column must be able to follow it, the column has the new type, its default is cast to it, and the
// indexes that have it get the new type and operator class. The rows and the SQLite indexes are
// converted after the last column of the statement (finishAlterType). The constraints that PostgreSQL
// rebuilds (ATPostAlterTypeCleanup, tablecmds.c:16152) stay as they are, which is right for a CHECK or
// an index expression only if exprRule says so, and a foreign key may not use the column.
func alterColumnType(ctx context.Context, x *Ctx, rel *catalog.Class, tc *typeChange, st *alterState) error {
	attrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return err
	}
	// A column that an earlier subcommand dropped has no name any more.
	a := attrByNum(attrs, tc.att.Num)
	if a == nil || a.IsDropped {
		return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, tc.att.Name, rel.Name)
	}
	// ATExecAlterColumnType (tablecmds.c:15431): twice is refused if an earlier subcommand has changed the type or its modifier
	// from what the table had; a change to the type that the column has is none, and gives way to this one.
	if !rel.IsPartition {
		for i, c := range st.changes {
			if c.att.Num != a.Num {
				continue
			}
			if a.TypeID != c.att.TypeID || a.TypMod != c.att.TypMod {
				return pgerr.New(pgerr.FeatureNotSupported, `cannot alter type of column "%s" twice`, a.Name)
			}
			st.changes = slices.Delete(st.changes, i, i+1)
			break
		}
	}
	oldType, err := x.Tx.Type(ctx, a.TypeID)
	if err != nil {
		return err
	}
	if oldType == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", a.TypeID)
	}
	rule, err := newExprRule(ctx, x, oldType, tc)
	if err != nil {
		return err
	}

	// The default must have a cast to the new type, which is checked before the column changes
	// (tablecmds.c:15459).
	var newDef analyze.Expr
	var oldDef *catalog.AttrDef
	if a.HasDef {
		if oldDef, err = x.Tx.AttrDef(ctx, rel.OID, a.Num); err != nil {
			return err
		}
		if oldDef == nil {
			return pgerr.New(pgerr.InternalError, `could not find attrdef tuple for attribute %d of relation %d`, a.Num, rel.OID)
		}
		n, err := analyze.UnmarshalNode(oldDef.Bin)
		if err != nil {
			return err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return pgerr.New(pgerr.InternalError, "adbin of attribute %d of relation %d is a %T", a.Num, rel.OID, n)
		}
		if newDef, err = x.Analyzer().CoerceDefault(ctx, e, tc.typ.OID, tc.typmod, a.Name); err != nil {
			return err
		}
	}

	// What depends on the column (ATExecAlterColumnType, tablecmds.c:15470).
	deps, err := x.Tx.Dependents(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: rel.OID, SubID: int32(a.Num)})
	if err != nil {
		return err
	}
	var indexIDs []uint32
	for _, d := range deps {
		switch d.Obj.ClassID {
		case relationRelationID:
			cl, err := x.Tx.Class(ctx, d.Obj.ObjectID)
			if err != nil {
				return err
			}
			switch {
			case cl != nil && (cl.Kind == 'i' || cl.Kind == 'I'):
				if !slices.Contains(indexIDs, cl.OID) {
					indexIDs = append(indexIDs, cl.OID)
				}
			case cl != nil && cl.Kind == 'S':
			default:
				return pgerr.New(pgerr.InternalError, "unexpected object depending on column: %s", describeOrID(ctx, x, d.Obj))
			}
		case constraintRelationID:
			con, err := x.Tx.Constraint(ctx, d.Obj.ObjectID)
			if err != nil {
				return err
			}
			if con == nil {
				return pgerr.New(pgerr.InternalError, "cache lookup failed for constraint %d", d.Obj.ObjectID)
			}
			switch con.Type {
			case 'c':
				n, err := analyze.UnmarshalNode(con.Bin)
				if err != nil {
					return err
				}
				if e, ok := n.(analyze.Expr); !ok || !rule.allows(e, a.Num) {
					if !ok {
						return notYet("ALTER COLUMN TYPE of a column that a CHECK constraint uses in an expression")
					}
					if !slices.Contains(st.recheck, con.OID) {
						st.recheck = append(st.recheck, con.OID)
					}
				}
			case 'f':
				return notYet("ALTER COLUMN TYPE of a column of a foreign key")
			}
		case rewriteRelationID:
			desc, err := describe(ctx, x, d.Obj)
			if err != nil {
				return err
			}
			pe := pgerr.New(pgerr.FeatureNotSupported, "cannot alter type of a column used by a view or rule")
			pe.Detail = desc + ` depends on column "` + a.Name + `"`
			return pe
		case triggerRelationID:
			desc, err := describe(ctx, x, d.Obj)
			if err != nil {
				return err
			}
			pe := pgerr.New(pgerr.FeatureNotSupported, "cannot alter type of a column used in a trigger definition")
			pe.Detail = desc + ` depends on column "` + a.Name + `"`
			return pe
		case attrDefRelationID:
			// The default is cast below. The expression of a generated column that reads the column is refused
			// (tablecmds.c:15900).
			ad, err := x.Tx.AttrDefByOID(ctx, d.Obj.ObjectID)
			if err != nil {
				return err
			}
			if ad != nil && ad.Num != a.Num {
				gen := attrByNum(attrs, ad.Num)
				if gen == nil {
					return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", ad.Num, rel.OID)
				}
				pe := pgerr.New(pgerr.FeatureNotSupported, "cannot alter type of a column used by a generated column")
				pe.Detail = `Column "` + a.Name + `" is used by generated column "` + gen.Name + `".`
				return pe
			}
		default:
			return pgerr.New(pgerr.InternalError, "unexpected object depending on column: %s", describeOrID(ctx, x, d.Obj))
		}
	}
	idxs, err := x.Tx.IndexesOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	for _, ix := range idxs {
		if slices.Contains(ix.Key, a.Num) && !slices.Contains(indexIDs, ix.IndexRelID) {
			indexIDs = append(indexIDs, ix.IndexRelID)
		}
	}
	var retypes []*indexRetype
	for _, id := range indexIDs {
		r, err := planIndexRetype(ctx, x, rel, id, a, tc, rule)
		if err != nil {
			return err
		}
		if r != nil {
			retypes = append(retypes, r)
			if r.recook && !slices.Contains(st.reindex, id) {
				st.reindex = append(st.reindex, id)
			}
		}
	}

	// The new value of the rows, over the old column. The rows of a partition are those of the root's SQLite table, which the
	// root converts.
	sql := ""
	if !rel.IsPartition {
		sql, err = rewrite.RelExprSQL(ctx, x.Tx.Snapshot, rel, tc.transform)
		if err != nil {
			return err
		}
	}

	upd := *a
	upd.TypeID, upd.TypMod, upd.Len, upd.ByVal, upd.Align, upd.Storage, upd.NDims, upd.Collation =
		tc.typ.OID, tc.typmod, tc.typ.Len, tc.typ.ByVal, tc.typ.Align, tc.typ.Storage, tc.ndims, tc.coll
	if err := x.Tx.UpdateAttribute(ctx, &upd); err != nil {
		return err
	}
	// The dependencies of the column on its type and collation (the others are on it).
	if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND objsubid = ? AND refclassid IN (?, ?)`,
		int64(relationRelationID), int64(rel.OID), int64(a.Num), int64(typeRelationID), int64(collationRelationID)); err != nil {
		return err
	}
	if err := recordColumnDependencies(ctx, x, &upd); err != nil {
		return err
	}
	if oldDef != nil {
		// RemoveAttrDefault and StoreAttrDefault (tablecmds.c:15605).
		if err := performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: attrDefRelationID, ObjectID: oldDef.OID}}, nodes.DROP_RESTRICT); err != nil {
			return err
		}
		if attrs, err = x.Tx.Attributes(ctx, rel.OID); err != nil {
			return err
		}
		if err := insertDefault(ctx, x, rel, attrByNum(attrs, a.Num), newDef); err != nil {
			return err
		}
	}
	for _, r := range retypes {
		if err := retypeIndex(ctx, x, r, a.Num, &upd); err != nil {
			return err
		}
	}
	if rel.IsPartition {
		return nil
	}
	tc.sql, tc.indexes = sql, indexIDs
	st.changes = append(st.changes, tc)
	return nil
}

// describeOrID is the description of an object for an internal error, or its address if it has none.
func describeOrID(ctx context.Context, x *Ctx, obj catalog.ObjectAddress) string {
	if s, err := describe(ctx, x, obj); err == nil {
		return s
	}
	return fmt.Sprintf("object %d/%d", obj.ClassID, obj.ObjectID)
}

// planIndexRetype checks that the index id of the table can follow the column a to the type of tc, and finds the
// operator class of each of its key columns that is a: the default one of the new type, if the old one
// was the default of the old. An expression or the predicate of the index that uses the column must stay
// right over the new type (exprRule), or be analyzed again. Only btree and hash indexes are rebuilt.
func planIndexRetype(ctx context.Context, x *Ctx, rel *catalog.Class, id uint32, a *catalog.Attribute, tc *typeChange, rule exprRule) (*indexRetype, error) {
	ix, err := x.Tx.Index(ctx, id)
	if err != nil {
		return nil, err
	}
	ixrel, err := x.Tx.Class(ctx, id)
	if err != nil {
		return nil, err
	}
	if ix == nil || ixrel == nil || ix.RelID != rel.OID {
		return nil, nil
	}
	amName := ""
	switch ixrel.AM {
	case btreeAM:
		amName = "btree"
	case hashAM:
		amName = "hash"
	default:
		return nil, notYet("ALTER COLUMN TYPE of a column of an index of this access method")
	}
	recook := false
	for _, ex := range []struct {
		node string
		many bool
	}{{ix.Exprs, true}, {ix.Pred, false}} {
		if ex.node == "" {
			continue
		}
		var es []analyze.Expr
		if ex.many {
			if es, err = analyze.UnmarshalExprs(ex.node); err != nil {
				return nil, err
			}
		} else {
			n, err := analyze.UnmarshalNode(ex.node)
			if err != nil {
				return nil, err
			}
			if e, ok := n.(analyze.Expr); ok {
				es = []analyze.Expr{e}
			}
		}
		for _, e := range es {
			if !rule.allows(e, a.Num) {
				recook = true
			}
		}
	}
	r := &indexRetype{ix: ix, rel: ixrel, classes: map[int]uint32{}, recook: recook}
	for i, k := range ix.Key {
		if k != a.Num {
			continue
		}
		if t, ok, err := x.Tx.Codec(ctx, tc.typ.OID); err != nil {
			return nil, err
		} else if !ok || !indexable(t) {
			return nil, pgerr.UnsupportedPlural("indexes on type %s", tc.typ.Name)
		}
		if i >= int(ix.NKeyAtts) {
			continue
		}
		old, err := resolveOpClass(ctx, x, nil, a.TypeID, amName, ixrel.AM)
		if err != nil {
			return nil, err
		}
		if old.oid != ix.Class[i] {
			return nil, notYet("ALTER COLUMN TYPE of a column of an index that has an operator class that is not the default")
		}
		nw, err := resolveOpClass(ctx, x, nil, tc.typ.OID, amName, ixrel.AM)
		if err != nil {
			return nil, err
		}
		r.classes[i] = nw.oid
	}
	return r, nil
}

// retypeIndex gives the index of r the new column, whose number is num and whose row is nw: the type of each of
// its columns that is the column, its collation and operator class, and the dependencies on them.
func retypeIndex(ctx context.Context, x *Ctx, r *indexRetype, num int16, nw *catalog.Attribute) error {
	attrs, err := x.Tx.Attributes(ctx, r.rel.OID)
	if err != nil {
		return err
	}
	nkey := int(r.ix.NKeyAtts)
	ix := *r.ix
	ix.Class, ix.Collation = slices.Clone(r.ix.Class), slices.Clone(r.ix.Collation)
	for i, k := range ix.Key {
		if k != num {
			continue
		}
		ia := attrByNum(attrs, int16(i+1))
		if ia == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", i+1, r.rel.OID)
		}
		u := *ia
		if r.rel.AM == btreeAM {
			u.TypeID, u.TypMod, u.Len, u.NDims, u.ByVal, u.Align, u.Storage = nw.TypeID, nw.TypMod, nw.Len, nw.NDims, nw.ByVal, nw.Align, nw.Storage
		}
		if i < nkey {
			u.Collation = nw.Collation
			ix.Collation[i], ix.Class[i] = nw.Collation, r.classes[i]
		}
		if err := x.Tx.UpdateAttribute(ctx, &u); err != nil {
			return err
		}
	}
	if err := x.Tx.DeleteIndex(ctx, ix.IndexRelID); err != nil {
		return err
	}
	if err := x.Tx.InsertIndex(ctx, &ix); err != nil {
		return err
	}
	return recordIndexOpDeps(ctx, x, &ix)
}

// recordIndexOpDeps records the dependencies of the index ix on its collations and operator classes again, as
// indexCreate records them.
func recordIndexOpDeps(ctx context.Context, x *Ctx, ix *catalog.Index) error {
	if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND refclassid IN (?, ?)`,
		int64(relationRelationID), int64(ix.IndexRelID), int64(opclassRelationID), int64(collationRelationID)); err != nil {
		return err
	}
	var refs []catalog.ObjectAddress
	for _, c := range ix.Collation {
		if c != 0 && c != defaultCollation {
			refs = append(refs, catalog.ObjectAddress{ClassID: collationRelationID, ObjectID: c})
		}
	}
	for _, c := range ix.Class {
		refs = append(refs, catalog.ObjectAddress{ClassID: opclassRelationID, ObjectID: c})
	}
	return x.Tx.RecordDependencies(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: ix.IndexRelID}, catalog.DepNormal, dedupRefs(refs)...)
}

// finishAlterType is ATRewriteTables for the columns that the statement changed (tablecmds.c:5900), after the last
// of them (ATPostAlterTypeCleanup, tablecmds.c:16152): the SQLite indexes of the table that have them are
// dropped, the SQLite table has the new column types, every row is converted by the expressions of the
// columns, and the indexes are made again, which refuses a unique one whose keys the new values repeat.
func finishAlterType(ctx context.Context, x *Ctx, relid uint32, st *alterState) error {
	if len(st.changes) == 0 {
		return nil
	}
	if err := recookExprs(ctx, x, relid, st); err != nil {
		return err
	}
	var indexes []uint32
	for _, c := range st.changes {
		for _, id := range c.indexes {
			if !slices.Contains(indexes, id) {
				indexes = append(indexes, id)
			}
		}
	}
	for _, id := range indexes {
		for _, name := range []string{physIndexName(id), physIndexName(id) + "n", physIndexName(id) + "f"} {
			if _, err := x.Conn.Exec(ctx, `DROP INDEX IF EXISTS `+name); err != nil {
				return err
			}
		}
	}
	if err := installDDL(ctx, x, relid); err != nil {
		return err
	}
	rel, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	if rel == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	tbl := catalog.PhysTable(rel)
	var sets []string
	for _, c := range st.changes {
		sets = append(sets, catalog.PhysColumn(rel, c.att)+" = "+c.sql)
	}
	// The CHECK constraints of the table are not run by the UPDATE: the ones that are not valid are not
	// run by PostgreSQL either, and the valid ones are scanned after it, for their own error.
	if _, err := x.Conn.Exec(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
		return err
	}
	_, err = x.Conn.Exec(ctx, `UPDATE `+tbl+` SET `+strings.Join(sets, ", "))
	// A column that is NOT NULL must have a value in every row (ATRewriteTable, tablecmds.c:6000): SQLite names the one
	// that the new value breaks, and the USING expression has run once for each row.
	var ce *sqlitex.ConstraintError
	if errors.As(err, &ce) && ce.Err.Code == pgerr.NotNullViolation {
		for _, c := range st.changes {
			if strings.HasSuffix(ce.Text, "."+catalog.PhysColumn(rel, c.att)) {
				err = notNullRowError(ctx, x, rel, c.att.Name)
			}
		}
	}
	// The pragma is connection state of the shared writer: a cancelled ctx must not leave it on.
	if _, off := x.Conn.Exec(context.WithoutCancel(ctx), `PRAGMA ignore_check_constraints = OFF`); err == nil {
		err = off
	}
	if err != nil {
		return err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, relid)
	if err != nil {
		return err
	}
	for _, con := range cons {
		if con.Type == 'c' && con.Enforced && con.Validated && slices.ContainsFunc(st.changes, func(c *typeChange) bool { return slices.Contains(con.Key, c.att.Num) }) {
			if err := checkRows(ctx, x, rel, con); err != nil {
				return err
			}
		}
	}
	for _, id := range indexes {
		if err := buildIndex(ctx, x, id); err != nil {
			return err
		}
	}
	st.changes, st.recheck, st.reindex = nil, nil, nil
	return nil
}

// recookText is ATPostAlterTypeParse (tablecmds.c:15999) for one expression: e, over the table as it was, is printed as
// SQL, which cook analyzes over the table as it is. An error has no position, as PostgreSQL gives none in the text
// that it printed.
func recookText(ctx context.Context, x *Ctx, relid uint32, e analyze.Expr, cook func(src string, raw nodes.Node) (analyze.Expr, error)) (analyze.Expr, error) {
	attrs, err := x.Tx.Attributes(ctx, relid)
	if err != nil {
		return nil, err
	}
	text, err := (&Deparser{Cat: x.Tx.Snapshot, Path: x.Path, Env: x.env()}).DeparseExpr(ctx, e, attrs, PrettyFlags(false))
	if err != nil {
		return nil, err
	}
	src := "SELECT " + text
	stmts, err := parser.Parse(src)
	if err != nil {
		return nil, err
	}
	sel, ok := stmts[0].Node.(*nodes.SelectStmt)
	if !ok || sel.TargetList == nil || len(sel.TargetList.Items) != 1 {
		return nil, pgerr.New(pgerr.InternalError, "could not parse the expression %s again", text)
	}
	r, err := cook(src, sel.TargetList.Items[0].(*nodes.ResTarget).Val)
	var pe *pgerr.Error
	if errors.As(err, &pe) {
		pe.Position = 0
	}
	return r, err
}

// recookExprs is the part of ATPostAlterTypeCleanup (tablecmds.c:16152) that rebuilds the CHECK constraints and the
// expressions and predicates of the indexes of the table that the types of the columns left unanswered (st.recheck,
// st.reindex): each is analyzed again over the new types, and the dependencies of the object are recorded again.
// The key column of an index expression whose type changes gets the new type and its default operator class.
func recookExprs(ctx context.Context, x *Ctx, relid uint32, st *alterState) error {
	rel, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	if rel == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	for _, id := range st.recheck {
		con, err := x.Tx.Constraint(ctx, id)
		if err != nil {
			return err
		}
		// The CHECK clone of a partition is over the partition's columns.
		relid, rel := relid, rel
		if con.RelID != relid {
			relid = con.RelID
			if rel, err = x.Tx.Class(ctx, relid); err != nil {
				return err
			}
		}
		n, err := analyze.UnmarshalNode(con.Bin)
		if err != nil {
			return err
		}
		e, err := recookText(ctx, x, relid, n.(analyze.Expr), func(src string, raw nodes.Node) (analyze.Expr, error) {
			return x.Analyzer().CookCheck(ctx, src, raw, rel)
		})
		if err != nil {
			return err
		}
		upd := con.Clone()
		if upd.Bin, err = analyze.MarshalNode(e); err != nil {
			return err
		}
		if err := x.Tx.UpdateConstraint(ctx, upd); err != nil {
			return err
		}
		obj := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: id}
		if _, err := x.Tx.DeleteDependencies(ctx, obj); err != nil {
			return err
		}
		if err := recordOnColumns(ctx, x, obj, relid, upd.Key); err != nil {
			return err
		}
		if err := recordOnSingleRelExpr(ctx, x.Tx, obj, []analyze.Expr{e}, relid, catalog.DepNormal, catalog.DepNormal, false); err != nil {
			return err
		}
	}
	for _, id := range st.reindex {
		ix, err := x.Tx.Index(ctx, id)
		if err != nil {
			return err
		}
		upd := ix.Clone()
		var exprs []analyze.Expr
		opsChanged := false
		if ix.Exprs != "" {
			old, err := analyze.UnmarshalExprs(ix.Exprs)
			if err != nil {
				return err
			}
			pos := 0 // the key column of the next expression
			for _, o := range old {
				for upd.Key[pos] != 0 {
					pos++
				}
				e, err := recookText(ctx, x, relid, o, func(src string, raw nodes.Node) (analyze.Expr, error) {
					return x.Analyzer().CookIndexExpr(ctx, src, raw, rel)
				})
				if err != nil {
					return err
				}
				if err := checkIndexExprImmutable(ctx, x, e, "expression"); err != nil {
					return err
				}
				if analyze.ExprType(e) != analyze.ExprType(o) || analyze.ExprTypMod(e) != analyze.ExprTypMod(o) || analyze.ExprCollation(e) != analyze.ExprCollation(o) {
					if err := retypeIndexExpr(ctx, x, upd, pos, o, e); err != nil {
						return err
					}
					opsChanged = true
				}
				pos++
				exprs = append(exprs, e)
			}
			if upd.Exprs, err = analyze.MarshalExprs(exprs); err != nil {
				return err
			}
		}
		var pred analyze.Expr
		if ix.Pred != "" {
			n, err := analyze.UnmarshalNode(ix.Pred)
			if err != nil {
				return err
			}
			if pred, err = recookText(ctx, x, relid, n.(analyze.Expr), func(src string, raw nodes.Node) (analyze.Expr, error) {
				return x.Analyzer().CookIndexPredicate(ctx, src, raw, rel)
			}); err != nil {
				return err
			}
			if err := checkIndexExprImmutable(ctx, x, pred, "predicate"); err != nil {
				return err
			}
			if upd.Pred, err = analyze.MarshalNode(pred); err != nil {
				return err
			}
		}
		if err := x.Tx.DeleteIndex(ctx, id); err != nil {
			return err
		}
		if err := x.Tx.InsertIndex(ctx, upd); err != nil {
			return err
		}
		if opsChanged {
			if err := recordIndexOpDeps(ctx, x, upd); err != nil {
				return err
			}
		}
		// What indexCreate records for the columns, the expressions and the predicate; the operator classes and
		// collations are recorded above.
		obj := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: id}
		if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND refclassid NOT IN (?, ?)`,
			int64(relationRelationID), int64(id), int64(opclassRelationID), int64(collationRelationID)); err != nil {
			return err
		}
		var refs []catalog.ObjectAddress
		for _, k := range upd.Key {
			if k != 0 {
				refs = append(refs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid, SubID: int32(k)})
			}
		}
		if len(refs) == 0 {
			refs = append(refs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid})
		}
		if err := x.Tx.RecordDependencies(ctx, obj, catalog.DepAuto, dedupRefs(refs)...); err != nil {
			return err
		}
		if err := recordOnSingleRelExpr(ctx, x.Tx, obj, exprs, relid, catalog.DepNormal, catalog.DepAuto, false); err != nil {
			return err
		}
		if pred != nil {
			if err := recordOnSingleRelExpr(ctx, x.Tx, obj, []analyze.Expr{pred}, relid, catalog.DepNormal, catalog.DepAuto, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// retypeIndexExpr gives the key column pos of the index upd, which is the expression old and is now nw, the type,
// collation and default operator class of nw, as DefineIndex has them for the index that ATPostAlterTypeCleanup
// makes again. The index must have the default operator class of the old type, and the new type must be indexable.
func retypeIndexExpr(ctx context.Context, x *Ctx, upd *catalog.Index, pos int, old, nw analyze.Expr) error {
	ixrel, err := x.Tx.Class(ctx, upd.IndexRelID)
	if err != nil {
		return err
	}
	amName := "btree"
	if ixrel.AM == hashAM {
		amName = "hash"
	}
	typ := analyze.ExprType(nw)
	if oldTyp := analyze.ExprType(old); oldTyp != typ {
		if t, ok, err := x.Tx.Codec(ctx, typ); err != nil {
			return err
		} else if !ok || !indexable(t) {
			tn, err := x.Analyzer().FormatType(ctx, typ)
			if err != nil {
				return err
			}
			return pgerr.UnsupportedPlural("indexes on type %s", tn)
		}
		oc, err := resolveOpClass(ctx, x, nil, oldTyp, amName, ixrel.AM)
		if err != nil {
			return err
		}
		if oc.oid != upd.Class[pos] {
			return notYet("ALTER COLUMN TYPE of a column that an index expression uses, if the index has an operator class that is not the default")
		}
		if oc, err = resolveOpClass(ctx, x, nil, typ, amName, ixrel.AM); err != nil {
			return err
		}
		upd.Class[pos] = oc.oid
	}
	coll := analyze.ExprCollation(nw)
	upd.Collation[pos] = coll
	attrs, err := x.Tx.Attributes(ctx, upd.IndexRelID)
	if err != nil {
		return err
	}
	ia := attrByNum(attrs, int16(pos+1))
	if ia == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", pos+1, upd.IndexRelID)
	}
	u := *ia
	u.Collation = coll
	if ixrel.AM == btreeAM {
		t, err := x.Tx.Type(ctx, typ)
		if err != nil {
			return err
		}
		if t == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", typ)
		}
		u.TypeID, u.TypMod, u.Len, u.NDims, u.ByVal, u.Align, u.Storage = typ, analyze.ExprTypMod(nw), t.Len, 0, t.ByVal, t.Align, t.Storage
	}
	return x.Tx.UpdateAttribute(ctx, &u)
}

// checkIndexExprImmutable is CheckMutability and CheckPredicate (indexcmds.c:2122, :2078): what an index has of
// the kind, "expression" or "predicate", may call only immutable functions.
func checkIndexExprImmutable(ctx context.Context, x *Ctx, e analyze.Expr, kind string) error {
	planned, err := x.Analyzer().Planned(ctx, e)
	if err != nil {
		return err
	}
	if analyze.Volatility(planned) != 'i' {
		return pgerr.New(pgerr.InvalidObjectDefinition, "functions in index %s must be marked IMMUTABLE", kind)
	}
	return nil
}
