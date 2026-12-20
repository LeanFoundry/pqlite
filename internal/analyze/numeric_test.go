package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestNumericLiteral: a literal that is not an int8 is a numeric Const holding numeric_in of its
// text (make_const, parse_node.c:347), and the casts to the float types fold.
func TestNumericLiteral(t *testing.T) {
	a := testAnalyzer(t)
	ctx := t.Context()
	for _, c := range []struct{ sql, text string }{
		{"SELECT 1.5", "1.5"},
		{"SELECT 1e39", "1000000000000000000000000000000000000000"}, // types/numeric/literal.out: 1e3 is 1000
		{"SELECT .5", "0.5"},
		{"SELECT 1.50e1", "15.0"},
		{"SELECT 1_000.000_1e1_0", "10000001000000"},          // omni removes the underscores
		{"SELECT 9223372036854775808", "9223372036854775808"}, // an oversize integer
		{"SELECT 0x8000000000000000", "9223372036854775808"},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if k, ok := e.(*Const); !ok || k.Type != pgoid.NUMERICOID || k.TypMod != -1 || k.Val != c.text || k.IsNull {
			t.Errorf("%s: got %s, want a numeric Const %s", c.sql, dumpString(e, true), c.text)
		}
	}

	// Without Call the cast stays: the function numeric_float8 (float8(numeric), OID 1746).
	e, err := analyzeSQL(t, a, "SELECT 1.5::float8")
	if err != nil {
		t.Fatal(err)
	}
	f, err := a.Fold(ctx, e)
	if fe, ok := f.(*FuncExpr); err != nil || !ok || fe.FuncID != pgoid.F_FLOAT8_NUMERIC || fe.ResultType != pgoid.FLOAT8OID {
		t.Errorf("1.5::float8 without Call: got %v, %s", err, dumpString(f, true))
	}

	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	for _, c := range []struct {
		sql  string
		typ  uint32
		text string
	}{
		{"SELECT 1.5::float8", pgoid.FLOAT8OID, "1.5"},
		{"SELECT 1.5::float4", pgoid.FLOAT4OID, "1.5"},
		{"SELECT (-1.5)::float8", pgoid.FLOAT8OID, "-1.5"},
		{"SELECT 1e39::float8", pgoid.FLOAT8OID, "1e+39"},
		{"SELECT 1.5::float4::float8", pgoid.FLOAT8OID, "1.5"},
		{"SELECT 1.5::float8 + 1", pgoid.FLOAT8OID, "2.5"},
		{"SELECT 2.5::float8::int4", pgoid.INT4OID, "2"},
		// An oversize radix literal is a numeric of the same value (scan.l hexfail, octfail, binfail).
		{"SELECT 0x8000000000000000::float8", pgoid.FLOAT8OID, "9.223372036854776e+18"},
		{"SELECT 0b1000000000000000000000000000000000000000000000000000000000000000::float8", pgoid.FLOAT8OID, "9.223372036854776e+18"},
		{"SELECT 0o1000000000000000000000::float8", pgoid.FLOAT8OID, "9.223372036854776e+18"},
		{"SELECT 0x8000_0000_0000_0000::float8", pgoid.FLOAT8OID, "9.223372036854776e+18"},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		f, err := a.Fold(ctx, e)
		if err != nil {
			t.Errorf("%s: fold: %v", c.sql, err)
			continue
		}
		if k, ok := f.(*Const); !ok || k.Type != c.typ || constText(t, a, f) != c.text {
			t.Errorf("%s: got %s, want a Const of type %d %s", c.sql, dumpString(f, true), c.typ, c.text)
		}
	}

	// types/float/casts.out: 1e39::float8::float4 overflows
	e, err = analyzeSQL(t, a, "SELECT 1e39::float8::float4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Fold(ctx, e); err == nil || err.(*pgerr.Error).Code != "22003" || err.(*pgerr.Error).Message != "value out of range: overflow" {
		t.Errorf("1e39::float8::float4: got %v, want 22003 value out of range: overflow", err)
	}
}

// TestNumericLiteralError: numeric_in of a literal that overflows carries the location of the
// literal (make_const sets up an error position callback; types/numeric/literal.out).
func TestNumericLiteralError(t *testing.T) {
	a := testAnalyzer(t)
	for _, c := range []struct {
		sql string
		pos int
	}{
		{"SELECT 1e131072", 8},
		{"SELECT 1 + 1e-16384", 12},
		{"SELECT 1e999999999", 8},
	} {
		_, err := analyzeSQL(t, a, c.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != "22003" || pe.Message != "value overflows numeric format" || pe.Position != c.pos {
			t.Errorf("%s: got %v, want 22003 value overflows numeric format at %d", c.sql, err, c.pos)
		}
	}
}

// TestNumericTypmodIn: numerictypmodin (numeric.c:1347) packs one or two modifiers, and its errors
// carry the location of the type name (types/numeric/typmod.out).
func TestNumericTypmodIn(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	ctx := t.Context()
	for _, c := range []struct {
		sql    string
		typmod int32 // of the numeric(numeric, int4) cast; 0 for a value
		want   string
	}{
		{"SELECT NULL::numeric(10,2)", 10<<16 | 2 + 4, ""},
		{"SELECT NULL::numeric(5)", 5<<16 + 4, ""},
		{"SELECT NULL::numeric(3,-2)", 3<<16 | 0x7fe + 4, ""}, // the scale is 11 bits
		{"SELECT NULL::decimal(1000,1000)", 1000<<16 | 1000 + 4, ""},
		{"SELECT 1.555::numeric(10,2)", 0, "1.56"},
		{"SELECT 1234::numeric(5,-1)", 0, "1230"},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if c.typmod != 0 {
			fe, ok := e.(*FuncExpr)
			if !ok || fe.FuncID != pgoid.F_NUMERIC_NUMERIC_INT4 || len(fe.Args) != 2 {
				t.Errorf("%s: got %s, want a call of numeric(numeric, int4)", c.sql, dumpString(e, true))
				continue
			}
			if k, ok := fe.Args[1].(*Const); !ok || k.Val != int64(c.typmod) {
				t.Errorf("%s: got %s, want typmod %d", c.sql, dumpString(e, true), c.typmod)
			}
			continue
		}
		f, err := a.Fold(ctx, e)
		if err != nil || constText(t, a, f) != c.want {
			t.Errorf("%s: fold gave %v, %s; want %s", c.sql, err, dumpString(f, true), c.want)
		}
	}

	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT 1::numeric(0)", "22023", "NUMERIC precision 0 must be between 1 and 1000"},
		{"SELECT 1::numeric(1001)", "22023", "NUMERIC precision 1001 must be between 1 and 1000"},
		{"SELECT 1::numeric(5,1001)", "22023", "NUMERIC scale 1001 must be between -1000 and 1000"},
		{"SELECT 1::numeric(5,-1001)", "22023", "NUMERIC scale -1001 must be between -1000 and 1000"},
		{"SELECT 1::numeric(1,2,3)", "22023", "invalid NUMERIC type modifier"},
		{"SELECT 1::numeric(-1)", "22023", "NUMERIC precision -1 must be between 1 and 1000"},
		{"SELECT 1::numeric('a')", "22P02", `invalid input syntax for type integer: "a"`},
		{"SELECT 1::numeric('')", "22P02", `invalid input syntax for type integer: ""`},
	} {
		_, err := analyzeSQL(t, a, c.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || pe.Message != c.msg || pe.Position != 11 {
			t.Errorf("%s: got %v, want %s %s at 11", c.sql, err, c.code, c.msg)
		}
	}
}

// TestFoldNumeric: numeric arithmetic with an int4 operand folds through int4_numeric and
// numeric_add (types/numeric/arith.out gives the texts).
func TestFoldNumeric(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	ctx := t.Context()
	for _, c := range []struct{ sql, want string }{
		{"SELECT 1.5 + 2", "3.5"},
		{"SELECT 1.50 + 2.5", "4.00"},
		{"SELECT 7 / 2.0", "3.5000000000000000"},
		{"SELECT 1.5 < 2", "t"},
		{"SELECT 1.0 = 1.00", "t"},
		{"SELECT 1.5::numeric(2,0)", "2"},
		{"SELECT 2.5::int4", "3"},
		{"SELECT 1e39::float8", "1e+39"},
		{"SELECT 1e400::float8", ""},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		f, err := a.Fold(ctx, e)
		if c.want == "" {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "22003" {
				t.Errorf("%s: got %v, want 22003", c.sql, err)
			}
			continue
		}
		if err != nil || constText(t, a, f) != c.want {
			t.Errorf("%s: got %v, %s; want %s", c.sql, err, dumpString(f, true), c.want)
		}
	}
}

// TestFoldSQLFunctionContext: folding log(numeric) and log10(numeric), SQL-language functions,
// gives their errors the CONTEXT line of sql_exec_error_callback (arith.out); numeric_log, a C
// function, gives none.
func TestFoldSQLFunctionContext(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	for _, c := range []struct{ sql, msg, where string }{
		{"SELECT log(0::numeric)", "cannot take logarithm of zero", `SQL function "log" statement 1`},
		{"SELECT log((-1)::numeric)", "cannot take logarithm of a negative number", `SQL function "log" statement 1`},
		{"SELECT log10(0::numeric)", "cannot take logarithm of zero", `SQL function "log10" statement 1`},
		{"SELECT log10((-1)::numeric)", "cannot take logarithm of a negative number", `SQL function "log10" statement 1`},
		{"SELECT log(0, 5)", "cannot take logarithm of zero", ""},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		_, err = a.Fold(t.Context(), e)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Message != c.msg || pe.Where != c.where {
			t.Errorf("%s: got %v, want %q with CONTEXT %q", c.sql, err, c.msg, c.where)
		}
	}
}
