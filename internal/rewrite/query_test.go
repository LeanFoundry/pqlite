package rewrite_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestLimitNotConst: a LIMIT or OFFSET that is not a constant goes through helper -46 (D10), which
// holds both values in every call so that OFFSET's error comes first (R9).
func TestLimitNotConst(t *testing.T) {
	param := func(id int) *analyze.Param {
		return &analyze.Param{Kind: 0, ID: id, Type: pgoid.INT8OID, TypMod: -1}
	}
	t.Run("limit", func(t *testing.T) {
		q := selectQ(nil, nil, i4(1))
		q.LimitCount = param(1)
		wantSQL(t, q, `SELECT 1 AS c1 LIMIT pgv(-46, 0, NULL, ?1)`)
	})
	t.Run("offset", func(t *testing.T) {
		q := selectQ(nil, nil, i4(1))
		q.LimitOffset = param(1)
		wantSQL(t, q, `SELECT 1 AS c1 LIMIT pgv(-46, 0, ?1, NULL) OFFSET pgv(-46, 1, ?1, NULL)`)
	})
	t.Run("both and a constant", func(t *testing.T) {
		q := selectQ(nil, nil, i4(1))
		q.LimitCount, q.LimitOffset = param(2), i8(-1)
		wantSQL(t, q, `SELECT 1 AS c1 LIMIT pgv(-46, 0, -1, ?1) OFFSET pgv(-46, 1, -1, ?1)`)
	})
}

// TestSetOpColumnType: a leaf column whose type differs from the column type of its set operation
// is coerced by the operation's coercion expression, over the column c<n> of the arm
// (generate_setop_tlist, prepunion.c:1357); the leaf itself is as written.
func TestSetOpColumnType(t *testing.T) {
	leaf := func(x analyze.Expr) *analyze.RangeTblEntry {
		return &analyze.RangeTblEntry{Kind: analyze.RTESubquery, Subquery: selectQ(nil, nil, x)}
	}
	toInt8 := &analyze.FuncExpr{FuncID: pgoid.F_INT4_INT8, ResultType: pgoid.INT8OID, Vol: 'i', Args: []analyze.Expr{&analyze.CaseTestExpr{Type: pgoid.INT4OID, TypMod: -1}}}
	q := &analyze.Query{CommandType: analyze.CmdSelect, JoinTree: &analyze.FromExpr{},
		RTable: []*analyze.RangeTblEntry{leaf(i4(1)), leaf(i8(1))},
		SetOperations: &analyze.SetOperationStmt{Op: 1, All: true, Larg: &analyze.RangeTblRef{RTIndex: 1}, Rarg: &analyze.RangeTblRef{RTIndex: 2},
			ColTypes: []uint32{pgoid.INT8OID}, ColTypMods: []int32{-1}, ColCollations: []uint32{0},
			LCoerce: []analyze.Expr{toInt8}, RCoerce: []analyze.Expr{nil}},
		TargetList: []*analyze.TargetEntry{{Expr: &analyze.Var{RT: 1, Att: 1, Type: pgoid.INT8OID, TypMod: -1}, ResNo: 1, ResName: "x"}},
	}
	wantSQL(t, q, `SELECT * FROM (SELECT pgi(480, c1) AS c1 FROM (SELECT 1 AS c1)) UNION ALL SELECT * FROM (SELECT 1 AS c1)`)
}

// TestSetOpOldTree: a set operation tree without coercions, as a view stored by an older build has,
// is refused where its inputs differ in type, and emitted where they do not.
func TestSetOpOldTree(t *testing.T) {
	leaf := func(x analyze.Expr) *analyze.RangeTblEntry {
		return &analyze.RangeTblEntry{Kind: analyze.RTESubquery, Subquery: selectQ(nil, nil, x)}
	}
	tree := func(l, r analyze.Expr, typ uint32) *analyze.Query {
		return &analyze.Query{CommandType: analyze.CmdSelect, JoinTree: &analyze.FromExpr{},
			RTable: []*analyze.RangeTblEntry{leaf(l), leaf(r)},
			SetOperations: &analyze.SetOperationStmt{Op: 1, All: true, Larg: &analyze.RangeTblRef{RTIndex: 1}, Rarg: &analyze.RangeTblRef{RTIndex: 2},
				ColTypes: []uint32{typ}, ColTypMods: []int32{0}, ColCollations: []uint32{0}},
			TargetList: []*analyze.TargetEntry{{Expr: &analyze.Var{RT: 1, Att: 1, Type: typ, TypMod: -1}, ResNo: 1, ResName: "x"}},
		}
	}
	wantError(t, tree(i4(1), i8(1), pgoid.INT8OID), pgerr.FeatureNotSupported, "a set operation over columns of different types is not supported in pqlite yet")
	wantSQL(t, tree(i4(1), i4(2), pgoid.INT4OID), `SELECT * FROM (SELECT 1 AS c1) UNION ALL SELECT * FROM (SELECT 2 AS c1)`)
}
