package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// viewSelectRuleName is ViewSelectRuleName (rewriteDefine.h): the name of the ON SELECT rule of a view.
const viewSelectRuleName = "_RETURN"

// viewColumn is a column of the view, from a non-junk entry of the target list of its query.
type viewColumn struct {
	name   string
	typ    *catalog.Type
	typmod int32
	coll   uint32
}

// createView is DefineView (view.c:395): the view's query is analyzed, then DefineVirtualRelation
// (view.c:49) creates the view relation, or for OR REPLACE checks and extends the old one, and the
// ON SELECT rule stores the query. The query is stored with the views it uses as relations; a query
// on the view expands them.
func createView(ctx context.Context, x *Ctx, n *nodes.ViewStmt) error {
	// The persistence of the name is adjusted below; the statement's own copy stays as written.
	named := *n.View
	rv := &named
	a := x.Analyzer()
	a.NoViewExpansion = true
	// SELECT INTO is an error of the view, but after the analysis of its query, as in PostgreSQL.
	query, into := n.Query, false
	if sel, ok := query.(*nodes.SelectStmt); ok && sel.IntoClause != nil {
		c := *sel
		c.IntoClause = nil
		query, into = &c, true
	}
	q, err := a.Statement(ctx, x.SQL, query)
	if err != nil {
		return err
	}
	if into {
		return pgerr.New(pgerr.FeatureNotSupported, "views must not contain SELECT INTO")
	}
	if analyze.HasCTE(q) {
		return notYet("WITH in a view")
	}

	// The check option comes first, as in DefineView (view.c:430). PostgreSQL accepts it on a view that
	// is automatically updatable and refuses it on another with "WITH CHECK OPTION is supported only
	// on automatically updatable views"; pqlite has no updatable views yet, so it refuses it on all.
	if n.WithCheckOption != 0 || hasOption(n.Options, "check_option") {
		return notYet("WITH CHECK OPTION")
	}
	// The column names of the statement name the non-junk columns in order.
	if n.Aliases != nil {
		names := n.Aliases.Items
		for _, te := range q.TargetList {
			if te.ResJunk || len(names) == 0 {
				continue
			}
			te.ResName, names = names[0].(*nodes.String).Str, names[1:]
		}
		if len(names) > 0 {
			return pgerr.New(pgerr.SyntaxError, "CREATE VIEW specifies more column names than columns")
		}
	}
	if rv.Relpersistence == 'u' {
		return pgerr.New(pgerr.SyntaxError, "views cannot be unlogged because they do not have storage")
	}
	if n.Options != nil {
		return notYetPlural("view options")
	}

	// DefineVirtualRelation: the columns, then the schema and the relation that has the name.
	var cols []*viewColumn
	for _, te := range q.TargetList {
		if te.ResJunk {
			continue
		}
		c := &viewColumn{name: te.ResName, typmod: analyze.ExprTypMod(te.Expr), coll: analyze.ExprCollation(te.Expr)}
		if c.typ, err = x.Tx.Type(ctx, analyze.ExprType(te.Expr)); err != nil {
			return err
		}
		if c.typ == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", analyze.ExprType(te.Expr))
		}
		// The type is collatable but no collation could be resolved.
		if c.typ.Collation != 0 && c.coll == 0 {
			pe := pgerr.New(pgerr.IndeterminateCollation, `could not determine which collation to use for view column "%s"`, c.name)
			pe.Hint = "Use the COLLATE clause to set the collation explicitly."
			return pe
		}
		cols = append(cols, c)
	}
	// A permanent view of a temporary relation is temporary (DefineView, view.c:486).
	if rv.Relpersistence == 'p' {
		temp, err := queryUsesTemp(ctx, x, q)
		if err != nil {
			return err
		}
		if temp {
			rv.Relpersistence = 't'
			x.notice(pgerr.SuccessfulCompletion, `view "%s" will be a temporary view`, rv.Relname)
		}
	}

	// PostgreSQL has no position for an error of the namespace of a view.
	nameless := *rv
	nameless.Loc.Start = -1
	nsp, err := creationNamespace(ctx, x, &nameless)
	if err != nil {
		return err
	}
	rv.Relpersistence = nameless.Relpersistence
	existing, err := x.Tx.ClassByName(ctx, rv.Relname, nsp)
	if err != nil {
		return err
	}
	if existing != nil && n.Replace {
		return replaceView(ctx, x, existing, cols, q)
	}

	// DefineRelation: MergeAttributes (tablecmds.c:2568), then heap_create_with_catalog (heap.c:1432). A
	// view has no system columns, so a column may have the name of one.
	seen := map[string]bool{}
	for _, c := range cols {
		if seen[c.name] {
			return pgerr.New(pgerr.DuplicateColumn, `column "%s" specified more than once`, c.name)
		}
		seen[c.name] = true
	}
	if err := checkViewTypes(cols); err != nil {
		return err
	}
	oldType, err := checkRelationName(ctx, x, rv.Relname, nsp, existing)
	if err != nil {
		return err
	}
	if err := checkCreationNamespace(x, nsp, rv.Relname); err != nil {
		return err
	}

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
	cl := &catalog.Class{OID: relid, Name: rv.Relname, Namespace: nsp, Type: rowOID, Owner: x.Owner, Kind: 'v', Persistence: rv.Relpersistence, NAtts: int16(len(cols))}
	if err := x.Tx.InsertClass(ctx, cl); err != nil {
		return err
	}
	atts := make([]*catalog.Attribute, len(cols))
	for i, c := range cols {
		atts[i] = viewAttribute(relid, i, c)
		if err := x.Tx.InsertAttribute(ctx, atts[i]); err != nil {
			return err
		}
	}
	if err := recordRelationDependencies(ctx, x, relid, nsp, rowOID, arrayOID, atts); err != nil {
		return err
	}
	return storeViewRule(ctx, x, cl, q, nil)
}

// checkViewTypes is the part of CheckAttributeNamesTypes (heap.c:455) and of CheckAttributeType that a
// view can fail: a column of a pseudo-type.
func checkViewTypes(cols []*viewColumn) error {
	for _, c := range cols {
		if c.typ.Typtype == 'p' {
			return pgerr.New(pgerr.InvalidTableDefinition, `column "%s" has pseudo-type %s`, c.name, c.typ.Name)
		}
	}
	return nil
}

// viewAttribute is the pg_attribute row of column i of a view: the type's storage, and no NOT NULL.
func viewAttribute(relid uint32, i int, c *viewColumn) *catalog.Attribute {
	return &catalog.Attribute{RelID: relid, Name: c.name, TypeID: c.typ.OID, Len: c.typ.Len, Num: int16(i + 1), TypMod: c.typmod,
		ByVal: c.typ.ByVal, Align: c.typ.Align, Storage: c.typ.Storage, IsLocal: true, Collation: c.coll}
}

// replaceView is the OR REPLACE branch of DefineVirtualRelation (view.c:107) for the existing
// relation old: it must be a view whose columns are a prefix of the new ones, the new columns are
// added, and the new query replaces the old.
func replaceView(ctx context.Context, x *Ctx, old *catalog.Class, cols []*viewColumn, q *analyze.Query) error {
	if old.Kind != 'v' {
		return pgerr.New(pgerr.WrongObjectType, `"%s" is not a view`, old.Name)
	}
	oldAtts, err := x.Tx.Attributes(ctx, old.OID)
	if err != nil {
		return err
	}
	if err := checkViewColumns(ctx, x, cols, oldAtts); err != nil {
		return err
	}
	// AT_AddColumnToView: the new columns, before the rule that uses them.
	cl := old
	if len(cols) > len(oldAtts) {
		names := map[string]bool{}
		for _, at := range oldAtts {
			names[at.Name] = true
		}
		for i := len(oldAtts); i < len(cols); i++ {
			if names[cols[i].name] {
				return pgerr.New(pgerr.DuplicateColumn, `column "%s" of relation "%s" already exists`, cols[i].name, old.Name)
			}
			names[cols[i].name] = true
			if err := checkViewTypes(cols[i : i+1]); err != nil {
				return err
			}
			att := viewAttribute(old.OID, i, cols[i])
			if err := x.Tx.InsertAttribute(ctx, att); err != nil {
				return err
			}
			if err := recordColumnDependencies(ctx, x, att); err != nil {
				return err
			}
		}
		grown := *old
		grown.NAtts = int16(len(cols))
		if err := x.Tx.UpdateClass(ctx, &grown); err != nil {
			return err
		}
		cl = &grown
	}
	rule, err := x.Tx.RewriteOf(ctx, old.OID)
	if err != nil {
		return err
	}
	if rule == nil {
		return pgerr.New(pgerr.InternalError, `could not find the _RETURN rule of view "%s"`, old.Name)
	}
	return storeViewRule(ctx, x, cl, q, rule)
}

// checkViewColumns is checkViewColumns (view.c:269): the old columns must be a prefix of the new
// ones, with the same names, types, typmods and collations, as other views and rules may use them.
func checkViewColumns(ctx context.Context, x *Ctx, cols []*viewColumn, old []*catalog.Attribute) error {
	if len(cols) < len(old) {
		return pgerr.New(pgerr.InvalidTableDefinition, "cannot drop columns from view")
	}
	a := x.Analyzer()
	for i, o := range old {
		c := cols[i]
		if o.IsDropped {
			return pgerr.New(pgerr.InvalidTableDefinition, "cannot drop columns from view")
		}
		if c.name != o.Name {
			pe := pgerr.New(pgerr.InvalidTableDefinition, `cannot change name of view column "%s" to "%s"`, o.Name, c.name)
			pe.Hint = "Use ALTER VIEW ... RENAME COLUMN ... to change name of view column instead."
			return pe
		}
		if c.typ.OID != o.TypeID || c.typmod != o.TypMod {
			from, err := a.FormatTypeWithTypmod(ctx, o.TypeID, o.TypMod)
			if err != nil {
				return err
			}
			to, err := a.FormatTypeWithTypmod(ctx, c.typ.OID, c.typmod)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.InvalidTableDefinition, `cannot change data type of view column "%s" from %s to %s`, o.Name, from, to)
		}
		if c.coll != o.Collation {
			from, err := a.CollationName(ctx, o.Collation)
			if err != nil {
				return err
			}
			to, err := a.CollationName(ctx, c.coll)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.InvalidTableDefinition, `cannot change collation of view column "%s" from "%s" to "%s"`, o.Name, from, to)
		}
	}
	return nil
}

// storeViewRule is DefineQueryRewrite (rewriteDefine.c:189) for the ON SELECT rule of a view: the
// pg_rewrite row, which replaces old if there is one, with its dependencies, and relhasrules of the
// view. The rule belongs to the view, which is its owner for the purpose of dropping it, and
// depends on what the query uses.
func storeViewRule(ctx context.Context, x *Ctx, view *catalog.Class, q *analyze.Query, old *catalog.Rewrite) error {
	action, err := analyze.MarshalNode(q)
	if err != nil {
		return err
	}
	rw := &catalog.Rewrite{Name: viewSelectRuleName, Class: view.OID, Type: '1', Enabled: 'O', IsInstead: true, Action: action}
	if old != nil {
		// InsertRule (rewriteDefine.c:52) with replace: the row keeps its OID and gets new dependencies.
		rw.OID = old.OID
		if err := x.Tx.DeleteRewrite(ctx, old.OID); err != nil {
			return err
		}
	} else if rw.OID, err = x.Tx.NewOID(ctx); err != nil {
		return err
	}
	if err := x.Tx.InsertRewrite(ctx, rw); err != nil {
		return err
	}
	rule := catalog.ObjectAddress{ClassID: rewriteRelationID, ObjectID: rw.OID}
	if old != nil {
		if _, err := x.Tx.DeleteDependencies(ctx, rule); err != nil {
			return err
		}
	}
	if err := x.Tx.RecordDependencies(ctx, rule, catalog.DepInternal, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: view.OID}); err != nil {
		return err
	}
	if err := recordOnQuery(ctx, x.Tx, rule, q, catalog.DepNormal); err != nil {
		return err
	}
	if view.HasRules {
		return nil
	}
	ruled := *view
	ruled.HasRules = true
	return x.Tx.UpdateClass(ctx, &ruled)
}

// hasOption says whether the WITH options of a view name opt.
func hasOption(opts *nodes.List, opt string) bool {
	if opts == nil {
		return false
	}
	for _, o := range opts.Items {
		if d, ok := o.(*nodes.DefElem); ok && d.Defname == opt {
			return true
		}
	}
	return false
}
