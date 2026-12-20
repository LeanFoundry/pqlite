package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformArrayExpr is transformArrayExpr (parse_expr.c:2025). With arrayType 0 the element type is
// the common type of the elements (select_common_type, context "ARRAY"); otherwise the array is of
// exactly arrayType, whose element type is elemType, and the elements are explicitly coerced to
// it with typmod. A domain over an array is not handled: pqlite has no domains.
func (p *pstate) transformArrayExpr(a *nodes.A_ArrayExpr, arrayType, elemType uint32, typmod int32) (Expr, error) {
	newa := &ArrayExpr{Loc: a.Loc.Start}
	var elems []Expr
	if a.Elements != nil {
		for _, item := range a.Elements.Items {
			var e Expr
			var err error
			if sub, ok := item.(*nodes.A_ArrayExpr); ok {
				// Recurse directly so that the target type is passed down.
				if e, err = p.transformArrayExpr(sub, arrayType, elemType, typmod); err != nil {
					return nil, err
				}
				newa.Multidims = true
			} else {
				if e, err = p.transformExpr(item); err != nil {
					return nil, err
				}
				// A sub-array expression: not int2vector or oidvector, which have constraints that
				// do not map to a sub-array.
				if t := ExprType(e); !newa.Multidims && t != pgoid.INT2VECTOROID && t != pgoid.OIDVECTOROID {
					el, err := p.elementType(t)
					if err != nil {
						return nil, err
					}
					newa.Multidims = el != 0
				}
			}
			elems = append(elems, e)
		}
	}

	var coerceType uint32
	hard := arrayType != 0
	if hard {
		coerceType = elemType
		if newa.Multidims {
			coerceType = arrayType
		}
	} else {
		if len(elems) == 0 {
			err := p.errAt(pgerr.IndeterminateDatatype, a.Loc.Start, "cannot determine type of empty array")
			err.Hint = "Explicitly cast to the desired type, for example ARRAY[]::integer[]."
			return nil, err
		}
		var err error
		if coerceType, _, err = p.selectCommonType(elems, "ARRAY"); err != nil {
			return nil, err
		}
		if newa.Multidims {
			arrayType = coerceType
			if elemType, err = p.elementType(arrayType); err != nil {
				return nil, err
			}
			if elemType == 0 {
				name, err := p.typeName(arrayType)
				if err != nil {
					return nil, err
				}
				return nil, p.errAt(pgerr.UndefinedObject, a.Loc.Start, "could not find element type for data type %s", name)
			}
		} else {
			elemType = coerceType
			if arrayType, err = p.arrayType(elemType); err != nil {
				return nil, err
			}
			if arrayType == 0 {
				name, err := p.typeName(elemType)
				if err != nil {
					return nil, err
				}
				return nil, p.errAt(pgerr.UndefinedObject, a.Loc.Start, "could not find array type for data type %s", name)
			}
		}
	}

	// Coerce the elements: explicitly for a cast array, else implicitly as select_common_type
	// calls for.
	for i, e := range elems {
		var err error
		if hard {
			in := ExprType(e)
			var newe Expr
			if newe, err = p.coerceToTargetType(e, in, coerceType, typmod, coerceExplicit, CoerceExplicitCast, -1); err != nil {
				return nil, err
			}
			if newe == nil {
				from, err := p.typeName(in)
				if err != nil {
					return nil, err
				}
				to, err := p.typeName(coerceType)
				if err != nil {
					return nil, err
				}
				return nil, p.errAt(pgerr.CannotCoerce, ExprLocation(e), "cannot cast type %s to %s", from, to)
			}
			elems[i] = newe
		} else if elems[i], err = p.coerceToCommonType(e, coerceType, "ARRAY"); err != nil {
			return nil, err
		}
	}
	newa.ArrayType, newa.ElemType, newa.Elems = arrayType, elemType, elems
	return newa, nil
}

// transformIndirection is transformIndirection (parse_expr.c:437): the subscripts of an indirection
// are one subscripting operation, and a field name selects a field of a composite value.
func (p *pstate) transformIndirection(ind *nodes.A_Indirection) (Expr, error) {
	result, err := p.transformExpr(ind.Arg)
	if err != nil {
		return nil, err
	}
	location := ExprLocation(result)
	var subs []*nodes.A_Indices
	for _, n := range ind.Indirection.Items {
		switch n := n.(type) {
		case *nodes.A_Indices:
			subs = append(subs, n)
			continue
		case *nodes.A_Star:
			return nil, p.errAt(pgerr.FeatureNotSupported, location, `row expansion via "*" is not supported here`)
		}
		// A field selection: the subscripts before it are processed first.
		if len(subs) > 0 {
			if result, err = p.transformContainerSubscripts(result, subs); err != nil {
				return nil, err
			}
			subs = nil
		}
		if result, err = p.fieldSelection(result, n.(*nodes.String).Str, location); err != nil {
			return nil, err
		}
	}
	if len(subs) == 0 {
		return result, nil
	}
	return p.transformContainerSubscripts(result, subs)
}

// fieldSelection is the part of ParseFuncOrColumn (parse_func.c:90) for .name applied to result: the field of a
// composite value, else the function that takes the value, which is not run yet, else PostgreSQL's unknown_attribute.
func (p *pstate) fieldSelection(result Expr, name string, location int) (Expr, error) {
	field, err := p.parseComplexProjection(result, name, location)
	if err != nil || field != nil {
		return field, err
	}
	typ := ExprType(result)
	fn := &nodes.List{Items: []nodes.Node{&nodes.String{Str: name}}}
	n, err := p.qualifiedName(fn, location, "a function")
	if err != nil {
		return nil, err
	}
	found, err := p.funcGetDetail(n, []Expr{result}, nil, []uint32{typ}, true, location)
	if err != nil {
		return nil, err
	}
	if found.detail != funcNotFound {
		return nil, p.unsupported(location, "the function notation .%s of a value", name)
	}
	return nil, p.unknownAttribute(result, name, location)
}

// transformContainerSubscripts is transformContainerSubscripts (parse_node.c:243) with
// array_subscript_transform (arraysubs.c:56), for a fetch. int2vector and oidvector are taken as
// int2[] and oid[] (transformContainerType, parse_node.c:189), so that a slice of one is an array.
func (p *pstate) transformContainerSubscripts(base Expr, subs []*nodes.A_Indices) (Expr, error) {
	containerType, err := p.getBaseType(ExprType(base))
	if err != nil {
		return nil, err
	}
	switch containerType {
	case pgoid.INT2VECTOROID:
		containerType = pgoid.INT2ARRAYOID
	case pgoid.OIDVECTOROID:
		containerType = pgoid.OIDARRAYOID
	}
	elemType, err := p.elementType(containerType)
	if err != nil {
		return nil, err
	}
	if elemType == 0 {
		t, err := p.typeRow(containerType)
		if err != nil {
			return nil, err
		}
		name, err := p.typeName(containerType)
		if err != nil {
			return nil, err
		}
		if t.Subscript != 0 {
			return nil, p.unsupported(ExprLocation(base), "subscripting type %s", name)
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, ExprLocation(base), "cannot subscript type %s because it does not support subscripting", name)
	}
	isSlice := false
	for _, ai := range subs {
		isSlice = isSlice || ai.IsSlice
	}
	ref := &SubscriptingRef{ContainerType: containerType, ElemType: elemType, TypMod: ExprTypMod(base), Container: base}
	for _, ai := range subs {
		if isSlice {
			var lower Expr
			switch {
			case ai.Lidx != nil:
				lower, err = p.subscriptExpr(ai.Lidx)
			case !ai.IsSlice:
				lower = &Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(1), Loc: -1}
			}
			if err != nil {
				return nil, err
			}
			ref.Lower = append(ref.Lower, lower)
		}
		var upper Expr
		if ai.Uidx != nil {
			if upper, err = p.subscriptExpr(ai.Uidx); err != nil {
				return nil, err
			}
		}
		ref.Upper = append(ref.Upper, upper)
	}
	if len(ref.Upper) > pgtypes.MaxDim {
		return nil, pgerr.New(pgerr.ProgramLimitExceeded, "number of array dimensions (%d) exceeds the maximum allowed (%d)", len(ref.Upper), pgtypes.MaxDim)
	}
	ref.ResultType = elemType
	if isSlice {
		ref.ResultType = containerType
	}
	return ref, nil
}

// subscriptExpr is one subscript of array_subscript_transform: transformed and coerced to int4 as in an
// assignment.
func (p *pstate) subscriptExpr(n nodes.Node) (Expr, error) {
	e, err := p.transformExpr(n)
	if err != nil {
		return nil, err
	}
	c, err := p.coerceToTargetType(e, ExprType(e), pgoid.INT4OID, -1, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, p.errAt(pgerr.DatatypeMismatch, rawLoc(n), "array subscript must have type integer")
	}
	return c, nil
}
