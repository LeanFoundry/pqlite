package analyze

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func windowNodes() (wf *WindowFunc, args []Expr, filter Expr) {
	args = []Expr{&Var{RT: 1, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 11}, &Const{Type: pgoid.INT4OID, TypMod: -1, Val: int64(2), Loc: 14}}
	filter = &Var{RT: 1, Att: 2, Type: pgoid.BOOLOID, TypMod: -1, Loc: 30}
	return &WindowFunc{FnOID: 3106, Type: pgoid.INT4OID, Args: args, Filter: filter, WinRef: 1, Loc: 7}, args, filter
}

// TestWindowFuncNode: the accessors and the walkers know a WindowFunc: the function's own type,
// collation and location, the arguments before the FILTER, and no look into a sub-SELECT.
func TestWindowFuncNode(t *testing.T) {
	wf, args, filter := windowNodes()
	wf.Coll = 100
	if ExprType(wf) != pgoid.INT4OID || ExprTypMod(wf) != -1 || ExprCollation(wf) != 100 || ExprLocation(wf) != 7 {
		t.Errorf("type %d typmod %d collation %d location %d", ExprType(wf), ExprTypMod(wf), ExprCollation(wf), ExprLocation(wf))
	}
	if got := children(wf); !slices.Equal(got, append(slices.Clone(args), filter)) {
		t.Errorf("children %v", got)
	}
	var seen int
	Walk(wf, func(Expr) bool { seen++; return true })
	if seen != 4 {
		t.Errorf("Walk saw %d nodes, want 4", seen)
	}

	other := &Var{RT: 1, Att: 3, Loc: 50}
	e := &FuncExpr{Args: []Expr{other, wf}}
	if got := locateWindowFunc(e); got != 7 || !containsWindowFuncs(e) {
		t.Errorf("locateWindowFunc %d, containsWindowFuncs %t", got, containsWindowFuncs(e))
	}
	if got := locateWindowFunc(other); got != -1 || containsWindowFuncs(other) {
		t.Errorf("none: locateWindowFunc %d, containsWindowFuncs %t", got, containsWindowFuncs(other))
	}
	sub := &SubLink{Kind: SubLinkExpr, Subselect: &Query{TargetList: []*TargetEntry{{Expr: wf}}}}
	if locateWindowFunc(sub) != -1 || containsWindowFuncs(sub) {
		t.Error("a window function in a sub-SELECT was found")
	}
	if locateWindowFunc(nil) != -1 || containsWindowFuncs(nil) {
		t.Error("nil holds a window function")
	}
}

func TestWindowFuncEqual(t *testing.T) {
	a, _, _ := windowNodes()
	b, _, _ := windowNodes()
	b.Loc = 99
	b.Args[0].(*Var).Loc = 1
	if !exprEqual(a, b) {
		t.Error("locations count")
	}
	for name, mod := range map[string]func(*WindowFunc){
		"winref": func(w *WindowFunc) { w.WinRef = 2 },
		"star":   func(w *WindowFunc) { w.Star = true },
		"agg":    func(w *WindowFunc) { w.Agg = true },
		"filter": func(w *WindowFunc) { w.Filter = nil },
		"args":   func(w *WindowFunc) { w.Args = w.Args[:1] },
		"fnoid":  func(w *WindowFunc) { w.FnOID++ },
	} {
		c, _, _ := windowNodes()
		mod(c)
		if exprEqual(a, c) {
			t.Errorf("%s does not count", name)
		}
	}
}

// TestWindowDump: the node lines in the order of outfuncs.c, and the WindowClause lines under the
// Query after HAVING.
func TestWindowDump(t *testing.T) {
	wf, _, _ := windowNodes()
	const wantFunc = `WindowFunc winfnoid=3106 wintype=23 wincollid=0 inputcollid=0 winref=1 winstar=false winagg=false | loc=7
  args:
    Var varno=1 varattno=1 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=11
    Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=2 loc=14
  aggfilter:
    Var varno=1 varattno=2 vartype=16 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=30
`
	if got := dumpString(wf, true); got != wantFunc {
		t.Errorf("WindowFunc:\n%s\nwant:\n%s", got, wantFunc)
	}
	k := &Const{Type: pgoid.INT8OID, TypMod: -1, Val: int64(1), Loc: -1}
	q := &Query{CommandType: CmdSelect, WindowClause: []*WindowClause{
		{Name: "w", RefName: "w0", PartitionClause: []*SortGroupClause{{TLESortGroupRef: 1, EqOp: 96}}, OrderClause: []*SortGroupClause{{TLESortGroupRef: 2, SortOp: 97, NullsFirst: true}},
			FrameOptions: 1058, StartOffset: k, StartInRangeFunc: 4, InRangeColl: 100, InRangeAsc: true, WinRef: 1, CopiedOrder: true},
	}}
	var b strings.Builder
	if err := DumpQuery(&b, q, false); err != nil {
		t.Fatal(err)
	}
	const wantQuery = `Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0
  windowclause:
    WindowClause name="w" refname="w0" frameoptions=1058 startinrangefunc=4 endinrangefunc=0 inrangecoll=100 inrangeasc=true inrangenullsfirst=false winref=1 copiedorder=true
      partitionclause:
        SortGroupClause tlesortgroupref=1 eqop=96 sortop=0 reverse_sort=false nulls_first=false hashable=false
      orderclause:
        SortGroupClause tlesortgroupref=2 eqop=0 sortop=97 reverse_sort=false nulls_first=true hashable=false
      startoffset:
        Const consttype=20 consttypmod=-1 constcollid=0 constisnull=false
`
	if b.String() != wantQuery {
		t.Errorf("Query:\n%s\nwant:\n%s", b.String(), wantQuery)
	}
}

// TestWindowFold: FoldQuery folds the arguments and FILTER of a window function and the offsets of a
// window clause, and does not evaluate the function.
func TestWindowFold(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = fakeCall
	q, err := qrefStatement(a, "SELECT (1 + 1) AS x, 1 + 2 AS y")
	if err != nil {
		t.Fatal(err)
	}
	x, y := q.TargetList[0].Expr, q.TargetList[1].Expr
	q.TargetList[0].Expr = &WindowFunc{FnOID: 3106, Type: pgoid.INT4OID, Args: []Expr{x}, Filter: copyExpr(x), WinRef: 1}
	q.WindowClause = []*WindowClause{{WinRef: 1, StartOffset: y, EndOffset: copyExpr(y)}}
	if err := a.FoldQuery(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	wf := q.TargetList[0].Expr.(*WindowFunc)
	if c, ok := wf.Args[0].(*Const); !ok || c.Val != int64(2) {
		t.Errorf("argument %#v is not the constant 2", wf.Args[0])
	}
	if c, ok := wf.Filter.(*Const); !ok || c.Val != int64(2) {
		t.Errorf("filter %#v is not the constant 2", wf.Filter)
	}
	if c, ok := q.WindowClause[0].StartOffset.(*Const); !ok || c.Val != int64(3) {
		t.Errorf("start offset %#v is not the constant 3", q.WindowClause[0].StartOffset)
	}
	if c, ok := q.WindowClause[0].EndOffset.(*Const); !ok || c.Val != int64(3) {
		t.Errorf("end offset %#v is not the constant 3", q.WindowClause[0].EndOffset)
	}
}

// TestWindowCollate: the arguments of a window function give its collation and input collation, as
// the arguments of a function do; the FILTER is assigned on its own.
func TestWindowCollate(t *testing.T) {
	a := testAnalyzer(t)
	p := a.state(t.Context(), "", &Scope{}, ExprKindSelectTarget)
	txt := func(coll uint32) *Var { return &Var{RT: 1, Att: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: coll} }
	wf := &WindowFunc{Type: pgoid.TEXTOID, Args: []Expr{txt(100), txt(950)}, Filter: &NullTest{Arg: txt(951)}}
	if err := p.assignExprCollations(wf); err != nil {
		t.Fatal(err)
	}
	if wf.Coll != 950 || wf.InputColl != 950 {
		t.Errorf("coll %d input %d, want 950", wf.Coll, wf.InputColl)
	}
	// Two different implicit collations in the arguments are a conflict, collation 0.
	wf = &WindowFunc{Type: pgoid.TEXTOID, Args: []Expr{txt(950), txt(951)}}
	if err := p.assignExprCollations(wf); err != nil {
		t.Fatal(err)
	}
	if wf.Coll != 0 || wf.InputColl != 0 {
		t.Errorf("conflict: coll %d input %d, want 0", wf.Coll, wf.InputColl)
	}
	// A result that is not collatable has an input collation only.
	wf = &WindowFunc{Type: pgoid.INT8OID, Args: []Expr{txt(950)}}
	if err := p.assignExprCollations(wf); err != nil {
		t.Fatal(err)
	}
	if wf.Coll != 0 || wf.InputColl != 950 {
		t.Errorf("bigint: coll %d input %d, want 0 and 950", wf.Coll, wf.InputColl)
	}
}

// TestWindowErrors: the errors of a window function call, a window definition and a frame, each with the code,
// message, hint and position of PostgreSQL. at is the text at the position, the first occurrence; "" means none.
func TestWindowErrors(t *testing.T) {
	a := testAnalyzer(t)
	const (
		windowing = pgerr.WindowingError
		grouping  = pgerr.GroupingError
		notSup    = pgerr.FeatureNotSupported
		wrongObj  = pgerr.WrongObjectType
	)
	for _, tc := range []struct {
		sql, code, msg, hint, at string
	}{
		// the cases of the golden file window_basic
		{"SELECT oid FROM pg_am WHERE row_number() OVER () > 1", windowing, "window functions are not allowed in WHERE", "", "row_number"},
		{"SELECT sum(row_number() OVER ()) FROM pg_am", grouping, "aggregate function calls cannot contain window function calls", "", "row_number"},
		{"SELECT row_number() OVER (ORDER BY oid) FROM pg_am GROUP BY amname", grouping, `column "pg_am.oid" must appear in the GROUP BY clause or be used in an aggregate function`, "", "oid)"},
		{"SELECT oid, row_number() OVER nope FROM pg_am", pgerr.UndefinedObject, `window "nope" does not exist`, "", "nope"},
		{"SELECT row_number() FROM pg_am", wrongObj, "window function row_number requires an OVER clause", "", "row_number"},
		{"SELECT count(*) OVER (RANGE BETWEEN 1 PRECEDING AND CURRENT ROW) FROM pg_am", windowing, "RANGE with offset PRECEDING/FOLLOWING requires exactly one ORDER BY column", "", "(RANGE"},
		{"SELECT amname FROM pg_am GROUP BY amname HAVING rank() OVER (ORDER BY amname) > 1", windowing, "window functions are not allowed in HAVING", "", "rank()"},
		// where a window function stands
		{"SELECT row_number() OVER () FROM pg_am GROUP BY 1", windowing, "window functions are not allowed in GROUP BY", "", "row_number"},
		{"SELECT 1 FROM pg_am a JOIN pg_am b ON row_number() OVER () > 0", windowing, "window functions are not allowed in JOIN conditions", "", "row_number"},
		{"SELECT 1 FROM pg_am LIMIT row_number() OVER ()", windowing, "window functions are not allowed in LIMIT", "", "row_number"},
		{"SELECT count(*) OVER (PARTITION BY row_number() OVER ()) FROM pg_am", windowing, "window functions are not allowed in window definitions", "", "row_number"},
		{"SELECT lag(row_number() OVER ()) OVER () FROM pg_am", windowing, "window function calls cannot be nested", "", "row_number"},
		{"SELECT count(*) OVER () FROM pg_am FOR UPDATE", notSup, "FOR UPDATE is not allowed with window functions", "", ""},
		// what a window function call cannot have
		{"SELECT lag() WITHIN GROUP (ORDER BY 1) OVER ()", wrongObj, "window function lag cannot have WITHIN GROUP", "", "lag"},
		{"SELECT count(DISTINCT oid) OVER () FROM pg_am", notSup, "DISTINCT is not implemented for window functions", "", "count"},
		{"SELECT count(oid ORDER BY oid) OVER () FROM pg_am", notSup, "aggregate ORDER BY is not implemented for window functions", "", "count"},
		{"SELECT row_number() FILTER (WHERE true) OVER () FROM pg_am", notSup, "FILTER is not implemented for non-aggregate window functions", "", "row_number"},
		{"SELECT lag(unnest(ARRAY[1])) OVER ()", notSup, "window function calls cannot contain set-returning function calls", "You might be able to move the set-returning function into a LATERAL FROM item.", "unnest"},
		{"SELECT count(*) OVER (ORDER BY count(*) ROWS BETWEEN count(*) PRECEDING AND CURRENT ROW) FROM pg_am", grouping, "aggregate functions are not allowed in window ROWS", "", "count(*) PRECEDING"},
		// window definitions and what they inherit
		{"SELECT 1 FROM pg_am WINDOW w AS (), x AS (), w AS (ORDER BY 1)", windowing, `window "w" is already defined`, "", "(ORDER BY 1)"},
		{"SELECT 1 FROM pg_am WINDOW w AS (), x AS (nosuch)", pgerr.UndefinedObject, `window "nosuch" does not exist`, "", "(nosuch)"},
		{"SELECT 1 FROM pg_am WINDOW w AS (PARTITION BY amname), x AS (w PARTITION BY amtype)", windowing, `cannot override PARTITION BY clause of window "w"`, "", "(w PARTITION"},
		{"SELECT 1 FROM pg_am WINDOW w AS (ORDER BY oid), x AS (w ORDER BY amname)", windowing, `cannot override ORDER BY clause of window "w"`, "", "(w ORDER"},
		{"SELECT 1 FROM pg_am WINDOW w AS (ROWS 1 PRECEDING), x AS (w)", windowing, `cannot copy window "w" because it has a frame clause`, "", "(w)"},
		{"SELECT count(*) OVER (w ORDER BY oid) FROM pg_am WINDOW w AS (ROWS 1 PRECEDING)", windowing, `cannot copy window "w" because it has a frame clause`, "", "(w ORDER"},
		{"SELECT count(*) OVER (w) FROM pg_am WINDOW w AS (ROWS 1 PRECEDING)", windowing, `cannot copy window "w" because it has a frame clause`, "Omit the parentheses in this OVER clause.", "(w)"},
		{"SELECT count(*) OVER (GROUPS 1 PRECEDING) FROM pg_am", windowing, "GROUPS mode requires an ORDER BY clause", "", "(GROUPS"},
		// frame offsets
		{"SELECT count(*) OVER (ORDER BY oid ROWS 'x'::text PRECEDING) FROM pg_am", pgerr.DatatypeMismatch, "argument of ROWS must be type bigint, not type text", "", "'x'"},
		{"SELECT count(*) OVER (ORDER BY oid GROUPS relpages PRECEDING) FROM pg_class", pgerr.InvalidColumnReference, "argument of GROUPS must not contain variables", "", "relpages"},
		{"SELECT count(*) OVER (ORDER BY relnatts RANGE 'x'::text PRECEDING) FROM pg_class", notSup, "RANGE with offset PRECEDING/FOLLOWING is not supported for column type smallint and offset type text", "Cast the offset value to an appropriate type.", "'x'"},
		{"SELECT count(*) OVER (ORDER BY relname RANGE 1 PRECEDING) FROM pg_class", notSup, "RANGE with offset PRECEDING/FOLLOWING is not supported for column type name", "", "1 PRECEDING"},
		{"SELECT count(*) OVER (ORDER BY reltuples RANGE 1 PRECEDING) FROM pg_class", notSup, "RANGE with offset PRECEDING/FOLLOWING for column type real is not supported in pqlite yet", "", "1 PRECEDING"},
	} {
		_, err := qrefStatement(a, tc.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Hint != tc.hint {
			t.Errorf("%s: got %v (%#v), want %s %q hint %q", tc.sql, err, err, tc.code, tc.msg, tc.hint)
			continue
		}
		want := 0
		if tc.at != "" {
			want = strings.Index(tc.sql, tc.at) + 1
		}
		if pe.Position != want {
			t.Errorf("%s: position %d, want %d", tc.sql, pe.Position, want)
		}
	}
}

// TestWindowClauses: the WindowClause entries of the golden statements: OVER name uses the WINDOW clause entry, an
// equal OVER clause is one window, a window that names another copies its PARTITION BY and ORDER BY, and a RANGE
// offset picks the in_range function of the sort column and offset types.
func TestWindowClauses(t *testing.T) {
	a := testAnalyzer(t)
	for _, tc := range []struct {
		sql  string
		want string // one line per window clause: winref name refname copiedorder partition order startfunc endfunc
	}{
		{"SELECT row_number() OVER w2 FROM pg_am WINDOW w1 AS (PARTITION BY amtype), w2 AS (w1 ORDER BY oid)",
			"1 w1 - false 1 0 0 0\n2 w2 w1 false 1 1 0 0"},
		{"SELECT row_number() OVER (ORDER BY oid), rank() OVER (ORDER BY oid), count(*) OVER (ORDER BY amname)  FROM pg_am",
			"1 - - false 0 1 0 0\n2 - - false 0 1 0 0"},
		{"SELECT 1 FROM pg_am WINDOW w AS (ORDER BY oid), x AS (w)", "1 w - false 0 1 0 0\n2 x w true 0 1 0 0"},
		{"SELECT count(*) OVER (ORDER BY relnatts RANGE BETWEEN 2 PRECEDING AND 1::int8 FOLLOWING) FROM pg_class", "1 - - false 0 1 4131 4130"},
		{"SELECT count(*) OVER (ORDER BY relpages RANGE 2 PRECEDING) FROM pg_class", "1 - - false 0 1 4128 0"},
		{"SELECT count(*) OVER (ORDER BY relpages RANGE '1' PRECEDING) FROM pg_class", "1 - - false 0 1 4128 0"},
	} {
		q, err := qrefStatement(a, tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		var got []string
		for _, wc := range q.WindowClause {
			dash := func(s string) string {
				if s == "" {
					return "-"
				}
				return s
			}
			got = append(got, strings.Join([]string{strconv.Itoa(wc.WinRef), dash(wc.Name), dash(wc.RefName), strconv.FormatBool(wc.CopiedOrder),
				strconv.Itoa(len(wc.PartitionClause)), strconv.Itoa(len(wc.OrderClause)), strconv.Itoa(int(wc.StartInRangeFunc)), strconv.Itoa(int(wc.EndInRangeFunc))}, " "))
		}
		if strings.Join(got, "\n") != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.sql, strings.Join(got, "\n"), tc.want)
		}
	}
}
