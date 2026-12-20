package analyze

import (
	"reflect"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// walkLevels is the walker of nodeFuncs.c over a tree that has sub-SELECTs: it calls fn on e and,
// while fn returns true, on each subexpression and, for a SubLink, on the expressions of its
// query. sub is the number of query levels below the starting one, plus start: a sub-SELECT is
// one level further.
func walkLevels(e Expr, sub int, fn func(n Expr, sub int) bool) {
	if e == nil || !fn(e, sub) {
		return
	}
	for _, c := range children(e) {
		walkLevels(c, sub, fn)
	}
	if sl, ok := e.(*SubLink); ok && sl.Subselect != nil {
		walkQueryLevels(sl.Subselect, sub+1, fn)
	}
}

// WalkLevels is walkLevels from the level of e: sub, the number of query levels below it, is 0 at e itself
// and one more in each sub-SELECT.
func WalkLevels(e Expr, fn func(n Expr, sub int) bool) { walkLevels(e, 0, fn) }

// walkQueryLevels is query_tree_walker: walkLevels on the expressions of q, its RETURNING list and
// the join conditions among them, those of its range table entries (join alias variables, VALUES rows, *GROUP*
// expressions) and on its sub-SELECTs in FROM and the queries of its WITH items.
func walkQueryLevels(q *Query, sub int, fn func(n Expr, sub int) bool) {
	for _, te := range q.TargetList {
		walkLevels(te.Expr, sub, fn)
	}
	for _, te := range q.ReturningList {
		walkLevels(te.Expr, sub, fn)
	}
	if oc := q.OnConflict; oc != nil {
		for _, ie := range oc.ArbiterElems {
			walkLevels(ie.Expr, sub, fn)
		}
		walkLevels(oc.ArbiterWhere, sub, fn)
		for _, te := range oc.Set {
			walkLevels(te.Expr, sub, fn)
		}
		walkLevels(oc.Where, sub, fn)
	}
	for _, a := range q.MergeActionList {
		walkLevels(a.Qual, sub, fn)
		for _, te := range a.TargetList {
			walkLevels(te.Expr, sub, fn)
		}
	}
	walkLevels(q.MergeJoinCondition, sub, fn)
	if q.JoinTree != nil {
		for _, n := range q.JoinTree.FromList {
			walkJoinQuals(n, sub, fn)
		}
		walkLevels(q.JoinTree.Quals, sub, fn)
	}
	walkLevels(q.HavingQual, sub, fn)
	for _, wc := range q.WindowClause {
		walkLevels(wc.StartOffset, sub, fn)
		walkLevels(wc.EndOffset, sub, fn)
	}
	walkLevels(q.LimitOffset, sub, fn)
	walkLevels(q.LimitCount, sub, fn)
	for _, cte := range q.CTEList {
		walkQueryLevels(cte.Query, sub+1, fn)
	}
	for _, rte := range q.RTable {
		switch rte.Kind {
		case RTESubquery:
			walkQueryLevels(rte.Subquery, sub+1, fn)
		case RTEJoin:
			for _, e := range rte.JoinAliasVars {
				walkLevels(e, sub, fn)
			}
		case RTEValues:
			for _, row := range rte.ValuesLists {
				for _, e := range row {
					walkLevels(e, sub, fn)
				}
			}
		case RTEFunction:
			for _, e := range rte.Funcs {
				walkLevels(e, sub, fn)
			}
		case RTEGroup:
			for _, e := range rte.GroupExprs {
				walkLevels(e, sub, fn)
			}
		}
	}
}

func walkJoinQuals(n JoinNode, sub int, fn func(n Expr, sub int) bool) {
	if j, ok := n.(*JoinExpr); ok {
		walkJoinQuals(j.Larg, sub, fn)
		walkJoinQuals(j.Rarg, sub, fn)
		walkLevels(j.Quals, sub, fn)
	}
}

// locateAggOfLevel is locate_agg_of_level: the location of the first aggregate of the level in e, -1
// if there is none.
func locateAggOfLevel(e Expr, level int) int {
	loc := -1
	walkLevels(e, level, func(n Expr, sub int) bool {
		switch a := n.(type) {
		case *Aggref:
			if a.LevelsUp == sub && a.Loc >= 0 && loc < 0 {
				loc = a.Loc
			}
		case *GroupingFunc:
			if a.LevelsUp == sub && a.Loc >= 0 && loc < 0 {
				loc = a.Loc
			}
		}
		return loc < 0
	})
	return loc
}

// containsAggOfLevel is contain_aggs_of_level.
func containsAggOfLevel(e Expr, level int) bool {
	found := false
	walkLevels(e, level, func(n Expr, sub int) bool {
		switch a := n.(type) {
		case *Aggref:
			found = found || a.LevelsUp == sub
		case *GroupingFunc:
			found = found || a.LevelsUp == sub
		}
		return !found
	})
	return found
}

// transformAggregateCall is transformAggregateCall (parse_agg.c:112) for a plain aggregate: the
// arguments become target entries, with the ORDER BY and DISTINCT items after them, and the
// level of the call is settled.
func (p *pstate) transformAggregateCall(agg *Aggref, args []Expr, aggorder *nodes.List, distinct bool) error {
	var tlist []*TargetEntry
	attno := int16(1)
	for _, a := range args {
		tlist = append(tlist, &TargetEntry{Expr: a, ResNo: attno})
		attno++
	}
	// New entries of ORDER BY and DISTINCT are numbered from the end of the arguments.
	saved := p.nextResNo
	p.nextResNo = attno
	torder, err := p.transformSortClause(aggorder, &tlist, ExprKindOrderBy, true)
	if err != nil {
		return err
	}
	var tdistinct []*SortGroupClause
	if distinct {
		if tdistinct, err = p.transformDistinctClause(&tlist, torder, true); err != nil {
			return err
		}
		for _, sc := range tdistinct {
			if sc.SortOp != 0 {
				continue
			}
			tle, err := sortGroupTLE(sc.TLESortGroupRef, tlist)
			if err != nil {
				return err
			}
			name, err := p.typeName(ExprType(tle.Expr))
			if err != nil {
				return err
			}
			e := p.errAt(pgerr.UndefinedFunction, ExprLocation(tle.Expr), "could not identify an ordering operator for type %s", name)
			e.Detail = "Aggregates with DISTINCT must be able to sort their inputs."
			return e
		}
	}
	p.nextResNo = saved
	agg.Args, agg.Order, agg.Distinct = tlist, torder, tdistinct
	// The types come last: ORDER BY and DISTINCT may have turned an unknown literal into text.
	for _, te := range tlist {
		if !te.ResJunk {
			agg.ArgTypes = append(agg.ArgTypes, ExprType(te.Expr))
		}
	}
	return p.checkAggLevels(agg)
}

// checkAggLevels is check_agglevels_and_constraints (parse_agg.c:296) for an Aggref: it sets the
// level, marks the query of that level as having aggregates, and rejects a call where the clause
// of that query does not allow one.
func (p *pstate) checkAggLevels(agg *Aggref) error {
	level, err := p.checkAggArguments(agg)
	if err != nil {
		return err
	}
	agg.LevelsUp = level
	return p.checkAggClause(level, agg.Loc, "aggregate functions")
}

// checkAggClause is the rest of check_agglevels_and_constraints: it marks the query of the level as
// having aggregates, and rejects a call of subject ("aggregate functions" or "grouping operations")
// where the clause of that query does not allow one.
func (p *pstate) checkAggClause(level, loc int, subject string) error {
	ps := p
	for i := level; i > 0 && ps.parent != nil; i-- {
		ps = ps.parent
	}
	ps.hasAggs = true
	switch ps.kind {
	case ExprKindJoinOn:
		return p.errAt(pgerr.GroupingError, loc, "%s are not allowed in JOIN conditions", subject)
	case ExprKindFromSubselect:
		return p.errAt(pgerr.GroupingError, loc, "%s are not allowed in FROM clause of their own query level", subject)
	case ExprKindFromFunction:
		return p.errAt(pgerr.GroupingError, loc, "%s are not allowed in functions in FROM", subject)
	case ExprKindWhere, ExprKindFilter, ExprKindGroupBy, ExprKindLimit, ExprKindOffset, ExprKindValues, ExprKindValuesSingle, ExprKindUpdateSource, ExprKindReturning, ExprKindMergeReturning,
		ExprKindWindowFrameRange, ExprKindWindowFrameRows, ExprKindWindowFrameGroups:
		return p.errAt(pgerr.GroupingError, loc, "%s are not allowed in %s", subject, exprKindName(ps.kind))
	}
	if plural := storedExprName(ps.kind); plural != "" {
		return p.errAt(pgerr.GroupingError, loc, "%s are not allowed in %s", subject, plural)
	}
	return nil
}

// checkAggArguments is check_agg_arguments (parse_agg.c:645): the level of the aggregate, the
// lowest level of the Vars and aggregates in its arguments and filter; 0 if there are none. An
// aggregate of that same level inside is 42803.
func (p *pstate) checkAggArguments(agg *Aggref) (int, error) {
	minVar, minAgg := -1, -1
	var bad Expr // the first set-returning function or window function
	scan := func(e Expr) {
		walkLevels(e, 0, func(n Expr, sub int) bool {
			switch n := n.(type) {
			case *FuncExpr:
				// A set-returning function is refused unless it is inside a sub-select of the arguments.
				if n.RetSet && sub == 0 && bad == nil {
					bad = n
				}
			case *WindowFunc:
				if sub == 0 && bad == nil {
					bad = n
				}
			case *Var:
				if l := n.LevelsUp - sub; l >= 0 && (minVar < 0 || l < minVar) {
					minVar = l
				}
				return false
			case *Aggref:
				if l := n.LevelsUp - sub; l >= 0 && (minAgg < 0 || l < minAgg) {
					minAgg = l
				}
			case *GroupingFunc:
				// Like an aggregate for the level, but its arguments are looked at too.
				if l := n.LevelsUp - sub; l >= 0 && (minAgg < 0 || l < minAgg) {
					minAgg = l
				}
			}
			return true
		})
	}
	for _, te := range agg.Args {
		scan(te.Expr)
	}
	scan(agg.Filter)
	if w, ok := bad.(*WindowFunc); ok {
		return 0, p.errAt(pgerr.GroupingError, w.Loc, "aggregate function calls cannot contain window function calls")
	}
	if bad != nil {
		e := p.errAt(pgerr.FeatureNotSupported, ExprLocation(bad), "aggregate function calls cannot contain set-returning function calls")
		e.Hint = "You might be able to move the set-returning function into a LATERAL FROM item."
		return 0, e
	}
	level := 0
	switch {
	case minVar < 0 && minAgg >= 0:
		level = minAgg
	case minVar >= 0 && minAgg < 0:
		level = minVar
	case minVar >= 0:
		level = min(minVar, minAgg)
	}
	if minAgg >= 0 && level == minAgg {
		loc := -1
		for _, te := range agg.Args {
			if loc = locateAggOfLevel(te.Expr, level); loc >= 0 {
				break
			}
		}
		if loc < 0 {
			loc = locateAggOfLevel(agg.Filter, level)
		}
		return 0, p.errAt(pgerr.GroupingError, loc, "aggregate function calls cannot be nested")
	}
	return level, nil
}

// The field types that mapExpr maps.
var (
	exprIface     = reflect.TypeFor[Expr]()
	exprSliceType = reflect.TypeFor[[]Expr]()
	tlistType     = reflect.TypeFor[[]*TargetEntry]()
	caseWhenType  = reflect.TypeFor[[]*CaseWhen]()
)

// mapExpr is expression_tree_mutator: a copy of e, with f applied to each direct subexpression, and
// to the expressions of the target entries of an Aggref. Slices are new; a sub-SELECT of a SubLink
// stays where it is, for the caller to treat.
func mapExpr(e Expr, f func(Expr) Expr) Expr {
	if e == nil {
		return nil
	}
	v := reflect.New(reflect.TypeOf(e).Elem())
	v.Elem().Set(reflect.ValueOf(e).Elem())
	mapFields(v.Elem(), f)
	return v.Interface().(Expr)
}

func mapFields(v reflect.Value, f func(Expr) Expr) {
	for i := range v.NumField() {
		fv := v.Field(i)
		switch fv.Type() {
		case exprIface:
			if !fv.IsNil() {
				setExpr(fv, f(fv.Interface().(Expr)))
			}
		case exprSliceType:
			if fv.IsNil() {
				continue
			}
			out := make([]Expr, fv.Len())
			for j := range out {
				if !fv.Index(j).IsNil() { // a SubscriptingRef bound that a slice omits
					out[j] = f(fv.Index(j).Interface().(Expr))
				}
			}
			fv.Set(reflect.ValueOf(out))
		case tlistType:
			if !fv.IsNil() {
				fv.Set(reflect.ValueOf(mapTargets(fv.Interface().([]*TargetEntry), f)))
			}
		case caseWhenType:
			if fv.IsNil() {
				continue
			}
			out := make([]*CaseWhen, fv.Len())
			for j := range out {
				w := *fv.Index(j).Interface().(*CaseWhen)
				w.Cond, w.Result = f(w.Cond), f(w.Result)
				out[j] = &w
			}
			fv.Set(reflect.ValueOf(out))
		default:
			if fv.Kind() == reflect.Struct {
				mapFields(fv, f)
			}
		}
	}
}

func setExpr(v reflect.Value, e Expr) {
	if e == nil {
		v.SetZero()
		return
	}
	v.Set(reflect.ValueOf(e))
}

// mapTargets is a copy of the target entries with f applied to their expressions.
func mapTargets(l []*TargetEntry, f func(Expr) Expr) []*TargetEntry {
	if l == nil {
		return nil
	}
	out := make([]*TargetEntry, len(l))
	for i, te := range l {
		c := *te
		c.Expr = f(te.Expr)
		out[i] = &c
	}
	return out
}

// copyExpr is copyObject of an expression that has no sub-SELECT.
func copyExpr(e Expr) Expr { return mapExpr(e, copyExpr) }

// mapQuery is query_tree_mutator: a copy of q with f applied to its target and RETURNING lists, join
// conditions, HAVING and LIMIT expressions and to the expressions of its range table entries (VALUES
// rows, *GROUP* expressions, and join alias variables unless ignoreJoinAliases, which is
// QTW_IGNORE_JOINALIASES), and sub applied to the sub-SELECTs in FROM and the queries of its WITH items.
func mapQuery(q *Query, f func(Expr) Expr, sub func(*Query) *Query, ignoreJoinAliases bool) *Query {
	opt := func(e Expr) Expr {
		if e == nil {
			return nil
		}
		return f(e)
	}
	c := *q
	c.TargetList = mapTargets(q.TargetList, f)
	c.ReturningList = mapTargets(q.ReturningList, f)
	if q.OnConflict != nil {
		oc := *q.OnConflict
		oc.ArbiterElems = make([]*InferenceElem, len(q.OnConflict.ArbiterElems))
		for i, ie := range q.OnConflict.ArbiterElems {
			e := *ie
			e.Expr = f(ie.Expr)
			oc.ArbiterElems[i] = &e
		}
		oc.ArbiterWhere, oc.Set, oc.Where = opt(q.OnConflict.ArbiterWhere), mapTargets(q.OnConflict.Set, f), opt(q.OnConflict.Where)
		c.OnConflict = &oc
	}
	if q.MergeActionList != nil {
		c.MergeActionList = make([]*MergeAction, len(q.MergeActionList))
		for i, a := range q.MergeActionList {
			n := *a
			n.Qual, n.TargetList = opt(a.Qual), mapTargets(a.TargetList, f)
			c.MergeActionList[i] = &n
		}
	}
	c.MergeJoinCondition = opt(q.MergeJoinCondition)
	if q.JoinTree != nil {
		jt := *q.JoinTree
		jt.FromList = make([]JoinNode, len(q.JoinTree.FromList))
		for i, n := range q.JoinTree.FromList {
			jt.FromList[i] = mapJoinNode(n, opt)
		}
		jt.Quals = opt(jt.Quals)
		c.JoinTree = &jt
	}
	c.HavingQual, c.LimitOffset, c.LimitCount = opt(q.HavingQual), opt(q.LimitOffset), opt(q.LimitCount)
	if len(q.WindowClause) > 0 {
		c.WindowClause = make([]*WindowClause, len(q.WindowClause))
		for i, wc := range q.WindowClause {
			n := *wc
			n.StartOffset, n.EndOffset = opt(wc.StartOffset), opt(wc.EndOffset)
			c.WindowClause[i] = &n
		}
	}
	if len(q.CTEList) > 0 {
		c.CTEList = make([]*CommonTableExpr, len(q.CTEList))
		for i, cte := range q.CTEList {
			n := *cte
			n.Query = sub(cte.Query)
			c.CTEList[i] = &n
		}
	}
	c.RTable = slices.Clone(q.RTable)
	for i, rte := range c.RTable {
		r := *rte
		switch rte.Kind {
		case RTESubquery:
			r.Subquery = sub(rte.Subquery)
		case RTEJoin:
			if ignoreJoinAliases {
				continue
			}
			r.JoinAliasVars = mapOpts(rte.JoinAliasVars, opt)
		case RTEValues:
			r.ValuesLists = make([][]Expr, len(rte.ValuesLists))
			for j, row := range rte.ValuesLists {
				r.ValuesLists[j] = mapOpts(row, opt)
			}
		case RTEFunction:
			r.Funcs = mapOpts(rte.Funcs, opt)
		case RTEGroup:
			r.GroupExprs = mapOpts(rte.GroupExprs, opt)
		default:
			continue
		}
		c.RTable[i] = &r
	}
	return &c
}

func mapOpts(l []Expr, f func(Expr) Expr) []Expr {
	c := make([]Expr, len(l))
	for i, e := range l {
		c[i] = f(e)
	}
	return c
}

func mapJoinNode(n JoinNode, f func(Expr) Expr) JoinNode {
	j, ok := n.(*JoinExpr)
	if !ok {
		return n
	}
	c := *j
	c.Larg, c.Rarg, c.Quals = mapJoinNode(j.Larg, f), mapJoinNode(j.Rarg, f), f(j.Quals)
	return &c
}

// joinFlattener is flatten_join_alias_vars_context: it replaces a Var of a join by the expression
// the join gives for the column.
type joinFlattener struct {
	q   *Query
	sub int
	err error
}

// flattenJoinAliasVars is flatten_join_alias_vars (var.c) without a planner root.
func (p *pstate) flattenJoinAliasVars(q *Query, e Expr) (Expr, error) {
	f := &joinFlattener{q: q}
	r := f.mutate(e)
	return r, f.err
}

func (f *joinFlattener) query(q *Query) *Query {
	f.sub++
	defer func() { f.sub-- }()
	return mapQuery(q, f.mutate, f.query, true)
}

func (f *joinFlattener) mutate(e Expr) Expr {
	if e == nil || f.err != nil {
		return e
	}
	switch n := e.(type) {
	case *Var:
		if n.LevelsUp != f.sub {
			return e
		}
		rte := f.q.RTable[n.RT-1]
		// A whole-row reference is not supported, so there is none to expand.
		if rte.Kind != RTEJoin || n.Att <= 0 || rte.JoinAliasVars[n.Att-1] == nil {
			return e
		}
		nv := copyExpr(rte.JoinAliasVars[n.Att-1])
		// An alias carried down from an upper query has the levels of the query it is in.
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
		// The input of the join may itself be a join.
		nv = f.mutate(nv)
		if len(n.NullingRels) == 0 || f.err != nil {
			return nv
		}
		if !isStandardJoinAlias(nv, n) {
			f.err = pgerr.New(pgerr.InternalError, "unsupported join alias expression")
			return nv
		}
		addNullingRels(nv, n)
		return nv
	case *SubLink:
		c := mapExpr(n, f.mutate).(*SubLink)
		c.Subselect = f.query(c.Subselect)
		return c
	}
	return mapExpr(e, f.mutate)
}

// isStandardJoinAlias is is_standard_join_alias_expression: e is a Var or a coalesce, possibly
// under implicit casts, whose Vars can take the outer joins of the Var they stand for.
func isStandardJoinAlias(e Expr, old *Var) bool {
	switch n := e.(type) {
	case *Var:
		return n.LevelsUp == old.LevelsUp
	case *FuncExpr:
		return n.Format == CoerceImplicitCast && isStandardJoinAlias(n.Args[0], old)
	case *RelabelType:
		return n.Format == CoerceImplicitCast && isStandardJoinAlias(n.Arg, old)
	case *CoerceViaIO:
		return n.Format == CoerceImplicitCast && isStandardJoinAlias(n.Arg, old)
	case *CoalesceExpr:
		for _, a := range n.Args {
			if !isStandardJoinAlias(a, old) {
				return false
			}
		}
		return true
	}
	return false
}

// addNullingRels is adjust_standard_join_alias_expression: the outer joins of old go to the Vars
// of e, which is a copy that the caller owns.
func addNullingRels(e Expr, old *Var) {
	switch n := e.(type) {
	case *Var:
		n.NullingRels = unionInts(n.NullingRels, old.NullingRels)
	case *FuncExpr:
		addNullingRels(n.Args[0], old)
	case *RelabelType:
		addNullingRels(n.Arg, old)
	case *CoerceViaIO:
		addNullingRels(n.Arg, old)
	case *CoalesceExpr:
		for _, a := range n.Args {
			addNullingRels(a, old)
		}
	}
}

// groupMutator is substitute_grouped_columns_context.
type groupMutator struct {
	p            *pstate
	q            *Query
	groupClauses []*TargetEntry
	groupRT      int
	cols         []*TargetEntry // the group RTE's columns, as the clauses were before join aliases went
	haveNonVar   bool
	commonVars   []*Var
	gsetCommon   []int // the sort group references that every grouping set has
	sub          int
	err          error
}

// parseCheckAggregates is parseCheckAggregates (parse_agg.c:1138): the GROUP BY items become the range
// table entry *GROUP*, and the columns of the target list and HAVING that they cover become Vars of it,
// marked as nullable by the grouping when there are grouping sets. A column that is neither grouped nor
// inside an aggregate is 42803, and so is an argument of GROUPING() that is not a grouping expression.
func (p *pstate) parseCheckAggregates(q *Query) error {
	hasJoinRTEs := slices.ContainsFunc(q.RTable, func(r *RangeTblEntry) bool { return r.Kind == RTEJoin })
	m := &groupMutator{p: p, q: q}
	if q.GroupingSets != nil {
		gsets := ExpandGroupingSets(q.GroupingSets, q.GroupDistinct, maxGroupingSets)
		if gsets == nil {
			loc := -1
			if len(q.GroupClause) == 0 {
				loc = q.GroupingSets[0].Loc
			}
			return p.errAt(pgerr.StatementTooComplex, loc, "too many grouping sets present (maximum %d)", maxGroupingSets)
		}
		// The columns that every set has stand for the functional dependency check.
		m.gsetCommon = slices.Clone(gsets[0])
		for _, g := range gsets[1:] {
			m.gsetCommon = slices.DeleteFunc(m.gsetCommon, func(r int) bool { return !slices.Contains(g, r) })
		}
		// A single set that is not empty is a plain GROUP BY.
		if len(gsets) == 1 && len(q.GroupClause) > 0 {
			q.GroupingSets = nil
		}
	}
	for _, gc := range q.GroupClause {
		te, err := sortGroupTLE(gc.TLESortGroupRef, q.TargetList)
		if err != nil {
			return err
		}
		m.groupClauses = append(m.groupClauses, te)
	}
	if len(m.groupClauses) > 0 {
		// The range table entry keeps the join aliases that the clauses had.
		rte := &RangeTblEntry{Kind: RTEGroup, Eref: &Alias{Name: "*GROUP*"}}
		for _, te := range m.groupClauses {
			name := te.ResName
			if name == "" {
				name = "?column?"
			}
			rte.Eref.ColNames = append(rte.Eref.ColNames, name)
			rte.GroupExprs = append(rte.GroupExprs, copyExpr(te.Expr))
		}
		m.cols = m.groupClauses
		q.RTable = append(q.RTable, rte)
		m.groupRT = len(q.RTable)
		q.HasGroupRTE = true
	}
	var err error
	flatten := func(e Expr) (Expr, error) {
		if !hasJoinRTEs || e == nil {
			return e, nil
		}
		return p.flattenJoinAliasVars(q, e)
	}
	// The clauses are compared after the join aliases are replaced, so that an aliased and an
	// unaliased column are the same.
	flat := make([]*TargetEntry, len(m.groupClauses))
	for i, te := range m.groupClauses {
		c := *te
		if c.Expr, err = flatten(te.Expr); err != nil {
			return err
		}
		flat[i] = &c
		if v, ok := c.Expr.(*Var); ok {
			if q.GroupingSets == nil || slices.Contains(m.gsetCommon, c.SortGroupRef) {
				m.commonVars = append(m.commonVars, v)
			}
		} else {
			m.haveNonVar = true
		}
	}
	m.groupClauses = flat
	// The arguments of GROUPING are settled first, before any ungrouped column is looked for.
	for _, te := range q.TargetList {
		if err := m.finalizeGrouping(te.Expr, flatten); err != nil {
			return err
		}
	}
	if err := m.finalizeGrouping(q.HavingQual, flatten); err != nil {
		return err
	}
	for i, te := range q.TargetList {
		c := *te
		if c.Expr, err = flatten(te.Expr); err != nil {
			return err
		}
		if c.Expr = m.mutate(c.Expr); m.err != nil {
			return m.err
		}
		q.TargetList[i] = &c
	}
	if q.HavingQual != nil {
		having, err := flatten(q.HavingQual)
		if err != nil {
			return err
		}
		if q.HavingQual = m.mutate(having); m.err != nil {
			return m.err
		}
	}
	// Per the standard, an aggregate cannot be in a recursive term.
	if p.hasAggs && slices.ContainsFunc(q.RTable, func(r *RangeTblEntry) bool { return r.Kind == RTECTE && r.SelfReference }) {
		loc := -1
		walkQueryLevels(q, 0, func(n Expr, sub int) bool {
			if a, ok := n.(*Aggref); ok && a.LevelsUp == sub && a.Loc >= 0 && loc < 0 {
				loc = a.Loc
			}
			return loc < 0
		})
		return p.errAt(pgerr.InvalidRecursion, loc, "aggregate functions are not allowed in a recursive query's recursive term")
	}
	return nil
}

func (m *groupMutator) query(q *Query) *Query {
	m.sub++
	defer func() { m.sub-- }()
	return mapQuery(q, m.mutate, m.query, false)
}

// finalizeGrouping is finalize_grouping_exprs (parse_agg.c:1733): the sort group reference of each argument
// of the GROUPING calls of e that belong to the level of q, at any depth of sub-SELECTs. An argument must
// match a GROUP BY item: a Var of that level by its column, at any depth, and another expression only at
// the level of q itself; there is no functional dependency and no outer reference. flatten replaces join aliases.
func (m *groupMutator) finalizeGrouping(e Expr, flatten func(Expr) (Expr, error)) error {
	var err error
	WalkLevels(e, func(n Expr, sub int) bool {
		g, ok := n.(*GroupingFunc)
		if !ok || g.LevelsUp != sub || err != nil {
			return err == nil
		}
		g.Refs = nil
		for _, a := range g.Args {
			x, ferr := flatten(a)
			if ferr != nil {
				err = ferr
				return false
			}
			ref := 0
			if v, ok := x.(*Var); ok {
				if v.LevelsUp == sub {
					for _, gc := range m.groupClauses {
						if gv, ok := gc.Expr.(*Var); ok && gv.RT == v.RT && gv.Att == v.Att && gv.LevelsUp == 0 {
							ref = gc.SortGroupRef
							break
						}
					}
				}
			} else if m.haveNonVar && sub == 0 {
				for _, gc := range m.groupClauses {
					if exprEqual(x, gc.Expr) {
						ref = gc.SortGroupRef
						break
					}
				}
			}
			if ref == 0 {
				err = m.p.errAt(pgerr.GroupingError, ExprLocation(a), "arguments to GROUPING must be grouping expressions of the associated query level")
				return false
			}
			g.Refs = append(g.Refs, ref)
		}
		return true
	})
	return err
}

// groupedVar is buildGroupedVar: the Var for column attnum of *GROUP*.
func (m *groupMutator) groupedVar(attnum int) *Var {
	e := m.cols[attnum-1].Expr
	v := &Var{RT: m.groupRT, Att: int16(attnum), Type: ExprType(e), TypMod: ExprTypMod(e), Coll: ExprCollation(e), LevelsUp: m.sub, Loc: -1}
	if m.q.GroupingSets != nil {
		v.NullingRels = []int{m.groupRT}
	}
	return v
}

// mutate is substitute_grouped_columns_mutator.
func (m *groupMutator) mutate(e Expr) Expr {
	if e == nil || m.err != nil {
		return e
	}
	if a, ok := e.(*Aggref); ok {
		// The arguments of an aggregate of this level need no grouping, and an aggregate of a
		// higher level has no Var of this one.
		if a.LevelsUp == m.sub {
			c := *a
			return &c
		}
		if a.LevelsUp > m.sub {
			return e
		}
	}
	if g, ok := e.(*GroupingFunc); ok {
		if g.LevelsUp > m.sub {
			return e
		}
		if g.LevelsUp == m.sub {
			// finalizeGrouping has set its Refs.
			c := *g
			return mapExpr(&c, m.mutate)
		}
	}
	// A GROUP BY item that is not a Var is matched whole, at this level only.
	if m.haveNonVar && m.sub == 0 {
		for i, g := range m.groupClauses {
			if exprEqual(e, g.Expr) {
				return m.groupedVar(i + 1)
			}
		}
	}
	switch n := e.(type) {
	case *Const, *Param:
		return e
	case *Var:
		if n.LevelsUp != m.sub {
			return e
		}
		if !m.haveNonVar || m.sub != 0 {
			for i, g := range m.groupClauses {
				if gv, ok := g.Expr.(*Var); ok && gv.RT == n.RT && gv.Att == n.Att && gv.LevelsUp == 0 {
					return m.groupedVar(i + 1)
				}
			}
		}
		m.err = m.ungrouped(n)
		return e
	case *SubLink:
		c := mapExpr(n, m.mutate).(*SubLink)
		c.Subselect = m.query(c.Subselect)
		return c
	}
	return mapExpr(e, m.mutate)
}

// ungrouped is the error for a Var that is not grouped: it may depend on the grouped columns
// through a key of its table, which is not supported yet, and else is 42803.
func (m *groupMutator) ungrouped(v *Var) error {
	p := m.p
	rte := m.q.RTable[v.RT-1]
	if rte.Kind == RTERelation {
		maybe, err := m.maybeFunctionallyDependent(v.RT, rte)
		if err != nil {
			return err
		}
		if maybe {
			return p.unsupported(v.Loc, "functional dependency in GROUP BY")
		}
	}
	name := rteAttributeName(rte, v.Att)
	if m.sub == 0 {
		return p.errAt(pgerr.GroupingError, v.Loc, "column \"%s.%s\" must appear in the GROUP BY clause or be used in an aggregate function", rte.Eref.Name, name)
	}
	return p.errAt(pgerr.GroupingError, v.Loc, "subquery uses ungrouped column \"%s.%s\" from outer query", rte.Eref.Name, name)
}

// catalogKeys are the primary key columns of the pg_catalog tables that have no "oid" column; WP2.7
// replaces them with a lookup of pg_constraint. pg_depend and pg_shdepend have no key. Every other
// catalog table has its key on "oid".
var catalogKeys = map[string][]string{
	"pg_aggregate":          {"aggfnoid"},
	"pg_attribute":          {"attrelid", "attnum"},
	"pg_db_role_setting":    {"setdatabase", "setrole"},
	"pg_description":        {"objoid", "classoid", "objsubid"},
	"pg_foreign_table":      {"ftrelid"},
	"pg_index":              {"indexrelid"},
	"pg_inherits":           {"inhrelid", "inhseqno"},
	"pg_init_privs":         {"objoid", "classoid", "objsubid"},
	"pg_largeobject":        {"loid", "pageno"},
	"pg_partitioned_table":  {"partrelid"},
	"pg_range":              {"rngtypid"},
	"pg_replication_origin": {"roident"},
	"pg_seclabel":           {"objoid", "classoid", "objsubid", "provider"},
	"pg_sequence":           {"seqrelid"},
	"pg_shdescription":      {"objoid", "classoid"},
	"pg_shseclabel":         {"objoid", "classoid", "provider"},
	"pg_statistic":          {"starelid", "staattnum", "stainherit"},
	"pg_statistic_ext_data": {"stxoid", "stxdinherit"},
	"pg_subscription_rel":   {"srrelid", "srsubid"},
	"pg_ts_config_map":      {"mapcfg", "maptokentype", "mapseqno"},
}

// maybeFunctionallyDependent says whether check_functional_grouping could accept a column of the
// relation: the grouped columns include every column of a key. The key of a catalog table is on "oid"
// or in catalogKeys, and a catalog table or view that has neither has none. The key of a relation of
// another schema is its non-deferrable primary key.
func (m *groupMutator) maybeFunctionallyDependent(rt int, rte *RangeTblEntry) (bool, error) {
	attrs, err := m.p.Cat.Attributes(m.p.ctx, rte.RelID)
	if err != nil {
		return false, err
	}
	cl, err := m.p.Cat.Class(m.p.ctx, rte.RelID)
	if err != nil {
		return false, err
	}
	grouped := func(att int16) bool {
		return slices.ContainsFunc(m.commonVars, func(gv *Var) bool { return gv.RT == rt && gv.LevelsUp == 0 && gv.Att == att })
	}
	if cl.Namespace != pgoid.PG_CATALOG_NAMESPACE {
		cons, err := m.p.Cat.ConstraintsOf(m.p.ctx, rte.RelID)
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(cons, func(c *catalog.Constraint) bool {
			return c.Type == 'p' && !c.Deferrable && !slices.ContainsFunc(c.Key, func(k int16) bool { return !grouped(k) })
		}), nil
	}
	key := []string{"oid"}
	if !slices.ContainsFunc(attrs, func(a *catalog.Attribute) bool { return a.Name == "oid" && !a.IsDropped }) {
		key = catalogKeys[cl.Name]
	}
	if key == nil {
		return false, nil
	}
	for _, name := range key {
		a := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Name == name && !a.IsDropped })
		if a < 0 || !grouped(attrs[a].Num) {
			return false, nil
		}
	}
	return true, nil
}

var systemColumnNames = map[int16]string{-1: "ctid", -2: "xmin", -3: "cmin", -4: "xmax", -5: "cmax", -6: "tableoid"}

// rteAttributeName is get_rte_attribute_name: a column alias if the query gave one, else the name
// of the column.
func rteAttributeName(rte *RangeTblEntry, att int16) string {
	if rte.Alias != nil && att > 0 && int(att) <= len(rte.Alias.ColNames) {
		return rte.Alias.ColNames[att-1]
	}
	if att < 0 {
		return systemColumnNames[att]
	}
	if att == 0 {
		return "*"
	}
	return rte.Eref.ColNames[att-1]
}

// aggregateCall builds the Aggref of a call of an aggregate: the end of ParseFuncOrColumn
// (parse_func.c:787).
func (p *pstate) aggregateCall(fn *nodes.FuncCall, n opName, funcID, rettype uint32, kind byte, fargs []Expr, variadic bool, filter Expr, loc int) (Expr, error) {
	agg := &Aggref{FnOID: funcID, Type: rettype, Filter: filter, Star: fn.AggStar, Variadic: variadic, Kind: kind, Loc: loc}
	if len(fargs) > funcMaxArgs-1 {
		return nil, p.errAt(pgerr.TooManyArguments, loc, "aggregates cannot have more than %d arguments", funcMaxArgs-1)
	}
	if len(fargs) == 0 && !fn.AggStar {
		return nil, p.errAt(pgerr.WrongObjectType, loc, "%s(*) must be used to call a parameterless aggregate function", n)
	}
	if err := p.transformAggregateCall(agg, fargs, fn.AggOrder, fn.AggDistinct); err != nil {
		return nil, err
	}
	return agg, nil
}
