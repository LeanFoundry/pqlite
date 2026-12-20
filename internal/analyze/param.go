package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// paramExtern is PARAM_EXTERN, the kind of a Param that stands for a parameter of the statement.
const paramExtern byte = 0

// maxParams is the most parameters a statement can have: Bind and ParameterDescription count them in
// 16 bits. PostgreSQL lets $n go up to MaxAllocSize / sizeof(Oid) here; that would allocate 1 GB.
const maxParams = 65535

// variableParamRef is variable_paramref_hook (parse_param.c:151): ParamTypes grows to hold $n, a
// parameter not seen before has the type unknown, and the Param has the type recorded for it.
func (p *pstate) variableParamRef(n, loc int) (Expr, error) {
	if n <= 0 || n > maxParams {
		return nil, p.errAt(pgerr.UndefinedParameter, loc, "there is no parameter $%d", n)
	}
	for len(p.ParamTypes) < n {
		p.ParamTypes = append(p.ParamTypes, 0)
	}
	if p.ParamTypes[n-1] == 0 {
		p.ParamTypes[n-1] = pgoid.UNKNOWNOID
	}
	typ := p.ParamTypes[n-1]
	// get_typcollation gives InvalidOid for a type that does not exist, which a declared type may be.
	t, err := p.Cat.Type(p.ctx, typ)
	if err != nil {
		return nil, err
	}
	param := &Param{Kind: paramExtern, ID: n, Type: typ, TypMod: -1, Loc: loc}
	if t != nil {
		param.Coll = t.Collation
	}
	return param, nil
}

// coerceParam is variable_coerce_param_hook (parse_param.c:187) for an extern Param of type unknown:
// the target type becomes the type of the parameter, and the Param is changed to have it, with no
// typmod and the type's collation and, as its location, the leftmost of its own and loc. A target
// type that differs from the one recorded is 42P08.
func (p *pstate) coerceParam(param *Param, target uint32, loc int) (Expr, error) {
	if param.ID <= 0 || param.ID > len(p.ParamTypes) {
		return nil, p.errAt(pgerr.UndefinedParameter, param.Loc, "there is no parameter $%d", param.ID)
	}
	switch recorded := p.ParamTypes[param.ID-1]; recorded {
	case pgoid.UNKNOWNOID:
		p.ParamTypes[param.ID-1] = target
	case target:
	default:
		have, err := p.typeName(recorded)
		if err != nil {
			return nil, err
		}
		want, err := p.typeName(target)
		if err != nil {
			return nil, err
		}
		e := p.errAt(pgerr.AmbiguousParameter, param.Loc, "inconsistent types deduced for parameter $%d", param.ID)
		e.Detail = have + " versus " + want
		return nil, e
	}
	t, err := p.typeRow(target)
	if err != nil {
		return nil, err
	}
	param.Type, param.TypMod, param.Coll = target, -1, t.Collation
	if loc >= 0 && (param.Loc < 0 || loc < param.Loc) {
		param.Loc = loc
	}
	return param, nil
}

// checkParams is check_variable_parameters (parse_param.c:269) and the check after it in
// pg_analyze_and_rewrite_varparams (postgres.c:728): a Param whose type is not the one recorded for
// its parameter is 42P08, because nothing coerced it before another use settled the type, and a
// parameter whose type is still unknown is 42P18.
func (p *pstate) checkParams(q *Query) error {
	var err error
	walkQueryLevels(q, 0, func(n Expr, _ int) bool {
		if param, ok := n.(*Param); ok && err == nil && param.Kind == paramExtern && param.Type != p.ParamTypes[param.ID-1] {
			err = p.errAt(pgerr.AmbiguousParameter, param.Loc, "could not determine data type of parameter $%d", param.ID)
		}
		return err == nil
	})
	if err != nil {
		return err
	}
	for i, t := range p.ParamTypes {
		if t == 0 || t == pgoid.UNKNOWNOID {
			return pgerr.New(pgerr.IndeterminateDatatype, "could not determine data type of parameter $%d", i+1)
		}
	}
	return nil
}
