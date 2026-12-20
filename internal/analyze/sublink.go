package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// paramSublink is PARAM_SUBLINK, the kind of a Param that stands for an output column of a sub-SELECT.
const paramSublink byte = 2

// transformSubLink is transformSubLink (parse_expr.c:1782): a sub-SELECT in an expression. EXISTS and
// the scalar sub-SELECT need nothing else; "x IN (...)" and "x op ANY/ALL (...)" get the comparison
// of x with the output column, as one operator whose right operand is a Param of the sub-SELECT.
// ARRAY(...) takes the array type of the output column; a column that is an array is 0A000. A row on the left of ANY and ALL is
// compared with the columns of each row of the sub-SELECT, and ROW(...) op (SELECT ...) is the ROWCOMPARE kind, which compares
// the row with the columns of the one row.
func (p *pstate) transformSubLink(n *nodes.SubLink) (Expr, error) {
	kind := nodes.SubLinkType(n.SubLinkType)
	// The location of x IN and x op ANY is that of the IN or the operator.
	loc := n.Loc.Start
	if (kind == nodes.ANY_SUBLINK || kind == nodes.ALL_SUBLINK) && n.OpLoc >= 0 {
		loc = n.OpLoc
	}
	// Every kind of expression allows a sub-SELECT, but those that are stored with a table.
	if what := storedExprSubquery(p.kind); what != "" {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cannot use subquery in %s", what)
	}
	p.hasSubLinks = true
	qtree, err := p.subAnalyze(n.Subselect)
	if err != nil {
		return nil, err
	}
	if p.sublinkQueries == nil {
		p.sublinkQueries = map[*nodes.SubLink]*Query{}
	}
	p.sublinkQueries[n] = qtree
	sl := &SubLink{Kind: byte(kind), Subselect: qtree, Loc: loc}
	var right []*TargetEntry
	for _, te := range qtree.TargetList {
		if !te.ResJunk {
			right = append(right, te)
		}
	}
	switch kind {
	case nodes.EXISTS_SUBLINK:
		return sl, nil
	case nodes.EXPR_SUBLINK, nodes.ARRAY_SUBLINK:
		// The sub-SELECT delivers a single column, junk targets aside.
		if len(right) != 1 {
			return nil, p.errAt(pgerr.SyntaxError, loc, "subquery must return only one column")
		}
		if kind == nodes.ARRAY_SUBLINK {
			elem := ExprType(right[0].Expr)
			t, err := p.typeRow(elem)
			if err != nil {
				return nil, err
			}
			if t.Elem != 0 && t.Len == -1 { // get_promoted_array_type gives an array its own type
				return nil, p.unsupported(loc, "ARRAY(SELECT ...) over a column that is an array")
			}
			if sl.ArrayType, err = p.requireArrayType(elem); err != nil {
				return nil, err
			}
		}
		return sl, nil
	case nodes.ANY_SUBLINK, nodes.ALL_SUBLINK, nodes.ROWCOMPARE_SUBLINK:
	default:
		return nil, p.unsupported(loc, "a sub-SELECT of this kind")
	}
	// If the source was "x IN (select)", it is "x = ANY (select)".
	opname, names := opName{name: "="}, []string{"="}
	if n.OperName != nil {
		if opname, err = p.qualifiedName(n.OperName, loc, "an operator"); err != nil {
			return nil, err
		}
		names = nil
		for _, it := range n.OperName.Items {
			names = append(names, it.(*nodes.String).Str)
		}
	}
	sl.OperName = names
	var left []Expr
	if row, ok := n.Testexpr.(*nodes.RowExpr); ok {
		if left, err = p.rowArgs(row); err != nil {
			return nil, err
		}
	} else {
		lefthand, err := p.transformExpr(n.Testexpr)
		if err != nil {
			return nil, err
		}
		left = []Expr{lefthand}
	}
	var params []Expr
	for _, te := range right {
		params = append(params, &Param{Kind: paramSublink, ID: int(te.ResNo), Type: ExprType(te.Expr), TypMod: ExprTypMod(te.Expr), Coll: ExprCollation(te.Expr), Loc: -1})
	}
	if len(left) < len(params) {
		return nil, p.errAt(pgerr.SyntaxError, loc, "subquery has too many columns")
	}
	if len(left) > len(params) {
		return nil, p.errAt(pgerr.SyntaxError, loc, "subquery has too few columns")
	}
	// make_row_comparison_op: for a single pair the operator must yield boolean itself, not by a coercion.
	cmp, err := p.makeRowComparisonOp(opname, left, params, loc)
	if err != nil {
		return nil, err
	}
	sl.TestExpr = cmp
	return sl, nil
}
