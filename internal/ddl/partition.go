package ddl

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// partParent is the partitioned table of a CREATE TABLE ... PARTITION OF, with its key and columns.
type partParent struct {
	cl    *catalog.Class
	key   *catalog.PartitionedTable
	attrs []*catalog.Attribute
}

// partitionKeyOf is transformPartitionSpec (tablecmds.c:20476) and ComputePartitionAttrs (tablecmds.c:20520) for
// the key spec of the new table with the columns cols. pqlite takes plain columns, one for a LIST key and up to 32
// for a RANGE one, with the default collation and operator class of their types.
func partitionKeyOf(ctx context.Context, x *Ctx, spec *nodes.PartitionSpec, cols []*column) (*catalog.PartitionedTable, error) {
	switch spec.Strategy {
	case "l", "r":
	default:
		return nil, notYet("PARTITION BY HASH")
	}
	var elems []*nodes.PartitionElem
	if spec.PartParams != nil {
		for _, it := range spec.PartParams.Items {
			elems = append(elems, it.(*nodes.PartitionElem))
		}
	}
	if len(elems) > partitionMaxKeys {
		return nil, pgerr.New(pgerr.TooManyColumns, "cannot partition using more than %d columns", partitionMaxKeys)
	}
	if spec.Strategy == "l" && len(elems) != 1 {
		return nil, pgerr.New(pgerr.InvalidObjectDefinition, `cannot use "list" partition strategy with more than one column`)
	}
	key := &catalog.PartitionedTable{Strat: spec.Strategy[0], NAtts: int16(len(elems))}
	for _, elem := range elems {
		if elem.Expr != nil {
			return nil, notYetPlural("partition key expressions")
		}
		if elem.Collation != nil || elem.Opclass != nil {
			return nil, notYetPlural("collations and operator classes in a partition key")
		}
		i := slices.IndexFunc(cols, func(c *column) bool { return c.name == elem.Name })
		if i < 0 {
			pe := pgerr.New(pgerr.UndefinedColumn, `column "%s" named in partition key does not exist`, elem.Name)
			if slices.ContainsFunc(systemColumns, func(s sysColumn) bool { return s.name == elem.Name }) {
				pe = pgerr.New(pgerr.InvalidObjectDefinition, `cannot use system column "%s" in partition key`, elem.Name)
			}
			pe.Position = x.position(elem.Loc.Start)
			return nil, pe
		}
		c := cols[i]
		if c.gen != nil || c.inherited != nil && c.inherited.Generated != 0 {
			pe := pgerr.New(pgerr.InvalidObjectDefinition, "cannot use generated column in partition key")
			pe.Position = x.position(elem.Loc.Start)
			pe.Detail = `Column "` + c.name + `" is a generated column.`
			return nil, pe
		}
		opc, err := x.Analyzer().DefaultOpClass(ctx, c.typ.OID, btreeAM)
		if err != nil {
			return nil, err
		}
		if opc == nil {
			pe := pgerr.New(pgerr.UndefinedObject, `data type %s has no default operator class for access method "btree"`, c.typ.Name)
			pe.Position = x.position(elem.Loc.Start)
			pe.Hint = "You must specify a btree operator class or define a default btree operator class for the data type."
			return nil, pe
		}
		if spec.Strategy == "r" {
			// The bounds are compared as the operator class orders them (analyze.BoundComparer), for the types that have a key.
			t, ok, err := x.Tx.Codec(ctx, c.typ.OID)
			if err != nil {
				return nil, err
			}
			if ok {
				_, err = analyze.BoundComparer(t)
			}
			if !ok || err != nil {
				return nil, notYet("a RANGE partition key of type " + c.typ.Name)
			}
		}
		key.Attrs = append(key.Attrs, int16(i+1))
		key.Class = append(key.Class, opc.OID)
		key.Collation = append(key.Collation, c.coll)
	}
	return key, nil
}

// partitionMaxKeys is PARTITION_MAX_KEYS (pg_config_manual.h).
const partitionMaxKeys = 32

// openPartitionParent is the part of MergeAttributes (tablecmds.c:2685) and DefineRelation (tablecmds.c:1131) that
// looks at the parent of a partition: it must be a table of the same kind of persistence, and partitioned. pqlite
// takes the partition as it is, with the columns of the parent, which gives 0A000 to anything else.
func openPartitionParent(ctx context.Context, x *Ctx, n *nodes.CreateStmt, rv *nodes.RangeVar) (*partParent, error) {
	if n.TableElts != nil && len(n.TableElts.Items) > 0 {
		return nil, notYetPlural("column definitions in PARTITION OF")
	}
	if n.InhRelations == nil || len(n.InhRelations.Items) != 1 {
		return nil, notYet("table inheritance")
	}
	cl, err := openRelation(ctx, x, n.InhRelations.Items[0].(*nodes.RangeVar))
	if err != nil {
		return nil, err
	}
	if cl.Kind != 'r' && cl.Kind != 'p' {
		return nil, pgerr.New(pgerr.WrongObjectType, `inherited relation "%s" is not a table or foreign table`, cl.Name)
	}
	if rv.Relpersistence == 't' && cl.Persistence != 't' {
		return nil, pgerr.New(pgerr.WrongObjectType, `cannot create a temporary relation as partition of permanent relation "%s"`, cl.Name)
	}
	if rv.Relpersistence != 't' && cl.Persistence == 't' {
		return nil, pgerr.New(pgerr.WrongObjectType, `cannot create a permanent relation as partition of temporary relation "%s"`, cl.Name)
	}
	if cl.Persistence == 't' && cl.Namespace != x.Path.Temp {
		return nil, pgerr.New(pgerr.WrongObjectType, "cannot create as partition of temporary relation of another session")
	}
	if cl.Kind != 'p' {
		return nil, pgerr.New(pgerr.InvalidObjectDefinition, `"%s" is not partitioned`, cl.Name)
	}
	return loadPartParent(ctx, x, cl)
}

// loadPartParent is the key and columns of the partitioned table cl. A table with an identity column is 0A000: its
// partitions would have to inherit it.
func loadPartParent(ctx context.Context, x *Ctx, cl *catalog.Class) (*partParent, error) {
	key, err := x.Tx.PartitionedTable(ctx, cl.OID)
	if err != nil {
		return nil, err
	}
	attrs, err := x.Tx.Attributes(ctx, cl.OID)
	if err != nil {
		return nil, err
	}
	for _, a := range attrs {
		if a.Identity != 0 {
			return nil, notYetPlural("partitions of a table with an identity column")
		}
	}
	return &partParent{cl: cl, key: key, attrs: attrs}, nil
}

// columnsOfParent are the columns of a partition: those of its parent (MergeAttributes, tablecmds.c:2830). A column that
// the parent has dropped stays as a dropped slot, where PostgreSQL leaves it out, so that every table of the tree has the
// numbers of the root: the tree is one SQLite table, which names its columns by number.
func columnsOfParent(ctx context.Context, x *Ctx, p *partParent) ([]*column, error) {
	cols := make([]*column, len(p.attrs))
	for i, a := range p.attrs {
		if a.IsDropped {
			cols[i] = &column{name: a.Name, inherited: a, dropped: true}
			continue
		}
		t, err := x.Tx.Type(ctx, a.TypeID)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", a.TypeID)
		}
		cols[i] = &column{name: a.Name, typ: t, typmod: a.TypMod, ndims: a.NDims, coll: a.Collation, notNull: a.NotNull, inherited: a}
	}
	return cols, nil
}

// transformPartitionBound is transformPartitionBound (parse_utilcmd.c:4296): a DEFAULT, for a LIST parent the
// values of IN, each coerced to the type of the key and made a constant, with the duplicates left out, and for a RANGE
// one the FROM and TO values (transformRangeBound).
func transformPartitionBound(ctx context.Context, x *Ctx, p *partParent, spec *nodes.PartitionBoundSpec) (*analyze.PartitionBoundSpec, error) {
	if spec.IsDefault {
		return &analyze.PartitionBoundSpec{Strategy: p.key.Strat, IsDefault: true, Loc: spec.Loc.Start}, nil
	}
	if p.key.Strat == 'r' {
		return transformRangeBound(ctx, x, p, spec)
	}
	if spec.Strategy != 'l' {
		pe := pgerr.New(pgerr.InvalidTableDefinition, "invalid bound specification for a list partition")
		pe.Position = x.position(spec.Loc.Start)
		return nil, pe
	}
	att := p.attrs[p.key.Attrs[0]-1]
	out := &analyze.PartitionBoundSpec{Strategy: 'l', Loc: spec.Loc.Start}
	if spec.Listdatums == nil {
		return out, nil
	}
	for _, d := range spec.Listdatums.Items {
		c, err := x.Analyzer().CookPartitionBound(ctx, x.SQL, d, att.TypeID, att.TypMod, att.Collation, att.Name)
		if err != nil {
			return nil, err
		}
		out.ListDatums = append(out.ListDatums, c)
	}
	return out, nil
}

// checkNewPartitionBound is check_new_partition_bound (partbounds.c:2896): a second default partition, a value of a
// LIST bound that another partition takes, or a RANGE bound that is empty or overlaps another partition, is 42P17.
func checkNewPartitionBound(ctx context.Context, x *Ctx, name string, p *partParent, bound *analyze.PartitionBoundSpec) error {
	if bound.Strategy == 'r' && !bound.IsDefault {
		return checkNewRangeBound(ctx, x, name, p, bound)
	}
	parts, err := x.Tx.PartitionsOf(ctx, p.cl.OID)
	if err != nil {
		return err
	}
	for _, other := range parts {
		ob, err := analyze.PartitionBound(other)
		if err != nil {
			return err
		}
		if bound.IsDefault {
			if ob.IsDefault {
				pe := pgerr.New(pgerr.InvalidObjectDefinition, `partition "%s" conflicts with existing default partition "%s"`, name, other.Name)
				pe.Position = x.position(bound.Loc)
				return pe
			}
			continue
		}
		for _, v := range bound.ListDatums {
			if slices.ContainsFunc(ob.ListDatums, func(e analyze.Expr) bool { return boundEqual(e.(*analyze.Const), v.(*analyze.Const)) }) {
				pe := pgerr.New(pgerr.InvalidObjectDefinition, `partition "%s" would overlap partition "%s"`, name, other.Name)
				pe.Position = x.position(v.(*analyze.Const).Loc)
				return pe
			}
		}
	}
	return nil
}

// boundEqual says that the bound values a and b, constants of the type of the key, are equal for the btree operator
// class of the type (partition_list_bsearch, partbounds.c:3589): 1.0 and 1.00, 0 and -0, the NaNs, and CHAR(n) values
// that differ in trailing spaces are. Two NULLs are, as a partition takes the one NULL of its key.
func boundEqual(a, b *analyze.Const) bool {
	if a.IsNull || b.IsNull {
		return a.IsNull && b.IsNull
	}
	if t, ok := pgtypes.Lookup(a.Type); ok && a.Type == b.Type {
		switch t.Compare() {
		case pgtypes.Key:
			ka, err1 := t.Key(a.Val)
			kb, err2 := t.Key(b.Val)
			return err1 == nil && err2 == nil && bytes.Equal(ka, kb)
		case pgtypes.NativeRTrim:
			sa, ok1 := a.Val.(string)
			sb, ok2 := b.Val.(string)
			if ok1 && ok2 {
				return strings.TrimRight(sa, " ") == strings.TrimRight(sb, " ")
			}
		}
	}
	if fa, ok := a.Val.(float64); ok {
		if fb, ok := b.Val.(float64); ok {
			return fa == fb || math.IsNaN(fa) && math.IsNaN(fb)
		}
	}
	return analyze.ExprEqual(a, b)
}

// checkDefaultPartitionContents is check_default_partition_contents (partbounds.c:3279): the rows of the default
// partition of p, if it has one, must stay out of the new partition's bound. They are the rows of the table that no
// other partition takes, so that is what the query looks for.
func checkDefaultPartitionContents(ctx context.Context, x *Ctx, p *partParent, bound *analyze.PartitionBoundSpec) error {
	if bound.IsDefault || p.key.DefID == 0 {
		return nil
	}
	def, err := x.Tx.Class(ctx, p.key.DefID)
	if err != nil {
		return err
	}
	newQual, err := analyze.BoundQual(ctx, x.Tx.Snapshot, p.key, bound)
	if err != nil {
		return err
	}
	defQual, err := analyze.PartitionQual(ctx, x.Tx.Snapshot, def)
	if err != nil {
		return err
	}
	sql, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, p.cl, newQual)
	if err != nil {
		return err
	}
	if defQual != nil {
		dsql, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, p.cl, defQual)
		if err != nil {
			return err
		}
		sql = "(" + sql + ") AND (" + dsql + ")"
	}
	if x.Fn != nil {
		saved := x.Conn.Data
		x.Conn.Data = x.Fn
		defer func() { x.Conn.Data = saved }()
	}
	bad, err := rowExists(ctx, x, `SELECT 1 FROM `+catalog.PhysTable(p.cl)+` WHERE `+sql+` LIMIT 1`)
	if err != nil {
		return err
	}
	if bad {
		return pgerr.New(pgerr.CheckViolation, `updated partition constraint for default partition "%s" would be violated by some row`, def.Name)
	}
	return nil
}

// routingCheck is the CHECK of the SQLite table of a tree of partitions that no partition takes a row against: for each
// partitioned table of the tree from the root down, a CASE whose first WHEN that a partition's condition meets gives
// what the partition accepts (1 for a table, the CASE of its own partitions for a partitioned one), and whose ELSE is
// what the default partition accepts, or 0 when there is none. It is never NULL, so the CHECK cannot pass for a row
// that falls through. ok is false for no CHECK, when everything is accepted.
func routingCheck(ctx context.Context, cat *catalog.Snapshot, cl *catalog.Class) (sql string, ok bool, err error) {
	sql, all, err := routingAccept(ctx, cat, cl, cl)
	return sql, !all && err == nil, err
}

// routingAccept is the SQL, over the columns of root, of what the partitioned table cl accepts of a row that meets its
// own condition, and whether that is every row.
func routingAccept(ctx context.Context, cat *catalog.Snapshot, root, cl *catalog.Class) (sql string, all bool, err error) {
	parts, err := cat.PartitionsOf(ctx, cl.OID)
	if err != nil {
		return "", false, err
	}
	var whens []string
	rest, restAll := "0", false
	all = true
	for _, p := range parts {
		acc, accAll := "1", true
		if p.Kind == 'p' {
			if acc, accAll, err = routingAccept(ctx, cat, root, p); err != nil {
				return "", false, err
			}
		}
		spec, err := analyze.PartitionBound(p)
		if err != nil {
			return "", false, err
		}
		if spec.IsDefault {
			rest, restAll = acc, accAll
			continue
		}
		q, err := analyze.PartitionLocalQual(ctx, cat, p)
		if err != nil {
			return "", false, err
		}
		cond, err := rewrite.RelExprSQL(ctx, cat, root, q)
		if err != nil {
			return "", false, err
		}
		whens = append(whens, " WHEN "+cond+" THEN "+acc)
		all = all && accAll
	}
	if len(whens) == 0 {
		return rest, restAll, nil
	}
	return "CASE" + strings.Join(whens, "") + " ELSE " + rest + " END", all && restAll, nil
}

// createPartition is what CREATE TABLE ... PARTITION OF does once the row, the columns and the dependencies of the
// partition cl are written: it takes the defaults, generation expressions and CHECK and NOT NULL constraints of the
// parent, with the names the parent gives them (MergeAttributes, tablecmds.c:2690, and MergeCheckConstraint), makes the
// partition depend on the parent (StoreCatalogInheritance, tablecmds.c:3534; the dependency is automatic), notes the
// partition in the parent and in its key, and has SQLite check the rows of the parent's table against the bounds again.
// A partition has no SQLite table: its rows are in that of the root.
func createPartition(ctx context.Context, x *Ctx, cl *catalog.Class, p *partParent, bound *analyze.PartitionBoundSpec, atts []*catalog.Attribute) error {
	defs, err := x.Tx.AttrDefs(ctx, p.cl.OID)
	if err != nil {
		return err
	}
	for _, d := range defs {
		n, err := analyze.UnmarshalNode(d.Bin)
		if err != nil {
			return err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return pgerr.New(pgerr.InternalError, "adbin of attribute %d of relation %d is a %T", d.Num, p.cl.OID, n)
		}
		if err := insertDefault(ctx, x, cl, atts[d.Num-1], e); err != nil {
			return err
		}
	}
	cons, err := x.Tx.ConstraintsOf(ctx, p.cl.OID)
	if err != nil {
		return err
	}
	checks := 0
	for _, c := range cons {
		if (c.Type != 'c' && c.Type != 'n') || c.NoInherit {
			continue
		}
		oid, err := x.Tx.NewOID(ctx)
		if err != nil {
			return err
		}
		clone := c.Clone()
		clone.OID, clone.RelID, clone.IsLocal, clone.InhCount = oid, cl.OID, false, 1
		if err := x.Tx.InsertConstraint(ctx, clone); err != nil {
			return err
		}
		obj := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: oid}
		if err := recordOnColumns(ctx, x, obj, cl.OID, clone.Key); err != nil {
			return err
		}
		if c.Type == 'n' {
			continue
		}
		checks++
		n, err := analyze.UnmarshalNode(c.Bin)
		if err != nil {
			return err
		}
		e, ok := n.(analyze.Expr)
		if !ok {
			return pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", c.OID, n)
		}
		if err := recordOnSingleRelExpr(ctx, x.Tx, obj, []analyze.Expr{e}, cl.OID, catalog.DepNormal, catalog.DepNormal, false); err != nil {
			return err
		}
	}
	if checks > 0 {
		done := *cl
		done.Checks = int16(checks)
		if err := x.Tx.UpdateClass(ctx, &done); err != nil {
			return err
		}
	}
	if err := x.Tx.RecordDependencies(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}, catalog.DepAuto,
		catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: p.cl.OID}); err != nil {
		return err
	}
	parent := *p.cl
	parent.HasSubclass = true
	if err := x.Tx.UpdateClass(ctx, &parent); err != nil {
		return err
	}
	if bound.IsDefault {
		if err := x.Tx.UpdatePartDefault(ctx, p.cl.OID, cl.OID); err != nil {
			return err
		}
	}
	return installDDL(ctx, x, p.cl.OID)
}

// storePartitionKey is StorePartitionKey (heap.c:3777) for the table cl: the pg_partitioned_table row of key and its
// dependencies. A table that is not partitioned has no key.
func storePartitionKey(ctx context.Context, x *Ctx, cl *catalog.Class, key *catalog.PartitionedTable) error {
	if key == nil {
		return nil
	}
	key.RelID = cl.OID
	if err := x.Tx.InsertPartitionedTable(ctx, key); err != nil {
		return err
	}
	return storePartitionKeyDeps(ctx, x, cl, key)
}

// storePartitionKeyDeps is the dependencies that StorePartitionKey (heap.c:4291) records for the key pt of the
// partitioned table cl: the table on the operator class of the key, and on its collation unless that is the default,
// and each key column on the table, as internal.
func storePartitionKeyDeps(ctx context.Context, x *Ctx, cl *catalog.Class, pt *catalog.PartitionedTable) error {
	self := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}
	var refs []catalog.ObjectAddress
	add := func(ref catalog.ObjectAddress) {
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	for i := range pt.Attrs {
		add(catalog.ObjectAddress{ClassID: opclassRelationID, ObjectID: pt.Class[i]})
		if pt.Collation[i] != defaultCollation {
			add(catalog.ObjectAddress{ClassID: collationRelationID, ObjectID: pt.Collation[i]})
		}
	}
	if err := x.Tx.RecordDependencies(ctx, self, catalog.DepNormal, refs...); err != nil {
		return err
	}
	for _, num := range pt.Attrs {
		col := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID, SubID: int32(num)}
		if err := x.Tx.RecordDependencies(ctx, col, catalog.DepInternal, self); err != nil {
			return err
		}
	}
	return nil
}

// indexedColumn is a key column of a unique index, as the check that it holds a partition key needs it.
type indexedColumn struct {
	att            int16
	coll           uint32
	family, intype uint32 // of its operator class
}

// checkPartitionKeyInIndex is the check of DefineIndex (indexcmds.c:1019) that a unique index, primary key or
// unique constraint of a partitioned table has every column of the partition key among its key columns, with the
// collation and equality of the key; otherwise two rows that the index should keep apart could be in different
// partitions. The partitioned tables below rel get the index too, so their keys are checked as well, and the error
// names the table whose key it is.
func checkPartitionKeyInIndex(ctx context.Context, x *Ctx, rel *catalog.Class, d *indexDef, cols []*indexCol) error {
	have := make([]indexedColumn, 0, len(d.params))
	for _, c := range cols[:len(d.params)] {
		have = append(have, indexedColumn{c.att, c.coll, c.class.family, c.class.intype})
	}
	tables, err := partitionedInOrder(ctx, x, rel)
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
		if err := checkKeyInIndex(ctx, x, t.Name, key, func(num int16) string { return attrByNum(attrs, num).Name }, d.primary, have); err != nil {
			return err
		}
	}
	return nil
}

// partitionedInOrder is rel, if it is partitioned, and the partitioned tables below it as DefineIndex meets them: each
// before the partitions below it, and the partitions of each in the order of the partition descriptor.
func partitionedInOrder(ctx context.Context, x *Ctx, rel *catalog.Class) ([]*catalog.Class, error) {
	if rel.Kind != 'p' {
		return nil, nil
	}
	out := []*catalog.Class{rel}
	parts, err := orderedPartitions(ctx, x, rel)
	if err != nil {
		return nil, err
	}
	for _, p := range parts {
		sub, err := partitionedInOrder(ctx, x, p)
		if err != nil {
			return nil, err
		}
		out = append(out, sub...)
	}
	return out, nil
}

// orderedPartitions is the partitions of the partitioned table rel in the order of its partition descriptor
// (create_list_bounds and create_range_bounds, partbounds.c): by the smallest value that a LIST partition takes, the one
// that takes only NULL after them, or by the lower bound of a RANGE partition, and the DEFAULT partition last.
func orderedPartitions(ctx context.Context, x *Ctx, rel *catalog.Class) ([]*catalog.Class, error) {
	parts, err := x.Tx.PartitionsOf(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	parts = slices.Clone(parts)
	key, err := x.Tx.PartitionedTable(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	attrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	cmps := make([]func(a, b *analyze.Const) (int, error), len(key.Attrs))
	for i, num := range key.Attrs {
		t, ok, err := x.Tx.Codec(ctx, attrByNum(attrs, num).TypeID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "no comparison for the type of the partition key of relation %d", rel.OID)
		}
		if cmps[i], err = analyze.BoundComparer(t); err != nil {
			return nil, err
		}
	}
	specs := make(map[uint32]*analyze.PartitionBoundSpec, len(parts))
	for _, p := range parts {
		if specs[p.OID], err = analyze.PartitionBound(p); err != nil {
			return nil, err
		}
	}
	// smallest is the least value of a LIST partition, nil for one that takes only NULL.
	smallest := func(s *analyze.PartitionBoundSpec) (min *analyze.Const, err error) {
		for _, d := range s.ListDatums {
			c, ok := d.(*analyze.Const)
			if !ok || c.IsNull {
				continue
			}
			if min == nil {
				min = c
			} else if cmp, e := cmps[0](c, min); e != nil {
				return nil, e
			} else if cmp < 0 {
				min = c
			}
		}
		return min, nil
	}
	var sortErr error
	slices.SortStableFunc(parts, func(a, b *catalog.Class) int {
		sa, sb := specs[a.OID], specs[b.OID]
		switch {
		case sa.IsDefault || sb.IsDefault:
			return cmpBool(sa.IsDefault, sb.IsDefault)
		case key.Strat == 'r':
			c, err := rangeCmp(cmps, &rangeBound{datums: sa.LowerDatums, lower: true}, &rangeBound{datums: sb.LowerDatums, lower: true})
			if err != nil {
				sortErr = err
			}
			return c
		}
		ma, err := smallest(sa)
		if err != nil {
			sortErr = err
		}
		mb, err := smallest(sb)
		if err != nil {
			sortErr = err
		}
		switch {
		case ma == nil || mb == nil:
			return cmpBool(ma == nil, mb == nil)
		}
		c, err := cmps[0](ma, mb)
		if err != nil {
			sortErr = err
		}
		return c
	})
	return parts, sortErr
}

// cmpBool orders false before true.
func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// checkKeyInIndex is the check of one partitioned table, name, whose key is key and whose columns have the names that
// colName gives, against the key columns have of a primary key or unique index.
func checkKeyInIndex(ctx context.Context, x *Ctx, name string, key *catalog.PartitionedTable, colName func(int16) string, primary bool, have []indexedColumn) error {
	for i, num := range key.Attrs {
		kc, err := opclassByOID(ctx, x, key.Class[i])
		if err != nil {
			return err
		}
		found := slices.ContainsFunc(have, func(c indexedColumn) bool {
			return c.att == num && c.coll == key.Collation[i] && c.family == kc.family && c.intype == kc.intype
		})
		if found {
			continue
		}
		what := "UNIQUE"
		if primary {
			what = "PRIMARY KEY"
		}
		pe := pgerr.New(pgerr.FeatureNotSupported, "unique constraint on partitioned table must include all partitioning columns")
		pe.Detail = fmt.Sprintf(`%s constraint on table "%s" lacks column "%s" which is part of the partition key.`, what, name, colName(num))
		return pe
	}
	return nil
}

// checkNewKeyInIndexes is the same check for the partitioned table name that CREATE TABLE ... PARTITION OF makes, whose
// key is key and whose columns are cols, against each unique index of the tree of parent: DefineRelation gives the new table
// the indexes of its parent, and DefineIndex refuses them for a key that they lack a column of.
func checkNewKeyInIndexes(ctx context.Context, x *Ctx, name string, key *catalog.PartitionedTable, cols []*column, parent *catalog.Class) error {
	idxs, err := x.Tx.IndexesOf(ctx, parent.TreeRoot())
	if err != nil {
		return err
	}
	for _, ix := range idxs {
		if !ix.Unique {
			continue
		}
		var have []indexedColumn
		for i := 0; i < int(ix.NKeyAtts); i++ {
			kc, err := opclassByOID(ctx, x, ix.Class[i])
			if err != nil {
				return err
			}
			have = append(have, indexedColumn{ix.Key[i], ix.Collation[i], kc.family, kc.intype})
		}
		if err := checkKeyInIndex(ctx, x, name, key, func(num int16) string { return cols[num-1].name }, ix.Primary, have); err != nil {
			return err
		}
	}
	return nil
}

// keyedRelation is the relation whose foreign keys relid has: a partition has those of its root, which
// PostgreSQL copies to it and pqlite keeps on the root only (D8).
func keyedRelation(ctx context.Context, x *Ctx, relid uint32) (uint32, error) {
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return 0, err
	}
	if cl != nil {
		return cl.TreeRoot(), nil
	}
	return relid, nil
}

// dropGoes reports whether the relation relid is among the objects that a DROP deletes.
func dropGoes(targets []target, relid uint32) bool {
	return slices.ContainsFunc(targets, func(t target) bool {
		return t.obj.ClassID == relationRelationID && t.obj.ObjectID == relid && t.obj.SubID == 0
	})
}

// dropPartition is the part of heap_drop_with_catalog that comes before the catalog rows of a partition go. The
// partition has no SQLite table of its own; its rows are in the root's, and stay there if the root goes too.
// Otherwise the rows that the bound takes are deleted, and the foreign keys of other tables to the root are
// refused (D7), as they have rows of the partition to restrict.
func dropPartition(ctx context.Context, x *Ctx, cl *catalog.Class, targets []target) error {
	if dropGoes(targets, cl.TreeRoot()) {
		return nil
	}
	fks, err := x.Tx.AllReferencingFKs(ctx, cl.TreeRoot())
	if err != nil {
		return err
	}
	for _, c := range fks {
		if !slices.ContainsFunc(targets, func(t target) bool { return t.obj.ClassID == constraintRelationID && t.obj.ObjectID == c.OID }) {
			return notYet("DROP of a partition of a table that a foreign key references")
		}
	}
	return deleteTableRows(ctx, x, cl)
}

// detachDropped removes the pg_inherits row of the dropped partition cl, and the root's partdefid if it was the
// default partition. The root's SQLite table is written again, as its routing CHECK takes the partitions that are
// left (routingCheck). It all stays as it is if the parent goes too.
func detachDropped(ctx context.Context, x *Ctx, cl *catalog.Class, targets []target) error {
	if err := x.Tx.DeleteInherits(ctx, cl.OID); err != nil {
		return err
	}
	if dropGoes(targets, cl.Parent) {
		return nil
	}
	pt, err := x.Tx.PartitionedTable(ctx, cl.Parent)
	if err != nil {
		return err
	}
	if pt != nil && pt.DefID == cl.OID {
		if err := x.Tx.UpdatePartDefault(ctx, cl.Parent, 0); err != nil {
			return err
		}
	}
	return installDDL(ctx, x, cl.Parent) // of the root of its tree
}
