package analyze

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestJsonConstructors: the shape of the SQL/JSON constructors and IS JSON, with what parse_expr.c makes of them: the
// type of the result, the placeholder coercion to RETURNING, the aggregate under an aggregate constructor, and the
// JsonValueExpr that a FORMAT clause or a conversion makes.
func TestJsonConstructors(t *testing.T) {
	a := testAnalyzer(t)
	ctor := func(sql string) *JsonConstructorExpr {
		t.Helper()
		e, err := analyzeSQL(t, a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		c, ok := e.(*JsonConstructorExpr)
		if !ok {
			t.Fatalf("%s: got %T, want a JsonConstructorExpr", sql, e)
		}
		return c
	}

	c := ctor("SELECT JSON_OBJECT('a': 1, 'b': 'x')")
	if c.Kind != JsonCtorObject || c.Returning.Type != pgoid.JSONOID || c.Returning.Format.Type != JsonFormatJSON || c.Coercion != nil ||
		c.AbsentOnNull || c.Unique || len(c.Args) != 4 || c.Loc != 7 {
		t.Errorf("JSON_OBJECT: %#v", c)
	}
	// The key stays unknown; the value that is unknown is text.
	if ExprType(c.Args[0]) != pgoid.UNKNOWNOID || ExprType(c.Args[3]) != pgoid.TEXTOID {
		t.Errorf("JSON_OBJECT: argument types %d, %d", ExprType(c.Args[0]), ExprType(c.Args[3]))
	}

	// jsonb if any argument is.
	if c := ctor("SELECT JSON_ARRAY(1, '{}'::jsonb)"); c.Returning.Type != pgoid.JSONBOID || c.Returning.Format.Type != JsonFormatJSONB || !c.AbsentOnNull {
		t.Errorf("JSON_ARRAY with a jsonb: %#v", c.Returning)
	}
	if c := ctor("SELECT JSON_ARRAY(1 NULL ON NULL)"); c.AbsentOnNull {
		t.Errorf("JSON_ARRAY NULL ON NULL is absent on null")
	}
	if c := ctor("SELECT JSON_OBJECT('a': 1 NULL ON NULL WITH UNIQUE KEYS)"); c.AbsentOnNull || !c.Unique {
		t.Errorf("JSON_OBJECT WITH UNIQUE KEYS: %#v", c)
	}

	// RETURNING text: a coercion of the placeholder, by I/O. RETURNING varchar(5) applies the length.
	c = ctor("SELECT JSON_OBJECT('a': 1 RETURNING text)")
	if c.Returning.Type != pgoid.TEXTOID || c.Returning.Format.Type != JsonFormatJSON {
		t.Errorf("RETURNING text: %#v", c.Returning)
	}
	if io, ok := c.Coercion.(*CoerceViaIO); !ok || io.Format != CoerceImplicitCast {
		t.Errorf("RETURNING text: coercion %#v", c.Coercion)
	} else if ph, ok := io.Arg.(*CaseTestExpr); !ok || ph.Type != pgoid.JSONOID {
		t.Errorf("RETURNING text: placeholder %#v", io.Arg)
	}
	if c := ctor("SELECT JSON_OBJECT('a': 1 RETURNING varchar(5))"); c.Returning.TypMod != 9 || c.Coercion == nil || ExprTypMod(c) != 9 {
		t.Errorf("RETURNING varchar(5): %#v", c.Returning)
	}
	// bytea FORMAT JSON is convert_to of the text.
	c = ctor("SELECT JSON_OBJECT('a': 1 RETURNING bytea FORMAT JSON)")
	if f, ok := c.Coercion.(*FuncExpr); !ok || f.FuncID != pgoid.F_CONVERT_TO || f.Format != CoerceExplicitCall || len(f.Args) != 2 {
		t.Errorf("RETURNING bytea: coercion %#v", c.Coercion)
	} else if enc, ok := f.Args[1].(*Const); !ok || enc.Type != pgoid.NAMEOID || enc.Val != "UTF8" {
		t.Errorf("RETURNING bytea: encoding %#v", f.Args[1])
	}
	if c := ctor("SELECT JSON_OBJECT('a': 1 RETURNING jsonb)"); c.Coercion != nil || c.Returning.Format.Type != JsonFormatJSONB {
		t.Errorf("RETURNING jsonb: %#v", c)
	}
	// An explicit FORMAT JSON makes a json placeholder, which is cast to jsonb.
	if c := ctor("SELECT JSON_OBJECT('a': 1 RETURNING jsonb FORMAT JSON)"); c.Returning.Format.Type != JsonFormatJSON || c.Coercion == nil {
		t.Errorf("RETURNING jsonb FORMAT JSON: %#v", c.Returning)
	}

	// FORMAT JSON on a string makes a JsonValueExpr that holds the raw expression and the cast.
	c = ctor("SELECT JSON_ARRAY('{}' FORMAT JSON, '[]'::text FORMAT JSON, 1)")
	for i, want := range []uint32{pgoid.JSONOID, pgoid.JSONOID, pgoid.INT4OID} {
		if ExprType(c.Args[i]) != want {
			t.Errorf("JSON_ARRAY argument %d: type %d, want %d", i, ExprType(c.Args[i]), want)
		}
	}
	if jv, ok := c.Args[0].(*JsonValueExpr); !ok || jv.Format.Type != JsonFormatJSON || ExprType(jv.Raw) != pgoid.TEXTOID {
		t.Errorf("JSON_ARRAY FORMAT JSON: %#v", c.Args[0])
	}
	// FORMAT JSON on a json value is nothing.
	c = ctor("SELECT JSON_ARRAY('{}'::json FORMAT JSON)")
	if _, ok := c.Args[0].(*Const); !ok {
		t.Errorf("FORMAT JSON on json: %#v", c.Args[0])
	}

	c = ctor("SELECT JSON('{}')")
	if c.Kind != JsonCtorParse || c.Returning.Type != pgoid.JSONOID || c.Unique || len(c.Args) != 1 {
		t.Errorf("JSON(): %#v", c)
	}
	if jv, ok := c.Args[0].(*JsonValueExpr); !ok || jv.Format.Type != JsonFormatDefault || ExprType(jv.Formatted) != pgoid.JSONOID {
		t.Errorf("JSON(): argument %#v", c.Args[0])
	}
	if c := ctor("SELECT JSON('{}' WITH UNIQUE KEYS)"); !c.Unique || ExprType(c.Args[0]) != pgoid.TEXTOID {
		t.Errorf("JSON() WITH UNIQUE KEYS: %#v", c)
	}
	if c := ctor("SELECT JSON_SCALAR(1)"); c.Kind != JsonCtorScalar || c.Returning.Type != pgoid.JSONOID || ExprType(c.Args[0]) != pgoid.INT4OID {
		t.Errorf("JSON_SCALAR: %#v", c)
	}
	if c := ctor("SELECT JSON_SCALAR('x')"); ExprType(c.Args[0]) != pgoid.TEXTOID {
		t.Errorf("JSON_SCALAR of a literal: %#v", c.Args[0])
	}
	c = ctor("SELECT JSON_SERIALIZE('{}' RETURNING bytea)")
	if c.Kind != JsonCtorSerialize || c.Returning.Type != pgoid.BYTEAOID || c.Returning.Format.Type != JsonFormatJSON {
		t.Errorf("JSON_SERIALIZE: %#v", c)
	}
	if c := ctor("SELECT JSON_SERIALIZE('{}')"); c.Returning.Type != pgoid.TEXTOID || c.Coercion == nil {
		t.Errorf("JSON_SERIALIZE default: %#v", c)
	}

	// The aggregates: no arguments of their own, an Aggref of the matching function.
	for _, tc := range []struct {
		sql  string
		fn   uint32
		typ  uint32
		kind byte
	}{
		{"SELECT JSON_ARRAYAGG(oid) FROM pg_class", pgoid.F_JSON_AGG_STRICT, pgoid.JSONOID, JsonCtorArrayAgg},
		{"SELECT JSON_ARRAYAGG(oid NULL ON NULL) FROM pg_class", pgoid.F_JSON_AGG, pgoid.JSONOID, JsonCtorArrayAgg},
		{"SELECT JSON_ARRAYAGG(oid RETURNING jsonb) FROM pg_class", pgoid.F_JSONB_AGG_STRICT, pgoid.JSONBOID, JsonCtorArrayAgg},
		{"SELECT JSON_ARRAYAGG(oid NULL ON NULL RETURNING jsonb) FROM pg_class", pgoid.F_JSONB_AGG, pgoid.JSONBOID, JsonCtorArrayAgg},
		{"SELECT JSON_OBJECTAGG(relname: oid) FROM pg_class", pgoid.F_JSON_OBJECT_AGG, pgoid.JSONOID, JsonCtorObjectAgg},
		{"SELECT JSON_OBJECTAGG(relname: oid ABSENT ON NULL) FROM pg_class", pgoid.F_JSON_OBJECT_AGG_STRICT, pgoid.JSONOID, JsonCtorObjectAgg},
		{"SELECT JSON_OBJECTAGG(relname: oid WITH UNIQUE KEYS) FROM pg_class", pgoid.F_JSON_OBJECT_AGG_UNIQUE, pgoid.JSONOID, JsonCtorObjectAgg},
		{"SELECT JSON_OBJECTAGG(relname: oid ABSENT ON NULL WITH UNIQUE KEYS) FROM pg_class", pgoid.F_JSON_OBJECT_AGG_UNIQUE_STRICT, pgoid.JSONOID, JsonCtorObjectAgg},
		{"SELECT JSON_OBJECTAGG(relname: oid RETURNING jsonb) FROM pg_class", pgoid.F_JSONB_OBJECT_AGG, pgoid.JSONBOID, JsonCtorObjectAgg},
		{"SELECT JSON_OBJECTAGG(relname: oid ABSENT ON NULL WITH UNIQUE KEYS RETURNING jsonb) FROM pg_class", pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT, pgoid.JSONBOID, JsonCtorObjectAgg},
	} {
		c := ctor(tc.sql)
		agg, ok := c.Func.(*Aggref)
		if !ok || agg.FnOID != tc.fn || agg.Type != tc.typ || c.Kind != tc.kind || len(c.Args) != 0 || agg.Kind != 'n' {
			t.Errorf("%s: got %#v, func %#v", tc.sql, c, c.Func)
		}
	}
	// FILTER and ORDER BY go to the aggregate, OVER makes a window function.
	c = ctor("SELECT JSON_ARRAYAGG(oid ORDER BY relname) FILTER (WHERE oid > 1) FROM pg_class")
	if agg, ok := c.Func.(*Aggref); !ok || agg.Filter == nil || len(agg.Order) != 1 || len(agg.Args) != 2 {
		t.Errorf("JSON_ARRAYAGG ORDER BY FILTER: %#v", c.Func)
	}
	c = ctor("SELECT JSON_OBJECTAGG(relname: oid) OVER (PARTITION BY relkind) FROM pg_class")
	if w, ok := c.Func.(*WindowFunc); !ok || !w.Agg || w.FnOID != pgoid.F_JSON_OBJECT_AGG || w.WinRef != 1 || len(w.Args) != 2 {
		t.Errorf("JSON_OBJECTAGG OVER: %#v", c.Func)
	}
	// The aggregate result is converted from the type of the aggregate.
	c = ctor("SELECT JSON_ARRAYAGG(oid RETURNING text) FROM pg_class")
	if io, ok := c.Coercion.(*CoerceViaIO); !ok || ExprType(io.Arg) != pgoid.JSONOID {
		t.Errorf("JSON_ARRAYAGG RETURNING text: %#v", c.Coercion)
	}

	// JSON_ARRAY(query) is a scalar sub-SELECT over the aggregate.
	e, err := analyzeSQL(t, a, "SELECT JSON_ARRAY(SELECT oid FROM pg_class)")
	if err != nil {
		t.Fatal(err)
	}
	sl, ok := e.(*SubLink)
	if !ok || sl.Kind != SubLinkExpr {
		t.Fatalf("JSON_ARRAY(query): got %#v", e)
	}
	if c, ok := sl.Subselect.TargetList[0].Expr.(*JsonConstructorExpr); !ok || c.Kind != JsonCtorArrayAgg || !c.AbsentOnNull || c.Loc != 7 {
		t.Errorf("JSON_ARRAY(query): sub-SELECT target %#v", sl.Subselect.TargetList[0].Expr)
	}

	// IS JSON.
	for _, tc := range []struct {
		sql    string
		item   byte
		unique bool
	}{
		{"SELECT '1' IS JSON", JsonItemAny, false},
		{"SELECT '1'::json IS JSON VALUE", JsonItemAny, false},
		{"SELECT '1'::jsonb IS JSON OBJECT", JsonItemObject, false},
		{"SELECT '1'::text IS JSON ARRAY WITH UNIQUE KEYS", JsonItemArray, true},
		{"SELECT '1'::varchar IS JSON SCALAR WITHOUT UNIQUE KEYS", JsonItemScalar, false},
	} {
		e, err := analyzeSQL(t, a, tc.sql)
		if err != nil {
			t.Fatalf("%s: %v", tc.sql, err)
		}
		if p, ok := e.(*JsonIsPredicate); !ok || p.ItemType != tc.item || p.Unique != tc.unique || ExprType(p) != pgoid.BOOLOID || p.Loc != 7 {
			t.Errorf("%s: got %#v", tc.sql, e)
		}
	}
	e, err = analyzeSQL(t, a, "SELECT '{}'::bytea IS JSON")
	if err == nil {
		if p, ok := e.(*JsonIsPredicate); !ok || ExprType(p.Expr) != pgoid.TEXTOID {
			t.Errorf("bytea IS JSON: got %#v", e)
		} else if jv, ok := p.Expr.(*JsonValueExpr); !ok || ExprType(jv.Raw) != pgoid.BYTEAOID {
			t.Errorf("bytea IS JSON: argument %#v", p.Expr)
		}
	} else {
		t.Errorf("bytea IS JSON: %v", err)
	}
}

// TestJsonErrors: the errors of the transformation, as PostgreSQL 18.7 gives them: the code, the message, the position
// (0 for none) and the hint.
func TestJsonErrors(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql, code, msg string
		pos            int
		hint           string
	}{
		{"SELECT JSON_OBJECT('a': 1 RETURNING int)", pgerr.CannotCoerce, "cannot cast type json to integer", 0, ""},
		{"SELECT JSON_OBJECT('a': 1 RETURNING int FORMAT JSON)", pgerr.CannotCoerce, "cannot cast type json to integer", 41, ""},
		{"SELECT JSON_OBJECT('a': 1 RETURNING text FORMAT JSON ENCODING UTF16)", pgerr.FeatureNotSupported, "cannot set JSON encoding for non-bytea output types", 42, ""},
		{"SELECT JSON_OBJECT('a': 1 RETURNING bytea FORMAT JSON ENCODING UTF16)", pgerr.FeatureNotSupported, "unsupported JSON encoding", 43, "Only UTF8 JSON encoding is supported."},
		{"SELECT JSON_OBJECT('a': 1 RETURNING anyarray)", pgerr.FeatureNotSupported, "returning pseudo-types is not supported in SQL/JSON functions", 0, ""},
		{"SELECT JSON_OBJECT('a': 1 RETURNING nosuch)", pgerr.UndefinedObject, `type "nosuch" does not exist`, 37, ""},
		{"SELECT JSON_OBJECT('a': 1 FORMAT JSON)", pgerr.DatatypeMismatch, "cannot use non-string types with explicit FORMAT JSON clause", 27, ""},
		{"SELECT JSON_OBJECT('a': 1::text FORMAT JSON ENCODING UTF8)", pgerr.DatatypeMismatch, "JSON ENCODING clause is only allowed for bytea input type", 33, ""},
		{"SELECT JSON_ARRAY(1 FORMAT JSON)", pgerr.DatatypeMismatch, "cannot use non-string types with explicit FORMAT JSON clause", 21, ""},
		{"SELECT JSON_ARRAY(SELECT 1, 2)", pgerr.SyntaxError, "subquery must return only one column", 8, ""},
		{"SELECT JSON_ARRAY(SELECT 1 RETURNING int)", pgerr.CannotCoerce, "cannot cast type json to integer", 0, ""},
		{"SELECT JSON(1 WITH UNIQUE KEYS)", pgerr.DatatypeMismatch, "cannot use non-string types with WITH UNIQUE KEYS clause", 8, ""},
		{"SELECT JSON(1)", pgerr.CannotCoerce, "cannot cast type integer to json", 13, ""},
		{"SELECT JSON_SERIALIZE('{}' RETURNING int)", pgerr.DatatypeMismatch, "cannot use type integer in RETURNING clause of JSON_SERIALIZE()", 0, "Try returning a string type or bytea."},
		{"SELECT JSON_SERIALIZE(1)", pgerr.DatatypeMismatch, "cannot use non-string types with implicit FORMAT JSON clause", 23, ""},
		{"SELECT 1 IS JSON", pgerr.DatatypeMismatch, "cannot use type integer in IS JSON predicate", 0, ""},
		{"SELECT JSON_ARRAYAGG(1 ORDER BY 1) OVER ()", pgerr.FeatureNotSupported, "aggregate ORDER BY is not implemented for window functions", 8, ""},
		{"SELECT JSON_ARRAYAGG(JSON_ARRAYAGG(1))", pgerr.GroupingError, "aggregate function calls cannot be nested", 22, ""},
		{"SELECT JSON_OBJECT(RETURNING json FORMAT JSON ENCODING UTF8)", pgerr.FeatureNotSupported, "cannot set JSON encoding for non-bytea output types", 35, ""},
	} {
		_, err := analyzeSQL(t, a, tc.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Position != tc.pos || pe.Hint != tc.hint {
			t.Errorf("%s: got %#v, want %s %q at %d hint %q", tc.sql, err, tc.code, tc.msg, tc.pos, tc.hint)
		}
	}
}

// TestJsonVolatility: a constructor over an argument whose conversion to json depends on a setting is not immutable
// (contain_mutable_functions_walker, clauses.c:415); JSON_OBJECT of numbers and strings is.
func TestJsonVolatility(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql  string
		want byte
	}{
		{"SELECT JSON_OBJECT('a': 1, 'b': 'x'::text, 'c': true)", 'i'},
		{"SELECT JSON_ARRAY(1.5::numeric, '{}'::jsonb)", 'i'},
		{"SELECT JSON_ARRAY(now())", 's'},
		{"SELECT JSON_OBJECT('a': current_date)", 's'},
		{"SELECT JSON_ARRAY('2020-01-01'::date)", 's'},
		{"SELECT JSON_ARRAY('2020-01-01'::timestamp RETURNING jsonb)", 's'},
		{"SELECT JSON_SCALAR(ARRAY[1])", 's'},
		{"SELECT JSON_SCALAR('1'::interval)", 's'},
		{"SELECT JSON_SCALAR(random())", 'v'},
	} {
		e, err := analyzeSQL(t, a, tc.sql)
		if err != nil {
			t.Fatalf("%s: %v", tc.sql, err)
		}
		if got := Volatility(e); got != tc.want {
			t.Errorf("%s: volatility %c, want %c", tc.sql, got, tc.want)
		}
	}
}

// TestJsonStore: a tree with the SQL/JSON nodes is stored and read back unchanged, as a view's rule is.
func TestJsonStore(t *testing.T) {
	a := testAnalyzer(t)
	for _, sql := range []string{
		"SELECT JSON_OBJECT('a': 1, 'b': '{}' FORMAT JSON RETURNING text)",
		"SELECT JSON_ARRAY('x' RETURNING bytea FORMAT JSON)",
		"SELECT JSON('{}' WITH UNIQUE KEYS)",
		"SELECT '{}' IS JSON OBJECT WITH UNIQUE KEYS",
		"SELECT JSON_EXISTS('{}', '$.a' PASSING 1 AS x UNKNOWN ON ERROR)",
		"SELECT JSON_VALUE('{}', '$.a' RETURNING int DEFAULT 12 ON EMPTY ERROR ON ERROR)",
		"SELECT JSON_QUERY('{}', '$.a' RETURNING text WITH CONDITIONAL WRAPPER EMPTY ARRAY ON EMPTY)",
	} {
		e, err := analyzeSQL(t, a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		text, err := MarshalNode(e)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		back, err := UnmarshalNode(text)
		if err != nil {
			t.Fatalf("%s: %v\n%s", sql, err, text)
		}
		if !exprEqual(e, back.(Expr)) {
			t.Errorf("%s: stored and read back differ:\n%s", sql, text)
		}
	}
}

// TestJsonColumnNames: FigureColnameInternal makes the SQL/JSON constructors act like functions (parse_target.c:1989).
func TestJsonColumnNames(t *testing.T) {
	a := testAnalyzer(t)
	for sql, want := range map[string]string{
		"SELECT JSON_OBJECT('a': 1)":                   "json_object",
		"SELECT JSON_ARRAY(1)":                         "json_array",
		"SELECT JSON_ARRAY(SELECT 1)":                  "json_array",
		"SELECT JSON_OBJECTAGG('a': 1)":                "json_objectagg",
		"SELECT JSON_ARRAYAGG(1)":                      "json_arrayagg",
		"SELECT JSON('1')":                             "json",
		"SELECT JSON_SCALAR(1)":                        "json_scalar",
		"SELECT JSON_SERIALIZE('1')":                   "json_serialize",
		"SELECT JSON_EXISTS('1', '$')":                 "json_exists",
		"SELECT JSON_QUERY('1', '$')":                  "json_query",
		"SELECT JSON_VALUE('1', '$') AS v":             "v",
		"SELECT JSON_VALUE('1', '$')":                  "json_value",
		"SELECT JSON_OBJECT('a': 1) AS x":              "x",
		"SELECT '1' IS JSON":                           "?column?",
		"SELECT JSON_ARRAY(1)::text":                   "json_array",
		"SELECT (JSON_OBJECT('a': 1 RETURNING jsonb))": "json_object",
	} {
		q, err := qrefStatement(a, sql)
		if err != nil {
			t.Errorf("%s: %v", sql, err)
			continue
		}
		if got := q.TargetList[0].ResName; got != want {
			t.Errorf("%s: column %q, want %q", sql, got, want)
		}
	}
}

// TestJsonFuncExpr: the shape of JSON_EXISTS, JSON_QUERY and JSON_VALUE: the type and the coercion flags that
// transformJsonFuncExpr gives each, the context item and the path converted, the PASSING arguments in their own type
// where jsonpath takes it, and the behaviors with the value they give.
func TestJsonFuncExpr(t *testing.T) {
	a := testAnalyzer(t)
	fn := func(sql string) *JsonExpr {
		t.Helper()
		e, err := analyzeSQL(t, a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		x, ok := e.(*JsonExpr)
		if !ok {
			t.Fatalf("%s: got %T, want a JsonExpr", sql, e)
		}
		return x
	}
	beh := func(b *JsonBehavior) string {
		if b == nil {
			return "-"
		}
		s := string(rune('0' + b.Type))
		if b.Coerce {
			s += "c"
		}
		if b.Expr != nil {
			s += ":" + typeOf(b.Expr)
		}
		return s
	}

	x := fn("SELECT JSON_EXISTS(jsonb '{}', '$.a')")
	if x.Op != JsonOpExists || x.Returning.Type != pgoid.BOOLOID || x.Collation != 0 || x.UseIOCoercion || x.UseJSONCoercion ||
		beh(x.OnError) != "4:bool" || x.OnEmpty != nil || x.Loc != 7 || ExprType(x.Formatted) != pgoid.JSONBOID {
		t.Errorf("JSON_EXISTS: %s", dumpString(x, true))
	}
	if c, ok := x.PathSpec.(*Const); !ok || c.Type != pgoid.JSONPATHOID || c.Val != "$.\"a\"" {
		t.Errorf("JSON_EXISTS path: %#v", x.PathSpec)
	}
	if x := fn("SELECT JSON_EXISTS(jsonb '{}', '$' UNKNOWN ON ERROR)"); beh(x.OnError) != "5c:int4" {
		t.Errorf("UNKNOWN ON ERROR: %s", beh(x.OnError))
	}
	if x := fn("SELECT JSON_EXISTS(jsonb '{}', '$' ERROR ON ERROR)"); beh(x.OnError) != "1" {
		t.Errorf("ERROR ON ERROR: %s", beh(x.OnError))
	}
	if x := fn("SELECT JSON_EXISTS(jsonb '{}', '$' TRUE ON ERROR)"); beh(x.OnError) != "3:bool" {
		t.Errorf("TRUE ON ERROR: %s", beh(x.OnError))
	}

	x = fn("SELECT JSON_VALUE(jsonb '{}', '$.a')")
	if x.Op != JsonOpValue || x.Returning.Type != pgoid.TEXTOID || x.Returning.Format.Type != JsonFormatDefault || !x.OmitQuotes ||
		x.UseIOCoercion || x.UseJSONCoercion || x.Collation != 100 || beh(x.OnEmpty) != "0c:int4" || beh(x.OnError) != "0c:int4" {
		t.Errorf("JSON_VALUE: %s", dumpString(x, true))
	}
	x = fn("SELECT JSON_VALUE(jsonb '{}', '$.a' RETURNING int DEFAULT 12 ON EMPTY DEFAULT 1.5 ON ERROR)")
	if x.Returning.Type != pgoid.INT4OID || !x.UseIOCoercion || x.Collation != 0 || beh(x.OnEmpty) != "8:int4" || beh(x.OnError) != "8:int4" {
		t.Errorf("JSON_VALUE RETURNING int: %s", dumpString(x, true))
	}
	// The value of DEFAULT is converted by a cast that enforces the typmod.
	x = fn("SELECT JSON_VALUE(jsonb '{}', '$.a' RETURNING numeric(4,1) DEFAULT 1 ON EMPTY)")
	if _, ok := x.OnEmpty.Expr.(*FuncExpr); !ok || x.Returning.TypMod != (4<<16|1)+4 {
		t.Errorf("JSON_VALUE RETURNING numeric(4,1): %s", dumpString(x, true))
	}
	x = fn("SELECT JSON_VALUE(jsonb '{}', '$.a' RETURNING varchar(3) DEFAULT 'abcdef' ON EMPTY)")
	if _, ok := x.OnEmpty.Expr.(*CoerceViaIO); ok {
		t.Errorf("JSON_VALUE RETURNING varchar(3): the typmod is not enforced: %s", dumpString(x, true))
	}

	x = fn("SELECT JSON_QUERY(jsonb '{}', '$.a')")
	if x.Op != JsonOpQuery || x.Returning.Type != pgoid.JSONBOID || x.Wrapper != JsonWrapUnspec || x.OmitQuotes || x.UseJSONCoercion ||
		x.Collation != 0 || beh(x.OnEmpty) != "0c:int4" || beh(x.OnError) != "0c:int4" {
		t.Errorf("JSON_QUERY: %s", dumpString(x, true))
	}
	x = fn("SELECT JSON_QUERY(jsonb '{}', '$.a' RETURNING text WITH CONDITIONAL WRAPPER EMPTY ARRAY ON EMPTY EMPTY OBJECT ON ERROR)")
	if x.Returning.Type != pgoid.TEXTOID || x.Wrapper != JsonWrapConditional || !x.UseJSONCoercion || x.Collation != 100 ||
		beh(x.OnEmpty) != "6c:jsonb" || beh(x.OnError) != "7c:jsonb" {
		t.Errorf("JSON_QUERY RETURNING text: %s", dumpString(x, true))
	}
	if x = fn("SELECT JSON_QUERY(jsonb '{}', '$.a' OMIT QUOTES)"); !x.OmitQuotes || !x.UseJSONCoercion || x.Returning.Type != pgoid.JSONBOID {
		t.Errorf("JSON_QUERY OMIT QUOTES: %s", dumpString(x, true))
	}
	if x = fn("SELECT JSON_QUERY(jsonb '{}', '$.a' WITHOUT WRAPPER KEEP QUOTES)"); x.Wrapper != JsonWrapNone || x.OmitQuotes {
		t.Errorf("JSON_QUERY WITHOUT WRAPPER: %s", dumpString(x, true))
	}
	if x = fn("SELECT JSON_QUERY(jsonb '{}', '$.a' RETURNING jsonb DEFAULT '[1]' ON ERROR)"); beh(x.OnError) != "8:jsonb" {
		t.Errorf("JSON_QUERY DEFAULT: %s", beh(x.OnError))
	}

	// The context item is converted to jsonb, by a cast of the text that an unknown literal is, or from json or bytea
	// with FORMAT JSON; a jsonb stays itself.
	for _, tc := range []struct {
		sql string
		raw uint32
	}{
		{"SELECT JSON_QUERY('{}', '$')", pgoid.TEXTOID},
		{"SELECT JSON_QUERY('{}'::json, '$')", pgoid.JSONOID},
		{"SELECT JSON_QUERY('{}'::bytea FORMAT JSON, '$')", pgoid.BYTEAOID},
		{"SELECT JSON_VALUE('{}'::text FORMAT JSON, '$')", pgoid.TEXTOID},
	} {
		x := fn(tc.sql)
		jv, ok := x.Formatted.(*JsonValueExpr)
		if !ok || ExprType(jv.Raw) != tc.raw || ExprType(jv.Formatted) != pgoid.JSONBOID {
			t.Errorf("%s: formatted %#v", tc.sql, x.Formatted)
		}
	}

	// PASSING: the types that jsonpath reads stay what they are, the others go through to_jsonb.
	x = fn("SELECT JSON_VALUE(jsonb '{}', '$' PASSING 1 AS a, 'x'::text AS b, 'x'::name AS c, ARRAY[1] AS d, '{}'::json AS e, true AS f, now() AS g)")
	want := []uint32{pgoid.INT4OID, pgoid.TEXTOID, pgoid.NAMEOID, pgoid.JSONBOID, pgoid.JSONBOID, pgoid.BOOLOID, pgoid.TIMESTAMPTZOID}
	if len(x.PassingNames) != 7 || x.PassingNames[3] != "d" {
		t.Fatalf("PASSING names: %v", x.PassingNames)
	}
	for i, v := range x.PassingValues {
		if ExprType(v) != want[i] {
			t.Errorf("PASSING %s: type %d, want %d", x.PassingNames[i], ExprType(v), want[i])
		}
	}
}

// typeOf names the type of an expression for a test message.
func typeOf(e Expr) string {
	switch ExprType(e) {
	case pgoid.INT4OID:
		return "int4"
	case pgoid.BOOLOID:
		return "bool"
	case pgoid.JSONBOID:
		return "jsonb"
	case pgoid.TEXTOID:
		return "text"
	}
	return "?"
}

// TestJsonFuncErrors: the errors of JSON_EXISTS, JSON_QUERY and JSON_VALUE, as PostgreSQL 18.7 gives them: the code,
// the message, the position, the hint and the detail.
func TestJsonFuncErrors(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql, code, msg string
		at             string // the text at the position of the error, "" for none
		hint, detail   string
	}{
		{"SELECT JSON_VALUE(jsonb '1', '$' RETURNING int FORMAT JSON)", pgerr.SyntaxError, "cannot specify FORMAT JSON in RETURNING clause of JSON_VALUE()", "FORMAT JSON", "", ""},
		{"SELECT JSON_EXISTS(jsonb '1', '$' DEFAULT 1 ON ERROR)", pgerr.SyntaxError, "invalid ON ERROR behavior", "DEFAULT 1", "", "Only ERROR, TRUE, FALSE, or UNKNOWN is allowed in ON ERROR for JSON_EXISTS()."},
		{"SELECT JSON_QUERY(jsonb '1', '$' WITH WRAPPER OMIT QUOTES)", pgerr.SyntaxError, "SQL/JSON QUOTES behavior must not be specified when WITH WRAPPER is used", "JSON_QUERY", "", ""},
		{"SELECT JSON_QUERY(jsonb '1', '$' TRUE ON ERROR)", pgerr.SyntaxError, "invalid ON ERROR behavior", "TRUE", "", "Only ERROR, NULL, EMPTY ARRAY, EMPTY OBJECT, or DEFAULT expression is allowed in ON ERROR for JSON_QUERY()."},
		{"SELECT JSON_QUERY(jsonb '1', '$' UNKNOWN ON EMPTY)", pgerr.SyntaxError, "invalid ON EMPTY behavior", "UNKNOWN", "", "Only ERROR, NULL, EMPTY ARRAY, EMPTY OBJECT, or DEFAULT expression is allowed in ON EMPTY for JSON_QUERY()."},
		{"SELECT JSON_VALUE(jsonb '1', '$' EMPTY ON ERROR)", pgerr.SyntaxError, "invalid ON ERROR behavior", "EMPTY", "", "Only ERROR, NULL, or DEFAULT expression is allowed in ON ERROR for JSON_VALUE()."},
		{"SELECT JSON_VALUE(jsonb '1', '$' EMPTY ARRAY ON EMPTY)", pgerr.SyntaxError, "invalid ON EMPTY behavior", "EMPTY ARRAY", "", "Only ERROR, NULL, or DEFAULT expression is allowed in ON EMPTY for JSON_VALUE()."},
		{"SELECT JSON_VALUE(jsonb '1', 1)", pgerr.DatatypeMismatch, "JSON path expression must be of type jsonpath, not of type integer", "1)", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' RETURNING int DEFAULT 'a' ON ERROR)", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "a"`, "'a'", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' RETURNING text DEFAULT 1 COLLATE \"C\" ON ERROR)", pgerr.DatatypeMismatch, "collations are not supported by type integer", "COLLATE", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' RETURNING text DEFAULT 'x' COLLATE \"C\" ON ERROR)", pgerr.CollationMismatch, "collation of DEFAULT expression conflicts with RETURNING clause", "'x' COLLATE", "", `"C" versus "default"`},
		{"SELECT JSON_VALUE(jsonb '1', '$' DEFAULT 'x' COLLATE \"C\" ON ERROR)", pgerr.CollationMismatch, "collation of DEFAULT expression conflicts with RETURNING clause", "'x' COLLATE", "", `"C" versus "default"`},
		{"SELECT JSON_QUERY(jsonb '1', '$' RETURNING int4 FORMAT JSON)", pgerr.FeatureNotSupported, "cannot use JSON format with non-string output types", "FORMAT JSON", "", ""},
		{"SELECT JSON_QUERY(1, '$')", pgerr.CannotCoerce, "cannot cast type integer to jsonb", "1,", "", ""},
		{"SELECT JSON_QUERY('{}'::bytea, '$')", pgerr.CannotCoerce, "cannot cast type bytea to jsonb", "'{}'", "", ""},
		{"SELECT JSON_EXISTS(1 FORMAT JSON, '$')", pgerr.CannotCoerce, "cannot cast type integer to jsonb", "1 FORMAT", "", ""},
		{"SELECT JSON_QUERY('{}'::text FORMAT JSON ENCODING UTF8, '$')", pgerr.DatatypeMismatch, "JSON ENCODING clause is only allowed for bytea input type", "FORMAT JSON", "", ""},
		{"SELECT JSON_QUERY(jsonb '1', '$' RETURNING anyarray)", pgerr.FeatureNotSupported, "returning pseudo-types is not supported in SQL/JSON functions", "", "", ""},
		{"SELECT JSON_QUERY(jsonb '1', '$' RETURNING text DEFAULT x ON ERROR)", pgerr.UndefinedColumn, `column "x" does not exist`, "x ON", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' DEFAULT (SELECT 1) ON ERROR)", pgerr.DatatypeMismatch, "can only specify a constant, non-aggregate function, or operator expression for DEFAULT", "(SELECT 1)", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' DEFAULT row_number() OVER () ON ERROR)", pgerr.DatatypeMismatch, "can only specify a constant, non-aggregate function, or operator expression for DEFAULT", "row_number", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' DEFAULT sum(1) ON ERROR)", pgerr.DatatypeMismatch, "can only specify a constant, non-aggregate function, or operator expression for DEFAULT", "sum", "", ""},
		{"SELECT JSON_VALUE(jsonb '1', '$' DEFAULT sum(1) OVER () ON ERROR)", pgerr.DatatypeMismatch, "can only specify a constant, non-aggregate function, or operator expression for DEFAULT", "sum", "", ""},
	} {
		pos := 0
		if tc.at != "" {
			pos = strings.Index(tc.sql, tc.at) + 1
			if pos == 0 {
				t.Fatalf("%s: no %q", tc.sql, tc.at)
			}
		}
		_, err := analyzeSQL(t, a, tc.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Position != pos || pe.Hint != tc.hint || pe.Detail != tc.detail {
			t.Errorf("%s: got %#v, want %s %q at %d hint %q detail %q", tc.sql, err, tc.code, tc.msg, pos, tc.hint, tc.detail)
		}
	}
}

// TestJsonFuncVolatility: the volatility of JSON_EXISTS, JSON_QUERY and JSON_VALUE is that of the path (jspIsMutable)
// and of the expressions in them: a path with a datetime method that makes a value that depends on a setting is not
// immutable, and neither is a path that is not a constant.
func TestJsonFuncVolatility(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql  string
		want byte
	}{
		{"SELECT JSON_VALUE(jsonb '{}', '$.a')", 'i'},
		{"SELECT JSON_VALUE(jsonb '{}', '$.a.datetime()')", 'i'},
		{"SELECT JSON_VALUE(jsonb '{}', '$.a.date()')", 's'},
		{"SELECT JSON_EXISTS(jsonb '{}', '$.a.timestamp_tz()')", 's'},
		{"SELECT JSON_VALUE(jsonb '{}', '$ ? (@.a.datetime(\"YYYY\") < $x)' PASSING now() AS x)", 's'},
		{"SELECT JSON_VALUE(jsonb '{}', '$ ? (@.a.datetime(\"YYYY\") < $x)' PASSING current_date AS x)", 's'},
		{"SELECT JSON_VALUE(jsonb '{}', '$ ? (@.a.datetime(\"YYYY\") < $x)' PASSING '2020-01-01'::date AS x)", 'i'},
		{"SELECT JSON_VALUE(jsonb '{}', '$ ? (@.a.datetime(\"YYYY\") < $x)' PASSING '2020-01-01'::timestamptz AS x)", 's'},
		{"SELECT JSON_VALUE(jsonb '{}', ('$' || now()::text)::jsonpath)", 's'},
		{"SELECT JSON_VALUE(jsonb '{}', '$.a' DEFAULT now()::text ON ERROR)", 's'},
		{"SELECT JSON_QUERY(jsonb '{}', '$.a' DEFAULT '[1]' ON ERROR)", 'i'},
		{"SELECT JSON_VALUE(jsonb '{}', NULL)", 'i'},
		{"SELECT JSON_VALUE(jsonb '{}', '$.a' PASSING random() AS x)", 'v'},
	} {
		e, err := analyzeSQL(t, a, tc.sql)
		if err != nil {
			t.Fatalf("%s: %v", tc.sql, err)
		}
		if got := Volatility(e); got != tc.want {
			t.Errorf("%s: volatility %c, want %c", tc.sql, got, tc.want)
		}
	}
}
