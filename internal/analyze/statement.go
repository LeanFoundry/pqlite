package analyze

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Statement analyzes the SELECT, VALUES, set operation, INSERT, UPDATE, DELETE or MERGE st: transformStmt of
// analyze.c. What a later step adds gives 0A000: WITH RECURSIVE, SEARCH and CYCLE, SELECT INTO,
// ordered-set aggregates, ON CONFLICT of an INSERT, WHERE CURRENT OF, a sub-SELECT or an
// indirection in the SET list of an UPDATE, and a whole-row reference.
func (a *Analyzer) Statement(ctx context.Context, src string, st nodes.Node) (*Query, error) {
	p := &pstate{Analyzer: a, ctx: ctx, src: src, sc: &Scope{}, nextResNo: 1, resolveUnknowns: true}
	q, err := p.transformStmt(st, true)
	if err != nil {
		return nil, err
	}
	if a.VarParams {
		if err := p.checkParams(q); err != nil {
			return nil, err
		}
	}
	return q, nil
}

// InsertSelectQuery analyzes the INSERT ins, whose rows come from sub, a query that Statement has analyzed already, so
// that the query is not analyzed again, in a catalog that has changed since: CREATE TABLE AS fills its new table so.
// ins.SelectStmt only has to be a SELECT.
func (a *Analyzer) InsertSelectQuery(ctx context.Context, src string, ins *nodes.InsertStmt, sub *Query) (*Query, error) {
	p := &pstate{Analyzer: a, ctx: ctx, src: src, sc: &Scope{}, nextResNo: 1, resolveUnknowns: true, source: sub}
	return p.transformInsertStmt(ins)
}

// subAnalyze is parse_sub_analyze: the query of a sub-SELECT, whose scope is a level below this one.
func (p *pstate) subAnalyze(n nodes.Node) (*Query, error) {
	return p.subAnalyzeUnknowns(n, true)
}

// subAnalyzeUnknowns is parse_sub_analyze with resolve_unknowns: false keeps an output of unknown
// type, for a set operation to resolve.
func (p *pstate) subAnalyzeUnknowns(n nodes.Node, resolveUnknowns bool) (*Query, error) {
	return p.subState(resolveUnknowns).transformStmt(n, false)
}

// subState is the state of a query level inside p.
func (p *pstate) subState(resolveUnknowns bool) *pstate {
	return &pstate{Analyzer: p.Analyzer, ctx: p.ctx, src: p.src, sc: &Scope{Parent: p.sc}, parent: p, nextResNo: 1, resolveUnknowns: resolveUnknowns}
}

// transformStmt is transformStmt (analyze.c:331); top says that the statement is the whole query, not
// one inside it.
func (p *pstate) transformStmt(n nodes.Node, top bool) (*Query, error) {
	switch n := n.(type) {
	case *nodes.InsertStmt:
		return p.transformInsertStmt(n)
	case *nodes.UpdateStmt:
		return p.transformUpdateStmt(n)
	case *nodes.DeleteStmt:
		return p.transformDeleteStmt(n)
	case *nodes.MergeStmt:
		return p.transformMergeStmt(n)
	}
	s, ok := n.(*nodes.SelectStmt)
	if !ok {
		return nil, p.unsupported(-1, "%T", n)
	}
	switch {
	case s.ValuesLists != nil:
		return p.transformValuesClause(s)
	case s.Op != nodes.SETOP_NONE:
		return p.transformSetOperationStmt(s, top)
	}
	return p.transformSelectStmt(s, top)
}

// transformSelectStmt is transformSelectStmt (analyze.c:1396), in the order of the clauses there.
func (p *pstate) transformSelectStmt(s *nodes.SelectStmt, top bool) (*Query, error) {
	q := &Query{CommandType: CmdSelect}
	if err := p.withClause(q, s.WithClause); err != nil {
		return nil, err
	}
	if s.IntoClause != nil {
		if top {
			return nil, p.unsupported(-1, "SELECT ... INTO")
		}
		return nil, p.errAt(pgerr.SyntaxError, s.IntoClause.Rel.Loc.Start, "SELECT ... INTO is not allowed here")
	}
	// The WINDOW clause is where an OVER name looks for its window.
	if s.WindowClause != nil {
		for _, d := range s.WindowClause.Items {
			p.windowDefs = append(p.windowDefs, d.(*nodes.WindowDef))
		}
	}
	if err := p.transformFromClause(s.FromClause); err != nil {
		return nil, err
	}
	var err error
	if q.TargetList, err = p.transformTargetList(s.TargetList); err != nil {
		return nil, err
	}
	for _, te := range q.TargetList {
		p.markTargetListOrigin(te)
	}
	qual, err := p.transformWhereClause(s.WhereClause, ExprKindWhere, "WHERE")
	if err != nil {
		return nil, err
	}
	if q.HavingQual, err = p.transformWhereClause(s.HavingClause, ExprKindHaving, "HAVING"); err != nil {
		return nil, err
	}
	if q.SortClause, err = p.transformSortClause(s.SortClause, &q.TargetList, ExprKindOrderBy, false); err != nil {
		return nil, err
	}
	if s.GroupClause != nil {
		if q.GroupClause, q.GroupingSets, err = p.transformGroupClause(s.GroupClause, &q.TargetList, q.SortClause, ExprKindGroupBy, false); err != nil {
			return nil, err
		}
	}
	q.GroupDistinct = s.GroupDistinct
	if s.DistinctClause != nil {
		if s.DistinctClause.Items[0] == nil {
			q.DistinctClause, err = p.transformDistinctClause(&q.TargetList, q.SortClause, false)
		} else {
			q.DistinctClause, err = p.transformDistinctOnClause(s.DistinctClause.Items, &q.TargetList, q.SortClause)
			q.HasDistinctOn = true
		}
		if err != nil {
			return nil, err
		}
	}
	if q.LimitOffset, err = p.transformLimitClause(s.LimitOffset, ExprKindOffset, "OFFSET", false); err != nil {
		return nil, err
	}
	if q.LimitCount, err = p.transformLimitClause(s.LimitCount, ExprKindLimit, "LIMIT", s.LimitOption == nodes.LIMIT_OPTION_WITH_TIES); err != nil {
		return nil, err
	}
	q.LimitOption = byte(s.LimitOption)
	// The windows are transformed after every window function has been seen.
	if q.WindowClause, err = p.transformWindowDefinitions(p.windowDefs, &q.TargetList); err != nil {
		return nil, err
	}
	if p.resolveUnknowns {
		if err := p.resolveTargetListUnknowns(q.TargetList); err != nil {
			return nil, err
		}
	}
	for _, item := range p.sc.All {
		q.RTable = append(q.RTable, item.RTE)
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist, Quals: qual}
	q.HasAggs, q.HasWindowFuncs, q.HasSubLinks, q.HasTargetSRFs = p.hasAggs, p.hasWindowFuncs, p.hasSubLinks, p.hasTargetSRFs
	if s.LockingClause != nil {
		for _, l := range s.LockingClause.Items {
			if err := p.transformLockingClause(q, l.(*nodes.LockingClause), false); err != nil {
				return nil, err
			}
		}
	}
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	if p.hasAggs || q.GroupClause != nil || q.GroupingSets != nil || q.HavingQual != nil {
		if err := p.parseCheckAggregates(q); err != nil {
			return nil, err
		}
	}
	return q, nil
}

// withClause processes the WITH clause of a statement, which comes before all else, and records its
// items in q.
func (p *pstate) withClause(q *Query, w *nodes.WithClause) error {
	if w == nil {
		return nil
	}
	var err error
	q.HasRecursive = w.Recursive
	if q.CTEList, err = p.transformWithClause(w); err != nil {
		return err
	}
	q.HasModifyingCTE = p.hasModifyingCTE
	return nil
}
