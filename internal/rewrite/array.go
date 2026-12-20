package rewrite

import (
	"encoding/hex"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// maxCallElems is the most elements of one pgi call. SQLite allows 1000 arguments to a function
// (SQLITE_LIMIT_FUNCTION_ARG, measured on a pqlite connection): the id and the element type OID take
// two.
const maxCallElems = 998

// chunkElems is the size of the pieces that a constructor with more than maxCallElems elements is
// made of, joined by array_cat.
const chunkElems = 100

// arrayExpr is ARRAY[...] (ExecEvalArrayExpr, execExprInterp.c:3416). A constructor of constants is
// evaluated here and comes out as one blob literal; any other is helper -50, or -51 when the
// elements are arrays, which takes the element type first.
func (e *emitter) arrayExpr(a *analyze.ArrayExpr) (string, error) {
	if err := e.checkType(a.ElemType); err != nil {
		return "", err
	}
	if d, ok := constArray(a); ok {
		return "x'" + hex.EncodeToString(d.([]byte)) + "'", nil
	}
	as, err := e.exprs(a.Elems)
	if err != nil {
		return "", err
	}
	vol := byte('i')
	if isVolatile(a) {
		vol = 'v'
	}
	oid := strconv.Itoa(int(a.ElemType))
	if a.Multidims {
		if len(as) > maxCallElems {
			return "", unsupported("an array constructor of more than " + strconv.Itoa(maxCallElems) + " arrays")
		}
		return call(vol, pgfunc.HelperArrayMD, append([]string{oid}, as...)...), nil
	}
	if len(as) <= maxCallElems {
		return call(vol, pgfunc.HelperArray, append([]string{oid}, as...)...), nil
	}
	// Past the argument limit: pieces of chunkElems elements, joined by array_cat as a balanced tree, so that the
	// nesting that SQLite's parser accepts is not passed and each byte of text is copied O(log n) times.
	var pieces []string
	for len(as) > 0 {
		n := min(chunkElems, len(as))
		pieces = append(pieces, call(vol, pgfunc.HelperArray, append([]string{oid}, as[:n]...)...))
		as = as[n:]
	}
	var cat func(ps []string) string
	cat = func(ps []string) string {
		if len(ps) == 1 {
			return ps[0]
		}
		h := len(ps) / 2
		return call(vol, pgoid.F_ARRAY_CAT, cat(ps[:h]), cat(ps[h:]))
	}
	return cat(pieces), nil
}

// constArray evaluates a constructor whose elements are all constants, or constructors of
// constants, through the helper that would run it. ok is false for any other element, and for a
// constructor that fails, which then fails when the statement runs it, or never.
func constArray(a *analyze.ArrayExpr) (d pgtypes.Datum, ok bool) {
	args := []pgtypes.Datum{int64(a.ElemType)}
	for _, x := range a.Elems {
		var v pgtypes.Datum
		switch x := x.(type) {
		case *analyze.Const:
			if !x.IsNull {
				v = x.Val
			}
		case *analyze.ArrayExpr:
			var sub bool
			if v, sub = constArray(x); !sub {
				return nil, false
			}
		default:
			return nil, false
		}
		args = append(args, v)
	}
	id := int64(pgfunc.HelperArray)
	if a.Multidims {
		id = pgfunc.HelperArrayMD
	}
	d, err := pgfunc.Helper(nil, id, args)
	return d, err == nil
}

// subscriptingRef is a fetch of an element, helper -53, or of a slice, helper -54 (array_get_element and
// array_get_slice). In a slice a bound that is omitted is written as 0 and marked in the first argument.
func (e *emitter) subscriptingRef(s *analyze.SubscriptingRef) (string, error) {
	if err := e.checkType(analyze.ExprType(s.Container)); err != nil {
		return "", err
	}
	arr, err := e.expr(s.Container)
	if err != nil {
		return "", err
	}
	vol := byte('i')
	if isVolatile(s) {
		vol = 'v'
	}
	if len(s.Lower) == 0 {
		subs, err := e.exprs(s.Upper)
		if err != nil {
			return "", err
		}
		return call(vol, pgfunc.HelperArrayElem, append([]string{arr}, subs...)...), nil
	}
	mask := 0
	args := []string{"", arr}
	for i := range s.Upper {
		for j, b := range []analyze.Expr{s.Lower[i], s.Upper[i]} {
			if b == nil {
				mask |= 1 << (2*i + j)
				args = append(args, "0")
				continue
			}
			t, err := e.expr(b)
			if err != nil {
				return "", err
			}
			args = append(args, t)
		}
	}
	args[0] = strconv.Itoa(mask)
	return call(vol, pgfunc.HelperArraySlice, args...), nil
}

// arrayCoerce is ArrayCoerceExpr (ExecEvalArrayCoerce, execExprInterp.c:3641) as helper -52: the
// target element type, the array, and the conversion of one element as steps of four integers,
// innermost first (pgfunc.ArrayStepFunc1 and its kin).
func (e *emitter) arrayCoerce(a *analyze.ArrayCoerceExpr) (string, error) {
	t, err := e.r.Cat.Type(e.ctx, a.ResultType)
	if err != nil {
		return "", err
	}
	if t == nil || t.Elem == 0 {
		return "", unsupported("an array conversion to a type that is not an array")
	}
	if err := e.checkType(t.Elem); err != nil {
		return "", err
	}
	arg, err := e.expr(a.Arg)
	if err != nil {
		return "", err
	}
	var steps [][4]int64 // outermost first
	for x := a.ElemExpr; ; {
		switch n := x.(type) {
		case *analyze.CaseTestExpr:
			args := []string{strconv.Itoa(int(t.Elem)), arg}
			for i := len(steps) - 1; i >= 0; i-- {
				for _, v := range steps[i] {
					args = append(args, strconv.FormatInt(v, 10))
				}
			}
			vol := byte('i')
			if isVolatile(a) {
				vol = 'v'
			}
			return call(vol, pgfunc.HelperArrayCoerce, args...), nil
		case *analyze.RelabelType:
			x = n.Arg
		case *analyze.CollateExpr:
			x = n.Arg
		case *analyze.CoerceViaIO:
			steps = append(steps, [4]int64{pgfunc.ArrayStepIO, int64(analyze.ExprType(n.Arg)), int64(n.ResultType), 0})
			x = n.Arg
		case *analyze.FuncExpr:
			if err := e.checkFunc(n.FuncID); err != nil {
				return "", err
			}
			if len(n.Args) < 1 || len(n.Args) > 3 {
				return "", unsupported("an array conversion by a function of " + strconv.Itoa(len(n.Args)) + " arguments")
			}
			// The typmod and isExplicit arguments are constants (build_coercion_expression, parse_coerce.c:922).
			step := [4]int64{int64(len(n.Args)), int64(n.FuncID)}
			for i, c := range n.Args[1:] {
				k, ok := c.(*analyze.Const)
				if !ok || k.IsNull {
					return "", unsupported("an array conversion by a function with a non-constant argument")
				}
				switch v := k.Val.(type) {
				case int64:
					step[2+i] = v
				case bool:
					if v {
						step[2+i] = 1
					}
				default:
					return "", unsupported("an array conversion by a function with a non-constant argument")
				}
			}
			steps = append(steps, step)
			x = n.Args[0]
		default:
			return "", unsupported("this conversion of array elements")
		}
	}
}

// arraySubLink is ARRAY(sub-select) (ExecScanSubPlan, nodeSubplan.c:358 and :438, which collect the rows with
// accumArrayResultAny and end with makeArrayResultAny): array_agg of the rows of sub, in the order that SQLite
// reads them from the sub-select, with c its output column. No row is the empty array, where array_agg gives NULL.
func (e *emitter) arraySubLink(s *analyze.SubLink, sub, c string) (string, error) {
	elem := analyze.ExprType(s.Subselect.TargetList[0].Expr)
	if err := e.checkType(elem); err != nil {
		return "", err
	}
	oid := strconv.Itoa(int(elem))
	agg := "(SELECT pga(" + strconv.Itoa(pgoid.F_ARRAY_AGG_ANYNONARRAY) + ", " + oid + ", " + c + ") FROM (" + sub + "))"
	return "COALESCE(" + agg + ", " + call('i', pgfunc.HelperArray, oid) + ")", nil
}

// arrayAdd is array_append or array_prepend (array_userfuncs.c:140, :223), which take a NULL array as
// the empty one (fetch_array_arg_replace_nulls) and so need the element type that the value of a NULL
// array does not carry: the NULL becomes the empty array of the type of the element argument.
func (e *emitter) arrayAdd(id uint32, vol byte, args []analyze.Expr) (string, error) {
	arrAt, elemAt := 0, 1
	if id == pgoid.F_ARRAY_PREPEND {
		arrAt, elemAt = 1, 0
	}
	elemType := analyze.ExprType(args[elemAt])
	if err := e.checkType(elemType); err != nil {
		return "", err
	}
	as, err := e.exprs(args)
	if err != nil {
		return "", err
	}
	as[arrAt] = "COALESCE(" + as[arrAt] + ", " + call('i', pgfunc.HelperArray, strconv.Itoa(int(elemType))) + ")"
	return e.apply(id, vol, as...)
}
