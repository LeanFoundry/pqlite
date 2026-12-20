package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

const (
	maxColumns       = 1600 // MaxHeapAttributeNumber
	heapAM           = 2    // the OID of the heap table access method
	defaultCollation = 100
	cCollation       = 950
	posixCollation   = 951
	pgCatalogNSP     = 11
	pgToastNSP       = 99
)

type sysColumn struct {
	name  string
	typ   uint32
	len   int16
	byVal bool
	align byte
}

// systemColumns are the six system columns that heap.c's SysAtt gives every table, with their
// attribute numbers from -1 down.
var systemColumns = []sysColumn{
	{"ctid", pgoid.TIDOID, 6, false, 's'},
	{"xmin", pgoid.XIDOID, 4, true, 'i'},
	{"cmin", pgoid.CIDOID, 4, true, 'i'},
	{"xmax", pgoid.XIDOID, 4, true, 'i'},
	{"cmax", pgoid.CIDOID, 4, true, 'i'},
	{"tableoid", pgoid.OIDOID, 4, true, 'i'},
}

// notYet is the 0A000 for a part of CREATE TABLE that a later part of WP2.7 or a later work package
// adds; what is its name, notYetPlural for one in the plural.
func notYet(what string) error {
	return pgerr.Unsupported("%s", what)
}

func notYetPlural(what string) error {
	return pgerr.UnsupportedPlural("%s", what)
}

// column is a column of the new table as transformColumnDefinition (parse_utilcmd.c:591) leaves it.
type column struct {
	name      string
	typ       *catalog.Type
	typmod    int32
	ndims     int32
	setof     bool   // declared SETOF, which BuildDescForRelation refuses
	coll      uint32 // attcollation
	notNull   bool
	def       *nodes.Constraint  // the DEFAULT, nil if none
	gen       *nodes.Constraint  // the STORED generation clause, nil if none
	serial    *serialSeq         // the sequence of a serial or identity column, nil for any other
	identity  byte               // attidentity: 'a' ALWAYS, 'd' BY DEFAULT, 0 for a column that is not an identity column
	inherited *catalog.Attribute // the column of the partitioned table that a partition's column copies, nil for any other
	dropped   bool               // the slot of a column that the partitioned table has dropped, which a partition keeps
	storage   byte               // attstorage that LIKE ... INCLUDING STORAGE copies, 0 for the storage of the type
	cooked    analyze.Expr       // the cooked default or generation expression that LIKE copies, nil for any other
}

// notNullCon is a not-null constraint that the statement gives, on a column or on the table: the
// constraint of column col, with the name it was given if any.
type notNullCon struct {
	col, name string
	noInherit bool
	explicit  bool // from ALTER TABLE ... ADD CONSTRAINT, which refuses a column that has one
}

// checkAttributeType is CheckAttributeType (heap.c:545) for the checks that pqlite has: a pseudo-type is
// refused, and so is a composite type, or an array of one, that has a row type of containing in it, at any
// depth. containing holds the row type of the table that is being altered.
func checkAttributeType(ctx context.Context, x *Ctx, name string, t *catalog.Type, containing []uint32) error {
	switch {
	case t.Typtype == 'p':
		return pgerr.New(pgerr.InvalidTableDefinition, `column "%s" has pseudo-type %s`, name, t.Name)
	case t.Typtype == 'c':
		if slices.Contains(containing, t.OID) {
			return pgerr.New(pgerr.InvalidTableDefinition, "composite type %s cannot be made a member of itself", t.Name)
		}
		atts, err := x.Tx.Attributes(ctx, t.Relid)
		if err != nil {
			return err
		}
		containing = append(slices.Clone(containing), t.OID)
		for _, a := range atts {
			if a.IsDropped {
				continue
			}
			at, err := x.Tx.Type(ctx, a.TypeID)
			if err != nil {
				return err
			}
			if at == nil {
				return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", a.TypeID)
			}
			if err := checkAttributeType(ctx, x, a.Name, at, containing); err != nil {
				return err
			}
		}
	case t.Elem != 0 && t.Len == -1:
		et, err := x.Tx.Type(ctx, t.Elem)
		if err != nil {
			return err
		}
		if et == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", t.Elem)
		}
		return checkAttributeType(ctx, x, name, et, containing)
	}
	return nil
}

// refuseTableClauses gives 0A000 for the clauses of CREATE TABLE that pqlite does not run yet.
func refuseTableClauses(n *nodes.CreateStmt) error {
	switch {
	case n.InhRelations != nil && n.Partbound == nil:
		return notYet("table inheritance")
	case n.OfTypename != nil:
		return notYetPlural("typed tables")
	}
	return nil
}

// creationNamespace is RangeVarGetAndCheckCreationNamespace (namespace.c:739) and
// RangeVarGetCreationNamespace (namespace.c:654): the schema the relation is created in, the one the
// statement names or the first of the search path that can hold objects. pg_temp, a TEMP relation
// and a search path that starts with a temp schema that does not exist yet create the session's temp
// schema (tempNamespace). rv.Relpersistence is adjusted to the schema, and an impossible combination
// fails, as RangeVarAdjustRelationPersistence (namespace.c:846) does. The errors are positioned at
// the name of the relation.
func creationNamespace(ctx context.Context, x *Ctx, rv *nodes.RangeVar) (uint32, error) {
	at := func(err error) error {
		if pe, ok := err.(*pgerr.Error); ok {
			pe.Position = x.position(rv.Loc.Start)
		}
		return err
	}
	if rv.Catalogname != "" && rv.Catalogname != x.Analyzer().Database {
		return 0, at(pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: "%s.%s.%s"`, rv.Catalogname, rv.Schemaname, rv.Relname))
	}
	var nsp uint32
	var err error
	switch {
	case rv.Schemaname == "pg_temp":
		nsp, err = tempNamespace(ctx, x)
	case rv.Schemaname != "":
		nsp, err = x.Tx.LookupNamespace(ctx, rv.Schemaname)
	case rv.Relpersistence == 't' || x.Path.TempMissing:
		nsp, err = tempNamespace(ctx, x)
	case x.Path.Creation == 0:
		err = pgerr.New(pgerr.InvalidSchemaName, "no schema has been selected to create in")
	default:
		nsp = x.Path.Creation
	}
	if err == nil {
		err = adjustPersistence(ctx, x, rv, nsp)
	}
	if err != nil {
		return 0, at(err)
	}
	return nsp, nil
}

// transformConstraintAttrs is transformConstraintAttrs (parse_utilcmd.c:3909): the attribute clauses
// that follow a column's constraints are applied to the constraint before them, or are misplaced,
// or repeated.
func transformConstraintAttrs(x *Ctx, list *nodes.List) error {
	var last *nodes.Constraint
	var sawDeferrability, sawInitially, sawEnforced bool
	fail := func(con *nodes.Constraint, format string, args ...any) error {
		pe := pgerr.New(pgerr.SyntaxError, format, args...)
		pe.Position = x.position(con.Loc.Start)
		return pe
	}
	supportsAttrs := func() bool {
		return last != nil && (last.Contype == nodes.CONSTR_PRIMARY || last.Contype == nodes.CONSTR_UNIQUE ||
			last.Contype == nodes.CONSTR_EXCLUSION || last.Contype == nodes.CONSTR_FOREIGN)
	}
	supportsEnforced := func() bool {
		return last != nil && (last.Contype == nodes.CONSTR_CHECK || last.Contype == nodes.CONSTR_FOREIGN)
	}
	for _, it := range list.Items {
		con := it.(*nodes.Constraint)
		switch con.Contype {
		case nodes.CONSTR_ATTR_DEFERRABLE, nodes.CONSTR_ATTR_NOT_DEFERRABLE:
			not := con.Contype == nodes.CONSTR_ATTR_NOT_DEFERRABLE
			if !supportsAttrs() {
				return fail(con, "misplaced %s clause", map[bool]string{false: "DEFERRABLE", true: "NOT DEFERRABLE"}[not])
			}
			if sawDeferrability {
				return fail(con, "multiple DEFERRABLE/NOT DEFERRABLE clauses not allowed")
			}
			sawDeferrability = true
			last.Deferrable = !not
			if not && sawInitially && last.Initdeferred {
				return fail(con, "constraint declared INITIALLY DEFERRED must be DEFERRABLE")
			}
		case nodes.CONSTR_ATTR_DEFERRED, nodes.CONSTR_ATTR_IMMEDIATE:
			deferred := con.Contype == nodes.CONSTR_ATTR_DEFERRED
			if !supportsAttrs() {
				return fail(con, "misplaced %s clause", map[bool]string{false: "INITIALLY IMMEDIATE", true: "INITIALLY DEFERRED"}[deferred])
			}
			if sawInitially {
				return fail(con, "multiple INITIALLY IMMEDIATE/DEFERRED clauses not allowed")
			}
			sawInitially = true
			last.Initdeferred = deferred
			if deferred {
				if !sawDeferrability {
					last.Deferrable = true
				} else if !last.Deferrable {
					return fail(con, "constraint declared INITIALLY DEFERRED must be DEFERRABLE")
				}
			}
		case nodes.CONSTR_ATTR_ENFORCED, nodes.CONSTR_ATTR_NOT_ENFORCED:
			enforced := con.Contype == nodes.CONSTR_ATTR_ENFORCED
			if !supportsEnforced() {
				return fail(con, "misplaced %s clause", map[bool]string{false: "NOT ENFORCED", true: "ENFORCED"}[enforced])
			}
			if sawEnforced {
				return fail(con, "multiple ENFORCED/NOT ENFORCED clauses not allowed")
			}
			sawEnforced = true
			last.IsEnforced = enforced
			if !enforced {
				last.SkipValidation, last.InitiallyValid = true, false
			}
		default:
			last, sawDeferrability, sawInitially, sawEnforced = con, false, false, false
		}
	}
	return nil
}

// transformColumn is transformColumnDefinition (parse_utilcmd.c:591): the type and collation of the
// column and its constraints, in the order they are given. The CHECKs go to checks, the NOT NULLs
// to nns, the UNIQUE and PRIMARY KEY constraints to ixcons and the FOREIGN KEYs to fkcons, each as a
// constraint of the table that names the column. persistence is that of the table.
func transformColumn(ctx context.Context, x *Ctx, relname string, nsp uint32, persistence byte, cd *nodes.ColumnDef, checks *[]*nodes.Constraint, nns *[]*notNullCon, ixcons, fkcons *[]*nodes.Constraint) (*column, error) {
	// Check for SERIAL pseudo-types (parse_utilcmd.c:600): the type name becomes the OID of the integer
	// type, and "serial[]" has to be refused here because no later step would notice the bounds.
	tn := cd.TypeName
	serial := serialType(tn)
	if serial != 0 {
		if tn.ArrayBounds != nil {
			pe := pgerr.New(pgerr.FeatureNotSupported, "array of serial is not implemented")
			pe.Position = x.position(tn.Loc.Start)
			return nil, pe
		}
		k := *tn
		k.Names, k.TypeOid = nil, nodes.Oid(serial)
		tn = &k
	}
	oid, typmod, err := x.Analyzer().TypenameType(ctx, x.SQL, tn)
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
	c := &column{name: cd.Colname, typ: typ, typmod: typmod, coll: typ.Collation}
	// A column that CREATE TABLE AS defines names its type by OID, with the type modifier and the collation of the
	// column of the query (makeColumnDef, makefuncs.c:508; typenameTypeMod and GetColumnDefCollation take them as they are).
	if cd.TypeName.Names == nil && cd.TypeName.TypeOid != 0 {
		c.typmod = cd.TypeName.Typemod
		if cd.CollOid != 0 {
			c.coll = uint32(cd.CollOid)
		}
	}
	if cd.TypeName.ArrayBounds != nil {
		c.ndims = int32(len(cd.TypeName.ArrayBounds.Items))
	}
	c.setof = cd.TypeName.Setof
	if cc := cd.CollClause; cc != nil {
		if c.coll, err = columnCollation(ctx, x, typ, cc); err != nil {
			return nil, err
		}
	}
	constraints := cd.Constraints
	need := false // a PRIMARY KEY, serial or identity needs the column NOT NULL, as need_notnull
	if serial != 0 {
		// Special actions for SERIAL pseudo-types (parse_utilcmd.c:626): the sequence, and its DEFAULT
		// as the last constraint of the column, so that a default of the user's is found to be a second.
		seq, def, err := transformSerial(ctx, x, relname, c.name, nsp, serial)
		if err != nil {
			return nil, err
		}
		c.serial = seq
		constraints = &nodes.List{}
		if cd.Constraints != nil {
			constraints.Items = slices.Clone(cd.Constraints.Items)
		}
		constraints.Items = append(constraints.Items, def)
		need = true
	}
	if constraints == nil {
		return c, nil
	}
	if err := transformConstraintAttrs(x, constraints); err != nil {
		return nil, err
	}
	// The not-null constraint of a serial, identity or PRIMARY KEY column, wherever the PRIMARY KEY is in the list, is
	// never NO INHERIT (parse_utilcmd.c:716).
	disallowNoInherit := c.serial != nil || slices.ContainsFunc(constraints.Items, func(it nodes.Node) bool {
		ct := it.(*nodes.Constraint).Contype
		return ct == nodes.CONSTR_IDENTITY || ct == nodes.CONSTR_PRIMARY
	})
	sawNullable := false
	var nn *notNullCon // the NOT NULL of this column
	conflict := func(con *nodes.Constraint) error {
		pe := pgerr.New(pgerr.SyntaxError, `conflicting NULL/NOT NULL declarations for column "%s" of table "%s"`, c.name, relname)
		pe.Position = x.position(con.Loc.Start)
		return pe
	}
	bothDefaultAndIdentity := func(con *nodes.Constraint) error {
		pe := pgerr.New(pgerr.SyntaxError, `both default and identity specified for column "%s" of table "%s"`, c.name, relname)
		pe.Position = x.position(con.Loc.Start)
		return pe
	}
	bothDefaultAndGeneration := func(con *nodes.Constraint) error {
		pe := pgerr.New(pgerr.SyntaxError, `both default and generation expression specified for column "%s" of table "%s"`, c.name, relname)
		pe.Position = x.position(con.Loc.Start)
		return pe
	}
	bothIdentityAndGeneration := func(con *nodes.Constraint) error {
		pe := pgerr.New(pgerr.SyntaxError, `both identity and generation expression specified for column "%s" of table "%s"`, c.name, relname)
		pe.Position = x.position(con.Loc.Start)
		return pe
	}
	for _, it := range constraints.Items {
		con := it.(*nodes.Constraint)
		switch con.Contype {
		case nodes.CONSTR_NULL:
			if (sawNullable && c.notNull) || need {
				return nil, conflict(con)
			}
			c.notNull, sawNullable = false, true
		case nodes.CONSTR_NOTNULL:
			if sawNullable && !c.notNull {
				return nil, conflict(con)
			}
			if disallowNoInherit && con.IsNoInherit {
				return nil, pgerr.New(pgerr.SyntaxError, `conflicting NO INHERIT declarations for not-null constraints on column "%s"`, c.name)
			}
			if !c.notNull {
				c.notNull, sawNullable, need = true, true, false
				nn = &notNullCon{col: c.name, name: con.Conname, noInherit: con.IsNoInherit}
				*nns = append(*nns, nn)
				continue
			}
			// A repeated NOT NULL has to agree with the first.
			if con.Conname != "" && nn.name != "" && con.Conname != nn.name {
				return nil, pgerr.New(pgerr.InternalError, `conflicting not-null constraint names "%s" and "%s"`, nn.name, con.Conname)
			}
			if nn.noInherit != con.IsNoInherit {
				return nil, pgerr.New(pgerr.SyntaxError, `conflicting NO INHERIT declarations for not-null constraints on column "%s"`, c.name)
			}
			if nn.name == "" {
				nn.name = con.Conname
			}
		case nodes.CONSTR_DEFAULT:
			if c.def != nil {
				pe := pgerr.New(pgerr.SyntaxError, `multiple default values specified for column "%s" of table "%s"`, c.name, relname)
				pe.Position = x.position(con.Loc.Start)
				return nil, pe
			}
			c.def = con
			if c.identity != 0 {
				return nil, bothDefaultAndIdentity(con)
			}
			if c.gen != nil {
				return nil, bothDefaultAndGeneration(con)
			}
		case nodes.CONSTR_CHECK:
			*checks = append(*checks, con)
		case nodes.CONSTR_IDENTITY:
			if c.identity != 0 {
				pe := pgerr.New(pgerr.SyntaxError, `multiple identity specifications for column "%s" of table "%s"`, c.name, relname)
				pe.Position = x.position(con.Loc.Start)
				return nil, pe
			}
			if c.serial, err = transformIdentity(ctx, x, relname, c.name, nsp, oid, con.Options, persistence); err != nil {
				return nil, err
			}
			c.identity = con.GeneratedWhen
			// An identity column is NOT NULL, but may have the constraint already.
			if !sawNullable {
				need = true
			} else if !c.notNull {
				return nil, conflict(con)
			}
			if c.def != nil {
				return nil, bothDefaultAndIdentity(con)
			}
			if c.gen != nil {
				return nil, bothIdentityAndGeneration(con)
			}
		case nodes.CONSTR_GENERATED:
			if c.gen != nil {
				pe := pgerr.New(pgerr.SyntaxError, `multiple generation clauses specified for column "%s" of table "%s"`, c.name, relname)
				pe.Position = x.position(con.Loc.Start)
				return nil, pe
			}
			if con.GeneratedKind != 's' {
				return nil, pgerr.UnsupportedPlural("virtual generated columns")
			}
			c.gen = con
			if c.def != nil {
				return nil, bothDefaultAndGeneration(con)
			}
			if c.identity != 0 {
				return nil, bothIdentityAndGeneration(con)
			}
		case nodes.CONSTR_PRIMARY, nodes.CONSTR_UNIQUE:
			if con.Contype == nodes.CONSTR_PRIMARY {
				if sawNullable && !c.notNull {
					return nil, conflict(con)
				}
				need = true
			}
			// The constraint of the column is the constraint of the table on that column; the
			// statement's own node stays as it is.
			k := *con
			k.Keys = &nodes.List{Items: []nodes.Node{&nodes.String{Str: c.name}}}
			*ixcons = append(*ixcons, &k)
		case nodes.CONSTR_FOREIGN:
			k := *con
			k.FkAttrs = &nodes.List{Items: []nodes.Node{&nodes.String{Str: c.name}}}
			*fkcons = append(*fkcons, &k)
		case nodes.CONSTR_EXCLUSION:
			return nil, notYetPlural("exclusion constraints")
		case nodes.CONSTR_ATTR_DEFERRABLE, nodes.CONSTR_ATTR_NOT_DEFERRABLE, nodes.CONSTR_ATTR_DEFERRED, nodes.CONSTR_ATTR_IMMEDIATE,
			nodes.CONSTR_ATTR_ENFORCED, nodes.CONSTR_ATTR_NOT_ENFORCED:
			// transformConstraintAttrs has applied these to the constraint they follow.
		default:
			return nil, unsupported()
		}
	}
	if need && !(sawNullable && c.notNull) {
		c.notNull = true
		*nns = append(*nns, &notNullCon{col: c.name})
	}
	return c, nil
}

// columnCollation is the collation of the COLLATE clause cc of a column of type typ, as transformColumnType
// (parse_utilcmd.c:4064) takes it: only a type that has collations takes one. Of the collations, only
// those that compare bytes are supported.
func columnCollation(ctx context.Context, x *Ctx, typ *catalog.Type, cc *nodes.CollateClause) (uint32, error) {
	coll, err := x.Analyzer().LookupCollation(ctx, x.SQL, cc.Collname, cc.Loc.Start)
	if err != nil {
		return 0, err
	}
	if typ.Collation == 0 {
		name, err := x.Analyzer().FormatType(ctx, typ.OID)
		if err != nil {
			return 0, err
		}
		pe := pgerr.New(pgerr.DatatypeMismatch, "collations are not supported by type %s", name)
		pe.Position = x.position(cc.Loc.Start)
		return 0, pe
	}
	if coll != defaultCollation && coll != cCollation && coll != posixCollation {
		co, err := x.Tx.Collation(ctx, coll)
		if err != nil {
			return 0, err
		}
		return 0, notYet(`collation "` + co.Name + `"`)
	}
	return coll, nil
}

// position is the 1-based character position that parser_errposition gives for byte offset loc of
// the query string.
func (x *Ctx) position(loc int) int {
	if loc < 0 {
		return 0 // the location is unknown
	}
	return utf8.RuneCountInString(x.SQL[:min(loc, len(x.SQL))]) + 1
}

// tableAMOID is get_table_am_oid (amcmds.c:173) for a USING clause: the OID of the table access
// method name, heap when there is none. Only heap is supported.
func tableAMOID(ctx context.Context, x *Ctx, name string) (uint32, error) {
	if name == "" {
		return heapAM, nil
	}
	r, err := x.Conn.Query(ctx, `SELECT oid, amtype FROM pg_am WHERE amname = ?`, name)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	dest := make([]driver.Value, 2)
	if err := r.Next(dest); err != nil {
		if err == io.EOF {
			return 0, pgerr.New(pgerr.UndefinedObject, `access method "%s" does not exist`, name)
		}
		return 0, err
	}
	if dest[1] != "t" {
		return 0, pgerr.New(pgerr.WrongObjectType, `access method "%s" is not of type %s`, name, "TABLE")
	}
	if dest[0] != int64(heapAM) {
		return 0, notYetPlural("table access methods other than heap")
	}
	return heapAM, nil
}

// createTable is DefineRelation (tablecmds.c:778) for a plain table, with transformCreateStmt
// (parse_utilcmd.c:164) before it and AddRelationNewConstraints (heap.c:2752) after. The checks come
// in the order of PostgreSQL's, as far as pqlite has the clauses. OIDs come in the order of its
// calls, because the order of the DETAIL lines of a cascading drop follows them: the sequences of
// the serial columns in column order, the relation, its array type and its row type, then the defaults in column order, the CHECKs in the order of the
// statement and the not-null constraints in the order of their first appearance.
func createTable(ctx context.Context, x *Ctx, n *nodes.CreateStmt) error {
	// creationNamespace adjusts the persistence of the name; the statement's own copy stays as written.
	named := *n.Relation
	rv := &named
	nsp, err := creationNamespace(ctx, x, rv)
	if err != nil {
		return err
	}
	existing, err := x.Tx.ClassByName(ctx, rv.Relname, nsp)
	if err != nil {
		return err
	}
	if existing != nil && n.IfNotExists {
		x.notice(pgerr.DuplicateTable, `relation "%s" already exists, skipping`, rv.Relname)
		return nil
	}
	if err := refuseTableClauses(n); err != nil {
		return err
	}
	// A partitioned table, or a partition of one (Part P).
	if n.Partspec != nil && rv.Relpersistence == 'u' {
		return pgerr.New(pgerr.FeatureNotSupported, "partitioned tables cannot be unlogged")
	}
	var parent *partParent
	if n.Partbound != nil {
		if parent, err = openPartitionParent(ctx, x, n, rv); err != nil {
			return err
		}
	}

	// transformCreateStmt: the elements in order.
	var cols []*column
	var checks []*nodes.Constraint
	var nns []*notNullCon
	var ixcons, fkcons []*nodes.Constraint // the UNIQUE and PRIMARY KEY constraints, and the FOREIGN KEYs
	var like likeCopies                    // what the LIKE clauses copy after the table is there
	if n.TableElts != nil {
		for _, el := range n.TableElts.Items {
			switch el := el.(type) {
			case *nodes.ColumnDef:
				c, err := transformColumn(ctx, x, rv.Relname, nsp, rv.Relpersistence, el, &checks, &nns, &ixcons, &fkcons)
				if err != nil {
					return err
				}
				cols = append(cols, c)
			case *nodes.Constraint:
				switch el.Contype {
				case nodes.CONSTR_CHECK:
					checks = append(checks, el)
				case nodes.CONSTR_NOTNULL:
					nns = append(nns, &notNullCon{col: el.Keys.Items[0].(*nodes.String).Str, name: el.Conname, noInherit: el.IsNoInherit})
				case nodes.CONSTR_PRIMARY, nodes.CONSTR_UNIQUE:
					ixcons = append(ixcons, el)
				case nodes.CONSTR_FOREIGN:
					fkcons = append(fkcons, el)
				case nodes.CONSTR_EXCLUSION:
					return notYetPlural("exclusion constraints")
				default:
					return unsupported()
				}
			case *nodes.TableLikeClause:
				if err := transformTableLike(ctx, x, rv, nsp, el, &cols, &nns, &like); err != nil {
					return err
				}
			default:
				return unsupported()
			}
		}
	}
	// A partitioned table has no rows of its own, so a NO INHERIT constraint makes no sense: a not-null one is refused
	// by transformColumnDefinition (parse_utilcmd.c:757), a CHECK one by AddRelationNewConstraints (heap.c:2549).
	if n.Partspec != nil {
		if slices.ContainsFunc(nns, func(nn *notNullCon) bool { return nn.noInherit }) {
			return pgerr.New(pgerr.FeatureNotSupported, "not-null constraints on partitioned tables cannot be NO INHERIT")
		}
		if slices.ContainsFunc(checks, func(c *nodes.Constraint) bool { return c.IsNoInherit }) || slices.ContainsFunc(like.checks, func(c *likeCheck) bool { return c.noInherit }) {
			return pgerr.New(pgerr.InvalidTableDefinition, `cannot add NO INHERIT constraint to partitioned table "%s"`, rv.Relname)
		}
	}
	if parent != nil {
		if cols, err = columnsOfParent(ctx, x, parent); err != nil {
			return err
		}
	}
	if len(cols) == 0 {
		return notYetPlural("tables without columns")
	}
	// SQLite refuses a table whose columns are all generated.
	if !slices.ContainsFunc(cols, func(c *column) bool { return c.gen == nil }) {
		return notYetPlural("tables with only generated columns")
	}
	// A column that a NOT NULL of the table names is NOT NULL; one that names no column is the
	// error of storeNotNulls.
	for _, nn := range nns {
		for _, c := range cols {
			if c.name == nn.col {
				c.notNull = true
			}
		}
	}
	indexes, err := transformIndexConstraints(x, rv.Relname, ixcons, cols, &nns)
	if err != nil {
		return err
	}
	// The sequences of the serial columns are created before the table (parse_utilcmd.c:164: the
	// statements that come before it), so their OIDs come first.
	if err := createSerialSequences(ctx, x, rv, cols); err != nil {
		return err
	}

	// DefineRelation: ON COMMIT, the tablespace, the storage parameters.
	if n.OnCommit != nodes.ONCOMMIT_NOOP {
		if rv.Relpersistence != 't' {
			return pgerr.New(pgerr.InvalidTableDefinition, "ON COMMIT can only be used on temporary tables")
		}
		if x.OnCommit == nil && (n.OnCommit == nodes.ONCOMMIT_DELETE_ROWS || n.OnCommit == nodes.ONCOMMIT_DROP) {
			return notYet("ON COMMIT")
		}
	}
	tablespace, err := tablespaceOID(ctx, x, n.Tablespacename)
	if err != nil {
		return err
	}
	options, err := relOptions(n.Options, n.Partspec != nil)
	if err != nil {
		return err
	}

	// MergeAttributes (tablecmds.c:2568).
	if len(cols) > maxColumns {
		return pgerr.New(pgerr.TooManyColumns, "tables can have at most %d columns", maxColumns)
	}
	seen := map[string]bool{}
	for _, c := range cols {
		if seen[c.name] {
			return pgerr.New(pgerr.DuplicateColumn, `column "%s" specified more than once`, c.name)
		}
		seen[c.name] = true
	}
	// BuildDescForRelation (tablecmds.c:1449), which comes after MergeAttributes and before the access method.
	for _, c := range cols {
		if c.setof {
			return pgerr.New(pgerr.InvalidTableDefinition, `column "%s" cannot be declared SETOF`, c.name)
		}
	}
	am, err := tableAMOID(ctx, x, n.AccessMethod)
	if err != nil {
		return err
	}
	if n.Partspec != nil && n.AccessMethod == "" {
		am = 0 // a partitioned table has no table access method of its own
	}

	// heap_create_with_catalog (heap.c:1432): CheckAttributeNamesTypes (heap.c:455) first.
	for _, c := range cols {
		if i := slices.IndexFunc(systemColumns, func(s sysColumn) bool { return s.name == c.name }); i >= 0 {
			return pgerr.New(pgerr.DuplicateColumn, `column name "%s" conflicts with a system column name`, c.name)
		}
	}
	for _, c := range cols {
		if c.dropped {
			continue
		}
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
	for _, c := range cols {
		if c.dropped {
			continue
		}
		if _, ok, err := x.Tx.Codec(ctx, c.typ.OID); err != nil {
			return err
		} else if !ok && c.typ.Typtype != 'c' {
			return unsupportedTypeErr(ctx, x.Tx, c.typ)
		}
	}

	var partKey *catalog.PartitionedTable
	var bound *analyze.PartitionBoundSpec
	if n.Partspec != nil {
		if partKey, err = partitionKeyOf(ctx, x, n.Partspec, cols); err != nil {
			return err
		}
	}
	if parent != nil {
		if bound, err = transformPartitionBound(ctx, x, parent, n.Partbound.(*nodes.PartitionBoundSpec)); err != nil {
			return err
		}
		if err := checkNewPartitionBound(ctx, x, rv.Relname, parent, bound); err != nil {
			return err
		}
		if err := checkDefaultPartitionContents(ctx, x, parent, bound); err != nil {
			return err
		}
		if partKey != nil {
			if err := checkNewKeyInIndexes(ctx, x, rv.Relname, partKey, cols, parent.cl); err != nil {
				return err
			}
		}
	}

	// From here on the statement writes.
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

	cl := &catalog.Class{OID: relid, Name: rv.Relname, Namespace: nsp, Type: rowOID, Owner: x.Owner, AM: am, Kind: 'r',
		Persistence: rv.Relpersistence, NAtts: int16(len(cols)), Tablespace: tablespace, ReplIdent: 'd', FileNode: relid, Options: options}
	if partKey != nil {
		cl.Kind, cl.FileNode = 'p', 0
	}
	if parent != nil {
		// StoreCatalogInheritance (tablecmds.c:3534), which comes before the row of the partition (U5).
		if err := x.Tx.InsertInherits(ctx, relid, parent.cl.OID, 1); err != nil {
			return err
		}
		bin, err := analyze.MarshalNode(bound)
		if err != nil {
			return err
		}
		cl.IsPartition, cl.PartBound = true, bin
	}
	if err := x.Tx.InsertClass(ctx, cl); err != nil {
		return err
	}
	atts := make([]*catalog.Attribute, len(cols))
	for i, c := range cols {
		if c.dropped {
			d := *c.inherited
			d.RelID, d.IsLocal, d.InhCount = relid, false, 1
			atts[i] = &d
			if err := x.Tx.InsertAttribute(ctx, atts[i]); err != nil {
				return err
			}
			continue
		}
		atts[i] = &catalog.Attribute{RelID: relid, Name: c.name, TypeID: c.typ.OID, Len: c.typ.Len, Num: int16(i + 1), TypMod: c.typmod, NDims: c.ndims,
			ByVal: c.typ.ByVal, Align: c.typ.Align, Storage: c.typ.Storage, NotNull: c.notNull, Identity: c.identity, IsLocal: true, Collation: c.coll}
		if c.gen != nil {
			atts[i].Generated = 's'
		}
		if c.storage != 0 {
			atts[i].Storage = c.storage
		}
		if c.inherited != nil {
			atts[i].Generated, atts[i].IsLocal, atts[i].InhCount = c.inherited.Generated, false, 1
		}
		if err := x.Tx.InsertAttribute(ctx, atts[i]); err != nil {
			return err
		}
	}
	for i, s := range systemColumns {
		if err := x.Tx.InsertAttribute(ctx, &catalog.Attribute{RelID: relid, Name: s.name, TypeID: s.typ, Len: s.len, Num: int16(-1 - i), TypMod: -1,
			ByVal: s.byVal, Align: s.align, Storage: 'p', NotNull: true, IsLocal: true}); err != nil {
			return err
		}
	}

	if err := recordRelationDependencies(ctx, x, relid, nsp, rowOID, arrayOID, atts); err != nil {
		return err
	}

	// register_on_commit_action (tablecmds.c:20011), which DefineRelation calls last.
	registerOnCommit := func() {
		if x.OnCommit != nil && (n.OnCommit == nodes.ONCOMMIT_DELETE_ROWS || n.OnCommit == nodes.ONCOMMIT_DROP) {
			x.OnCommit(relid, n.OnCommit)
		}
	}
	if parent != nil {
		if err := storePartitionKey(ctx, x, cl, partKey); err != nil {
			return err
		}
		if err := createPartition(ctx, x, cl, parent, bound, atts); err != nil {
			return err
		}
		registerOnCommit()
		return nil
	}
	if err := storeDefaults(ctx, x, cl, cols, atts); err != nil {
		return err
	}
	// A new table has no rows, so its CHECKs are valid unless NOT ENFORCED, whatever NOT VALID says
	// (transformCheckConstraints, parse_utilcmd.c:2977).
	for _, con := range checks {
		con.SkipValidation, con.InitiallyValid = true, con.IsEnforced
	}
	connames, err := storeChecks(ctx, x, cl, checks, x.SQL)
	if err != nil {
		return err
	}
	if err := storeNotNulls(ctx, x, cl, cols, nns, connames); err != nil {
		return err
	}
	if err := storeLikeDefaults(ctx, x, cl, cols, atts); err != nil {
		return err
	}
	if err := storeLikeChecks(ctx, x, cl, like.checks); err != nil {
		return err
	}
	if n := len(checks) + len(like.checks); n > 0 {
		done := *cl
		done.Checks = int16(n)
		if err := x.Tx.UpdateClass(ctx, &done); err != nil {
			return err
		}
	}
	if err := storePartitionKey(ctx, x, cl, partKey); err != nil {
		return err
	}
	if err := createPhys(ctx, x, relid); err != nil {
		return err
	}

	// The statements that come after the table: the indexes, then the foreign keys, which
	// ATAddForeignKeyConstraint (tablecmds.c:10268) adds after the table is there, then the OWNED BY of
	// the serial columns' sequences, which transformCreateStmt (parse_utilcmd.c:164) returns last
	// (save_alist); SQLite has the foreign keys in the table's text, which is installed anew once.
	tbl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	for _, d := range slices.Concat(indexes, like.indexes) {
		if err := defineIndex(ctx, x, tbl, d); err != nil {
			return err
		}
	}
	for _, con := range fkcons {
		if _, err := addForeignKey(ctx, x, tbl, con); err != nil {
			return err
		}
	}
	if err := ownSerialSequences(ctx, x, rv, cols); err != nil {
		return err
	}
	if err := storeLikeComments(ctx, x, relid, like.comments); err != nil {
		return err
	}
	registerOnCommit()
	if len(fkcons) > 0 {
		return installDDL(ctx, x, relid)
	}
	return nil
}

// CreateTableAsRelExists is CreateTableAsRelExists (createas.c:365): the relation that CREATE TABLE AS makes in the
// schema that rel names is checked first. One that is there is 42P07, or with IF NOT EXISTS a NOTICE, and skip is true:
// the statement does nothing else. Else it returns rel with the schema that the table will have in its Schemaname,
// which the rows of the query go into. The errors carry no position: the server has no parse state there.
func CreateTableAsRelExists(ctx context.Context, x *Ctx, rel *nodes.RangeVar, ifNotExists bool) (qualified *nodes.RangeVar, skip bool, err error) {
	named := *rel
	named.Loc = nodes.NoLoc()
	nsp, err := creationNamespace(ctx, x, &named)
	if err != nil {
		return nil, false, err
	}
	existing, err := x.Tx.ClassByName(ctx, named.Relname, nsp)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		if !ifNotExists {
			return nil, false, pgerr.New(pgerr.DuplicateTable, `relation "%s" already exists`, named.Relname)
		}
		x.notice(pgerr.DuplicateTable, `relation "%s" already exists, skipping`, named.Relname)
		return nil, true, nil
	}
	if nsp == x.Path.Temp {
		named.Schemaname = "pg_temp"
	} else {
		ns, err := x.Tx.Namespace(ctx, nsp)
		if err != nil {
			return nil, false, err
		}
		named.Schemaname = ns.Name
	}
	return &named, false, nil
}

// insertRelationTypes inserts the row type of the relation relid and the array type of that, which
// heap_create_with_catalog (heap.c:1432) creates for a table or a view.
func insertRelationTypes(ctx context.Context, x *Ctx, name string, nsp, relid, rowOID, arrayOID uint32) error {
	if err := x.Tx.InsertType(ctx, &catalog.Type{OID: rowOID, Name: name, Namespace: nsp, Owner: x.Owner, Len: -1, Typtype: 'c', Category: 'C',
		IsDefined: true, Delim: ',', Relid: relid, Array: arrayOID, Input: pgoid.F_RECORD_IN, Output: pgoid.F_RECORD_OUT,
		Receive: pgoid.F_RECORD_RECV, Send: pgoid.F_RECORD_SEND, Align: 'd', Storage: 'x', TypMod: -1}); err != nil {
		return err
	}
	arrayName, err := makeArrayTypeName(ctx, x, name, nsp)
	if err != nil {
		return err
	}
	return x.Tx.InsertType(ctx, &catalog.Type{OID: arrayOID, Name: arrayName, Namespace: nsp, Owner: x.Owner, Len: -1, Typtype: 'b', Category: 'A',
		IsDefined: true, Delim: ',', Subscript: pgoid.F_ARRAY_SUBSCRIPT_HANDLER, Elem: rowOID, Input: pgoid.F_ARRAY_IN, Output: pgoid.F_ARRAY_OUT,
		Receive: pgoid.F_ARRAY_RECV, Send: pgoid.F_ARRAY_SEND, Analyze: pgoid.F_ARRAY_TYPANALYZE, Align: 'd', Storage: 'x', TypMod: -1})
}

// recordRelationDependencies records the dependencies of heap_create_with_catalog: the relation on its
// schema, each column on its type, the row type on the relation and the array type on the row type.
// The two types do not depend on the schema.
func recordRelationDependencies(ctx context.Context, x *Ctx, relid, nsp, rowOID, arrayOID uint32, atts []*catalog.Attribute) error {
	rel := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid}
	if err := x.Tx.RecordDependencies(ctx, rel, catalog.DepNormal, catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: nsp}); err != nil {
		return err
	}
	for _, a := range atts {
		if a.IsDropped {
			continue
		}
		if err := recordColumnDependencies(ctx, x, a); err != nil {
			return err
		}
	}
	row := catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: rowOID}
	if err := x.Tx.RecordDependencies(ctx, row, catalog.DepInternal, rel); err != nil {
		return err
	}
	return x.Tx.RecordDependencies(ctx, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: arrayOID}, catalog.DepInternal, row)
}

// recordColumnDependencies records the column a on its type and on its collation, unless that is the
// default one.
func recordColumnDependencies(ctx context.Context, x *Ctx, a *catalog.Attribute) error {
	col := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: a.RelID, SubID: int32(a.Num)}
	if err := x.Tx.RecordDependencies(ctx, col, catalog.DepNormal, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: a.TypeID}); err != nil {
		return err
	}
	if a.Collation != 0 && a.Collation != defaultCollation {
		return x.Tx.RecordDependencies(ctx, col, catalog.DepNormal, catalog.ObjectAddress{ClassID: collationRelationID, ObjectID: a.Collation})
	}
	return nil
}

// checkRelationName is the checks of heap_create_with_catalog (heap.c:1475) on the name of a new
// relation: it must not be that of a relation, existing, or of a type, unless that type is the array
// type of another, which moveArrayType renames. It returns that type, or nil.
func checkRelationName(ctx context.Context, x *Ctx, name string, nsp uint32, existing *catalog.Class) (*catalog.Type, error) {
	if existing != nil {
		return nil, pgerr.New(pgerr.DuplicateTable, `relation "%s" already exists`, name)
	}
	oldType, err := x.Tx.TypeByName(ctx, name, nsp)
	if err != nil {
		return nil, err
	}
	if oldType != nil {
		ok, err := isAutoArrayType(ctx, x, oldType)
		if err != nil {
			return nil, err
		}
		if !ok {
			pe := pgerr.New(pgerr.DuplicateObject, `type "%s" already exists`, name)
			pe.Hint = "A relation has an associated type of the same name, so you must use a name that doesn't conflict with any existing type."
			return nil, pe
		}
	}
	return oldType, nil
}

// isAutoArrayType reports whether t is the array type that another type has made for itself, which
// moveArrayType may rename: the type of its elements has it as its array type.
func isAutoArrayType(ctx context.Context, x *Ctx, t *catalog.Type) (bool, error) {
	if t.Elem == 0 {
		return false, nil
	}
	elem, err := x.Tx.Type(ctx, t.Elem)
	if err != nil {
		return false, err
	}
	return elem != nil && elem.Array == t.OID, nil
}

// checkCreationNamespace is the check of heap_create (heap.c:288) on the schema of a new relation.
func checkCreationNamespace(x *Ctx, nsp uint32, name string) error {
	if !x.AllowSystemTableMods && (nsp == pgCatalogNSP || nsp == pgToastNSP) {
		schema := "pg_catalog"
		if nsp == pgToastNSP {
			schema = "pg_toast"
		}
		pe := pgerr.New(pgerr.InsufficientPrivilege, `permission denied to create "%s.%s"`, schema, name)
		pe.Detail = "System catalog modifications are currently disallowed."
		return pe
	}
	return nil
}

// moveArrayType is moveArrayTypeName (pg_type.c:911): the array type oldType of another type, if there
// is one, gives way to the name of a new relation, and gets the name that its own name would get as the
// type of an array.
func moveArrayType(ctx context.Context, x *Ctx, name string, nsp uint32, oldType *catalog.Type) error {
	if oldType == nil {
		return nil
	}
	arrayName, err := makeArrayTypeName(ctx, x, name, nsp)
	if err != nil {
		return err
	}
	moved := *oldType
	moved.Name = arrayName
	return x.Tx.UpdateType(ctx, &moved)
}

// tablespaceOID is the tablespace a statement names: 0 for the default one and for none.
func tablespaceOID(ctx context.Context, x *Ctx, name string) (uint32, error) {
	switch name {
	case "", "pg_default":
		return 0, nil
	case "pg_global":
		return 0, pgerr.New(pgerr.InvalidParameterValue, "only shared relations can be placed in pg_global tablespace")
	}
	ts, err := x.Tx.TablespaceByName(ctx, name)
	if err != nil {
		return 0, err
	}
	if ts == nil {
		return 0, pgerr.New(pgerr.UndefinedObject, `tablespace "%s" does not exist`, name)
	}
	return ts.OID, nil
}

// storeDefaults is the defaults part of AddRelationNewConstraints (heap.c:2752): each column's DEFAULT
// is stored in column order, and so is the generation expression of a stored generated column, which is stored as
// a pg_attrdef row whatever its value is.
func storeDefaults(ctx context.Context, x *Ctx, cl *catalog.Class, cols []*column, atts []*catalog.Attribute) error {
	generated := func(num int16) bool { return atts[num-1].Generated != 0 }
	for i, c := range cols {
		if c.cooked != nil {
			continue // a LIKE clause copies it, in storeLikeDefaults
		}
		if c.gen != nil {
			e, err := x.Analyzer().CookGenerated(ctx, x.SQL, c.gen.RawExpr, cl, atts[i].TypeID, atts[i].TypMod, atts[i].Name, generated)
			if err != nil {
				return err
			}
			if err := insertDefault(ctx, x, cl, atts[i], e); err != nil {
				return err
			}
			continue
		}
		if c.def == nil {
			continue
		}
		if err := storeDefault(ctx, x, cl, atts[i], c.def.RawExpr, x.SQL); err != nil {
			return err
		}
	}
	return nil
}

// storeDefault is the defaults part of AddRelationNewConstraints (heap.c:2752) and StoreAttrDefault
// (pg_attrdef.c:38) for the column att of cl: the DEFAULT raw is cooked, and one that is not a NULL
// constant gets a pg_attrdef row, atthasdef and its dependencies. src is the query string that the
// positions of an error refer to, empty for ALTER TABLE, whose commands PostgreSQL cooks without one.
func storeDefault(ctx context.Context, x *Ctx, cl *catalog.Class, att *catalog.Attribute, raw nodes.Node, src string) error {
	e, err := x.Analyzer().CookDefault(ctx, src, raw, att.TypeID, att.TypMod, att.Name)
	if err != nil {
		return err
	}
	// A NULL constant is the same as no default, and is not stored.
	if k, ok := e.(*analyze.Const); ok && k.IsNull {
		return nil
	}
	return insertDefault(ctx, x, cl, att, e)
}

// insertDefault is the pg_attrdef row of StoreAttrDefault (pg_attrdef.c:38) for the cooked default e of the
// column att of cl: the row, atthasdef and the dependencies.
func insertDefault(ctx context.Context, x *Ctx, cl *catalog.Class, att *catalog.Attribute, e analyze.Expr) error {
	bin, err := analyze.MarshalNode(e)
	if err != nil {
		return err
	}
	oid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	if err := x.Tx.InsertAttrDef(ctx, &catalog.AttrDef{OID: oid, RelID: cl.OID, Num: att.Num, Bin: bin}); err != nil {
		return err
	}
	a := *att
	a.HasDef = true
	if err := x.Tx.UpdateAttribute(ctx, &a); err != nil {
		return err
	}
	def := catalog.ObjectAddress{ClassID: attrDefRelationID, ObjectID: oid}
	col := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID, SubID: int32(att.Num)}
	// The generation expression of a column goes with the column (pg_attrdef.c:123-131).
	depType := catalog.DepAuto
	if att.Generated != 0 {
		depType = catalog.DepInternal
	}
	if err := x.Tx.RecordDependencies(ctx, def, depType, col); err != nil {
		return err
	}
	return recordOnSingleRelExpr(ctx, x.Tx, def, []analyze.Expr{e}, cl.OID, catalog.DepNormal, catalog.DepNormal, false)
}

// addConstraint is the pg_constraint row of CreateConstraintEntry (pg_constraint.c:54): a name another
// constraint of the table has is 42710. PostgreSQL has no such check there; its unique index on
// (conrelid, contypid, conname) refuses the row with 23505, so only the cases that its callers check
// first (heap.c:3039, :3287) give 42710 and the others differ.
func addConstraint(ctx context.Context, x *Ctx, cl *catalog.Class, c *catalog.Constraint) error {
	old, err := x.Tx.ConstraintByName(ctx, cl.OID, c.Name)
	if err != nil {
		return err
	}
	if old != nil {
		return pgerr.New(pgerr.DuplicateObject, `constraint "%s" for relation "%s" already exists`, c.Name, cl.Name)
	}
	c.RelID, c.Namespace, c.IsLocal = cl.OID, cl.Namespace, true
	if c.Type != 'f' {
		c.UpdType, c.DelType, c.MatchType = ' ', ' ', ' '
	}
	return x.Tx.InsertConstraint(ctx, c)
}

// storeChecks is the CHECK part of AddRelationNewConstraints (heap.c:2752) and StoreRelCheck
// (heap.c:2498): each is cooked, named, and stored in the order of the statement. It returns the
// names it gave. src is as in storeDefault.
func storeChecks(ctx context.Context, x *Ctx, cl *catalog.Class, checks []*nodes.Constraint, src string) ([]string, error) {
	var names []string
	for _, con := range checks {
		e, err := x.Analyzer().CookCheck(ctx, src, con.RawExpr, cl)
		if err != nil {
			return nil, err
		}
		name, err := storeCheck(ctx, x, cl, con, e, names)
		if err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, nil
}

// storeCheck is StoreRelCheck (heap.c:2498) for the cooked CHECK e, whose name, enforcement and NO INHERIT are those of
// con. names are the names of the CHECKs that the statement has stored, which a generated name avoids. It returns the name.
func storeCheck(ctx context.Context, x *Ctx, cl *catalog.Class, con *nodes.Constraint, e analyze.Expr, names []string) (string, error) {
	// The columns of the expression, each once, in the order they first appear.
	var keys []int16
	analyze.Walk(e, func(n analyze.Expr) bool {
		if v, ok := n.(*analyze.Var); ok && !slices.Contains(keys, v.Att) {
			keys = append(keys, v.Att)
		}
		return true
	})
	// SQLite runs a CHECK on UPDATE only when the UPDATE sets a column it reads, so a NOT VALID one
	// that reads no column would never be checked again; PostgreSQL checks it on every UPDATE.
	if con.IsEnforced && !con.InitiallyValid && !slices.ContainsFunc(keys, func(a int16) bool { return a > 0 }) {
		return "", notYetPlural("NOT VALID check constraints that read no column")
	}
	name := con.Conname
	if name != "" {
		if slices.Contains(names, name) {
			return "", pgerr.New(pgerr.DuplicateObject, `check constraint "%s" already exists`, name)
		}
	} else {
		col := ""
		var err error
		if len(keys) == 1 {
			if col, err = columnName(ctx, x, cl.OID, keys[0]); err != nil {
				return "", err
			}
		}
		if name, err = chooseConstraintName(ctx, x, cl.Name, col, "check", cl.Namespace, names); err != nil {
			return "", err
		}
	}
	bin, err := analyze.MarshalNode(e)
	if err != nil {
		return "", err
	}
	oid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return "", err
	}
	if err := addConstraint(ctx, x, cl, &catalog.Constraint{OID: oid, Name: name, Type: 'c', NoInherit: con.IsNoInherit, Key: slices.Clone(keys), Bin: bin,
		Enforced: con.IsEnforced, Validated: con.InitiallyValid}); err != nil {
		return "", err
	}
	obj := catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: oid}
	if err := recordOnColumns(ctx, x, obj, cl.OID, keys); err != nil {
		return "", err
	}
	return name, recordOnSingleRelExpr(ctx, x.Tx, obj, []analyze.Expr{e}, cl.OID, catalog.DepNormal, catalog.DepNormal, false)
}

// recordOnColumns records that the constraint depends, automatically, on each of the columns of
// the table, or on the table if it has none (CreateConstraintEntry, pg_constraint.c:259).
func recordOnColumns(ctx context.Context, x *Ctx, obj catalog.ObjectAddress, relid uint32, keys []int16) error {
	if len(keys) == 0 {
		return x.Tx.RecordDependencies(ctx, obj, catalog.DepAuto, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid})
	}
	for _, k := range keys {
		if err := x.Tx.RecordDependencies(ctx, obj, catalog.DepAuto, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid, SubID: int32(k)}); err != nil {
			return err
		}
	}
	return nil
}

// columnName is get_attname: the name of column att of the table, which may be a system column.
func columnName(ctx context.Context, x *Ctx, relid uint32, att int16) (string, error) {
	if att < 0 {
		return systemColumns[-att-1].name, nil
	}
	attrs, err := x.Tx.Attributes(ctx, relid)
	if err != nil {
		return "", err
	}
	for _, a := range attrs {
		if a.Num == att {
			return a.Name, nil
		}
	}
	return "", pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", att, relid)
}

// storeNotNulls is AddRelationNotNullConstraints (heap.c:3287): a pg_constraint row for each column
// that a NOT NULL of the statement names, in the order of the first, named <table>_<column>_not_null
// unless the statement names it. connames are the names of the CHECKs, which generated names avoid.
func storeNotNulls(ctx context.Context, x *Ctx, cl *catalog.Class, cols []*column, nns []*notNullCon, connames []string) error {
	nnnames := slices.Clone(connames)
	var givennames []string
	for outer := 0; outer < len(nns); outer++ {
		con := nns[outer]
		attnum := int16(0)
		for i, c := range cols {
			if c.name == con.col {
				attnum = int16(i + 1)
			}
		}
		if attnum == 0 {
			if slices.ContainsFunc(systemColumns, func(s sysColumn) bool { return s.name == con.col }) {
				return pgerr.New(pgerr.FeatureNotSupported, `cannot add not-null constraint on system column "%s"`, con.col)
			}
			return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, con.col, cl.Name)
		}
		// A column has one not-null constraint: the later ones for it are dropped, and must agree.
		for rest := outer + 1; rest < len(nns); {
			other := nns[rest]
			if other.col != con.col {
				rest++
				continue
			}
			if other.noInherit != con.noInherit {
				return pgerr.New(pgerr.SyntaxError, `conflicting NO INHERIT declaration for not-null constraint on column "%s"`, con.col)
			}
			if other.name != "" {
				if con.name == "" {
					con.name = other.name
				} else if con.name != other.name {
					return pgerr.New(pgerr.SyntaxError, `conflicting not-null constraint names "%s" and "%s"`, con.name, other.name)
				}
			}
			nns = slices.Delete(nns, rest, rest+1)
		}
		name := con.name
		if name != "" {
			if slices.Contains(givennames, name) {
				return pgerr.New(pgerr.DuplicateObject, `constraint "%s" for relation "%s" already exists`, name, cl.Name)
			}
			givennames = append(givennames, name)
		} else {
			var err error
			if name, err = chooseConstraintName(ctx, x, cl.Name, con.col, "not_null", cl.Namespace, nnnames); err != nil {
				return err
			}
		}
		nnnames = append(nnnames, name)
		if err := insertNotNull(ctx, x, cl, name, attnum, con.noInherit); err != nil {
			return err
		}
	}
	return nil
}

// insertNotNull is the pg_constraint row of StoreRelNotNull (heap.c:2605) for column attnum of cl.
func insertNotNull(ctx context.Context, x *Ctx, cl *catalog.Class, name string, attnum int16, noInherit bool) error {
	oid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	if err := addConstraint(ctx, x, cl, &catalog.Constraint{OID: oid, Name: name, Type: 'n', NoInherit: noInherit, Key: []int16{attnum},
		Enforced: true, Validated: true}); err != nil {
		return err
	}
	return recordOnColumns(ctx, x, catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: oid}, cl.OID, []int16{attnum})
}
