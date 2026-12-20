package analyze

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// CastQuery is the query SELECT $1 whose parameter, of type from, comes out as type to with the type modifier typmod,
// by the conversion that PL/pgSQL uses to assign a value (get_cast_hashentry, pl_exec.c:8271): the assignment cast, or,
// where the catalog has none, the output function of from followed by the input function of to.
func (a *Analyzer) CastQuery(ctx context.Context, from, to uint32, typmod int32) (*Query, error) {
	const src = "SELECT $1"
	stmts, err := parser.Parse(src)
	if err != nil {
		return nil, err
	}
	a.ParamTypes, a.VarParams = []uint32{from}, false
	p := &pstate{Analyzer: a, ctx: ctx, src: src, sc: &Scope{}, nextResNo: 1, resolveUnknowns: true}
	q, err := p.transformStmt(stmts[0].Node, true)
	if err != nil {
		return nil, err
	}
	if len(q.TargetList) != 1 {
		return nil, pgerr.New(pgerr.InternalError, "SELECT $1 has %d columns", len(q.TargetList))
	}
	te := q.TargetList[0]
	coerced, err := p.coerceToTargetType(te.Expr, from, to, typmod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if coerced == nil {
		vol, err := p.ioVolatility(from, to)
		if err != nil {
			return nil, err
		}
		coerced = &CoerceViaIO{Arg: te.Expr, ResultType: to, Format: CoerceImplicitCast, Vol: vol, Loc: -1}
		if coerced, err = p.coerceTypeTypmod(coerced, to, typmod, coerceAssignment, CoerceImplicitCast, -1, false); err != nil {
			return nil, err
		}
	}
	te.Expr = coerced
	return q, nil
}
