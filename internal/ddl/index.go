package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The OIDs of the index access methods of pg_am.
const (
	btreeAM  = 403
	hashAM   = 405
	gistAM   = 783
	ginAM    = 2742
	brinAM   = 3580
	spgistAM = 4000
)

const (
	maxIndexKeys     = 32 // INDEX_MAX_KEYS
	indoptDesc       = 1  // INDOPTION_DESC
	indoptNullsFirst = 2  // INDOPTION_NULLS_FIRST
)

// indexAM is what an index access method can do, as its handler sets amcanunique, amcaninclude,
// amcanmulticol, amcanorder and amkeytype. Only btree and hash have a SQLite index (PhysIndexDDL); the
// others have catalog rows alone.
type indexAM struct {
	unique, include, multicol, order bool
	keyType                          uint32
}

var indexAMs = map[uint32]indexAM{
	btreeAM:  {unique: true, include: true, multicol: true, order: true},
	hashAM:   {keyType: pgoid.INT4OID},
	gistAM:   {include: true, multicol: true},
	ginAM:    {multicol: true},
	spgistAM: {include: true},
	brinAM:   {multicol: true},
}

// indexDef is an index as transformIndexStmt (parse_utilcmd.c:3068) and transformIndexConstraint
// (parse_utilcmd.c:2352) leave it for DefineIndex: the key columns and the INCLUDE columns, the
// cooked expression of each key column that has one, and the cooked predicate.
type indexDef struct {
	name, am, tablespace string // name is empty if DefineIndex chooses it
	comment              string // the comment of the index, which LIKE ... INCLUDING COMMENTS copies; empty for none
	params, includes     []*nodes.IndexElem
	exprs                []analyze.Expr // the cooked expression of each of params, nil for a column
	pred                 analyze.Expr
	storageParams        bool // there is a WITH clause, which pqlite refuses

	unique, nullsNotDistinct, primary, isconstraint bool
	deferrable, initdeferred, ifNotExists           bool
	concurrent, only                                bool // CONCURRENTLY, and ON ONLY for a table that has partitions
}

// opclassRow is what pqlite needs of a pg_opclass row.
type opclassRow struct{ oid, family, intype, keytype uint32 }

// indexCol is a column of the index as ComputeIndexAttrs (indexcmds.c:1819) leaves it.
type indexCol struct {
	att    int16        // the column of the table, 0 for an expression
	expr   analyze.Expr // the expression, nil for a column
	typ    uint32       // the type of the column or the expression, before the key type of the index
	coll   uint32       // indcollation, for a key column
	class  *opclassRow  // for a key column
	option int16        // indoption, for a key column
	attr   *catalog.Attribute
}

// rawRows runs a query on the writer connection, which sees what the transaction has written, and
// returns every row of ncols columns.
func rawRows(ctx context.Context, x *Ctx, ncols int, sql string, args ...driver.Value) ([][]driver.Value, error) {
	r, err := x.Conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var rows [][]driver.Value
	for {
		dest := make([]driver.Value, ncols)
		if err := r.Next(dest); err != nil {
			if err == io.EOF {
				return rows, nil
			}
			return nil, err
		}
		rows = append(rows, dest)
	}
}

// oidOf is an OID column of a raw row.
func oidOf(v driver.Value) uint32 {
	n, _ := v.(int64)
	return uint32(n)
}

// indexElems returns copies of the IndexElems of a list, which transformIndexStmt may then fill in.
func indexElems(l *nodes.List) []*nodes.IndexElem {
	if l == nil {
		return nil
	}
	out := make([]*nodes.IndexElem, len(l.Items))
	for i, it := range l.Items {
		el := *it.(*nodes.IndexElem)
		out[i] = &el
	}
	return out
}

// createIndex is the IndexStmt case of ProcessUtilitySlow (utility.c:1710): the table is looked up and
// checked as RangeVarCallbackOwnsRelation (indexcmds.c:2927) does, the predicate and the expressions
// are analyzed (transformIndexStmt), and DefineIndex does the rest. CONCURRENTLY is the same build, as
// pqlite has one writer and no other session that it would lock out.
func createIndex(ctx context.Context, x *Ctx, st *nodes.IndexStmt) error {
	if st.Concurrent {
		if err := preventInTransactionBlock(x, "CREATE INDEX CONCURRENTLY"); err != nil {
			return err
		}
	}
	rel, err := indexRelation(ctx, x, st.Relation)
	if err != nil {
		return err
	}
	d := &indexDef{name: st.Idxname, am: st.AccessMethod, tablespace: st.TableSpace, params: indexElems(st.IndexParams), includes: indexElems(st.IndexIncludingParams),
		storageParams: st.Options != nil, unique: st.Unique, nullsNotDistinct: st.Nulls_not_distinct, ifNotExists: st.IfNotExists,
		concurrent: st.Concurrent, only: !st.Relation.Inh}
	if st.WhereClause != nil {
		if d.pred, err = x.Analyzer().CookIndexPredicate(ctx, x.SQL, st.WhereClause, rel); err != nil {
			return err
		}
	}
	d.exprs = make([]analyze.Expr, len(d.params))
	for i, el := range d.params {
		if el.Expr == nil {
			continue
		}
		if el.Indexcolname == "" {
			el.Indexcolname = x.Analyzer().FigureIndexColname(el.Expr)
		}
		if d.exprs[i], err = x.Analyzer().CookIndexExpr(ctx, x.SQL, el.Expr, rel); err != nil {
			return err
		}
	}
	return defineIndex(ctx, x, rel, d)
}

// openRelation is the lookup of table_openrv (relation.c:1300): the relation that rv names, on the
// search path or in its schema, which must exist.
func openRelation(ctx context.Context, x *Ctx, rv *nodes.RangeVar) (*catalog.Class, error) {
	if rv.Catalogname != "" && rv.Catalogname != x.Analyzer().Database {
		return nil, pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: "%s.%s.%s"`, rv.Catalogname, rv.Schemaname, rv.Relname)
	}
	relid, err := x.Tx.RelationID(ctx, x.Path, rv.Schemaname, rv.Relname)
	if err != nil {
		return nil, err
	}
	if relid == 0 {
		name := rv.Relname
		if rv.Schemaname != "" {
			name = rv.Schemaname + "." + name
		}
		return nil, pgerr.New(pgerr.UndefinedTable, `relation "%s" does not exist`, name)
	}
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	return cl, nil
}

// isSystemClass is IsSystemClass (catalog.c:86): a catalog relation, whose OID is below
// FirstUnpinnedObjectId (what IsPinned tests for a relation), or a relation of the toast schema.
func isSystemClass(cl *catalog.Class) bool {
	return catalog.IsPinned(relationRelationID, cl.OID) || cl.Namespace == pgToastNSP
}

// indexRelation is RangeVarGetRelidExtended (namespace.c:441) with RangeVarCallbackOwnsRelation
// (indexcmds.c:2927) as its callback: the relation that rv names, which must not be a system catalog.
// The owner check is not made: every role of pqlite owns everything.
func indexRelation(ctx context.Context, x *Ctx, rv *nodes.RangeVar) (*catalog.Class, error) {
	cl, err := openRelation(ctx, x, rv)
	if err != nil {
		return nil, err
	}
	if isSystemClass(cl) {
		return nil, pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, rv.Relname)
	}
	return cl, nil
}

// relkindNouns is errdetail_relkind_not_supported (pg_class.c:...): what the kinds of relation that
// pqlite can have are called in the DETAIL of an operation that they do not support.
var relkindNouns = map[byte]string{'r': "tables", 'i': "indexes", 'S': "sequences", 'v': "views", 'c': "composite types", 'f': "foreign tables",
	't': "TOAST tables", 'I': "partitioned indexes", 'm': "materialized views", 'p': "partitioned tables"}

// defineIndex is DefineIndex (indexcmds.c:545) for an index of a plain table, or of a partitioned table, which has
// one index of its own on the SQLite table of the tree, or of a partition, which has none (D7, D8): a table that
// has inheritance children is not supported.
func defineIndex(ctx context.Context, x *Ctx, rel *catalog.Class, d *indexDef) error {
	nkey := len(d.params)
	elems := slices.Concat(d.params, d.includes)
	if nkey == 0 {
		return pgerr.New(pgerr.InvalidObjectDefinition, "must specify at least one column")
	}
	if len(elems) > maxIndexKeys {
		return pgerr.New(pgerr.TooManyColumns, "cannot use more than %d columns in an index", maxIndexKeys)
	}
	partitioned := rel.Kind == 'p'
	if rel.Kind != 'r' && !partitioned {
		noun, ok := relkindNouns[rel.Kind]
		if !ok {
			return pgerr.New(pgerr.InternalError, "cannot create an index on a relation of kind %c yet", rel.Kind)
		}
		pe := pgerr.New(pgerr.WrongObjectType, `cannot create index on relation "%s"`, rel.Name)
		pe.Detail = "This operation is not supported for " + noun + "."
		return pe
	}
	if partitioned && d.concurrent {
		return pgerr.New(pgerr.FeatureNotSupported, `cannot create index on partitioned table "%s" concurrently`, rel.Name)
	}
	if rel.Persistence == 't' && rel.Namespace != x.Path.Temp {
		return pgerr.New(pgerr.FeatureNotSupported, "cannot create indexes on temporary tables of other sessions")
	}
	if partitioned && d.only {
		return notYetPlural("indexes ON ONLY a partitioned table")
	}
	if rel.IsPartition && d.unique {
		return notYetPlural("unique indexes and constraints on a partition")
	}
	tablespace, err := tablespaceOID(ctx, x, d.tablespace)
	if err != nil {
		return err
	}
	colnames := chooseIndexColumnNames(elems)
	name := d.name
	if name == "" {
		if name, err = chooseIndexName(ctx, x, rel.Name, rel.Namespace, colnames, d.primary, d.isconstraint); err != nil {
			return err
		}
	}

	amOID, amName, err := indexAMByName(ctx, x, d.am)
	if err != nil {
		return err
	}
	am, ok := indexAMs[amOID]
	if !ok {
		return pgerr.Unsupported(`access method "%s"`, amName)
	}
	switch {
	case d.unique && !am.unique:
		return pgerr.New(pgerr.FeatureNotSupported, `access method "%s" does not support unique indexes`, amName)
	case len(d.includes) > 0 && !am.include:
		return pgerr.New(pgerr.FeatureNotSupported, `access method "%s" does not support included columns`, amName)
	case nkey > 1 && !am.multicol:
		return pgerr.New(pgerr.FeatureNotSupported, `access method "%s" does not support multicolumn indexes`, amName)
	}
	// CheckPredicate (indexcmds.c:2078).
	if d.pred != nil {
		planned, err := x.Analyzer().Planned(ctx, d.pred)
		if err != nil {
			return err
		}
		if analyze.Volatility(planned) != 'i' {
			return pgerr.New(pgerr.InvalidObjectDefinition, "functions in index predicate must be marked IMMUTABLE")
		}
	}
	if d.storageParams {
		return notYetPlural("index storage parameters")
	}

	cols, err := computeIndexAttrs(ctx, x, rel, d, am, amName, amOID, colnames)
	if err != nil {
		return err
	}
	if d.primary {
		if err := checkPrimaryKey(ctx, x, rel, d, cols); err != nil {
			return err
		}
	}
	if partitioned && d.unique {
		if err := checkPartitionKeyInIndex(ctx, x, rel, d, cols); err != nil {
			return err
		}
	}
	// System columns, also in an expression or the predicate; tableoid is allowed in those.
	for _, c := range cols {
		if c.att < 0 {
			return pgerr.New(pgerr.FeatureNotSupported, "index creation on system columns is not supported")
		}
	}
	var system bool
	check := func(e analyze.Expr) {
		analyze.Walk(e, func(n analyze.Expr) bool {
			if v, ok := n.(*analyze.Var); ok && v.Att < 0 && v.Att != int16(-len(systemColumns)) {
				system = true
			}
			return true
		})
	}
	for _, c := range cols {
		if c.expr != nil {
			check(c.expr)
		}
	}
	if d.pred != nil {
		check(d.pred)
	}
	if system {
		return pgerr.New(pgerr.FeatureNotSupported, "index creation on system columns is not supported")
	}
	// A key that SQLite cannot compare as PostgreSQL does is no key of an index that SQLite keeps.
	if amOID == btreeAM || amOID == hashAM {
		for _, c := range cols[:nkey] {
			if t, ok, err := x.Tx.Codec(ctx, c.typ); err != nil {
				return err
			} else if !ok || !indexable(t) {
				tn, err := x.Analyzer().FormatType(ctx, c.typ)
				if err != nil {
					return err
				}
				return pgerr.UnsupportedPlural("indexes on type %s", tn)
			}
		}
	}
	return indexCreate(ctx, x, rel, d, name, amOID, tablespace, cols)
}

// indexAMByName is the access method lookup of DefineIndex (indexcmds.c:837): the OID and the name,
// the name of gist for rtree, which is no longer there.
func indexAMByName(ctx context.Context, x *Ctx, name string) (uint32, string, error) {
	if name == "" {
		name = "btree"
	}
	rows, err := rawRows(ctx, x, 2, `SELECT oid, amtype FROM pg_am WHERE amname = ?`, name)
	if err != nil {
		return 0, "", err
	}
	if len(rows) == 0 && name == "rtree" {
		x.notice(pgerr.SuccessfulCompletion, `substituting access method "gist" for obsolete method "rtree"`)
		name = "gist"
		if rows, err = rawRows(ctx, x, 2, `SELECT oid, amtype FROM pg_am WHERE amname = ?`, name); err != nil {
			return 0, "", err
		}
	}
	if len(rows) == 0 {
		return 0, "", pgerr.New(pgerr.UndefinedObject, `access method "%s" does not exist`, name)
	}
	if rows[0][1] != "i" {
		return 0, "", pgerr.New(pgerr.WrongObjectType, `access method "%s" is not of type %s`, name, "INDEX")
	}
	return oidOf(rows[0][0]), name, nil
}

// indexColumn is the column of the table that an index element names: a column that is not dropped, or
// a system column.
func indexColumn(attrs []*catalog.Attribute, name string) *catalog.Attribute {
	for _, a := range attrs {
		if !a.IsDropped && a.Name == name {
			return a
		}
	}
	for i, s := range systemColumns {
		if s.name == name {
			return systemAttribute(i)
		}
	}
	return nil
}

// systemAttribute is the pg_attribute row of the i-th system column, which a table has no row for
// in the list of its columns.
func systemAttribute(i int) *catalog.Attribute {
	s := systemColumns[i]
	return &catalog.Attribute{Name: s.name, TypeID: s.typ, Len: s.len, Num: int16(-1 - i), TypMod: -1, ByVal: s.byVal, Align: s.align, Storage: 'p'}
}

// computeIndexAttrs is ComputeIndexAttrs (indexcmds.c:1819): for each column of the index, the column
// or expression, its collation and operator class, its options, and the pg_attribute row that
// ConstructTupleDescriptor (index.c:283) makes of it.
func computeIndexAttrs(ctx context.Context, x *Ctx, rel *catalog.Class, d *indexDef, am indexAM, amName string, amOID uint32, colnames []string) ([]*indexCol, error) {
	attrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	nkey := len(d.params)
	var cols []*indexCol
	for i, el := range slices.Concat(d.params, d.includes) {
		key := i < nkey
		c := &indexCol{}
		var heap *catalog.Attribute // the column of the table that this one is, if it is one
		var typmod int32
		var coll uint32
		if el.Name != "" {
			if heap = indexColumn(attrs, el.Name); heap == nil {
				if d.isconstraint {
					return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" named in key does not exist`, el.Name)
				}
				return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" does not exist`, el.Name)
			}
			c.att, c.typ, typmod, coll = heap.Num, heap.TypeID, heap.TypMod, heap.Collation
		} else {
			if !key {
				return nil, pgerr.New(pgerr.FeatureNotSupported, "expressions are not supported in included columns")
			}
			e := d.exprs[i]
			c.typ, typmod, coll = analyze.ExprType(e), analyze.ExprTypMod(e), analyze.ExprCollation(e)
			for {
				ce, ok := e.(*analyze.CollateExpr)
				if !ok {
					break
				}
				e = ce.Arg
			}
			if v, ok := e.(*analyze.Var); ok && v.Att != 0 && v.LevelsUp == 0 {
				c.att = v.Att
				if v.Att < 0 {
					heap = systemAttribute(int(-v.Att - 1))
				} else if heap = attrByNum(attrs, v.Att); heap == nil {
					return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", v.Att, rel.OID)
				}
			} else {
				// CheckMutability (indexcmds.c:2122).
				planned, err := x.Analyzer().Planned(ctx, e)
				if err != nil {
					return nil, err
				}
				if analyze.Volatility(planned) != 'i' {
					return nil, pgerr.New(pgerr.InvalidObjectDefinition, "functions in index expression must be marked IMMUTABLE")
				}
				// The deparser prints the key of a unique violation (R7); a unique index over an expression that it
				// cannot print is refused.
				if d.unique {
					if _, err := (&Deparser{Cat: x.Tx.Snapshot, Env: x.env()}).DeparseExpr(ctx, e, attrs, PrettyFlags(true)); err != nil {
						return nil, err
					}
				}
				c.expr = e
			}
		}

		explicit := el.Collation.Len() > 0
		if explicit {
			if !key {
				return nil, pgerr.New(pgerr.InvalidObjectDefinition, "including column does not support a collation")
			}
			if coll, err = x.Analyzer().LookupCollation(ctx, x.SQL, el.Collation, -1); err != nil {
				return nil, err
			}
		}
		t, err := x.Tx.Type(ctx, c.typ)
		if err != nil {
			return nil, err
		}
		if t == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", c.typ)
		}
		if t.Collation != 0 {
			if coll == 0 {
				pe := pgerr.New(pgerr.IndeterminateCollation, "could not determine which collation to use for index expression")
				pe.Hint = "Use the COLLATE clause to set the collation explicitly."
				return nil, pe
			}
		} else if coll != 0 {
			tn, err := x.Analyzer().FormatType(ctx, c.typ)
			if err != nil {
				return nil, err
			}
			return nil, pgerr.New(pgerr.DatatypeMismatch, "collations are not supported by type %s", tn)
		}
		// Of the collations, only those that compare bytes are supported.
		if explicit && coll != defaultCollation && coll != cCollation && coll != posixCollation {
			co, err := x.Tx.Collation(ctx, coll)
			if err != nil {
				return nil, err
			}
			return nil, notYet(`collation "` + co.Name + `"`)
		}
		if el.Opclassopts.Len() > 0 {
			return nil, notYetPlural("operator class parameters")
		}

		if key {
			c.coll = coll
			if c.class, err = resolveOpClass(ctx, x, el.Opclass, c.typ, amName, amOID); err != nil {
				return nil, err
			}
			if am.order {
				if el.Ordering == nodes.SORTBY_DESC {
					c.option |= indoptDesc
				}
				if el.NullsOrdering == nodes.SORTBY_NULLS_DEFAULT {
					if el.Ordering == nodes.SORTBY_DESC {
						c.option |= indoptNullsFirst
					}
				} else if el.NullsOrdering == nodes.SORTBY_NULLS_FIRST {
					c.option |= indoptNullsFirst
				}
			} else {
				if el.Ordering != nodes.SORTBY_DEFAULT {
					return nil, pgerr.New(pgerr.FeatureNotSupported, `access method "%s" does not support ASC/DESC options`, amName)
				}
				if el.NullsOrdering != nodes.SORTBY_NULLS_DEFAULT {
					return nil, pgerr.New(pgerr.FeatureNotSupported, `access method "%s" does not support NULLS FIRST/LAST options`, amName)
				}
			}
		} else {
			switch {
			case el.Opclass.Len() > 0:
				return nil, pgerr.New(pgerr.InvalidObjectDefinition, "including column does not support an operator class")
			case el.Ordering != nodes.SORTBY_DEFAULT:
				return nil, pgerr.New(pgerr.InvalidObjectDefinition, "including column does not support ASC/DESC options")
			case el.NullsOrdering != nodes.SORTBY_NULLS_DEFAULT:
				return nil, pgerr.New(pgerr.InvalidObjectDefinition, "including column does not support NULLS FIRST/LAST options")
			}
		}

		// ConstructTupleDescriptor: the column of the table as it is, or the type of the expression.
		a := &catalog.Attribute{Name: colnames[i], TypeID: c.typ, TypMod: typmod, IsLocal: true}
		if heap != nil {
			a.Len, a.NDims, a.ByVal, a.Align, a.Storage = heap.Len, heap.NDims, heap.ByVal, heap.Align, heap.Storage
		} else {
			a.Len, a.ByVal, a.Align, a.Storage = t.Len, t.ByVal, t.Align, t.Storage
		}
		if key {
			a.Collation = coll
		}
		// The key type of the access method or of the operator class replaces the type of the column.
		keyType := am.keyType
		if key {
			if c.class.keytype != 0 {
				keyType = c.class.keytype
			}
			if keyType == pgoid.ANYELEMENTOID && c.class.intype == pgoid.ANYARRAYOID {
				if keyType = t.Elem; keyType == 0 {
					return nil, pgerr.New(pgerr.InternalError, "could not get element type of array type %d", c.typ)
				}
			}
		}
		if keyType != 0 && keyType != a.TypeID {
			kt, err := x.Tx.Type(ctx, keyType)
			if err != nil {
				return nil, err
			}
			if kt == nil {
				return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", keyType)
			}
			a.TypeID, a.TypMod, a.Len, a.ByVal, a.Align, a.Storage = keyType, -1, kt.Len, kt.ByVal, kt.Align, kt.Storage
		}
		c.attr = a
		cols = append(cols, c)
	}
	return cols, nil
}

func attrByNum(attrs []*catalog.Attribute, num int16) *catalog.Attribute {
	for _, a := range attrs {
		if a.Num == num {
			return a
		}
	}
	return nil
}

// resolveOpClass is ResolveOpClass (indexcmds.c:2200): the operator class that names gives for a column
// of type attrType, or the default one of the type for the access method. A name is looked up by
// access method alone, as pqlite has no operator classes of its own.
func resolveOpClass(ctx context.Context, x *Ctx, names *nodes.List, attrType uint32, amName string, amOID uint32) (*opclassRow, error) {
	if names.Len() == 0 {
		opc, err := x.Analyzer().DefaultOpClass(ctx, attrType, amOID)
		if err != nil {
			return nil, err
		}
		if opc == nil {
			tn, err := x.Analyzer().FormatType(ctx, attrType)
			if err != nil {
				return nil, err
			}
			pe := pgerr.New(pgerr.UndefinedObject, `data type %s has no default operator class for access method "%s"`, tn, amName)
			pe.Hint = "You must specify an operator class for the index or define a default operator class for the data type."
			return nil, pe
		}
		return opclassByOID(ctx, x, opc.OID)
	}
	parts := make([]string, len(names.Items))
	for i, it := range names.Items {
		parts[i] = it.(*nodes.String).Str
	}
	if len(parts) > 2 {
		return nil, pgerr.New(pgerr.SyntaxError, "improper qualified name (too many dotted names): %s", nameListToString(parts))
	}
	rows, err := rawRows(ctx, x, 2, `SELECT oid, opcnamespace FROM pg_opclass WHERE opcmethod = ? AND opcname = ?`, int64(amOID), parts[len(parts)-1])
	if err != nil {
		return nil, err
	}
	schemas := x.Path.Schemas
	if len(parts) == 2 {
		nsp, err := x.Tx.LookupExplicitNamespace(ctx, x.Path, parts[0])
		if err != nil {
			return nil, err
		}
		schemas = []uint32{nsp}
	}
	var oid uint32
	for _, nsp := range schemas {
		if i := slices.IndexFunc(rows, func(r []driver.Value) bool { return oidOf(r[1]) == nsp }); i >= 0 {
			oid = oidOf(rows[i][0])
			break
		}
	}
	if oid == 0 {
		return nil, pgerr.New(pgerr.UndefinedObject, `operator class "%s" does not exist for access method "%s"`, nameListToString(parts), amName)
	}
	row, err := opclassByOID(ctx, x, oid)
	if err != nil {
		return nil, err
	}
	ok, err := x.Analyzer().IsBinaryCoercible(ctx, attrType, row.intype)
	if err != nil {
		return nil, err
	}
	if !ok {
		tn, err := x.Analyzer().FormatType(ctx, attrType)
		if err != nil {
			return nil, err
		}
		return nil, pgerr.New(pgerr.DatatypeMismatch, `operator class "%s" does not accept data type %s`, nameListToString(parts), tn)
	}
	return row, nil
}

func opclassByOID(ctx context.Context, x *Ctx, oid uint32) (*opclassRow, error) {
	rows, err := rawRows(ctx, x, 3, `SELECT opcfamily, opcintype, opckeytype FROM pg_opclass WHERE oid = ?`, int64(oid))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for operator class %d", oid)
	}
	return &opclassRow{oid: oid, family: oidOf(rows[0][0]), intype: oidOf(rows[0][1]), keytype: oidOf(rows[0][2])}, nil
}

// checkPrimaryKey is index_check_primary_key (index.c:201).
func checkPrimaryKey(ctx context.Context, x *Ctx, rel *catalog.Class, d *indexDef, cols []*indexCol) error {
	idxs, err := x.Tx.IndexesOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(idxs, func(ix *catalog.Index) bool { return ix.Primary }) {
		return pgerr.New(pgerr.InvalidTableDefinition, `multiple primary keys for table "%s" are not allowed`, rel.Name)
	}
	if d.nullsNotDistinct {
		return pgerr.New(pgerr.InvalidTableDefinition, "primary keys cannot use NULLS NOT DISTINCT indexes")
	}
	attrs, err := x.Tx.Attributes(ctx, rel.OID)
	if err != nil {
		return err
	}
	for _, c := range cols[:len(d.params)] {
		switch {
		case c.att == 0:
			return pgerr.New(pgerr.FeatureNotSupported, "primary keys cannot be expressions")
		case c.att < 0:
			// A system column is never null.
		default:
			a := attrByNum(attrs, c.att)
			if a == nil {
				return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", c.att, rel.OID)
			}
			if !a.NotNull {
				return pgerr.New(pgerr.InvalidTableDefinition, `primary key column "%s" is not marked NOT NULL`, a.Name)
			}
		}
	}
	return nil
}

// indexCreate is index_create (index.c:710) and, for a constraint, index_constraint_create
// (index.c:1904): the catalog rows of the index, its dependencies, and its SQLite indexes. A
// deferrable constraint has the pg_constraint and pg_index rows of PostgreSQL, without its triggers: the
// SQLite index enforces it at the statement (a known difference).
func indexCreate(ctx context.Context, x *Ctx, rel *catalog.Class, d *indexDef, name string, am, tablespace uint32, cols []*indexCol) error {
	nkey := len(d.params)
	old, err := x.Tx.ClassByName(ctx, name, rel.Namespace)
	if err != nil {
		return err
	}
	if old != nil {
		if d.ifNotExists {
			x.notice(pgerr.DuplicateTable, `relation "%s" already exists, skipping`, name)
			return nil
		}
		return pgerr.New(pgerr.DuplicateTable, `relation "%s" already exists`, name)
	}
	relid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	idx := &catalog.Class{OID: relid, Name: name, Namespace: rel.Namespace, Owner: rel.Owner, AM: am, Kind: 'i', Persistence: rel.Persistence,
		NAtts: int16(len(cols)), Tablespace: tablespace, FileNode: relid}
	if rel.Kind == 'p' {
		idx.Kind, idx.FileNode = 'I', 0
	}
	if err := x.Tx.InsertClass(ctx, idx); err != nil {
		return err
	}
	ix := &catalog.Index{IndexRelID: relid, RelID: rel.OID, NAtts: int16(len(cols)), NKeyAtts: int16(nkey), Unique: d.unique, NullsNotDistinct: d.nullsNotDistinct,
		Primary: d.primary, Immediate: !d.deferrable, Valid: true, Ready: true, Live: true}
	var exprs []analyze.Expr
	for i, c := range cols {
		c.attr.RelID, c.attr.Num = relid, int16(i+1)
		if err := x.Tx.InsertAttribute(ctx, c.attr); err != nil {
			return err
		}
		ix.Key = append(ix.Key, c.att)
		if c.expr != nil {
			exprs = append(exprs, c.expr)
		}
		if i < nkey {
			ix.Option = append(ix.Option, c.option)
			ix.Collation = append(ix.Collation, c.coll)
			ix.Class = append(ix.Class, c.class.oid)
		}
	}
	if len(exprs) > 0 {
		if ix.Exprs, err = analyze.MarshalExprs(exprs); err != nil {
			return err
		}
	}
	if d.pred != nil {
		if ix.Pred, err = analyze.MarshalNode(d.pred); err != nil {
			return err
		}
	}
	if err := x.Tx.InsertIndex(ctx, ix); err != nil {
		return err
	}

	myself := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid}
	if d.isconstraint {
		contype := byte('u')
		if d.primary {
			contype = 'p'
		}
		conOID, err := x.Tx.NewOID(ctx)
		if err != nil {
			return err
		}
		if err := addConstraint(ctx, x, rel, &catalog.Constraint{OID: conOID, Name: name, Type: contype, Deferrable: d.deferrable, Deferred: d.initdeferred,
			Enforced: true, Validated: true, IndID: relid, Key: slices.Clone(ix.Key[:nkey]), NoInherit: true}); err != nil {
			return err
		}
		con := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: conOID}
		if err := recordOnColumns(ctx, x, con, rel.OID, ix.Key); err != nil {
			return err
		}
		if err := x.Tx.RecordDependencies(ctx, myself, catalog.DepInternal, con); err != nil {
			return err
		}
	} else {
		var refs []catalog.ObjectAddress
		for _, c := range cols {
			if c.att != 0 {
				refs = append(refs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: rel.OID, SubID: int32(c.att)})
			}
		}
		if len(refs) == 0 {
			refs = append(refs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: rel.OID})
		}
		if err := x.Tx.RecordDependencies(ctx, myself, catalog.DepAuto, dedupRefs(refs)...); err != nil {
			return err
		}
	}
	var refs []catalog.ObjectAddress
	for _, c := range cols[:nkey] {
		if c.coll != 0 && c.coll != defaultCollation {
			refs = append(refs, catalog.ObjectAddress{ClassID: collationRelationID, ObjectID: c.coll})
		}
	}
	for _, c := range cols[:nkey] {
		refs = append(refs, catalog.ObjectAddress{ClassID: opclassRelationID, ObjectID: c.class.oid})
	}
	if err := x.Tx.RecordDependencies(ctx, myself, catalog.DepNormal, dedupRefs(refs)...); err != nil {
		return err
	}
	if err := recordOnSingleRelExpr(ctx, x.Tx, myself, exprs, rel.OID, catalog.DepNormal, catalog.DepAuto, false); err != nil {
		return err
	}
	if d.pred != nil {
		if err := recordOnSingleRelExpr(ctx, x.Tx, myself, []analyze.Expr{d.pred}, rel.OID, catalog.DepNormal, catalog.DepAuto, false); err != nil {
			return err
		}
	}

	// index_update_stats (index.c:2827): the table has an index.
	tbl, err := x.Tx.Class(ctx, rel.OID)
	if err != nil {
		return err
	}
	if !tbl.HasIndex {
		upd := *tbl
		upd.HasIndex = true
		if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
			return err
		}
	}

	if d.comment != "" {
		if err := setComment(ctx, x, myself, d.comment); err != nil {
			return err
		}
	}
	if err := buildIndex(ctx, x, relid); err != nil {
		return err
	}
	return updateIndexStats(ctx, x, rel, ix, relid)
}

// updateIndexStats is index_update_stats (index.c:2827) for the index relid just built over the table rel: reltuples of
// the index is the number of rows it holds, and that of the table the number of rows the build read, which an empty
// table that was never analyzed (reltuples -1) keeps. pqlite keeps no page counts, so relpages stays.
func updateIndexStats(ctx context.Context, x *Ctx, rel *catalog.Class, ix *catalog.Index, relid uint32) error {
	if rel.Kind == 'p' {
		return nil
	}
	_, pred, err := PhysIndexKeys(ctx, x.Tx.Snapshot, ix, rel)
	if err != nil {
		return err
	}
	tbl := catalog.PhysTable(rel)
	rows, err := rawRows(ctx, x, 1, `SELECT count(*) FROM `+tbl)
	if err != nil {
		return err
	}
	heap, _ := rows[0][0].(int64)
	held := heap
	if pred != "" {
		if rows, err = rawRows(ctx, x, 1, `SELECT count(*) FROM `+tbl+pred); err != nil {
			return err
		}
		held, _ = rows[0][0].(int64)
	}
	if _, err := x.Tx.Exec(ctx, `UPDATE pg_class SET reltuples = ? WHERE oid = ?`, float64(held), int64(relid)); err != nil {
		return err
	}
	_, err = x.Tx.Exec(ctx, `UPDATE pg_class SET reltuples = ? WHERE oid = ? AND (reltuples >= 0 OR ? > 0)`, float64(heap), int64(rel.OID), heap)
	return err
}
