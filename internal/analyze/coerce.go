package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// coercionContext is CoercionContext: what kind of cast is allowed, in increasing strength.
type coercionContext uint8

const (
	coerceImplicit coercionContext = iota
	coerceAssignment
	coerceExplicit
)

// coercionPath is CoercionPathType.
type coercionPath uint8

const (
	pathNone coercionPath = iota
	pathFunc
	pathRelabel
	pathViaIO
	pathArray
)

// findCoercionPathway is find_coercion_pathway (parse_coerce.c:3156): how a value of type source
// becomes a target, and for pathFunc the OID of the function.
func (p *pstate) findCoercionPathway(target, source uint32, cctx coercionContext) (coercionPath, uint32, error) {
	var err error
	// Perhaps the types are domains; if so, look at their base types.
	if source != 0 {
		if source, err = p.getBaseType(source); err != nil {
			return pathNone, 0, err
		}
	}
	if target != 0 {
		if target, err = p.getBaseType(target); err != nil {
			return pathNone, 0, err
		}
	}
	if source == target {
		return pathRelabel, 0, nil
	}
	if source == pgoid.INTERNALOID || target == pgoid.INTERNALOID {
		return pathNone, 0, nil
	}
	cast, err := p.Cat.Cast(p.ctx, source, target)
	if err != nil {
		return pathNone, 0, err
	}
	if cast != nil {
		var castctx coercionContext
		switch cast.Context {
		case 'i':
			castctx = coerceImplicit
		case 'a':
			castctx = coerceAssignment
		case 'e':
			castctx = coerceExplicit
		default:
			return pathNone, 0, pgerr.New(pgerr.InternalError, "unrecognized castcontext: %d", cast.Context)
		}
		if cctx < castctx {
			return pathNone, 0, nil
		}
		switch cast.Method {
		case 'f':
			return pathFunc, cast.Func, nil
		case 'i':
			return pathViaIO, 0, nil
		case 'b':
			return pathRelabel, 0, nil
		}
		return pathNone, 0, pgerr.New(pgerr.InternalError, "unrecognized castmethod: %d", cast.Method)
	}
	// No pg_cast entry: a pair of array types whose element types have a pathway. oidvector and
	// int2vector are not real arrays for this purpose.
	if target != pgoid.OIDVECTOROID && target != pgoid.INT2VECTOROID {
		te, err := p.elementType(target)
		if err != nil {
			return pathNone, 0, err
		}
		se, err := p.elementType(source)
		if err != nil {
			return pathNone, 0, err
		}
		if te != 0 && se != 0 {
			ep, _, err := p.findCoercionPathway(te, se, cctx)
			if err != nil {
				return pathNone, 0, err
			}
			if ep != pathNone {
				return pathArray, 0, nil
			}
		}
	}
	// Still none: an I/O conversion to a string type (assignment) or from one (explicit).
	if cctx >= coerceAssignment {
		if cat, _, err := p.typeCategory(target); err != nil || cat == 'S' {
			return pathViaIO, 0, err
		}
	}
	if cctx >= coerceExplicit {
		if cat, _, err := p.typeCategory(source); err != nil || cat == 'S' {
			return pathViaIO, 0, err
		}
	}
	return pathNone, 0, nil
}

// isPolymorphic is IsPolymorphicType.
func isPolymorphic(oid uint32) bool {
	switch oid {
	case pgoid.ANYELEMENTOID, pgoid.ANYARRAYOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID, pgoid.ANYRANGEOID,
		pgoid.ANYMULTIRANGEOID, pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLEARRAYOID, pgoid.ANYCOMPATIBLENONARRAYOID,
		pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		return true
	}
	return false
}

// canCoerce is can_coerce_type (parse_coerce.c:556). It leaves out typeInheritsFrom and
// typeIsOfTypedTable, which need table inheritance and typed tables.
func (p *pstate) canCoerce(inputs, targets []uint32, cctx coercionContext) (bool, error) {
	haveGenerics := false
	for i, in := range inputs {
		target := targets[i]
		if in == target {
			continue
		}
		if in == pgoid.INTERNALOID || target == pgoid.INTERNALOID {
			return false, nil
		}
		if target == pgoid.ANYOID {
			continue
		}
		if isPolymorphic(target) {
			haveGenerics = true
			continue
		}
		if in == pgoid.UNKNOWNOID {
			continue
		}
		path, _, err := p.findCoercionPathway(target, in, cctx)
		if err != nil {
			return false, err
		}
		if path != pathNone {
			continue
		}
		// RECORD to a composite type, a composite type to RECORD, a composite array to record[].
		if in == pgoid.RECORDOID {
			if c, err := p.isComplex(target); err != nil || c {
				if err != nil {
					return false, err
				}
				continue
			}
		}
		if target == pgoid.RECORDOID {
			if c, err := p.isComplex(in); err != nil || c {
				if err != nil {
					return false, err
				}
				continue
			}
		}
		if target == pgoid.RECORDARRAYOID {
			elem, err := p.elementType(in)
			if err != nil {
				return false, err
			}
			if elem != 0 {
				if c, err := p.isComplex(elem); err != nil || c {
					if err != nil {
						return false, err
					}
					continue
				}
			}
		}
		return false, nil
	}
	if haveGenerics {
		return p.checkGenericTypeConsistency(inputs, targets)
	}
	return true, nil
}

// coerceToTargetType is coerce_to_target_type (parse_coerce.c:78): the expression coerced to the
// target type and typmod, or nil and no error when the context does not allow the coercion.
func (p *pstate) coerceToTargetType(e Expr, exprType, target uint32, typmod int32, cctx coercionContext, cformat CoercionForm, loc int) (Expr, error) {
	ok, err := p.canCoerce([]uint32{exprType}, []uint32{target}, cctx)
	if err != nil || !ok {
		return nil, err
	}
	// A CollateExpr at the top is taken off, the coercion done, and a new one put back.
	orig := e
	for {
		c, isColl := e.(*CollateExpr)
		if !isColl {
			break
		}
		e = c.Arg
	}
	result, err := p.coerceType(e, exprType, target, typmod, cctx, cformat, loc)
	if err != nil {
		return nil, err
	}
	// A length coercion after a type coercion shows only the outer node.
	_, isConst := result.(*Const)
	result, err = p.coerceTypeTypmod(result, target, typmod, cctx, cformat, loc, result != e && !isConst)
	if err != nil {
		return nil, err
	}
	if e != orig {
		coll, err := p.isCollatable(target)
		if err != nil {
			return nil, err
		}
		if coll {
			c := orig.(*CollateExpr)
			result = &CollateExpr{Arg: result, CollOID: c.CollOID, Loc: c.Loc}
		}
	}
	return result, nil
}

// baseTypeAndTypmod is getBaseTypeAndTypmod (lsyscache.c:2740): the base type of a domain, with the typmod of the bottom domain of
// the stack in place of typmod; any other type and its typmod as given.
func (p *pstate) baseTypeAndTypmod(oid uint32, typmod int32) (uint32, int32, error) {
	for {
		t, err := p.typeRow(oid)
		if err != nil {
			return 0, 0, err
		}
		if t.Typtype != 'd' {
			return oid, typmod, nil
		}
		oid, typmod = t.BaseType, t.TypMod
	}
}

// coerceToDomain is coerce_to_domain (parse_coerce.c:665): arg, already of the base type baseType, gets the typmod coercion that the
// domain applies, and a CoerceToDomain that checks the constraints. A target that is not a domain gives arg itself.
func (p *pstate) coerceToDomain(arg Expr, baseType uint32, baseTypmod int32, typ uint32, cctx coercionContext, cformat CoercionForm, loc int, hide bool) (Expr, error) {
	if baseType == typ {
		return arg, nil
	}
	if hide {
		if err := hideCoercionNode(arg); err != nil {
			return nil, err
		}
	}
	arg, err := p.coerceTypeTypmod(arg, baseType, baseTypmod, cctx, CoerceImplicitCast, loc, false)
	if err != nil {
		return nil, err
	}
	return &CoerceToDomain{Arg: arg, ResultType: typ, ResultTypMod: -1, Format: cformat, Loc: loc}, nil
}

// coerceType is coerce_type (parse_coerce.c:157). The caller has checked with canCoerce that the
// coercion exists. Domains, array coercion and RECORD are not ported.
func (p *pstate) coerceType(node Expr, input, target uint32, typmod int32, cctx coercionContext, cformat CoercionForm, loc int) (Expr, error) {
	if target == input || node == nil {
		return node, nil
	}
	switch target {
	case pgoid.ANYOID, pgoid.ANYELEMENTOID, pgoid.ANYNONARRAYOID, pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLENONARRAYOID:
		return node, nil
	case pgoid.ANYARRAYOID, pgoid.ANYENUMOID, pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID, pgoid.ANYCOMPATIBLEARRAYOID,
		pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		// The exposed type must be an actual array, enum or range; an unknown constant falls through.
		if input != pgoid.UNKNOWNOID {
			base, err := p.getBaseType(input)
			if err != nil {
				return nil, err
			}
			if base != input {
				return &RelabelType{Arg: node, ResultType: base, ResultTypMod: -1, Format: cformat, Loc: loc}, nil
			}
			return node, nil
		}
	}
	if con, ok := node.(*Const); ok && input == pgoid.UNKNOWNOID {
		return p.coerceUnknownConst(con, target, typmod, cctx, cformat, loc)
	}
	if param, ok := node.(*Param); ok && p.VarParams && param.Kind == paramExtern && param.Type == pgoid.UNKNOWNOID {
		return p.coerceParam(param, target, loc)
	}
	if coll, ok := node.(*CollateExpr); ok {
		// The coercion goes under the COLLATE, which is dropped if the target is not collatable.
		result, err := p.coerceType(coll.Arg, input, target, typmod, cctx, cformat, loc)
		if err != nil {
			return nil, err
		}
		collatable, err := p.isCollatable(target)
		if err != nil {
			return nil, err
		}
		if collatable {
			result = &CollateExpr{Arg: result, CollOID: coll.CollOID, Loc: coll.Loc}
		}
		return result, nil
	}
	path, funcID, err := p.findCoercionPathway(target, input, cctx)
	if err != nil {
		return nil, err
	}
	if path != pathNone {
		base, baseTypmod, err := p.baseTypeAndTypmod(target, typmod)
		if err != nil {
			return nil, err
		}
		if path != pathRelabel {
			// A conversion to a domain yields the base type, with the typmod of the domain.
			result, err := p.buildCoercionExpression(node, path, funcID, base, baseTypmod, cctx, cformat, loc)
			if err != nil {
				return nil, err
			}
			return p.coerceToDomain(result, base, baseTypmod, target, cctx, cformat, loc, true)
		}
		// No conversion, but the domain may restrict the value; a domain needs no RelabelType.
		result, err := p.coerceToDomain(node, base, baseTypmod, target, cctx, cformat, loc, false)
		if err != nil {
			return nil, err
		}
		if result == node {
			return &RelabelType{Arg: node, ResultType: target, ResultTypMod: -1, Format: cformat, Loc: loc}, nil
		}
		return result, nil
	}
	if input == pgoid.RECORDOID {
		if c, err := p.isComplex(target); err != nil || c {
			if err != nil {
				return nil, err
			}
			return p.coerceRecordToComplex(node, target, cctx, cformat, loc)
		}
	}
	if target == pgoid.RECORDOID {
		if c, err := p.isComplex(input); err != nil || c {
			return node, err
		}
	}
	if target == pgoid.RECORDARRAYOID {
		if elem, err := p.elementType(input); err != nil {
			return nil, err
		} else if elem != 0 {
			if c, err := p.isComplex(elem); err != nil || c {
				return node, err
			}
		}
	}
	in, err := p.typeName(input)
	if err != nil {
		return nil, err
	}
	out, err := p.typeName(target)
	if err != nil {
		return nil, err
	}
	return nil, pgerr.New(pgerr.InternalError, "failed to find conversion function from %s to %s", in, out)
}

// coerceUnknownConst is the unknown-Const branch of coerce_type: the target type's input function
// applied to the literal; for a domain, that of its base type, and the constraints of the domain are checked by the CoerceToDomain
// on top. Only the input function of interval is given the typmod (parse_coerce.c:268-282).
func (p *pstate) coerceUnknownConst(con *Const, domain uint32, typmod int32, cctx coercionContext, cformat CoercionForm, loc int) (Expr, error) {
	target, typmod, err := p.baseTypeAndTypmod(domain, typmod)
	if err != nil {
		return nil, err
	}
	newcon, err := p.baseConst(con, target, typmod)
	if err != nil {
		return nil, err
	}
	return p.coerceToDomain(newcon, target, typmod, domain, cctx, cformat, loc, false)
}

// baseConst applies the input function of the type target, with the typmod typmod for an interval, to the literal con.
func (p *pstate) baseConst(con *Const, target uint32, typmod int32) (*Const, error) {
	t, err := p.typeRow(target)
	if err != nil {
		return nil, err
	}
	inputTypmod := int32(-1)
	if target == pgoid.INTERVALOID {
		inputTypmod = typmod
	}
	newcon := &Const{Type: target, TypMod: inputTypmod, Coll: t.Collation, IsNull: con.IsNull, Loc: con.Loc}
	if con.IsNull {
		return newcon, nil
	}
	name, err := p.typeName(target)
	if err != nil {
		return nil, err
	}
	pt, ok, err := p.Cat.ValueCodec(p.ctx, target)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, p.unsupported(con.Loc, "type %s", name)
	}
	s, ok := con.Val.(string)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "unknown constant is not a string: %T", con.Val)
	}
	if newcon.Val, err = pt.In(s, inputTypmod, p.Env); err != nil {
		nl, isName := err.(*pgtypes.NameLookup)
		if !isName || !regNameSupported(nl.Type) {
			if isName {
				return nil, p.unsupported(con.Loc, "casting a name to %s", name)
			}
			return nil, p.atLoc(err, con.Loc)
		}
		oid, bad, err := p.regIn(nl.Type, nl.Text)
		if err == nil && bad != nil {
			err = bad
		}
		if err != nil {
			return nil, p.atLoc(err, con.Loc)
		}
		newcon.Val = int64(oid)
	}
	return newcon, nil
}

// coerceTypeTypmod is coerce_type_typmod (parse_coerce.c:755): the length coercion of a value that
// already has the target type. With hide set the node coerced before it shows as implicit.
func (p *pstate) coerceTypeTypmod(node Expr, target uint32, typmod int32, cctx coercionContext, cformat CoercionForm, loc int, hide bool) (Expr, error) {
	if typmod == ExprTypMod(node) {
		return node, nil
	}
	if hide {
		if err := hideCoercionNode(node); err != nil {
			return nil, err
		}
	}
	path, funcID := pathNone, uint32(0)
	if typmod >= 0 {
		var err error
		if path, funcID, err = p.findTypmodCoercionFunction(target); err != nil {
			return nil, err
		}
	}
	if path != pathNone {
		return p.buildCoercionExpression(node, path, funcID, target, typmod, cctx, cformat, loc)
	}
	return applyRelabelType(node, target, typmod, ExprCollation(node), cformat, loc), nil
}

// hideCoercionNode is hide_coercion_node: the node shows as an implicit cast.
func hideCoercionNode(node Expr) error {
	switch n := node.(type) {
	case *FuncExpr:
		n.Format = CoerceImplicitCast
	case *RelabelType:
		n.Format = CoerceImplicitCast
	case *CoerceViaIO:
		n.Format = CoerceImplicitCast
	case *ArrayCoerceExpr:
		n.Format = CoerceImplicitCast
	case *CoerceToDomain:
		n.Format = CoerceImplicitCast
	default:
		return pgerr.New(pgerr.InternalError, "unsupported node type: %T", node)
	}
	return nil
}

// findTypmodCoercionFunction is find_typmod_coercion_function: pathFunc with the function when the
// type has a cast from itself to itself, pathArray for an array of such a type, else pathNone.
func (p *pstate) findTypmodCoercionFunction(typeID uint32) (coercionPath, uint32, error) {
	result := pathFunc
	elem, err := p.elementType(typeID)
	if err != nil {
		return pathNone, 0, err
	}
	if elem != 0 {
		typeID, result = elem, pathArray
	}
	cast, err := p.Cat.Cast(p.ctx, typeID, typeID)
	if err != nil || cast == nil || cast.Func == 0 {
		return pathNone, 0, err
	}
	return result, cast.Func, nil
}

// buildCoercionExpression is build_coercion_expression (parse_coerce.c:841).
func (p *pstate) buildCoercionExpression(node Expr, path coercionPath, funcID, target uint32, typmod int32, cctx coercionContext, cformat CoercionForm, loc int) (Expr, error) {
	switch path {
	case pathFunc:
		proc, err := p.Cat.Proc(p.ctx, funcID)
		if err != nil {
			return nil, err
		}
		if proc == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", funcID)
		}
		args := []Expr{node}
		if proc.NArgs >= 2 {
			args = append(args, &Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(typmod), Loc: -1})
		}
		if proc.NArgs == 3 {
			isExplicit := int64(0)
			if cctx == coerceExplicit {
				isExplicit = 1
			}
			args = append(args, &Const{Type: pgoid.BOOLOID, TypMod: -1, Val: isExplicit, Loc: -1})
		}
		return &FuncExpr{FuncID: funcID, ResultType: target, Format: cformat, Args: args, Vol: proc.Volatile, Loc: loc}, nil
	case pathViaIO:
		vol, err := p.ioVolatility(ExprType(node), target)
		if err != nil {
			return nil, err
		}
		return &CoerceViaIO{Arg: node, ResultType: target, Format: cformat, Vol: vol, Loc: loc}, nil
	case pathArray:
		// An ArrayCoerceExpr: the conversion of one element, over a placeholder for it. The source
		// may be a domain over an array; the target is a plain array.
		src, err := p.getBaseType(ExprType(node))
		if err != nil {
			return nil, err
		}
		srcElem, err := p.elementType(src)
		if err != nil {
			return nil, err
		}
		dstElem, err := p.elementType(target)
		if err != nil {
			return nil, err
		}
		test := &CaseTestExpr{Type: srcElem, TypMod: ExprTypMod(node)}
		elem, err := p.coerceToTargetType(test, srcElem, dstElem, typmod, cctx, cformat, loc)
		if err != nil {
			return nil, err
		}
		if elem == nil {
			return nil, pgerr.New(pgerr.InternalError, "failed to coerce array element type as expected")
		}
		return &ArrayCoerceExpr{Arg: node, ElemExpr: elem, ResultType: target, ResultTypMod: ExprTypMod(elem), Format: cformat, Loc: loc}, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "unsupported pathtype %d in build_coercion_expression", path)
}

// ioVolatility is the worse volatility of the output function of src and the input function of dst.
func (p *pstate) ioVolatility(src, dst uint32) (byte, error) {
	vol := byte('i')
	for _, f := range [...]struct {
		oid uint32
		out bool
	}{{src, true}, {dst, false}} {
		t, err := p.typeRow(f.oid)
		if err != nil {
			return 0, err
		}
		fn := t.Input
		if f.out {
			fn = t.Output
		}
		proc, err := p.Cat.Proc(p.ctx, fn)
		if err != nil {
			return 0, err
		}
		if proc != nil {
			vol = worseVol(vol, proc.Volatile)
		}
	}
	return vol, nil
}

// worseVol returns the less constant of two volatilities: 'i' < 's' < 'v'.
func worseVol(a, b byte) byte {
	if a == 'v' || b == 'v' {
		return 'v'
	}
	if a == 's' || b == 's' {
		return 's'
	}
	return 'i'
}

// applyRelabelType is applyRelabelType of nodeFuncs.c, with overwrite_ok false: a RelabelType
// that exposes the type, typmod and collation, unless the node is a Const, which is copied with
// them changed. The Datum of a Const is changed too when the relabel is between int4, stored sign
// extended, and oid or a reg* type, stored unsigned (a cast between them does this at run time).
// The rewriter must do the same for a RelabelType that is not over a Const.
func applyRelabelType(arg Expr, rtype uint32, rtypmod int32, rcollid uint32, rformat CoercionForm, loc int) Expr {
	for {
		r, ok := arg.(*RelabelType)
		if !ok {
			break
		}
		arg = r.Arg
	}
	if con, ok := arg.(*Const); ok {
		c := *con
		if v, ok := c.Val.(int64); ok {
			switch {
			case c.Type == pgoid.INT4OID && isOIDType(rtype):
				c.Val = int64(uint32(v))
			case isOIDType(c.Type) && rtype == pgoid.INT4OID:
				c.Val = int64(int32(v))
			}
		}
		c.Type, c.TypMod, c.Coll = rtype, rtypmod, rcollid
		return &c
	}
	if ExprType(arg) == rtype && ExprTypMod(arg) == rtypmod && ExprCollation(arg) == rcollid {
		return arg
	}
	return &RelabelType{Arg: arg, ResultType: rtype, ResultTypMod: rtypmod, Coll: rcollid, Format: rformat, Loc: loc}
}

// isOIDType is true for oid and the reg* types, which store an unsigned 32-bit value.
func isOIDType(t uint32) bool {
	switch t {
	case pgoid.OIDOID, pgoid.REGPROCOID, pgoid.REGPROCEDUREOID, pgoid.REGOPEROID, pgoid.REGOPERATOROID,
		pgoid.REGCLASSOID, pgoid.REGTYPEOID, pgoid.REGNAMESPACEOID, pgoid.REGROLEOID,
		pgoid.REGCOLLATIONOID, pgoid.REGCONFIGOID, pgoid.REGDICTIONARYOID:
		return true
	}
	return false
}

// selectCommonType is select_common_type (parse_coerce.c:1345): the type that the expressions
// are to be coerced to, and the expression it came from. A pair of categories that do not match
// gives 42804, naming context, or 0 with no error when context is empty. Not every expression is
// necessarily coercible to the result: see verifyCommonType.
func (p *pstate) selectCommonType(exprs []Expr, context string) (uint32, Expr, error) {
	pexpr := exprs[0]
	ptype := ExprType(pexpr)
	i := 1
	// All types valid and the same: that type, domains included.
	if ptype != pgoid.UNKNOWNOID {
		for i < len(exprs) && ExprType(exprs[i]) == ptype {
			i++
		}
		if i == len(exprs) {
			return ptype, pexpr, nil
		}
	}
	ptype, err := p.getBaseType(ptype)
	if err != nil {
		return 0, nil, err
	}
	pcategory, pispreferred, err := p.typeCategory(ptype)
	if err != nil {
		return 0, nil, err
	}
	for ; i < len(exprs); i++ {
		nexpr := exprs[i]
		ntype, err := p.getBaseType(ExprType(nexpr))
		if err != nil {
			return 0, nil, err
		}
		if ntype == pgoid.UNKNOWNOID || ntype == ptype {
			continue
		}
		ncategory, npreferred, err := p.typeCategory(ntype)
		if err != nil {
			return 0, nil, err
		}
		switch {
		case ptype == pgoid.UNKNOWNOID:
			pexpr, ptype, pcategory, pispreferred = nexpr, ntype, ncategory, npreferred
		case ncategory != pcategory:
			if context == "" {
				return 0, nil, nil
			}
			a, err := p.typeName(ptype)
			if err != nil {
				return 0, nil, err
			}
			b, err := p.typeName(ntype)
			if err != nil {
				return 0, nil, err
			}
			return 0, nil, p.errAt(pgerr.DatatypeMismatch, ExprLocation(nexpr), "%s types %s and %s cannot be matched", context, a, b)
		case !pispreferred:
			// Take the new type if the old one coerces to it implicitly but not the other way.
			fwd, err := p.canCoerce([]uint32{ptype}, []uint32{ntype}, coerceImplicit)
			if err != nil {
				return 0, nil, err
			}
			if !fwd {
				break
			}
			back, err := p.canCoerce([]uint32{ntype}, []uint32{ptype}, coerceImplicit)
			if err != nil {
				return 0, nil, err
			}
			if !back {
				pexpr, ptype, pcategory, pispreferred = nexpr, ntype, ncategory, npreferred
			}
		}
	}
	if ptype == pgoid.UNKNOWNOID {
		ptype = pgoid.TEXTOID
	}
	return ptype, pexpr, nil
}

// coerceToCommonType is coerce_to_common_type (parse_coerce.c:1575): the expression coerced
// implicitly to the type selectCommonType chose, or 42846 naming context.
func (p *pstate) coerceToCommonType(e Expr, target uint32, context string) (Expr, error) {
	input := ExprType(e)
	if input == target {
		return e, nil
	}
	ok, err := p.canCoerce([]uint32{input}, []uint32{target}, coerceImplicit)
	if err != nil {
		return nil, err
	}
	if ok {
		return p.coerceType(e, input, target, -1, coerceImplicit, CoerceImplicitCast, -1)
	}
	a, err := p.typeName(input)
	if err != nil {
		return nil, err
	}
	b, err := p.typeName(target)
	if err != nil {
		return nil, err
	}
	return nil, p.errAt(pgerr.CannotCoerce, ExprLocation(e), "%s could not convert type %s to %s", context, a, b)
}
