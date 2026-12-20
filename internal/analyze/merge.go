package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformMergeStmt is transformMergeStmt (parse_merge.c:97). The query has no target list and a join tree of the
// source alone: the join of the target and the source, which transform_MERGE_to_join builds in the planner, is the
// rewriter's. Errors come in the order of PostgreSQL's: WITH, the WHEN clauses as a list, the target, the source, the
// join condition, RETURNING, then the actions one by one. The rewriter's check that no column is assigned twice by an
// UPDATE action comes last, as it does there.
func (p *pstate) transformMergeStmt(s *nodes.MergeStmt) (*Query, error) {
	q := &Query{CommandType: CmdMerge}
	if s.WithClause != nil {
		if s.WithClause.Recursive {
			return nil, p.errAt(pgerr.SyntaxError, -1, "WITH RECURSIVE is not supported for MERGE statement")
		}
		if err := p.withClause(q, s.WithClause); err != nil {
			return nil, err
		}
	}

	// An unconditional clause ends the clauses of its kind of match, so that a later one cannot be reached.
	var terminal [3]bool
	var clauses []*nodes.MergeWhenClause
	for _, n := range s.MergeWhenClauses.Items {
		c := n.(*nodes.MergeWhenClause)
		if terminal[c.Kind] {
			return nil, p.errAt(pgerr.SyntaxError, -1, "unreachable WHEN clause specified after unconditional WHEN clause")
		}
		if c.Condition == nil {
			terminal[c.Kind] = true
		}
		clauses = append(clauses, c)
	}

	// setTargetTable: the target is in the range table, and the namespace gets it after the source.
	target, err := p.addRelation(s.Relation, s.Relation.Inh, false)
	if err != nil {
		return nil, err
	}
	if err := p.checkMergeTargetKind(target, s.Relation); err != nil {
		return nil, err
	}
	q.ResultRelation = target.RTIndex
	q.MergeTargetRelation = target.RTIndex

	if err := p.transformFromClause(&nodes.List{Items: []nodes.Node{s.SourceRelation}}); err != nil {
		return nil, err
	}
	sourceRTI := len(p.sc.All)
	var source *ScopeItem
	for _, item := range p.sc.Items {
		if item.RTIndex == sourceRTI {
			source = item
			break
		}
	}
	// This would be checkNameSpaceConflicts, but the message is more specific.
	if target.Name == source.Name {
		e := p.errAt(pgerr.DuplicateAlias, -1, "name \"%s\" specified more than once", target.Name)
		e.Detail = "The name is used both as MERGE target table and data source."
		return nil, e
	}

	// The condition sees the target and the source.
	p.sc.Items = append(p.sc.Items, target)
	p.target = target
	if q.MergeJoinCondition, err = p.transformWhereClause(s.JoinCondition, ExprKindJoinOn, "JOIN/ON"); err != nil {
		return nil, err
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist}

	if s.ReturningList != nil {
		if err := p.transformReturningClause(q, s.ReturningList, s.ReturningOptions, target, ExprKindMergeReturning); err != nil {
			return nil, err
		}
	}

	for _, c := range clauses {
		a := &MergeAction{CommandType: mergeCommand(c.CommandType), MatchKind: byte(c.Kind)}
		p.setNamespaceForMergeWhen(a.MatchKind, target, source)
		if a.Qual, err = p.transformWhereClause(c.Condition, ExprKindMergeWhen, "WHEN"); err != nil {
			return nil, err
		}
		switch a.CommandType {
		case CmdInsert:
			if a.TargetList, err = p.transformMergeInsert(c, target, s.Relation.Relname); err != nil {
				return nil, err
			}
			a.Override = byte(c.Override)
		case CmdUpdate:
			if a.TargetList, err = p.transformUpdateTargetList(c.TargetList, target, s.Relation.Relname); err != nil {
				return nil, err
			}
		}
		q.MergeActionList = append(q.MergeActionList, a)
	}

	for _, item := range p.sc.All {
		q.RTable = append(q.RTable, item.RTE)
	}
	q.HasSubLinks = p.hasSubLinks
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	for _, a := range q.MergeActionList {
		if a.CommandType == CmdUpdate {
			if err := p.checkAssignedOnce(a.TargetList); err != nil {
				return nil, err
			}
		}
	}
	return q, nil
}

// mergeCommand is the CmdType of the command of a WHEN clause.
func mergeCommand(c nodes.CmdType) CmdType {
	switch c {
	case nodes.CMD_INSERT:
		return CmdInsert
	case nodes.CMD_UPDATE:
		return CmdUpdate
	case nodes.CMD_DELETE:
		return CmdDelete
	}
	return CmdNothing
}

// checkMergeTargetKind is the check of transformMergeStmt that the target is a table or a view, which refuses
// the other kinds of relation with the DETAIL of errdetail_relkind_not_supported, and then the view, which pqlite
// cannot change yet.
func (p *pstate) checkMergeTargetKind(target *ScopeItem, rv *nodes.RangeVar) error {
	var what string
	switch target.RTE.RelKind {
	case 'r', 'p', 'v':
		return p.checkTargetKind(target, rv)
	case 'S':
		what = "sequences"
	case 't':
		what = "TOAST tables"
	case 'm':
		what = "materialized views"
	case 'f':
		what = "foreign tables"
	default:
		what = "relations of this kind"
	}
	e := p.errAt(pgerr.FeatureNotSupported, -1, "cannot execute MERGE on relation \"%s\"", rv.Relname)
	e.Detail = "This operation is not supported for " + what + "."
	return e
}

// setNamespaceForMergeWhen is setNamespaceForMergeWhen (parse_merge.c:59): what an action of the match kind sees. A
// MATCHED action sees both relations, one for rows that match no source row only the target, and one for rows that
// match no target row only the source.
func (p *pstate) setNamespaceForMergeWhen(kind byte, target, source *ScopeItem) {
	set := func(rte *RangeTblEntry, visible bool) {
		for _, item := range p.sc.Items {
			if item.RTE == rte {
				item.RelVisible, item.ColsVisible = visible, visible
				return
			}
		}
	}
	set(target.RTE, kind != MergeNotMatchedTgt)
	set(source.RTE, kind != MergeNotMatchedSrc)
}

// transformMergeInsert is the INSERT case of transformMergeStmt: the target entries of an action that inserts a row,
// from its VALUES list or none for DEFAULT VALUES, much as transformInsertStmt makes those of a single row.
func (p *pstate) transformMergeInsert(c *nodes.MergeWhenClause, target *ScopeItem, relname string) ([]*TargetEntry, error) {
	icols, err := p.checkInsertTargets(c.TargetList, target, relname)
	if err != nil {
		return nil, err
	}
	if c.Values == nil {
		return nil, nil
	}
	exprs, err := p.transformExpressionList(c.Values, ExprKindValuesSingle, true)
	if err != nil {
		return nil, err
	}
	if exprs, err = p.transformInsertRow(exprs, c.TargetList != nil, icols, target); err != nil {
		return nil, err
	}
	var tl []*TargetEntry
	for i, e := range exprs {
		tl = append(tl, &TargetEntry{Expr: e, ResNo: int16(icols[i].attno), ResName: icols[i].name})
	}
	return tl, nil
}
