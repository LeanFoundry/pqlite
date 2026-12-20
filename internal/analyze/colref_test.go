package analyze

import (
	"context"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// colItem is a visible range table entry that is not a relation.
func colItem(name string, rt int, cols ...ScopeCol) *ScopeItem {
	return &ScopeItem{Name: name, RTIndex: rt, Cols: cols, RelVisible: true, ColsVisible: true}
}

func scol(name string, att int16, typ uint32) ScopeCol {
	return ScopeCol{Name: name, AttNum: att, Type: typ, TypMod: -1}
}

// TestColref covers what a single relation scope of the recorded rows cannot: two levels, two
// items with one column name, hidden items, aliases that hide system columns, and parameters.
func TestColref(t *testing.T) {
	a := testAnalyzer(t)
	outer := &Scope{Items: []*ScopeItem{colItem("o", 1, scol("x", 1, pgoid.INT4OID), scol("z", 2, pgoid.TEXTOID))}}
	inner := &Scope{Parent: outer, Items: []*ScopeItem{
		colItem("a", 1, scol("x", 1, pgoid.INT8OID), scol("y", 2, pgoid.NAMEOID), ScopeCol{Name: "gone", AttNum: 3, Type: pgoid.INT4OID, Dropped: true}),
		colItem("b", 2, scol("y", 1, pgoid.INT4OID), scol("ctid", 2, pgoid.TEXTOID)),
	}}
	inner.Items[1].RelID = 1259 // a relation, whose system column ctid an alias column hides
	hidden := &Scope{Items: []*ScopeItem{
		colItem("c", 1, scol("w", 1, pgoid.INT4OID)),
		{Name: "d", RTIndex: 2, Cols: []ScopeCol{scol("v", 1, pgoid.INT4OID)}, RelVisible: true},
		{Name: "e", RTIndex: 3, Cols: []ScopeCol{scol("u", 1, pgoid.INT4OID)}, ColsVisible: true},
	}}

	tests := []struct {
		sql   string
		sc    *Scope
		v     *Var // want this Var, or
		code  string
		pos   int
		msg   string
		extra string // detail
	}{
		{sql: "SELECT x", sc: inner, v: &Var{RT: 1, Att: 1, Type: pgoid.INT8OID, TypMod: -1, Loc: 7}},
		{sql: "SELECT z", sc: inner, v: &Var{RT: 1, Att: 2, Type: pgoid.TEXTOID, TypMod: -1, LevelsUp: 1, Loc: 7}},
		{sql: "SELECT o.x", sc: inner, v: &Var{RT: 1, Att: 1, Type: pgoid.INT4OID, TypMod: -1, LevelsUp: 1, Loc: 7}},
		{sql: "SELECT b.y", sc: inner, v: &Var{RT: 2, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}},
		{sql: "SELECT y", sc: inner, code: pgerr.AmbiguousColumn, pos: 8, msg: `column reference "y" is ambiguous`},
		{sql: "SELECT gone", sc: inner, code: pgerr.UndefinedColumn, pos: 8, msg: `column "gone" does not exist`},
		{sql: "SELECT a.gone", sc: inner, code: pgerr.UndefinedColumn, pos: 8, msg: "column a.gone does not exist"},
		{sql: "SELECT b.ctid", sc: inner, v: &Var{RT: 2, Att: 2, Type: pgoid.TEXTOID, TypMod: -1, Loc: 7}},
		{sql: "SELECT b.tableoid", sc: inner, v: &Var{RT: 2, Att: -6, Type: pgoid.OIDOID, TypMod: -1, Loc: 7}},
		{sql: "SELECT a.tableoid", sc: inner, code: pgerr.UndefinedColumn, pos: 8, msg: "column a.tableoid does not exist"},
		// t.fn is the function fn on the whole row when t has no column fn.
		{sql: "SELECT a.row_to_json", sc: inner, code: pgerr.FeatureNotSupported, pos: 8, msg: "a function on a whole-row reference is not supported in pqlite yet"},
		{sql: "SELECT pg_catalog.pg_class.row_to_json", sc: scopeFor(t, a, "pg_class"), code: pgerr.FeatureNotSupported, pos: 8, msg: "a function on a whole-row reference is not supported in pqlite yet"},
		{sql: "SELECT postgres.pg_catalog.pg_class.row_to_json", sc: scopeFor(t, a, "pg_class"), code: pgerr.FeatureNotSupported, pos: 8, msg: "a function on a whole-row reference is not supported in pqlite yet"},
		{sql: "SELECT a.nosuchfn", sc: inner, code: pgerr.UndefinedColumn, pos: 8, msg: "column a.nosuchfn does not exist"},
		{sql: "SELECT w", sc: hidden, v: &Var{RT: 1, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}},
		{sql: "SELECT d.v", sc: hidden, v: &Var{RT: 2, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}},
		{sql: "SELECT u", sc: hidden, v: &Var{RT: 3, Att: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}},
		{sql: "SELECT e.u", sc: hidden, code: pgerr.UndefinedTable, pos: 8, msg: `invalid reference to FROM-clause entry for table "e"`,
			extra: `There is an entry for table "e", but it cannot be referenced from this part of the query.`},
		{sql: "SELECT postgres.pg_catalog.pg_class.relkind FROM pg_class", sc: scopeFor(t, a, "pg_class"), v: &Var{RT: 1, Att: 18, Type: pgoid.CHAROID, TypMod: -1, Loc: 7}},
		{sql: "SELECT a.b.c.d.e", sc: inner, code: pgerr.SyntaxError, pos: 8, msg: "improper qualified name (too many dotted names): a.b.c.d.e"},
		// A whole row is a Var of attribute 0: of RECORD for an item that is not a relation, of the row type for a
		// relation (pg_class is type 83).
		{sql: "SELECT a", sc: inner, v: &Var{RT: 1, Att: 0, Type: pgoid.RECORDOID, TypMod: -1, Loc: 7}},
		{sql: "SELECT a.*", sc: inner, v: &Var{RT: 1, Att: 0, Type: pgoid.RECORDOID, TypMod: -1, Loc: 7}},
		{sql: "SELECT o", sc: inner, v: &Var{RT: 1, Att: 0, Type: pgoid.RECORDOID, TypMod: -1, LevelsUp: 1, Loc: 7}},
		{sql: "SELECT o.*", sc: inner, v: &Var{RT: 1, Att: 0, Type: pgoid.RECORDOID, TypMod: -1, LevelsUp: 1, Loc: 7}},
		{sql: "SELECT pg_class", sc: scopeFor(t, a, "pg_class"), v: &Var{RT: 1, Att: 0, Type: 83, TypMod: -1, Loc: 7}},
		{sql: "SELECT pg_class.*", sc: scopeFor(t, a, "pg_class"), v: &Var{RT: 1, Att: 0, Type: 83, TypMod: -1, Loc: 7}},
		{sql: "SELECT pg_catalog.pg_class.*", sc: scopeFor(t, a, "pg_class"), v: &Var{RT: 1, Att: 0, Type: 83, TypMod: -1, Loc: 7}},
		{sql: "SELECT dup", sc: &Scope{Items: []*ScopeItem{colItem("dup", 1, scol("x", 1, pgoid.INT4OID)), colItem("dup", 2, scol("y", 1, pgoid.INT4OID))}},
			code: pgerr.AmbiguousAlias, pos: 8, msg: `table reference "dup" is ambiguous`},
		{sql: "SELECT $1", sc: nil, code: pgerr.UndefinedParameter, pos: 8, msg: "there is no parameter $1"},
	}
	for _, tc := range tests {
		target, _ := parseTarget(t, tc.sql)
		e, err := a.Expr(context.Background(), tc.sql, target, tc.sc, ExprKindSelectTarget)
		if tc.v != nil {
			if v, ok := e.(*Var); err != nil || !ok || !reflect.DeepEqual(*v, *tc.v) {
				t.Errorf("%s: got %#v, %v; want %+v", tc.sql, e, err, *tc.v)
			}
			continue
		}
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Position != tc.pos || pe.Message != tc.msg || pe.Detail != tc.extra {
			t.Errorf("%s: got %#v, %v; want %s pos=%d %q detail %q", tc.sql, e, err, tc.code, tc.pos, tc.msg, tc.extra)
		}
	}
}

func TestParamRef(t *testing.T) {
	a := testAnalyzer(t)
	a.ParamTypes = []uint32{pgoid.INT4OID, pgoid.TEXTOID}
	for _, tc := range []struct {
		sql  string
		want *Param
	}{
		{"SELECT $1", &Param{ID: 1, Type: pgoid.INT4OID, TypMod: -1, Loc: 7}},
		{"SELECT $2", &Param{ID: 2, Type: pgoid.TEXTOID, TypMod: -1, Coll: 100, Loc: 7}},
		{"SELECT $3", nil},
	} {
		target, _ := parseTarget(t, tc.sql)
		e, err := a.Expr(context.Background(), tc.sql, target, nil, ExprKindSelectTarget)
		if tc.want == nil {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.UndefinedParameter || pe.Position != 8 || pe.Message != "there is no parameter $3" {
				t.Errorf("%s: got %#v, %v", tc.sql, e, err)
			}
			continue
		}
		if p, ok := e.(*Param); err != nil || !ok || *p != *tc.want {
			t.Errorf("%s: got %#v, %v; want %+v", tc.sql, e, err, *tc.want)
		}
	}
}
