package analyze

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// folder is eval_const_expressions_context (clauses.c:60) for the planner's own mode, not the
// estimating one: only immutable functions are evaluated.
type folder struct {
	*pstate
	caseVal     *Const          // the value of the test expression of the CASE being folded, if it is a Const
	activeFuncs map[uint32]bool // SQL function OIDs currently being inlined, to prevent infinite recursion
	paramSubs   []Expr          // when non-nil, $1..$n PARAM_EXTERN nodes are replaced by paramSubs[n-1]
	inspect     bool            // the tree is only inspected, never run, so inlining also takes system and strict functions
}

// Fold is eval_const_expressions (clauses.c:2256): it returns a new tree, with the constant
// subexpressions of e evaluated and the boolean ones simplified. A function is called through
// a.Call only when it is immutable; with Call nil, or when it has no Go implementation, the call
// stays. An error of an evaluated function is returned as it is, with no position. e is not changed.
//
// Not folded: ArrayExpr, ScalarArrayOpExpr, MinMaxExpr, RowExpr, FieldSelect, SQLValueFunction and Param (their
// arguments are), inlining, and support functions.
func (a *Analyzer) Fold(ctx context.Context, e Expr) (Expr, error) {
	return (&folder{pstate: a.state(ctx, "", nil, ExprKindSelectTarget)}).fold(e)
}

// Planned is Fold for an expression that is only inspected, as contain_mutable_functions_after_planning does,
// or turned into SQLite text, never run by pqlite: a system SQL function, a strict one with an argument that is not
// a constant, and a SQL function behind an operator are inlined too, so that a stable textanycat becomes an
// immutable textcat. The stored tree is not changed.
func (a *Analyzer) Planned(ctx context.Context, e Expr) (Expr, error) {
	return (&folder{pstate: a.state(ctx, "", nil, ExprKindSelectTarget), inspect: true}).fold(e)
}

// fold is eval_const_expressions_mutator (clauses.c:2437).
func (f *folder) fold(e Expr) (Expr, error) {
	switch e := e.(type) {
	case nil:
		return nil, nil
	case *Const:
		c := *e
		return &c, nil
	case *Var:
		v := *e
		return &v, nil
	case *Param:
		if f.paramSubs != nil && e.Kind == paramExtern && e.ID >= 1 && e.ID <= len(f.paramSubs) {
			return f.paramSubs[e.ID-1], nil
		}
		v := *e
		return &v, nil
	case *SetToDefault:
		v := *e
		return &v, nil
	case *SQLValueFunction:
		v := *e
		return &v, nil
	case *MergeSupportFunc:
		v := *e
		return &v, nil
	case *CaseTestExpr:
		// The value of the enclosing CASE, if that is a Const.
		if f.caseVal != nil {
			c := *f.caseVal
			return &c, nil
		}
		v := *e
		return &v, nil
	case *FuncExpr:
		args, err := f.foldAll(e.Args)
		if err != nil {
			return nil, err
		}
		// A VARIADIC array call stays: Call cannot tell it from separate arguments (get_fn_expr_variadic).
		if !e.Variadic {
			simple, err := f.evaluateFunction(e.FuncID, e.ResultType, ExprTypMod(e), e.Coll, e.InputColl, args)
			if simple != nil || err != nil {
				return simple, err
			}
		}
		inlined, err := f.inlineFunction(e.FuncID, e.ResultType, e.Coll, args)
		if inlined != nil || err != nil {
			return inlined, err
		}
		n := *e
		n.Args = args
		return &n, nil
	case *OpExpr:
		args, err := f.foldAll(e.Args)
		if err != nil {
			return nil, err
		}
		simple, err := f.evaluateFunction(e.OpFuncID, e.ResultType, -1, e.Coll, e.InputColl, args)
		if simple != nil || err != nil {
			return simple, err
		}
		if f.inspect {
			inlined, err := f.inlineFunction(e.OpFuncID, e.ResultType, e.Coll, args)
			if inlined != nil || err != nil {
				return inlined, err
			}
		}
		// x = true is x, and x = false is NOT x; simplify_function has failed, so there is no
		// constant NULL and no two Consts.
		if e.OpNo == pgoid.BooleanEqualOperator || e.OpNo == pgoid.BooleanNotEqualOperator {
			if simple, err := f.simplifyBooleanEquality(e.OpNo, args); simple != nil || err != nil {
				return simple, err
			}
		}
		n := *e
		n.Args = args
		return &n, nil
	case *DistinctExpr:
		return f.foldDistinct(e)
	case *NullIfExpr:
		return f.foldNullIf(e)
	case *ScalarArrayOpExpr:
		args, err := f.foldAll(e.Args)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Args = args
		return &n, nil
	case *ArrayExpr:
		elems, err := f.foldAll(e.Elems)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Elems = elems
		return &n, nil
	case *SubscriptingRef:
		// Only the arguments are folded, as for an ArrayExpr; a bound that a slice omits stays nil.
		n := *e
		var err error
		if n.Upper, err = f.foldBounds(e.Upper); err != nil {
			return nil, err
		}
		if n.Lower, err = f.foldBounds(e.Lower); err != nil {
			return nil, err
		}
		if n.Container, err = f.fold(e.Container); err != nil {
			return nil, err
		}
		return &n, nil
	case *MinMaxExpr:
		args, err := f.foldAll(e.Args)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Args = args
		return &n, nil
	case *RowExpr:
		args, err := f.foldAll(e.Args)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Args = args
		return &n, nil
	case *FieldSelect:
		arg, err := f.fold(e.Arg)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Arg = arg
		return &n, nil
	case *BoolExpr:
		return f.foldBool(e)
	case *RelabelType:
		arg, err := f.fold(e.Arg)
		if err != nil {
			return nil, err
		}
		return applyRelabelType(arg, e.ResultType, e.ResultTypMod, e.Coll, e.Format, e.Loc), nil
	case *CollateExpr:
		// A CollateExpr becomes a RelabelType, or nothing, in the same way.
		arg, err := f.fold(e.Arg)
		if err != nil {
			return nil, err
		}
		return applyRelabelType(arg, ExprType(arg), ExprTypMod(arg), e.CollOID, CoerceImplicitCast, e.Loc), nil
	case *CoerceViaIO:
		return f.foldCoerceViaIO(e)
	case *ArrayCoerceExpr:
		return f.foldArrayCoerce(e)
	case *CoerceToDomain:
		// The constraints of the domain are checked when the value is used, so the argument is folded and the node stays.
		arg, err := f.fold(e.Arg)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Arg = arg
		return &n, nil
	case *CaseExpr:
		return f.foldCase(e)
	case *CoalesceExpr:
		return f.foldCoalesce(e)
	case *NullTest:
		arg, err := f.fold(e.Arg)
		if err != nil {
			return nil, err
		}
		if c, ok := arg.(*Const); ok && !e.ArgIsRow {
			return makeBoolConst(c.IsNull == (e.Test == IsNull), false), nil
		}
		n := *e
		n.Arg = arg
		return &n, nil
	case *BooleanTest:
		arg, err := f.fold(e.Arg)
		if err != nil {
			return nil, err
		}
		if c, ok := arg.(*Const); ok {
			isTrue := !c.IsNull && c.Val == int64(1)
			isFalse := !c.IsNull && c.Val == int64(0)
			var r bool
			switch e.Test {
			case IsTrue:
				r = isTrue
			case IsNotTrue:
				r = !isTrue
			case IsFalse:
				r = isFalse
			case IsNotFalse:
				r = !isFalse
			case IsUnknown:
				r = c.IsNull
			case IsNotUnknown:
				r = !c.IsNull
			}
			return makeBoolConst(r, false), nil
		}
		n := *e
		n.Arg = arg
		return &n, nil
	case *Aggref:
		// The arguments and the FILTER are folded; the aggregate is never evaluated.
		n := *e
		var err error
		if len(e.DirectArgs) > 0 {
			if n.DirectArgs, err = f.foldAll(e.DirectArgs); err != nil {
				return nil, err
			}
		}
		if n.Args, err = f.foldTargets(e.Args); err != nil {
			return nil, err
		}
		if n.Filter, err = f.fold(e.Filter); err != nil {
			return nil, err
		}
		return &n, nil
	case *JsonValueExpr:
		// A formatted expression that folds to a constant stands for the whole.
		formatted, err := f.fold(e.Formatted)
		if err != nil {
			return nil, err
		}
		if _, ok := formatted.(*Const); ok {
			return formatted, nil
		}
		raw, err := f.fold(e.Raw)
		if err != nil {
			return nil, err
		}
		return &JsonValueExpr{Raw: raw, Formatted: formatted, Format: e.Format}, nil
	case *JsonConstructorExpr:
		n := *e
		var err error
		if n.Args, err = f.foldAll(e.Args); err != nil {
			return nil, err
		}
		if n.Func, err = f.fold(e.Func); err != nil {
			return nil, err
		}
		// The placeholder of the coercion must not take the value of an enclosing CASE.
		saved := f.caseVal
		f.caseVal = nil
		n.Coercion, err = f.fold(e.Coercion)
		f.caseVal = saved
		if err != nil {
			return nil, err
		}
		return &n, nil
	case *JsonExpr:
		// The expression itself is evaluated by the executor; the expressions it holds fold.
		n := *e
		var err error
		if n.Formatted, err = f.fold(e.Formatted); err != nil {
			return nil, err
		}
		if n.PathSpec, err = f.fold(e.PathSpec); err != nil {
			return nil, err
		}
		if n.PassingValues, err = f.foldAll(e.PassingValues); err != nil {
			return nil, err
		}
		if n.OnEmpty, err = f.foldBehavior(e.OnEmpty); err != nil {
			return nil, err
		}
		if n.OnError, err = f.foldBehavior(e.OnError); err != nil {
			return nil, err
		}
		return &n, nil
	case *JsonIsPredicate:
		arg, err := f.fold(e.Expr)
		if err != nil {
			return nil, err
		}
		n := *e
		n.Expr = arg
		return &n, nil
	case *GroupingFunc:
		n := *e
		args, err := f.foldAll(e.Args)
		if err != nil {
			return nil, err
		}
		n.Args = args
		return &n, nil
	case *WindowFunc:
		// The arguments and the FILTER are folded; the function is never evaluated.
		n := *e
		var err error
		if n.Args, err = f.foldAll(e.Args); err != nil {
			return nil, err
		}
		if n.Filter, err = f.fold(e.Filter); err != nil {
			return nil, err
		}
		return &n, nil
	case *SubLink:
		n := *e
		var err error
		if n.TestExpr, err = f.fold(e.TestExpr); err != nil {
			return nil, err
		}
		if n.Subselect, err = f.foldQuery(e.Subselect); err != nil {
			return nil, err
		}
		return &n, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "unrecognized node type: %T", e)
}

// FoldQuery is eval_const_expressions on every expression of q, in place: the target list, the
// RETURNING list, the conditions of the join tree, HAVING, OFFSET and LIMIT, the VALUES lists, the
// join alias expressions and the grouped expressions, and the same in the subqueries of the range
// table, of the SubLinks and of the WITH items. The Vars of a grouped column stay, as the grouped expression they stand for is
// folded where it is, in the entry of the range table. The sort and group clauses refer to the
// target list by number and need nothing. On an error q is unchanged.
func (a *Analyzer) FoldQuery(ctx context.Context, q *Query) error {
	n, err := (&folder{pstate: a.state(ctx, "", nil, ExprKindSelectTarget)}).foldQuery(q)
	if err != nil {
		return err
	}
	*q = *n
	return nil
}

// foldQuery is a copy of q with its expressions folded.
func (f *folder) foldQuery(q *Query) (*Query, error) {
	c := *q
	var err error
	if c.TargetList, err = f.foldTargets(q.TargetList); err != nil {
		return nil, err
	}
	if c.ReturningList, err = f.foldTargets(q.ReturningList); err != nil {
		return nil, err
	}
	if q.OnConflict != nil {
		oc := *q.OnConflict
		oc.ArbiterElems = make([]*InferenceElem, len(q.OnConflict.ArbiterElems))
		for i, ie := range q.OnConflict.ArbiterElems {
			e := *ie
			if e.Expr, err = f.fold(ie.Expr); err != nil {
				return nil, err
			}
			oc.ArbiterElems[i] = &e
		}
		if oc.ArbiterWhere, err = f.fold(q.OnConflict.ArbiterWhere); err != nil {
			return nil, err
		}
		if oc.Set, err = f.foldTargets(q.OnConflict.Set); err != nil {
			return nil, err
		}
		if oc.Where, err = f.fold(q.OnConflict.Where); err != nil {
			return nil, err
		}
		c.OnConflict = &oc
	}
	if q.MergeActionList != nil {
		c.MergeActionList = make([]*MergeAction, len(q.MergeActionList))
		for i, a := range q.MergeActionList {
			n := *a
			if n.Qual, err = f.fold(a.Qual); err != nil {
				return nil, err
			}
			if n.TargetList, err = f.foldTargets(a.TargetList); err != nil {
				return nil, err
			}
			c.MergeActionList[i] = &n
		}
	}
	if c.MergeJoinCondition, err = f.fold(q.MergeJoinCondition); err != nil {
		return nil, err
	}
	if q.JoinTree != nil {
		jt := *q.JoinTree
		jt.FromList = make([]JoinNode, len(q.JoinTree.FromList))
		for i, n := range q.JoinTree.FromList {
			if jt.FromList[i], err = f.foldJoinNode(n); err != nil {
				return nil, err
			}
		}
		if jt.Quals, err = f.fold(q.JoinTree.Quals); err != nil {
			return nil, err
		}
		c.JoinTree = &jt
	}
	if c.HavingQual, err = f.fold(q.HavingQual); err != nil {
		return nil, err
	}
	if len(q.WindowClause) > 0 {
		c.WindowClause = make([]*WindowClause, len(q.WindowClause))
		for i, wc := range q.WindowClause {
			n := *wc
			if n.StartOffset, err = f.fold(wc.StartOffset); err != nil {
				return nil, err
			}
			if n.EndOffset, err = f.fold(wc.EndOffset); err != nil {
				return nil, err
			}
			c.WindowClause[i] = &n
		}
	}
	if c.LimitOffset, err = f.fold(q.LimitOffset); err != nil {
		return nil, err
	}
	if c.LimitCount, err = f.fold(q.LimitCount); err != nil {
		return nil, err
	}
	if len(q.CTEList) > 0 {
		c.CTEList = make([]*CommonTableExpr, len(q.CTEList))
		for i, cte := range q.CTEList {
			n := *cte
			if n.Query, err = f.foldQuery(cte.Query); err != nil {
				return nil, err
			}
			c.CTEList[i] = &n
		}
	}
	c.RTable = make([]*RangeTblEntry, len(q.RTable))
	for i, rte := range q.RTable {
		r := *rte
		switch rte.Kind {
		case RTESubquery:
			r.Subquery, err = f.foldQuery(rte.Subquery)
		case RTEJoin:
			r.JoinAliasVars, err = f.foldAll(rte.JoinAliasVars)
		case RTEValues:
			r.ValuesLists = make([][]Expr, len(rte.ValuesLists))
			for j, row := range rte.ValuesLists {
				if r.ValuesLists[j], err = f.foldAll(row); err != nil {
					break
				}
			}
		case RTEFunction:
			r.Funcs, err = f.foldFuncs(rte.Funcs)
		case RTEGroup:
			r.GroupExprs, err = f.foldAll(rte.GroupExprs)
		}
		if err != nil {
			return nil, err
		}
		c.RTable[i] = &r
	}
	return &c, nil
}

// foldJoinNode is a copy of the join tree node n with the conditions of its joins folded.
func (f *folder) foldJoinNode(n JoinNode) (JoinNode, error) {
	j, ok := n.(*JoinExpr)
	if !ok {
		return n, nil
	}
	c := *j
	var err error
	if c.Larg, err = f.foldJoinNode(j.Larg); err != nil {
		return nil, err
	}
	if c.Rarg, err = f.foldJoinNode(j.Rarg); err != nil {
		return nil, err
	}
	if c.Quals, err = f.fold(j.Quals); err != nil {
		return nil, err
	}
	return &c, nil
}

// foldTargets is a copy of the target entries with their expressions folded.
func (f *folder) foldTargets(tl []*TargetEntry) ([]*TargetEntry, error) {
	if tl == nil {
		return nil, nil
	}
	out := make([]*TargetEntry, len(tl))
	for i, te := range tl {
		c := *te
		var err error
		if c.Expr, err = f.fold(te.Expr); err != nil {
			return nil, err
		}
		out[i] = &c
	}
	return out, nil
}

// foldFuncs folds the functions of a FROM item. The call of a built-in function that returns one value stays a call
// with folded arguments, which the emitter runs as one row; its result would be a Const that has no columns to read.
func (f *folder) foldFuncs(es []Expr) ([]Expr, error) {
	out := make([]Expr, len(es))
	for i, x := range es {
		if c, ok := x.(*FuncExpr); ok && !c.RetSet && c.FuncID < firstUserOID {
			args, err := f.foldAll(c.Args)
			if err != nil {
				return nil, err
			}
			n := *c
			n.Args = args
			out[i] = &n
			continue
		}
		r, err := f.foldAll([]Expr{x})
		if err != nil {
			return nil, err
		}
		out[i] = r[0]
	}
	return out, nil
}

// foldAll folds each of es; the first error stops it.
func (f *folder) foldAll(es []Expr) ([]Expr, error) {
	out := make([]Expr, len(es))
	for i, e := range es {
		var err error
		if out[i], err = f.fold(e); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// makeBoolConst is makeBoolConst of makefuncs.c.
func makeBoolConst(value, isNull bool) *Const {
	c := &Const{Type: pgoid.BOOLOID, TypMod: -1, IsNull: isNull, Loc: -1}
	if !isNull {
		c.Val = int64(0)
		if value {
			c.Val = int64(1)
		}
	}
	return c
}

// makeNullConst is makeNullConst of makefuncs.c.
func makeNullConst(typ uint32, typmod int32, coll uint32) *Const {
	return &Const{Type: typ, TypMod: typmod, Coll: coll, IsNull: true, Loc: -1}
}

// proc is the pg_proc row of a function that an expression names.
func (f *folder) proc(oid uint32) (*catalog.Proc, error) {
	p, err := f.Cat.Proc(f.ctx, oid)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", oid)
	}
	return p, nil
}

// evaluateFunction is evaluate_function (clauses.c:4504): the Const that the call of funcID gives,
// or nil when the call must stay. args are folded already. A strict function with a NULL Const
// argument gives a NULL Const, whatever the other arguments are; else every argument must be a Const
// and the function immutable and known to Call.
func (f *folder) evaluateFunction(funcID, resultType uint32, typmod int32, coll, inputColl uint32, args []Expr) (Expr, error) {
	proc, err := f.proc(funcID)
	if err != nil {
		return nil, err
	}
	if proc.RetSet || proc.RetType == pgoid.RECORDOID {
		return nil, nil
	}
	hasNull, hasNonConst := false, false
	for _, a := range args {
		if c, ok := a.(*Const); ok {
			hasNull = hasNull || c.IsNull
		} else {
			hasNonConst = true
		}
	}
	if proc.Strict && hasNull {
		return makeNullConst(resultType, typmod, coll), nil
	}
	if hasNonConst || proc.Volatile != 'i' || f.Call == nil {
		return nil, nil
	}
	// A NULL array carries no element type, which array_append and array_prepend need: the rewriter
	// supplies it (rewrite.arrayAdd), so the call stays.
	if (funcID == pgoid.F_ARRAY_APPEND && args[0].(*Const).IsNull) || (funcID == pgoid.F_ARRAY_PREPEND && args[1].(*Const).IsNull) {
		return nil, nil
	}
	datums := make([]pgtypes.Datum, len(args))
	for i, a := range args {
		if c := a.(*Const); !c.IsNull {
			datums[i] = c.Val
		}
	}
	d, ok, err := f.Call(funcID, inputColl, datums)
	if pe, isPg := err.(*pgerr.Error); isPg && proc.Lang == pgoid.SQLlanguageId {
		// evaluate_function runs an SQL-language function through fmgr_sql (clauses.c:4183), so an
		// error of its body gets the CONTEXT of sql_exec_error_callback; an inlined call has none.
		where := `SQL function "` + proc.Name + `" statement 1`
		if pe.Where != "" {
			where = pe.Where + "\n" + where
		}
		pe.Where = where
	}
	if err != nil || !ok {
		return nil, err
	}
	return &Const{Type: resultType, TypMod: typmod, Coll: coll, Val: d, IsNull: d == nil, Loc: -1}, nil
}

// foldDistinct is the DistinctExpr case (clauses.c:2718): NULLs decide it before the equality
// function is asked, and its answer is negated.
func (f *folder) foldDistinct(e *DistinctExpr) (Expr, error) {
	args, err := f.foldAll(e.Args)
	if err != nil {
		return nil, err
	}
	hasNull, allNull, hasNonConst := false, true, false
	for _, a := range args {
		if c, ok := a.(*Const); ok {
			hasNull = hasNull || c.IsNull
			allNull = allNull && c.IsNull
		} else {
			hasNonConst = true
		}
	}
	if !hasNonConst {
		if allNull {
			return makeBoolConst(false, false), nil
		}
		if hasNull {
			return makeBoolConst(true, false), nil
		}
		simple, err := f.evaluateFunction(e.OpFuncID, e.ResultType, -1, e.Coll, e.InputColl, args)
		if err != nil {
			return nil, err
		}
		if c, ok := simple.(*Const); ok {
			if !c.IsNull {
				c.Val = int64(1) - c.Val.(int64)
			}
			return c, nil
		}
	}
	n := *e
	n.Args = args
	return &n, nil
}

// foldNullIf is the NullIfExpr case (clauses.c:2819): a NULL argument means the arguments cannot be
// equal, so the first one is the result; two Consts are compared with the equality function.
func (f *folder) foldNullIf(e *NullIfExpr) (Expr, error) {
	args, err := f.foldAll(e.Args)
	if err != nil {
		return nil, err
	}
	hasNonConst := false
	for _, a := range args {
		if c, ok := a.(*Const); !ok {
			hasNonConst = true
		} else if c.IsNull {
			return args[0], nil
		}
	}
	n := *e
	n.Args = args
	if hasNonConst {
		return &n, nil
	}
	// The function is the equality, which is strict; the arguments are not NULL.
	eq, err := f.evaluateFunction(e.OpFuncID, pgoid.BOOLOID, -1, 0, e.InputColl, args)
	if err != nil {
		return nil, err
	}
	c, ok := eq.(*Const)
	if !ok {
		return &n, nil
	}
	if c.Val == int64(1) {
		return makeNullConst(e.ResultType, ExprTypMod(&n), e.Coll), nil
	}
	first := *args[0].(*Const)
	first.Type, first.TypMod, first.Coll, first.Loc = e.ResultType, ExprTypMod(&n), e.Coll, -1
	return &first, nil
}

// simplifyBooleanEquality is simplify_boolean_equality (clauses.c:4069).
func (f *folder) simplifyBooleanEquality(opno uint32, args []Expr) (Expr, error) {
	var con *Const
	var other Expr
	if c, ok := args[0].(*Const); ok {
		con, other = c, args[1]
	} else if c, ok := args[1].(*Const); ok {
		con, other = c, args[0]
	} else {
		return nil, nil
	}
	if (con.Val == int64(1)) == (opno == pgoid.BooleanEqualOperator) {
		return other, nil
	}
	return f.negateClause(other)
}

// foldBool is the BoolExpr case (clauses.c:2868). The nodes it makes have no location.
func (f *folder) foldBool(e *BoolExpr) (Expr, error) {
	if e.Op == NotExpr {
		arg, err := f.fold(e.Args[0])
		if err != nil {
			return nil, err
		}
		return f.negateClause(arg)
	}
	// AND stops at a false Const and drops the true ones; OR is the mirror.
	decisive := int64(0)
	if e.Op == OrExpr {
		decisive = 1
	}
	var newargs []Expr
	haveNull := false
	todo := slices.Clone(e.Args)
	for len(todo) > 0 {
		arg := todo[0]
		todo = todo[1:]
		// Flatten a nested clause of the same kind, before and after folding the argument.
		if b, ok := arg.(*BoolExpr); ok && b.Op == e.Op {
			todo = append(slices.Clone(b.Args), todo...)
			continue
		}
		arg, err := f.fold(arg)
		if err != nil {
			return nil, err
		}
		if b, ok := arg.(*BoolExpr); ok && b.Op == e.Op {
			todo = append(slices.Clone(b.Args), todo...)
			continue
		}
		if c, ok := arg.(*Const); ok {
			if c.IsNull {
				haveNull = true
			} else if c.Val == decisive {
				return makeBoolConst(decisive == 1, false), nil
			}
			continue
		}
		newargs = append(newargs, arg)
	}
	if haveNull {
		newargs = append(newargs, makeBoolConst(false, true))
	}
	switch len(newargs) {
	case 0:
		return makeBoolConst(decisive == 0, false), nil
	case 1:
		return newargs[0], nil
	}
	return &BoolExpr{Op: e.Op, Args: newargs, Loc: -1}, nil
}

// negateClause is negate_clause (prepqual.c:73): NOT of e, pushed down where PostgreSQL does.
func (f *folder) negateClause(e Expr) (Expr, error) {
	switch e := e.(type) {
	case *Const:
		if e.IsNull {
			return makeBoolConst(false, true), nil
		}
		return makeBoolConst(e.Val == int64(0), false), nil
	case *OpExpr:
		op, err := f.Cat.Operator(f.ctx, e.OpNo)
		if err != nil {
			return nil, err
		}
		if op == nil || op.Negate == 0 {
			break
		}
		neg, vol, err := f.negator(op.Negate)
		if err != nil {
			return nil, err
		}
		n := *e
		n.OpNo, n.OpFuncID, n.Vol = op.Negate, neg, vol
		return &n, nil
	case *ScalarArrayOpExpr:
		op, err := f.Cat.Operator(f.ctx, e.OpNo)
		if err != nil {
			return nil, err
		}
		if op == nil || op.Negate == 0 {
			break
		}
		neg, vol, err := f.negator(op.Negate)
		if err != nil {
			return nil, err
		}
		n := *e
		n.OpNo, n.OpFuncID, n.Vol, n.UseOr = op.Negate, neg, vol, !e.UseOr
		return &n, nil
	case *BoolExpr:
		switch e.Op {
		case NotExpr:
			// NOT underneath NOT: they cancel.
			return e.Args[0], nil
		case AndExpr, OrExpr:
			// De Morgan.
			args := make([]Expr, len(e.Args))
			for i, a := range e.Args {
				var err error
				if args[i], err = f.negateClause(a); err != nil {
					return nil, err
				}
			}
			op := OrExpr
			if e.Op == OrExpr {
				op = AndExpr
			}
			return &BoolExpr{Op: op, Args: args, Loc: -1}, nil
		}
	case *NullTest:
		// The two kinds are not inverses for a row.
		if !e.ArgIsRow {
			n := *e
			n.Test = IsNull
			if e.Test == IsNull {
				n.Test = IsNotNull
			}
			return &n, nil
		}
	case *BooleanTest:
		n := *e
		n.Test = e.Test ^ 1 // IsTrue/IsNotTrue, IsFalse/IsNotFalse, IsUnknown/IsNotUnknown
		return &n, nil
	}
	return &BoolExpr{Op: NotExpr, Args: []Expr{e}, Loc: -1}, nil
}

// negator is the function and volatility of the operator that negates another.
func (f *folder) negator(opno uint32) (funcID uint32, vol byte, err error) {
	op, err := f.Cat.Operator(f.ctx, opno)
	if err != nil {
		return 0, 0, err
	}
	if op == nil {
		return 0, 0, pgerr.New(pgerr.InternalError, "cache lookup failed for operator %d", opno)
	}
	p, err := f.proc(op.Code)
	if err != nil {
		return 0, 0, err
	}
	return op.Code, p.Volatile, nil
}

// foldCoerceViaIO is the CoerceViaIO case (clauses.c:3035): the output function of the source type
// and the input function of the target are evaluated as a pair, when both are immutable and
// pgtypes has both types. A NULL argument gives a NULL, as both functions are strict.
func (f *folder) foldCoerceViaIO(e *CoerceViaIO) (Expr, error) {
	arg, err := f.fold(e.Arg)
	if err != nil {
		return nil, err
	}
	if c, ok := arg.(*Const); ok {
		if c.IsNull {
			return makeNullConst(e.ResultType, -1, e.Coll), nil
		}
		src, srcOK, err := f.Cat.ValueCodec(f.ctx, c.Type)
		if err != nil {
			return nil, err
		}
		dst, dstOK, err := f.Cat.ValueCodec(f.ctx, e.ResultType)
		if err != nil {
			return nil, err
		}
		if e.Vol == 'i' && srcOK && dstOK {
			s, err := src.Out(c.Val, f.Env)
			if err != nil {
				return nil, err
			}
			v, err := dst.In(s, -1, f.Env)
			if _, isName := err.(*pgtypes.NameLookup); err != nil && !isName {
				return nil, err
			} else if err == nil {
				return &Const{Type: e.ResultType, TypMod: -1, Coll: e.Coll, Val: v, Loc: -1}, nil
			}
		}
	}
	n := *e
	n.Arg = arg
	return &n, nil
}

// foldBounds folds the bounds of a SubscriptingRef, leaving the omitted ones nil.
func (f *folder) foldBounds(l []Expr) ([]Expr, error) {
	if l == nil {
		return nil, nil
	}
	out := make([]Expr, len(l))
	for i, b := range l {
		if b == nil {
			continue
		}
		var err error
		if out[i], err = f.fold(b); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// foldArrayCoerce is the ArrayCoerceExpr case (clauses.c:3121): the argument is folded, and the
// element expression with its placeholder kept: it must not take the value of an enclosing CASE.
// A NULL argument gives NULL, as the conversion is not run for a NULL array. PostgreSQL also
// evaluates a Const argument over an immutable element expression; pqlite leaves that to the
// rewriter's helper -52.
func (f *folder) foldArrayCoerce(e *ArrayCoerceExpr) (Expr, error) {
	arg, err := f.fold(e.Arg)
	if err != nil {
		return nil, err
	}
	saved := f.caseVal
	f.caseVal = nil
	elem, err := f.fold(e.ElemExpr)
	f.caseVal = saved
	if err != nil {
		return nil, err
	}
	if c, ok := arg.(*Const); ok && c.IsNull {
		return makeNullConst(e.ResultType, e.ResultTypMod, e.Coll), nil
	}
	n := *e
	n.Arg, n.ElemExpr = arg, elem
	return &n, nil
}

// foldCase is the CaseExpr case (clauses.c:3188). A test expression that folds to a Const is
// substituted for the placeholders and dropped. An arm whose condition is false or NULL is dropped
// without folding its result; an arm whose condition is true, after the arms before it, becomes
// the ELSE.
func (f *folder) foldCase(e *CaseExpr) (Expr, error) {
	newarg, err := f.fold(e.Arg)
	if err != nil {
		return nil, err
	}
	saved := f.caseVal
	defer func() { f.caseVal = saved }()
	f.caseVal = nil
	if c, ok := newarg.(*Const); ok {
		f.caseVal, newarg = c, nil
	}
	var whens []*CaseWhen
	constTrue := false
	var defresult Expr
	for _, w := range e.Whens {
		cond, err := f.fold(w.Cond)
		if err != nil {
			return nil, err
		}
		if c, ok := cond.(*Const); ok {
			if c.IsNull || c.Val == int64(0) {
				continue
			}
			constTrue = true
		}
		result, err := f.fold(w.Result)
		if err != nil {
			return nil, err
		}
		if !constTrue {
			whens = append(whens, &CaseWhen{Cond: cond, Result: result, Loc: w.Loc})
			continue
		}
		defresult = result
		break
	}
	if !constTrue {
		if defresult, err = f.fold(e.Default); err != nil {
			return nil, err
		}
	}
	if len(whens) == 0 {
		return defresult, nil
	}
	return &CaseExpr{Type: e.Type, Coll: e.Coll, Arg: newarg, Whens: whens, Default: defresult, Loc: e.Loc}, nil
}

// foldCoalesce is the CoalesceExpr case (clauses.c:3359): NULL Consts drop out, and the first
// non-NULL Const ends the list.
func (f *folder) foldCoalesce(e *CoalesceExpr) (Expr, error) {
	var args []Expr
	for _, a := range e.Args {
		a, err := f.fold(a)
		if err != nil {
			return nil, err
		}
		if c, ok := a.(*Const); ok {
			if c.IsNull {
				continue
			}
			if args == nil {
				return c, nil
			}
			args = append(args, c)
			break
		}
		args = append(args, a)
	}
	if args == nil {
		return makeNullConst(e.Type, -1, e.Coll), nil
	}
	return &CoalesceExpr{Type: e.Type, Coll: e.Coll, Args: args, Loc: e.Loc}, nil
}

// foldBehavior folds the expression of an ON ERROR or ON EMPTY behavior into a copy of it.
func (f *folder) foldBehavior(b *JsonBehavior) (*JsonBehavior, error) {
	if b == nil || b.Expr == nil {
		return b, nil
	}
	n := *b
	var err error
	if n.Expr, err = f.fold(b.Expr); err != nil {
		return nil, err
	}
	return &n, nil
}
