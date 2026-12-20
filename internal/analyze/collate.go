package analyze

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// collStrength is CollateStrength of parse_collate.c:56.
type collStrength uint8

const (
	collNone     collStrength = iota // no collation
	collImplicit                     // from a column or a constant
	collConflict                     // a conflict of implicit collations
	collExplicit                     // from COLLATE
)

// collState is assign_collations_context (parse_collate.c:64). coll2 and loc2 are valid only for
// collConflict.
type collState struct {
	coll     uint32
	strength collStrength
	loc      int // location of the expression that set coll
	coll2    uint32
	loc2     int
}

// assignExprCollations is assign_expr_collations (parse_collate.c:177): it sets the collation and
// input collation of every node of e. Two different implicit collations are not an error here: the
// node gets collation 0, and the error, if any, comes when a function needs one. Two different
// explicit collations are 42P21.
func (p *pstate) assignExprCollations(e Expr) error {
	st := collState{loc: -1}
	return p.assignCollations(e, &st)
}

// assignCollations is assign_collations_walker (parse_collate.c:254), without the nodes that Part 2
// adds: it merges the state of e into parent.
func (p *pstate) assignCollations(e Expr, parent *collState) error {
	loc := collState{loc: -1, loc2: -1}
	var coll uint32
	var strength collStrength
	var location int
	switch n := e.(type) {
	case *CollateExpr:
		// COLLATE is explicit whatever its child's state is, but the child still gets its own.
		for _, c := range children(e) {
			if err := p.assignCollations(c, &loc); err != nil {
				return err
			}
		}
		coll, strength, location = n.CollOID, collExplicit, n.Loc
	case *RowExpr:
		// The fields are independent of each other and the row has no collation.
		for _, c := range n.Args {
			if err := p.assignExprCollations(c); err != nil {
				return err
			}
		}
	case *FieldSelect:
		// The result has the field's declared collation, saved in the node, whatever the argument has: an implicit one.
		if err := p.assignCollations(n.Arg, &loc); err != nil {
			return err
		}
		if n.Coll != 0 {
			coll, strength, location = n.Coll, collImplicit, ExprLocation(e)
		}
	case *Var, *Const, *Param, *CaseTestExpr, *CoerceToDomainValue, *SetToDefault:
		// Already has its collation, which is implicit.
		coll, location = ExprCollation(e), ExprLocation(e)
		if coll != 0 {
			strength = collImplicit
		}
	default:
		var kids []Expr
		switch c := e.(type) {
		case *CaseExpr:
			// Neither the test expression, which was done by transformCaseExpr, nor the conditions,
			// which yield boolean, can affect the result.
			for _, w := range c.Whens {
				kids = append(kids, w.Cond, w.Result)
			}
			if c.Default != nil {
				kids = append(kids, c.Default)
			}
		case *Aggref:
			if err := p.assignAggrefCollations(c, &loc); err != nil {
				return err
			}
		case *WindowFunc:
			// The FILTER is independent of the arguments.
			kids = c.Args
			if c.Filter != nil {
				if err := p.assignExprCollations(c.Filter); err != nil {
					return err
				}
			}
		default:
			kids = children(e)
		}
		for _, c := range kids {
			if err := p.assignCollations(c, &loc); err != nil {
				return err
			}
		}
		if sl, ok := e.(*SubLink); ok {
			// The sub-SELECT is a leaf that acts as its first output column, which is what an EXPR
			// sublink returns; for the others the result is boolean and the state is ignored. It is
			// not walked: it has been analyzed already.
			if tl := sl.Subselect.TargetList; len(tl) > 0 && !tl[0].ResJunk {
				if err := p.mergeCollationState(ExprCollation(tl[0].Expr), collImplicit, ExprLocation(tl[0].Expr), 0, -1, &loc); err != nil {
					return err
				}
			}
		}
		t, err := p.typeRow(ExprType(e))
		if err != nil {
			return err
		}
		switch {
		case t.Collation == 0:
			// The result is not collatable.
		case loc.strength > collNone:
			// The state of the children bubbles up.
			coll, strength, location = loc.coll, loc.strength, loc.loc
		default:
			// Collatable output without collatable input has the type's collation.
			coll, strength, location = t.Collation, collImplicit, ExprLocation(e)
		}
		if strength == collConflict {
			setCollation(e, 0)
		} else {
			setCollation(e, coll)
		}
		if loc.strength == collConflict {
			setInputCollation(e, 0)
		} else {
			setInputCollation(e, loc.coll)
		}
	}
	return p.mergeCollationState(coll, strength, location, loc.coll2, loc.loc2, parent)
}

// selectCommonCollation is select_common_collation (parse_collate.c:208): the collation that the
// expressions share, 0 if none of them is collatable. Two implicit collations that differ are 42P21
// unless noneOK, which gives 0.
func (p *pstate) selectCommonCollation(exprs []Expr, noneOK bool) (uint32, error) {
	st := collState{loc: -1, loc2: -1}
	for _, e := range exprs {
		if err := p.assignCollations(e, &st); err != nil {
			return 0, err
		}
	}
	if st.strength == collConflict {
		if noneOK {
			return 0, nil
		}
		a, err := p.CollationName(p.ctx, st.coll)
		if err != nil {
			return 0, err
		}
		b, err := p.CollationName(p.ctx, st.coll2)
		if err != nil {
			return 0, err
		}
		e := p.errAt(pgerr.CollationMismatch, st.loc2, "collation mismatch between implicit collations \"%s\" and \"%s\"", a, b)
		e.Hint = "You can choose the collation by applying the COLLATE clause to one or both expressions."
		return 0, e
	}
	return st.coll, nil
}

// assignAggrefCollations is assign_aggregate_collations and the FILTER of the Aggref case of the
// walker (parse_collate.c:589), for a plain aggregate: the arguments are merged into loc, but the
// ones that only order stay on their own, and so does the FILTER.
func (p *pstate) assignAggrefCollations(a *Aggref, loc *collState) error {
	for _, te := range a.Args {
		into := loc
		if te.ResJunk {
			into = &collState{loc: -1, loc2: -1}
		}
		if err := p.assignTargetCollations(te, into); err != nil {
			return err
		}
	}
	if a.Filter != nil {
		return p.assignExprCollations(a.Filter)
	}
	return nil
}

// assignTargetCollations is the T_TargetEntry case of the walker (parse_collate.c:444): the state
// of the entry's expression, which is an error for a sort or group entry that has two implicit
// collations, merged into parent.
func (p *pstate) assignTargetCollations(te *TargetEntry, parent *collState) error {
	st := collState{loc: -1, loc2: -1}
	if err := p.assignCollations(te.Expr, &st); err != nil {
		return err
	}
	if st.strength == collConflict && te.SortGroupRef != 0 {
		a, err := p.CollationName(p.ctx, st.coll)
		if err != nil {
			return err
		}
		b, err := p.CollationName(p.ctx, st.coll2)
		if err != nil {
			return err
		}
		e := p.errAt(pgerr.CollationMismatch, st.loc2, "collation mismatch between implicit collations \"%s\" and \"%s\"", a, b)
		e.Hint = "You can choose the collation by applying the COLLATE clause to one or both expressions."
		return e
	}
	return p.mergeCollationState(st.coll, st.strength, st.loc, st.coll2, st.loc2, parent)
}

// mergeCollationState is merge_collation_state (parse_collate.c:780): the state of a subexpression
// merged into that of its parent.
func (p *pstate) mergeCollationState(coll uint32, strength collStrength, location int, coll2 uint32, loc2 int, parent *collState) error {
	switch {
	case strength > parent.strength:
		// Override the previous state.
		parent.coll, parent.strength, parent.loc = coll, strength, location
		if strength == collConflict {
			parent.coll2, parent.loc2 = coll2, loc2
		}
	case strength == parent.strength:
		switch strength {
		case collImplicit:
			if coll == parent.coll {
				break
			}
			if parent.coll == pgoid.DEFAULT_COLLATION_OID {
				// A non-default implicit collation always beats the default.
				parent.coll, parent.loc = coll, location
			} else if coll != pgoid.DEFAULT_COLLATION_OID {
				// A later COLLATE may resolve it, or the parent may not care: report later.
				parent.strength, parent.coll2, parent.loc2 = collConflict, coll, location
			}
		case collExplicit:
			if coll != parent.coll {
				a, err := p.CollationName(p.ctx, parent.coll)
				if err != nil {
					return err
				}
				b, err := p.CollationName(p.ctx, coll)
				if err != nil {
					return err
				}
				return p.errAt(pgerr.CollationMismatch, location, "collation mismatch between explicit collations \"%s\" and \"%s\"", a, b)
			}
		}
	}
	return nil
}

// CollationName is get_collation_name.
func (a *Analyzer) CollationName(ctx context.Context, oid uint32) (string, error) {
	c, err := a.Cat.Collation(ctx, oid)
	if err != nil {
		return "", err
	}
	if c == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for collation %d", oid)
	}
	return c.Name, nil
}

// setCollation is exprSetCollation (nodeFuncs.c); a node whose result is not collatable has no field.
func setCollation(e Expr, coll uint32) {
	switch n := e.(type) {
	case *FuncExpr:
		n.Coll = coll
	case *OpExpr:
		n.Coll = coll
	case *NullIfExpr:
		n.Coll = coll
	case *ArrayExpr:
		n.Coll = coll
	case *RelabelType:
		n.Coll = coll
	case *CoerceViaIO:
		n.Coll = coll
	case *ArrayCoerceExpr:
		n.Coll = coll
	case *CoerceToDomain:
		n.Coll = coll
	case *SubscriptingRef:
		n.Coll = coll
	case *CaseExpr:
		n.Coll = coll
	case *CoalesceExpr:
		n.Coll = coll
	case *MinMaxExpr:
		n.Coll = coll
	case *FieldSelect:
		n.Coll = coll
	case *Aggref:
		n.Coll = coll
	case *MergeSupportFunc:
		n.Coll = coll
	case *WindowFunc:
		n.Coll = coll
	case *JsonValueExpr:
		setCollation(n.Formatted, coll)
	case *JsonExpr:
		n.Collation = coll
	case *JsonConstructorExpr:
		// The result is json[b], or a string type that the coercion makes.
		if n.Coercion != nil {
			setCollation(n.Coercion, coll)
		}
	}
}

// setInputCollation is exprSetInputCollation (nodeFuncs.c).
func setInputCollation(e Expr, coll uint32) {
	switch n := e.(type) {
	case *FuncExpr:
		n.InputColl = coll
	case *OpExpr:
		n.InputColl = coll
	case *DistinctExpr:
		n.InputColl = coll
	case *NullIfExpr:
		n.InputColl = coll
	case *ScalarArrayOpExpr:
		n.InputColl = coll
	case *MinMaxExpr:
		n.InputColl = coll
	case *Aggref:
		n.InputColl = coll
	case *WindowFunc:
		n.InputColl = coll
	}
}

// assignQueryCollations is assign_query_collations (parse_collate.c:103): the expressions of the
// query, each on its own, in the order query_tree_walker visits them. A target entry that a sort or
// group clause refers to must have a collation.
func (p *pstate) assignQueryCollations(q *Query) error {
	for _, te := range q.TargetList {
		if err := p.assignTargetCollations(te, &collState{loc: -1, loc2: -1}); err != nil {
			return err
		}
	}
	for _, a := range q.MergeActionList {
		for _, te := range a.TargetList {
			if err := p.assignTargetCollations(te, &collState{loc: -1, loc2: -1}); err != nil {
				return err
			}
		}
		if a.Qual != nil {
			if err := p.assignExprCollations(a.Qual); err != nil {
				return err
			}
		}
	}
	if q.MergeJoinCondition != nil {
		if err := p.assignExprCollations(q.MergeJoinCondition); err != nil {
			return err
		}
	}
	for _, te := range q.ReturningList {
		if err := p.assignTargetCollations(te, &collState{loc: -1, loc2: -1}); err != nil {
			return err
		}
	}
	if oc := q.OnConflict; oc != nil {
		for _, ie := range oc.ArbiterElems {
			if err := p.assignExprCollations(ie.Expr); err != nil {
				return err
			}
		}
		for _, te := range oc.Set {
			if err := p.assignTargetCollations(te, &collState{loc: -1, loc2: -1}); err != nil {
				return err
			}
		}
		for _, e := range []Expr{oc.ArbiterWhere, oc.Where} {
			if e != nil {
				if err := p.assignExprCollations(e); err != nil {
					return err
				}
			}
		}
	}
	if q.JoinTree != nil {
		for _, n := range q.JoinTree.FromList {
			if err := p.assignJoinCollations(n); err != nil {
				return err
			}
		}
		if q.JoinTree.Quals != nil {
			if err := p.assignExprCollations(q.JoinTree.Quals); err != nil {
				return err
			}
		}
	}
	for _, e := range []Expr{q.HavingQual, q.LimitOffset, q.LimitCount} {
		if e != nil {
			if err := p.assignExprCollations(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// assignJoinCollations does the join conditions of a join tree node.
func (p *pstate) assignJoinCollations(n JoinNode) error {
	j, ok := n.(*JoinExpr)
	if !ok {
		return nil
	}
	if err := p.assignJoinCollations(j.Larg); err != nil {
		return err
	}
	if err := p.assignJoinCollations(j.Rarg); err != nil {
		return err
	}
	if j.Quals != nil {
		return p.assignExprCollations(j.Quals)
	}
	return nil
}
