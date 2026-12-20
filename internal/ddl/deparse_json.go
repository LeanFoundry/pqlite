package ddl

import (
	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// jsonFormat is get_json_format (ruleutils.c:11727): nothing for the default format.
func (d *dp) jsonFormat(f *analyze.JsonFormat) {
	if f == nil || f.Type == analyze.JsonFormatDefault {
		return
	}
	if f.Type == analyze.JsonFormatJSONB {
		d.w(" FORMAT JSONB")
	} else {
		d.w(" FORMAT JSON")
	}
	if f.Encoding != analyze.JsonEncDefault {
		d.w(" ENCODING " + [...]string{analyze.JsonEncUTF8: "UTF8", analyze.JsonEncUTF16: "UTF16", analyze.JsonEncUTF32: "UTF32"}[f.Encoding])
	}
}

// jsonReturning is get_json_returning (ruleutils.c:11752), always with json_format_by_default.
func (d *dp) jsonReturning(r *analyze.JsonReturning) {
	d.jsonReturningFormat(r, true)
}

// jsonReturningFormat is get_json_returning with its json_format_by_default argument.
func (d *dp) jsonReturningFormat(r *analyze.JsonReturning, formatByDefault bool) {
	if r.Type == 0 {
		return
	}
	d.w(" RETURNING " + d.typeName(r.Type, r.TypMod))
	def := analyze.JsonFormatJSON
	if r.Type == pgoid.JSONBOID {
		def = analyze.JsonFormatJSONB
	}
	if !formatByDefault || r.Format.Type != byte(def) {
		d.jsonFormat(r.Format)
	}
}

// jsonOptions is get_json_constructor_options (ruleutils.c:11838).
func (d *dp) jsonOptions(c *analyze.JsonConstructorExpr) string {
	var s string
	if c.AbsentOnNull {
		if c.Kind == analyze.JsonCtorObject || c.Kind == analyze.JsonCtorObjectAgg {
			s += " ABSENT ON NULL"
		}
	} else if c.Kind == analyze.JsonCtorArray || c.Kind == analyze.JsonCtorArrayAgg {
		s += " NULL ON NULL"
	}
	if c.Unique {
		s += " WITH UNIQUE KEYS"
	}
	if c.Kind != analyze.JsonCtorParse && c.Kind != analyze.JsonCtorScalar {
		saved := d.buf
		d.buf = nil
		d.jsonReturning(c.Returning)
		s += string(d.buf)
		d.buf = saved
	}
	return s
}

// jsonConstructor is get_json_constructor (ruleutils.c:11772).
func (d *dp) jsonConstructor(c *analyze.JsonConstructorExpr) {
	switch c.Kind {
	case analyze.JsonCtorObjectAgg:
		d.jsonAgg(c, "JSON_OBJECTAGG", true)
		return
	case analyze.JsonCtorArrayAgg:
		d.jsonAgg(c, "JSON_ARRAYAGG", false)
		return
	}
	name := map[byte]string{analyze.JsonCtorObject: "JSON_OBJECT", analyze.JsonCtorArray: "JSON_ARRAY", analyze.JsonCtorParse: "JSON",
		analyze.JsonCtorScalar: "JSON_SCALAR", analyze.JsonCtorSerialize: "JSON_SERIALIZE"}[c.Kind]
	if name == "" {
		d.check(pgerr.New(pgerr.InternalError, "invalid JsonConstructorType %d", c.Kind))
	}
	d.w(name + "(")
	for i, a := range c.Args {
		if i > 0 {
			if c.Kind == analyze.JsonCtorObject && i%2 != 0 {
				d.w(" : ")
			} else {
				d.w(", ")
			}
		}
		d.expr(a, true)
	}
	d.w(d.jsonOptions(c) + ")")
}

// jsonAgg is get_json_agg_constructor (ruleutils.c:11868): the aggregate or window function under the constructor,
// printed with the name and the options of the constructor.
func (d *dp) jsonAgg(c *analyze.JsonConstructorExpr, name string, objectAgg bool) {
	options := d.jsonOptions(c)
	switch f := c.Func.(type) {
	case *analyze.Aggref:
		d.aggrefHelper(f, name, options, objectAgg)
	case *analyze.WindowFunc:
		d.windowFuncHelper(f, name, options, objectAgg)
	default:
		d.check(pgerr.New(pgerr.InternalError, "invalid JsonConstructorExpr underlying node type: %T", c.Func))
	}
}

// jsonIsPredicate is the T_JsonIsPredicate case of get_rule_expr (ruleutils.c:10549).
func (d *dp) jsonIsPredicate(p *analyze.JsonIsPredicate) {
	if d.noParen() {
		d.w("(")
	}
	d.exprParen(p.Expr, p, true)
	d.w(" IS JSON")
	switch p.ItemType {
	case analyze.JsonItemScalar:
		d.w(" SCALAR")
	case analyze.JsonItemArray:
		d.w(" ARRAY")
	case analyze.JsonItemObject:
		d.w(" OBJECT")
	}
	if p.Unique {
		d.w(" WITH UNIQUE KEYS")
	}
	if d.noParen() {
		d.w(")")
	}
}

// jsonExpr is the T_JsonExpr case of get_rule_expr (ruleutils.c:10585) with get_json_behavior (ruleutils.c:9212).
func (d *dp) jsonExpr(x *analyze.JsonExpr, showImplicit bool) {
	d.w([...]string{analyze.JsonOpExists: "JSON_EXISTS(", analyze.JsonOpQuery: "JSON_QUERY(", analyze.JsonOpValue: "JSON_VALUE("}[x.Op])
	d.expr(x.Formatted, showImplicit)
	d.w(", ")
	if c, ok := x.PathSpec.(*analyze.Const); ok {
		d.constant(c, -1)
	} else {
		d.expr(x.PathSpec, showImplicit)
	}
	for i, v := range x.PassingValues {
		if i == 0 {
			d.w(" PASSING ")
		} else {
			d.w(", ")
		}
		d.expr(v, showImplicit)
		d.w(" AS " + analyze.QuoteIdentifier(x.PassingNames[i]))
	}
	if x.Op != analyze.JsonOpExists || x.Returning.Type != pgoid.BOOLOID {
		d.jsonReturningFormat(x.Returning, x.Op == analyze.JsonOpQuery)
	}
	def := analyze.JsonBehNull
	if x.Op == analyze.JsonOpExists {
		def = analyze.JsonBehFalse
	}
	d.jsonExprOptions(x, def)
	d.w(")")
}

// jsonExprOptions is get_json_expr_options (ruleutils.c:9250): the wrapper and quotes of JSON_QUERY, and the ON EMPTY
// and ON ERROR that differ from def.
func (d *dp) jsonExprOptions(x *analyze.JsonExpr, def byte) {
	if x.Op == analyze.JsonOpQuery {
		switch x.Wrapper {
		case analyze.JsonWrapConditional:
			d.w(" WITH CONDITIONAL WRAPPER")
		case analyze.JsonWrapUnconditional:
			d.w(" WITH UNCONDITIONAL WRAPPER")
		default:
			d.w(" WITHOUT WRAPPER")
		}
		if x.OmitQuotes {
			d.w(" OMIT QUOTES")
		} else {
			d.w(" KEEP QUOTES")
		}
	}
	if x.OnEmpty != nil && x.OnEmpty.Type != def {
		d.jsonBehavior(x.OnEmpty, "EMPTY")
	}
	if x.OnError != nil && x.OnError.Type != def {
		d.jsonBehavior(x.OnError, "ERROR")
	}
}

func (d *dp) jsonBehavior(b *analyze.JsonBehavior, on string) {
	names := [...]string{" NULL", " ERROR", " EMPTY", " TRUE", " FALSE", " UNKNOWN", " EMPTY ARRAY", " EMPTY OBJECT", " DEFAULT "}
	if int(b.Type) >= len(names) {
		d.check(pgerr.New(pgerr.InternalError, "invalid json behavior type: %d", b.Type))
	}
	d.w(names[b.Type])
	if b.Type == analyze.JsonBehDefault {
		d.expr(b.Expr, false)
	}
	d.w(" ON " + on)
}
