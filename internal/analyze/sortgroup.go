package analyze

import (
	"math"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

// Btree strategy numbers and the hash equality strategy (stratnum.h).
const (
	btLessStrategy    = 1
	btEqualStrategy   = 3
	btGreaterStrategy = 5
	htEqualStrategy   = 1
)

// isBinaryCoercible is IsBinaryCoercible of parse_coerce.c: a value of type src can be used as
// target without any conversion.
func (p *pstate) isBinaryCoercible(src, target uint32) (bool, error) {
	if src == target {
		return true, nil
	}
	switch target {
	case pgoid.ANYOID, pgoid.ANYELEMENTOID, pgoid.ANYCOMPATIBLEOID:
		return true, nil
	}
	var err error
	if src != 0 {
		if src, err = p.getBaseType(src); err != nil {
			return false, err
		}
	}
	if src == target {
		return true, nil
	}
	elem, err := p.elementType(src)
	if err != nil {
		return false, err
	}
	isArray := elem != 0
	switch target {
	case pgoid.ANYARRAYOID, pgoid.ANYCOMPATIBLEARRAYOID:
		if isArray {
			return true, nil
		}
	case pgoid.ANYNONARRAYOID, pgoid.ANYCOMPATIBLENONARRAYOID:
		if !isArray {
			return true, nil
		}
	case pgoid.ANYENUMOID:
		if ok, err := p.typeIsEnum(src); ok || err != nil {
			return ok, err
		}
	case pgoid.ANYRANGEOID, pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYMULTIRANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		if ok, err := p.isRangeOrMultirange(target, src); ok || err != nil {
			return ok, err
		}
	case pgoid.RECORDOID:
		if ok, err := p.isComplex(src); ok || err != nil {
			return ok, err
		}
	case pgoid.RECORDARRAYOID:
		if isArray {
			if ok, err := p.isComplex(elem); ok || err != nil {
				return ok, err
			}
		}
	}
	cast, err := p.Cat.Cast(p.ctx, src, target)
	if err != nil || cast == nil {
		return false, err
	}
	return cast.Method == 'b' && cast.Context == 'i', nil
}

// getDefaultOpClass is GetDefaultOpClass of indexcmds.c: the default operator class of the access
// method am for the type, or nil. An exact match on the input type wins; else the one class the type
// is binary coercible to, preferring a preferred type.
func (p *pstate) getDefaultOpClass(typ, am uint32) (*catalog.Opclass, error) {
	typ, err := p.getBaseType(typ)
	if err != nil {
		return nil, err
	}
	category, _, err := p.typeCategory(typ)
	if err != nil {
		return nil, err
	}
	classes, err := p.Cat.DefaultOpclasses(p.ctx, am)
	if err != nil {
		return nil, err
	}
	var result *catalog.Opclass
	var nexact, ncompatible, npreferred int
	for _, oc := range classes {
		if oc.InType == typ {
			nexact++
			result = oc
			continue
		}
		if nexact != 0 {
			continue
		}
		ok, err := p.isBinaryCoercible(typ, oc.InType)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		preferred, err := p.isPreferredType(category, oc.InType)
		if err != nil {
			return nil, err
		}
		switch {
		case preferred:
			npreferred++
			result = oc
		case npreferred == 0:
			ncompatible++
			result = oc
		}
	}
	if nexact > 1 {
		name, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		return nil, pgerr.New(pgerr.DuplicateObject, "there are multiple default operator classes for data type %s", name)
	}
	if nexact == 1 || npreferred == 1 || (npreferred == 0 && ncompatible == 1) {
		return result, nil
	}
	return nil, nil
}

// sortOps is what get_sort_group_operators takes from the type cache: the btree "<", "=" and ">"
// of the type (0 when it has none) and whether its default hash class can group it.
type sortOps struct {
	lt, eq, gt uint32
	hashable   bool
}

// typeEntry is the part of a TypeCacheEntry that sorting and grouping use; cmp is a valid btree
// comparison function.
type typeEntry struct {
	sortOps
	cmp bool
}

// typeSortOps is lookup_type_cache for TYPECACHE_LT_OPR, EQ_OPR, GT_OPR and HASH_PROC.
func (p *pstate) typeSortOps(typ uint32) (sortOps, error) {
	e, err := p.typeCache(typ)
	return e.sortOps, err
}

// typeCache is lookup_type_cache. The record class needs its field check and gives 0A000.
func (p *pstate) typeCache(typ uint32) (typeEntry, error) {
	var e typeEntry
	btree, err := p.getDefaultOpClass(typ, pgoid.BTREE_AM_OID)
	if err != nil {
		return e, err
	}
	hash, err := p.getDefaultOpClass(typ, pgoid.HASH_AM_OID)
	if err != nil {
		return e, err
	}
	for _, oc := range []*catalog.Opclass{btree, hash} {
		if oc != nil {
			switch oc.InType {
			case pgoid.RECORDOID:
				return e, p.unsupported(-1, "sorting or grouping a record value")
			}
		}
	}
	member := func(oc *catalog.Opclass, strategy int16) (uint32, error) {
		if oc == nil {
			return 0, nil
		}
		return p.Cat.AmopOperator(p.ctx, oc.Family, oc.InType, oc.InType, strategy)
	}
	var elem *typeEntry // the element's entry, loaded when an array operator needs it
	element := func() (*typeEntry, error) {
		if elem != nil {
			return elem, nil
		}
		base, err := p.getBaseType(typ)
		if err != nil {
			return nil, err
		}
		et, err := p.elementType(base)
		if err != nil || et == 0 {
			return nil, err
		}
		ee, err := p.typeCache(et)
		elem = &ee
		return elem, err
	}
	if e.lt, err = member(btree, btLessStrategy); err != nil {
		return e, err
	}
	if e.gt, err = member(btree, btGreaterStrategy); err != nil {
		return e, err
	}
	if e.eq, err = member(btree, btEqualStrategy); err != nil {
		return e, err
	}
	if e.eq == 0 {
		if e.eq, err = member(hash, htEqualStrategy); err != nil {
			return e, err
		}
	}
	e.cmp = btree != nil
	// array_eq, array_cmp and hash_array fail at run time unless the element supports the operation.
	btreeArray := btree != nil && btree.InType == pgoid.ANYARRAYOID
	hashArray := hash != nil && hash.InType == pgoid.ANYARRAYOID
	if btreeArray || hashArray {
		ee, err := element()
		if err != nil {
			return e, err
		}
		hasElem := func(ok func(*typeEntry) bool) bool { return ee != nil && ok(ee) }
		if !hasElem(func(x *typeEntry) bool { return x.cmp }) {
			if e.lt == pgoid.ARRAY_LT_OP {
				e.lt = 0
			}
			if e.gt == pgoid.ARRAY_GT_OP {
				e.gt = 0
			}
			e.cmp = e.cmp && !btreeArray
		}
		if e.eq == pgoid.ARRAY_EQ_OP && !hasElem(func(x *typeEntry) bool { return x.eq != 0 }) {
			e.eq = 0
		}
		if hashArray && !hasElem(func(x *typeEntry) bool { return x.hashable }) {
			hash = nil
		}
	}
	// hash_range and hash_multirange fail at run time unless the subtype can be hashed. Equality and
	// ordering of a range need nothing of it.
	if hash != nil && (hash.InType == pgoid.ANYRANGEOID || hash.InType == pgoid.ANYMULTIRANGEOID) {
		base, err := p.getBaseType(typ)
		if err != nil {
			return e, err
		}
		r, err := p.Cat.Range(p.ctx, base)
		if err != nil {
			return e, err
		}
		sub := typeEntry{}
		if r != nil {
			if sub, err = p.typeCache(r.Subtype); err != nil {
				return e, err
			}
		}
		if !sub.hashable {
			hash = nil
		}
	}
	// The equality operator must belong to the hash class too, or there is no hash function.
	if hash != nil {
		hashEq, err := member(hash, htEqualStrategy)
		if err != nil {
			return e, err
		}
		e.hashable = e.eq == 0 || e.eq == hashEq
	}
	return e, nil
}

// getSortGroupOperators is get_sort_group_operators: the "<", "=" and ">" of the type, and
// whether it can be hashed. It raises 42883 when an operator it was asked for (needLT, needEQ,
// needGT) is missing; the error has no position.
func (p *pstate) getSortGroupOperators(typ uint32, needLT, needEQ, needGT bool) (sortOps, error) {
	ops, err := p.typeSortOps(typ)
	if err != nil {
		return ops, err
	}
	if (needLT && ops.lt == 0) || (needGT && ops.gt == 0) {
		name, err := p.typeName(typ)
		if err != nil {
			return ops, err
		}
		e := pgerr.New(pgerr.UndefinedFunction, "could not identify an ordering operator for type %s", name)
		e.Hint = "Use an explicit ordering operator or modify the query."
		return ops, e
	}
	if needEQ && ops.eq == 0 {
		name, err := p.typeName(typ)
		if err != nil {
			return ops, err
		}
		return ops, pgerr.New(pgerr.UndefinedFunction, "could not identify an equality operator for type %s", name)
	}
	return ops, nil
}

// opHashJoinable is op_hashjoinable: whether the equality operator eqop can hash values of type typ.
// array_eq depends on the element type, which the type cache knows.
func (p *pstate) opHashJoinable(eqop, typ uint32) (bool, error) {
	if eqop == pgoid.ARRAY_EQ_OP {
		ops, err := p.typeSortOps(typ)
		return ops.hashable, err
	}
	op, err := p.Cat.Operator(p.ctx, eqop)
	if err != nil || op == nil {
		return false, err
	}
	return op.CanHash, nil
}

// getEqualityOpForOrderingOp is get_equality_op_for_ordering_op: the equality operator of the
// btree operator family that has opno as its "<" or ">", 0 when opno is no such member. reverse says
// that opno is the ">".
func (p *pstate) getEqualityOpForOrderingOp(opno uint32) (eqop uint32, reverse bool, err error) {
	amops, err := p.Cat.AmopsByOperator(p.ctx, opno)
	if err != nil {
		return 0, false, err
	}
	for _, a := range amops {
		if a.Method != pgoid.BTREE_AM_OID || (a.Strategy != btLessStrategy && a.Strategy != btGreaterStrategy) {
			continue
		}
		eq, err := p.Cat.AmopOperator(p.ctx, a.Family, a.Left, a.Right, btEqualStrategy)
		if err != nil {
			return 0, false, err
		}
		if eq != 0 {
			return eq, a.Strategy == btGreaterStrategy, nil
		}
	}
	return 0, false, nil
}

// getOrderingOpProperties is get_ordering_op_properties (lsyscache.c:215): the btree operator family and the
// input type that have opno as a "<" or ">", ok false when opno is no such member.
func (p *pstate) getOrderingOpProperties(opno uint32) (family, cintype uint32, ok bool, err error) {
	amops, err := p.Cat.AmopsByOperator(p.ctx, opno)
	if err != nil {
		return 0, 0, false, err
	}
	for _, a := range amops {
		if a.Method == pgoid.BTREE_AM_OID && (a.Strategy == btLessStrategy || a.Strategy == btGreaterStrategy) {
			return a.Family, a.Left, true, nil
		}
	}
	return 0, 0, false, nil
}

// compatibleOperOpid is compatible_oper_opid with noError false: the operator opn for the two types
// when it needs no run-time coercion of them. The errors have no position.
func (p *pstate) compatibleOperOpid(n opName, arg1, arg2 uint32) (uint32, error) {
	op, err := p.oper(n, arg1, arg2, -1)
	if err != nil {
		return 0, err
	}
	ok1, err := p.isBinaryCoercible(arg1, op.Left)
	if err != nil {
		return 0, err
	}
	ok2, err := p.isBinaryCoercible(arg2, op.Right)
	if err != nil {
		return 0, err
	}
	if ok1 && ok2 {
		return op.OID, nil
	}
	sig, err := p.opSignature(p.ctx, n.String(), arg1, arg2)
	if err != nil {
		return 0, err
	}
	return 0, pgerr.New(pgerr.UndefinedFunction, "operator requires run-time type coercion: %s", sig)
}

// stripImplicitCoercions is strip_implicit_coercions: e without the implicit casts at its top.
func stripImplicitCoercions(e Expr) Expr {
	switch n := e.(type) {
	case *FuncExpr:
		if n.Format == CoerceImplicitCast {
			return stripImplicitCoercions(n.Args[0])
		}
	case *RelabelType:
		if n.Format == CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	case *CoerceViaIO:
		if n.Format == CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	case *ArrayCoerceExpr:
		if n.Format == CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	case *CoerceToDomain:
		if n.Format == CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	}
	return e
}

// rawLoc is exprLocation of an untransformed node: the leftmost location it has, -1 for a node
// whose location is not known here.
func rawLoc(n nodes.Node) int {
	switch n := n.(type) {
	case *nodes.A_Const:
		return n.Loc.Start
	case *nodes.A_Expr:
		return leftmostLoc(n.Loc.Start, rawLoc(n.Lexpr))
	case *nodes.TypeCast:
		return leftmostLoc(n.Loc.Start, rawLoc(n.Arg))
	case *nodes.SubLink:
		return leftmostLoc(n.Loc.Start, rawLoc(n.Testexpr))
	case *nodes.ParamRef:
		return n.Loc.Start
	case *nodes.A_ArrayExpr:
		return n.Loc.Start
	case *nodes.A_Indirection:
		return rawLoc(n.Arg)
	case *nodes.CaseExpr:
		return n.Loc.Start
	case *nodes.NullTest:
		return leftmostLoc(n.Loc.Start, rawLoc(n.Arg))
	}
	return nodeLoc(n)
}

// usingOpLoc is the location that a SortBy has for USING: the operator that follows the keyword.
// The parser gives the start of the item, so the tokens of the item are read to find it; the
// keyword USING outside parentheses is the one.
func (p *pstate) usingOpLoc(sb *nodes.SortBy) int {
	lx := omni.NewLexerRange(p.src, sb.Loc.Start, sb.Loc.End)
	depth, afterUsing := 0, false
	for tok := lx.NextToken(); tok.Type != 0; tok = lx.NextToken() {
		switch {
		case afterUsing:
			return tok.Loc
		case tok.Type == int('(') || tok.Type == int('['):
			depth++
		case tok.Type == int(')') || tok.Type == int(']'):
			depth--
		case tok.Type == omni.USING && depth == 0:
			afterUsing = true
		}
	}
	return -1
}

// targetIsInSortList is targetIsInSortList of parse_clause.c:3635: the target entry is in the list
// and, when sortop is not 0, with that operator or its commutator.
func (p *pstate) targetIsInSortList(tle *TargetEntry, sortop uint32, list []*SortGroupClause) (bool, error) {
	if tle.SortGroupRef == 0 {
		return false, nil
	}
	for _, sc := range list {
		if sc.TLESortGroupRef != tle.SortGroupRef {
			continue
		}
		if sortop == 0 || sortop == sc.SortOp {
			return true, nil
		}
		op, err := p.Cat.Operator(p.ctx, sc.SortOp)
		if err != nil {
			return false, err
		}
		if op != nil && op.Com == sortop {
			return true, nil
		}
	}
	return false, nil
}

// assignSortGroupRef is assignSortGroupRef of parse_clause.c:3594: the entry's sort/group reference,
// a new one (the highest in the list plus one) if it has none.
func assignSortGroupRef(tle *TargetEntry, tlist []*TargetEntry) int {
	if tle.SortGroupRef != 0 {
		return tle.SortGroupRef
	}
	maxRef := 0
	for _, t := range tlist {
		maxRef = max(maxRef, t.SortGroupRef)
	}
	tle.SortGroupRef = maxRef + 1
	return tle.SortGroupRef
}

// sortGroupTLE is get_sortgroupref_tle: the target entry with the sort/group reference.
func sortGroupTLE(ref int, tlist []*TargetEntry) (*TargetEntry, error) {
	for _, t := range tlist {
		if t.SortGroupRef == ref {
			return t, nil
		}
	}
	return nil, pgerr.New(pgerr.InternalError, "ORDER/GROUP BY expression not found in targetlist")
}

// unknownToText changes the expression of a target entry of type unknown to text, as
// addTargetToSortList and addTargetToGroupList do, and returns the type.
func (p *pstate) unknownToText(tle *TargetEntry) (uint32, error) {
	restype := ExprType(tle.Expr)
	if restype != pgoid.UNKNOWNOID {
		return restype, nil
	}
	e, err := p.coerceType(tle.Expr, restype, pgoid.TEXTOID, -1, coerceImplicit, CoerceImplicitCast, -1)
	if err != nil {
		return 0, err
	}
	tle.Expr = e
	return pgoid.TEXTOID, nil
}

// addTargetToSortList is addTargetToSortList (parse_clause.c:3393): the ORDER BY item sb for the
// entry tle, added to sortlist unless it is already there.
func (p *pstate) addTargetToSortList(tle *TargetEntry, sortlist []*SortGroupClause, tlist []*TargetEntry, sb *nodes.SortBy) ([]*SortGroupClause, error) {
	restype, err := p.unknownToText(tle)
	if err != nil {
		return nil, err
	}
	// Errors that have no position point at the operator of USING, or at the expression as written.
	location := -1
	if sb.SortbyDir == nodes.SORTBY_USING {
		location = p.usingOpLoc(sb)
	}
	if location < 0 {
		location = rawLoc(sb.Node)
	}
	var sortop, eqop uint32
	var hashable, reverse bool
	switch sb.SortbyDir {
	case nodes.SORTBY_DEFAULT, nodes.SORTBY_ASC:
		var ops sortOps
		if ops, err = p.getSortGroupOperators(restype, true, true, false); err == nil {
			sortop, eqop, hashable = ops.lt, ops.eq, ops.hashable
		}
	case nodes.SORTBY_DESC:
		var ops sortOps
		if ops, err = p.getSortGroupOperators(restype, false, true, true); err == nil {
			sortop, eqop, hashable, reverse = ops.gt, ops.eq, ops.hashable, true
		}
	case nodes.SORTBY_USING:
		err = func() error {
			n, err := p.qualifiedName(sb.UseOp, location, "an operator")
			if err != nil {
				return err
			}
			if sortop, err = p.compatibleOperOpid(n, restype, restype); err != nil {
				return err
			}
			if eqop, reverse, err = p.getEqualityOpForOrderingOp(sortop); err != nil {
				return err
			}
			if eqop == 0 {
				last := sb.UseOp.Items[len(sb.UseOp.Items)-1].(*nodes.String).Str
				e := pgerr.New(pgerr.WrongObjectType, "operator %s is not a valid ordering operator", last)
				e.Hint = `Ordering operators must be "<" or ">" members of btree operator families.`
				return e
			}
			hashable, err = p.opHashJoinable(eqop, restype)
			return err
		}()
	}
	if err != nil {
		return nil, p.atLoc(err, location)
	}
	if in, err := p.targetIsInSortList(tle, sortop, sortlist); err != nil || in {
		return sortlist, err
	}
	sc := &SortGroupClause{TLESortGroupRef: assignSortGroupRef(tle, tlist), EqOp: eqop, SortOp: sortop, Hashable: hashable, ReverseSort: reverse}
	switch sb.SortbyNulls {
	case nodes.SORTBY_NULLS_DEFAULT:
		// NULLS FIRST is the default for DESC, the other way for ASC
		sc.NullsFirst = reverse
	case nodes.SORTBY_NULLS_FIRST:
		sc.NullsFirst = true
	}
	return append(sortlist, sc), nil
}

// addTargetToGroupList is addTargetToGroupList (parse_clause.c:3537): the entry with the default
// grouping semantics of its type, added to grouplist unless it is there with any semantics. location
// is where an error points.
func (p *pstate) addTargetToGroupList(tle *TargetEntry, grouplist []*SortGroupClause, tlist []*TargetEntry, location int) ([]*SortGroupClause, error) {
	restype, err := p.unknownToText(tle)
	if err != nil {
		return nil, err
	}
	if in, err := p.targetIsInSortList(tle, 0, grouplist); err != nil || in {
		return grouplist, err
	}
	ops, err := p.getSortGroupOperators(restype, false, true, false)
	if err != nil {
		return nil, p.atLoc(err, location)
	}
	return append(grouplist, &SortGroupClause{TLESortGroupRef: assignSortGroupRef(tle, tlist), EqOp: ops.eq, SortOp: ops.lt, Hashable: ops.hashable}), nil
}

// checkTargetlistEntrySQL92 is checkTargetlistEntrySQL92 (parse_clause.c:1950): GROUP BY takes no
// aggregate of its own level and no window function.
func (p *pstate) checkTargetlistEntrySQL92(tle *TargetEntry, kind ExprKind) error {
	if kind != ExprKindGroupBy {
		return nil
	}
	if p.hasAggs && containsAggOfLevel(tle.Expr, 0) {
		return p.errAt(pgerr.GroupingError, locateAggOfLevel(tle.Expr, 0), "aggregate functions are not allowed in %s", exprKindName(kind))
	}
	if p.hasWindowFuncs && containsWindowFuncs(tle.Expr) {
		return p.errAt(pgerr.WindowingError, locateWindowFunc(tle.Expr), "window functions are not allowed in %s", exprKindName(kind))
	}
	return nil
}

// findTargetlistEntrySQL92 is findTargetlistEntrySQL92 (parse_clause.c:2001): the target entry that
// the item names by output column name or number, else the one of the expression (SQL99 rules).
func (p *pstate) findTargetlistEntrySQL92(n nodes.Node, tlist *[]*TargetEntry, kind ExprKind) (*TargetEntry, error) {
	if cref, ok := n.(*nodes.ColumnRef); ok && len(cref.Fields.Items) == 1 {
		if s, ok := cref.Fields.Items[0].(*nodes.String); ok {
			name, loc := s.Str, cref.Loc.Start
			if kind == ExprKindGroupBy {
				// A column of FROM comes before an output column.
				v, err := p.colNameToVar(name, true, loc)
				if err != nil {
					return nil, err
				}
				if v != nil {
					name = ""
				}
			}
			if name != "" {
				var result *TargetEntry
				for _, tle := range *tlist {
					if tle.ResJunk || tle.ResName != name {
						continue
					}
					if result == nil {
						result = tle
					} else if !exprEqual(result.Expr, tle.Expr) {
						return nil, p.errAt(pgerr.AmbiguousColumn, loc, "%s \"%s\" is ambiguous", exprKindName(kind), name)
					}
				}
				if result != nil {
					return result, p.checkTargetlistEntrySQL92(result, kind)
				}
			}
		}
	}
	if ac, ok := n.(*nodes.A_Const); ok {
		pos, isInt := ac.Val.(*nodes.Integer)
		// A constant beyond int32 is a Float in PostgreSQL (-2147483648 too: the minus is applied to the Float 2147483648).
		if ac.Isnull || !isInt || pos.Ival > math.MaxInt32 || pos.Ival < -math.MaxInt32 {
			return nil, p.errAt(pgerr.SyntaxError, ac.Loc.Start, "non-integer constant in %s", exprKindName(kind))
		}
		var count int64
		for _, tle := range *tlist {
			if tle.ResJunk {
				continue
			}
			if count++; count == pos.Ival {
				return tle, p.checkTargetlistEntrySQL92(tle, kind)
			}
		}
		return nil, p.errAt(pgerr.InvalidColumnReference, ac.Loc.Start, "%s position %d is not in select list", exprKindName(kind), pos.Ival)
	}
	return p.findTargetlistEntrySQL99(n, tlist, kind)
}

// findTargetlistEntrySQL99 is findTargetlistEntrySQL99 (parse_clause.c:2171): the target entry of
// the expression, a new junk one at the end of the list when there is none.
func (p *pstate) findTargetlistEntrySQL99(n nodes.Node, tlist *[]*TargetEntry, kind ExprKind) (*TargetEntry, error) {
	expr, err := p.transformExprKind(n, kind)
	if err != nil {
		return nil, err
	}
	for _, tle := range *tlist {
		if exprEqual(expr, stripImplicitCoercions(tle.Expr)) {
			return tle, nil
		}
	}
	tle := &TargetEntry{Expr: expr, ResNo: p.nextResNo, ResJunk: true}
	p.nextResNo++
	*tlist = append(*tlist, tle)
	return tle, nil
}

// transformSortClause is transformSortClause (parse_clause.c:2732): ORDER BY items become sort
// clauses, with junk target entries added to tlist for the ones that are not in it. SQL99 rules only
// for an aggregate's ORDER BY.
func (p *pstate) transformSortClause(orderlist *nodes.List, tlist *[]*TargetEntry, kind ExprKind, useSQL99 bool) ([]*SortGroupClause, error) {
	if orderlist == nil {
		return nil, nil
	}
	var sortlist []*SortGroupClause
	for _, item := range orderlist.Items {
		sb := item.(*nodes.SortBy)
		var tle *TargetEntry
		var err error
		if useSQL99 {
			tle, err = p.findTargetlistEntrySQL99(sb.Node, tlist, kind)
		} else {
			tle, err = p.findTargetlistEntrySQL92(sb.Node, tlist, kind)
		}
		if err != nil {
			return nil, err
		}
		if sortlist, err = p.addTargetToSortList(tle, sortlist, *tlist, sb); err != nil {
			return nil, err
		}
	}
	return sortlist, nil
}

// transformDistinctClause is transformDistinctClause (parse_clause.c:2985): the sort clauses, then
// every other output column. isAgg is a DISTINCT in an aggregate call.
func (p *pstate) transformDistinctClause(tlist *[]*TargetEntry, sortClause []*SortGroupClause, isAgg bool) ([]*SortGroupClause, error) {
	var result []*SortGroupClause
	for _, scl := range sortClause {
		tle, err := sortGroupTLE(scl.TLESortGroupRef, *tlist)
		if err != nil {
			return nil, err
		}
		if tle.ResJunk {
			msg := "for SELECT DISTINCT, ORDER BY expressions must appear in select list"
			if isAgg {
				msg = "in an aggregate with DISTINCT, ORDER BY expressions must appear in argument list"
			}
			return nil, p.errAt(pgerr.InvalidColumnReference, ExprLocation(tle.Expr), "%s", msg)
		}
		c := *scl
		result = append(result, &c)
	}
	for _, tle := range *tlist {
		if tle.ResJunk {
			continue
		}
		var err error
		if result, err = p.addTargetToGroupList(tle, result, *tlist, ExprLocation(tle.Expr)); err != nil {
			return nil, err
		}
	}
	if result == nil {
		if isAgg {
			return nil, p.errAt(pgerr.SyntaxError, -1, "an aggregate with DISTINCT must have at least one argument")
		}
		return nil, p.errAt(pgerr.SyntaxError, -1, "SELECT DISTINCT must have at least one column")
	}
	return result, nil
}

// transformDistinctOnClause is transformDistinctOnClause (parse_clause.c:3069): the DISTINCT ON
// expressions in the order of ORDER BY, which must start with them.
func (p *pstate) transformDistinctOnClause(distinctlist []nodes.Node, tlist *[]*TargetEntry, sortClause []*SortGroupClause) ([]*SortGroupClause, error) {
	var result []*SortGroupClause
	refs := make([]int, len(distinctlist))
	for i, dexpr := range distinctlist {
		tle, err := p.findTargetlistEntrySQL92(dexpr, tlist, ExprKindDistinctOn)
		if err != nil {
			return nil, err
		}
		refs[i] = assignSortGroupRef(tle, *tlist)
	}
	mismatch := func(loc int) error {
		return p.errAt(pgerr.InvalidColumnReference, loc, "SELECT DISTINCT ON expressions must match initial ORDER BY expressions")
	}
	skipped := false
	for _, scl := range sortClause {
		i := slices.Index(refs, scl.TLESortGroupRef)
		switch {
		case i < 0:
			skipped = true
		case skipped:
			return nil, mismatch(rawLoc(distinctlist[i]))
		default:
			c := *scl
			result = append(result, &c)
		}
	}
	for i, dexpr := range distinctlist {
		tle, err := sortGroupTLE(refs[i], *tlist)
		if err != nil {
			return nil, err
		}
		in, err := p.targetIsInSortList(tle, 0, result)
		if err != nil {
			return nil, err
		}
		if in {
			continue
		}
		if skipped {
			return nil, mismatch(rawLoc(dexpr))
		}
		if result, err = p.addTargetToGroupList(tle, result, *tlist, rawLoc(dexpr)); err != nil {
			return nil, err
		}
	}
	return result, nil
}
