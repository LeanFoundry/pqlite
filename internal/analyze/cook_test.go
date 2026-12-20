package analyze

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

const cookRelOID = 16500

// cookRel returns an Analyzer over a catalog that holds the table ck(a integer, b text), and the
// pg_class row of the table.
func cookRel(t testing.TB) (*Analyzer, *catalog.Class) {
	t.Helper()
	cl := &catalog.Class{OID: cookRelOID, Name: "ck", Namespace: 2200, Type: cookRelOID + 1, Owner: 10, AM: 2, Kind: 'r', Persistence: 'p', NAtts: 2}
	a := testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		ctx := context.Background()
		if err := tx.InsertClass(ctx, cl); err != nil {
			t.Fatal(err)
		}
		for i, c := range []struct {
			name string
			typ  uint32
			ln   int16
		}{{"a", pgoid.INT4OID, 4}, {"b", pgoid.TEXTOID, -1}} {
			at := &catalog.Attribute{RelID: cookRelOID, Name: c.name, TypeID: c.typ, Len: c.ln, Num: int16(i + 1), TypMod: -1, IsLocal: true}
			if err := tx.InsertAttribute(ctx, at); err != nil {
				t.Fatal(err)
			}
		}
	})
	return a, cl
}

// TestCookRefusals covers the messages that PostgreSQL gives for what a DEFAULT, a CHECK, an index
// expression and an index predicate may not contain, with the position of the offending node.
func TestCookRefusals(t *testing.T) {
	a, cl := cookRel(t)
	ctx := context.Background()
	tests := []struct {
		how  string // default, check, index or predicate
		sql  string
		code string
		msg  string
		pos  int
	}{
		{"default", "SELECT (SELECT 1)", pgerr.FeatureNotSupported, "cannot use subquery in DEFAULT expression", 8},
		{"default", "SELECT a", pgerr.FeatureNotSupported, "cannot use column reference in DEFAULT expression", 8},
		{"default", "SELECT sum(1)", pgerr.GroupingError, "aggregate functions are not allowed in DEFAULT expressions", 8},
		{"default", "SELECT now()", pgerr.DatatypeMismatch, `column "a" is of type integer but default expression is of type timestamp with time zone`, 0},
		{"default", "SELECT generate_series(1, 2)", pgerr.FeatureNotSupported, "set-returning functions are not allowed in DEFAULT expressions", 8},
		{"default", "SELECT sum(1) OVER ()", pgerr.WindowingError, "window functions are not allowed in DEFAULT expressions", 8},
		{"check", "SELECT (SELECT 1) > 0", pgerr.FeatureNotSupported, "cannot use subquery in check constraint", 8},
		{"check", "SELECT sum(a) > 0", pgerr.GroupingError, "aggregate functions are not allowed in check constraints", 8},
		{"check", "SELECT sum(a) OVER () > 0", pgerr.WindowingError, "window functions are not allowed in check constraints", 8},
		{"check", "SELECT generate_series(1, 2) > 0", pgerr.FeatureNotSupported, "set-returning functions are not allowed in check constraints", 8},
		{"check", "SELECT a", pgerr.DatatypeMismatch, "argument of CHECK must be type boolean, not type integer", 8},
		{"check", "SELECT ctid > 0", pgerr.InvalidColumnReference, `system column "ctid" reference in check constraint is invalid`, 8},
		{"check", "SELECT z > 0", pgerr.UndefinedColumn, `column "z" does not exist`, 8},
		{"index", "SELECT (SELECT 1)", pgerr.FeatureNotSupported, "cannot use subquery in index expression", 8},
		{"index", "SELECT sum(a)", pgerr.GroupingError, "aggregate functions are not allowed in index expressions", 8},
		{"predicate", "SELECT (SELECT 1) > 0", pgerr.FeatureNotSupported, "cannot use subquery in index predicate", 8},
		{"predicate", "SELECT sum(a) > 0", pgerr.GroupingError, "aggregate functions are not allowed in index predicates", 8},
	}
	for _, c := range tests {
		target, _ := parseTarget(t, c.sql)
		var err error
		switch c.how {
		case "default":
			_, err = a.CookDefault(ctx, c.sql, target, pgoid.INT4OID, -1, "a")
		case "check":
			_, err = a.CookCheck(ctx, c.sql, target, cl)
		default:
			kind := ExprKindIndexExpression
			if c.how == "predicate" {
				kind = ExprKindIndexPredicate
			}
			sc := &Scope{Items: []*ScopeItem{{Name: "ck", RTIndex: 1, RelID: cookRelOID, RelVisible: true, ColsVisible: true,
				Cols: []ScopeCol{{Name: "a", AttNum: 1, Type: pgoid.INT4OID, TypMod: -1, RT: 1, RTSyn: 1, AttSyn: 1}}}}}
			_, err = a.Expr(ctx, c.sql, target, sc, kind)
		}
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Errorf("%s %q: error %v (%T), want %s %q", c.how, c.sql, err, err, c.code, c.msg)
			continue
		}
		if pe.Code != c.code || pe.Message != c.msg || pe.Position != c.pos {
			t.Errorf("%s %q: %s %q at %d, want %s %q at %d", c.how, c.sql, pe.Code, pe.Message, pe.Position, c.code, c.msg, c.pos)
		}
	}
}

// TestCookDefault: cookDefault (heap.c:3717) coerces to the column's type and typmod as an
// assignment does.
func TestCookDefault(t *testing.T) {
	a, _ := cookRel(t)
	ctx := context.Background()
	tests := []struct {
		sql    string
		typ    uint32
		typmod int32
		want   string // Dump of the result
	}{
		{"SELECT 1 + 1", pgoid.INT4OID, -1, "OPEXPR"},
		{"SELECT '7'", pgoid.INT4OID, -1, "CONST"},
		{"SELECT 1", pgoid.INT8OID, -1, "FUNCEXPR"},
		{"SELECT 'ab'", pgoid.VARCHAROID, 6, "FUNCEXPR"},
	}
	for _, c := range tests {
		target, _ := parseTarget(t, c.sql)
		e, err := a.CookDefault(ctx, c.sql, target, c.typ, c.typmod, "a")
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if ExprType(e) != c.typ {
			t.Errorf("%s: type %d, want %d", c.sql, ExprType(e), c.typ)
		}
		s, err := MarshalNode(e)
		if err != nil {
			t.Fatal(err)
		}
		if len(s) < len(c.want) || s[1:1+len(c.want)] != c.want {
			t.Errorf("%s: stored %s, want a %s", c.sql, s, c.want)
		}
	}
}

// TestCookCheck: cookConstraint (heap.c:3798) gives a boolean expression over the one relation.
func TestCookCheck(t *testing.T) {
	a, cl := cookRel(t)
	ctx := context.Background()
	target, _ := parseTarget(t, "SELECT a > 0 AND b <> 'x'")
	e, err := a.CookCheck(ctx, "SELECT a > 0 AND b <> 'x'", target, cl)
	if err != nil {
		t.Fatal(err)
	}
	if ExprType(e) != pgoid.BOOLOID {
		t.Fatalf("type %d, want bool", ExprType(e))
	}
	var atts []int16
	Walk(e, func(n Expr) bool {
		if v, ok := n.(*Var); ok {
			if v.RT != 1 || v.LevelsUp != 0 {
				t.Errorf("Var %+v, want range table entry 1, level 0", v)
			}
			atts = append(atts, v.Att)
		}
		return true
	})
	if len(atts) != 2 || atts[0] != 1 || atts[1] != 2 {
		t.Errorf("columns %v, want [1 2]", atts)
	}
	// A column of another table is not visible.
	target, _ = parseTarget(t, "SELECT other.a > 0")
	_, err = a.CookCheck(ctx, "SELECT other.a > 0", target, cl)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.UndefinedTable {
		t.Errorf("other.a: %v, want 42P01", err)
	}
}

// TestCookColumnTransform: the expression of ALTER COLUMN TYPE is the column or the USING expression,
// coerced as an assignment, and the errors have PostgreSQL's hints (tablecmds.c:15127).
func TestCookColumnTransform(t *testing.T) {
	a, cl := cookRel(t)
	ctx := context.Background()
	attrs := []*catalog.Attribute{
		{RelID: cookRelOID, Name: "a", TypeID: pgoid.INT4OID, Num: 1, TypMod: -1, Len: 4},
		{RelID: cookRelOID, Name: "b", TypeID: pgoid.TEXTOID, Num: 2, TypMod: -1, Len: -1},
	}
	using := func(sql string) (Expr, error) { return a.CookUsing(ctx, sql, mustTarget(t, sql), cl) }
	// No USING: the column, cast when the type differs.
	e, err := a.CoerceColumnTransform(ctx, nil, attrs[0], pgoid.INT8OID, -1)
	if err != nil {
		t.Fatal(err)
	}
	if ExprType(e) != pgoid.INT8OID {
		t.Errorf("type %d, want int8", ExprType(e))
	}
	// USING: the expression over the old columns.
	u, err := using("SELECT length(b)")
	if err != nil {
		t.Fatal(err)
	}
	e, err = a.CoerceColumnTransform(ctx, u, attrs[1], pgoid.INT4OID, -1)
	if err != nil {
		t.Fatal(err)
	}
	if ExprType(e) != pgoid.INT4OID {
		t.Errorf("type %d, want int4", ExprType(e))
	}
	// No assignment cast.
	_, err = a.CoerceColumnTransform(ctx, nil, attrs[1], pgoid.INT4OID, -1)
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.DatatypeMismatch || pe.Message != `column "b" cannot be cast automatically to type integer` ||
		pe.Hint != `You might need to specify "USING b::integer".` {
		t.Errorf("no USING: %v", err)
	}
	u, err = using("SELECT a::text")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.CoerceColumnTransform(ctx, u, attrs[0], pgoid.INT4OID, -1)
	pe, ok = err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.DatatypeMismatch || pe.Message != `result of USING clause for column "a" cannot be cast automatically to type integer` ||
		pe.Hint != "You might need to add an explicit cast." {
		t.Errorf("USING: %v", err)
	}
	_, err = using("SELECT nosuch")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.UndefinedColumn || pe.Position != 8 {
		t.Errorf("unknown column: %v", err)
	}
}

// TestCoerceDefault: the default of a column that changes its type is cast to it as an assignment, and
// an implicit cast at its top is not kept (tablecmds.c:15605).
func TestCoerceDefault(t *testing.T) {
	a, _ := cookRel(t)
	ctx := context.Background()
	def, err := a.CookDefault(ctx, "SELECT 5", mustTarget(t, "SELECT 5"), pgoid.INT4OID, -1, "a")
	if err != nil {
		t.Fatal(err)
	}
	e, err := a.CoerceDefault(ctx, def, pgoid.INT8OID, -1, "a")
	if err != nil || ExprType(e) != pgoid.INT8OID {
		t.Fatalf("to int8: %v, %v", e, err)
	}
	def, err = a.CookDefault(ctx, "SELECT 'x'", mustTarget(t, "SELECT 'x'"), pgoid.TEXTOID, -1, "b")
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.CoerceDefault(ctx, def, pgoid.BOOLOID, -1, "b")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.DatatypeMismatch || pe.Message != `default for column "b" cannot be cast automatically to type boolean` {
		t.Errorf("text to boolean: %v", err)
	}
}

func mustTarget(t testing.TB, sql string) nodes.Node {
	t.Helper()
	n, _ := parseTarget(t, sql)
	return n
}
