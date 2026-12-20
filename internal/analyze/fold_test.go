package analyze

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// fakeCall is the CallFunc of the tests: the int4 and text functions of the fold rows, by pg_proc OID.
func fakeCall(oid, _ uint32, args []pgtypes.Datum) (pgtypes.Datum, bool, error) {
	var a, b int64
	if len(args) == 2 {
		var ok bool
		if a, ok = args[0].(int64); ok {
			b, ok = args[1].(int64)
		}
		if !ok && oid != 1258 {
			return nil, false, nil
		}
	}
	boolean := func(v bool) (pgtypes.Datum, bool, error) {
		if v {
			return int64(1), true, nil
		}
		return int64(0), true, nil
	}
	arith := func(v int64) (pgtypes.Datum, bool, error) {
		if v < math.MinInt32 || v > math.MaxInt32 {
			return nil, true, pgerr.New(pgerr.NumericValueOutOfRange, "integer out of range")
		}
		return v, true, nil
	}
	switch oid {
	case 177: // int4pl
		return arith(a + b)
	case 181: // int4mi
		return arith(a - b)
	case 141: // int4mul
		return arith(a * b)
	case 154, 156: // int4div, int4mod
		if b == 0 {
			return nil, true, pgerr.New(pgerr.DivisionByZero, "division by zero")
		}
		if oid == 154 {
			return arith(a / b)
		}
		return arith(a % b)
	case 65: // int4eq
		return boolean(a == b)
	case 144: // int4ne
		return boolean(a != b)
	case 66: // int4lt
		return boolean(a < b)
	case 147: // int4gt
		return boolean(a > b)
	case 149: // int4le
		return boolean(a <= b)
	case 150: // int4ge
		return boolean(a >= b)
	case 212: // int4um
		if v, ok := args[0].(int64); ok {
			return arith(-v)
		}
	case 481: // int8(int4)
		return args[0], true, nil
	case 1258: // textcat
		if x, ok := args[0].(string); ok {
			if y, ok := args[1].(string); ok {
				return x + y, true, nil
			}
		}
	}
	return nil, false, nil
}

// constText is the text output of a Const, or "NULL".
func constText(t *testing.T, a *Analyzer, e Expr) string {
	t.Helper()
	c, ok := e.(*Const)
	if !ok {
		t.Fatalf("want a Const, got %#v", e)
	}
	if c.IsNull {
		return "NULL"
	}
	pt, ok := pgtypes.Lookup(c.Type)
	if !ok {
		t.Fatalf("no codec for type %d", c.Type)
	}
	s, err := pt.Out(c.Val, a.Env)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestFold covers the rules of eval_const_expressions: what folds, what stays, what fails.
func TestFold(t *testing.T) {
	a := testAnalyzer(t)
	withCall := *a
	withCall.Call = fakeCall
	ctx := t.Context()
	fold := func(a *Analyzer, sql string) (Expr, error) {
		t.Helper()
		e, err := analyzeSQL(t, a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		before := dumpString(e, true)
		f, err := a.Fold(ctx, e)
		if after := dumpString(e, true); after != before {
			t.Errorf("%s: Fold changed its input:\n%s\nto\n%s", sql, before, after)
		}
		return f, err
	}
	mustFold := func(a *Analyzer, sql string) Expr {
		t.Helper()
		f, err := fold(a, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return f
	}
	wantConst := func(a *Analyzer, sql string, typ uint32, text string) {
		t.Helper()
		f := mustFold(a, sql)
		if c, ok := f.(*Const); !ok {
			t.Errorf("%s: want a Const, got\n%s", sql, dumpString(f, true))
		} else if c.Type != typ || constText(t, a, f) != text {
			t.Errorf("%s: got type %d %s, want type %d %s", sql, c.Type, constText(t, a, f), typ, text)
		}
	}
	wantError := func(a *Analyzer, sql, code, msg string) {
		t.Helper()
		_, err := fold(a, sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != code || pe.Message != msg || pe.Position != 0 {
			t.Errorf("%s: got %#v, want %s %q with no position", sql, err, code, msg)
		}
	}
	const pgClass = " FROM pg_class"

	// Arithmetic needs Call; without it the call stays.
	wantConst(&withCall, "SELECT 1 + 2 * 3", pgoid.INT4OID, "7")
	if _, ok := mustFold(a, "SELECT 1 + 1").(*OpExpr); !ok {
		t.Error("1 + 1 with no Call must stay an OpExpr")
	}
	// A function the fake does not have stays.
	if _, ok := mustFold(&withCall, "SELECT 1 << 2").(*OpExpr); !ok {
		t.Error("an operator that Call does not know must stay")
	}
	// Folding errors have the SQLSTATE and message of the function, and no position.
	wantError(&withCall, "SELECT 1 / 0", pgerr.DivisionByZero, "division by zero")
	wantError(&withCall, "SELECT 2147483647 + 1", pgerr.NumericValueOutOfRange, "integer out of range")

	// A Const that the call computes has no location; one that is passed through keeps its own.
	if c, ok := mustFold(&withCall, "SELECT 1 + 2").(*Const); !ok || c.Loc != -1 {
		t.Errorf("1 + 2: got %#v, want a Const with loc -1", c)
	}
	if c, ok := mustFold(a, "SELECT COALESCE(NULL, 2)").(*Const); !ok || c.Loc != 22 {
		t.Errorf("COALESCE(NULL, 2): got %#v, want the Const 2 with loc 22", c)
	}
	// A strict function with a NULL argument is NULL, whatever else is in the list and with no Call.
	wantConst(a, "SELECT 1 + NULL", pgoid.INT4OID, "NULL")
	wantConst(a, "SELECT relpages + NULL::int4"+pgClass, pgoid.INT4OID, "NULL")
	// A volatile function is not called.
	called := false
	spy := *a
	spy.Call = func(uint32, uint32, []pgtypes.Datum) (pgtypes.Datum, bool, error) {
		called = true
		return nil, false, nil
	}
	if _, ok := mustFold(&spy, "SELECT random()").(*FuncExpr); !ok || called {
		t.Errorf("random() must stay a call, and not be called (called %v)", called)
	}

	// CoerceViaIO and RelabelType of a Const need no Call.
	wantConst(a, "SELECT '12'::text::int4", pgoid.INT4OID, "12")
	wantError(a, "SELECT 'abc'::text::int4", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "abc"`)
	if c, ok := mustFold(a, "SELECT 'abc'::text::varchar").(*Const); !ok || c.Type != pgoid.VARCHAROID || c.TypMod != -1 || c.Coll != 100 {
		t.Errorf("text to varchar: got %#v", c)
	}
	// COLLATE becomes a Const with the collation, or a RelabelType, or nothing.
	if c, ok := mustFold(a, "SELECT 'a'::text COLLATE \"C\"").(*Const); !ok || c.Type != pgoid.TEXTOID || c.Coll != 950 {
		t.Errorf("COLLATE on a Const: got %#v", c)
	}
	if r, ok := mustFold(a, `SELECT relname COLLATE "POSIX"`+pgClass).(*RelabelType); !ok || r.Coll != 951 || r.ResultType != pgoid.NAMEOID || r.Format != CoerceImplicitCast {
		t.Errorf("COLLATE on a column: got %#v", r)
	}
	if _, ok := mustFold(a, `SELECT relname COLLATE "C"`+pgClass).(*Var); !ok {
		t.Error("a COLLATE that changes nothing must leave the argument")
	}

	// AND and OR: Consts drop out, one argument left is the result, a NULL is kept once; the new
	// node has no location.
	wantConst(a, "SELECT relpages > 0 AND false"+pgClass, pgoid.BOOLOID, "f")
	wantConst(a, "SELECT relpages > 0 OR true"+pgClass, pgoid.BOOLOID, "t")
	if _, ok := mustFold(a, "SELECT relpages > 0 AND true"+pgClass).(*OpExpr); !ok {
		t.Error("x AND true must be x")
	}
	if b, ok := mustFold(a, "SELECT relpages > 0 OR NULL OR relpages < 5 OR NULL"+pgClass).(*BoolExpr); !ok || b.Op != OrExpr || len(b.Args) != 3 || b.Loc != -1 {
		t.Errorf("OR with NULLs: got %#v", b)
	} else if c, ok := b.Args[2].(*Const); !ok || !c.IsNull || c.Type != pgoid.BOOLOID {
		t.Errorf("OR with NULLs: the NULL goes last, got %#v", b.Args[2])
	}
	wantConst(&withCall, "SELECT true AND false", pgoid.BOOLOID, "f")
	wantConst(a, "SELECT true AND NULL", pgoid.BOOLOID, "NULL")
	wantConst(a, "SELECT false AND NULL", pgoid.BOOLOID, "f")
	// The arguments are folded in order and a decided result stops the rest.
	wantError(&withCall, "SELECT 1/0 = 1 OR true", pgerr.DivisionByZero, "division by zero")
	wantConst(&withCall, "SELECT true OR 1/0 = 1", pgoid.BOOLOID, "t")
	wantConst(&withCall, "SELECT false AND 1/0 = 1", pgoid.BOOLOID, "f")
	wantError(&withCall, "SELECT true AND 1/0 = 1", pgerr.DivisionByZero, "division by zero")

	// NOT of a Const, and negate_clause for the rest.
	wantConst(a, "SELECT NOT true", pgoid.BOOLOID, "f")
	wantConst(a, "SELECT NOT NULL::bool", pgoid.BOOLOID, "NULL")
	if o, ok := mustFold(a, "SELECT NOT (relpages = 1)"+pgClass).(*OpExpr); !ok || o.OpNo != 518 || o.OpFuncID != 144 || o.ResultType != pgoid.BOOLOID {
		t.Errorf("NOT (a = b): got %#v", o)
	}
	if o, ok := mustFold(a, "SELECT NOT NOT (relpages = 1)"+pgClass).(*OpExpr); !ok || o.OpNo != 96 {
		t.Errorf("NOT NOT x: got %#v", o)
	}
	if n, ok := mustFold(a, "SELECT NOT (relname IS NULL)"+pgClass).(*NullTest); !ok || n.Test != IsNotNull {
		t.Errorf("NOT (x IS NULL): got %#v", n)
	}
	// De Morgan.
	if b, ok := mustFold(a, "SELECT NOT (relpages = 1 AND relpages = 2)"+pgClass).(*BoolExpr); !ok || b.Op != OrExpr || len(b.Args) != 2 {
		t.Errorf("NOT (a AND b): got %#v", b)
	}
	// x = true and x = false.
	if o, ok := mustFold(a, "SELECT (relpages > 0) = true"+pgClass).(*OpExpr); !ok || o.OpNo != 521 {
		t.Errorf("x = true: got %#v", o)
	}
	if o, ok := mustFold(a, "SELECT (relpages > 0) = false"+pgClass).(*OpExpr); !ok || o.OpNo != 523 {
		t.Errorf("x = false: got %#v", o)
	}

	// NullTest and BooleanTest of a Const.
	wantConst(a, "SELECT NULL IS NULL", pgoid.BOOLOID, "t")
	wantConst(a, "SELECT 1 IS NULL", pgoid.BOOLOID, "f")
	wantConst(a, "SELECT 1 IS NOT NULL", pgoid.BOOLOID, "t")
	wantConst(a, "SELECT true IS NOT TRUE", pgoid.BOOLOID, "f")
	wantConst(a, "SELECT NULL::bool IS NOT TRUE", pgoid.BOOLOID, "t")
	wantConst(a, "SELECT NULL::bool IS UNKNOWN", pgoid.BOOLOID, "t")
	if _, ok := mustFold(a, "SELECT relpages IS NULL"+pgClass).(*NullTest); !ok {
		t.Error("IS NULL on a column must stay")
	}

	// DistinctExpr: NULLs are decided with no Call; the rest asks the equality function.
	wantConst(a, "SELECT NULL::int4 IS NOT DISTINCT FROM NULL", pgoid.BOOLOID, "t")
	wantConst(a, "SELECT NULL::int4 IS DISTINCT FROM NULL", pgoid.BOOLOID, "f")
	wantConst(a, "SELECT 1 IS DISTINCT FROM NULL", pgoid.BOOLOID, "t")
	wantConst(&withCall, "SELECT 1 IS DISTINCT FROM 1", pgoid.BOOLOID, "f")
	wantConst(&withCall, "SELECT 1 IS DISTINCT FROM 2", pgoid.BOOLOID, "t")
	if _, ok := mustFold(a, "SELECT 1 IS DISTINCT FROM 2").(*DistinctExpr); !ok {
		t.Error("IS DISTINCT FROM of two Consts with no Call must stay")
	}

	// NULLIF: a NULL argument returns the first argument whatever the other is.
	wantConst(a, "SELECT NULLIF(1, NULL)", pgoid.INT4OID, "1")
	wantConst(a, "SELECT NULLIF(NULL::int4, 1)", pgoid.INT4OID, "NULL")
	if _, ok := mustFold(a, "SELECT NULLIF(relpages, NULL)"+pgClass).(*Var); !ok {
		t.Error("NULLIF(x, NULL) must be x")
	}
	wantConst(&withCall, "SELECT NULLIF(1, 1)", pgoid.INT4OID, "NULL")
	wantConst(&withCall, "SELECT NULLIF(1, 2)", pgoid.INT4OID, "1")
	if _, ok := mustFold(a, "SELECT NULLIF(1, 2)").(*NullIfExpr); !ok {
		t.Error("NULLIF of two Consts with no Call must stay")
	}

	// CASE.
	wantConst(&withCall, "SELECT CASE WHEN 1=1 THEN 1 ELSE 1/0 END", pgoid.INT4OID, "1")
	wantConst(&withCall, "SELECT CASE WHEN false THEN 1/0 ELSE 2 END", pgoid.INT4OID, "2")
	wantConst(&withCall, "SELECT CASE WHEN false THEN 1/0 END", pgoid.INT4OID, "NULL")
	wantConst(&withCall, "SELECT CASE 1 WHEN 1 THEN 'a' ELSE 'b' END", pgoid.TEXTOID, "a")
	wantConst(&withCall, "SELECT CASE 0 WHEN 0 THEN 1 ELSE 1/0 END", pgoid.INT4OID, "1")
	wantError(&withCall, "SELECT CASE WHEN 1/0 = 1 THEN 1 END", pgerr.DivisionByZero, "division by zero")
	wantError(&withCall, "SELECT CASE WHEN relpages > 0 THEN 1/0 END"+pgClass, pgerr.DivisionByZero, "division by zero")
	// A constant-true arm after non-constant ones becomes the ELSE; the earlier arms stay.
	f := mustFold(a, "SELECT CASE WHEN relpages > 0 THEN 1 WHEN false THEN 5 WHEN true THEN 2 WHEN relpages < 0 THEN 3 ELSE 4 END"+pgClass)
	if c, ok := f.(*CaseExpr); !ok || len(c.Whens) != 1 || c.Loc == -1 || constText(t, a, c.Default) != "2" {
		t.Errorf("CASE with a true arm: got\n%s", dumpString(f, true))
	}
	// A simple CASE on a non-constant keeps its argument and placeholders.
	f = mustFold(a, "SELECT CASE relpages WHEN 1 THEN 2 END"+pgClass)
	if c, ok := f.(*CaseExpr); !ok || c.Arg == nil || len(c.Whens) != 1 {
		t.Errorf("simple CASE on a column: got\n%s", dumpString(f, true))
	}

	// COALESCE.
	wantConst(a, "SELECT COALESCE(NULL, 2)", pgoid.INT4OID, "2")
	wantConst(a, "SELECT COALESCE(NULL, NULL::int4)", pgoid.INT4OID, "NULL")
	wantConst(&withCall, "SELECT COALESCE(1, 1/0)", pgoid.INT4OID, "1")
	f = mustFold(a, "SELECT COALESCE(NULL, relpages, 2, 3)"+pgClass)
	if c, ok := f.(*CoalesceExpr); !ok || len(c.Args) != 2 {
		t.Errorf("COALESCE(NULL, x, 2, 3): got\n%s", dumpString(f, true))
	}

	// Not folded: the arguments are, the node stays.
	f = mustFold(&withCall, "SELECT GREATEST(1 + 1, relpages)"+pgClass)
	if m, ok := f.(*MinMaxExpr); !ok || constText(t, a, m.Args[0]) != "2" {
		t.Errorf("GREATEST: got\n%s", dumpString(f, true))
	}
	if _, ok := mustFold(a, "SELECT current_date").(*SQLValueFunction); !ok {
		t.Error("current_date must stay")
	}

	// A Param and a Var stay.
	pa := *a
	pa.ParamTypes = []uint32{pgoid.INT4OID}
	if _, ok := mustFold(&pa, "SELECT $1").(*Param); !ok {
		t.Error("$1 must stay")
	}
	if _, ok := mustFold(a, "SELECT relpages"+pgClass).(*Var); !ok {
		t.Error("a column must stay")
	}
}
