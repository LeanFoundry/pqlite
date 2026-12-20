package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformExprKind is transformExpr of parse_expr.c:120: transformExprRecurse with p.kind set to
// the kind of the expression, and put back after.
func (p *pstate) transformExprKind(n nodes.Node, kind ExprKind) (Expr, error) {
	saved := p.kind
	p.kind = kind
	e, err := p.transformExpr(n)
	p.kind = saved
	return e, err
}

// transformWhereClause is transformWhereClause (parse_clause.c:1843): a condition, nil for none.
// construct names the clause for the error of a type that is not boolean.
func (p *pstate) transformWhereClause(clause nodes.Node, kind ExprKind, construct string) (Expr, error) {
	if clause == nil {
		return nil, nil
	}
	qual, err := p.transformExprKind(clause, kind)
	if err != nil {
		return nil, err
	}
	return p.coerceToBoolean(qual, construct)
}

// transformLimitClause is transformLimitClause (parse_clause.c:1875): the row count or offset, a
// bigint that has no Vars of the query. withTies is that of a FETCH FIRST ... WITH TIES, which
// does not take a NULL count.
func (p *pstate) transformLimitClause(clause nodes.Node, kind ExprKind, construct string, withTies bool) (Expr, error) {
	if clause == nil {
		return nil, nil
	}
	qual, err := p.transformExprKind(clause, kind)
	if err != nil {
		return nil, err
	}
	if qual, err = p.coerceToSpecificType(qual, pgoid.INT8OID, "bigint", construct); err != nil {
		return nil, err
	}
	if err := p.checkExprIsVarFree(qual, construct); err != nil {
		return nil, err
	}
	// A NULL that is hidden in an expression passes.
	if c, ok := clause.(*nodes.A_Const); ok && withTies && c.Isnull {
		return nil, p.errAt(pgerr.InvalidRowCountInLimitClause, -1, "row count cannot be null in FETCH FIRST ... WITH TIES clause")
	}
	return qual, nil
}

// coerceToSpecificType is coerce_to_specific_type (parse_coerce.c:1148): e as an assignment would
// make it a value of type target, whose name is typeName; construct names the clause for the error.
func (p *pstate) coerceToSpecificType(e Expr, target uint32, typeName, construct string) (Expr, error) {
	input := ExprType(e)
	if input == target {
		return e, nil
	}
	r, err := p.coerceToTargetType(e, input, target, -1, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		name, err := p.typeName(input)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, ExprLocation(e), "argument of %s must be type %s, not type %s", construct, typeName, name)
	}
	return r, nil
}

// checkExprIsVarFree is checkExprIsVarFree (parse_clause.c:1792): e has no Vars of the query.
func (p *pstate) checkExprIsVarFree(e Expr, construct string) error {
	if containsVars(e) {
		return p.errAt(pgerr.InvalidColumnReference, locateVar(e), "argument of %s must not contain variables", construct)
	}
	return nil
}
