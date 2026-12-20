package rewrite

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
)

// TestQueryExprsDML: the RETURNING list and the expressions of ON CONFLICT of an INSERT, and the join condition and the
// actions of a MERGE, are expressions of the query, so a
// volatile function or a read of a table in them counts for queryVolatile and queryReads.
func TestQueryExprsDML(t *testing.T) {
	const relid = 4242
	volatile := &analyze.FuncExpr{Vol: 'v'}
	reads := &analyze.SubLink{Kind: 1, Subselect: &analyze.Query{
		JoinTree: &analyze.FromExpr{},
		RTable:   []*analyze.RangeTblEntry{{Kind: analyze.RTERelation, RelID: relid}},
	}}
	for _, c := range []struct {
		name string
		set  func(q *analyze.Query, x analyze.Expr)
	}{
		{"RETURNING", func(q *analyze.Query, x analyze.Expr) { q.ReturningList = []*analyze.TargetEntry{{Expr: x}} }},
		{"ON CONFLICT SET", func(q *analyze.Query, x analyze.Expr) {
			q.OnConflict = &analyze.OnConflictExpr{Set: []*analyze.TargetEntry{{Expr: x}}}
		}},
		{"ON CONFLICT WHERE", func(q *analyze.Query, x analyze.Expr) { q.OnConflict = &analyze.OnConflictExpr{Where: x} }},
		{"ON CONFLICT arbiter WHERE", func(q *analyze.Query, x analyze.Expr) { q.OnConflict = &analyze.OnConflictExpr{ArbiterWhere: x} }},
		{"MERGE join condition", func(q *analyze.Query, x analyze.Expr) { q.MergeJoinCondition = x }},
		{"MERGE action condition", func(q *analyze.Query, x analyze.Expr) {
			q.MergeActionList = []*analyze.MergeAction{{Qual: x}}
		}},
		{"MERGE action target list", func(q *analyze.Query, x analyze.Expr) {
			q.MergeActionList = []*analyze.MergeAction{{TargetList: []*analyze.TargetEntry{{Expr: x}}}}
		}},
	} {
		q := func(x analyze.Expr) *analyze.Query {
			q := &analyze.Query{CommandType: analyze.CmdInsert, JoinTree: &analyze.FromExpr{}}
			c.set(q, x)
			return q
		}
		if !queryVolatile(q(volatile)) {
			t.Errorf("%s with a volatile function: queryVolatile is false", c.name)
		}
		if queryVolatile(q(&analyze.Const{})) {
			t.Errorf("%s with a constant: queryVolatile is true", c.name)
		}
		if !queryReads(q(reads), relid, nil) {
			t.Errorf("%s with a sub-select of the table: queryReads is false", c.name)
		}
		if queryReads(q(&analyze.Const{}), relid, nil) {
			t.Errorf("%s with a constant: queryReads is true", c.name)
		}
	}
}

// TestSubLinkSiblings: an expression with two sub-selects, the first of which reads a table, calls a volatile function
// or refers to a recursive item, says so whatever the second does.
func TestSubLinkSiblings(t *testing.T) {
	const relid = 4242
	sub := func(q analyze.Query) *analyze.SubLink {
		q.JoinTree = &analyze.FromExpr{}
		return &analyze.SubLink{Kind: 1, Subselect: &q}
	}
	reads := sub(analyze.Query{RTable: []*analyze.RangeTblEntry{{Kind: analyze.RTERelation, RelID: relid}}})
	volatile := sub(analyze.Query{TargetList: []*analyze.TargetEntry{{Expr: &analyze.FuncExpr{Vol: 'v'}}}})
	plain := sub(analyze.Query{})
	for _, c := range []struct {
		name  string
		check func(x analyze.Expr) bool
		first *analyze.SubLink
	}{
		{"reads the table", func(x analyze.Expr) bool { return exprReads(x, relid, nil) }, reads},
		{"volatile", hasVolatileSubLink, volatile},
		{"reads any table", func(x analyze.Expr) bool {
			q := &analyze.Query{JoinTree: &analyze.FromExpr{}, TargetList: []*analyze.TargetEntry{{Expr: x}}}
			return readsTable(q, 0)
		}, reads},
	} {
		if x := (&analyze.OpExpr{Args: []analyze.Expr{c.first, plain}}); !c.check(x) {
			t.Errorf("%s: false for the sub-select first, a plain one after", c.name)
		}
		if x := (&analyze.OpExpr{Args: []analyze.Expr{plain, c.first}}); !c.check(x) {
			t.Errorf("%s: false for a plain sub-select first", c.name)
		}
		if x := (&analyze.OpExpr{Args: []analyze.Expr{plain, plain}}); c.check(x) {
			t.Errorf("%s: true for two plain sub-selects", c.name)
		}
	}
}
