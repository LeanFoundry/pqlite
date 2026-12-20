package analyze

import (
	"math"
	"reflect"
)

// exprEqual is equal() of equalfuncs.c for the expression nodes: both nil, or two trees of the same
// node types and values. Locations, varnosyn and varattnosyn, and the CoercionForm of a coercion
// do not count, and an operator function OID of zero on either side equals any; varnullingrels
// does count. A nil slice equals an empty one. A Const's datum is compared bit for bit.
func exprEqual(a, b Expr) bool { return equalTrees(a, b, false) }

// equalTrees is exprEqual; with expanded it also ignores how a function call was written (FuncExpr Defaulted, ArgNums and
// Positional), which is the equality of trees after the planner has expanded named and default arguments.
func equalTrees(a, b Expr, expanded bool) bool {
	return valueEqual(reflect.ValueOf(a), reflect.ValueOf(b), expanded)
}

// rawEqual is equal() of two raw parse trees from the parser, with the same rules as exprEqual: where the
// tokens stood does not count.
func rawEqual(a, b any) bool { return valueEqual(reflect.ValueOf(a), reflect.ValueOf(b), false) }

var coercionFormType = reflect.TypeFor[CoercionForm]()

func valueEqual(a, b reflect.Value, expanded bool) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Interface, reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return valueEqual(a.Elem(), b.Elem(), expanded)
	case reflect.Struct:
		t := a.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			switch {
			case f.Name == "Loc" || f.Name == "OpLoc" || f.Name == "RTSyn" || f.Name == "AttSyn" || f.Type == coercionFormType:
				continue
			case expanded && (f.Name == "Defaulted" || f.Name == "ArgNums" || f.Name == "Positional"):
				continue
			case f.Name == "OpFuncID" && (a.Field(i).Uint() == 0 || b.Field(i).Uint() == 0):
				continue
			}
			if !valueEqual(a.Field(i), b.Field(i), expanded) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !valueEqual(a.Index(i), b.Index(i), expanded) {
				return false
			}
		}
		return true
	case reflect.Float32, reflect.Float64:
		return math.Float64bits(a.Float()) == math.Float64bits(b.Float())
	case reflect.Bool:
		return a.Bool() == b.Bool()
	case reflect.String:
		return a.String() == b.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return a.Int() == b.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return a.Uint() == b.Uint()
	}
	panic("analyze: exprEqual: unsupported kind " + a.Kind().String())
}

// ExprEqual is exprEqual after the expansion of arguments, for the packages that match an expression with a stored
// one (ON CONFLICT inference matches what the planner has expanded).
func ExprEqual(a, b Expr) bool { return equalTrees(a, b, true) }
