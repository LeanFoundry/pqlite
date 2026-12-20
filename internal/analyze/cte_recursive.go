package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// recItem is CteItem (parse_cte.c:63): one item of a WITH RECURSIVE list, with the items it depends on.
type recItem struct {
	cte       *CommonTableExpr
	raw       *nodes.CommonTableExpr
	id        int
	dependsOn map[int]bool
}

// recursionContext is RecursionContext (parse_cte.c:30): where a reference to the item being checked is.
type recursionContext int

const (
	recursionOK recursionContext = iota
	recursionNonRecursiveTerm
	recursionSublink
	recursionOuterJoin
	recursionIntersect
	recursionExcept
)

// recursionErrors are recursion_errormsgs (parse_cte.c:42), by context.
var recursionErrors = [...]string{
	recursionNonRecursiveTerm: `recursive reference to query "%s" must not appear within its non-recursive term`,
	recursionSublink:          `recursive reference to query "%s" must not appear within a subquery`,
	recursionOuterJoin:        `recursive reference to query "%s" must not appear within an outer join`,
	recursionIntersect:        `recursive reference to query "%s" must not appear within INTERSECT`,
	recursionExcept:           `recursive reference to query "%s" must not appear within EXCEPT`,
}

// recState is CteState (parse_cte.c:71): the items of a WITH RECURSIVE list and the state of the walks
// over their raw trees. A walk stops at its first error.
type recState struct {
	p     *pstate
	items []*recItem

	// cur is the item being examined, innerwiths the WITH lists of the queries inside it whose names
	// hide those of the items (the innermost last), and err the first error.
	cur        int
	innerwiths [][]*nodes.CommonTableExpr
	err        error

	// What checkWellFormedRecursion adds.
	selfrefcount int
	context      recursionContext
}

// orderRecursiveItems is the first half of WITH RECURSIVE (parse_cte.c:149): the items are marked
// recursive, checked for the form that a recursive query has and sorted so that none has a forward
// reference.
func (p *pstate) orderRecursiveItems(items []*recItem) ([]*recItem, error) {
	s := &recState{p: p, items: items}
	for i := range items {
		items[i].dependsOn = map[int]bool{}
	}
	for i := range items {
		s.cur, s.innerwiths = i, nil
		nodes.Inspect(items[i].raw.Ctequery, s.dependencies)
	}
	sorted, err := p.topologicalSort(items)
	if err != nil {
		return nil, err
	}
	s.items = sorted
	return sorted, s.checkWellFormedRecursion()
}

// walkChildren applies visit to the children of n, as raw_expression_tree_walker does.
func walkChildren(n nodes.Node, visit func(nodes.Node) bool) {
	nodes.Inspect(n, func(c nodes.Node) bool { return c == n || visit(c) })
}

// stmtWith is the WITH clause of a statement that can have one.
func stmtWith(n nodes.Node) *nodes.WithClause {
	switch n := n.(type) {
	case *nodes.SelectStmt:
		return n.WithClause
	case *nodes.InsertStmt:
		return n.WithClause
	case *nodes.UpdateStmt:
		return n.WithClause
	case *nodes.DeleteStmt:
		return n.WithClause
	case *nodes.MergeStmt:
		return n.WithClause
	}
	return nil
}

// captured says that an unqualified name is that of a WITH item inside the item being examined, and so
// is not a reference to the list.
func (s *recState) captured(name string) bool {
	for _, withlist := range s.innerwiths {
		if slices.ContainsFunc(withlist, func(c *nodes.CommonTableExpr) bool { return c.Ctename == name }) {
			return true
		}
	}
	return false
}

// walkInnerWith is WalkInnerWith (parse_cte.c:810): the walk into a statement that has a WITH clause,
// which keeps innerwiths as the visibility rules of the clause say. The main part of the statement, which
// body walks, sees the names of all the items (WITH RECURSIVE) or those of them that come before.
func (s *recState) walkInnerWith(w *nodes.WithClause, visit func(nodes.Node) bool, body func()) {
	var ctes []*nodes.CommonTableExpr
	for _, c := range w.Ctes.Items {
		ctes = append(ctes, c.(*nodes.CommonTableExpr))
	}
	if w.Recursive {
		s.innerwiths = append(s.innerwiths, ctes)
		for _, c := range ctes {
			nodes.Inspect(c.Ctequery, visit)
		}
	} else {
		s.innerwiths = append(s.innerwiths, nil)
		for _, c := range ctes {
			nodes.Inspect(c.Ctequery, visit)
			top := len(s.innerwiths) - 1
			s.innerwiths[top] = append(s.innerwiths[top], c)
		}
	}
	body()
	s.innerwiths = s.innerwiths[:len(s.innerwiths)-1]
}

// dependencies is makeDependencyGraphWalker (parse_cte.c:673): it finds the references to the items in
// the raw tree of the current one, marking the item recursive for a reference to itself.
func (s *recState) dependencies(n nodes.Node) bool {
	if rv, ok := n.(*nodes.RangeVar); ok {
		if rv.Schemaname == "" && !s.captured(rv.Relname) {
			for i, it := range s.items {
				if rv.Relname != it.cte.Name {
					continue
				}
				if i != s.cur {
					s.items[s.cur].dependsOn[it.id] = true
				} else {
					it.cte.Recursive = true
				}
				break
			}
		}
		return false
	}
	if _, ok := n.(*nodes.WithClause); ok {
		// Only walkInnerWith walks into a WITH clause.
		return false
	}
	if w := stmtWith(n); w != nil {
		s.walkInnerWith(w, s.dependencies, func() { walkChildren(n, s.dependencies) })
		return false
	}
	return true
}

// topologicalSort is TopologicalSort (parse_cte.c:861): the items in an order where each comes after
// those it depends on, else the error for mutual recursion.
func (p *pstate) topologicalSort(items []*recItem) ([]*recItem, error) {
	for i := range items {
		j := i
		for j < len(items) && len(items[j].dependsOn) > 0 {
			j++
		}
		if j == len(items) {
			return nil, p.errAt(pgerr.FeatureNotSupported, items[i].cte.Loc, "mutual recursion between WITH items is not implemented")
		}
		items[i], items[j] = items[j], items[i]
		for _, it := range items[i+1:] {
			delete(it.dependsOn, items[i].id)
		}
	}
	return items, nil
}

// fail records the first error of a walk.
func (s *recState) fail(loc int, context recursionContext, name string) {
	if s.err == nil {
		s.err = s.p.errAt(pgerr.InvalidRecursion, loc, recursionErrors[context], name)
	}
}

// checkWellFormedRecursion is checkWellFormedRecursion (parse_cte.c:911): every item that refers to
// itself is a SELECT of the form non-recursive-term UNION [ALL] recursive-term with no ORDER BY, LIMIT,
// OFFSET or locking clause around the UNION, and refers to itself once, at a place where the rows of
// the term can be built from those of the previous round.
func (s *recState) checkWellFormedRecursion() error {
	p := s.p
	for i, it := range s.items {
		cte := it.cte
		if !cte.Recursive {
			continue
		}
		stmt, ok := it.raw.Ctequery.(*nodes.SelectStmt)
		if !ok {
			return p.errAt(pgerr.InvalidRecursion, cte.Loc, "recursive query \"%s\" must not contain data-modifying statements", cte.Name)
		}
		if stmt.Op != nodes.SETOP_UNION {
			return p.errAt(pgerr.InvalidRecursion, cte.Loc, "recursive query \"%s\" does not have the form non-recursive-term UNION [ALL] recursive-term", cte.Name)
		}
		// A WITH on the UNION may not contain a self-reference. This is checked before the arms.
		if stmt.WithClause != nil {
			s.begin(i, recursionSublink)
			nodes.Inspect(stmt.WithClause.Ctes, s.wellFormed)
			if s.err != nil {
				return s.err
			}
		}
		if stmt.SortClause != nil {
			loc := -1
			for _, sb := range stmt.SortClause.Items {
				loc = leftmostLoc(loc, rawLoc(sb.(*nodes.SortBy).Node))
			}
			return p.errAt(pgerr.FeatureNotSupported, loc, "ORDER BY in a recursive query is not implemented")
		}
		if stmt.LimitOffset != nil {
			return p.errAt(pgerr.FeatureNotSupported, rawLoc(stmt.LimitOffset), "OFFSET in a recursive query is not implemented")
		}
		if stmt.LimitCount != nil {
			return p.errAt(pgerr.FeatureNotSupported, rawLoc(stmt.LimitCount), "LIMIT in a recursive query is not implemented")
		}
		if stmt.LockingClause != nil {
			return p.errAt(pgerr.FeatureNotSupported, -1, "FOR UPDATE/SHARE in a recursive query is not implemented")
		}
		// The left operand has no self-reference at all, the right one exactly one in a valid place.
		s.begin(i, recursionNonRecursiveTerm)
		nodes.Inspect(stmt.Larg, s.wellFormed)
		if s.err != nil {
			return s.err
		}
		s.begin(i, recursionOK)
		nodes.Inspect(stmt.Rarg, s.wellFormed)
		if s.err != nil {
			return s.err
		}
		if s.selfrefcount != 1 {
			return p.errAt(pgerr.InternalError, -1, "missing recursive reference")
		}
	}
	return nil
}

// begin starts a walk over a part of item i.
func (s *recState) begin(i int, context recursionContext) {
	s.cur, s.innerwiths, s.selfrefcount, s.context = i, nil, 0, context
}

// walk applies wellFormed to n with the context c, and puts the previous context back.
func (s *recState) walk(n nodes.Node, c recursionContext) {
	save := s.context
	s.context = c
	nodes.Inspect(n, s.wellFormed)
	s.context = save
}

// wellFormed is checkWellFormedRecursionWalker (parse_cte.c:995): it finds the references to the
// current item and rejects those in a place that is not allowed.
func (s *recState) wellFormed(n nodes.Node) bool {
	if s.err != nil {
		return false
	}
	save := s.context
	switch n := n.(type) {
	case *nodes.RangeVar:
		if n.Schemaname != "" || s.captured(n.Relname) {
			return false
		}
		if my := s.items[s.cur].cte; n.Relname == my.Name {
			if s.context != recursionOK {
				s.fail(n.Loc.Start, s.context, my.Name)
				return false
			}
			if s.selfrefcount++; s.selfrefcount > 1 && s.err == nil {
				s.err = s.p.errAt(pgerr.InvalidRecursion, n.Loc.Start, "recursive reference to query \"%s\" must not appear more than once", my.Name)
			}
		}
		return false
	case *nodes.SelectStmt:
		if w := n.WithClause; w != nil {
			s.walkInnerWith(w, s.wellFormed, func() { s.selectStmt(n) })
		} else {
			s.selectStmt(n)
		}
		return false
	case *nodes.WithClause:
		// Only the code above walks into a WITH clause.
		return false
	case *nodes.JoinExpr:
		outer := func(c recursionContext) recursionContext {
			if save == recursionOK {
				return c
			}
			return save
		}
		switch n.Jointype {
		case nodes.JOIN_INNER:
			s.walk(n.Larg, save)
			s.walk(n.Rarg, save)
		case nodes.JOIN_LEFT:
			s.walk(n.Larg, save)
			s.walk(n.Rarg, outer(recursionOuterJoin))
		case nodes.JOIN_FULL:
			s.walk(n.Larg, outer(recursionOuterJoin))
			s.walk(n.Rarg, outer(recursionOuterJoin))
		case nodes.JOIN_RIGHT:
			s.walk(n.Larg, outer(recursionOuterJoin))
			s.walk(n.Rarg, save)
		}
		s.walk(n.Quals, save)
		return false
	case *nodes.SubLink:
		// The sub-select is independent of the context outside it.
		s.walk(n.Subselect, recursionSublink)
		s.walk(n.Testexpr, save)
		return false
	}
	return true
}

// selectStmt is checkWellFormedSelectStmt (parse_cte.c:1196): a SELECT without regard to its WITH clause.
func (s *recState) selectStmt(n *nodes.SelectStmt) {
	save := s.context
	if save != recursionOK {
		walkChildren(n, s.wellFormed)
		return
	}
	switch n.Op {
	case nodes.SETOP_NONE, nodes.SETOP_UNION:
		walkChildren(n, s.wellFormed)
	case nodes.SETOP_INTERSECT:
		c := save
		if n.All {
			c = recursionIntersect
		}
		s.walk(n.Larg, c)
		s.walk(n.Rarg, c)
		s.afterSetOp(n)
	case nodes.SETOP_EXCEPT:
		c := save
		if n.All {
			c = recursionExcept
		}
		s.walk(n.Larg, c)
		s.walk(n.Rarg, recursionExcept)
		s.afterSetOp(n)
	}
}

// afterSetOp walks the clauses of an INTERSECT or EXCEPT in the context of the operation itself; the
// WITH clause is left out, as there.
func (s *recState) afterSetOp(n *nodes.SelectStmt) {
	s.walk(n.SortClause, s.context)
	s.walk(n.LimitOffset, s.context)
	s.walk(n.LimitCount, s.context)
	s.walk(n.LockingClause, s.context)
}
