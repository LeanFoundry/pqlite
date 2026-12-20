package parser

import (
	"strings"
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// selectTarget is the first target expression of a one-statement SELECT.
func selectTarget(t *testing.T, sql string) nodes.Node {
	t.Helper()
	list, err := Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	sel := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
	return sel.TargetList.Items[0].(*nodes.ResTarget).Val
}

// TestJsonConstructorNodes pins what gram.y gives the SQL/JSON constructors: the location of the keyword, a format
// that is always there (JS_FORMAT_DEFAULT with no location when none is written, the location of FORMAT when it is),
// the format of a RETURNING clause, and ABSENT ON NULL as the default of an array.
func TestJsonConstructorNodes(t *testing.T) {
	const def = nodes.JS_FORMAT_DEFAULT
	checkFormat := func(what string, f *nodes.JsonFormat, typ nodes.JsonFormatType, enc nodes.JsonEncoding, loc int) {
		t.Helper()
		if f == nil {
			t.Errorf("%s: no format", what)
		} else if f.FormatType != typ || f.Encoding != enc || f.Loc.Start != loc {
			t.Errorf("%s: format type %d encoding %d at %d, want %d, %d at %d", what, f.FormatType, f.Encoding, f.Loc.Start, typ, enc, loc)
		}
	}

	obj := selectTarget(t, "SELECT JSON_OBJECT('a': 1 FORMAT JSON ENCODING UTF8, 'b': 2 RETURNING text FORMAT JSON)").(*nodes.JsonObjectConstructor)
	if obj.Loc.Start != 7 {
		t.Errorf("JSON_OBJECT starts at %d, want 7", obj.Loc.Start)
	}
	kv := obj.Exprs.Items
	checkFormat("first value", kv[0].(*nodes.JsonKeyValue).Value.Format, nodes.JS_FORMAT_JSON, nodes.JS_ENC_UTF8, 26)
	checkFormat("second value", kv[1].(*nodes.JsonKeyValue).Value.Format, def, nodes.JS_ENC_DEFAULT, -1)
	if obj.Output == nil || obj.Output.Returning == nil {
		t.Fatalf("JSON_OBJECT RETURNING: %#v", obj.Output)
	}
	checkFormat("RETURNING", obj.Output.Returning.Format, nodes.JS_FORMAT_JSON, nodes.JS_ENC_DEFAULT, 75)

	obj = selectTarget(t, "SELECT JSON_OBJECT(RETURNING jsonb)").(*nodes.JsonObjectConstructor)
	checkFormat("RETURNING without FORMAT", obj.Output.Returning.Format, def, nodes.JS_ENC_DEFAULT, -1)
	if obj.Loc.Start != 7 || obj.AbsentOnNull || obj.UniqueKeys {
		t.Errorf("JSON_OBJECT(RETURNING jsonb): %#v", obj)
	}

	for _, c := range []struct {
		sql    string
		absent bool
	}{
		{"SELECT JSON_ARRAY()", true},
		{"SELECT JSON_ARRAY(RETURNING jsonb)", true},
		{"SELECT JSON_ARRAY(1)", true},
		{"SELECT JSON_ARRAY(1 NULL ON NULL)", false},
		{"SELECT JSON_ARRAY(1 ABSENT ON NULL)", true},
	} {
		arr := selectTarget(t, c.sql).(*nodes.JsonArrayConstructor)
		if arr.Loc.Start != 7 || arr.AbsentOnNull != c.absent {
			t.Errorf("%s: location %d, absent on null %v", c.sql, arr.Loc.Start, arr.AbsentOnNull)
		}
	}
	q := selectTarget(t, "SELECT JSON_ARRAY(SELECT 1 FORMAT JSON RETURNING json)").(*nodes.JsonArrayQueryConstructor)
	if q.Loc.Start != 7 || !q.AbsentOnNull {
		t.Errorf("JSON_ARRAY(query): location %d, absent on null %v", q.Loc.Start, q.AbsentOnNull)
	}
	checkFormat("JSON_ARRAY(query)", q.Format, nodes.JS_FORMAT_JSON, nodes.JS_ENC_DEFAULT, 27)
	checkFormat("JSON_ARRAY(query) RETURNING", q.Output.Returning.Format, def, nodes.JS_ENC_DEFAULT, -1)
	q = selectTarget(t, "SELECT JSON_ARRAY(SELECT 1)").(*nodes.JsonArrayQueryConstructor)
	checkFormat("JSON_ARRAY(query) without FORMAT", q.Format, def, nodes.JS_ENC_DEFAULT, -1)

	list, err := Parse("SELECT JSON('{}' FORMAT JSON WITH UNIQUE KEYS), JSON_SCALAR(1), JSON_SERIALIZE('{}' RETURNING bytea)")
	if err != nil {
		t.Fatal(err)
	}
	tl := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt).TargetList.Items
	parse := tl[0].(*nodes.ResTarget).Val.(*nodes.JsonParseExpr)
	if parse.Loc.Start != 7 || !parse.UniqueKeys {
		t.Errorf("JSON(): %#v", parse)
	}
	checkFormat("JSON() value", parse.Expr.Format, nodes.JS_FORMAT_JSON, nodes.JS_ENC_DEFAULT, 17)
	if sc := tl[1].(*nodes.ResTarget).Val.(*nodes.JsonScalarExpr); sc.Loc.Start != 48 {
		t.Errorf("JSON_SCALAR starts at %d, want 48", sc.Loc.Start)
	}
	ser := tl[2].(*nodes.ResTarget).Val.(*nodes.JsonSerializeExpr)
	if ser.Loc.Start != 64 || ser.Output.Returning == nil {
		t.Errorf("JSON_SERIALIZE: location %d, output %#v", ser.Loc.Start, ser.Output)
	}
	checkFormat("JSON_SERIALIZE value", ser.Expr.Format, def, nodes.JS_ENC_DEFAULT, -1)

	// The aggregates: the location of the keyword is that of the constructor.
	list, err = Parse("SELECT JSON_OBJECTAGG(k: v), JSON_ARRAYAGG(v) FILTER (WHERE v > 1)")
	if err != nil {
		t.Fatal(err)
	}
	tl = list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt).TargetList.Items
	if oa := tl[0].(*nodes.ResTarget).Val.(*nodes.JsonObjectAgg); oa.Constructor.Loc.Start != 7 {
		t.Errorf("JSON_OBJECTAGG constructor at %d, want 7", oa.Constructor.Loc.Start)
	}
	aa := tl[1].(*nodes.ResTarget).Val.(*nodes.JsonArrayAgg)
	if aa.Constructor.Loc.Start != 29 || !aa.AbsentOnNull {
		t.Errorf("JSON_ARRAYAGG: constructor at %d, absent on null %v", aa.Constructor.Loc.Start, aa.AbsentOnNull)
	}

	// IS JSON has a format too.
	is := selectTarget(t, "SELECT x IS JSON OBJECT WITH UNIQUE").(*nodes.JsonIsPredicate)
	checkFormat("IS JSON", is.Format, def, nodes.JS_ENC_DEFAULT, -1)
	if is.ItemType != nodes.JS_TYPE_OBJECT || !is.UniqueKeys {
		t.Errorf("IS JSON OBJECT WITH UNIQUE: %#v", is)
	}
}

// TestJsonUnknownEncoding: gram.y refuses an encoding other than UTF8, UTF16 and UTF32 at the position of its name.
func TestJsonUnknownEncoding(t *testing.T) {
	const sql = "SELECT JSON_OBJECT(RETURNING text FORMAT JSON ENCODING INVALID_ENCODING)"
	_, err := Parse(sql)
	pe, ok := err.(*ParseError)
	if !ok || pe.Code != "22023" || pe.Message != "unrecognized JSON encoding: invalid_encoding" || pe.Position != strings.Index(sql, "INVALID_ENCODING") {
		t.Errorf("got %#v", err)
	}
}

// TestJsonArrayQueryFormat: FORMAT JSON after the query of JSON_ARRAY(query) is the format clause, not the alias of
// the query's last target (gram.y reads FORMAT as FORMAT_LA before JSON), and ABSENT after it is a syntax error.
func TestJsonArrayQueryFormat(t *testing.T) {
	for _, sql := range []string{
		"SELECT JSON_ARRAY(SELECT b FROM t FORMAT JSON)",
		"SELECT JSON_ARRAY(SELECT b FROM t FORMAT JSON RETURNING text)",
		"SELECT JSON_ARRAY(SELECT b FROM t FORMAT JSON ENCODING UTF8 RETURNING bytea)",
		"SELECT JSON_ARRAY(SELECT b FROM t ORDER BY b FORMAT JSON)",
	} {
		if _, err := Parse(sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
	const bad = "SELECT JSON_ARRAY(SELECT b FROM t FORMAT JSON ABSENT ON NULL)"
	_, err := Parse(bad)
	pe, ok := err.(*ParseError)
	if !ok || pe.Message != `syntax error at or near "ABSENT"` || pe.Position != strings.Index(bad, "ABSENT") {
		t.Errorf("%s: %#v", bad, err)
	}
	// FORMAT stays an alias before anything but JSON.
	if _, err := Parse("SELECT a FROM t format"); err != nil {
		t.Errorf("FORMAT as an alias: %v", err)
	}
}

// TestJsonFuncExprNodes pins the locations that gram.y gives JSON_EXISTS, JSON_QUERY and JSON_VALUE: that of the
// keyword, and that of each ON ERROR or ON EMPTY behavior (its first token, DEFAULT included).
func TestJsonFuncExprNodes(t *testing.T) {
	for _, c := range []struct {
		sql             string
		op              nodes.JsonExprOp
		empty, errorLoc int
	}{
		{"SELECT JSON_EXISTS(js, '$' ERROR ON ERROR)", nodes.JSON_EXISTS_OP, -1, 27},
		{"SELECT JSON_QUERY(js, '$' EMPTY ARRAY ON EMPTY DEFAULT '[]' ON ERROR)", nodes.JSON_QUERY_OP, 26, 47},
		{"SELECT JSON_VALUE(js, '$' NULL ON EMPTY ERROR ON ERROR)", nodes.JSON_VALUE_OP, 26, 40},
	} {
		f := selectTarget(t, c.sql).(*nodes.JsonFuncExpr)
		if f.Op != c.op || f.Loc.Start != 7 {
			t.Errorf("%s: op %d at %d, want %d at 7", c.sql, f.Op, f.Loc.Start, c.op)
		}
		if f.OnEmpty != nil && f.OnEmpty.Loc.Start != c.empty || f.OnEmpty == nil && c.empty != -1 {
			t.Errorf("%s: ON EMPTY behavior %#v, want at %d", c.sql, f.OnEmpty, c.empty)
		}
		if f.OnError == nil || f.OnError.Loc.Start != c.errorLoc {
			t.Errorf("%s: ON ERROR behavior %#v, want at %d", c.sql, f.OnError, c.errorLoc)
		}
	}
}
