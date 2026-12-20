package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// OnConflictUpdate is the action DO UPDATE of OnConflictExpr, as OnConflictAction numbers it; DO NOTHING is 1.
const OnConflictUpdate byte = 2

// transformOnConflictClause is transformOnConflictClause (analyze.c:1176): the ON CONFLICT clause c of an INSERT
// into target, a relation named relname. For DO UPDATE the range table gets the entry of the pseudo relation excluded
// first, which the SET list and WHERE see and the inference clause and RETURNING, which come before and after,
// do not (there it is an invalid reference, with the hint). The namespace is the target alone on entry.
func (p *pstate) transformOnConflictClause(c *nodes.OnConflictClause, target *ScopeItem, relname string) (*OnConflictExpr, error) {
	oc := &OnConflictExpr{Action: byte(c.Action)}
	var excl *ScopeItem
	if oc.Action == OnConflictUpdate {
		excl = p.addExcluded(target)
		oc.ExclRelIndex = excl.RTIndex
	}
	if err := p.transformOnConflictArbiter(c, oc, target, relname); err != nil {
		return nil, err
	}
	if oc.Action != OnConflictUpdate {
		return oc, nil
	}
	p.sc.Items = append(p.sc.Items, excl)
	var err error
	if oc.Set, err = p.transformUpdateTargetList(c.TargetList, target, relname); err != nil {
		return nil, err
	}
	if oc.Where, err = p.transformWhereClause(c.WhereClause, ExprKindWhere, "WHERE"); err != nil {
		return nil, err
	}
	p.sc.Items = p.sc.Items[:len(p.sc.Items)-1]
	return oc, nil
}

// addExcluded is the entry of excluded (analyze.c:1198): the target's columns under the name excluded, of the kind
// composite so that it is no relation to read or lock.
func (p *pstate) addExcluded(target *ScopeItem) *ScopeItem {
	rte := &RangeTblEntry{Kind: RTERelation, Alias: &Alias{Name: "excluded"}, Eref: &Alias{Name: "excluded", ColNames: slices.Clone(target.RTE.Eref.ColNames)},
		RelID: target.RelID, RelKind: 'c'}
	item := &ScopeItem{Name: "excluded", RelID: target.RelID, Aliased: true, RelVisible: true, ColsVisible: true, LateralOK: true, RTE: rte,
		Cols: slices.Clone(target.Cols)}
	p.addItem(item)
	for i := range item.Cols {
		if !item.Cols[i].Dropped {
			item.Cols[i].RT, item.Cols[i].RTSyn = item.RTIndex, item.RTIndex
		}
	}
	return item
}

// transformOnConflictArbiter is transformOnConflictArbiter (parse_clause.c:3297): the inference clause of c, or the
// constraint it names, into oc. Which index it names is the planner's (infer_arbiter_indexes), and the rewriter's here.
// relname is the name of the target relation, which the error for an unknown constraint gives, and not an alias.
func (p *pstate) transformOnConflictArbiter(c *nodes.OnConflictClause, oc *OnConflictExpr, target *ScopeItem, relname string) error {
	infer := c.Infer
	if oc.Action == OnConflictUpdate && infer == nil {
		e := p.errAt(pgerr.SyntaxError, c.Loc.Start, "ON CONFLICT DO UPDATE requires inference specification or constraint name")
		e.Hint = "For example, ON CONFLICT (column_name)."
		return e
	}
	// IsCatalogRelation (catalog.c:104).
	if target.RelID < catalog.FirstUnpinnedObjectID {
		return p.errAt(pgerr.FeatureNotSupported, c.Loc.Start, "ON CONFLICT is not supported with system catalog tables")
	}
	if infer == nil {
		return nil
	}
	if infer.IndexElems != nil {
		for _, n := range infer.IndexElems.Items {
			elem, err := p.resolveUniqueIndexElem(n.(*nodes.IndexElem), infer)
			if err != nil {
				return err
			}
			oc.ArbiterElems = append(oc.ArbiterElems, elem)
		}
	}
	if infer.WhereClause != nil {
		var err error
		if oc.ArbiterWhere, err = p.transformExprKind(infer.WhereClause, ExprKindIndexPredicate); err != nil {
			return err
		}
	}
	if infer.Conname != "" {
		con, err := p.Cat.ConstraintByName(p.ctx, target.RelID, infer.Conname)
		if err != nil {
			return err
		}
		if con == nil {
			return p.errAt(pgerr.UndefinedObject, -1, "constraint \"%s\" for table \"%s\" does not exist", infer.Conname, relname)
		}
		oc.Constraint = con.OID
	}
	return nil
}

// resolveUniqueIndexElem is the loop body of resolve_unique_index_expr (parse_clause.c:3201): the element ie of the
// inference clause infer, a column or an expression. An ordering is refused. A collation is looked up; an operator
// class is 0A000.
func (p *pstate) resolveUniqueIndexElem(ie *nodes.IndexElem, infer *nodes.InferClause) (*InferenceElem, error) {
	if ie.Ordering != nodes.SORTBY_DEFAULT {
		return nil, p.errAt(pgerr.InvalidColumnReference, infer.Loc.Start, "ASC/DESC is not allowed in ON CONFLICT clause")
	}
	if ie.NullsOrdering != nodes.SORTBY_NULLS_DEFAULT {
		return nil, p.errAt(pgerr.InvalidColumnReference, infer.Loc.Start, "NULLS FIRST/LAST is not allowed in ON CONFLICT clause")
	}
	raw := ie.Expr
	if raw == nil {
		// A plain column is a ColumnRef at the position of the inference specification.
		raw = &nodes.ColumnRef{Fields: &nodes.List{Items: []nodes.Node{&nodes.String{Str: ie.Name}}}, Loc: infer.Loc}
	}
	e, err := p.transformExprKind(raw, ExprKindIndexExpression)
	if err != nil {
		return nil, err
	}
	elem := &InferenceElem{Expr: e}
	if ie.Collation != nil {
		if elem.Collation, err = p.lookupCollation(ie.Collation, ExprLocation(e)); err != nil {
			return nil, err
		}
	}
	if ie.Opclass != nil {
		return nil, p.unsupported(ie.Loc.Start, "an operator class in an ON CONFLICT clause")
	}
	return elem, nil
}
