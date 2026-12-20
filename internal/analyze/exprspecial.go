package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformAExpr is the A_Expr case of transformExprRecurse (parse_expr.c:205). The kinds that need
// arrays, rows or sub-selects give 0A000.
func (p *pstate) transformAExpr(a *nodes.A_Expr) (Expr, error) {
	switch a.Kind {
	case nodes.AEXPR_OP, nodes.AEXPR_LIKE, nodes.AEXPR_ILIKE, nodes.AEXPR_SIMILAR:
		// LIKE, ILIKE and SIMILAR are transformed just like AEXPR_OP.
		return p.transformAExprOp(a)
	case nodes.AEXPR_DISTINCT, nodes.AEXPR_NOT_DISTINCT:
		return p.transformAExprDistinct(a)
	case nodes.AEXPR_NULLIF:
		return p.transformAExprNullIf(a)
	case nodes.AEXPR_IN:
		return p.transformAExprIn(a)
	case nodes.AEXPR_BETWEEN, nodes.AEXPR_NOT_BETWEEN, nodes.AEXPR_BETWEEN_SYM, nodes.AEXPR_NOT_BETWEEN_SYM:
		return p.transformAExprBetween(a)
	case nodes.AEXPR_OP_ANY, nodes.AEXPR_OP_ALL:
		return p.transformAExprOpAnyAll(a)
	case nodes.AEXPR_OVERLAPS:
		return p.transformOverlaps(a)
	}
	return nil, p.unsupported(opLoc(a.OpLoc, a.Loc), "OVERLAPS")
}

// transformOverlaps is the action of gram.y's "row OVERLAPS row" (gram.y:15162): the call of
// pg_catalog.overlaps with the four elements, written in SQL syntax and located at the OVERLAPS
// token. The parser has checked that each row has two elements.
func (p *pstate) transformOverlaps(a *nodes.A_Expr) (Expr, error) {
	left, right := a.Lexpr.(*nodes.RowExpr), a.Rexpr.(*nodes.RowExpr)
	return p.transformFuncCall(&nodes.FuncCall{
		Funcname:   &nodes.List{Items: []nodes.Node{&nodes.String{Str: "pg_catalog"}, &nodes.String{Str: "overlaps"}}},
		Args:       &nodes.List{Items: append(slices.Clone(left.Args.Items), right.Args.Items...)},
		FuncFormat: int(nodes.COERCE_SQL_SYNTAX),
		Loc:        nodes.Loc{Start: opLoc(a.OpLoc, a.Loc), End: -1},
	})
}

// transformAExprOpAnyAll is transformAExprOpAny and transformAExprOpAll (parse_expr.c:1003,
// 1017): "x op ANY (array)" and "x op ALL (array)".
func (p *pstate) transformAExprOpAnyAll(a *nodes.A_Expr) (Expr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	n, err := p.qualifiedName(a.Name, loc, "an operator")
	if err != nil {
		return nil, err
	}
	left, err := p.transformExpr(a.Lexpr)
	if err != nil {
		return nil, err
	}
	right, err := p.transformExpr(a.Rexpr)
	if err != nil {
		return nil, err
	}
	return p.makeScalarArrayOp(n, a.Kind == nodes.AEXPR_OP_ANY, left, right, loc)
}

// coerceToBoolean is coerce_to_boolean (parse_coerce.c:1162); construct names the SQL construct for
// the error. The check that the expression returns no set is not needed: set-returning functions
// and operators are 0A000 until WP3.
func (p *pstate) coerceToBoolean(e Expr, construct string) (Expr, error) {
	input := ExprType(e)
	if input == pgoid.BOOLOID {
		return e, nil
	}
	r, err := p.coerceToTargetType(e, input, pgoid.BOOLOID, -1, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		name, err := p.typeName(input)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, ExprLocation(e), "argument of %s must be type %s, not type %s", construct, "boolean", name)
	}
	return r, nil
}

// transformBoolExpr is transformBoolExpr (parse_expr.c:1413). The grammar (gram.y makeAndExpr and
// makeOrExpr) flattens a left operand that has the same operator, and omni does not, so it is done
// here. As in makeAndExpr and makeOrExpr, the location is that of the first, innermost left,
// operator token.
func (p *pstate) transformBoolExpr(b *nodes.BoolExpr) (Expr, error) {
	var op BoolOp
	var opname string
	switch b.Boolop {
	case nodes.AND_EXPR:
		op, opname = AndExpr, "AND"
	case nodes.OR_EXPR:
		op, opname = OrExpr, "OR"
	case nodes.NOT_EXPR:
		op, opname = NotExpr, "NOT"
	default:
		return nil, pgerr.New(pgerr.InternalError, "unrecognized boolop: %d", int(b.Boolop))
	}
	raw := b.Args.Items
	first := b
	for op != NotExpr {
		inner, ok := raw[0].(*nodes.BoolExpr)
		if !ok || inner.Boolop != b.Boolop {
			break
		}
		raw = append(append([]nodes.Node(nil), inner.Args.Items...), raw[1:]...)
		first = inner
	}
	args := make([]Expr, len(raw))
	for i, r := range raw {
		arg, err := p.transformExpr(r)
		if err != nil {
			return nil, err
		}
		if args[i], err = p.coerceToBoolean(arg, opname); err != nil {
			return nil, err
		}
	}
	return &BoolExpr{Op: op, Args: args, Loc: opLoc(first.OpLoc, first.Loc)}, nil
}

// isNullConst is exprIsNullConstant of a raw expression: an undecorated NULL.
func isNullConst(n nodes.Node) bool {
	c, ok := n.(*nodes.A_Const)
	return ok && c.Isnull
}

// transformAExprDistinct is transformAExprDistinct (parse_expr.c:1031).
func (p *pstate) transformAExprDistinct(a *nodes.A_Expr) (Expr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	// A NULL literal on either side makes a NullTest of the other side, which needs no = operator.
	for _, side := range [2]struct{ null, other nodes.Node }{{a.Rexpr, a.Lexpr}, {a.Lexpr, a.Rexpr}} {
		if !isNullConst(side.null) {
			continue
		}
		arg, err := p.transformExpr(side.other)
		if err != nil {
			return nil, err
		}
		test := IsNotNull
		if a.Kind == nodes.AEXPR_NOT_DISTINCT {
			test = IsNull
		}
		return &NullTest{Arg: arg, Test: test, Loc: loc}, nil
	}
	if lrow, ok := a.Lexpr.(*nodes.RowExpr); ok {
		if rrow, ok := a.Rexpr.(*nodes.RowExpr); ok {
			return p.transformRowDistinct(a, lrow, rrow)
		}
	}
	op, err := p.eqOperator(a, "IS DISTINCT FROM")
	if err != nil {
		return nil, err
	}
	var result Expr = &DistinctExpr{OpExpr: *op}
	// NOT DISTINCT is a DistinctExpr with a NOT on top.
	if a.Kind == nodes.AEXPR_NOT_DISTINCT {
		result = &BoolExpr{Op: NotExpr, Args: []Expr{result}, Loc: loc}
	}
	return result, nil
}

// eqOperator transforms both sides of a and makes the operator of its name, which must give
// boolean: the common part of make_distinct_op (parse_expr.c:3084) and transformAExprNullIf.
func (p *pstate) eqOperator(a *nodes.A_Expr, construct string) (*OpExpr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	n, err := p.qualifiedName(a.Name, loc, "an operator")
	if err != nil {
		return nil, err
	}
	left, err := p.transformExpr(a.Lexpr)
	if err != nil {
		return nil, err
	}
	right, err := p.transformExpr(a.Rexpr)
	if err != nil {
		return nil, err
	}
	return p.makeEqOperator(n, left, right, loc, construct)
}

// makeEqOperator makes the operator n of two transformed operands, which must give boolean.
func (p *pstate) makeEqOperator(n opName, left, right Expr, loc int, construct string) (*OpExpr, error) {
	e, err := p.makeOp(n, left, right, loc)
	if err != nil {
		return nil, err
	}
	op := e.(*OpExpr)
	if op.ResultType != pgoid.BOOLOID {
		return nil, p.errAt(pgerr.DatatypeMismatch, loc, "%s requires = operator to yield boolean", construct)
	}
	return op, nil
}

// transformAExprNullIf is transformAExprNullIf (parse_expr.c:1082).
func (p *pstate) transformAExprNullIf(a *nodes.A_Expr) (Expr, error) {
	op, err := p.eqOperator(a, "NULLIF")
	if err != nil {
		return nil, err
	}
	// The comparison yields boolean, but the NullIfExpr yields the first operand's type.
	op.ResultType = ExprType(op.Args[0])
	return &NullIfExpr{OpExpr: *op}, nil
}

// containsVars is contain_vars_of_level(e, 0): a Var of this level, also inside a sub-SELECT where it
// is one level up.
func containsVars(e Expr) bool {
	found := false
	walkLevels(e, 0, func(n Expr, sub int) bool {
		if v, ok := n.(*Var); ok && v.LevelsUp == sub {
			found = true
		}
		return !found
	})
	return found
}

// locateVar is locate_var_of_level(e, 0): the location of the first Var of this level, -1 if none.
func locateVar(e Expr) int {
	loc := -1
	walkLevels(e, 0, func(n Expr, sub int) bool {
		if v, ok := n.(*Var); ok && v.LevelsUp == sub && loc < 0 {
			loc = v.Loc
		}
		return loc < 0
	})
	return loc
}

// transformAExprIn is transformAExprIn (parse_expr.c:1125): "x IN (list)" is one ScalarArrayOpExpr
// over the items without Vars, when they have a common type with an array type, and a chain of
// comparisons for the rest. The left expression is shared by those, except that an unknown-type one
// is copied for each, as make_op's argument is: coercing a Param settles its type in place. A
// sub-select on the right is 0A000, as is a row on either side (transformExpr gives that).
func (p *pstate) transformAExprIn(a *nodes.A_Expr) (Expr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	list, ok := a.Rexpr.(*nodes.List)
	if !ok {
		return nil, p.unsupported(loc, "%T", a.Rexpr)
	}
	n, err := p.qualifiedName(a.Name, loc, "an operator")
	if err != nil {
		return nil, err
	}
	// If the operator is <>, combine with AND, not OR.
	useOr := n.name != "<>"
	lexpr, err := p.transformExpr(a.Lexpr)
	if err != nil {
		return nil, err
	}
	var rexprs, rvars, rnonvars []Expr
	for _, it := range list.Items {
		r, err := p.transformExpr(it)
		if err != nil {
			return nil, err
		}
		rexprs = append(rexprs, r)
		if containsVars(r) {
			rvars = append(rvars, r)
		} else {
			rnonvars = append(rnonvars, r)
		}
	}
	var result Expr
	// A ScalarArrayOpExpr is only useful for more than one non-Var item.
	if len(rnonvars) > 1 {
		all := append([]Expr{lexpr}, rnonvars...)
		// The left type comes first, so it is preferred when there is doubt.
		scalar, _, err := p.selectCommonType(all, "")
		if err != nil {
			return nil, err
		}
		if scalar != 0 {
			types := make([]uint32, len(all))
			for i, e := range all {
				types[i] = ExprType(e)
			}
			if ok, err := p.verifyCommonTypeOIDs(scalar, types); err != nil {
				return nil, err
			} else if !ok {
				scalar = 0
			}
		}
		var array uint32
		if scalar != 0 && scalar != pgoid.RECORDOID {
			if array, err = p.arrayType(scalar); err != nil {
				return nil, err
			}
		}
		if array != 0 {
			elems := make([]Expr, len(rnonvars))
			for i, r := range rnonvars {
				if elems[i], err = p.coerceToCommonType(r, scalar, "IN"); err != nil {
					return nil, err
				}
			}
			arr := &ArrayExpr{ArrayType: array, ElemType: scalar, Elems: elems, Loc: -1}
			if result, err = p.makeScalarArrayOp(n, useOr, lexpr, arr, loc); err != nil {
				return nil, err
			}
			// Only the Vars are left for the loop below.
			rexprs = rvars
		}
	}
	for _, r := range rexprs {
		l := lexpr
		if ExprType(l) == pgoid.UNKNOWNOID {
			l = copyExpr(l)
		}
		var cmp Expr
		var err error
		lrow, lok := l.(*RowExpr)
		rrow, rok := r.(*RowExpr)
		if lok && rok {
			// A row against a row compares the entries pair by pair, on a copy of the left row.
			cmp, err = p.makeRowComparison(n, copyExpr(lrow).(*RowExpr), rrow, loc)
		} else {
			cmp, err = p.makeOp(n, l, r, loc)
		}
		if err != nil {
			return nil, err
		}
		if cmp, err = p.coerceToBoolean(cmp, "IN"); err != nil {
			return nil, err
		}
		switch {
		case result == nil:
			result = cmp
		case useOr:
			result = &BoolExpr{Op: OrExpr, Args: []Expr{result, cmp}, Loc: loc}
		default:
			result = &BoolExpr{Op: AndExpr, Args: []Expr{result, cmp}, Loc: loc}
		}
	}
	return result, nil
}

// transformAExprBetween is transformAExprBetween (parse_expr.c:1294): BETWEEN is rewritten as
// comparisons on the raw tree, whose operand copies are transformed one by one.
func (p *pstate) transformAExprBetween(a *nodes.A_Expr) (Expr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	args := a.Rexpr.(*nodes.List).Items
	x, b, c := a.Lexpr, args[0], args[1]
	cmp := func(op string, l, r nodes.Node) nodes.Node {
		return &nodes.A_Expr{Kind: nodes.AEXPR_OP, Name: &nodes.List{Items: []nodes.Node{&nodes.String{Str: op}}}, Lexpr: l, Rexpr: r, Loc: a.Loc, OpLoc: loc}
	}
	boolean := func(op nodes.BoolExprType, l, r nodes.Node) nodes.Node {
		return &nodes.BoolExpr{Boolop: op, Args: &nodes.List{Items: []nodes.Node{l, r}}, Loc: nodes.Loc{Start: loc, End: a.Loc.End}, OpLoc: loc}
	}
	var result nodes.Node
	switch a.Kind {
	case nodes.AEXPR_BETWEEN:
		result = boolean(nodes.AND_EXPR, cmp(">=", x, b), cmp("<=", x, c))
	case nodes.AEXPR_NOT_BETWEEN:
		result = boolean(nodes.OR_EXPR, cmp("<", x, b), cmp(">", x, c))
	case nodes.AEXPR_BETWEEN_SYM:
		result = boolean(nodes.OR_EXPR,
			boolean(nodes.AND_EXPR, cmp(">=", x, b), cmp("<=", x, c)),
			boolean(nodes.AND_EXPR, cmp(">=", x, c), cmp("<=", x, b)))
	case nodes.AEXPR_NOT_BETWEEN_SYM:
		result = boolean(nodes.AND_EXPR,
			boolean(nodes.OR_EXPR, cmp("<", x, b), cmp(">", x, c)),
			boolean(nodes.OR_EXPR, cmp("<", x, c), cmp(">", x, b)))
	}
	return p.transformExpr(result)
}

// transformCaseExpr is transformCaseExpr (parse_expr.c:1642).
func (p *pstate) transformCaseExpr(c *nodes.CaseExpr) (Expr, error) {
	last := p.lastSRF
	var arg Expr
	var placeholder *CaseTestExpr
	if c.Arg != nil {
		var err error
		if arg, err = p.transformExpr(c.Arg); err != nil {
			return nil, err
		}
		// An untyped literal test expression is forced to text: it cannot be done on the placeholder.
		if ExprType(arg) == pgoid.UNKNOWNOID {
			if arg, err = p.coerceToCommonType(arg, pgoid.TEXTOID, "CASE"); err != nil {
				return nil, err
			}
		}
		// Collations are assigned now to know what to mark the placeholder with.
		if err := p.assignExprCollations(arg); err != nil {
			return nil, err
		}
		placeholder = &CaseTestExpr{Type: ExprType(arg), TypMod: ExprTypMod(arg), Coll: ExprCollation(arg)}
	}
	newc := &CaseExpr{Arg: arg, Loc: c.Loc.Start}
	var results []Expr
	for _, it := range c.Args.Items {
		w := it.(*nodes.CaseWhen)
		var cond Expr
		var err error
		if placeholder != nil {
			// The shorthand form: placeholder = expr.
			var right Expr
			if right, err = p.transformExpr(w.Expr); err != nil {
				return nil, err
			}
			cond, err = p.makeOp(opName{name: "="}, placeholder, right, w.Loc.Start)
		} else {
			cond, err = p.transformExpr(w.Expr)
		}
		if err != nil {
			return nil, err
		}
		if cond, err = p.coerceToBoolean(cond, "CASE/WHEN"); err != nil {
			return nil, err
		}
		result, err := p.transformExpr(w.Result)
		if err != nil {
			return nil, err
		}
		newc.Whens = append(newc.Whens, &CaseWhen{Cond: cond, Result: result, Loc: w.Loc.Start})
		results = append(results, result)
	}
	var err error
	if c.Defresult == nil {
		newc.Default = &Const{Type: pgoid.UNKNOWNOID, TypMod: -1, IsNull: true, Loc: -1}
	} else if newc.Default, err = p.transformExpr(c.Defresult); err != nil {
		return nil, err
	}
	// The default result is the most significant for the common type.
	ptype, _, err := p.selectCommonType(append([]Expr{newc.Default}, results...), "CASE")
	if err != nil {
		return nil, err
	}
	newc.Type = ptype
	if newc.Default, err = p.coerceToCommonType(newc.Default, ptype, "CASE/ELSE"); err != nil {
		return nil, err
	}
	for _, w := range newc.Whens {
		if w.Result, err = p.coerceToCommonType(w.Result, ptype, "CASE/WHEN"); err != nil {
			return nil, err
		}
	}
	if p.lastSRF != last {
		return nil, p.srfNotAllowed("CASE")
	}
	return newc, nil
}

// commonArgs transforms the arguments of COALESCE, GREATEST or LEAST and coerces them to their
// common type, which it returns; name is the construct for the errors.
func (p *pstate) commonArgs(list *nodes.List, name string) ([]Expr, uint32, error) {
	args := make([]Expr, len(list.Items))
	for i, it := range list.Items {
		var err error
		if args[i], err = p.transformExpr(it); err != nil {
			return nil, 0, err
		}
	}
	typ, _, err := p.selectCommonType(args, name)
	if err != nil {
		return nil, 0, err
	}
	for i, a := range args {
		if args[i], err = p.coerceToCommonType(a, typ, name); err != nil {
			return nil, 0, err
		}
	}
	return args, typ, nil
}

// transformCoalesceExpr is transformCoalesceExpr (parse_expr.c:2226).
func (p *pstate) transformCoalesceExpr(c *nodes.CoalesceExpr) (Expr, error) {
	last := p.lastSRF
	args, typ, err := p.commonArgs(c.Args, "COALESCE")
	if err != nil {
		return nil, err
	}
	if p.lastSRF != last {
		return nil, p.srfNotAllowed("COALESCE")
	}
	return &CoalesceExpr{Type: typ, Args: args, Loc: c.Loc.Start}, nil
}

// transformMinMaxExpr is transformMinMaxExpr (parse_expr.c:2275).
func (p *pstate) transformMinMaxExpr(m *nodes.MinMaxExpr) (Expr, error) {
	op, name := IsGreatest, "GREATEST"
	if m.Op == nodes.IS_LEAST {
		op, name = IsLeast, "LEAST"
	}
	args, typ, err := p.commonArgs(m.Args, name)
	if err != nil {
		return nil, err
	}
	return &MinMaxExpr{Type: typ, Op: op, Args: args, Loc: m.Loc.Start}, nil
}

// transformSQLValueFunction is transformSQLValueFunction (parse_expr.c:2314).
func (p *pstate) transformSQLValueFunction(svf *nodes.SQLValueFunction) (Expr, error) {
	loc := svf.Loc.Start
	var typ uint32
	switch svf.Op {
	case nodes.SVFOP_CURRENT_DATE:
		typ = pgoid.DATEOID
	case nodes.SVFOP_CURRENT_TIME:
		typ = pgoid.TIMETZOID
	case nodes.SVFOP_CURRENT_TIME_N:
		typmod, err := p.anytimeTypmodCheck(true, svf.Typmod, -1)
		if err != nil {
			return nil, err
		}
		return &SQLValueFunction{Op: SVFOp(svf.Op), Type: pgoid.TIMETZOID, TypMod: typmod, Loc: loc}, nil
	case nodes.SVFOP_CURRENT_TIMESTAMP:
		typ = pgoid.TIMESTAMPTZOID
	case nodes.SVFOP_CURRENT_TIMESTAMP_N:
		typmod, err := p.anytimestampTypmodCheck(true, svf.Typmod, -1)
		if err != nil {
			return nil, err
		}
		return &SQLValueFunction{Op: SVFOp(svf.Op), Type: pgoid.TIMESTAMPTZOID, TypMod: typmod, Loc: loc}, nil
	case nodes.SVFOP_LOCALTIMESTAMP_N:
		typmod, err := p.anytimestampTypmodCheck(false, svf.Typmod, -1)
		if err != nil {
			return nil, err
		}
		return &SQLValueFunction{Op: SVFOp(svf.Op), Type: pgoid.TIMESTAMPOID, TypMod: typmod, Loc: loc}, nil
	case nodes.SVFOP_LOCALTIME:
		typ = pgoid.TIMEOID
	case nodes.SVFOP_LOCALTIME_N:
		typmod, err := p.anytimeTypmodCheck(false, svf.Typmod, -1)
		if err != nil {
			return nil, err
		}
		return &SQLValueFunction{Op: SVFOp(svf.Op), Type: pgoid.TIMEOID, TypMod: typmod, Loc: loc}, nil
	case nodes.SVFOP_LOCALTIMESTAMP:
		typ = pgoid.TIMESTAMPOID
	case nodes.SVFOP_CURRENT_ROLE, nodes.SVFOP_CURRENT_USER, nodes.SVFOP_USER, nodes.SVFOP_SESSION_USER,
		nodes.SVFOP_CURRENT_CATALOG, nodes.SVFOP_CURRENT_SCHEMA:
		typ = pgoid.NAMEOID
	}
	return &SQLValueFunction{Op: SVFOp(svf.Op), Type: typ, TypMod: -1, Loc: loc}, nil
}

// transformNullTest is the NullTest case of transformExprRecurse (parse_expr.c:286): the argument
// can be of any type, so it is not coerced.
func (p *pstate) transformNullTest(n *nodes.NullTest) (Expr, error) {
	arg, err := p.transformExpr(n.Arg)
	if err != nil {
		return nil, err
	}
	row, err := p.isRowType(ExprType(arg))
	if err != nil {
		return nil, err
	}
	test := IsNull
	if n.Nulltesttype == nodes.IS_NOT_NULL {
		test = IsNotNull
	}
	return &NullTest{Arg: arg, Test: test, ArgIsRow: row, Loc: opLoc(n.OpLoc, n.Loc)}, nil
}

// isRowType is type_is_rowtype (lsyscache.c:2957).
func (p *pstate) isRowType(oid uint32) (bool, error) {
	if oid == pgoid.RECORDOID {
		return true, nil
	}
	return p.isComplex(oid)
}

// transformBooleanTest is transformBooleanTest (parse_expr.c:2540).
func (p *pstate) transformBooleanTest(b *nodes.BooleanTest) (Expr, error) {
	var test BoolTestType
	var clause string
	switch b.Booltesttype {
	case nodes.IS_TRUE:
		test, clause = IsTrue, "IS TRUE"
	case nodes.IS_NOT_TRUE:
		test, clause = IsNotTrue, "IS NOT TRUE"
	case nodes.IS_FALSE:
		test, clause = IsFalse, "IS FALSE"
	case nodes.IS_NOT_FALSE:
		test, clause = IsNotFalse, "IS NOT FALSE"
	case nodes.IS_UNKNOWN:
		test, clause = IsUnknown, "IS UNKNOWN"
	case nodes.IS_NOT_UNKNOWN:
		test, clause = IsNotUnknown, "IS NOT UNKNOWN"
	default:
		return nil, pgerr.New(pgerr.InternalError, "unrecognized booltesttype: %d", int(b.Booltesttype))
	}
	arg, err := p.transformExpr(b.Arg)
	if err != nil {
		return nil, err
	}
	if arg, err = p.coerceToBoolean(arg, clause); err != nil {
		return nil, err
	}
	return &BooleanTest{Arg: arg, Test: test, Loc: opLoc(b.OpLoc, b.Loc)}, nil
}

// transformCollateClause is transformCollateClause (parse_expr.c:2798) with LookupCollation
// (parse_type.c:515). An argument of unknown type is let through: coerceType takes care of it,
// and the CollateExpr has the type of its argument.
func (p *pstate) transformCollateClause(c *nodes.CollateClause) (Expr, error) {
	loc := opLoc(c.OpLoc, c.Loc)
	arg, err := p.transformExpr(c.Arg)
	if err != nil {
		return nil, err
	}
	argtype := ExprType(arg)
	collatable, err := p.isCollatable(argtype)
	if err != nil {
		return nil, err
	}
	if !collatable && argtype != pgoid.UNKNOWNOID {
		name, err := p.typeName(argtype)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, loc, "collations are not supported by type %s", name)
	}
	coll, err := p.lookupCollation(c.Collname, loc)
	if err != nil {
		return nil, err
	}
	return &CollateExpr{Arg: arg, CollOID: coll, Loc: loc}, nil
}

// lookupCollation is LookupCollation and get_collation_oid (namespace.c:3974) for a database whose
// encoding is UTF8.
func (p *pstate) lookupCollation(names *nodes.List, loc int) (uint32, error) {
	n, err := p.qualifiedName(names, loc, "a collation")
	if err != nil {
		return 0, err
	}
	oid, err := p.Cat.CollationID(p.ctx, p.Path, n.schema, n.name)
	if err != nil {
		return 0, p.atLoc(err, loc)
	}
	if oid == 0 {
		return 0, p.errAt(pgerr.UndefinedObject, loc, "collation \"%s\" for encoding \"%s\" does not exist", n, "UTF8")
	}
	return oid, nil
}

// transformMergeSupportFunc is transformMergeSupportFunc (parse_expr.c:1388): MERGE_ACTION() stands in the RETURNING
// list of a MERGE, or in a sub-SELECT inside it, and gives text.
func (p *pstate) transformMergeSupportFunc(f *nodes.MergeSupportFunc) (Expr, error) {
	ps := p
	for ps != nil && ps.kind != ExprKindMergeReturning {
		ps = ps.parent
	}
	if ps == nil {
		return nil, p.errAt(pgerr.SyntaxError, f.Loc.Start, "MERGE_ACTION() can only be used in the RETURNING list of a MERGE command")
	}
	return &MergeSupportFunc{Type: pgoid.TEXTOID, Loc: f.Loc.Start}, nil
}
