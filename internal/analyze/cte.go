package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformWithClause is transformWithClause (parse_cte.c:110): the WITH items of one query level are
// analyzed in order, each visible to those after it, and the result is the list of the level, which is
// also its CTE namespace (p_ctenamespace). An item that is not yet visible is in futureCTEs, so that a
// reference to it gets the hint. With WITH RECURSIVE every item is visible to all, and the items are
// put in an order that has no forward reference.
func (p *pstate) transformWithClause(w *nodes.WithClause) ([]*CommonTableExpr, error) {
	var raws []*nodes.CommonTableExpr
	for _, n := range w.Ctes.Items {
		raws = append(raws, n.(*nodes.CommonTableExpr))
	}
	for i, raw := range raws {
		for _, raw2 := range raws[i+1:] {
			if raw.Ctename == raw2.Ctename {
				return nil, p.errAt(pgerr.DuplicateAlias, raw2.Loc.Start, "WITH query name \"%s\" specified more than once", raw2.Ctename)
			}
		}
		if _, ok := raw.Ctequery.(*nodes.SelectStmt); !ok {
			p.hasModifyingCTE = true
		}
	}
	items := make([]*recItem, len(raws))
	for i, raw := range raws {
		cte := &CommonTableExpr{Name: raw.Ctename, Materialize: byte(raw.Ctematerialized), Loc: raw.Loc.Start}
		if raw.Aliascolnames != nil {
			for _, c := range raw.Aliascolnames.Items {
				cte.AliasColNames = append(cte.AliasColNames, c.(*nodes.String).Str)
			}
		}
		items[i] = &recItem{cte: cte, raw: raw, id: i}
	}
	if w.Recursive {
		items, err := p.orderRecursiveItems(items)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			p.ctes = append(p.ctes, it.cte)
		}
		for _, it := range items {
			if err := p.analyzeCTE(it.cte, it.raw); err != nil {
				return nil, err
			}
		}
		return p.ctes, nil
	}
	for _, raw := range raws {
		p.futureCTEs = append(p.futureCTEs, raw.Ctename)
	}
	for _, it := range items {
		if err := p.analyzeCTE(it.cte, it.raw); err != nil {
			return nil, err
		}
		p.ctes = append(p.ctes, it.cte)
		p.futureCTEs = p.futureCTEs[1:]
	}
	return p.ctes, nil
}

// analyzeCTE is analyzeCTE (parse_cte.c:262): the query of one item and its output columns. The SEARCH
// and CYCLE clauses are 0A000.
func (p *pstate) analyzeCTE(cte *CommonTableExpr, raw *nodes.CommonTableExpr) error {
	if s, ok := raw.SearchClause.(*nodes.CTESearchClause); ok {
		return p.unsupported(s.Loc.Start, "SEARCH")
	}
	if c, ok := raw.CycleClause.(*nodes.CTECycleClause); ok {
		return p.unsupported(c.Loc.Start, "CYCLE")
	}
	sub := p.subState(true)
	sub.parentCTE = cte
	q, err := sub.transformStmt(raw.Ctequery, false)
	if err != nil {
		return err
	}
	// A data-modifying item is allowed only at the top level, where it is clear when it runs.
	if q.CommandType != CmdSelect && p.parent != nil {
		return p.errAt(pgerr.FeatureNotSupported, cte.Loc, "WITH clause containing a data-modifying statement must be at the top level")
	}
	cte.Query = q
	if !cte.Recursive {
		return p.analyzeCTETargetList(cte, CTETargetList(q))
	}
	// The columns were settled from the non-recursive term; the query must have given the same ones,
	// as the recursive term could have overridden the types and there is no way to fix that.
	varattno := 0
	for _, te := range CTETargetList(q) {
		if te.ResJunk {
			continue
		}
		varattno++
		typ, typmod := ExprType(te.Expr), ExprTypMod(te.Expr)
		if typ != cte.ColTypes[varattno-1] || typmod != cte.ColTypMods[varattno-1] {
			want, err := p.formatType(p.ctx, cte.ColTypes[varattno-1], cte.ColTypMods[varattno-1])
			if err != nil {
				return err
			}
			got, err := p.formatType(p.ctx, typ, typmod)
			if err != nil {
				return err
			}
			e := p.errAt(pgerr.DatatypeMismatch, ExprLocation(te.Expr), "recursive query \"%s\" column %d has type %s in non-recursive term but type %s overall",
				cte.Name, varattno, want, got)
			e.Hint = "Cast the output of the non-recursive term to the correct type."
			return e
		}
		if coll := ExprCollation(te.Expr); coll != cte.ColCollations[varattno-1] {
			want, err := p.CollationName(p.ctx, cte.ColCollations[varattno-1])
			if err != nil {
				return err
			}
			got, err := p.CollationName(p.ctx, coll)
			if err != nil {
				return err
			}
			e := p.errAt(pgerr.CollationMismatch, ExprLocation(te.Expr), "recursive query \"%s\" column %d has collation \"%s\" in non-recursive term but collation \"%s\" overall",
				cte.Name, varattno, want, got)
			e.Hint = "Use the COLLATE clause to set the collation of the non-recursive term."
			return e
		}
	}
	return nil
}

// analyzeCTETargetList is analyzeCTETargetList (parse_cte.c:566): the names, types, typmods and
// collations of the output columns of cte, from tlist; the names that the item lists come first.
func (p *pstate) analyzeCTETargetList(cte *CommonTableExpr, tlist []*TargetEntry) error {
	cte.ColNames = slices.Clone(cte.AliasColNames)
	numAliases := len(cte.AliasColNames)
	varattno := 0
	for _, te := range tlist {
		if te.ResJunk {
			continue
		}
		varattno++
		if varattno > numAliases {
			cte.ColNames = append(cte.ColNames, te.ResName)
		}
		typ, typmod, coll := ExprType(te.Expr), ExprTypMod(te.Expr), ExprCollation(te.Expr)
		// A recursive item has its unknown columns exposed as text, before its recursive term is
		// analyzed; a COLLATE on the column stays.
		if cte.Recursive && typ == pgoid.UNKNOWNOID {
			typ, typmod = pgoid.TEXTOID, -1
			if coll == 0 {
				coll = pgoid.DEFAULT_COLLATION_OID
			}
		}
		cte.ColTypes = append(cte.ColTypes, typ)
		cte.ColTypMods = append(cte.ColTypMods, typmod)
		cte.ColCollations = append(cte.ColCollations, coll)
	}
	if varattno < numAliases {
		return p.errAt(pgerr.InvalidColumnReference, cte.Loc, "WITH query \"%s\" has %d columns available but %d columns specified",
			cte.Name, varattno, numAliases)
	}
	return nil
}

// scanNameSpaceForCTE is scanNameSpaceForCTE (parse_relation.c:290): the item named name in the
// innermost query level that has one, and how many levels up that is.
func (p *pstate) scanNameSpaceForCTE(name string) (*CommonTableExpr, int) {
	levelsUp := 0
	for ps := p; ps != nil; ps, levelsUp = ps.parent, levelsUp+1 {
		for _, cte := range ps.ctes {
			if cte.Name == name {
				return cte, levelsUp
			}
		}
	}
	return nil, 0
}

// isFutureCTE is isFutureCTE (parse_relation.c:321): name is a WITH item that is not yet visible.
func (p *pstate) isFutureCTE(name string) bool {
	for ps := p; ps != nil; ps = ps.parent {
		if slices.Contains(ps.futureCTEs, name) {
			return true
		}
	}
	return false
}

// cteForRTE is GetCTEForRTE (parse_relation.c:1650): the item that rte names, as seen from a Var
// netLevelsUp levels above this one.
func (p *pstate) cteForRTE(rte *RangeTblEntry, netLevelsUp int) *CommonTableExpr {
	ps := p
	for range rte.CTELevelsUp + netLevelsUp {
		ps = ps.parent
	}
	for _, cte := range ps.ctes {
		if cte.Name == rte.CTEName {
			return cte
		}
	}
	return nil
}

// addCTE is addRangeTableEntryForCTE (parse_relation.c:2364): the entry for a reference to cte, found
// levelsUp levels up, as a FROM item when inFromCl is set. The item is not in the namespace yet.
func (p *pstate) addCTE(cte *CommonTableExpr, levelsUp int, rv *nodes.RangeVar, inFromCl bool) (*ScopeItem, error) {
	alias := aliasOf(rv.Alias)
	refname := cte.Name
	if alias != nil {
		refname = alias.Name
	}
	selfRef := cte.Query == nil
	if !selfRef {
		cte.RefCount++
		// A reference to a data-modifying item needs its RETURNING list.
		if cte.Query.CommandType != CmdSelect && len(cte.Query.ReturningList) == 0 {
			return nil, p.errAt(pgerr.FeatureNotSupported, rv.Loc.Start, "WITH query \"%s\" does not have a RETURNING clause", cte.Name)
		}
	}
	eref := copyAlias(alias)
	if eref == nil {
		eref = &Alias{Name: refname}
	}
	numAliases := len(eref.ColNames)
	if numAliases < len(cte.ColNames) {
		eref.ColNames = append(eref.ColNames, cte.ColNames[numAliases:]...)
	}
	if len(cte.ColNames) < numAliases {
		return nil, p.errAt(pgerr.InvalidColumnReference, -1, "table \"%s\" has %d columns available but %d columns specified",
			refname, len(cte.ColNames), numAliases)
	}
	rte := &RangeTblEntry{Kind: RTECTE, CTEName: cte.Name, CTELevelsUp: levelsUp, SelfReference: selfRef, Alias: alias, Eref: eref,
		ColTypes: slices.Clone(cte.ColTypes), ColTypMods: slices.Clone(cte.ColTypMods), ColCollations: slices.Clone(cte.ColCollations), InFromCl: inFromCl}
	item := &ScopeItem{Name: refname, RelVisible: true, ColsVisible: true, LateralOK: true, RTE: rte}
	p.addItem(item)
	for i, name := range eref.ColNames {
		item.Cols = append(item.Cols, ScopeCol{Name: name, AttNum: int16(i + 1), Type: cte.ColTypes[i], TypMod: cte.ColTypMods[i], Coll: cte.ColCollations[i],
			RT: item.RTIndex, RTSyn: item.RTIndex, AttSyn: int16(i + 1)})
	}
	return item, nil
}

// cteItem is getNSItemForSpecialRelationTypes (parse_clause.c:1010): the entry for rv when it names a
// WITH item, nil when it does not. A name with a schema never does.
func (p *pstate) cteItem(rv *nodes.RangeVar) (*ScopeItem, error) {
	if rv.Schemaname != "" {
		return nil, nil
	}
	cte, levelsUp := p.scanNameSpaceForCTE(rv.Relname)
	if cte == nil {
		return nil, nil
	}
	return p.addCTE(cte, levelsUp, rv, true)
}

// HasCTE says that q, or a query inside it, has a WITH clause.
func HasCTE(q *Query) bool {
	if len(q.CTEList) > 0 {
		return true
	}
	found := slices.ContainsFunc(q.RTable, func(rte *RangeTblEntry) bool { return rte.Kind == RTESubquery && HasCTE(rte.Subquery) })
	walkQueryLevels(q, 0, func(n Expr, _ int) bool {
		if s, ok := n.(*SubLink); ok && s.Subselect != nil {
			found = found || HasCTE(s.Subselect)
		}
		return !found
	})
	return found
}
