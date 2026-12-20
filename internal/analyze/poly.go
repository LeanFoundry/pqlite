package analyze

import (
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The range and multirange families need pg_range, which the catalog does not hold, and
// no range type has a Go implementation. check accepts a range or multirange type for them, so
// that a call that can resolve only to such a function gets enforce's 0A000, not 42883.

// isRangeFamily is true for the pseudo-types that stand for a range or multirange type.
func isRangeFamily(oid uint32) bool {
	switch oid {
	case pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID, pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		return true
	}
	return false
}

// isRangeOrMultirange says whether act, or the base type of a domain act, is a range type when
// decl is anyrange or anycompatiblerange, a multirange type when it is a multirange family.
func (p *pstate) isRangeOrMultirange(decl, act uint32) (bool, error) {
	base, err := p.getBaseType(act)
	if err != nil {
		return false, err
	}
	t, err := p.typeRow(base)
	if err != nil {
		return false, err
	}
	want := byte('r')
	if decl == pgoid.ANYMULTIRANGEOID || decl == pgoid.ANYCOMPATIBLEMULTIRANGEOID {
		want = 'm'
	}
	return t.Typtype == want, nil
}

// typeIsArrayDomain is type_is_array_domain: an array type, or a domain over one. A type that
// does not exist, 0 included, is not.
func (p *pstate) typeIsArrayDomain(oid uint32) (bool, error) {
	if oid == 0 {
		return false, nil
	}
	base, err := p.getBaseType(oid)
	if err != nil {
		return false, err
	}
	elem, err := p.elementType(base)
	return elem != 0, err
}

// typeIsEnum is type_is_enum.
func (p *pstate) typeIsEnum(oid uint32) (bool, error) {
	if oid == 0 {
		return false, nil
	}
	t, err := p.typeRow(oid)
	if err != nil {
		return false, err
	}
	return t.Typtype == 'e', nil
}

// arrayType is get_array_type: the array type over elem, or 0.
func (p *pstate) arrayType(elem uint32) (uint32, error) {
	t, err := p.typeRow(elem)
	if err != nil {
		return 0, err
	}
	return t.Array, nil
}

// requireArrayType is get_array_type where the caller raises 42704 for a type without an array.
func (p *pstate) requireArrayType(elem uint32) (uint32, error) {
	arr, err := p.arrayType(elem)
	if err != nil || arr != 0 {
		return arr, err
	}
	name, err := p.typeName(elem)
	if err != nil {
		return 0, err
	}
	return 0, pgerr.New(pgerr.UndefinedObject, "could not find array type for data type %s", name)
}

// isPolymorphicFamily1 is IsPolymorphicTypeFamily1.
func isPolymorphicFamily1(oid uint32) bool {
	switch oid {
	case pgoid.ANYELEMENTOID, pgoid.ANYARRAYOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID, pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID:
		return true
	}
	return false
}

// selectCommonTypeOIDs is select_common_type_from_oids: select_common_type over bare types. An
// empty context is noerror and gives 0 for types that cannot be matched.
func (p *pstate) selectCommonTypeOIDs(types []uint32, context string) (uint32, error) {
	exprs := make([]Expr, len(types))
	for i, t := range types {
		exprs[i] = &Const{Type: t, TypMod: -1, Loc: -1}
	}
	t, _, err := p.selectCommonType(exprs, context)
	return t, err
}

// verifyCommonTypeOIDs is verify_common_type_from_oids: every type coerces implicitly to common.
func (p *pstate) verifyCommonTypeOIDs(common uint32, types []uint32) (bool, error) {
	for _, t := range types {
		ok, err := p.canCoerce([]uint32{t}, []uint32{common}, coerceImplicit)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// checkGenericTypeConsistency is check_generic_type_consistency (parse_coerce.c:1740): whether the
// actual argument types fit the polymorphic declared ones. An unknown argument fits anything.
func (p *pstate) checkGenericTypeConsistency(actual, declared []uint32) (bool, error) {
	var elem, array uint32
	var haveNonArray, haveEnum, haveCompatibleNonArray bool
	var compatible []uint32
	for j, decl := range declared {
		act := actual[j]
		switch decl {
		case pgoid.ANYELEMENTOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID:
			if decl == pgoid.ANYNONARRAYOID {
				haveNonArray = true
			} else if decl == pgoid.ANYENUMOID {
				haveEnum = true
			}
			if act == pgoid.UNKNOWNOID {
				continue
			}
			if elem != 0 && act != elem {
				return false, nil
			}
			elem = act
		case pgoid.ANYARRAYOID:
			if act == pgoid.UNKNOWNOID {
				continue
			}
			act, err := p.getBaseType(act) // flatten domains
			if err != nil {
				return false, err
			}
			if array != 0 && act != array {
				return false, nil
			}
			array = act
		case pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLENONARRAYOID:
			if decl == pgoid.ANYCOMPATIBLENONARRAYOID {
				haveCompatibleNonArray = true
			}
			if act == pgoid.UNKNOWNOID {
				continue
			}
			compatible = append(compatible, act)
		case pgoid.ANYCOMPATIBLEARRAYOID:
			if act == pgoid.UNKNOWNOID {
				continue
			}
			base, err := p.getBaseType(act)
			if err != nil {
				return false, err
			}
			e, err := p.elementType(base)
			if err != nil || e == 0 {
				return false, err // not an array
			}
			compatible = append(compatible, e)
		default:
			if isRangeFamily(decl) && act != pgoid.UNKNOWNOID {
				if ok, err := p.isRangeOrMultirange(decl, act); err != nil || !ok {
					return false, err
				}
			}
		}
	}
	// The element type, from the array type if there is one.
	if array != 0 {
		// An actual anyarray (a pg_statistic column) is allowed for now; enforce may complain.
		if array != pgoid.ANYARRAYOID {
			e, err := p.elementType(array)
			if err != nil || e == 0 {
				return false, err // should be an array, but isn't
			}
			if elem == 0 {
				elem = e
			} else if e != elem {
				return false, nil
			}
		}
	}
	if haveNonArray {
		if ok, err := p.typeIsArrayDomain(elem); err != nil || ok {
			return false, err
		}
	}
	if haveEnum {
		if ok, err := p.typeIsEnum(elem); err != nil || !ok {
			return false, err
		}
	}
	// The ANYCOMPATIBLE family.
	if len(compatible) > 0 {
		common, err := p.selectCommonTypeOIDs(compatible, "")
		if err != nil || common == 0 {
			return false, err // there is definitely no common supertype
		}
		if ok, err := p.verifyCommonTypeOIDs(common, compatible); err != nil || !ok {
			return false, err
		}
		if haveCompatibleNonArray {
			if ok, err := p.typeIsArrayDomain(common); err != nil || ok {
				return false, err
			}
		}
	}
	return true, nil
}

// polyError is an ERROR of class 42804 whose message or, when detail is given, detail names the
// types oids, in order, for its %s.
func (p *pstate) polyError(msg, detail string, oids ...uint32) error {
	names := make([]any, len(oids))
	for i, o := range oids {
		n, err := p.typeName(o)
		if err != nil {
			return err
		}
		names[i] = n
	}
	e := pgerr.New(pgerr.DatatypeMismatch, "%s", msg)
	if detail != "" {
		e.Detail = fmt.Sprintf(detail, names...)
	} else {
		e.Message = fmt.Sprintf(msg, names...)
	}
	return e
}

// enforceGenericTypeConsistency is enforce_generic_type_consistency (parse_coerce.c:2134) with
// allow_poly false. It checks that the actual argument types are consistent, rewrites in declared
// each polymorphic type to the type it resolved to (an unknown argument to the resolved type, so
// that the arguments coerce to it) and returns the resolved return type.
func (p *pstate) enforceGenericTypeConsistency(actual, declared []uint32, rettype uint32) (uint32, error) {
	var elem, array, compatible, compatibleArray uint32
	haveNonArray := rettype == pgoid.ANYNONARRAYOID
	haveEnum := rettype == pgoid.ANYENUMOID
	haveCompatibleNonArray := rettype == pgoid.ANYCOMPATIBLENONARRAYOID
	haveCompatibleArray := rettype == pgoid.ANYCOMPATIBLEARRAYOID
	haveCompatibleRange := rettype == pgoid.ANYCOMPATIBLERANGEOID
	haveCompatibleMultirange := rettype == pgoid.ANYCOMPATIBLEMULTIRANGEOID
	var nPoly int
	var haveCompatible, haveUnknowns bool
	var compatibleTypes []uint32

	for j, decl := range declared {
		act := actual[j]
		switch decl {
		case pgoid.ANYELEMENTOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID:
			nPoly++
			if decl == pgoid.ANYNONARRAYOID {
				haveNonArray = true
			} else if decl == pgoid.ANYENUMOID {
				haveEnum = true
			}
			if act == pgoid.UNKNOWNOID {
				haveUnknowns = true
				continue
			}
			if elem != 0 && act != elem {
				return 0, p.polyError(`arguments declared "anyelement" are not all alike`, "%s versus %s", elem, act)
			}
			elem = act
		case pgoid.ANYARRAYOID:
			nPoly++
			if act == pgoid.UNKNOWNOID {
				haveUnknowns = true
				continue
			}
			act, err := p.getBaseType(act) // flatten domains
			if err != nil {
				return 0, err
			}
			if array != 0 && act != array {
				return 0, p.polyError(`arguments declared "anyarray" are not all alike`, "%s versus %s", array, act)
			}
			array = act
		case pgoid.ANYMULTIRANGEOID, pgoid.ANYRANGEOID:
			nPoly++
			if act == pgoid.UNKNOWNOID {
				haveUnknowns = true
				continue
			}
			return 0, p.unsupported(-1, "range types")
		case pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLENONARRAYOID:
			haveCompatible = true
			if decl == pgoid.ANYCOMPATIBLENONARRAYOID {
				haveCompatibleNonArray = true
			}
			if act == pgoid.UNKNOWNOID {
				continue
			}
			compatibleTypes = append(compatibleTypes, act)
		case pgoid.ANYCOMPATIBLEARRAYOID:
			haveCompatible = true
			haveCompatibleArray = true
			if act == pgoid.UNKNOWNOID {
				continue
			}
			base, err := p.getBaseType(act) // flatten domains
			if err != nil {
				return 0, err
			}
			e, err := p.elementType(base)
			if err != nil {
				return 0, err
			}
			if e == 0 {
				return 0, p.polyError("argument declared anycompatiblearray is not an array but type %s", "", base)
			}
			compatibleTypes = append(compatibleTypes, e)
		case pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
			haveCompatible = true
			if decl == pgoid.ANYCOMPATIBLERANGEOID {
				haveCompatibleRange = true
			} else {
				haveCompatibleMultirange = true
			}
			if act == pgoid.UNKNOWNOID {
				continue
			}
			return 0, p.unsupported(-1, "range types")
		}
	}

	// Fast track: with no polymorphic argument the return type is not ours to resolve.
	if nPoly == 0 && !haveCompatible {
		return rettype, nil
	}

	// The family-1 arguments. No range or multirange type is known past this point.
	if nPoly > 0 {
		if array != 0 {
			var arrayElem uint32
			if array == pgoid.ANYARRAYOID {
				// An anyarray argument is allowed only alone, and where the result needs no element type.
				if nPoly != 1 || (rettype != pgoid.ANYARRAYOID && isPolymorphicFamily1(rettype)) {
					return 0, pgerr.New(pgerr.DatatypeMismatch, `cannot determine element type of "anyarray" argument`)
				}
				arrayElem = pgoid.ANYELEMENTOID
			} else {
				e, err := p.elementType(array)
				if err != nil {
					return 0, err
				}
				if e == 0 {
					return 0, p.polyError("argument declared anyarray is not an array but type %s", "", array)
				}
				arrayElem = e
			}
			if elem == 0 {
				elem = arrayElem
			} else if arrayElem != elem {
				return 0, p.polyError("argument declared anyarray is not consistent with argument declared anyelement", "%s versus %s", array, elem)
			}
		}
		if elem == 0 {
			// Every family-1 argument is unknown.
			return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type because input has type %s", "unknown")
		}
		if haveNonArray && elem != pgoid.ANYELEMENTOID {
			if ok, err := p.typeIsArrayDomain(elem); err != nil {
				return 0, err
			} else if ok {
				return 0, p.polyError("type matched to anynonarray is an array type: %s", "", elem)
			}
		}
		if haveEnum && elem != pgoid.ANYELEMENTOID {
			if ok, err := p.typeIsEnum(elem); err != nil {
				return 0, err
			} else if !ok {
				return 0, p.polyError("type matched to anyenum is not an enum type: %s", "", elem)
			}
		}
	}

	// The family-2 arguments.
	if haveCompatible {
		if len(compatibleTypes) > 0 {
			var err error
			if compatible, err = p.selectCommonTypeOIDs(compatibleTypes, "argument"); err != nil {
				return 0, err
			}
			ok, err := p.verifyCommonTypeOIDs(compatible, compatibleTypes)
			if err != nil {
				return 0, err
			}
			if !ok {
				return 0, pgerr.New(pgerr.DatatypeMismatch, "arguments of anycompatible family cannot be cast to a common type")
			}
			if haveCompatibleArray {
				if compatibleArray, err = p.requireArrayType(compatible); err != nil {
					return 0, err
				}
			}
			// A range cannot be inferred from the others.
			if haveCompatibleRange {
				return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", "anycompatiblerange", "unknown")
			}
			if haveCompatibleMultirange {
				return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", "anycompatiblemultirange", "unknown")
			}
			if haveCompatibleNonArray {
				if ok, err := p.typeIsArrayDomain(compatible); err != nil {
					return 0, err
				} else if ok {
					return 0, p.polyError("type matched to anycompatiblenonarray is an array type: %s", "", compatible)
				}
			}
		} else {
			// Every family-2 argument is unknown: text, as select_common_type does.
			compatible, compatibleArray = pgoid.TEXTOID, pgoid.TEXTARRAYOID
			if haveCompatibleRange {
				return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", "anycompatiblerange", "unknown")
			}
			if haveCompatibleMultirange {
				return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", "anycompatiblemultirange", "unknown")
			}
		}
		// Replace the family-2 types by the selected ones.
		for j, decl := range declared {
			switch decl {
			case pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLENONARRAYOID:
				declared[j] = compatible
			case pgoid.ANYCOMPATIBLEARRAYOID:
				declared[j] = compatibleArray
			}
		}
	}

	// An unknown input to a family-1 argument takes the type it resolved to. The unknown inputs of
	// family 2 were replaced just above.
	if haveUnknowns {
		for j, decl := range declared {
			if actual[j] != pgoid.UNKNOWNOID {
				continue
			}
			switch decl {
			case pgoid.ANYELEMENTOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID:
				declared[j] = elem
			case pgoid.ANYARRAYOID:
				if array == 0 {
					var err error
					if array, err = p.requireArrayType(elem); err != nil {
						return 0, err
					}
				}
				declared[j] = array
			case pgoid.ANYRANGEOID:
				return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", "anyrange", "unknown")
			case pgoid.ANYMULTIRANGEOID:
				return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", "anymultirange", "unknown")
			}
		}
	}

	switch rettype {
	case pgoid.ANYELEMENTOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID:
		return elem, nil
	case pgoid.ANYARRAYOID:
		if array == 0 {
			var err error
			if array, err = p.requireArrayType(elem); err != nil {
				return 0, err
			}
		}
		return array, nil
	case pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID:
		name := "anyrange"
		if rettype == pgoid.ANYMULTIRANGEOID {
			name = "anymultirange"
		}
		return 0, pgerr.New(pgerr.DatatypeMismatch, "could not determine polymorphic type %s because input has type %s", name, "unknown")
	case pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLENONARRAYOID:
		if compatible == 0 {
			return 0, pgerr.New(pgerr.DatatypeMismatch, "could not identify anycompatible type")
		}
		return compatible, nil
	case pgoid.ANYCOMPATIBLEARRAYOID:
		if compatibleArray == 0 {
			return 0, pgerr.New(pgerr.DatatypeMismatch, "could not identify anycompatiblearray type")
		}
		return compatibleArray, nil
	case pgoid.ANYCOMPATIBLERANGEOID:
		return 0, pgerr.New(pgerr.DatatypeMismatch, "could not identify anycompatiblerange type")
	case pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		return 0, pgerr.New(pgerr.DatatypeMismatch, "could not identify anycompatiblemultirange type")
	}
	return rettype, nil
}
