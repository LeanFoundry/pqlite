package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The comparison of two rows, ROW(a, b) op ROW(x, y) and ROW(a, b) IS [NOT] DISTINCT FROM ROW(x, y). PostgreSQL makes a
// RowCompareExpr for an ordering operator; pqlite has no such node and writes the lexicographic comparison with the
// operators of the pairs: a < x OR (a = x AND b < y), whose three-valued logic is that of ExecEvalRowCompare (a NULL
// column before the first column that differs makes the result NULL, a NULL after it does not matter). The earlier
// columns use the strict operator, the last one the operator that was written.

// The comparison types of a row comparison operator (CompareType, cmptype.h): the btree strategy numbers, and NE.
const (
	cmpLT, cmpLE, cmpEQ, cmpGE, cmpGT, cmpNE = 1, 2, 3, 4, 5, 6
)

// rowArgs transforms the elements of a row (transformRowExpr, parse_expr.c:2175): "rel.*" is expanded to the columns.
func (p *pstate) rowArgs(r *nodes.RowExpr) ([]Expr, error) {
	if r.Args == nil {
		return nil, nil
	}
	return p.transformExpressionList(r.Args, p.kind, false)
}

// transformRowComparison is the ROW() op ROW() branch of transformAExprOp (parse_expr.c:970).
func (p *pstate) transformRowComparison(a *nodes.A_Expr, n opName, lrow, rrow *nodes.RowExpr) (Expr, error) {
	largs, err := p.rowArgs(lrow)
	if err != nil {
		return nil, err
	}
	rargs, err := p.rowArgs(rrow)
	if err != nil {
		return nil, err
	}
	return p.makeRowComparisonOp(n, largs, rargs, opLoc(a.OpLoc, a.Loc))
}

// makeRowComparisonOp is make_row_comparison_op (parse_expr.c:2838).
func (p *pstate) makeRowComparisonOp(n opName, largs, rargs []Expr, loc int) (Expr, error) {
	if len(largs) != len(rargs) {
		return nil, p.errAt(pgerr.SyntaxError, loc, "unequal number of entries in row expressions")
	}
	if len(largs) == 0 {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cannot compare rows of zero length")
	}
	cmps := make([]*OpExpr, len(largs))
	for i := range largs {
		e, err := p.makeOp(n, largs[i], rargs[i], loc)
		if err != nil {
			return nil, err
		}
		cmps[i] = e.(*OpExpr)
		if t := cmps[i].ResultType; t != pgoid.BOOLOID {
			name, err := p.typeName(t)
			if err != nil {
				return nil, err
			}
			return nil, p.errAt(pgerr.DatatypeMismatch, loc, "row comparison operator must yield type boolean, not type %s", name)
		}
	}
	if len(cmps) == 1 {
		return cmps[0], nil
	}
	// The interpretations that every pair's operator has in a btree family; the lowest one is used.
	common := 1<<(cmpNE+1) - 2
	for _, c := range cmps {
		m, err := p.opInterpretations(c.OpNo)
		if err != nil {
			return nil, err
		}
		common &= m
	}
	cmptype := 0
	for i := cmpLT; i <= cmpNE; i++ {
		if common&(1<<i) != 0 {
			cmptype = i
			break
		}
	}
	if cmptype == 0 {
		e := p.errAt(pgerr.FeatureNotSupported, loc, "could not determine interpretation of row comparison operator %s", n.name)
		e.Hint = "Row comparison operators must be associated with btree operator families."
		return nil, e
	}
	args := make([]Expr, len(cmps))
	for i, c := range cmps {
		args[i] = c
	}
	switch cmptype {
	case cmpEQ:
		return &BoolExpr{Op: AndExpr, Args: args, Loc: loc}, nil
	case cmpNE:
		return &BoolExpr{Op: OrExpr, Args: args, Loc: loc}, nil
	}
	// The columns before the last are written twice, which a volatile function or a sub-select must not be.
	for _, c := range cmps[:len(cmps)-1] {
		if rowArgNotRepeatable(c) {
			return nil, p.unsupported(loc, "a volatile function or a sub-select before the last column of a row comparison")
		}
	}
	strict := int16(btLessStrategy)
	if cmptype == cmpGT || cmptype == cmpGE {
		strict = btGreaterStrategy
	}
	result := Expr(cmps[len(cmps)-1])
	for i := len(cmps) - 2; i >= 0; i-- {
		lt, err := p.rowPairOp(n, cmps[i], cmptype, strict)
		if err != nil {
			return nil, err
		}
		eq, err := p.rowPairOp(n, cmps[i], cmptype, btEqualStrategy)
		if err != nil {
			return nil, err
		}
		result = &BoolExpr{Op: OrExpr, Loc: loc, RowCmp: true, Args: []Expr{lt, &BoolExpr{Op: AndExpr, Loc: loc, Args: []Expr{eq, result}}}}
	}
	return result, nil
}

// opInterpretations is get_op_index_interpretation (lsyscache.c:1317): the set of comparison types that opno has in
// the btree operator families, as bits, and NE for the negator of an equality operator.
func (p *pstate) opInterpretations(opno uint32) (int, error) {
	m := 0
	amops, err := p.Cat.AmopsByOperator(p.ctx, opno)
	if err != nil {
		return 0, err
	}
	for _, a := range amops {
		if a.Method == pgoid.BTREE_AM_OID && a.Strategy >= btLessStrategy && a.Strategy <= btGreaterStrategy {
			m |= 1 << a.Strategy
		}
	}
	op, err := p.Cat.Operator(p.ctx, opno)
	if err != nil || op == nil || op.Negate == 0 {
		return m, err
	}
	amops, err = p.Cat.AmopsByOperator(p.ctx, op.Negate)
	if err != nil {
		return 0, err
	}
	for _, a := range amops {
		if a.Method == pgoid.BTREE_AM_OID && a.Strategy == btEqualStrategy {
			m |= 1 << cmpNE
		}
	}
	return m, nil
}

// rowPairOp is the operator of the strategy in the btree family of cmp, applied to the arguments of cmp.
func (p *pstate) rowPairOp(n opName, cmp *OpExpr, cmptype int, strategy int16) (Expr, error) {
	amops, err := p.Cat.AmopsByOperator(p.ctx, cmp.OpNo)
	if err != nil {
		return nil, err
	}
	for _, a := range amops {
		if a.Method != pgoid.BTREE_AM_OID || int(a.Strategy) != cmptype {
			continue
		}
		opno, err := p.Cat.AmopOperator(p.ctx, a.Family, a.Left, a.Right, strategy)
		if err != nil {
			return nil, err
		}
		if opno == 0 {
			continue
		}
		if opno == cmp.OpNo {
			return copyExpr(cmp), nil
		}
		op, err := p.Cat.Operator(p.ctx, opno)
		if err != nil || op == nil {
			return nil, err
		}
		proc, err := p.opProc(op)
		if err != nil {
			return nil, err
		}
		out := copyExpr(cmp).(*OpExpr)
		out.OpNo, out.OpFuncID, out.Vol = opno, op.Code, proc.Volatile
		return out, nil
	}
	return nil, p.errAt(pgerr.FeatureNotSupported, cmp.Loc, "could not determine interpretation of row comparison operator %s", n.name)
}

// rowArgNotRepeatable says that an expression has a volatile function or a sub-select, which running twice would change.
func rowArgNotRepeatable(e Expr) bool {
	found := false
	walkLevels(e, 0, func(x Expr, _ int) bool {
		switch n := x.(type) {
		case *SubLink:
			found = true
		case *FuncExpr:
			found = found || n.Vol == 'v'
		case *OpExpr:
			found = found || n.Vol == 'v'
		}
		return !found
	})
	return found
}

// transformRowDistinct is the row case of transformAExprDistinct (parse_expr.c:1050).
func (p *pstate) transformRowDistinct(a *nodes.A_Expr, lrow, rrow *nodes.RowExpr) (Expr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	n, err := p.qualifiedName(a.Name, loc, "an operator")
	if err != nil {
		return nil, err
	}
	largs, err := p.rowArgs(lrow)
	if err != nil {
		return nil, err
	}
	rargs, err := p.rowArgs(rrow)
	if err != nil {
		return nil, err
	}
	result, err := p.makeRowDistinctOp(n, largs, rargs, loc)
	if err != nil || a.Kind != nodes.AEXPR_NOT_DISTINCT {
		return result, err
	}
	return &BoolExpr{Op: NotExpr, Args: []Expr{result}, Loc: loc}, nil
}

// makeRowDistinctOp is make_row_distinct_op (parse_expr.c:3040): the pairs are IS DISTINCT FROM, joined by OR.
func (p *pstate) makeRowDistinctOp(n opName, largs, rargs []Expr, loc int) (Expr, error) {
	if len(largs) != len(rargs) {
		return nil, p.errAt(pgerr.SyntaxError, loc, "unequal number of entries in row expressions")
	}
	var result Expr
	for i := range largs {
		op, err := p.makeEqOperator(n, largs[i], rargs[i], loc, "IS DISTINCT FROM")
		if err != nil {
			return nil, err
		}
		var cmp Expr = &DistinctExpr{OpExpr: *op}
		if result == nil {
			result = cmp
		} else {
			result = &BoolExpr{Op: OrExpr, Args: []Expr{result, cmp}, Loc: loc}
		}
	}
	if result == nil { // zero-length rows
		result = &Const{Type: pgoid.BOOLOID, TypMod: -1, Val: int64(0), Loc: -1}
	}
	return result, nil
}
