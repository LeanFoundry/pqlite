package plexec

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// caseInfo is what compiling a simple CASE settles: the variable that holds the value of its expression, which
// has the type that the value has when the statement runs, the scope that the conditions see it in, and the
// condition of each WHEN, "var IN (values)".
type caseInfo struct {
	v     *Var
	sc    *scope
	whens []plpgsql.Expr
}

// execCase is exec_stmt_case: the expression of a simple CASE is evaluated once and each WHEN compares the value
// to its list.
func (fr *frame) execCase(ctx context.Context, sc *scope, s *plpgsql.CaseStmt) (ctl, error) {
	ci := fr.f.cases[s]
	if ci != nil {
		val, col, err := fr.eval(ctx, sc, s.Expr)
		if err != nil {
			return ctlNone, err
		}
		typ := col.Type
		if typ == pgoid.UNKNOWNOID {
			typ = pgoid.TEXTOID
		}
		if fr.dyn == nil {
			fr.dyn = map[int]uint32{}
		}
		fr.dyn[ci.v.Slot] = typ
		fr.shapeSet = false
		fr.vals[ci.v.Slot-1] = val
	}
	for i := range s.Whens {
		w := &s.Whens[i]
		cond, csc := &w.Expr, sc
		if ci != nil {
			cond, csc = &ci.whens[i], ci.sc
		}
		ok, err := fr.evalBool(ctx, csc, cond)
		if err != nil {
			return ctlNone, err
		}
		if ok {
			return fr.execStmts(ctx, w.Body)
		}
	}
	if !s.HasElse {
		e := pgerr.New(pgerr.CaseNotFound, "case not found")
		e.Hint = "CASE statement is missing ELSE part."
		return ctlNone, e
	}
	return fr.execStmts(ctx, s.Else)
}
