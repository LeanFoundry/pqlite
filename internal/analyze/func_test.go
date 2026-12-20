package analyze

import (
	"context"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestMergeCandidate covers the choice between functions with the same arguments in different
// schemas or one variadic, which the catalog's own functions do not need.
func TestMergeCandidate(t *testing.T) {
	c := func(oid uint32, pathpos, nvargs int) *candidate {
		return &candidate{oid: oid, args: []uint32{pgoid.INT4OID, pgoid.TEXTOID}, pathpos: pathpos, nvargs: nvargs}
	}
	other := &candidate{oid: 9, args: []uint32{pgoid.INT4OID}}
	tests := []struct {
		name      string
		prev, new *candidate
		want      []uint32 // the oids that remain, 0 for ambiguous
	}{
		{"earlier schema first", c(1, 0, 0), c(2, 1, 0), []uint32{1, 9}},
		{"earlier schema last", c(1, 1, 0), c(2, 0, 0), []uint32{9, 2}},
		{"variadic loses to plain", c(1, 0, 0), c(2, 0, 1), []uint32{1, 9}},
		{"plain beats variadic", c(1, 0, 1), c(2, 0, 0), []uint32{9, 2}},
		{"no way to tell them apart", c(1, 0, 0), c(2, 0, 0), []uint32{0, 9}},
		{"different arguments", c(1, 0, 0), &candidate{oid: 2, args: []uint32{pgoid.INT4OID, pgoid.INT8OID}}, []uint32{1, 9, 2}},
	}
	for _, tc := range tests {
		out := mergeCandidate(mergeCandidate(mergeCandidate(nil, tc.prev), other), tc.new)
		var got []uint32
		for _, e := range out {
			got = append(got, e.oid)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestMatchNamedCall covers MatchNamedCall (namespace.c:1585) on a function f(a, b, OUT o, c, d) with
// defaults for the last two IN parameters.
func TestMatchNamedCall(t *testing.T) {
	f := &catalog.Proc{NArgs: 4, NArgDefaults: 2, ArgNames: []string{"a", "b", "o", "c", "d"}, ArgModes: []byte("iioii")}
	tests := []struct {
		nargs int
		names []string
		want  []int // the argnumbers, nil for no match
	}{
		{2, []string{"b", "a"}, []int{1, 0, 2, 3}}, // all of a, b by name; the defaults of c and d follow
		{1, []string{"d"}, nil},                    // b is not given and has no default
		{3, []string{"d"}, []int{0, 1, 3, 2}},
		{3, []string{"b", "d"}, []int{0, 1, 3, 2}},      // a is positional; c has a default
		{4, []string{"b", "d", "c"}, []int{0, 1, 3, 2}}, // all given
		{2, []string{"a"}, nil},                         // a is positional too
		{2, []string{"o"}, nil},                         // an OUT parameter has no name here
		{2, []string{"nosuch"}, nil},
	}
	for _, tc := range tests {
		got, ok := matchNamedCall(f, tc.nargs, tc.names, 4)
		if ok != (tc.want != nil) || !slices.Equal(got, tc.want) {
			t.Errorf("matchNamedCall(%d, %v) = %v, %v; want %v", tc.nargs, tc.names, got, ok, tc.want)
		}
	}
	if _, ok := matchNamedCall(&catalog.Proc{NArgs: 1}, 1, []string{"a"}, 1); ok {
		t.Error("a function with no argument names matched a call with names")
	}
}

// TestMakeIntervalDefaults pins proargdefaults of make_interval, which catalog.Init writes as text, to
// what MarshalExprs makes of the intended constants: int4 0 six times and float8 0.0.
func TestMakeIntervalDefaults(t *testing.T) {
	a := testAnalyzer(t)
	proc, err := a.Cat.Proc(context.Background(), 3464)
	if err != nil || proc == nil {
		t.Fatalf("make_interval: %v, %v", proc, err)
	}
	var want []Expr
	for range 6 {
		want = append(want, &Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(0)})
	}
	want = append(want, &Const{Type: pgoid.FLOAT8OID, TypMod: -1, Val: float64(0)})
	text, err := MarshalExprs(want)
	if err != nil {
		t.Fatal(err)
	}
	if proc.ArgDefaults != text || proc.NArgDefaults != 7 {
		t.Errorf("proargdefaults = %q (%d defaults), want %q (7)", proc.ArgDefaults, proc.NArgDefaults, text)
	}
}

// TestJSONStripNullsDefaults pins proargdefaults of json_strip_nulls to bool false.
func TestJSONStripNullsDefaults(t *testing.T) {
	a := testAnalyzer(t)
	proc, err := a.Cat.Proc(context.Background(), 3261)
	if err != nil || proc == nil {
		t.Fatalf("json_strip_nulls: %v, %v", proc, err)
	}
	text, err := MarshalExprs([]Expr{&Const{Type: pgoid.BOOLOID, TypMod: -1, Val: int64(0)}})
	if err != nil {
		t.Fatal(err)
	}
	if proc.ArgDefaults != text || proc.NArgDefaults != 1 {
		t.Errorf("proargdefaults = %q (%d defaults), want %q (1)", proc.ArgDefaults, proc.NArgDefaults, text)
	}
	if !slices.Equal(proc.ArgNames, []string{"target", "strip_in_arrays"}) {
		t.Errorf("proargnames = %q", proc.ArgNames)
	}
}

// TestFuncNamedStatements covers named notation in whole statements: the position of an error at a
// call that has defaults, the order of the argument checks, VARIADIC with names and GROUP BY.
func TestFuncNamedStatements(t *testing.T) {
	a := testAnalyzer(t)
	tests := []struct {
		sql      string
		code     string // "" for a statement that is accepted
		message  string
		position int
	}{
		// the defaults have no place of their own: the caret is at the call
		{"SELECT 1 WHERE make_interval(days => 1)", pgerr.DatatypeMismatch, "argument of WHERE must be type boolean, not type interval", 16},
		{"SELECT 1 WHERE make_interval()", pgerr.DatatypeMismatch, "argument of WHERE must be type boolean, not type interval", 16},
		// every argument is transformed before the names are checked, in argument order
		{"SELECT make_interval(years => 1, 2, nosuch)", pgerr.UndefinedColumn, `column "nosuch" does not exist`, 37},
		{"SELECT make_interval(years => 1, years => 2, 3)", pgerr.SyntaxError, `argument name "years" used more than once`, 34},
		{"SELECT make_interval(years => 1, 2, years => 3)", pgerr.SyntaxError, "positional argument cannot follow named argument", 34},
		{"SELECT percentile_disc(x => 0.5) WITHIN GROUP (ORDER BY 1)", pgerr.SyntaxError, "positional argument cannot follow named argument", 57},
		// VARIADIC with names: only if the last argument is the variadic parameter
		{"SELECT jsonb_extract_path(from_json => NULL, VARIADIC path_elems => '{a}'::text[])", "", "", 0},
		{"SELECT jsonb_extract_path(path_elems => '{a}'::text[], VARIADIC from_json => NULL)", pgerr.UndefinedFunction,
			"function jsonb_extract_path(path_elems => text[], from_json => unknown) does not exist", 8},
		// a call in named notation is not the same expression as the one in positional notation: PostgreSQL 18.7 keeps
		// the call as written until the planner and fails the GROUP BY check
		{"SELECT make_interval(days => d) FROM (SELECT 1 AS d) s GROUP BY make_interval(0, 0, 0, d)", pgerr.GroupingError,
			`column "s.d" must appear in the GROUP BY clause or be used in an aggregate function`, 30},
		{"SELECT make_interval(days => d) FROM (SELECT 1 AS d) s GROUP BY make_interval(days => d)", "", "", 0},
		{"SELECT json_strip_nulls(strip_in_arrays => true, target => '[null,1]')", "", "", 0},
	}
	for _, tc := range tests {
		_, err := qrefStatement(a, tc.sql)
		if tc.code == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.sql, err)
			}
			continue
		}
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.message || pe.Position != tc.position {
			t.Errorf("%s: got %v (%#v), want %s %q at %d", tc.sql, err, err, tc.code, tc.message, tc.position)
		}
	}
}

// TestFuncArgumentOrder checks that the default arguments and the named ones are in the order of the
// parameters: make_interval(years, months, weeks, days, hours, mins, secs).
func TestFuncArgumentOrder(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql  string
		want [7]float64
	}{
		{"SELECT make_interval()", [7]float64{}},
		{"SELECT make_interval(1, 2)", [7]float64{1, 2}},
		{"SELECT make_interval(secs => 7::float8, days => 4)", [7]float64{0, 0, 0, 4, 0, 0, 7}},
		{"SELECT make_interval(1, mins => 6, weeks => 3)", [7]float64{1, 0, 3, 0, 0, 6}},
	} {
		stmts, err := parser.Parse(tc.sql)
		if err != nil || len(stmts) != 1 {
			t.Fatalf("%s: %d statements, %v", tc.sql, len(stmts), err)
		}
		target := stmts[0].Node.(*nodes.SelectStmt).TargetList.Items[0].(*nodes.ResTarget).Val
		e, err := a.Expr(context.Background(), tc.sql, target, nil, ExprKindSelectTarget)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		f, ok := e.(*FuncExpr)
		if !ok || len(f.Args) != 7 {
			t.Errorf("%s: got %#v, want a call with 7 arguments", tc.sql, e)
			continue
		}
		for i, arg := range f.Args {
			var got float64
			// a given argument may be the cast of its constant
			for f, ok := arg.(*FuncExpr); ok && len(f.Args) == 1; f, ok = arg.(*FuncExpr) {
				arg = f.Args[0]
			}
			c, _ := arg.(*Const)
			if c == nil {
				t.Errorf("%s: argument %d is %#v, want a constant", tc.sql, i+1, arg)
				continue
			}
			switch v := c.Val.(type) {
			case int64:
				got = float64(v)
			case float64:
				got = v
			}
			if got != tc.want[i] {
				t.Errorf("%s: argument %d is %v, want %v", tc.sql, i+1, got, tc.want[i])
			}
		}
	}
}

// TestFuncCall covers function calls that the recorded cases do not: the decorations of a call,
// what is not supported in pqlite yet, and the arguments of the functions that take "any".
func TestFuncCall(t *testing.T) {
	a := testAnalyzer(t)
	type want struct {
		code, message, hint string
		position            int
	}
	const typeCasts = "No function matches the given name and argument types. You might need to add explicit type casts."
	tests := []struct {
		sql string
		err *want
		// for a function call: its function, whether VARIADIC, and the types of its arguments
		funcID   uint32
		variadic bool
		args     []uint32
	}{
		{sql: "SELECT now(*)", err: &want{pgerr.WrongObjectType, "now(*) specified, but now is not an aggregate function", "", 8}},
		{sql: "SELECT abs(DISTINCT 1)", err: &want{pgerr.WrongObjectType, "DISTINCT specified, but abs is not an aggregate function", "", 8}},
		{sql: "SELECT abs(1 ORDER BY 1)", err: &want{pgerr.WrongObjectType, "ORDER BY specified, but abs is not an aggregate function", "", 8}},
		{sql: "SELECT abs(1) FILTER (WHERE true)", err: &want{pgerr.WrongObjectType, "FILTER specified, but abs is not an aggregate function", "", 8}},
		// WITHIN GROUP's expressions are arguments for the lookup, and FILTER is transformed before it
		{sql: "SELECT lower('a') WITHIN GROUP (ORDER BY 1)", err: &want{pgerr.UndefinedFunction, "function lower(unknown, integer) does not exist", typeCasts, 8}},
		{sql: "SELECT lower() WITHIN GROUP (ORDER BY 'a')", err: &want{pgerr.WrongObjectType, "WITHIN GROUP specified, but lower is not an aggregate function", "", 8}},
		{sql: "SELECT mode() WITHIN GROUP (ORDER BY 1)", err: &want{pgerr.FeatureNotSupported, "ordered-set aggregates is not supported in pqlite yet", "", 8}},
		{sql: "SELECT lower('a') FILTER (WHERE 1)", err: &want{pgerr.DatatypeMismatch, "argument of FILTER must be type boolean, not type integer", "", 33}},
		{sql: "SELECT abs(1) OVER ()", err: &want{pgerr.WrongObjectType, "OVER specified, but abs is not a window function nor an aggregate function", "", 8}},
		{sql: "SELECT pg_catalog.int4(1) OVER ()", err: &want{pgerr.WrongObjectType, "OVER specified, but pg_catalog.int4 is not a window function nor an aggregate function", "", 8}},
		{sql: "SELECT pg_catalog.nosuch(1)", err: &want{pgerr.UndefinedFunction, "function pg_catalog.nosuch(integer) does not exist", typeCasts, 8}},
		{sql: "SELECT row_number()", err: &want{pgerr.WrongObjectType, "window function row_number requires an OVER clause", "", 8}},
		{sql: "SELECT lag() WITHIN GROUP (ORDER BY 1) OVER ()", err: &want{pgerr.WrongObjectType, "window function lag cannot have WITHIN GROUP", "", 8}},
		// named notation and defaults: make_interval has seven parameters, all with defaults
		{sql: "SELECT abs(x => 1)", err: &want{pgerr.UndefinedFunction, "function abs(x => integer) does not exist", typeCasts, 8}},
		{sql: "SELECT make_interval(nosuch => 1)", err: &want{pgerr.UndefinedFunction, "function make_interval(nosuch => integer) does not exist", typeCasts, 8}},
		{sql: "SELECT make_interval(1, years => 2)", err: &want{pgerr.UndefinedFunction, "function make_interval(integer, years => integer) does not exist", typeCasts, 8}},
		{sql: "SELECT make_interval(years => 1, years => 2)", err: &want{pgerr.SyntaxError, `argument name "years" used more than once`, "", 34}},
		{sql: "SELECT make_interval(years => 1, 2)", err: &want{pgerr.SyntaxError, "positional argument cannot follow named argument", "", 34}},
		{sql: "SELECT make_interval()", funcID: 3464, args: []uint32{23, 23, 23, 23, 23, 23, 701}},
		{sql: "SELECT make_interval(1, 2)", funcID: 3464, args: []uint32{23, 23, 23, 23, 23, 23, 701}},
		{sql: "SELECT make_interval(years => 2)", funcID: 3464, args: []uint32{23, 23, 23, 23, 23, 23, 701}},
		{sql: "SELECT make_interval(1, 2, secs => 1.25, days => 3)", funcID: 3464, args: []uint32{23, 23, 23, 23, 23, 23, 701}},
		{sql: "SELECT jsonb_extract_path(NULL, 'a')", err: &want{pgerr.FeatureNotSupported, "a variadic function call that needs an ARRAY is not supported in pqlite yet", "", 8}},
		{sql: "SELECT concat(VARIADIC 'a')", err: &want{pgerr.DatatypeMismatch, "VARIADIC argument must be an array", "", 24}},
		// the unknown literal stays unknown for "any", and the variadic arguments are not an array
		{sql: "SELECT concat('a', 1, NULL)", funcID: 3058, args: []uint32{pgoid.UNKNOWNOID, pgoid.INT4OID, pgoid.UNKNOWNOID}},
		{sql: "SELECT concat_ws(',', 'a', 1)", funcID: 3059, args: []uint32{pgoid.TEXTOID, pgoid.UNKNOWNOID, pgoid.INT4OID}},
		// a type name used as a function, qualified
		{sql: "SELECT pg_catalog.int4('7')", args: []uint32{}},
	}
	for _, tc := range tests {
		stmts, err := parser.Parse(tc.sql)
		if err != nil || len(stmts) != 1 {
			t.Errorf("%s: %d statements, %v", tc.sql, len(stmts), err)
			continue
		}
		target := stmts[0].Node.(*nodes.SelectStmt).TargetList.Items[0].(*nodes.ResTarget).Val
		e, err := a.Expr(context.Background(), tc.sql, target, nil, ExprKindSelectTarget)
		if tc.err != nil {
			pe, ok := err.(*pgerr.Error)
			if !ok || pe.Code != tc.err.code || pe.Message != tc.err.message || pe.Hint != tc.err.hint || pe.Position != tc.err.position {
				t.Errorf("%s: got %v (%#v), want %+v", tc.sql, err, err, *tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		if c, ok := e.(*Const); ok && tc.funcID == 0 {
			if c.Type != pgoid.INT4OID || c.IsNull {
				t.Errorf("%s: got %+v, want an int4 constant", tc.sql, c)
			}
			continue
		}
		f, ok := e.(*FuncExpr)
		if !ok || f.FuncID != tc.funcID || f.Variadic != tc.variadic || len(f.Args) != len(tc.args) {
			t.Errorf("%s: got %#v, want function %d", tc.sql, e, tc.funcID)
			continue
		}
		for i, arg := range f.Args {
			if ExprType(arg) != tc.args[i] {
				t.Errorf("%s: argument %d has type %d, want %d", tc.sql, i+1, ExprType(arg), tc.args[i])
			}
		}
	}
}
