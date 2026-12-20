package analyze

import (
	"fmt"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// aliasOf is the Alias of the parse tree alias a, nil for none.
func aliasOf(a *nodes.Alias) *Alias {
	if a == nil {
		return nil
	}
	r := &Alias{Name: a.Aliasname}
	if a.Colnames != nil {
		for _, c := range a.Colnames.Items {
			r.ColNames = append(r.ColNames, c.(*nodes.String).Str)
		}
	}
	return r
}

// copyAlias is copyObject on an alias.
func copyAlias(a *Alias) *Alias {
	if a == nil {
		return nil
	}
	return &Alias{Name: a.Name, ColNames: slices.Clone(a.ColNames)}
}

// addItem appends the range table entry of item to the level; its index is the item's RTIndex.
func (p *pstate) addItem(item *ScopeItem) {
	p.sc.All = append(p.sc.All, item)
	item.RTIndex = len(p.sc.All)
}

// addRelation is addRangeTableEntry (parse_relation.c:1519): the entry for the relation rv names, as
// a FROM item when inFromCl is set, with the inheritance flag inh. The item is not in the namespace
// yet.
func (p *pstate) addRelation(rv *nodes.RangeVar, inh, inFromCl bool) (*ScopeItem, error) {
	loc := rv.Loc.Start
	alias := aliasOf(rv.Alias)
	refname := rv.Relname
	if alias != nil {
		refname = alias.Name
	}

	// parserOpenTable, with RangeVarGetRelid.
	if rv.Catalogname != "" && rv.Catalogname != p.Database {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cross-database references are not implemented: \"%s.%s.%s\"",
			rv.Catalogname, rv.Schemaname, rv.Relname)
	}
	// A schema that does not exist is the same as a relation that does not: the open is missing_ok.
	relid, err := p.lookupRelation(rv.Schemaname, rv.Relname)
	if err != nil {
		return nil, p.atLoc(err, loc)
	}
	if relid == 0 {
		// The system view pg_shmem_allocations_numa is not created (tests/initdb/skipped.txt). In
		// PostgreSQL reading it runs pg_get_shmem_allocations_numa, which fails on a platform
		// without libnuma with an elog, so no position (shmem.c:565).
		if rv.Relname == "pg_shmem_allocations_numa" && (rv.Schemaname == "" || rv.Schemaname == "pg_catalog") {
			return nil, pgerr.New(pgerr.InternalError, "libnuma initialization failed or NUMA is not supported on this platform")
		}
		if rv.Schemaname != "" {
			return nil, p.errAt(pgerr.UndefinedTable, loc, "relation \"%s.%s\" does not exist", rv.Schemaname, rv.Relname)
		}
		// An unqualified name may have meant a WITH item that is not yet in scope.
		e := p.errAt(pgerr.UndefinedTable, loc, "relation \"%s\" does not exist", rv.Relname)
		if p.isFutureCTE(rv.Relname) {
			e.Detail = fmt.Sprintf("There is a WITH item named \"%s\", but it cannot be referenced from this part of the query.", rv.Relname)
			e.Hint = "Use WITH RECURSIVE, or re-order the WITH items to remove forward references."
		}
		return nil, e
	}
	cl, err := p.Cat.Class(p.ctx, relid)
	if err != nil {
		return nil, err
	}
	// Another session's temp table is refused as the buffer manager does (bufmgr.c:662), without a
	// position, and at analysis, not at the first read (D9).
	if cl.Persistence == 't' && cl.Namespace != p.Path.Temp {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "cannot access temporary tables of other sessions")
	}
	// table_open refuses what has no rows to scan: an index and a composite type.
	switch cl.Kind {
	case 'i', 'I':
		e := p.errAt(pgerr.WrongObjectType, loc, "cannot open relation \"%s\"", cl.Name)
		e.Detail = "This operation is not supported for indexes."
		return nil, e
	case 'c':
		e := p.errAt(pgerr.WrongObjectType, loc, "cannot open relation \"%s\"", cl.Name)
		e.Detail = "This operation is not supported for composite types."
		return nil, e
	}
	attrs, err := p.Cat.Attributes(p.ctx, relid)
	if err != nil {
		return nil, err
	}

	// buildRelationAliases: the alias names go to the columns in order, a dropped column has the
	// name "" and takes none.
	eref := &Alias{Name: refname}
	var aliasNames []string
	if alias != nil {
		aliasNames = alias.ColNames
		alias.ColNames = nil
	}
	next, dropped := 0, 0
	for _, at := range attrs {
		switch {
		case at.IsDropped:
			if next < len(aliasNames) {
				alias.ColNames = append(alias.ColNames, "")
			}
			eref.ColNames = append(eref.ColNames, "")
			dropped++
		case next < len(aliasNames):
			alias.ColNames = append(alias.ColNames, aliasNames[next])
			eref.ColNames = append(eref.ColNames, aliasNames[next])
			next++
		default:
			eref.ColNames = append(eref.ColNames, at.Name)
		}
	}
	if next < len(aliasNames) {
		return nil, p.errAt(pgerr.InvalidColumnReference, -1, "table \"%s\" has %d columns available but %d columns specified",
			refname, len(attrs)-dropped, len(aliasNames))
	}

	rte := &RangeTblEntry{Kind: RTERelation, Alias: alias, Eref: eref, RelID: relid, Inh: inh, RelKind: cl.Kind, InFromCl: inFromCl}
	// A view in a FROM clause is the subquery of its rule, under the view's alias and column names
	// (ApplyRetrieveRule, rewriteHandler.c:1760). The entry keeps its RelID and RelKind 'v', which no
	// consumer reads for a subquery but FOR UPDATE OF, that finds the view by name. The target of a DML
	// statement stays a relation.
	if cl.Kind == 'v' && inFromCl && !p.NoViewExpansion {
		sub, err := p.viewQuery(relid, nil)
		if err != nil {
			return nil, err
		}
		rte.Kind, rte.Subquery, rte.Inh = RTESubquery, sub, false
	}
	item := &ScopeItem{Name: refname, RelID: relid, Aliased: alias != nil, RelVisible: true, ColsVisible: true, LateralOK: true, RTE: rte}
	p.addItem(item)
	for i, at := range attrs {
		c := ScopeCol{Name: eref.ColNames[i], Dropped: at.IsDropped}
		if !at.IsDropped {
			c.AttNum, c.Type, c.TypMod, c.Coll = int16(i+1), at.TypeID, at.TypMod, at.Collation
			c.RT, c.RTSyn, c.AttSyn = item.RTIndex, item.RTIndex, int16(i+1)
		}
		item.Cols = append(item.Cols, c)
	}
	return item, nil
}

// addSubquery is addRangeTableEntryForSubquery (parse_relation.c:1687): the entry for the subquery
// q, as a FROM item when inFromCl is set.
func (p *pstate) addSubquery(q *Query, alias *Alias, lateral, inFromCl bool) (*ScopeItem, error) {
	eref := copyAlias(alias)
	if eref == nil {
		eref = &Alias{Name: "unnamed_subquery"}
	}
	numAliases := len(eref.ColNames)
	item := &ScopeItem{Name: eref.Name, RelVisible: alias != nil, ColsVisible: true, LateralOK: true}
	varattno := 0
	var cols []ScopeCol
	for _, te := range q.TargetList {
		if te.ResJunk {
			continue
		}
		varattno++
		if varattno > numAliases {
			eref.ColNames = append(eref.ColNames, te.ResName)
		}
		cols = append(cols, ScopeCol{Name: eref.ColNames[varattno-1], AttNum: int16(varattno),
			Type: ExprType(te.Expr), TypMod: ExprTypMod(te.Expr), Coll: ExprCollation(te.Expr)})
	}
	if varattno < numAliases {
		return nil, p.errAt(pgerr.InvalidColumnReference, -1, "table \"%s\" has %d columns available but %d columns specified",
			eref.Name, varattno, numAliases)
	}
	item.RTE = &RangeTblEntry{Kind: RTESubquery, Subquery: q, Alias: alias, Eref: eref, Lateral: lateral, InFromCl: inFromCl}
	p.addItem(item)
	for i := range cols {
		cols[i].RT, cols[i].RTSyn, cols[i].AttSyn = item.RTIndex, item.RTIndex, cols[i].AttNum
	}
	item.Cols = cols
	return item, nil
}

// checkNameSpaceConflicts is checkNameSpaceConflicts (parse_relation.c:420): two visible items of
// the namespaces ns1 and ns2 must not have the same name, unless both are relations, or views, without
// an alias that differ by schema.
func (p *pstate) checkNameSpaceConflicts(ns1, ns2 []*ScopeItem) error {
	for _, a := range ns1 {
		if !a.RelVisible {
			continue
		}
		for _, b := range ns2 {
			if !b.RelVisible || a.Name != b.Name {
				continue
			}
			if a.RelID != 0 && !a.Aliased && b.RelID != 0 && !b.Aliased && a.RelID != b.RelID {
				continue
			}
			return p.errAt(pgerr.DuplicateAlias, -1, "table name \"%s\" specified more than once", a.Name)
		}
	}
	return nil
}

// setNamespaceLateralState is setNamespaceLateralState (parse_relation.c:3961).
func setNamespaceLateralState(ns []*ScopeItem, lateralOnly, lateralOK bool) {
	for _, item := range ns {
		item.LateralOnly, item.LateralOK = lateralOnly, lateralOK
	}
}

// setNamespaceColumnVisibility is setNamespaceColumnVisibility (parse_relation.c:3945).
func setNamespaceColumnVisibility(ns []*ScopeItem, visible bool) {
	for _, item := range ns {
		item.ColsVisible = visible
	}
}
