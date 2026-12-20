package analyze

import (
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformExpressionList is transformExpressionList (parse_target.c:220): the expressions of a
// VALUES row, with "rel.*" expanded to the columns. With allowDefault (INSERT) a DEFAULT at the top
// is a SetToDefault that has no type yet.
func (p *pstate) transformExpressionList(list *nodes.List, kind ExprKind, allowDefault bool) ([]Expr, error) {
	var res []Expr
	for _, n := range list.Items {
		switch v := n.(type) {
		case *nodes.SetToDefault:
			if allowDefault {
				res = append(res, &SetToDefault{Loc: v.Loc.Start})
				continue
			}
		case *nodes.ColumnRef:
			if _, ok := v.Fields.Items[len(v.Fields.Items)-1].(*nodes.A_Star); ok {
				// Not a result column, so no number is used.
				saved := p.nextResNo
				tl, err := p.expandColumnRefStar(v)
				p.nextResNo = saved
				if err != nil {
					return nil, err
				}
				for _, te := range tl {
					res = append(res, te.Expr)
				}
				continue
			}
		case *nodes.A_Indirection:
			if _, ok := v.Indirection.Items[len(v.Indirection.Items)-1].(*nodes.A_Star); ok {
				return nil, p.unsupported(v.Loc.Start, "(expression).* in a VALUES list or a row constructor")
			}
		}
		e, err := p.transformExprKind(n, kind)
		if err != nil {
			return nil, err
		}
		res = append(res, e)
	}
	return res, nil
}

// addValues is addRangeTableEntryForValues (parse_relation.c:1949): the entry for the rows, with
// the column types, typmods and collations given, as a FROM item when inFromCl is set. The item is
// not in the join list or the namespace yet.
func (p *pstate) addValues(rows [][]Expr, types []uint32, mods []int32, colls []uint32, inFromCl bool) *ScopeItem {
	rte := &RangeTblEntry{Kind: RTEValues, Eref: &Alias{Name: "*VALUES*"}, InFromCl: inFromCl, ValuesLists: rows,
		ColTypes: types, ColTypMods: mods, ColCollations: colls}
	item := &ScopeItem{Name: "*VALUES*", RelVisible: true, ColsVisible: true, LateralOK: true, RTE: rte}
	p.addItem(item)
	for i := range types {
		rte.Eref.ColNames = append(rte.Eref.ColNames, fmt.Sprintf("column%d", i+1))
		item.Cols = append(item.Cols, ScopeCol{Name: rte.Eref.ColNames[i], AttNum: int16(i + 1),
			Type: types[i], TypMod: mods[i], Coll: colls[i],
			RT: item.RTIndex, RTSyn: item.RTIndex, AttSyn: int16(i + 1)})
	}
	return item
}

// transformValuesClause is transformValuesClause (analyze.c:1538): a VALUES list is a query on one
// VALUES entry, with each column coerced to the common type of its rows. The grammar also allows
// ORDER BY and LIMIT, which are kept; FOR UPDATE is 0A000. The VALUES entry is never LATERAL, as no
// item is in scope to refer to.
func (p *pstate) transformValuesClause(s *nodes.SelectStmt) (*Query, error) {
	q := &Query{CommandType: CmdSelect}
	if err := p.withClause(q, s.WithClause); err != nil {
		return nil, err
	}
	// The columns of all the rows, as the type and collation are those of a column.
	var cols [][]Expr
	nrows := len(s.ValuesLists.Items)
	for _, row := range s.ValuesLists.Items {
		exprs, err := p.transformExpressionList(row.(*nodes.List), ExprKindValues, false)
		if err != nil {
			return nil, err
		}
		// The length after "*" is expanded.
		if cols == nil {
			cols = make([][]Expr, len(exprs))
		} else if len(cols) != len(exprs) {
			return nil, p.errAt(pgerr.SyntaxError, listLocation(exprs), "VALUES lists must all be the same length")
		}
		for i, e := range exprs {
			cols[i] = append(cols[i], e)
		}
	}

	// The common type, typmod and collation of each column. A conflict of implicit collations is no
	// error here: the column has none.
	rows := make([][]Expr, nrows)
	var types []uint32
	var mods []int32
	var colls []uint32
	for _, col := range cols {
		typ, _, err := p.selectCommonType(col, "VALUES")
		if err != nil {
			return nil, err
		}
		for j, e := range col {
			if col[j], err = p.coerceToCommonType(e, typ, "VALUES"); err != nil {
				return nil, err
			}
		}
		coll, err := p.selectCommonCollation(col, true)
		if err != nil {
			return nil, err
		}
		types = append(types, typ)
		mods = append(mods, commonTypMod(typ, col))
		colls = append(colls, coll)
		for j, e := range col {
			rows[j] = append(rows[j], e)
		}
	}

	// addNSItemToQuery with everything visible.
	item := p.addValues(rows, types, mods, colls, true)
	p.joinlist = append(p.joinlist, &RangeTblRef{RTIndex: item.RTIndex})
	p.sc.Items = append(p.sc.Items, item)

	// The target list is as though "*" were expanded.
	q.TargetList = p.expandNSItemAttrs(item, 0, -1)
	var err error
	if q.SortClause, err = p.transformSortClause(s.SortClause, &q.TargetList, ExprKindOrderBy, false); err != nil {
		return nil, err
	}
	if q.LimitOffset, err = p.transformLimitClause(s.LimitOffset, ExprKindOffset, "OFFSET", false); err != nil {
		return nil, err
	}
	if q.LimitCount, err = p.transformLimitClause(s.LimitCount, ExprKindLimit, "LIMIT", s.LimitOption == nodes.LIMIT_OPTION_WITH_TIES); err != nil {
		return nil, err
	}
	q.LimitOption = byte(s.LimitOption)
	if s.LockingClause != nil {
		return nil, p.errAt(pgerr.FeatureNotSupported, -1, "%s cannot be applied to VALUES", lockingStrength(byte(s.LockingClause.Items[0].(*nodes.LockingClause).Strength)))
	}
	for _, it := range p.sc.All {
		q.RTable = append(q.RTable, it.RTE)
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist}
	q.HasSubLinks = p.hasSubLinks
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	return q, nil
}
