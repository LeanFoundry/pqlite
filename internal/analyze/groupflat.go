package analyze

import "context"

// groupFlattener is flatten_join_alias_vars_context of flatten_group_exprs_mutator (var.c:1105): it replaces
// a Var of the *GROUP* entry of q by the grouping expression that the entry holds.
type groupFlattener struct {
	q   *Query
	sub int
}

// FlattenGroupExprs is flatten_group_exprs (var.c:1073) of the target list and HAVING of q, which a query that
// has a *GROUP* entry (HasGroupRTE) needs before it is printed: the Vars of the entry in them become copies of the
// grouping expressions. q is changed.
func FlattenGroupExprs(q *Query) {
	f := &groupFlattener{q: q}
	q.TargetList = mapTargets(q.TargetList, f.mutate)
	if q.HavingQual != nil {
		q.HavingQual = f.mutate(q.HavingQual)
	}
}

func (f *groupFlattener) query(q *Query) *Query {
	f.sub++
	defer func() { f.sub-- }()
	c := mapQuery(q, f.mutate, f.query, false)
	// QTW_IGNORE_GROUPEXPRS: the grouping expressions of the sub-SELECT's own entry stay as they are.
	for i, rte := range c.RTable {
		if rte.Kind == RTEGroup && q.RTable[i] != rte {
			r := *rte
			r.GroupExprs = q.RTable[i].GroupExprs
			c.RTable[i] = &r
		}
	}
	return c
}

func (f *groupFlattener) mutate(e Expr) Expr {
	switch n := e.(type) {
	case nil:
		return nil
	case *Var:
		if n.LevelsUp != f.sub || n.RT < 1 || n.RT > len(f.q.RTable) {
			return e
		}
		rte := f.q.RTable[n.RT-1]
		if rte.Kind != RTEGroup || n.Att < 1 || int(n.Att) > len(rte.GroupExprs) {
			return e
		}
		nv := copyExpr(rte.GroupExprs[n.Att-1])
		// An expression carried down from an upper query has the levels of the query it is in.
		if f.sub != 0 {
			Walk(nv, func(x Expr) bool {
				if v, ok := x.(*Var); ok {
					v.LevelsUp += f.sub
				}
				return true
			})
		}
		if v, ok := nv.(*Var); ok {
			v.Loc = n.Loc
		}
		return nv
	case *Aggref:
		if n.LevelsUp == f.sub {
			// Only the direct arguments can hold grouped Vars.
			c := *n
			c.DirectArgs = mapOpts(n.DirectArgs, f.mutate)
			return &c
		}
		if n.LevelsUp > f.sub {
			return e
		}
	case *GroupingFunc:
		if n.LevelsUp >= f.sub {
			return e
		}
	case *SubLink:
		c := mapExpr(n, f.mutate).(*SubLink)
		c.Subselect = f.query(c.Subselect)
		return c
	}
	return mapExpr(e, f.mutate)
}

// SortOperators is lookup_type_cache for TYPECACHE_LT_OPR and TYPECACHE_GT_OPR: the "<" and ">" operators of the
// default btree operator class of typ, 0 for a type that has none.
func (a *Analyzer) SortOperators(ctx context.Context, typ uint32) (lt, gt uint32, err error) {
	ops, err := a.state(ctx, "", nil, 0).typeSortOps(typ)
	return ops.lt, ops.gt, err
}
