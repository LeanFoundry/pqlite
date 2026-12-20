package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The SQL/JSON constructors and the IS JSON predicate: transformJsonValueExpr to transformJsonSerializeExpr of
// parse_expr.c (:3308-4220).

// typCategoryString is TYPCATEGORY_STRING.
const typCategoryString = 'S'

// jsonFormatOf is the format of a parse node as the typed tree keeps it; a missing one is the default format.
func jsonFormatOf(f *nodes.JsonFormat) *JsonFormat {
	if f == nil {
		return &JsonFormat{Type: JsonFormatDefault, Loc: -1}
	}
	return &JsonFormat{Type: byte(f.FormatType), Encoding: byte(f.Encoding), Loc: f.Loc.Start}
}

// transformJsonExpr transforms the SQL/JSON expressions that make a value: the constructors and IS JSON.
func (p *pstate) transformJsonExpr(n nodes.Node) (Expr, error) {
	switch n := n.(type) {
	case *nodes.JsonObjectConstructor:
		return p.transformJsonObjectConstructor(n)
	case *nodes.JsonArrayConstructor:
		return p.transformJsonArrayConstructor(n)
	case *nodes.JsonArrayQueryConstructor:
		return p.transformJsonArrayQueryConstructor(n)
	case *nodes.JsonObjectAgg:
		return p.transformJsonObjectAgg(n)
	case *nodes.JsonArrayAgg:
		return p.transformJsonArrayAgg(n)
	case *nodes.JsonParseExpr:
		return p.transformJsonParseExpr(n)
	case *nodes.JsonScalarExpr:
		return p.transformJsonScalarExpr(n)
	case *nodes.JsonSerializeExpr:
		return p.transformJsonSerializeExpr(n)
	case *nodes.JsonIsPredicate:
		return p.transformJsonIsPredicate(n)
	}
	return nil, p.unsupported(-1, "%T", n)
}

// jsonFuncExpr is makeFuncExpr for a call that the transformation makes: the function's volatility comes from the
// catalog.
func (p *pstate) jsonFuncExpr(funcID, resultType uint32, args []Expr, loc int) (Expr, error) {
	proc, err := p.Cat.Proc(p.ctx, funcID)
	if err != nil {
		return nil, err
	}
	if proc == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", funcID)
	}
	return &FuncExpr{FuncID: funcID, ResultType: resultType, Format: CoerceExplicitCall, Args: args, Vol: proc.Volatile, Loc: loc}, nil
}

// jsonEncodingConst is getJsonEncodingConst (parse_expr.c:3249): the name of the encoding of a format, UTF8 by default.
func jsonEncodingConst(f *JsonFormat) *Const {
	enc := JsonEncUTF8
	if f != nil && f.Type != JsonFormatDefault && f.Encoding != JsonEncDefault {
		enc = f.Encoding
	}
	name := "UTF8"
	switch enc {
	case JsonEncUTF16:
		name = "UTF16"
	case JsonEncUTF32:
		name = "UTF32"
	}
	return &Const{Type: pgoid.NAMEOID, TypMod: -1, Val: name, Loc: -1}
}

// jsonByteaToText is makeJsonByteaToTextConversion (parse_expr.c:3287): convert_from of the bytea in the encoding of the format.
func (p *pstate) jsonByteaToText(e Expr, f *JsonFormat, loc int) (Expr, error) {
	return p.jsonFuncExpr(pgoid.F_CONVERT_FROM, pgoid.TEXTOID, []Expr{e, jsonEncodingConst(f)}, loc)
}

// transformJsonValueExpr is transformJsonValueExpr (parse_expr.c:3310): the value of a constructor argument, read with
// its FORMAT clause or the default format, converted to target if one is given. The result is the expression itself
// when no conversion is needed, else a JsonValueExpr that holds both. isarg is for a PASSING argument, which stays in
// its own type where jsonpath takes it (GetJsonPathVar and JsonItemFromDatum).
func (p *pstate) transformJsonValueExpr(construct string, ve *nodes.JsonValueExpr, defaultFormat byte, target uint32, isarg bool) (Expr, error) {
	expr, err := p.transformExpr(ve.RawExpr)
	if err != nil {
		return nil, err
	}
	if ExprType(expr) == pgoid.UNKNOWNOID {
		if expr, err = p.coerceToSpecificType(expr, pgoid.TEXTOID, "text", construct); err != nil {
			return nil, err
		}
	}
	raw := expr
	exprtype := ExprType(expr)
	loc := ExprLocation(expr)
	cat, _, err := p.typeCategory(exprtype)
	if err != nil {
		return nil, err
	}
	written := jsonFormatOf(ve.Format)
	var format byte
	switch {
	case written.Type != JsonFormatDefault:
		if written.Encoding != JsonEncDefault && exprtype != pgoid.BYTEAOID {
			return nil, p.errAt(pgerr.DatatypeMismatch, written.Loc, "JSON ENCODING clause is only allowed for bytea input type")
		}
		if exprtype == pgoid.JSONOID || exprtype == pgoid.JSONBOID {
			format = JsonFormatDefault // do not format json[b] types
		} else {
			format = written.Type
		}
	case isarg:
		switch exprtype {
		case pgoid.BOOLOID, pgoid.NUMERICOID, pgoid.INT2OID, pgoid.INT4OID, pgoid.INT8OID, pgoid.FLOAT4OID, pgoid.FLOAT8OID,
			pgoid.TEXTOID, pgoid.VARCHAROID, pgoid.DATEOID, pgoid.TIMEOID, pgoid.TIMETZOID, pgoid.TIMESTAMPOID, pgoid.TIMESTAMPTZOID:
			return expr, nil
		}
		if cat == typCategoryString {
			return expr, nil
		}
		format = defaultFormat
	case exprtype == pgoid.JSONOID || exprtype == pgoid.JSONBOID:
		format = JsonFormatDefault
	default:
		format = defaultFormat
	}
	if format == JsonFormatDefault && (target == 0 || exprtype == target) {
		return expr, nil
	}
	onlyCast := target != 0
	if !isarg && !onlyCast && exprtype != pgoid.BYTEAOID && cat != typCategoryString {
		msg := "cannot use non-string types with explicit FORMAT JSON clause"
		if written.Type == JsonFormatDefault {
			msg = "cannot use non-string types with implicit FORMAT JSON clause"
		}
		at := loc
		if written.Loc >= 0 {
			at = written.Loc
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, at, "%s", msg)
	}
	// Convert encoded JSON text from bytea.
	if format == JsonFormatJSON && exprtype == pgoid.BYTEAOID {
		if expr, err = p.jsonByteaToText(expr, written, loc); err != nil {
			return nil, err
		}
		exprtype = pgoid.TEXTOID
	}
	if target == 0 {
		target = pgoid.JSONOID
		if format == JsonFormatJSONB {
			target = pgoid.JSONBOID
		}
	}
	coerced, err := p.coerceToTargetType(expr, exprtype, target, -1, coerceExplicit, CoerceExplicitCast, loc)
	if err != nil {
		return nil, err
	}
	if coerced == nil {
		// If coercion failed, use to_json()/to_jsonb(), unless the caller asked for a cast.
		if onlyCast {
			a, err := p.typeName(exprtype)
			if err != nil {
				return nil, err
			}
			b, err := p.typeName(target)
			if err != nil {
				return nil, err
			}
			return nil, p.errAt(pgerr.CannotCoerce, loc, "cannot cast type %s to %s", a, b)
		}
		fn := uint32(pgoid.F_TO_JSON)
		if target != pgoid.JSONOID {
			fn = pgoid.F_TO_JSONB
		}
		if coerced, err = p.jsonFuncExpr(fn, target, []Expr{expr}, loc); err != nil {
			return nil, err
		}
	}
	if coerced == expr {
		return raw, nil
	}
	return &JsonValueExpr{Raw: raw, Formatted: coerced, Format: written}, nil
}

// checkJsonOutputFormat is checkJsonOutputFormat (parse_expr.c:3478): the format of RETURNING against the type.
func (p *pstate) checkJsonOutputFormat(f *JsonFormat, target uint32, allowFormatForNonStrings bool) error {
	if !allowFormatForNonStrings && f.Type != JsonFormatDefault &&
		target != pgoid.BYTEAOID && target != pgoid.JSONOID && target != pgoid.JSONBOID {
		cat, _, err := p.typeCategory(target)
		if err != nil {
			return err
		}
		if cat != typCategoryString {
			return p.errAt(pgerr.FeatureNotSupported, f.Loc, "cannot use JSON format with non-string output types")
		}
	}
	if f.Type == JsonFormatJSON {
		enc := f.Encoding
		if enc == JsonEncDefault {
			enc = JsonEncUTF8
		}
		if target != pgoid.BYTEAOID && f.Encoding != JsonEncDefault {
			return p.errAt(pgerr.FeatureNotSupported, f.Loc, "cannot set JSON encoding for non-bytea output types")
		}
		if enc != JsonEncUTF8 {
			e := p.errAt(pgerr.FeatureNotSupported, f.Loc, "unsupported JSON encoding")
			e.Hint = "Only UTF8 JSON encoding is supported."
			return e
		}
	}
	return nil
}

// transformJsonOutput is transformJsonOutput (parse_expr.c:3532): the type and format of a RETURNING clause; with none the
// type is 0 for the caller to settle.
func (p *pstate) transformJsonOutput(out *nodes.JsonOutput, allowFormat bool) (*JsonReturning, error) {
	if out == nil {
		return &JsonReturning{Format: &JsonFormat{Type: JsonFormatDefault, Loc: -1}, TypMod: -1}, nil
	}
	var f *nodes.JsonFormat
	if out.Returning != nil {
		f = out.Returning.Format
	}
	ret := &JsonReturning{Format: jsonFormatOf(f)}
	var err error
	if ret.Type, ret.TypMod, err = p.typenameType(out.TypeName); err != nil {
		return nil, err
	}
	if out.TypeName.Setof {
		return nil, p.errAt(pgerr.FeatureNotSupported, -1, "returning SETOF types is not supported in SQL/JSON functions")
	}
	t, err := p.typeRow(ret.Type)
	if err != nil {
		return nil, err
	}
	if t.Typtype == 'p' {
		return nil, p.errAt(pgerr.FeatureNotSupported, -1, "returning pseudo-types is not supported in SQL/JSON functions")
	}
	if ret.Format.Type == JsonFormatDefault {
		// JSONB format when returning jsonb, or JSON format otherwise.
		ret.Format.Type = JsonFormatJSON
		if ret.Type == pgoid.JSONBOID {
			ret.Format.Type = JsonFormatJSONB
		}
	} else if err := p.checkJsonOutputFormat(ret.Format, ret.Type, allowFormat); err != nil {
		return nil, err
	}
	return ret, nil
}

// transformJsonConstructorOutput is transformJsonConstructorOutput (parse_expr.c:3585): the RETURNING of a constructor, which
// is jsonb if an argument is jsonb and json else.
func (p *pstate) transformJsonConstructorOutput(out *nodes.JsonOutput, args []Expr) (*JsonReturning, error) {
	ret, err := p.transformJsonOutput(out, true)
	if err != nil {
		return nil, err
	}
	if ret.Type != 0 {
		return ret, nil
	}
	ret.Type, ret.Format.Type, ret.TypMod = pgoid.JSONOID, JsonFormatJSON, -1 // TEXT is the default by the standard, but PostgreSQL returns json
	for _, a := range args {
		if ExprType(a) == pgoid.JSONBOID {
			ret.Type, ret.Format.Type = pgoid.JSONBOID, JsonFormatJSONB
			break
		}
	}
	return ret, nil
}

// coerceJsonFuncExpr is coerceJsonFuncExpr (parse_expr.c:3616): a json[b] value converted to the RETURNING type. With
// reportError unset a conversion that does not exist gives nil.
func (p *pstate) coerceJsonFuncExpr(e Expr, ret *JsonReturning, reportError bool) (Expr, error) {
	exprtype := ExprType(e)
	if ret.Type == 0 || ret.Type == exprtype {
		return e, nil
	}
	loc := ExprLocation(e)
	if loc < 0 {
		loc = ret.Format.Loc
	}
	// RETURNING bytea FORMAT json: the text encoded with convert_to.
	if ret.Format.Type == JsonFormatJSON && ret.Type == pgoid.BYTEAOID {
		text, err := p.coerceToSpecificType(e, pgoid.TEXTOID, "text", "JSON_FUNCTION")
		if err != nil {
			return nil, err
		}
		return p.jsonFuncExpr(pgoid.F_CONVERT_TO, pgoid.BYTEAOID, []Expr{text, jsonEncodingConst(ret.Format)}, loc)
	}
	// Anything else by an assignment cast, which gives the jsonb value to any string type; the length of the type
	// is then applied as for an implicit coercion.
	res, err := p.coerceToTargetType(e, exprtype, ret.Type, ret.TypMod, coerceAssignment, CoerceImplicitCast, loc)
	if err != nil {
		return nil, err
	}
	if res == nil && reportError {
		a, err := p.typeName(exprtype)
		if err != nil {
			return nil, err
		}
		b, err := p.typeName(ret.Type)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.CannotCoerce, coercionErrLoc(loc, e), "cannot cast type %s to %s", a, b)
	}
	return res, nil
}

// makeJsonConstructorExpr is makeJsonConstructorExpr (parse_expr.c:3680).
func (p *pstate) makeJsonConstructorExpr(kind byte, args []Expr, fn Expr, ret *JsonReturning, unique, absentOnNull bool, loc int) (Expr, error) {
	ctor := &JsonConstructorExpr{Kind: kind, Args: args, Func: fn, Returning: ret, Unique: unique, AbsentOnNull: absentOnNull, Loc: loc}
	// The coercion to the RETURNING type works on a placeholder for the json or jsonb that the constructor makes.
	var placeholder *CaseTestExpr
	if fn != nil {
		placeholder = &CaseTestExpr{Type: ExprType(fn), TypMod: ExprTypMod(fn), Coll: ExprCollation(fn)}
	} else {
		placeholder = &CaseTestExpr{Type: pgoid.JSONOID, TypMod: -1}
		if ret.Format.Type == JsonFormatJSONB {
			placeholder.Type = pgoid.JSONBOID
		}
	}
	coercion, err := p.coerceJsonFuncExpr(placeholder, ret, true)
	if err != nil {
		return nil, err
	}
	if coercion != Expr(placeholder) {
		ctor.Coercion = coercion
	}
	return ctor, nil
}

// transformJsonObjectConstructor is transformJsonObjectConstructor (parse_expr.c:3730).
func (p *pstate) transformJsonObjectConstructor(c *nodes.JsonObjectConstructor) (Expr, error) {
	var args []Expr
	if c.Exprs != nil {
		for _, it := range c.Exprs.Items {
			kv := it.(*nodes.JsonKeyValue)
			key, err := p.transformExpr(kv.Key)
			if err != nil {
				return nil, err
			}
			val, err := p.transformJsonValueExpr("JSON_OBJECT()", kv.Value, JsonFormatDefault, 0, false)
			if err != nil {
				return nil, err
			}
			args = append(args, key, val)
		}
	}
	ret, err := p.transformJsonConstructorOutput(c.Output, args)
	if err != nil {
		return nil, err
	}
	return p.makeJsonConstructorExpr(JsonCtorObject, args, nil, ret, c.UniqueKeys, c.AbsentOnNull, c.Loc.Start)
}

// transformJsonArrayQueryConstructor is transformJsonArrayQueryConstructor (parse_expr.c:3775): JSON_ARRAY(query) is
// (SELECT JSON_ARRAYAGG(a [FORMAT] [RETURNING] [ON NULL]) FROM (query) q(a)).
func (p *pstate) transformJsonArrayQueryConstructor(c *nodes.JsonArrayQueryConstructor) (Expr, error) {
	// The query is analyzed once for its number of columns.
	q, err := p.subAnalyze(c.Query)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, te := range q.TargetList {
		if !te.ResJunk {
			n++
		}
	}
	if n != 1 {
		return nil, p.errAt(pgerr.SyntaxError, c.Loc.Start, "subquery must return only one column")
	}
	loc := c.Loc
	str := func(s string) nodes.Node { return &nodes.String{Str: s} }
	colref := &nodes.ColumnRef{Fields: &nodes.List{Items: []nodes.Node{str("q"), str("a")}}, Loc: loc}
	// No formatting is necessary, so the formatted expression is the raw one.
	agg := &nodes.JsonArrayAgg{
		Arg:          &nodes.JsonValueExpr{RawExpr: colref, FormattedExpr: colref, Format: c.Format, Loc: nodes.NoLoc()},
		AbsentOnNull: c.AbsentOnNull,
		Constructor:  &nodes.JsonAggConstructor{Output: c.Output, Loc: loc},
		Loc:          loc,
	}
	sel := &nodes.SelectStmt{
		TargetList: &nodes.List{Items: []nodes.Node{&nodes.ResTarget{Val: agg, Loc: loc}}},
		FromClause: &nodes.List{Items: []nodes.Node{&nodes.RangeSubselect{
			Subquery: c.Query,
			Alias:    &nodes.Alias{Aliasname: "q", Colnames: &nodes.List{Items: []nodes.Node{str("a")}}},
			Loc:      loc,
		}}},
	}
	return p.transformExpr(&nodes.SubLink{SubLinkType: int(nodes.EXPR_SUBLINK), Subselect: sel, Loc: loc, OpLoc: -1})
}

// transformJsonAggConstructor is transformJsonAggConstructor (parse_expr.c:3839): the aggregate or window function
// that runs a JSON_OBJECTAGG or JSON_ARRAYAGG, under the constructor that gives the result its type.
func (p *pstate) transformJsonAggConstructor(ac *nodes.JsonAggConstructor, ret *JsonReturning, args []Expr, fnoid, aggtype uint32,
	kind byte, unique, absentOnNull bool) (Expr, error) {
	var filter Expr
	if ac.Agg_filter != nil {
		var err error
		if filter, err = p.transformWhereClause(ac.Agg_filter, ExprKindFilter, "FILTER"); err != nil {
			return nil, err
		}
	}
	loc := ac.Loc.Start
	var node Expr
	if ac.Over != nil {
		w := &WindowFunc{FnOID: fnoid, Type: aggtype, Args: args, Filter: filter, Agg: true, Loc: loc}
		// Ordered aggregates are not allowed in windows yet.
		if ac.Agg_order != nil && len(ac.Agg_order.Items) > 0 {
			return nil, p.errAt(pgerr.FeatureNotSupported, loc, "aggregate ORDER BY is not implemented for window functions")
		}
		if err := p.transformWindowFuncCall(w, ac.Over); err != nil {
			return nil, err
		}
		node = w
	} else {
		agg := &Aggref{FnOID: fnoid, Type: aggtype, Filter: filter, Kind: 'n', Loc: loc}
		if err := p.transformAggregateCall(agg, args, ac.Agg_order, false); err != nil {
			return nil, err
		}
		node = agg
	}
	return p.makeJsonConstructorExpr(kind, nil, node, ret, unique, absentOnNull, loc)
}

// transformJsonObjectAgg is transformJsonObjectAgg (parse_expr.c:3908): json[b]_object_agg[_unique][_strict] of the key and
// the value.
func (p *pstate) transformJsonObjectAgg(a *nodes.JsonObjectAgg) (Expr, error) {
	key, err := p.transformExpr(a.Arg.Key)
	if err != nil {
		return nil, err
	}
	val, err := p.transformJsonValueExpr("JSON_OBJECTAGG()", a.Arg.Value, JsonFormatDefault, 0, false)
	if err != nil {
		return nil, err
	}
	args := []Expr{key, val}
	ret, err := p.transformJsonConstructorOutput(a.Constructor.Output, args)
	if err != nil {
		return nil, err
	}
	var fn, typ uint32
	switch {
	case ret.Format.Type == JsonFormatJSONB:
		typ = pgoid.JSONBOID
		switch {
		case a.AbsentOnNull && a.UniqueKeys:
			fn = pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT
		case a.AbsentOnNull:
			fn = pgoid.F_JSONB_OBJECT_AGG_STRICT
		case a.UniqueKeys:
			fn = pgoid.F_JSONB_OBJECT_AGG_UNIQUE
		default:
			fn = pgoid.F_JSONB_OBJECT_AGG
		}
	default:
		typ = pgoid.JSONOID
		switch {
		case a.AbsentOnNull && a.UniqueKeys:
			fn = pgoid.F_JSON_OBJECT_AGG_UNIQUE_STRICT
		case a.AbsentOnNull:
			fn = pgoid.F_JSON_OBJECT_AGG_STRICT
		case a.UniqueKeys:
			fn = pgoid.F_JSON_OBJECT_AGG_UNIQUE
		default:
			fn = pgoid.F_JSON_OBJECT_AGG
		}
	}
	return p.transformJsonAggConstructor(a.Constructor, ret, args, fn, typ, JsonCtorObjectAgg, a.UniqueKeys, a.AbsentOnNull)
}

// transformJsonArrayAgg is transformJsonArrayAgg (parse_expr.c:3984): json[b]_agg[_strict] of the value.
func (p *pstate) transformJsonArrayAgg(a *nodes.JsonArrayAgg) (Expr, error) {
	arg, err := p.transformJsonValueExpr("JSON_ARRAYAGG()", a.Arg, JsonFormatDefault, 0, false)
	if err != nil {
		return nil, err
	}
	ret, err := p.transformJsonConstructorOutput(a.Constructor.Output, []Expr{arg})
	if err != nil {
		return nil, err
	}
	fn, typ := uint32(pgoid.F_JSON_AGG), uint32(pgoid.JSONOID)
	switch {
	case ret.Format.Type == JsonFormatJSONB && a.AbsentOnNull:
		fn, typ = pgoid.F_JSONB_AGG_STRICT, pgoid.JSONBOID
	case ret.Format.Type == JsonFormatJSONB:
		fn, typ = pgoid.F_JSONB_AGG, pgoid.JSONBOID
	case a.AbsentOnNull:
		fn = pgoid.F_JSON_AGG_STRICT
	}
	return p.transformJsonAggConstructor(a.Constructor, ret, []Expr{arg}, fn, typ, JsonCtorArrayAgg, false, a.AbsentOnNull)
}

// transformJsonArrayConstructor is transformJsonArrayConstructor (parse_expr.c:4030).
func (p *pstate) transformJsonArrayConstructor(c *nodes.JsonArrayConstructor) (Expr, error) {
	var args []Expr
	if c.Exprs != nil {
		for _, it := range c.Exprs.Items {
			val, err := p.transformJsonValueExpr("JSON_ARRAY()", it.(*nodes.JsonValueExpr), JsonFormatDefault, 0, false)
			if err != nil {
				return nil, err
			}
			args = append(args, val)
		}
	}
	ret, err := p.transformJsonConstructorOutput(c.Output, args)
	if err != nil {
		return nil, err
	}
	return p.makeJsonConstructorExpr(JsonCtorArray, args, nil, ret, false, c.AbsentOnNull, c.Loc.Start)
}

// transformJsonParseArg is transformJsonParseArg (parse_expr.c:4062): the document of JSON() and IS JSON, bytea
// converted to text and a string or an untyped literal made text. It returns the expression and its type.
func (p *pstate) transformJsonParseArg(n nodes.Node, format *nodes.JsonFormat) (Expr, uint32, error) {
	raw, err := p.transformExpr(n)
	if err != nil {
		return nil, 0, err
	}
	expr, exprtype := raw, ExprType(raw)
	written := jsonFormatOf(format)
	if exprtype == pgoid.BYTEAOID {
		if expr, err = p.jsonByteaToText(raw, written, ExprLocation(raw)); err != nil {
			return nil, 0, err
		}
		return &JsonValueExpr{Raw: raw, Formatted: expr, Format: written}, pgoid.TEXTOID, nil
	}
	cat, _, err := p.typeCategory(exprtype)
	if err != nil {
		return nil, 0, err
	}
	if exprtype == pgoid.UNKNOWNOID || cat == typCategoryString {
		loc := ExprLocation(expr)
		if expr, err = p.coerceToTargetType(expr, exprtype, pgoid.TEXTOID, -1, coerceImplicit, CoerceImplicitCast, -1); err != nil {
			return nil, 0, err
		}
		if expr == nil {
			a, err := p.typeName(exprtype)
			if err != nil {
				return nil, 0, err
			}
			b, err := p.typeName(pgoid.TEXTOID)
			if err != nil {
				return nil, 0, err
			}
			return nil, 0, p.errAt(pgerr.CannotCoerce, loc, "cannot cast type %s to %s", a, b)
		}
		exprtype = pgoid.TEXTOID
	}
	if written.Encoding != JsonEncDefault {
		return nil, 0, p.errAt(pgerr.FeatureNotSupported, written.Loc, "cannot use JSON FORMAT ENCODING clause for non-bytea input types")
	}
	return expr, exprtype, nil
}

// transformJsonIsPredicate is transformJsonIsPredicate (parse_expr.c:4120). It drops the format clause, as there.
func (p *pstate) transformJsonIsPredicate(pred *nodes.JsonIsPredicate) (Expr, error) {
	expr, typ, err := p.transformJsonParseArg(pred.Expr, pred.Format)
	if err != nil {
		return nil, err
	}
	if typ != pgoid.TEXTOID && typ != pgoid.JSONOID && typ != pgoid.JSONBOID {
		name, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, -1, "cannot use type %s in IS JSON predicate", name)
	}
	return &JsonIsPredicate{Expr: expr, ItemType: byte(pred.ItemType), Unique: pred.UniqueKeys, Loc: ExprLocation(expr)}, nil
}

// transformJsonReturning is transformJsonReturning (parse_expr.c:4141): the RETURNING of JSON() and JSON_SCALAR(), json or
// jsonb, json by default.
func (p *pstate) transformJsonReturning(out *nodes.JsonOutput, fname string) (*JsonReturning, error) {
	if out == nil {
		return &JsonReturning{Format: &JsonFormat{Type: JsonFormatJSON, Loc: -1}, Type: pgoid.JSONOID, TypMod: -1}, nil
	}
	ret, err := p.transformJsonOutput(out, false)
	if err != nil {
		return nil, err
	}
	if ret.Type != pgoid.JSONOID && ret.Type != pgoid.JSONBOID {
		name, err := p.typeName(ret.Type)
		if err != nil {
			return nil, err
		}
		e := p.errAt(pgerr.DatatypeMismatch, out.TypeName.Loc.Start, "cannot use type %s in RETURNING clause of %s", name, fname)
		e.Hint = "Try returning json or jsonb."
		return nil, e
	}
	return ret, nil
}

// transformJsonParseExpr is transformJsonParseExpr (parse_expr.c:4176): JSON(), which makes the argument a json value.
func (p *pstate) transformJsonParseExpr(j *nodes.JsonParseExpr) (Expr, error) {
	ret, err := p.transformJsonReturning(j.Output, "JSON()")
	if err != nil {
		return nil, err
	}
	var arg Expr
	if j.UniqueKeys {
		// The string is made text here and json[b] in the executor, where the keys are checked for uniqueness.
		var typ uint32
		if arg, typ, err = p.transformJsonParseArg(j.Expr.RawExpr, j.Expr.Format); err != nil {
			return nil, err
		}
		if typ != pgoid.TEXTOID {
			return nil, p.errAt(pgerr.DatatypeMismatch, j.Loc.Start, "cannot use non-string types with WITH UNIQUE KEYS clause")
		}
	} else if arg, err = p.transformJsonValueExpr("JSON()", j.Expr, JsonFormatJSON, ret.Type, false); err != nil {
		// A cast to the target type, as the function-like casts of PostgreSQL do.
		return nil, err
	}
	return p.makeJsonConstructorExpr(JsonCtorParse, []Expr{arg}, nil, ret, j.UniqueKeys, false, j.Loc.Start)
}

// transformJsonScalarExpr is transformJsonScalarExpr (parse_expr.c:4228): JSON_SCALAR().
func (p *pstate) transformJsonScalarExpr(j *nodes.JsonScalarExpr) (Expr, error) {
	arg, err := p.transformExpr(j.Expr)
	if err != nil {
		return nil, err
	}
	ret, err := p.transformJsonReturning(j.Output, "JSON_SCALAR()")
	if err != nil {
		return nil, err
	}
	if ExprType(arg) == pgoid.UNKNOWNOID {
		if arg, err = p.coerceToSpecificType(arg, pgoid.TEXTOID, "text", "JSON_SCALAR"); err != nil {
			return nil, err
		}
	}
	return p.makeJsonConstructorExpr(JsonCtorScalar, []Expr{arg}, nil, ret, false, false, j.Loc.Start)
}

// transformJsonSerializeExpr is transformJsonSerializeExpr (parse_expr.c:4251): JSON_SERIALIZE(), the text or bytea of a
// json value.
func (p *pstate) transformJsonSerializeExpr(j *nodes.JsonSerializeExpr) (Expr, error) {
	arg, err := p.transformJsonValueExpr("JSON_SERIALIZE()", j.Expr, JsonFormatJSON, 0, false)
	if err != nil {
		return nil, err
	}
	var ret *JsonReturning
	if j.Output != nil {
		if ret, err = p.transformJsonOutput(j.Output, true); err != nil {
			return nil, err
		}
		if ret.Type != pgoid.BYTEAOID {
			cat, _, err := p.typeCategory(ret.Type)
			if err != nil {
				return nil, err
			}
			if cat != typCategoryString {
				name, err := p.typeName(ret.Type)
				if err != nil {
					return nil, err
				}
				e := p.errAt(pgerr.DatatypeMismatch, -1, "cannot use type %s in RETURNING clause of %s", name, "JSON_SERIALIZE()")
				e.Hint = "Try returning a string type or bytea."
				return nil, e
			}
		}
	} else {
		// RETURNING TEXT FORMAT JSON is the default.
		ret = &JsonReturning{Format: &JsonFormat{Type: JsonFormatJSON, Loc: -1}, Type: pgoid.TEXTOID, TypMod: -1}
	}
	return p.makeJsonConstructorExpr(JsonCtorSerialize, []Expr{arg}, nil, ret, false, false, j.Loc.Start)
}
