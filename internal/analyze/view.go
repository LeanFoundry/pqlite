package analyze

import (
	"reflect"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// viewRule is the stored query of the view relid, decoded anew: a decoded tree shares nothing with
// the catalog's text or with an earlier decode, so the caller may change it. The locations in it are
// those of the CREATE VIEW text, not of the query being analyzed, and are reset to unknown.
func (p *pstate) viewRule(relid uint32, name string) (*Query, error) {
	rw, err := p.Cat.RewriteOf(p.ctx, relid)
	if err != nil {
		return nil, err
	}
	if rw == nil {
		return nil, pgerr.New(pgerr.InternalError, `could not find the _RETURN rule of view "%s"`, name)
	}
	n, err := UnmarshalNode(rw.Action)
	if err != nil {
		return nil, pgerr.New(pgerr.InternalError, `invalid stored query of view "%s": %v`, name, err)
	}
	q, ok := n.(*Query)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, `invalid stored query of view "%s": not a Query`, name)
	}
	resetLocations(reflect.ValueOf(q))
	return q, nil
}

// resetLocations sets every Loc field of the tree under v to -1, as PostgreSQL's readfuncs do.
func resetLocations(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			resetLocations(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			resetLocations(v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Field(i)
			if v.Type().Field(i).Name == "Loc" && f.Kind() == reflect.Int {
				f.SetInt(-1)
				continue
			}
			resetLocations(f)
		}
	}
}

// viewQuery is the query that stands for the view relid in a FROM clause (ApplyRetrieveRule,
// rewriteHandler.c:1760): its stored query, with the views in that expanded in turn. stack holds the
// views being expanded, which a view must not use.
func (p *pstate) viewQuery(relid uint32, stack []uint32) (*Query, error) {
	cl, err := p.Cat.Class(p.ctx, relid)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	if slices.Contains(stack, relid) {
		return nil, pgerr.New(pgerr.InvalidObjectDefinition, `infinite recursion detected in rules for relation "%s"`, cl.Name)
	}
	q, err := p.viewRule(relid, cl.Name)
	if err != nil {
		return nil, err
	}
	if err := p.expandViews(q, append(stack, relid)); err != nil {
		return nil, err
	}
	return q, nil
}

// expandViews turns each view in the range table of q, and of the queries inside it, into the
// subquery of its rule. The stored query of a view keeps the views it uses as relations, which is
// what the dependencies of its rule name.
func (p *pstate) expandViews(q *Query, stack []uint32) error {
	var err error
	// sublinks expands the views of the queries in the sub-SELECTs of e, which Walk does not enter.
	sublinks := func(e Expr) {
		Walk(e, func(n Expr) bool {
			if sl, ok := n.(*SubLink); ok && err == nil && sl.Subselect != nil {
				err = p.expandViews(sl.Subselect, stack)
			}
			return err == nil
		})
	}
	for _, rte := range q.RTable {
		switch rte.Kind {
		case RTERelation:
			if rte.RelKind != 'v' {
				continue
			}
			sub, err := p.viewQuery(rte.RelID, stack)
			if err != nil {
				return err
			}
			if err := p.refreshViewNames(rte); err != nil {
				return err
			}
			rte.Kind, rte.Subquery, rte.Inh = RTESubquery, sub, false
		case RTESubquery:
			err = p.expandViews(rte.Subquery, stack)
		case RTEJoin:
			for _, e := range rte.JoinAliasVars {
				sublinks(e)
			}
		case RTEValues:
			for _, row := range rte.ValuesLists {
				for _, e := range row {
					sublinks(e)
				}
			}
		case RTEFunction:
			for _, e := range rte.Funcs {
				sublinks(e)
			}
		case RTEGroup:
			for _, e := range rte.GroupExprs {
				sublinks(e)
			}
		}
		if err != nil {
			return err
		}
	}
	for _, l := range [][]*TargetEntry{q.TargetList, q.ReturningList} {
		for _, te := range l {
			sublinks(te.Expr)
		}
	}
	if oc := q.OnConflict; oc != nil {
		for _, ie := range oc.ArbiterElems {
			sublinks(ie.Expr)
		}
		sublinks(oc.ArbiterWhere)
		for _, te := range oc.Set {
			sublinks(te.Expr)
		}
		sublinks(oc.Where)
	}
	for _, a := range q.MergeActionList {
		sublinks(a.Qual)
		for _, te := range a.TargetList {
			sublinks(te.Expr)
		}
	}
	sublinks(q.MergeJoinCondition)
	if q.JoinTree != nil {
		for _, n := range q.JoinTree.FromList {
			expandJoinQuals(n, sublinks)
		}
		sublinks(q.JoinTree.Quals)
	}
	sublinks(q.HavingQual)
	sublinks(q.LimitOffset)
	sublinks(q.LimitCount)
	return err
}

// expandJoinQuals calls f on the conditions of the joins under n.
func expandJoinQuals(n JoinNode, f func(Expr)) {
	if j, ok := n.(*JoinExpr); ok {
		expandJoinQuals(j.Larg, f)
		expandJoinQuals(j.Rarg, f)
		f(j.Quals)
	}
}

// refreshViewNames gives the entry of a view inside a stored query the column names that the
// catalog has now, as addRelation does for a view of the statement: the alias names first, then those
// of pg_attribute.
func (p *pstate) refreshViewNames(rte *RangeTblEntry) error {
	attrs, err := p.Cat.Attributes(p.ctx, rte.RelID)
	if err != nil {
		return err
	}
	names := make([]string, len(attrs))
	for i, at := range attrs {
		names[i] = at.Name
		if rte.Alias != nil && i < len(rte.Alias.ColNames) {
			names[i] = rte.Alias.ColNames[i]
		}
	}
	rte.Eref.ColNames = names
	return nil
}
