package parser

import (
	"strings"
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// opLocs returns, for every A_Expr, TypeCast, CollateClause and SubLink in
// sql in walk order, the text at its OpLoc ("" when OpLoc is -1). It reports
// an OpLoc that is neither -1 nor inside sql.
func opLocs(t *testing.T, sql string) []string {
	t.Helper()
	list, err := Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	var got []string
	add := func(off int) {
		switch {
		case off == -1:
			got = append(got, "")
		case off < 0 || off >= len(sql):
			t.Errorf("%q: OpLoc %d out of range", sql, off)
			got = append(got, "<bad>")
		default:
			got = append(got, sql[off:])
		}
	}
	nodes.Inspect(list, func(n nodes.Node) bool {
		switch n := n.(type) {
		case *nodes.A_Expr:
			add(n.OpLoc)
		case *nodes.TypeCast:
			add(n.OpLoc)
		case *nodes.CollateClause:
			add(n.OpLoc)
		case *nodes.SubLink:
			add(n.OpLoc)
		}
		return true
	})
	return got
}

// TestOpLoc pins the byte offset of the operator token (gram.y's @2) on the
// nodes the analyzer reports operator errors at. Each want is a prefix of the
// source from OpLoc; "" means OpLoc is -1.
func TestOpLoc(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"SELECT 1 + 'a'::int4, x IN (1), a BETWEEN 1 AND 2", []string{"+", "::int4", "IN (1)", "BETWEEN"}},
		{"SELECT a NOT BETWEEN 1 AND 2, b NOT IN (1, 2), c NOT LIKE 'x', d NOT ILIKE 'x', e NOT SIMILAR TO 'x'",
			[]string{"NOT BETWEEN", "NOT IN", "NOT LIKE", "NOT ILIKE", "NOT SIMILAR"}},
		{"SELECT a LIKE 'x' ESCAPE 'y', a ILIKE 'x', a SIMILAR TO 'x'", []string{"LIKE", "ILIKE", "SIMILAR"}},
		{`SELECT a COLLATE "C"`, []string{`COLLATE "C"`}},
		{"SELECT a IS DISTINCT FROM b, a IS NOT DISTINCT FROM b", []string{"IS DISTINCT", "IS NOT DISTINCT"}},
		{"SELECT a OPERATOR(pg_catalog.+) b, a @@ b", []string{"OPERATOR", "@@ b"}},
		{"SELECT a <= b, a <> b, a >= b, a ^ b, a % b", []string{"<=", "<>", ">=", "^ b", "% b"}},
		// SubLink: the IN or the operator token; NOT IN is the NOT token.
		{"SELECT x NOT IN (SELECT 1), y = ANY (SELECT 1), z < ALL (ARRAY[1])",
			[]string{"NOT IN", "= ANY", "< ALL"}},
		{"SELECT x IN (SELECT 1)", []string{"IN (SELECT"}},
		// Prefix operators and forms with no operator token: -1.
		{"SELECT - 'a', @ 'x', +1, -x, (SELECT 1), EXISTS (SELECT 1)", []string{"", "", "", "", "", ""}},
		{"SELECT CAST(1 AS int4), int4 '1', 'x'::text", []string{"", "", "::text"}},
		// b_expr: the BETWEEN lower bound.
		{"SELECT a BETWEEN 1 + 2 AND 3", []string{"BETWEEN", "+ 2"}},
		{"SELECT a BETWEEN 1::int4 AND 3", []string{"BETWEEN", "::int4"}},
		{"SELECT a BETWEEN b IS DISTINCT FROM c AND 3", []string{"BETWEEN", "IS DISTINCT"}},
		{"SELECT a BETWEEN b OPERATOR(pg_catalog.+) c AND 3", []string{"BETWEEN", "OPERATOR"}},
		{"SELECT a BETWEEN b @@ c AND 3, a BETWEEN b < c AND 3", []string{"BETWEEN", "@@ c", "BETWEEN", "< c"}},
		{"SELECT x FROM t WHERE a = (1 + 2)", []string{"=", "+ 2"}},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			got := opLocs(t, tc.sql)
			if len(got) != len(tc.want) {
				t.Fatalf("OpLoc texts = %q, want %d entries like %q", got, len(tc.want), tc.want)
			}
			for i := range got {
				if tc.want[i] == "" && got[i] != "" || !strings.HasPrefix(got[i], tc.want[i]) {
					t.Errorf("node %d: OpLoc text = %q, want prefix %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestOpLocBool pins OpLoc of BoolExpr (AND and OR), NullTest and BooleanTest,
// gram.y's @2. The walk is outermost first, so a left-nested chain lists the
// last operator first. NOT and the NOT IN sublink wrapper have -1.
func TestOpLocBool(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"SELECT a AND b, c OR d", []string{"AND b", "OR d"}},
		{"SELECT a AND b AND c", []string{"AND c", "AND b AND c"}},
		{"SELECT (a OR b) OR c", []string{"OR c", "OR b) OR c"}},
		{"SELECT a IS NULL, a IS NOT NULL, a ISNULL, a NOTNULL", []string{"IS NULL", "IS NOT NULL", "ISNULL", "NOTNULL"}},
		{"SELECT a IS TRUE, a IS NOT FALSE, a IS UNKNOWN, a IS NOT UNKNOWN",
			[]string{"IS TRUE", "IS NOT FALSE", "IS UNKNOWN", "IS NOT UNKNOWN"}},
		{"SELECT NOT a, b IS NOT DOCUMENT, c IS NOT NORMALIZED", []string{"", "", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			list, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			add := func(off int) {
				if off == -1 {
					got = append(got, "")
				} else if off < 0 || off >= len(tc.sql) {
					t.Errorf("OpLoc %d out of range", off)
				} else {
					got = append(got, tc.sql[off:])
				}
			}
			nodes.Inspect(list, func(n nodes.Node) bool {
				switch n := n.(type) {
				case *nodes.BoolExpr:
					add(n.OpLoc)
				case *nodes.NullTest:
					add(n.OpLoc)
				case *nodes.BooleanTest:
					add(n.OpLoc)
				}
				return true
			})
			if len(got) != len(tc.want) {
				t.Fatalf("OpLoc texts = %q, want %d entries like %q", got, len(tc.want), tc.want)
			}
			for i := range got {
				if tc.want[i] == "" && got[i] != "" || !strings.HasPrefix(got[i], tc.want[i]) {
					t.Errorf("node %d: OpLoc text = %q, want prefix %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestOpLocOffsets pins exact byte offsets for one statement.
func TestOpLocOffsets(t *testing.T) {
	sql := "SELECT 1 + 'a'::int4, x IN (1), a BETWEEN 1 AND 2"
	list, err := Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	nodes.Inspect(list, func(n nodes.Node) bool {
		switch n := n.(type) {
		case *nodes.A_Expr:
			got = append(got, n.OpLoc)
		case *nodes.TypeCast:
			got = append(got, n.OpLoc)
		}
		return true
	})
	want := []int{9, 14, 24, 34}
	if len(got) != len(want) {
		t.Fatalf("OpLocs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("OpLocs = %v, want %v", got, want)
			break
		}
	}
}

// firstResTarget returns the value of the first SELECT target of sql.
func firstTarget(t *testing.T, sql string) nodes.Node {
	t.Helper()
	list, err := Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	sel := list.Items[0].(*nodes.RawStmt).Stmt.(*nodes.SelectStmt)
	return sel.TargetList.Items[0].(*nodes.ResTarget).Val
}

// TestUnaryPlus: gram.y builds a prefix "+" A_Expr rather than dropping the
// operator, in both a_expr and b_expr.
func TestUnaryPlus(t *testing.T) {
	for _, sql := range []string{"SELECT +1", "SELECT + 'a'", "SELECT a BETWEEN +1 AND 3"} {
		n := firstTarget(t, sql)
		if b, ok := n.(*nodes.A_Expr); ok && b.Kind == nodes.AEXPR_BETWEEN {
			n = b.Rexpr.(*nodes.List).Items[0]
		}
		a, ok := n.(*nodes.A_Expr)
		if !ok {
			t.Fatalf("%s: got %T, want *A_Expr", sql, n)
		}
		op := a.Name.Items[0].(*nodes.String).Str
		if a.Kind != nodes.AEXPR_OP || op != "+" || a.Lexpr != nil || a.Rexpr == nil {
			t.Errorf("%s: kind=%v op=%q lexpr=%v rexpr=%v", sql, a.Kind, op, a.Lexpr, a.Rexpr)
		}
		if got := strings.IndexByte(sql, '+'); a.Loc.Start != got {
			t.Errorf("%s: Loc.Start = %d, want %d", sql, a.Loc.Start, got)
		}
		if a.OpLoc != -1 {
			t.Errorf("%s: OpLoc = %d, want -1", sql, a.OpLoc)
		}
	}
}

// typmodInts returns the integer typmods of tn, accepting a bare Integer or
// an A_Const wrapping one.
func typmodInts(t *testing.T, tn *nodes.TypeName) []int64 {
	t.Helper()
	var out []int64
	if tn.Typmods == nil {
		return nil
	}
	for _, m := range tn.Typmods.Items {
		if c, ok := m.(*nodes.A_Const); ok {
			m = c.Val
		}
		i, ok := m.(*nodes.Integer)
		if !ok {
			t.Fatalf("typmod %T, want Integer", m)
		}
		out = append(out, i.Ival)
	}
	return out
}

// TestCharTypmod: Typename's bare character types get typmod 1 (gram.y
// CharacterWithoutLength), ConstTypename's do not (ConstCharacter), varchar
// has none.
func TestCharTypmod(t *testing.T) {
	cases := []struct {
		sql  string
		want []int64
	}{
		{"SELECT 'abc'::char", []int64{1}},
		{"SELECT 'abc'::character", []int64{1}},
		{"SELECT CAST('abc' AS nchar)", []int64{1}},
		{"SELECT 'abc'::national character", []int64{1}},
		{"SELECT 'abc'::char(3)", []int64{3}},
		{"SELECT 'abc'::character varying", nil},
		{"SELECT 'abc'::varchar", nil},
		{"SELECT 'abc'::bpchar", nil},
		{"SELECT 'abc'::pg_catalog.bpchar", nil},
		{"SELECT char 'abc'", nil},
		{"SELECT character 'abc'", nil},
		{"SELECT char(2) 'abc'", []int64{2}},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			tc2 := firstTarget(t, tc.sql).(*nodes.TypeCast)
			got := typmodInts(t, tc2.TypeName)
			if len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
				t.Errorf("typmods = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestConstTypmod: a typmod written before a string constant is kept, whatever
// follows it (timestamp(1) with time zone '...'); only the implicit length of a
// bare char or bit is dropped (gram.y ConstCharacter, ConstBit).
func TestConstTypmod(t *testing.T) {
	cases := []struct {
		sql  string
		want []int64
	}{
		{"SELECT timestamp(1) with time zone '2020-01-01 00:00:00.16+00'", []int64{1}},
		{"SELECT timestamp(2) without time zone '2020-01-01'", []int64{2}},
		{"SELECT timestamp(3) '2020-01-01'", []int64{3}},
		{"SELECT time(1) with time zone '00:00:00.16+00'", []int64{1}},
		{"SELECT time(2) without time zone '00:00:00.16'", []int64{2}},
		{"SELECT timestamp with time zone '2020-01-01'", nil},
		{"SELECT char 'x'", nil},
		{"SELECT 'x'::char", []int64{1}},
		{"SELECT bit '1'", nil},
		{"SELECT '1'::bit", []int64{1}},
		{"SELECT bit(3) '101'", []int64{3}},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			tc2 := firstTarget(t, tc.sql).(*nodes.TypeCast)
			got := typmodInts(t, tc2.TypeName)
			if len(got) != len(tc.want) || (len(got) == 1 && got[0] != tc.want[0]) {
				t.Errorf("typmods = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTypeNameLoc: every type name in an expression carries the offset of its
// first token, as gram.y's @1.
func TestTypeNameLoc(t *testing.T) {
	cases := []struct {
		sql  string
		want string
	}{
		{"SELECT 'a'::int4", "int4"},
		{"SELECT 'a'::integer", "integer"},
		{"SELECT 'a'::varchar(0)", "varchar(0)"},
		{"SELECT 'a'::character varying(3)", "character varying(3)"},
		{"SELECT 'a'::char", "char"},
		{"SELECT 'a'::double precision", "double precision"},
		{"SELECT 'a'::nosuch", "nosuch"},
		{"SELECT 'a'::int4[]", "int4[]"},
		{"SELECT 'a'::setof int4", "int4"},
		{"SELECT CAST('a' AS int4)", "int4"},
		{"SELECT int4 '1'", "int4 '1'"},
		{"SELECT nosuch '1'", "nosuch '1'"},
		{"SELECT pg_catalog.int4 '1'", "pg_catalog.int4 '1'"},
		{"SELECT char 'abc'", "char 'abc'"},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			tn := firstTarget(t, tc.sql).(*nodes.TypeCast).TypeName
			if tn.Loc.Start < 0 || !strings.HasPrefix(tc.sql[tn.Loc.Start:], tc.want) {
				t.Errorf("TypeName.Loc.Start = %d, want offset of %q", tn.Loc.Start, tc.want)
			}
		})
	}
}

// TestParenLoc: gram.y's '(' a_expr ')' returns the inner expression as it is, so it keeps its own
// location; an implicit row starts at its '('.
func TestParenLoc(t *testing.T) {
	cases := []struct {
		sql  string
		want string
	}{
		{"SELECT (1)", "1)"},
		{"SELECT ((abc))", "abc))"},
		{"SELECT (abs(1))", "abs(1))"},
		{"SELECT (1, 2)", "(1, 2)"},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			var loc nodes.Loc
			switch n := firstTarget(t, tc.sql).(type) {
			case *nodes.A_Const:
				loc = n.Loc
			case *nodes.ColumnRef:
				loc = n.Loc
			case *nodes.FuncCall:
				loc = n.Loc
			case *nodes.RowExpr:
				loc = n.Loc
			default:
				t.Fatalf("got %T", n)
			}
			if loc.Start < 0 || !strings.HasPrefix(tc.sql[loc.Start:], tc.want) {
				t.Errorf("Loc.Start = %d, want offset of %q", loc.Start, tc.want)
			}
		})
	}
}

// TestCaseWhenLoc checks that a CaseWhen starts at its WHEN token, as gram.y's @1 of when_clause.
func TestCaseWhenLoc(t *testing.T) {
	sql := "SELECT CASE 1 WHEN 2 THEN 3 WHEN 4 THEN 5 END"
	c := firstTarget(t, sql).(*nodes.CaseExpr)
	for i, want := range []string{"WHEN 2", "WHEN 4"} {
		w := c.Args.Items[i].(*nodes.CaseWhen)
		if w.Loc.Start < 0 || !strings.HasPrefix(sql[w.Loc.Start:], want) {
			t.Errorf("CaseWhen %d: Loc.Start = %d, want offset of %q", i, w.Loc.Start, want)
		}
	}
}
