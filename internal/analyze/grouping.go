package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// maxGroupingSets is the limit of expand_grouping_sets that parseCheckAggregates uses (parse_agg.c:1186).
const maxGroupingSets = 4096

// groupItem is an item of a GROUP BY list or of a grouping set after flatten_grouping_sets: an
// expression, a grouping set, or a parenthesized list of expressions.
type groupItem struct {
	expr   nodes.Node
	set    *rawGroupSet
	list   []nodes.Node
	isList bool
}

// rawGroupSet is a GroupingSet of the parse tree with its content flattened.
type rawGroupSet struct {
	kind    byte
	content []groupItem
	loc     int
}

// flattenGroupList is flatten_grouping_sets for a list without grouping sets: an implicit row, which is
// what parentheses make of "(a, b)", is the items it holds.
func flattenGroupList(items []nodes.Node) []nodes.Node {
	var out []nodes.Node
	for _, it := range items {
		if r, ok := implicitRow(it); ok {
			if r.Args != nil {
				out = append(out, flattenGroupList(r.Args.Items)...)
			}
			continue
		}
		out = append(out, it)
	}
	return out
}

func implicitRow(n nodes.Node) (*nodes.RowExpr, bool) {
	r, ok := n.(*nodes.RowExpr)
	return r, ok && r.RowFormat == nodes.COERCE_IMPLICIT_CAST
}

// flattenGroupingSets is flatten_grouping_sets (parse_clause.c:2290) for the GROUP BY list: an implicit
// row is its expressions and the empty sets at the top are dropped. hasSets is set when a grouping set
// was there, dropped or not.
func flattenGroupingSets(items []nodes.Node, hasSets *bool) []groupItem {
	var out []groupItem
	for _, it := range items {
		if r, ok := implicitRow(it); ok {
			if r.Args != nil {
				for _, x := range flattenGroupList(r.Args.Items) {
					out = append(out, groupItem{expr: x})
				}
			}
			continue
		}
		gs, ok := it.(*nodes.GroupingSet)
		if !ok {
			out = append(out, groupItem{expr: it})
			continue
		}
		*hasSets = true
		if gs.Kind == nodes.GROUPING_SET_EMPTY {
			continue
		}
		set, _ := flattenGroupingSet(gs, true)
		out = append(out, groupItem{set: set})
	}
	return out
}

// flattenGroupingSet is the grouping set case of flatten_grouping_sets. A GROUPING SETS inside another
// grouping set is no set of its own: its content is returned for the caller to splice in.
func flattenGroupingSet(gs *nodes.GroupingSet, toplevel bool) (*rawGroupSet, []groupItem) {
	var content []groupItem
	if gs.Content != nil {
		for _, n := range gs.Content.Items {
			if r, ok := implicitRow(n); ok {
				var l []nodes.Node
				if r.Args != nil {
					l = flattenGroupList(r.Args.Items)
				}
				content = append(content, groupItem{list: l, isList: true})
				continue
			}
			inner, ok := n.(*nodes.GroupingSet)
			if !ok {
				content = append(content, groupItem{expr: n})
				continue
			}
			set, spliced := flattenGroupingSet(inner, false)
			if inner.Kind == nodes.GROUPING_SET_SETS {
				content = append(content, spliced...)
			} else {
				content = append(content, groupItem{set: set})
			}
		}
	}
	if toplevel || gs.Kind != nodes.GROUPING_SET_SETS {
		return &rawGroupSet{kind: byte(gs.Kind), content: content, loc: gs.Loc.Start}, nil
	}
	return nil, content
}

// transformGroupClauseExpr is transformGroupClauseExpr (parse_clause.c:2455): the sort group reference
// of the target entry of gexpr, 0 for an expression that seen has already. The clause of the entry is
// added to flat unless that has it. A GROUP BY item that ORDER BY has too takes the semantics of
// ORDER BY, with NULLS LAST in a grouping set.
func (p *pstate) transformGroupClauseExpr(flat *[]*SortGroupClause, seen map[int]bool, gexpr nodes.Node, tlist *[]*TargetEntry, sortClause []*SortGroupClause, kind ExprKind, useSQL99, toplevel bool) (int, error) {
	var tle *TargetEntry
	var err error
	if useSQL99 {
		tle, err = p.findTargetlistEntrySQL99(gexpr, tlist, kind)
	} else {
		tle, err = p.findTargetlistEntrySQL92(gexpr, tlist, kind)
	}
	if err != nil {
		return 0, err
	}
	if tle.SortGroupRef > 0 {
		// GROUP BY x, x, at the local level only: duplicates in grouping sets change the rows.
		if seen[tle.SortGroupRef] {
			return 0, nil
		}
		in, err := p.targetIsInSortList(tle, 0, *flat)
		if err != nil {
			return 0, err
		}
		if in {
			return tle.SortGroupRef, nil
		}
		for _, sc := range sortClause {
			if sc.TLESortGroupRef == tle.SortGroupRef {
				c := *sc
				if !toplevel {
					c.NullsFirst = false
				}
				*flat = append(*flat, &c)
				return tle.SortGroupRef, nil
			}
		}
	}
	if *flat, err = p.addTargetToGroupList(tle, *flat, *tlist, rawLoc(gexpr)); err != nil {
		return 0, err
	}
	return tle.SortGroupRef, nil
}

// transformGroupClauseList is transformGroupClauseList (parse_clause.c:2533): the references of the
// expressions of a list, each once.
func (p *pstate) transformGroupClauseList(flat *[]*SortGroupClause, list []nodes.Node, tlist *[]*TargetEntry, sortClause []*SortGroupClause, kind ExprKind, useSQL99 bool) ([]int, error) {
	var refs []int
	seen := map[int]bool{}
	for _, gexpr := range list {
		ref, err := p.transformGroupClauseExpr(flat, seen, gexpr, tlist, sortClause, kind, useSQL99, false)
		if err != nil {
			return nil, err
		}
		if ref > 0 {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

// transformGroupingSet is transformGroupingSet (parse_clause.c:2563): the grouping set with the sort
// group references of its columns, whose clauses go to flat.
func (p *pstate) transformGroupingSet(flat *[]*SortGroupClause, gs *rawGroupSet, tlist *[]*TargetEntry, sortClause []*SortGroupClause, kind ExprKind, useSQL99 bool) (*GroupingSet, error) {
	var content []*GroupingSet
	for _, n := range gs.content {
		switch {
		case n.isList:
			refs, err := p.transformGroupClauseList(flat, n.list, tlist, sortClause, kind, useSQL99)
			if err != nil {
				return nil, err
			}
			loc := -1
			if len(n.list) > 0 {
				loc = rawLoc(n.list[0])
			}
			content = append(content, &GroupingSet{Kind: GroupingSetSimple, Refs: refs, Loc: loc})
		case n.set != nil:
			set, err := p.transformGroupingSet(flat, n.set, tlist, sortClause, kind, useSQL99)
			if err != nil {
				return nil, err
			}
			content = append(content, set)
		default:
			ref, err := p.transformGroupClauseExpr(flat, nil, n.expr, tlist, sortClause, kind, useSQL99, false)
			if err != nil {
				return nil, err
			}
			content = append(content, &GroupingSet{Kind: GroupingSetSimple, Refs: []int{ref}, Loc: rawLoc(n.expr)})
		}
	}
	// CUBE grows exponentially.
	if gs.kind == GroupingSetCube && len(content) > 12 {
		return nil, p.errAt(pgerr.TooManyColumns, gs.loc, "CUBE is limited to 12 elements")
	}
	return &GroupingSet{Kind: gs.kind, Content: content, Loc: gs.loc}, nil
}

// transformGroupClause is transformGroupClause (parse_clause.c:2632): the clauses of the expressions of
// the list, the ORDER BY semantics for the ones that ORDER BY also has, and the grouping sets of the
// list, if it has any, in terms of the sort group references. useSQL99 takes the expressions by the SQL99
// rules only, as a window's PARTITION BY does.
func (p *pstate) transformGroupClause(grouplist *nodes.List, tlist *[]*TargetEntry, sortClause []*SortGroupClause, kind ExprKind, useSQL99 bool) ([]*SortGroupClause, []*GroupingSet, error) {
	if grouplist == nil {
		return nil, nil, nil
	}
	var hasSets bool
	items := flattenGroupingSets(grouplist.Items, &hasSets)
	if len(items) == 0 && hasSets {
		// Only empty sets were there: the canonical GROUP BY ().
		loc := -1
		if gs, ok := grouplist.Items[0].(*nodes.GroupingSet); ok {
			loc = gs.Loc.Start
		}
		items = []groupItem{{set: &rawGroupSet{kind: GroupingSetEmpty, loc: loc}}}
	}
	var result []*SortGroupClause
	var gsets []*GroupingSet
	seen := map[int]bool{}
	for _, it := range items {
		switch {
		case it.set != nil && it.set.kind == GroupingSetEmpty:
			gsets = append(gsets, &GroupingSet{Kind: GroupingSetEmpty, Loc: it.set.loc})
		case it.set != nil:
			gs, err := p.transformGroupingSet(&result, it.set, tlist, sortClause, kind, useSQL99)
			if err != nil {
				return nil, nil, err
			}
			gsets = append(gsets, gs)
		default:
			ref, err := p.transformGroupClauseExpr(&result, seen, it.expr, tlist, sortClause, kind, useSQL99, true)
			if err != nil {
				return nil, nil, err
			}
			if ref > 0 {
				seen[ref] = true
				if hasSets {
					gsets = append(gsets, &GroupingSet{Kind: GroupingSetSimple, Refs: []int{ref}, Loc: rawLoc(it.expr)})
				}
			}
		}
	}
	return result, gsets, nil
}

// ExpandGroupingSets is expand_grouping_sets (parse_agg.c:1893): the grouping sets that the GROUP BY
// items stand for, each as the sort group references it groups by. The items are crossed, a column
// repeated in a set is dropped, the sets are sorted by size and then by content, and with distinct
// each set that equals the one before it goes. A result of more than limit sets is nil.
func ExpandGroupingSets(items []*GroupingSet, distinct bool, limit int) [][]int {
	var expanded [][][]int
	numsets := 1.0
	for _, gs := range items {
		cur := expandGroupingSetNode(gs)
		numsets *= float64(len(cur))
		if limit >= 0 && numsets > float64(limit) {
			return nil
		}
		expanded = append(expanded, cur)
	}
	var result [][]int
	for _, s := range expanded[0] {
		result = append(result, listUnion(nil, s))
	}
	for _, p := range expanded[1:] {
		var next [][]int
		for _, q := range result {
			for _, s := range p {
				next = append(next, listUnion(q, s))
			}
		}
		result = next
	}
	if len(result) > 1 {
		if distinct {
			// Each set is in order first, so that (a, b) and (b, a) are one set.
			for _, set := range result {
				slices.Sort(set)
			}
		}
		slices.SortStableFunc(result, func(a, b []int) int {
			if len(a) != len(b) {
				return len(a) - len(b)
			}
			for i := range a {
				if a[i] != b[i] {
					return a[i] - b[i]
				}
			}
			return 0
		})
		if distinct {
			result = slices.CompactFunc(result, slices.Equal[[]int])
		}
	}
	return result
}

// listUnion is list_union_int: a, then the members of b that are not yet in it, in order.
func listUnion(a, b []int) []int {
	r := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(r, x) {
			r = append(r, x)
		}
	}
	return r
}

// expandGroupingSetNode is expand_groupingset_node (parse_agg.c:1771): the sets of one item.
func expandGroupingSetNode(gs *GroupingSet) [][]int {
	var result [][]int
	switch gs.Kind {
	case GroupingSetEmpty:
		result = [][]int{nil}
	case GroupingSetSimple:
		result = [][]int{gs.Refs}
	case GroupingSetRollup:
		for size := len(gs.Content); size > 0; size-- {
			var cur []int
			for _, c := range gs.Content[:size] {
				cur = append(cur, c.Refs...)
			}
			result = append(result, cur)
		}
		result = append(result, nil)
	case GroupingSetCube:
		for i := range 1 << len(gs.Content) {
			var cur []int
			for bit, c := range gs.Content {
				if i&(1<<bit) != 0 {
					cur = append(cur, c.Refs...)
				}
			}
			result = append(result, cur)
		}
	case GroupingSetSets:
		for _, c := range gs.Content {
			result = append(result, expandGroupingSetNode(c)...)
		}
	}
	return result
}

// transformGroupingFunc is transformGroupingFunc (parse_agg.c:1340): a GROUPING call. Whether its
// arguments are grouping expressions is checked with the rest of the grouping, in parseCheckAggregates.
func (p *pstate) transformGroupingFunc(g *nodes.GroupingFunc) (Expr, error) {
	res := &GroupingFunc{Loc: g.Loc.Start}
	if g.Args != nil {
		if len(g.Args.Items) > 31 {
			return nil, p.errAt(pgerr.TooManyArguments, res.Loc, "GROUPING must have fewer than 32 arguments")
		}
		for _, a := range g.Args.Items {
			x, err := p.transformExpr(a)
			if err != nil {
				return nil, err
			}
			res.Args = append(res.Args, x)
		}
	}
	// The arguments are read for their level like those of an aggregate.
	probe := &Aggref{}
	for _, a := range res.Args {
		probe.Args = append(probe.Args, &TargetEntry{Expr: a})
	}
	level, err := p.checkAggArguments(probe)
	if err != nil {
		return nil, err
	}
	res.LevelsUp = level
	return res, p.checkAggClause(level, res.Loc, "grouping operations")
}
