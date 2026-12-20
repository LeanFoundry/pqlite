package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestCollate covers the collation pass on the cases that the recorded rows only show through the
// shape dump: the strength rules of merge_collation_state, conflicts, and CASE.
func TestCollate(t *testing.T) {
	a := testAnalyzer(t)
	op := func(sql string) *OpExpr {
		t.Helper()
		e, err := analyzeSQL(t, a, sql)
		o, ok := e.(*OpExpr)
		if err != nil || !ok {
			t.Fatalf("%s: got %#v, %v", sql, e, err)
		}
		return o
	}

	// A name column and text constants: the column's collation, C, beats the default.
	if o := op("SELECT relname || 'x' FROM pg_class"); o.Coll != 950 || o.InputColl != 950 {
		t.Errorf("relname || 'x': coll %d input %d, want 950", o.Coll, o.InputColl)
	}
	// Constants only: the type's collation, default.
	if o := op("SELECT 'a' || 'b'"); o.Coll != 100 || o.InputColl != 100 {
		t.Errorf("'a' || 'b': coll %d input %d, want 100", o.Coll, o.InputColl)
	}
	// A comparison is not collatable but has an input collation.
	if o := op("SELECT relname COLLATE \"POSIX\" = relname FROM pg_class"); o.Coll != 0 || o.InputColl != 951 {
		t.Errorf("COLLATE POSIX: coll %d input %d, want 0 and 951", o.Coll, o.InputColl)
	}
	// An integer operator has none.
	if o := op("SELECT relpages + 1 FROM pg_class"); o.Coll != 0 || o.InputColl != 0 {
		t.Errorf("relpages + 1: coll %d input %d, want 0", o.Coll, o.InputColl)
	}
	// Two different explicit collations are an error at the second COLLATE.
	_, err := analyzeSQL(t, a, `SELECT relname COLLATE "POSIX" < 'x' COLLATE "C" FROM pg_class`)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.CollationMismatch || pe.Position != 38 ||
		pe.Message != `collation mismatch between explicit collations "POSIX" and "C"` {
		t.Errorf("explicit conflict: got %v", err)
	}
	// The same explicit collation twice is fine.
	if o := op(`SELECT 'a' COLLATE "C" < 'b' COLLATE "C"`); o.InputColl != 950 {
		t.Errorf("same COLLATE: input %d, want 950", o.InputColl)
	}

	// Two different non-default implicit collations are a conflict, with no error: collation 0.
	d := Var{RT: 1, Att: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: 100, Loc: 7}
	c, posix := d, d
	c.Coll, c.Att, c.Loc = 950, 2, 12
	posix.Coll, posix.Att, posix.Loc = 951, 3, 17
	sc := &Scope{Items: []*ScopeItem{colItem("t", 1,
		ScopeCol{Name: "d", AttNum: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: 100},
		ScopeCol{Name: "c", AttNum: 2, Type: pgoid.TEXTOID, TypMod: -1, Coll: 950},
		ScopeCol{Name: "p", AttNum: 3, Type: pgoid.TEXTOID, TypMod: -1, Coll: 951})}}
	run := func(sql string) Expr {
		t.Helper()
		target, _ := parseTarget(t, sql)
		e, err := a.Expr(t.Context(), sql, target, sc, ExprKindSelectTarget)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return e
	}
	for _, tc := range []struct {
		sql         string
		coll, input uint32
	}{
		{"SELECT c || p", 0, 0},                 // conflict
		{"SELECT d || c", 950, 950},             // non-default beats default
		{"SELECT c || d", 950, 950},             // in either order
		{`SELECT c || p COLLATE "C"`, 950, 950}, // explicit resolves the conflict
		{"SELECT (c || p) || d", 0, 0},          // conflict bubbles up
		{`SELECT (c || p) || d COLLATE "POSIX"`, 951, 951},
	} {
		if o, ok := run(tc.sql).(*OpExpr); !ok || o.Coll != tc.coll || o.InputColl != tc.input {
			t.Errorf("%s: got %+v, want coll %d input %d", tc.sql, o, tc.coll, tc.input)
		}
	}

	// COALESCE and CASE take the collation of their results; CASE ignores its test expression and
	// conditions, and the placeholder has the collation of the test expression.
	if co, ok := run("SELECT COALESCE(c, 'x')").(*CoalesceExpr); !ok || co.Coll != 950 {
		t.Errorf("COALESCE: got %+v", co)
	}
	cs, ok := run("SELECT CASE c WHEN 'x' THEN d ELSE d END").(*CaseExpr)
	if !ok || cs.Coll != 100 {
		t.Fatalf("CASE: got %+v", cs)
	}
	if o, ok := cs.Whens[0].Cond.(*OpExpr); !ok || o.InputColl != 950 || o.Args[0].(*CaseTestExpr).Coll != 950 {
		t.Errorf("CASE condition: got %+v", cs.Whens[0].Cond)
	}
	if mm, ok := run("SELECT GREATEST(d, c, 'x')").(*MinMaxExpr); !ok || mm.Coll != 950 || mm.InputColl != 950 {
		t.Errorf("GREATEST: got %+v", mm)
	}
	// An explicit COLLATE in the test expression of a CASE does not reach the result.
	if cs, ok := run(`SELECT CASE c COLLATE "POSIX" WHEN 'x' THEN p ELSE p END`).(*CaseExpr); !ok || cs.Coll != 951 {
		t.Errorf("CASE COLLATE: got %+v", cs)
	}
	if cs, ok := run(`SELECT CASE d COLLATE "POSIX" WHEN 'x' THEN c ELSE c END`).(*CaseExpr); !ok || cs.Coll != 950 ||
		cs.Whens[0].Cond.(*OpExpr).InputColl != 951 {
		t.Errorf("CASE COLLATE: got %+v", cs)
	}
}
