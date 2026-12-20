package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// LockStrength is the name of a RowMarkClause strength as it follows FOR in the command tag of a SELECT with a locking clause.
func LockStrength(strength byte) string { return lockingStrength(strength)[len("FOR "):] }

// lockingStrength is LCS_asString (analyze.c:3384): how the error messages name a locking clause.
func lockingStrength(strength byte) string {
	switch strength {
	case 1:
		return "FOR KEY SHARE"
	case 2:
		return "FOR SHARE"
	case 3:
		return "FOR NO KEY UPDATE"
	case 4:
		return "FOR UPDATE"
	}
	return "FOR some"
}

// checkSelectLocking is CheckSelectLocking (analyze.c:3409): the query features that a locking clause
// does not go with. Grouping sets count as a GROUP BY.
func (p *pstate) checkSelectLocking(q *Query, strength byte) error {
	what := ""
	switch {
	case q.SetOperations != nil:
		what = "UNION/INTERSECT/EXCEPT"
	case len(q.DistinctClause) > 0:
		what = "DISTINCT clause"
	case len(q.GroupClause) > 0 || len(q.GroupingSets) > 0:
		what = "GROUP BY clause"
	case q.HavingQual != nil:
		what = "HAVING clause"
	case q.HasAggs:
		what = "aggregate functions"
	case q.HasWindowFuncs:
		what = "window functions"
	case q.HasTargetSRFs:
		what = "set-returning functions in the target list"
	}
	if what == "" {
		return nil
	}
	return p.errAt(pgerr.FeatureNotSupported, -1, "%s is not allowed with %s", lockingStrength(strength), what)
}

// transformLockingClause is transformLockingClause (analyze.c:3473): the names of a FOR UPDATE/SHARE
// become range table indexes, and RowMarks and HasForUpdate are set. The clause is kept and checked,
// never refused. pushedDown says that it came from the query above.
func (p *pstate) transformLockingClause(q *Query, lc *nodes.LockingClause, pushedDown bool) error {
	strength, wait := byte(lc.Strength), byte(lc.WaitPolicy)
	if err := p.checkSelectLocking(q, strength); err != nil {
		return err
	}
	// The clause that locks every relation, for the subqueries.
	all := &nodes.LockingClause{Strength: lc.Strength, WaitPolicy: lc.WaitPolicy}
	if lc.LockedRels == nil {
		for i, rte := range q.RTable {
			if !rte.InFromCl {
				continue
			}
			switch rte.Kind {
			case RTERelation:
				applyLockingClause(q, i+1, strength, wait, pushedDown)
			case RTESubquery:
				applyLockingClause(q, i+1, strength, wait, pushedDown)
				if err := p.transformLockingClause(rte.Subquery, all, true); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, n := range lc.LockedRels.Items {
		rv := n.(*nodes.RangeVar)
		loc := rv.Loc.Start
		if rv.Catalogname != "" || rv.Schemaname != "" {
			return p.errAt(pgerr.SyntaxError, loc, "%s must specify unqualified relation names", lockingStrength(strength))
		}
		found := false
		for i, rte := range q.RTable {
			if !rte.InFromCl {
				continue
			}
			name := rte.Eref.Name
			if rte.Alias == nil {
				if rte.Kind == RTEJoin {
					if rte.JoinUsingAlias == nil {
						continue
					}
					name = rte.JoinUsingAlias.Name
				} else if rte.Kind == RTESubquery && rte.RelKind != 'v' || rte.Kind == RTEValues {
					continue
				}
			}
			if name != rv.Relname {
				continue
			}
			found = true
			switch rte.Kind {
			case RTERelation:
				applyLockingClause(q, i+1, strength, wait, pushedDown)
			case RTESubquery:
				applyLockingClause(q, i+1, strength, wait, pushedDown)
				if err := p.transformLockingClause(rte.Subquery, all, true); err != nil {
					return err
				}
			case RTEJoin:
				return p.errAt(pgerr.FeatureNotSupported, loc, "%s cannot be applied to a join", lockingStrength(strength))
			case RTEValues:
				return p.errAt(pgerr.FeatureNotSupported, loc, "%s cannot be applied to VALUES", lockingStrength(strength))
			case RTECTE:
				return p.errAt(pgerr.FeatureNotSupported, loc, "%s cannot be applied to a WITH query", lockingStrength(strength))

			case RTEFunction:
				return p.errAt(pgerr.FeatureNotSupported, loc, "%s cannot be applied to a function", lockingStrength(strength))
			}
			break
		}
		if !found {
			return p.errAt(pgerr.UndefinedTable, loc, "relation \"%s\" in %s clause not found in FROM clause", rv.Relname, lockingStrength(strength))
		}
	}
	return nil
}

// applyLockingClause is applyLockingClause (analyze.c:3700): the entry rti gets the row mark, or the
// stronger of the strength and wait policy of the one it has.
func applyLockingClause(q *Query, rti int, strength, wait byte, pushedDown bool) {
	if !pushedDown {
		q.HasForUpdate = true
	}
	for _, rc := range q.RowMarks {
		if rc.RTI == rti {
			rc.Strength = max(rc.Strength, strength)
			rc.WaitPolicy = max(rc.WaitPolicy, wait)
			rc.PushedDown = rc.PushedDown && pushedDown
			return
		}
	}
	q.RowMarks = append(q.RowMarks, &RowMarkClause{RTI: rti, Strength: strength, WaitPolicy: wait, PushedDown: pushedDown})
}
