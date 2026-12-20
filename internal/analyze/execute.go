package analyze

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// ExecuteParams is EvaluateParams (prepare.c:281) up to the evaluation: each raw expression of the arguments of
// EXECUTE, found in src, is analyzed as an EXECUTE parameter and coerced to the declared type of its parameter as an
// assignment does, and the results are the target list of a SELECT without a FROM, which the caller runs for the
// values. The caller has checked that there are as many arguments as types.
func (a *Analyzer) ExecuteParams(ctx context.Context, src string, args []nodes.Node, types []uint32) (*Query, error) {
	p := a.state(ctx, src, &Scope{}, ExprKindExecuteParameter)
	q := &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}}
	for i, raw := range args {
		e, err := p.transformExpr(raw)
		if err != nil {
			return nil, err
		}
		r, err := p.coerceToTargetType(e, ExprType(e), types[i], -1, coerceAssignment, CoerceImplicitCast, -1)
		if err != nil {
			return nil, err
		}
		if r == nil {
			have, err := p.typeName(ExprType(e))
			if err != nil {
				return nil, err
			}
			want, err := p.typeName(types[i])
			if err != nil {
				return nil, err
			}
			pe := p.errAt(pgerr.DatatypeMismatch, ExprLocation(e), "parameter $%d of type %s cannot be coerced to the expected type %s", i+1, have, want)
			pe.Hint = "You will need to rewrite or cast the expression."
			return nil, pe
		}
		if err := p.assignExprCollations(r); err != nil {
			return nil, err
		}
		q.TargetList = append(q.TargetList, &TargetEntry{Expr: r, ResNo: int16(i + 1), ResName: "?column?"})
	}
	return q, nil
}
