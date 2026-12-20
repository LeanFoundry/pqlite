package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// ExprType returns the type OID of e's result: exprType of nodeFuncs.c. nil gives 0.
func ExprType(e Expr) uint32 {
	switch e := e.(type) {
	case nil:
		return 0
	case *Var:
		return e.Type
	case *Const:
		return e.Type
	case *Param:
		return e.Type
	case *SetToDefault:
		return e.Type
	case *FuncExpr:
		return e.ResultType
	case *OpExpr:
		return e.ResultType
	case *DistinctExpr:
		return e.ResultType
	case *NullIfExpr:
		return e.ResultType
	case *ScalarArrayOpExpr, *BoolExpr, *NullTest, *BooleanTest, *JsonIsPredicate:
		return pgoid.BOOLOID
	case *JsonValueExpr:
		return ExprType(e.Formatted)
	case *JsonConstructorExpr:
		return e.Returning.Type
	case *JsonExpr:
		return e.Returning.Type
	case *RelabelType:
		return e.ResultType
	case *CoerceViaIO:
		return e.ResultType
	case *ArrayCoerceExpr:
		return e.ResultType
	case *CoerceToDomain:
		return e.ResultType
	case *CoerceToDomainValue:
		return e.Type
	case *SubscriptingRef:
		return e.ResultType
	case *CollateExpr:
		return ExprType(e.Arg)
	case *CaseExpr:
		return e.Type
	case *CaseTestExpr:
		return e.Type
	case *ArrayExpr:
		return e.ArrayType
	case *CoalesceExpr:
		return e.Type
	case *MinMaxExpr:
		return e.Type
	case *RowExpr:
		return e.RowTypeID
	case *FieldSelect:
		return e.ResultType
	case *SQLValueFunction:
		return e.Type
	case *Aggref:
		return e.Type
	case *MergeSupportFunc:
		return e.Type
	case *GroupingFunc:
		return pgoid.INT4OID
	case *WindowFunc:
		return e.Type
	case *SubLink:
		switch e.Kind {
		case SubLinkExpr:
			return ExprType(e.Subselect.TargetList[0].Expr)
		case SubLinkArray:
			return e.ArrayType
		}
		return pgoid.BOOLOID
	}
	panic("analyze: ExprType: unrecognized node type")
}

// ExprTypMod returns the typmod of e's result, or -1 when it cannot be determined: exprTypmod of
// nodeFuncs.c.
func ExprTypMod(e Expr) int32 {
	switch e := e.(type) {
	case *Var:
		return e.TypMod
	case *Const:
		return e.TypMod
	case *Param:
		return e.TypMod
	case *SetToDefault:
		return e.TypMod
	case *FuncExpr:
		if m, ok := exprIsLengthCoercion(e); ok {
			return m
		}
	case *NullIfExpr:
		// The result is the first argument or NULL.
		return ExprTypMod(e.Args[0])
	case *RelabelType:
		return e.ResultTypMod
	case *ArrayCoerceExpr:
		return e.ResultTypMod
	case *CoerceToDomain:
		return e.ResultTypMod
	case *CoerceToDomainValue:
		return e.TypMod
	case *SubscriptingRef:
		return e.TypMod
	case *CollateExpr:
		return ExprTypMod(e.Arg)
	case *FieldSelect:
		return e.TypMod
	case *JsonValueExpr:
		return ExprTypMod(e.Formatted)
	case *JsonConstructorExpr:
		return e.Returning.TypMod
	case *JsonExpr:
		return e.Returning.TypMod
	case *CaseExpr:
		// All the alternatives must agree on type and typmod.
		if e.Default == nil || ExprType(e.Default) != e.Type {
			return -1
		}
		m := ExprTypMod(e.Default)
		if m < 0 {
			return -1
		}
		for _, w := range e.Whens {
			if ExprType(w.Result) != e.Type || ExprTypMod(w.Result) != m {
				return -1
			}
		}
		return m
	case *CaseTestExpr:
		return e.TypMod
	case *ArrayExpr:
		if len(e.Elems) == 0 {
			return -1
		}
		m := ExprTypMod(e.Elems[0])
		if m < 0 {
			return -1
		}
		common := e.ElemType
		if e.Multidims {
			common = e.ArrayType
		}
		for _, el := range e.Elems {
			if ExprType(el) != common || ExprTypMod(el) != m {
				return -1
			}
		}
		return m
	case *CoalesceExpr:
		return commonTypMod(e.Type, e.Args)
	case *MinMaxExpr:
		return commonTypMod(e.Type, e.Args)
	case *SQLValueFunction:
		return e.TypMod
	case *SubLink:
		if e.Kind == SubLinkExpr || e.Kind == SubLinkArray {
			return ExprTypMod(e.Subselect.TargetList[0].Expr)
		}
	}
	return -1
}

// commonTypMod is the typmod of the arguments of a COALESCE or GREATEST/LEAST if they all have
// type typ and one typmod, else -1.
func commonTypMod(typ uint32, args []Expr) int32 {
	if ExprType(args[0]) != typ {
		return -1
	}
	m := ExprTypMod(args[0])
	if m < 0 {
		return -1
	}
	for _, a := range args[1:] {
		if ExprType(a) != typ || ExprTypMod(a) != m {
			return -1
		}
	}
	return m
}

// exprIsLengthCoercion reports whether e is the application of a type's typmod-coercion
// function, and its typmod: exprIsLengthCoercion of nodeFuncs.c.
func exprIsLengthCoercion(e Expr) (typmod int32, ok bool) {
	f, isFunc := e.(*FuncExpr)
	if !isFunc || f.Format != CoerceExplicitCast && f.Format != CoerceImplicitCast || len(f.Args) < 2 || len(f.Args) > 3 {
		return -1, false
	}
	c, isConst := f.Args[1].(*Const)
	if !isConst || c.Type != pgoid.INT4OID || c.IsNull {
		return -1, false
	}
	v, _ := c.Val.(int64)
	return int32(v), true
}

// ExprCollation returns the collation OID of e's result, 0 if none: exprCollation of nodeFuncs.c.
func ExprCollation(e Expr) uint32 {
	switch e := e.(type) {
	case nil:
		return 0
	case *Var:
		return e.Coll
	case *Const:
		return e.Coll
	case *Param:
		return e.Coll
	case *SetToDefault:
		return e.Coll
	case *FuncExpr:
		return e.Coll
	case *OpExpr:
		return e.Coll
	case *DistinctExpr:
		return e.Coll
	case *NullIfExpr:
		return e.Coll
	case *ScalarArrayOpExpr, *BoolExpr, *NullTest, *BooleanTest, *RowExpr, *JsonIsPredicate:
		// the result is boolean, or a record, which has no collation
		return 0
	case *JsonValueExpr:
		return ExprCollation(e.Formatted)
	case *JsonConstructorExpr:
		if e.Coercion != nil {
			return ExprCollation(e.Coercion)
		}
		return 0
	case *JsonExpr:
		return e.Collation
	case *RelabelType:
		return e.Coll
	case *CoerceViaIO:
		return e.Coll
	case *ArrayCoerceExpr:
		return e.Coll
	case *CoerceToDomain:
		return e.Coll
	case *CoerceToDomainValue:
		return e.Coll
	case *SubscriptingRef:
		return e.Coll
	case *CollateExpr:
		return e.CollOID
	case *CaseExpr:
		return e.Coll
	case *CaseTestExpr:
		return e.Coll
	case *ArrayExpr:
		return e.Coll
	case *CoalesceExpr:
		return e.Coll
	case *MinMaxExpr:
		return e.Coll
	case *FieldSelect:
		return e.Coll
	case *SQLValueFunction:
		// NAME or a type that takes no collation
		if e.Type == pgoid.NAMEOID {
			return pgoid.C_COLLATION_OID
		}
		return 0
	case *Aggref:
		return e.Coll
	case *MergeSupportFunc:
		return e.Coll
	case *GroupingFunc:
		return 0
	case *WindowFunc:
		return e.Coll
	case *SubLink:
		if e.Kind == SubLinkExpr || e.Kind == SubLinkArray {
			return ExprCollation(e.Subselect.TargetList[0].Expr)
		}
		return 0
	}
	panic("analyze: ExprCollation: unrecognized node type")
}

// leftmostLoc is nodeFuncs.c's: the smaller of two locations, ignoring unknown (-1) ones.
func leftmostLoc(a, b int) int {
	switch {
	case a < 0:
		return b
	case b < 0:
		return a
	}
	return min(a, b)
}

// listLocation is exprLocation of a List: the location of the first member that has one.
func listLocation(l []Expr) int {
	for _, e := range l {
		if loc := ExprLocation(e); loc >= 0 {
			return loc
		}
	}
	return -1
}

// ExprLocation returns the byte offset of the leftmost token of e, -1 if unknown: exprLocation of
// nodeFuncs.c. Use it, never the Loc of an infix node, for the position of an error about e.
func ExprLocation(e Expr) int {
	switch e := e.(type) {
	case nil:
		return -1
	case *Var:
		return e.Loc
	case *Const:
		return e.Loc
	case *Param:
		return e.Loc
	case *SetToDefault:
		return e.Loc
	case *FuncExpr:
		return leftmostLoc(e.Loc, listLocation(e.Args))
	case *OpExpr:
		return leftmostLoc(e.Loc, listLocation(e.Args))
	case *DistinctExpr:
		return leftmostLoc(e.Loc, listLocation(e.Args))
	case *NullIfExpr:
		return leftmostLoc(e.Loc, listLocation(e.Args))
	case *ScalarArrayOpExpr:
		return leftmostLoc(e.Loc, listLocation(e.Args))
	case *BoolExpr:
		return leftmostLoc(e.Loc, listLocation(e.Args))
	case *RelabelType:
		return leftmostLoc(e.Loc, ExprLocation(e.Arg))
	case *CoerceViaIO:
		return leftmostLoc(e.Loc, ExprLocation(e.Arg))
	case *ArrayCoerceExpr:
		return leftmostLoc(e.Loc, ExprLocation(e.Arg))
	case *CoerceToDomain:
		return leftmostLoc(e.Loc, ExprLocation(e.Arg))
	case *CoerceToDomainValue:
		return e.Loc
	case *SubscriptingRef:
		// just the location of the container
		return ExprLocation(e.Container)
	case *CollateExpr:
		return ExprLocation(e.Arg)
	case *CaseExpr:
		return e.Loc
	case *CaseTestExpr:
		return -1
	case *ArrayExpr:
		return e.Loc
	case *CoalesceExpr:
		return e.Loc
	case *MinMaxExpr:
		return e.Loc
	case *RowExpr:
		// the location points at ROW or (, which must be leftmost
		return e.Loc
	case *FieldSelect:
		return ExprLocation(e.Arg)
	case *SQLValueFunction:
		return e.Loc
	case *NullTest:
		return leftmostLoc(e.Loc, ExprLocation(e.Arg))
	case *BooleanTest:
		return leftmostLoc(e.Loc, ExprLocation(e.Arg))
	case *JsonValueExpr:
		return ExprLocation(e.Raw)
	case *JsonConstructorExpr:
		return e.Loc
	case *JsonExpr:
		return leftmostLoc(e.Loc, ExprLocation(e.Formatted))
	case *JsonIsPredicate:
		return e.Loc
	case *Aggref:
		return e.Loc
	case *MergeSupportFunc:
		return e.Loc
	case *GroupingFunc:
		return e.Loc
	case *WindowFunc:
		return e.Loc
	case *SubLink:
		return leftmostLoc(ExprLocation(e.TestExpr), e.Loc)
	}
	panic("analyze: ExprLocation: unrecognized node type")
}

// children returns the direct subexpressions of e in evaluation order. A SubLink's sub-SELECT is
// not one: it is a Query.
func children(e Expr) []Expr {
	switch e := e.(type) {
	case *FuncExpr:
		return e.Args
	case *OpExpr:
		return e.Args
	case *DistinctExpr:
		return e.Args
	case *NullIfExpr:
		return e.Args
	case *ScalarArrayOpExpr:
		return e.Args
	case *ArrayExpr:
		return e.Elems
	case *BoolExpr:
		return e.Args
	case *RelabelType:
		return []Expr{e.Arg}
	case *CoerceViaIO:
		return []Expr{e.Arg}
	case *ArrayCoerceExpr:
		return []Expr{e.Arg, e.ElemExpr}
	case *CoerceToDomain:
		return []Expr{e.Arg}
	case *SubscriptingRef:
		// A bound that a slice omits is nil and no child.
		var l []Expr
		for _, b := range slices.Concat(e.Upper, e.Lower) {
			if b != nil {
				l = append(l, b)
			}
		}
		return append(l, e.Container)
	case *CollateExpr:
		return []Expr{e.Arg}
	case *CaseExpr:
		var l []Expr
		if e.Arg != nil {
			l = append(l, e.Arg)
		}
		for _, w := range e.Whens {
			l = append(l, w.Cond, w.Result)
		}
		if e.Default != nil {
			l = append(l, e.Default)
		}
		return l
	case *CoalesceExpr:
		return e.Args
	case *MinMaxExpr:
		return e.Args
	case *RowExpr:
		return e.Args
	case *FieldSelect:
		return []Expr{e.Arg}
	case *NullTest:
		return []Expr{e.Arg}
	case *BooleanTest:
		return []Expr{e.Arg}
	case *JsonValueExpr:
		return []Expr{e.Raw, e.Formatted}
	case *JsonConstructorExpr:
		l := append([]Expr{}, e.Args...)
		if e.Func != nil {
			l = append(l, e.Func)
		}
		if e.Coercion != nil {
			l = append(l, e.Coercion)
		}
		return l
	case *JsonIsPredicate:
		return []Expr{e.Expr}
	case *JsonExpr:
		l := []Expr{e.Formatted, e.PathSpec}
		l = append(l, e.PassingValues...)
		for _, b := range []*JsonBehavior{e.OnEmpty, e.OnError} {
			if b != nil && b.Expr != nil {
				l = append(l, b.Expr)
			}
		}
		return l
	case *Aggref:
		l := append([]Expr{}, e.DirectArgs...)
		for _, a := range e.Args {
			l = append(l, a.Expr)
		}
		if e.Filter != nil {
			l = append(l, e.Filter)
		}
		return l
	case *GroupingFunc:
		return e.Args
	case *WindowFunc:
		l := append([]Expr{}, e.Args...)
		if e.Filter != nil {
			l = append(l, e.Filter)
		}
		return l
	case *SubLink:
		if e.TestExpr != nil {
			return []Expr{e.TestExpr}
		}
	}
	return nil
}

// Walk calls fn on e and, while fn returns true, on each subexpression, parents first. A SubLink's
// sub-SELECT is not one.
func Walk(e Expr, fn func(Expr) bool) {
	if e == nil || !fn(e) {
		return
	}
	for _, c := range children(e) {
		Walk(c, fn)
	}
}

// Volatility returns the worst volatility, 'i' < 's' < 'v', of any function call in e. An
// SQLValueFunction and a Param count as stable.
func Volatility(e Expr) byte {
	worst := byte('i')
	rank := func(v byte) int {
		switch v {
		case 'v':
			return 2
		case 's':
			return 1
		}
		return 0
	}
	Walk(e, func(n Expr) bool {
		var v byte
		switch n := n.(type) {
		case *FuncExpr:
			v = n.Vol
		case *OpExpr:
			v = n.Vol
		case *DistinctExpr:
			v = n.Vol
		case *NullIfExpr:
			v = n.Vol
		case *ScalarArrayOpExpr:
			v = n.Vol
		case *CoerceViaIO:
			v = n.Vol
		case *Param, *SQLValueFunction:
			v = 's'
		case *JsonExpr:
			// A path that is not a constant is mutable, and so is a constant one whose result depends on the
			// settings (contain_mutable_functions_walker, clauses.c:435).
			if jsonExprIsMutable(n) {
				v = 's'
			}
		case *JsonConstructorExpr:
			// The conversion of an argument to json[b] is mutable for a type whose text depends on a setting
			// (contain_mutable_functions_walker, clauses.c:415).
			for _, a := range n.Args {
				if !toJSONIsImmutable(ExprType(a)) {
					v = 's'
				}
			}
		}
		if rank(v) > rank(worst) {
			worst = v
		}
		return true
	})
	return worst
}

// toJSONIsImmutable is to_json_is_immutable and to_jsonb_is_immutable (json.c:709, jsonb.c) for a type that the catalog
// need not be asked about: the types whose output function is immutable. Dates and timestamps, arrays and composite
// values are not, and neither is a type that is not built in, a domain included, which the real functions see
// through.
func toJSONIsImmutable(typ uint32) bool {
	switch typ {
	case pgoid.BOOLOID, pgoid.JSONOID, pgoid.JSONBOID, pgoid.INT2OID, pgoid.INT4OID, pgoid.INT8OID, pgoid.OIDOID,
		pgoid.FLOAT4OID, pgoid.FLOAT8OID, pgoid.NUMERICOID, pgoid.TEXTOID, pgoid.VARCHAROID, pgoid.BPCHAROID,
		pgoid.NAMEOID, pgoid.CHAROID, pgoid.UUIDOID, pgoid.TIMEOID, pgoid.TIMETZOID, pgoid.INETOID, pgoid.CIDROID,
		pgoid.BITOID, pgoid.VARBITOID, pgoid.XMLOID, pgoid.UNKNOWNOID:
		return true
	}
	return false
}

// jsonExprIsMutable is the JsonExpr case of contain_mutable_functions_walker (clauses.c:435): jspIsMutable of the path.
func jsonExprIsMutable(x *JsonExpr) bool {
	c, ok := x.PathSpec.(*Const)
	if !ok {
		return true
	}
	if c.IsNull {
		return false
	}
	text, ok := c.Val.(string)
	if !ok {
		return true
	}
	path, err := pgjsonpath.Parse(text)
	if err != nil {
		return true
	}
	types := make([]uint32, len(x.PassingValues))
	for i, v := range x.PassingValues {
		types[i] = ExprType(v)
	}
	return pgjsonpath.IsMutable(path, x.PassingNames, types)
}
