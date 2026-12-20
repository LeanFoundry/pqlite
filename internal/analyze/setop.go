package analyze

import (
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformSetOperationStmt is transformSetOperationStmt (analyze.c:1757): the leaf SELECTs become
// subqueries in the range table of the top query, and the tree of UNION, INTERSECT and EXCEPT
// becomes its SetOperations. The top query has the ORDER BY, LIMIT and OFFSET of the whole.
func (p *pstate) transformSetOperationStmt(s *nodes.SelectStmt, top bool) (*Query, error) {
	q := &Query{CommandType: CmdSelect}
	// INTO on the leftmost leaf is the INTO of the statement when it is the top one, and else means
	// that the tree is where INTO is not allowed. One anywhere else is the error of
	// transformSetOperationTree.
	leftmost := s.Larg
	for leftmost.Op != nodes.SETOP_NONE {
		leftmost = leftmost.Larg
	}
	if leftmost.IntoClause != nil {
		if top {
			return nil, p.unsupported(-1, "SELECT ... INTO")
		}
		return nil, p.errAt(pgerr.SyntaxError, leftmost.IntoClause.Rel.Loc.Start, "SELECT ... INTO is not allowed here")
	}
	if err := p.checkSetOpLocking(s); err != nil {
		return nil, err
	}
	if err := p.withClause(q, s.WithClause); err != nil {
		return nil, err
	}
	tree, _, err := p.transformSetOperationTree(s, true, false)
	if err != nil {
		return nil, err
	}
	sostmt := tree.(*SetOperationStmt)
	q.SetOperations = sostmt

	// The leftmost leaf is now a subquery of the range table.
	var node SetOpNode = sostmt.Larg
	for {
		l, ok := node.(*SetOperationStmt)
		if !ok {
			break
		}
		node = l.Larg
	}
	leftmostRTI := node.(*RangeTblRef).RTIndex
	leftmostQuery := p.sc.All[leftmostRTI-1].RTE.Subquery

	// The target list of the top query has the names of the leftmost leaf and the types of the top
	// operation. The same columns are visible to ORDER BY, as the columns of a join entry.
	var targetvars []Expr
	var targetnames []string
	var sortcols []ScopeCol
	for i, lefttle := range leftmostQuery.TargetList {
		if i == len(sostmt.ColTypes) {
			break
		}
		typ, typmod, coll := sostmt.ColTypes[i], sostmt.ColTypMods[i], sostmt.ColCollations[i]
		v := &Var{RT: leftmostRTI, Att: lefttle.ResNo, Type: typ, TypMod: typmod, Coll: coll, Loc: ExprLocation(lefttle.Expr)}
		q.TargetList = append(q.TargetList, &TargetEntry{Expr: v, ResNo: p.nextResNo, ResName: lefttle.ResName})
		p.nextResNo++
		targetvars = append(targetvars, v)
		targetnames = append(targetnames, lefttle.ResName)
		sortcols = append(sortcols, ScopeCol{AttNum: lefttle.ResNo, Type: typ, TypMod: typmod, Coll: coll,
			RT: leftmostRTI, RTSyn: leftmostRTI, AttSyn: lefttle.ResNo})
	}
	svRTable := len(p.sc.All)
	jnsitem, err := p.addJoin(targetnames, sortcols, &JoinExpr{JoinType: JoinInner}, targetvars, nil, nil, 0)
	if err != nil {
		return nil, err
	}
	// The join is in the column namespace only, and replaces the namespace while ORDER BY is done.
	svNamespace := p.sc.Items
	jnsitem.RelVisible, jnsitem.ColsVisible = false, true
	p.sc.Items = []*ScopeItem{jnsitem}
	// Only the SQL92 choices of an output column by name or number are supported: an ORDER BY that
	// adds an entry to the target list is an expression.
	tllen := len(q.TargetList)
	q.SortClause, err = p.transformSortClause(s.SortClause, &q.TargetList, ExprKindOrderBy, false)
	p.sc.Items = svNamespace
	p.sc.All = p.sc.All[:svRTable]
	if err != nil {
		return nil, err
	}
	if tllen != len(q.TargetList) {
		e := p.errAt(pgerr.FeatureNotSupported, ExprLocation(q.TargetList[tllen].Expr), "invalid UNION/INTERSECT/EXCEPT ORDER BY clause")
		e.Detail = "Only result column names can be used, not expressions or functions."
		e.Hint = "Add the expression/function to every SELECT, or move the UNION into a FROM clause."
		return nil, e
	}
	if q.LimitOffset, err = p.transformLimitClause(s.LimitOffset, ExprKindOffset, "OFFSET", false); err != nil {
		return nil, err
	}
	if q.LimitCount, err = p.transformLimitClause(s.LimitCount, ExprKindLimit, "LIMIT", s.LimitOption == nodes.LIMIT_OPTION_WITH_TIES); err != nil {
		return nil, err
	}
	q.LimitOption = byte(s.LimitOption)
	for _, item := range p.sc.All {
		q.RTable = append(q.RTable, item.RTE)
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist}
	q.HasAggs, q.HasSubLinks = p.hasAggs, p.hasSubLinks
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	return q, nil
}

// checkSetOpLocking is the refusal of FOR UPDATE/SHARE on a set operation: 0A000 naming the first
// clause.
func (p *pstate) checkSetOpLocking(s *nodes.SelectStmt) error {
	if s.LockingClause == nil {
		return nil
	}
	return p.errAt(pgerr.FeatureNotSupported, -1, "%s is not allowed with UNION/INTERSECT/EXCEPT",
		lockingStrength(byte(s.LockingClause.Items[0].(*nodes.LockingClause).Strength)))
}

// transformSetOperationTree is transformSetOperationTree (analyze.c:2037): the node of the set
// operation tree that s is. top says that s is the tree's root, whose ORDER BY, LIMIT and locking
// clauses belong to the query. With wantTL it also returns the non-junk target entries: the leaf's
// own, or dummies that carry the type, typmod, collation and location of each column of an
// operation, with which the level above checks and unifies the columns.
func (p *pstate) transformSetOperationTree(s *nodes.SelectStmt, top, wantTL bool) (SetOpNode, []*TargetEntry, error) {
	if s.IntoClause != nil {
		return nil, nil, p.errAt(pgerr.SyntaxError, s.IntoClause.Rel.Loc.Start, "INTO is only allowed on first SELECT of UNION/INTERSECT/EXCEPT")
	}
	if !top {
		if err := p.checkSetOpLocking(s); err != nil {
			return nil, nil, err
		}
	}
	// A node with its own ORDER BY, LIMIT, locking or WITH clause is a query of its own.
	isLeaf := s.Op == nodes.SETOP_NONE ||
		!top && (s.SortClause != nil || s.LimitOffset != nil || s.LimitCount != nil || s.LockingClause != nil || s.WithClause != nil)
	if isLeaf {
		// The unknown-type outputs stay, to be resolved with those of the other leaf.
		sub, err := p.subAnalyzeUnknowns(s, false)
		if err != nil {
			return nil, nil, err
		}
		var tl []*TargetEntry
		if wantTL {
			for _, te := range sub.TargetList {
				if !te.ResJunk {
					tl = append(tl, te)
				}
			}
		}
		item, err := p.addSubquery(sub, &Alias{Name: fmt.Sprintf("*SELECT* %d", len(p.sc.All)+1)}, false, false)
		if err != nil {
			return nil, nil, err
		}
		return &RangeTblRef{RTIndex: item.RTIndex}, tl, nil
	}

	context := map[nodes.SetOperation]string{nodes.SETOP_UNION: "UNION", nodes.SETOP_INTERSECT: "INTERSECT", nodes.SETOP_EXCEPT: "EXCEPT"}[s.Op]
	op := &SetOperationStmt{Op: byte(s.Op), All: s.All}
	var ltl, rtl []*TargetEntry
	var err error
	if op.Larg, ltl, err = p.transformSetOperationTree(s.Larg, false, true); err != nil {
		return nil, nil, err
	}
	// The topmost operation of a recursive item: the non-recursive term settles the item's columns
	// before the recursive term, which refers to them, is analyzed.
	if top && p.parentCTE != nil && p.parentCTE.Recursive {
		if err := p.determineRecursiveColTypes(op.Larg, ltl); err != nil {
			return nil, nil, err
		}
	}
	if op.Rarg, rtl, err = p.transformSetOperationTree(s.Rarg, false, true); err != nil {
		return nil, nil, err
	}
	// Both sides have the same number of columns, and the columns have a common type.
	if len(ltl) != len(rtl) {
		loc := -1
		for _, te := range rtl {
			if loc = ExprLocation(te.Expr); loc >= 0 {
				break
			}
		}
		return nil, nil, p.errAt(pgerr.SyntaxError, loc, "each %s query must have the same number of columns", context)
	}
	var tl []*TargetEntry
	for i, lte := range ltl {
		rte := rtl[i]
		typ, best, err := p.selectCommonType([]Expr{lte.Expr, rte.Expr}, context)
		if err != nil {
			return nil, nil, err
		}
		bestloc := ExprLocation(best)
		// The coercions must be possible. Only an unknown-type Const or Param is replaced by the
		// coerced one; the query of any other column is left as it is, and the coercion to the
		// common type that generate_setop_tlist (prepunion.c:1357) makes is kept apart in
		// SetOperationStmt.LCoerce and RCoerce, over a placeholder of the column. A column whose
		// typmod only differs is relabelled there, which needs no expression.
		coerce := func(te *TargetEntry) (col, conv Expr, err error) {
			e := te.Expr
			if ExprType(e) != pgoid.UNKNOWNOID {
				col, err = p.coerceToCommonType(e, typ, context)
				if err != nil || ExprType(e) == typ {
					return col, nil, err
				}
				ph := &CaseTestExpr{Type: ExprType(e), TypMod: ExprTypMod(e), Coll: ExprCollation(e)}
				conv, err = p.coerceToCommonType(ph, typ, context)
				return col, conv, err
			}
			switch e.(type) {
			case *Const, *Param:
				c, err := p.coerceToCommonType(e, typ, context)
				if err == nil {
					te.Expr = c
				}
				return c, nil, err
			}
			return e, nil, nil
		}
		lcol, lconv, err := coerce(lte)
		if err != nil {
			return nil, nil, err
		}
		rcol, rconv, err := coerce(rte)
		if err != nil {
			return nil, nil, err
		}
		op.LCoerce, op.RCoerce = append(op.LCoerce, lconv), append(op.RCoerce, rconv)
		pair := []Expr{lcol, rcol}
		typmod := commonTypMod(typ, pair)
		// Every operator but UNION ALL needs the columns to have a collation.
		coll, err := p.selectCommonCollation(pair, op.Op == byte(nodes.SETOP_UNION) && op.All)
		if err != nil {
			return nil, nil, err
		}
		op.ColTypes = append(op.ColTypes, typ)
		op.ColTypMods = append(op.ColTypMods, typmod)
		op.ColCollations = append(op.ColCollations, coll)
		// The operators that remove the duplicates.
		if op.Op != byte(nodes.SETOP_UNION) || !op.All {
			ops, err := p.getSortGroupOperators(typ, false, true, false)
			if err != nil {
				return nil, nil, p.atLoc(err, bestloc)
			}
			op.GroupClauses = append(op.GroupClauses, &SortGroupClause{EqOp: ops.eq, SortOp: ops.lt, Hashable: ops.hashable})
		}
		if wantTL {
			tl = append(tl, &TargetEntry{Expr: &SetToDefault{Type: typ, TypMod: typmod, Coll: coll, Loc: bestloc}})
		}
	}
	return op, tl, nil
}

// determineRecursiveColTypes is determineRecursiveColTypes (analyze.c:2393): the columns of the
// recursive item that this level is the query of, from the output columns of its non-recursive term
// larg, named as those of the term's leftmost SELECT.
func (p *pstate) determineRecursiveColTypes(larg SetOpNode, nrtl []*TargetEntry) error {
	var node SetOpNode = larg
	for {
		l, ok := node.(*SetOperationStmt)
		if !ok {
			break
		}
		node = l.Larg
	}
	leftmost := p.sc.All[node.(*RangeTblRef).RTIndex-1].RTE.Subquery
	var tlist []*TargetEntry
	for i, nrt := range nrtl {
		if i == len(leftmost.TargetList) {
			break
		}
		tlist = append(tlist, &TargetEntry{Expr: nrt.Expr, ResNo: int16(i + 1), ResName: leftmost.TargetList[i].ResName})
	}
	return p.analyzeCTETargetList(p.parentCTE, tlist)
}
