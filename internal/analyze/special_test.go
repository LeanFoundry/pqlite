package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestSpecial covers the shapes of the special forms that the recorded rows do not show or that
// omni and PostgreSQL build differently: flattening, the NULL forms of DISTINCT, the IN chain,
// the CASE placeholder, and the forms that are 0A000.
func TestSpecial(t *testing.T) {
	a := testAnalyzer(t)
	analyze := func(sql string) Expr {
		t.Helper()
		e, err := analyzeSQL(t, a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return e
	}

	// AND and OR flatten the left operand only.
	if b, ok := analyze("SELECT true AND false AND true").(*BoolExpr); !ok || b.Op != AndExpr || len(b.Args) != 3 {
		t.Errorf("a AND b AND c: got %#v", b)
	}
	if b, ok := analyze("SELECT (true OR false) OR true").(*BoolExpr); !ok || b.Op != OrExpr || len(b.Args) != 3 {
		t.Errorf("(a OR b) OR c: got %#v", b)
	}
	if b, ok := analyze("SELECT true AND (false AND true)").(*BoolExpr); !ok || len(b.Args) != 2 {
		t.Errorf("a AND (b AND c): got %#v", b)
	} else if inner, ok := b.Args[1].(*BoolExpr); !ok || len(inner.Args) != 2 {
		t.Errorf("a AND (b AND c): right side %#v", b.Args[1])
	}

	// A NULL literal makes a NullTest, with no NOT on top.
	for _, tc := range []struct {
		sql  string
		test NullTestType
	}{
		{"SELECT 1 IS DISTINCT FROM NULL", IsNotNull},
		{"SELECT NULL IS DISTINCT FROM 1", IsNotNull},
		{"SELECT 1 IS NOT DISTINCT FROM NULL", IsNull},
	} {
		if n, ok := analyze(tc.sql).(*NullTest); !ok || n.Test != tc.test || n.ArgIsRow || ExprType(n.Arg) != pgoid.INT4OID {
			t.Errorf("%s: got %#v", tc.sql, n)
		}
	}
	if b, ok := analyze("SELECT 1 IS NOT DISTINCT FROM 2").(*BoolExpr); !ok || b.Op != NotExpr || len(b.Args) != 1 {
		t.Errorf("IS NOT DISTINCT FROM: got %#v", b)
	} else if _, ok := b.Args[0].(*DistinctExpr); !ok {
		t.Errorf("IS NOT DISTINCT FROM: argument %#v", b.Args[0])
	}

	// NULLIF has the type of its first argument after the operator's coercion.
	if e := analyze("SELECT NULLIF('a'::varchar, 'b'::text)"); ExprType(e) != pgoid.TEXTOID {
		t.Errorf("NULLIF(varchar, text): type %d, want text", ExprType(e))
	}
	if n, ok := analyze("SELECT NULLIF(1::int2, 1::int8)").(*NullIfExpr); !ok || n.ResultType != pgoid.INT2OID {
		t.Errorf("NULLIF(int2, int8): got %#v", n)
	}

	// IN: the items without Vars are one array, the others a left-nested chain.
	if s, ok := analyze("SELECT 1 IN (1, 2, 3)").(*ScalarArrayOpExpr); !ok || !s.UseOr {
		t.Errorf("IN list: got %#v", s)
	} else if arr, ok := s.Args[1].(*ArrayExpr); !ok || len(arr.Elems) != 3 || arr.ElemType != pgoid.INT4OID || arr.Loc != -1 {
		t.Errorf("IN list: array %#v", s.Args[1])
	}
	if s, ok := analyze("SELECT 1 NOT IN (1, 2)").(*ScalarArrayOpExpr); !ok || s.UseOr {
		t.Errorf("NOT IN list: got %#v", s)
	}
	b, ok := analyze("SELECT relpages IN (1, relpages, 2, reltuples::int4) AS x FROM pg_class").(*BoolExpr)
	if !ok || b.Op != OrExpr || len(b.Args) != 2 {
		t.Fatalf("IN with Vars: got %#v", b)
	}
	if _, ok := b.Args[0].(*BoolExpr); !ok {
		// the array of 1 and 2 first, then the two Var items
		t.Errorf("IN with Vars: chain %#v", b.Args[0])
	}
	if _, ok := b.Args[1].(*OpExpr); !ok {
		t.Errorf("IN with Vars: last item %#v", b.Args[1])
	}
	if b, ok := analyze("SELECT relpages NOT IN (relpages, 1) FROM pg_class").(*BoolExpr); !ok || b.Op != AndExpr {
		t.Errorf("NOT IN with Vars: got %#v", b)
	}

	// BETWEEN SYMMETRIC is two ranges.
	if b, ok := analyze("SELECT 1 NOT BETWEEN SYMMETRIC 2 AND 0").(*BoolExpr); !ok || b.Op != AndExpr || len(b.Args) != 2 {
		t.Errorf("NOT BETWEEN SYMMETRIC: got %#v", b)
	} else if or, ok := b.Args[0].(*BoolExpr); !ok || or.Op != OrExpr || len(or.Args) != 2 {
		t.Errorf("NOT BETWEEN SYMMETRIC: first %#v", b.Args[0])
	}

	// CASE with an argument compares a placeholder; an unknown argument is text.
	c, ok := analyze("SELECT CASE 'a' WHEN 'b' THEN 1 ELSE 2 END").(*CaseExpr)
	if !ok || ExprType(c.Arg) != pgoid.TEXTOID || len(c.Whens) != 1 || c.Type != pgoid.INT4OID {
		t.Fatalf("CASE arg: got %#v", c)
	}
	if op, ok := c.Whens[0].Cond.(*OpExpr); !ok {
		t.Errorf("CASE arg: condition %#v", c.Whens[0].Cond)
	} else if ph, ok := op.Args[0].(*CaseTestExpr); !ok || ph.Type != pgoid.TEXTOID {
		t.Errorf("CASE arg: placeholder %#v", op.Args[0])
	}
	// The default result is not a NULL of type unknown, and comes first in the common type.
	if c, ok := analyze("SELECT CASE WHEN true THEN 1 END").(*CaseExpr); !ok || c.Type != pgoid.INT4OID ||
		!c.Default.(*Const).IsNull || ExprType(c.Default) != pgoid.INT4OID {
		t.Errorf("CASE without ELSE: got %#v", c)
	}

	// An unknown argument of COLLATE stays unknown: pg_typeof('a' COLLATE "C") is unknown on 18.7.
	if e, ok := analyze(`SELECT 'a' COLLATE "C"`).(*CollateExpr); !ok || ExprType(e) != pgoid.UNKNOWNOID || e.CollOID != 950 || e.Loc != 11 {
		t.Errorf("COLLATE: got %#v", e)
	}

	// SQL value functions.
	for _, tc := range []struct {
		sql string
		typ uint32
	}{
		{"SELECT CURRENT_USER", pgoid.NAMEOID},
		{"SELECT CURRENT_DATE", pgoid.DATEOID},
		{"SELECT CURRENT_TIME", pgoid.TIMETZOID},
		{"SELECT LOCALTIME", pgoid.TIMEOID},
		{"SELECT LOCALTIMESTAMP", pgoid.TIMESTAMPOID},
	} {
		if s, ok := analyze(tc.sql).(*SQLValueFunction); !ok || s.Type != tc.typ || s.TypMod != -1 || s.Loc != 7 {
			t.Errorf("%s: got %#v", tc.sql, s)
		}
	}

	// A precision is the typmod of the value function.
	for _, tc := range []struct {
		sql    string
		op     SVFOp
		typ    uint32
		typmod int32
	}{
		{"SELECT CURRENT_TIME(3)", SVFCurrentTimeN, pgoid.TIMETZOID, 3},
		{"SELECT LOCALTIME(0)", SVFLocalTimeN, pgoid.TIMEOID, 0},
	} {
		if s, ok := analyze(tc.sql).(*SQLValueFunction); !ok || s.Op != tc.op || s.Type != tc.typ || s.TypMod != tc.typmod {
			t.Errorf("%s: got %#v", tc.sql, s)
		}
	}

	// IS NULL does not coerce its argument.
	if n, ok := analyze("SELECT 'a' IS NULL").(*NullTest); !ok || ExprType(n.Arg) != pgoid.UNKNOWNOID {
		t.Errorf("IS NULL: got %#v", n)
	}

	// The location of AND, OR, IS NULL and the boolean tests is that of the operator token, so
	// ExprLocation, which takes the leftmost of it and the arguments, gives PostgreSQL's position.
	// A flattened chain keeps the token of its first operator.
	for _, tc := range []struct {
		sql string
		pos int
	}{
		{"SELECT CASE WHEN true THEN (1 = 1) AND true ELSE 1 END", 29},
		{"SELECT CASE WHEN true THEN (1) IS NULL ELSE 1 END", 29},
		{"SELECT CASE WHEN true THEN true AND false AND true ELSE 1 END", 28},
		{"SELECT CASE WHEN true THEN (true OR false) OR (1=1) ELSE 1 END", 29},
		{"SELECT CASE WHEN true THEN true IS NOT UNKNOWN ELSE 1 END", 28},
	} {
		_, err := analyzeSQL(t, a, tc.sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.DatatypeMismatch || pe.Message != "CASE types integer and boolean cannot be matched" || pe.Position != tc.pos {
			t.Errorf("%s: got %v, want 42804 at position %d", tc.sql, err, tc.pos)
		}
	}

	for _, tc := range []struct{ sql, msg string }{
		{"SELECT ARRAY(SELECT ARRAY[1])", "ARRAY(SELECT ...) over a column that is an array is not supported in pqlite yet"},
	} {
		_, err := analyzeSQL(t, a, tc.sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != tc.msg {
			t.Errorf("%s: got %v, want 0A000 %q", tc.sql, err, tc.msg)
		}
	}
	// ARRAY(SELECT ...) has the array type of its column; a type without one is 42704 (exprType, nodeFuncs.c:112).
	if _, err := analyzeSQL(t, a, "SELECT ARRAY(SELECT NULL::void)"); err == nil || err.(*pgerr.Error).Code != pgerr.UndefinedObject ||
		err.(*pgerr.Error).Message != "could not find array type for data type void" {
		t.Errorf("ARRAY(SELECT NULL::void): got %v, want 42704", err)
	}
}

// OVERLAPS is the function overlaps of pg_catalog, with the location of the OVERLAPS token (gram.y,
// the rule for row OVERLAPS row); the parser refuses a row of the wrong size.
func TestOverlaps(t *testing.T) {
	a := testAnalyzer(t)
	e, err := analyzeSQL(t, a, "SELECT (timestamp '2001-01-01', timestamp '2001-02-01') OVERLAPS (timestamp '2001-01-15', timestamp '2001-03-01')")
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := e.(*FuncExpr); !ok || f.FuncID != pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_TIMESTAMP || len(f.Args) != 4 || ExprType(e) != pgoid.BOOLOID {
		t.Errorf("OVERLAPS: got %#v", e)
	}
	const sql = "SELECT (1,2) OVERLAPS (4,5)"
	_, err = analyzeSQL(t, a, sql)
	const msg = "function pg_catalog.overlaps(integer, integer, integer, integer) does not exist"
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.UndefinedFunction || pe.Message != msg || pe.Position != 14 {
		t.Errorf("%s: got %v, want 42883 %q at 14", sql, err, msg)
	}
}
