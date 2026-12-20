package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// opName is a possibly qualified operator or function name.
type opName struct {
	schema, name string
}

// String is NameListToString: the name as op_signature_string shows it.
func (n opName) String() string {
	if n.schema == "" {
		return n.name
	}
	return n.schema + "." + n.name
}

// qualifiedName is DeconstructQualifiedName of the name list of an operator or a function; what
// says which, for the errors.
func (p *pstate) qualifiedName(names *nodes.List, loc int, what string) (opName, error) {
	if names == nil {
		return opName{}, pgerr.New(pgerr.InternalError, "%s name list is empty", what)
	}
	s := make([]string, len(names.Items))
	for i, n := range names.Items {
		str, ok := n.(*nodes.String)
		if !ok {
			return opName{}, pgerr.New(pgerr.InternalError, "%s name is not a string: %T", what, n)
		}
		s[i] = str.Str
	}
	switch len(s) {
	case 1:
		return opName{name: s[0]}, nil
	case 2:
		return opName{schema: s[0], name: s[1]}, nil
	}
	return opName{}, p.unsupported(loc, "%s name with a catalog", what)
}

// operatorsNamed returns the operators of the name that are on the search path, or in the schema
// the name gives, ordered by path position. A schema that does not exist is 3F000 at loc, as in
// make_oper_cache_key.
func (p *pstate) operatorsNamed(n opName, loc int) ([]*catalog.Operator, error) {
	ops, err := p.Cat.OperCandidates(p.ctx, p.Path, n.schema, n.name)
	if err != nil {
		return nil, p.atLoc(err, loc)
	}
	return ops, nil
}

// operatorsOfKind is OpernameGetCandidates: the operators of the kind, as candidates. A candidate
// with the argument types of an earlier one is dropped, so that the earlier schema of the path
// wins. A prefix operator's candidate has its right type alone.
func operatorsOfKind(ops []*catalog.Operator, kind byte) []*candidate {
	var out []*candidate
	for i, o := range ops {
		if o.Kind != kind {
			continue
		}
		if slices.ContainsFunc(ops[:i], func(e *catalog.Operator) bool { return e.Kind == kind && e.Left == o.Left && e.Right == o.Right }) {
			continue
		}
		args := []uint32{o.Left, o.Right}
		if kind == 'l' {
			args = args[1:]
		}
		out = append(out, &candidate{oid: o.OID, args: args})
	}
	return out
}

// operatorExact is OpernameGetOprid: the first operator on the path with exactly these argument
// types, or nil.
func operatorExact(ops []*catalog.Operator, left, right uint32) *catalog.Operator {
	for _, o := range ops {
		if o.Left == left && o.Right == right {
			return o
		}
	}
	return nil
}

// binaryOperExact is binary_oper_exact (parse_oper.c:262): the operator whose argument types are
// exactly these, taking an unknown literal to have the type of the other operand, which may be a
// domain, whose base type is tried too.
func (p *pstate) binaryOperExact(ops []*catalog.Operator, arg1, arg2 uint32) (*catalog.Operator, error) {
	wasUnknown := false
	if arg1 == pgoid.UNKNOWNOID && arg2 != 0 {
		arg1, wasUnknown = arg2, true
	} else if arg2 == pgoid.UNKNOWNOID && arg1 != 0 {
		arg2, wasUnknown = arg1, true
	}
	if o := operatorExact(ops, arg1, arg2); o != nil {
		return o, nil
	}
	if wasUnknown {
		// arg1 and arg2 are the same here
		base, err := p.getBaseType(arg1)
		if err != nil {
			return nil, err
		}
		if base != arg1 {
			return operatorExact(ops, base, base), nil
		}
	}
	return nil, nil
}

// operSelectCandidate is oper_select_candidate (parse_oper.c:312): the operator among the
// candidates, or nil. multiple is true when there were several and none was chosen.
func (p *pstate) operSelectCandidate(inputs []uint32, cands []*candidate) (op *catalog.Operator, multiple bool, err error) {
	cands, err = p.funcMatchArgtypes(inputs, cands)
	if err != nil || len(cands) == 0 {
		return nil, false, err
	}
	c := cands[0]
	if len(cands) > 1 {
		if c, err = p.funcSelectCandidate(inputs, cands); err != nil {
			return nil, false, err
		}
		if c == nil {
			return nil, true, nil
		}
	}
	op, err = p.Cat.Operator(p.ctx, c.oid)
	return op, false, err
}

// oper is oper (parse_oper.c:370): the binary operator for the name and operand types, or the
// error that op_error gives.
func (p *pstate) oper(n opName, ltype, rtype uint32, loc int) (*catalog.Operator, error) {
	ops, err := p.operatorsNamed(n, loc)
	if err != nil {
		return nil, err
	}
	op, err := p.binaryOperExact(ops, ltype, rtype)
	if err != nil {
		return nil, err
	}
	multiple := false
	if op == nil {
		if clist := operatorsOfKind(ops, 'b'); len(clist) > 0 {
			if rtype == 0 {
				rtype = ltype
			} else if ltype == 0 {
				ltype = rtype
			}
			if op, multiple, err = p.operSelectCandidate([]uint32{ltype, rtype}, clist); err != nil {
				return nil, err
			}
		}
	}
	if op == nil {
		return nil, p.opError(n, ltype, rtype, multiple, loc)
	}
	return op, nil
}

// leftOper is left_oper (parse_oper.c:518): the prefix operator for the name and operand type.
// Only an exact match on the given type is tried before the candidates.
func (p *pstate) leftOper(n opName, arg uint32, loc int) (*catalog.Operator, error) {
	ops, err := p.operatorsNamed(n, loc)
	if err != nil {
		return nil, err
	}
	op := operatorExact(ops, 0, arg)
	multiple := false
	if op == nil {
		// Even one candidate must be matched, or an operator of another type could be returned.
		if clist := operatorsOfKind(ops, 'l'); len(clist) > 0 {
			if op, multiple, err = p.operSelectCandidate([]uint32{arg}, clist); err != nil {
				return nil, err
			}
		}
	}
	if op == nil {
		return nil, p.opError(n, 0, arg, multiple, loc)
	}
	return op, nil
}

// opError is op_error (parse_oper.c:622): the error for an operator that cannot be resolved.
func (p *pstate) opError(n opName, arg1, arg2 uint32, multiple bool, loc int) error {
	sig, err := p.opSignature(p.ctx, n.String(), arg1, arg2)
	if err != nil {
		return err
	}
	var e *pgerr.Error
	switch {
	case multiple:
		e = p.errAt(pgerr.AmbiguousFunction, loc, "operator is not unique: %s", sig)
		e.Hint = "Could not choose a best candidate operator. You might need to add explicit type casts."
	case arg1 == 0 || arg2 == 0:
		e = p.errAt(pgerr.UndefinedFunction, loc, "operator does not exist: %s", sig)
		e.Hint = "No operator matches the given name and argument type. You might need to add an explicit type cast."
	default:
		e = p.errAt(pgerr.UndefinedFunction, loc, "operator does not exist: %s", sig)
		e.Hint = "No operator matches the given name and argument types. You might need to add explicit type casts."
	}
	return e
}

// shellError is the 42883 for an operator without a function.
func (p *pstate) shellError(n opName, op *catalog.Operator, loc int) error {
	sig, err := p.opSignature(p.ctx, n.String(), op.Left, op.Right)
	if err != nil {
		return err
	}
	return p.errAt(pgerr.UndefinedFunction, loc, "operator is only a shell: %s", sig)
}

// opProc is the pg_proc row of an operator's function.
func (p *pstate) opProc(op *catalog.Operator) (*catalog.Proc, error) {
	proc, err := p.Cat.Proc(p.ctx, op.Code)
	if err != nil {
		return nil, err
	}
	if proc == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", op.Code)
	}
	return proc, nil
}

// makeOp is make_op (parse_oper.c:660): ltree is nil for a prefix operator.
func (p *pstate) makeOp(n opName, ltree, rtree Expr, loc int) (Expr, error) {
	var op *catalog.Operator
	var err error
	var args []Expr
	var actual, declared []uint32
	rtype := ExprType(rtree)
	if ltree == nil {
		if op, err = p.leftOper(n, rtype, loc); err != nil {
			return nil, err
		}
		args, actual, declared = []Expr{rtree}, []uint32{rtype}, []uint32{op.Right}
	} else {
		ltype := ExprType(ltree)
		if op, err = p.oper(n, ltype, rtype, loc); err != nil {
			return nil, err
		}
		args, actual, declared = []Expr{ltree, rtree}, []uint32{ltype, rtype}, []uint32{op.Left, op.Right}
	}
	if op.Code == 0 {
		return nil, p.shellError(n, op, loc)
	}
	// Polymorphic argument and result types: declared now holds the types to coerce to.
	rettype, err := p.enforceGenericTypeConsistency(actual, declared, op.Result)
	if err != nil {
		return nil, err
	}
	if err := p.rejectInternal(declared, rettype, loc); err != nil {
		return nil, err
	}
	if err := p.makeFnArguments(args, actual, declared); err != nil {
		return nil, err
	}
	proc, err := p.opProc(op)
	if err != nil {
		return nil, err
	}
	if proc.RetSet {
		return nil, p.unsupported(loc, "a set-returning operator")
	}
	return &OpExpr{OpNo: op.OID, OpFuncID: op.Code, ResultType: rettype, Args: args, Vol: proc.Volatile, Loc: loc}, nil
}

// rejectInternal gives 0A000 for a function or operator that takes or returns internal, which SQL
// cannot call. The message says "function" for an operator too.
func (p *pstate) rejectInternal(declared []uint32, rettype uint32, loc int) error {
	for _, t := range declared {
		if t == pgoid.INTERNALOID {
			return p.errAt(pgerr.FeatureNotSupported, loc, "functions accepting type \"%s\" cannot be called explicitly", "internal")
		}
	}
	if rettype == pgoid.INTERNALOID {
		return p.errAt(pgerr.FeatureNotSupported, loc, "functions returning type \"%s\" cannot be called explicitly", "internal")
	}
	return nil
}

// makeScalarArrayOp is make_scalar_array_op (parse_oper.c:792): the expression for
// "scalar op ANY/ALL (array)", with useOr true for ANY.
func (p *pstate) makeScalarArrayOp(n opName, useOr bool, ltree, rtree Expr, loc int) (Expr, error) {
	ltype, atype := ExprType(ltree), ExprType(rtree)
	// The right operand of the operator is the element type of the array, unless we have just an
	// untyped literal there.
	rtype := uint32(pgoid.UNKNOWNOID)
	if atype != pgoid.UNKNOWNOID {
		base, err := p.getBaseType(atype)
		if err != nil {
			return nil, err
		}
		if rtype, err = p.elementType(base); err != nil {
			return nil, err
		}
		if rtype == 0 {
			return nil, p.errAt(pgerr.WrongObjectType, loc, "op ANY/ALL (array) requires array on right side")
		}
	}
	op, err := p.oper(n, ltype, rtype, loc)
	if err != nil {
		return nil, err
	}
	if op.Code == 0 {
		return nil, p.shellError(n, op, loc)
	}
	args := []Expr{ltree, rtree}
	actual := []uint32{ltype, rtype}
	declared := []uint32{op.Left, op.Right}
	rettype, err := p.enforceGenericTypeConsistency(actual, declared, op.Result)
	if err != nil {
		return nil, err
	}
	if rettype != pgoid.BOOLOID {
		return nil, p.errAt(pgerr.WrongObjectType, loc, "op ANY/ALL (array) requires operator to yield boolean")
	}
	proc, err := p.opProc(op)
	if err != nil {
		return nil, err
	}
	if proc.RetSet {
		return nil, p.errAt(pgerr.WrongObjectType, loc, "op ANY/ALL (array) requires operator not to return a set")
	}
	// Back to the array type on the right, which gets any cast needed. A polymorphic declared type
	// may or may not have been replaced by a real one.
	resArray := atype
	if !isPolymorphic(declared[1]) {
		if resArray, err = p.arrayType(declared[1]); err != nil {
			return nil, err
		}
		if resArray == 0 {
			name, err := p.typeName(declared[1])
			if err != nil {
				return nil, err
			}
			return nil, p.errAt(pgerr.UndefinedObject, loc, "could not find array type for data type %s", name)
		}
	}
	actual[1], declared[1] = atype, resArray
	if err := p.makeFnArguments(args, actual, declared); err != nil {
		return nil, err
	}
	return &ScalarArrayOpExpr{OpNo: op.OID, OpFuncID: op.Code, UseOr: useOr, Args: args, Vol: proc.Volatile, Loc: loc}, nil
}

// transformAExprOp is transformAExprOp (parse_expr.c): an ordinary scalar operator, a comparison of rows, or a
// ROWCOMPARE sublink.
func (p *pstate) transformAExprOp(a *nodes.A_Expr) (Expr, error) {
	loc := opLoc(a.OpLoc, a.Loc)
	n, err := p.qualifiedName(a.Name, loc, "an operator")
	if err != nil {
		return nil, err
	}
	if lrow, ok := a.Lexpr.(*nodes.RowExpr); ok {
		if rrow, ok := a.Rexpr.(*nodes.RowExpr); ok {
			return p.transformRowComparison(a, n, lrow, rrow)
		}
		// ROW() op (SELECT ...) is a ROWCOMPARE sublink.
		if sl, ok := a.Rexpr.(*nodes.SubLink); ok && nodes.SubLinkType(sl.SubLinkType) == nodes.EXPR_SUBLINK {
			s := *sl
			s.SubLinkType, s.Testexpr, s.OperName, s.Loc.Start = int(nodes.ROWCOMPARE_SUBLINK), lrow, a.Name, loc
			return p.transformSubLink(&s)
		}
	}
	var left Expr
	if a.Lexpr != nil {
		if left, err = p.transformExpr(a.Lexpr); err != nil {
			return nil, err
		}
	}
	right, err := p.transformExpr(a.Rexpr)
	if err != nil {
		return nil, err
	}
	// ROW() op ROW() is handled specially.
	if _, ok := a.Lexpr.(*nodes.RowExpr); ok {
		if _, ok := a.Rexpr.(*nodes.RowExpr); ok {
			return p.makeRowComparison(n, left.(*RowExpr), right.(*RowExpr), loc)
		}
	}
	return p.makeOp(n, left, right, loc)
}

// opLoc is the location of an operator token, or of the node, whose start is that of a prefix
// operator, when there is none.
func opLoc(op int, loc nodes.Loc) int {
	if op >= 0 {
		return op
	}
	return loc.Start
}
