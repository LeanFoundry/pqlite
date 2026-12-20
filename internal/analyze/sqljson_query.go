package analyze

import (
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// JSON_EXISTS, JSON_QUERY and JSON_VALUE: transformJsonFuncExpr and its helpers (parse_expr.c:4303-5010).

// transformJsonFuncExpr is transformJsonFuncExpr (parse_expr.c:4303).
func (p *pstate) transformJsonFuncExpr(f *nodes.JsonFuncExpr) (Expr, error) {
	var funcName string
	var defaultFormat byte
	var op byte
	switch f.Op {
	case nodes.JSON_EXISTS_OP:
		funcName, defaultFormat, op = "JSON_EXISTS", JsonFormatDefault, JsonOpExists
	case nodes.JSON_QUERY_OP:
		funcName, defaultFormat, op = "JSON_QUERY", JsonFormatJSONB, JsonOpQuery
	case nodes.JSON_VALUE_OP:
		funcName, defaultFormat, op = "JSON_VALUE", JsonFormatDefault, JsonOpValue
	case nodes.JSON_TABLE_OP:
		funcName, defaultFormat, op = "JSON_TABLE", JsonFormatJSONB, JsonOpTable
	}

	// Even though the syntax allows it, FORMAT JSON in RETURNING is meaningless except for JSON_QUERY().
	if f.Output != nil && f.Op != nodes.JSON_QUERY_OP && f.Output.Returning != nil {
		if format := jsonFormatOf(f.Output.Returning.Format); format.Type != JsonFormatDefault || format.Encoding != JsonEncDefault {
			return nil, p.errAt(pgerr.SyntaxError, format.Loc, "cannot specify FORMAT JSON in RETURNING clause of %s()", funcName)
		}
	}
	if err := p.checkJsonBehaviors(f, funcName); err != nil {
		return nil, err
	}

	x := &JsonExpr{Op: op, ColumnName: f.ColumnName, Loc: f.Loc.Start}

	// jsonpath can only handle jsonb documents, so the context item is converted if it is not jsonb.
	var err error
	var domain uint32 // the domain over integer that an EXISTS column returns
	if x.Formatted, err = p.transformJsonValueExpr(funcName, f.ContextItem, defaultFormat, pgoid.JSONBOID, false); err != nil {
		return nil, err
	}
	x.Format = jsonFormatOf(f.ContextItem.Format)

	path, err := p.transformExpr(f.Pathspec)
	if err != nil {
		return nil, err
	}
	pathType, pathLoc := ExprType(path), ExprLocation(path)
	if x.PathSpec, err = p.coerceToTargetType(path, pathType, pgoid.JSONPATHOID, -1, coerceExplicit, CoerceImplicitCast, pathLoc); err != nil {
		return nil, err
	}
	if x.PathSpec == nil {
		name, err := p.typeName(pathType)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, pathLoc, "JSON path expression must be of type %s, not of type %s", "jsonpath", name)
	}

	// The PASSING arguments.
	if f.Passing != nil {
		for _, it := range f.Passing.Items {
			arg := it.(*nodes.JsonArgument)
			v, err := p.transformJsonValueExpr(funcName, arg.Val, JsonFormatJSONB, 0, true)
			if err != nil {
				return nil, err
			}
			x.PassingValues = append(x.PassingValues, v)
			x.PassingNames = append(x.PassingNames, arg.Name)
		}
	}

	if x.Returning, err = p.transformJsonOutput(f.Output, false); err != nil {
		return nil, err
	}
	ret := x.Returning
	typcoll := func() (uint32, error) {
		t, err := p.typeRow(ret.Type)
		if err != nil {
			return 0, err
		}
		return t.Collation, nil
	}

	switch op {
	case JsonOpExists:
		if ret.Type == 0 { // JSON_EXISTS returns boolean by default
			ret.Type, ret.TypMod, x.Collation = pgoid.BOOLOID, -1, 0
		}
		// JSON_TABLE() COLUMNS can specify a non-boolean type.
		if ret.Type != pgoid.BOOLOID {
			x.UseJSONCoercion = true
			// A domain over integer takes the cast of the boolean as its base type does (ExecInitJsonExpr tests
			// getBaseType), and then its constraints are checked: the call gives the base type under a CoerceToDomain.
			base, baseTypmod, err := p.baseTypeAndTypmod(ret.Type, ret.TypMod)
			if err != nil {
				return nil, err
			}
			if base == pgoid.INT4OID && base != ret.Type {
				domain, ret.Type, ret.TypMod = ret.Type, base, baseTypmod
			}
		}
		if x.OnError, err = p.transformJsonBehavior(x, f.OnError, JsonBehFalse, ret); err != nil {
			return nil, err
		}
	case JsonOpTable:
		if ret.Type == 0 {
			ret.Type, ret.TypMod = ExprType(x.Formatted), -1
		}
		if x.Collation, err = typcoll(); err != nil {
			return nil, err
		}
		// ON ERROR is EMPTY ARRAY unless it is given; ON EMPTY is for the columns.
		if x.OnError, err = p.transformJsonBehavior(x, f.OnError, JsonBehEmptyArray, ret); err != nil {
			return nil, err
		}
	case JsonOpQuery:
		if ret.Type == 0 { // JSON_QUERY returns jsonb by default
			ret.Type, ret.TypMod = pgoid.JSONBOID, -1
		}
		if err := p.checkJsonReturning(ret.Type, f.Loc.Start, true); err != nil {
			return nil, err
		}
		if x.Collation, err = typcoll(); err != nil {
			return nil, err
		}
		// Quotes on scalar strings stay unless OMIT QUOTES is given.
		x.OmitQuotes = f.Quotes == nodes.JS_QUOTES_OMIT
		x.Wrapper = byte(f.Wrapper)
		if ret.Type != pgoid.JSONBOID || x.OmitQuotes {
			x.UseJSONCoercion = true
		}
		if x.OnEmpty, err = p.transformJsonBehavior(x, f.OnEmpty, JsonBehNull, ret); err != nil {
			return nil, err
		}
		if x.OnError, err = p.transformJsonBehavior(x, f.OnError, JsonBehNull, ret); err != nil {
			return nil, err
		}
	case JsonOpValue:
		if ret.Type == 0 { // JSON_VALUE returns text by default
			ret.Type, ret.TypMod = pgoid.TEXTOID, -1
		}
		if err := p.checkJsonReturning(ret.Type, f.Loc.Start, false); err != nil {
			return nil, err
		}
		if x.Collation, err = typcoll(); err != nil {
			return nil, err
		}
		// transformJsonOutput assumed the output to be jsonb.
		ret.Format.Type, ret.Format.Encoding = JsonFormatDefault, JsonEncDefault
		x.OmitQuotes = true // scalar strings never keep their quotes
		if ret.Type != pgoid.TEXTOID {
			x.UseIOCoercion = true
		}
		if x.OnEmpty, err = p.transformJsonBehavior(x, f.OnEmpty, JsonBehNull, ret); err != nil {
			return nil, err
		}
		if x.OnError, err = p.transformJsonBehavior(x, f.OnError, JsonBehNull, ret); err != nil {
			return nil, err
		}
	}
	if domain != 0 {
		return p.coerceToDomain(x, ret.Type, ret.TypMod, domain, coerceImplicit, CoerceImplicitCast, f.Loc.Start, false)
	}
	return x, nil
}

// checkJsonReturning refuses the RETURNING types that pqlite does not convert a result to: a domain, and for
// JSON_QUERY (whose result json_populate_type converts) an array or a composite type.
func (p *pstate) checkJsonReturning(typ uint32, loc int, populate bool) error {
	t, err := p.typeRow(typ)
	if err != nil {
		return err
	}
	if t.Typtype == 'd' || (populate && (t.Category == 'A' || t.Typtype == 'c' || typ == pgoid.RECORDOID)) {
		name, err := p.typeName(typ)
		if err != nil {
			return err
		}
		return p.unsupported(loc, "RETURNING %s in SQL/JSON functions", name)
	}
	return nil
}

// checkJsonBehaviors is the check of the behaviors that transformJsonFuncExpr makes before it transforms anything: the
// quotes, and which behaviors the function takes.
func (p *pstate) checkJsonBehaviors(f *nodes.JsonFuncExpr, funcName string) error {
	bad := func(b *nodes.JsonBehavior, clause, onlyQuery, onlyColumn string) error {
		if f.ColumnName != "" {
			e := p.errAt(pgerr.SyntaxError, b.Loc.Start, "invalid %s behavior for column \"%s\"", clause, f.ColumnName)
			e.Detail = fmt.Sprintf(onlyColumn, clause)
			return e
		}
		e := p.errAt(pgerr.SyntaxError, b.Loc.Start, "invalid %s behavior", clause)
		e.Detail = fmt.Sprintf(onlyQuery, clause, funcName+"()")
		return e
	}
	if f.Op == nodes.JSON_QUERY_OP {
		if f.Quotes == nodes.JS_QUOTES_OMIT && (f.Wrapper == nodes.JSW_CONDITIONAL || f.Wrapper == nodes.JSW_UNCONDITIONAL) {
			return p.errAt(pgerr.SyntaxError, f.Loc.Start, "SQL/JSON QUOTES behavior must not be specified when WITH WRAPPER is used")
		}
		for _, c := range []struct {
			b      *nodes.JsonBehavior
			clause string
		}{{f.OnEmpty, "ON EMPTY"}, {f.OnError, "ON ERROR"}} {
			if c.b == nil {
				continue
			}
			switch c.b.Btype {
			case nodes.JSON_BEHAVIOR_ERROR, nodes.JSON_BEHAVIOR_NULL, nodes.JSON_BEHAVIOR_EMPTY, nodes.JSON_BEHAVIOR_EMPTY_ARRAY,
				nodes.JSON_BEHAVIOR_EMPTY_OBJECT, nodes.JSON_BEHAVIOR_DEFAULT:
			default:
				return bad(c.b, c.clause, "Only ERROR, NULL, EMPTY ARRAY, EMPTY OBJECT, or DEFAULT expression is allowed in %s for %s.",
					"Only ERROR, NULL, EMPTY ARRAY, EMPTY OBJECT, or DEFAULT expression is allowed in %s for formatted columns.")
			}
		}
	}
	if f.Op == nodes.JSON_EXISTS_OP && f.OnError != nil {
		switch f.OnError.Btype {
		case nodes.JSON_BEHAVIOR_ERROR, nodes.JSON_BEHAVIOR_TRUE, nodes.JSON_BEHAVIOR_FALSE, nodes.JSON_BEHAVIOR_UNKNOWN:
		default:
			return bad(f.OnError, "ON ERROR", "Only ERROR, TRUE, FALSE, or UNKNOWN is allowed in %s for %s.",
				"Only ERROR, TRUE, FALSE, or UNKNOWN is allowed in %s for EXISTS columns.")
		}
	}
	if f.Op == nodes.JSON_VALUE_OP {
		for _, c := range []struct {
			b      *nodes.JsonBehavior
			clause string
		}{{f.OnEmpty, "ON EMPTY"}, {f.OnError, "ON ERROR"}} {
			if c.b == nil {
				continue
			}
			switch c.b.Btype {
			case nodes.JSON_BEHAVIOR_ERROR, nodes.JSON_BEHAVIOR_NULL, nodes.JSON_BEHAVIOR_DEFAULT:
			default:
				return bad(c.b, c.clause, "Only ERROR, NULL, or DEFAULT expression is allowed in %s for %s.",
					"Only ERROR, NULL, or DEFAULT expression is allowed in %s for scalar columns.")
			}
		}
	}
	return nil
}

// validJsonBehaviorDefaultExpr is ValidJsonBehaviorDefaultExpr (parse_expr.c:4718): a constant, a function call or an
// operator, under any coercions.
func validJsonBehaviorDefaultExpr(e Expr) bool {
	switch n := e.(type) {
	case *Const, *FuncExpr, *OpExpr:
		return true
	case *CoerceViaIO:
		return validJsonBehaviorDefaultExpr(n.Arg)
	case *CoerceToDomain:
		return validJsonBehaviorDefaultExpr(n.Arg)
	case *ArrayCoerceExpr:
		return validJsonBehaviorDefaultExpr(n.Arg)
	case *RelabelType:
		return validJsonBehaviorDefaultExpr(n.Arg)
	case *CollateExpr:
		return validJsonBehaviorDefaultExpr(n.Arg)
	}
	return false
}

// expressionReturnsSet is expression_returns_set: a call of a function that returns a set.
func expressionReturnsSet(e Expr) bool {
	found := false
	Walk(e, func(n Expr) bool {
		switch n := n.(type) {
		case *FuncExpr:
			found = found || n.RetSet
		case *OpExpr:
			found = found || n.RetSet
		}
		return !found
	})
	return found
}

// jsonBehaviorConst is GetJsonBehaviorConst (parse_expr.c:4954): the value of a behavior that is not ERROR or DEFAULT.
func (p *pstate) jsonBehaviorConst(btype byte, loc int) (Expr, error) {
	switch btype {
	case JsonBehEmptyArray:
		return p.jsonbConst("[]", loc)
	case JsonBehEmptyObject:
		return p.jsonbConst("{}", loc)
	case JsonBehTrue, JsonBehFalse:
		c := makeBoolConst(btype == JsonBehTrue, false)
		c.Loc = loc
		return c, nil
	}
	// NULL, UNKNOWN and EMPTY are a NULL of type integer.
	return &Const{Type: pgoid.INT4OID, TypMod: -1, IsNull: true, Loc: loc}, nil
}

// jsonbConst is a constant of type jsonb that reads text.
func (p *pstate) jsonbConst(text string, loc int) (*Const, error) {
	pt, ok, err := p.Cat.ValueCodec(p.ctx, pgoid.JSONBOID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, p.unsupported(loc, "type jsonb")
	}
	val, err := pt.In(text, -1, p.Env)
	if err != nil {
		return nil, err
	}
	return &Const{Type: pgoid.JSONBOID, TypMod: -1, Val: val, Loc: loc}, nil
}

// transformJsonBehavior is transformJsonBehavior (parse_expr.c:4752): the behavior with its value converted to the
// RETURNING type, or marked to be converted when it is used.
func (p *pstate) transformJsonBehavior(x *JsonExpr, behavior *nodes.JsonBehavior, defaultBehavior byte, returning *JsonReturning) (*JsonBehavior, error) {
	btype := defaultBehavior
	var expr Expr
	var err error
	coerceAtRuntime := false
	loc := -1
	if behavior != nil {
		btype, loc = byte(behavior.Btype), behavior.Loc.Start
		if btype == JsonBehDefault {
			if expr, err = p.transformExpr(behavior.Expr); err != nil {
				return nil, err
			}
			at := ExprLocation(expr)
			if !validJsonBehaviorDefaultExpr(expr) {
				return nil, p.errAt(pgerr.DatatypeMismatch, at, "can only specify a constant, non-aggregate function, or operator expression for DEFAULT")
			}
			if containsVars(expr) {
				return nil, p.errAt(pgerr.DatatypeMismatch, at, "DEFAULT expression must not contain column references")
			}
			if expressionReturnsSet(expr) {
				return nil, p.errAt(pgerr.DatatypeMismatch, at, "DEFAULT expression must not return a set")
			}
			// A DEFAULT whose collation differs from the result collation of the RETURNING clause is refused.
			target, exprcoll := x.Collation, ExprCollation(expr)
			if exprcoll == 0 {
				t, err := p.typeRow(ExprType(expr))
				if err != nil {
					return nil, err
				}
				exprcoll = t.Collation
			}
			if target != 0 && exprcoll != 0 && target != exprcoll {
				a, err := p.CollationName(p.ctx, exprcoll)
				if err != nil {
					return nil, err
				}
				b, err := p.CollationName(p.ctx, target)
				if err != nil {
					return nil, err
				}
				e := p.errAt(pgerr.CollationMismatch, at, "collation of DEFAULT expression conflicts with RETURNING clause")
				e.Detail = fmt.Sprintf("\"%s\" versus \"%s\"", a, b)
				return nil, e
			}
		}
	}
	if expr == nil && btype != JsonBehError {
		if expr, err = p.jsonBehaviorConst(btype, loc); err != nil {
			return nil, err
		}
	}

	// Convert the value if needed: at run time (json_populate_type) when it is NULL, jsonb or boolean, unless the
	// target is an integer, where the boolean has a cast; else by a cast, which must exist. A RETURNING type with a
	// typmod needs the cast to enforce it, except for NULL.
	if expr != nil {
		c, isConst := expr.(*Const)
		isNull := isConst && c.IsNull
		if ExprType(expr) != returning.Type || (returning.TypMod >= 0 && !isNull) {
			base, err := p.getBaseType(returning.Type)
			if err != nil {
				return nil, err
			}
			if isNull || ExprType(expr) == pgoid.JSONBOID || (ExprType(expr) == pgoid.BOOLOID && base != pgoid.INT4OID) {
				coerceAtRuntime = true
				// json_populate_type wants a jsonb: the boolean becomes one.
				if ExprType(expr) == pgoid.BOOLOID {
					text := "false"
					if btype == JsonBehTrue {
						text = "true"
					}
					if expr, err = p.jsonbConst(text, ExprLocation(expr)); err != nil {
						return nil, err
					}
				}
			} else {
				cat, _, err := p.typeCategory(returning.Type)
				if err != nil {
					return nil, err
				}
				// An assignment cast for a string type makes a value that is too long an error and not a truncation.
				ctx := coerceExplicit
				if cat == typCategoryString || cat == 'V' {
					ctx = coerceAssignment
				}
				coerced, err := p.coerceToTargetType(expr, ExprType(expr), returning.Type, returning.TypMod, ctx, CoerceExplicitCast, ExprLocation(expr))
				if err != nil {
					return nil, err
				}
				if coerced == nil {
					a, err := p.typeName(ExprType(expr))
					if err != nil {
						return nil, err
					}
					b, err := p.typeName(returning.Type)
					if err != nil {
						return nil, err
					}
					e := p.errAt(pgerr.CannotCoerce, ExprLocation(expr), "cannot cast behavior expression of type %s to %s", a, b)
					if btype == JsonBehDefault {
						e.Hint = fmt.Sprintf("You will need to explicitly cast the expression to type %s.", b)
					}
					return nil, e
				}
				expr = coerced
			}
		}
	}
	return &JsonBehavior{Type: btype, Expr: expr, Coerce: coerceAtRuntime, Loc: loc}, nil
}
