package rewrite

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/srf"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// limitWithTies is LIMIT_OPTION_WITH_TIES (nodes/parsenodes.h LimitOption).
const limitWithTies = byte(nodes.LIMIT_OPTION_WITH_TIES)

// query is the SQLite text of q, a SELECT, VALUES or set operation (plan WP2.5, Part E). Its
// output columns are c<resno> (rule 3), its relations r<id>_<rtindex>. The tree has the shape that
// transformSelectStmt (analyze.c:1395) and transformSetOperationStmt (analyze.c:1757) build; the
// text follows get_select_query_def (ruleutils.c:5924) and get_from_clause (ruleutils.c:12402) where
// SQLite's grammar allows.
func (e *emitter) query(q *analyze.Query) (string, error) {
	switch {
	case q.CommandType != analyze.CmdSelect:
		return "", pgerr.UnsupportedForm() // only a SELECT is a query of its own
	}
	if len(q.RowMarks) > 0 {
		if err := e.rowMarks(q); err != nil {
			return "", err
		}
	}
	f := &frame{q: q, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()
	with, err := e.withClause(f, q)
	if err != nil {
		return "", err
	}
	var body string
	if q.SetOperations != nil {
		body, err = e.setOperation(q)
	} else {
		body, err = e.selectQuery(q, f)
	}
	return with + body, err
}

// rowMarks handles the locking clauses of q (FOR UPDATE, NO KEY UPDATE, SHARE, KEY SHARE, with OF, NOWAIT and SKIP LOCKED). The
// session that holds the writer has every row locked, so a plan that keeps the writer needs no more than the clause's
// check of the locks that others hold (pqlite_rowlock, in the WHERE of the level of the relation); a SELECT that locks rows
// writes in PostgreSQL too, and is refused in a read-only transaction. A top-level SELECT over tables (plainRowLock) does
// not keep the writer: it returns the rowid of each locked relation after its columns, and the session takes the locks in
// the table of rowlock. A clause on a relation that is not temporary makes the plan's RowLock, named by the first clause
// on a relation, the tag that a read-only transaction refuses (ExecCheckXactReadOnly, execMain.c:820).
func (e *emitter) rowMarks(q *analyze.Query) error {
	for _, rm := range q.RowMarks {
		// CheckValidRowMarkRel (execMain.c:1100): a sequence and a materialized view have no rows to lock.
		rte := q.RTable[rm.RTI-1]
		if rte.Kind != analyze.RTERelation || (rte.RelKind != 'S' && rte.RelKind != 'm') {
			continue
		}
		cl, err := e.r.Cat.Class(e.ctx, rte.RelID)
		if err != nil || cl == nil {
			return err
		}
		what := "sequence"
		if rte.RelKind == 'm' {
			what = "materialized view"
		}
		return pgerr.New(pgerr.WrongObjectType, "cannot lock rows in %s \"%s\"", what, cl.Name)
	}
	plain, err := e.plainRowLock(q)
	if err != nil {
		return err
	}
	if plain {
		e.plainLock = q
	} else {
		e.writes = true
	}
	if q.JoinTree != nil {
		for _, n := range q.JoinTree.FromList {
			if _, err := joinRels(q, n); err != nil {
				return err
			}
		}
	}
	if e.rowLock != "" {
		return nil
	}
	name := "" // the plan's first row mark names the command (CreateCommandTag), whether or not its relation is temporary
	for _, rm := range q.RowMarks {
		rte := q.RTable[rm.RTI-1]
		if rte.Kind != analyze.RTERelation {
			continue
		}
		if name == "" {
			name = "SELECT FOR " + analyze.LockStrength(rm.Strength)
		}
		cl, err := e.r.Cat.Class(e.ctx, rte.RelID)
		if err != nil {
			return err
		}
		if cl != nil && cl.Persistence != 't' {
			e.rowLock = name
			break
		}
	}
	return nil
}

// lockedRel is the physical table of the relation that the row mark rm of q locks, and its name, when it has rows that
// others can lock: ok is false for a relation that is not a table, a temporary one and a catalog table.
func (e *emitter) lockedRel(q *analyze.Query, rm *analyze.RowMarkClause) (phys, name string, ok bool, err error) {
	rte := q.RTable[rm.RTI-1]
	if rte.Kind != analyze.RTERelation {
		return "", "", false, nil
	}
	cl, err := e.r.Cat.Class(e.ctx, rte.RelID)
	if err != nil || cl == nil || cl.Persistence == 't' || cl.OID < firstUserOID {
		return "", "", false, err
	}
	return catalog.PhysTable(cl), cl.Name, true, nil
}

// plainRowLock says that the row marks of q, which rowMarks is handling, can return rowids: q is the whole statement,
// a SELECT that needs the writer for nothing else, with marks on tables only, at least one of them lockable.
func (e *emitter) plainRowLock(q *analyze.Query) (bool, error) {
	if !e.r.RowLocks || q != e.top || len(e.frames) != 0 || q.HasModifyingCTE || q.HasTargetSRFs || q.LimitOption == limitWithTies {
		return false, nil
	}
	lockable := false
	for _, rm := range q.RowMarks {
		if q.RTable[rm.RTI-1].Kind != analyze.RTERelation {
			return false, nil
		}
		_, _, ok, err := e.lockedRel(q, rm)
		if err != nil {
			return false, err
		}
		lockable = lockable || ok
	}
	return lockable, nil
}

// lockSQL is what the locking clauses of q add to its SELECT, whose FROM items have the aliases of frame f: the rowids of
// the relations that the plan returns after its columns (hidden) and the calls of pqlite_rowlock that go in the WHERE
// (conds). SKIP LOCKED is in the query, so that LIMIT counts the rows that are left; the other policies wait in the
// session for the rows that are returned, and a query that is not plain asks for each row that its level reads.
func (e *emitter) lockSQL(q *analyze.Query, f *frame) (hidden, conds []string, err error) {
	for _, rm := range q.RowMarks {
		phys, name, ok, err := e.lockedRel(q, rm)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		rowid := "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(rm.RTI) + ".rowid"
		if q == e.plainLock {
			hidden = append(hidden, rowid+" AS h"+strconv.Itoa(len(hidden)+1))
			e.lockRefs = append(e.lockRefs, RowLockRef{Phys: phys, Rel: name, Strength: rm.Strength, Wait: rm.WaitPolicy})
			if rm.WaitPolicy != 1 {
				continue
			}
		}
		conds = append(conds, "pqlite_rowlock('"+phys+"', "+rowid+", "+strconv.Itoa(int(rm.Strength))+", "+strconv.Itoa(int(rm.WaitPolicy))+")")
	}
	return hidden, conds, nil
}

// joinRels returns the relations under n and applies the check of make_outerjoininfo (initsplan.c:1773): a relation on
// the nullable side of an outer join cannot have a row mark, because the join makes a row without it. The planner finds
// this before the executor refuses a locking clause in a read-only transaction.
func joinRels(q *analyze.Query, n analyze.JoinNode) ([]int, error) {
	switch n := n.(type) {
	case *analyze.RangeTblRef:
		return []int{n.RTIndex}, nil
	case *analyze.JoinExpr:
		l, err := joinRels(q, n.Larg)
		if err != nil {
			return nil, err
		}
		r, err := joinRels(q, n.Rarg)
		if err != nil {
			return nil, err
		}
		var nullable []int
		switch n.JoinType {
		case analyze.JoinLeft:
			nullable = r
		case analyze.JoinRight:
			nullable = l
		case analyze.JoinFull:
			nullable = append(append(nullable, l...), r...)
		}
		for _, rm := range q.RowMarks {
			if slices.Contains(nullable, rm.RTI) {
				return nil, pgerr.New(pgerr.FeatureNotSupported, "%s cannot be applied to the nullable side of an outer join", "FOR "+analyze.LockStrength(rm.Strength))
			}
		}
		return append(l, r...), nil
	}
	return nil, nil
}

// limits is the LIMIT and OFFSET of a query, as ExecLimit reads them (recompute_limits,
// nodeLimit.c:353): a NULL count is no count, a NULL offset is 0.
type limits struct {
	hasCount bool  // LIMIT is written, possibly NULL
	count    int64 // -1 for no count
	offset   int64

	// dynamic is set when LIMIT or OFFSET is not a constant (D10). Their values are then known only
	// when the statement runs: offsetSQL and countSQL are the SQLite expressions of the two, NULL for
	// one that is not written, and a constant one is among them too, because the helper reports the
	// errors of both values in PostgreSQL's order. count and offset are not set.
	dynamic             bool
	hasOffset           bool
	offsetSQL, countSQL string
	// fromItem is set for the query of a FROM item: text then writes OFFSET 0 after a LIMIT that has no OFFSET, so that
	// SQLite does not merge the query into an outer query that only sorts, which makes the LIMIT take the rows
	// after the sort (SQLite 3.53: SELECT y FROM (SELECT x AS y FROM t LIMIT 2) ORDER BY y).
	fromItem bool
}

// call is the helper that gives what (pgfunc.LimitCount, LimitOffset or LimitTiesBound) of a dynamic
// LIMIT and OFFSET. Both values are in every call, so each call gives the errors of both.
func (l limits) call(what int) string {
	return call('v', pgfunc.HelperLimit, strconv.Itoa(what), l.offsetSQL, l.countSQL)
}

// text is the LIMIT and OFFSET clauses; SQLite wants a LIMIT before an OFFSET, so an OFFSET alone
// gets LIMIT -1.
func (l limits) text() string {
	if l.dynamic {
		s := " LIMIT " + l.call(pgfunc.LimitCount)
		if l.hasOffset {
			s += " OFFSET " + l.call(pgfunc.LimitOffset)
		} else if l.fromItem {
			s += " OFFSET 0"
		}
		return s
	}
	if !l.hasCount && l.offset == 0 {
		return ""
	}
	s := " LIMIT " + strconv.FormatInt(l.count, 10)
	if l.offset > 0 {
		s += " OFFSET " + strconv.FormatInt(l.offset, 10)
	} else if l.fromItem {
		s += " OFFSET 0"
	}
	return s
}

// limitValue is the value of a LIMIT or OFFSET expression that is a constant. null is true for NULL.
func limitValue(x analyze.Expr) (v int64, null bool, err error) {
	c := x.(*analyze.Const) // queryLimits calls this for constants only
	if c.IsNull || c.Val == nil {
		return 0, true, nil
	}
	v, ok := c.Val.(int64)
	if !ok {
		return 0, false, unsupported("a LIMIT or OFFSET that is not a constant")
	}
	return v, false, nil
}

// queryLimits reads the OFFSET and then the LIMIT, the order of recompute_limits (nodeLimit.c:353),
// and gives the errors of nodeLimit.c:373 and :399. PostgreSQL raises them when the Limit node first
// runs, so a sub-select that is never run (SELECT (SELECT 1 LIMIT -1) FROM pg_am WHERE amname = 'zzz'
// returns no row) gives none there; the rewriter gives them at plan time. This is a known deviation.
// When LIMIT or OFFSET is not a constant, nothing is known until the statement runs: see dynamicLimits.
func (e *emitter) queryLimits(q *analyze.Query) (l limits, err error) {
	defer func() { l.fromItem = e.fromItems[q] }()
	for _, x := range []analyze.Expr{q.LimitOffset, q.LimitCount} {
		if _, ok := x.(*analyze.Const); x != nil && !ok {
			return e.dynamicLimits(q)
		}
	}
	l = limits{count: -1}
	if q.LimitOffset != nil {
		v, null, err := limitValue(q.LimitOffset)
		if err != nil {
			return l, err
		}
		if !null {
			if v < 0 {
				return l, pgerr.New(pgerr.InvalidRowCountInResultOffsetClause, "OFFSET must not be negative")
			}
			l.offset = v
		}
	}
	if q.LimitCount != nil {
		l.hasCount = true
		v, null, err := limitValue(q.LimitCount)
		if err != nil {
			return l, err
		}
		if !null {
			if v < 0 {
				return l, pgerr.New(pgerr.InvalidRowCountInLimitClause, "LIMIT must not be negative")
			}
			l.count = v
		}
	}
	return l, nil
}

// dynamicLimits emits the OFFSET and the LIMIT for helper -46 (D10), which reads both values when
// the statement runs. SQLite resolves LIMIT and OFFSET without the columns of an outer query, so an
// expression that uses one is 0A000. A volatile expression is 0A000 unless it is the count of a query
// without OFFSET or WITH TIES, where it is in the SQL once; otherwise each value is in it more than once.
func (e *emitter) dynamicLimits(q *analyze.Query) (limits, error) {
	l := limits{dynamic: true, hasCount: q.LimitCount != nil, hasOffset: q.LimitOffset != nil}
	for i, x := range []analyze.Expr{q.LimitOffset, q.LimitCount} {
		s := "NULL"
		if x != nil {
			if exprOutsideRefs(x, 0) {
				return l, unsupported("a LIMIT or OFFSET that uses a column of an outer query")
			}
			if isVolatile(x) && (q.LimitOffset != nil || q.LimitOption == limitWithTies) {
				return l, unsupported("a volatile LIMIT or OFFSET")
			}
			var err error
			if s, err = e.expr(x); err != nil {
				return l, err
			}
		}
		if i == 0 {
			l.offsetSQL = s
		} else {
			l.countSQL = s
		}
	}
	return l, nil
}

// withTies says that the query returns the rows that tie with the last one. A count of 0 returns
// no row (ExecLimit, nodeLimit.c:84) and a NULL count no limit, so both are plain limits (R14); the
// helper's bound gives them when the count is not a constant.
func (l limits) withTies(q *analyze.Query) bool {
	if l.dynamic {
		return q.LimitOption == limitWithTies && l.hasCount
	}
	return q.LimitOption == limitWithTies && l.hasCount && l.count > 0
}

// tle returns the target entry that sort or group reference ref names (get_sortgroupref_tle,
// tlist.c:354).
func tle(list []*analyze.TargetEntry, ref int) (*analyze.TargetEntry, error) {
	for _, te := range list {
		if te.SortGroupRef == ref && ref != 0 {
			return te, nil
		}
	}
	return nil, pgerr.New(pgerr.InternalError, "ORDER/GROUP BY expression not found in targetlist")
}

// collation is how SQLite must compare values of type typ in DISTINCT and the arms of a set
// operation: bpchar ignores trailing blanks (R22). A type that SQLite cannot order as PostgreSQL
// does is 0A000; a Key type is compared through cmpText, which never asks here.
func (e *emitter) collation(typ uint32) (string, error) {
	t, ok, err := e.r.Cat.ValueCodec(e.ctx, typ)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", e.checkType(typ)
	}
	switch t.Compare() {
	case pgtypes.Native:
		return "", nil
	case pgtypes.NativeRTrim:
		return " COLLATE RTRIM", nil
	}
	name, err := e.typeName(typ)
	if err != nil {
		return "", err
	}
	return "", unsupported("ordering and grouping by type " + name)
}

// cmpText is the text that SQLite compares for the expression x of type typ in ORDER BY, GROUP BY,
// DISTINCT ON and count(DISTINCT): x, x with the collation of its type, or its sort key (KeySQL).
func (e *emitter) cmpText(typ uint32, x string) (string, error) {
	k, ok, err := e.keySQL(typ, x)
	if err != nil || ok {
		return k, err
	}
	coll, err := e.collation(typ)
	return x + coll, err
}

// orderTerm is one ORDER BY item: always an explicit NULLS FIRST or NULLS LAST, because SQLite's
// default is the reverse of PostgreSQL's for DESC (rule 4).
func (e *emitter) orderTerm(text string, typ uint32, sc *analyze.SortGroupClause) (string, error) {
	s, err := e.cmpText(typ, text)
	if err != nil {
		return "", err
	}
	if sc.ReverseSort {
		s += " DESC"
	}
	if sc.NullsFirst {
		return s + " NULLS FIRST", nil
	}
	return s + " NULLS LAST", nil
}

// groupExpr is the grouping expression that x names when it is a Var of the grouping entry of q, else x.
func groupExpr(q *analyze.Query, x analyze.Expr) analyze.Expr {
	if v, ok := stripRelabel(x).(*analyze.Var); ok && v.LevelsUp == 0 && v.RT >= 1 && v.RT <= len(q.RTable) {
		rte := q.RTable[v.RT-1]
		if rte.Kind == analyze.RTEGroup && v.Att >= 1 && int(v.Att) <= len(rte.GroupExprs) && rte.GroupExprs[v.Att-1] != nil {
			return rte.GroupExprs[v.Att-1]
		}
	}
	return x
}

func colName(resno int16) string { return "c" + strconv.Itoa(int(resno)) }

// isConst says that x, an expression of the query that the emitter is in, is a constant once its
// Vars on the grouping entry are replaced by the grouping expressions (flatten_group_exprs,
// var.c:1073), as variable does.
func (e *emitter) isConst(x analyze.Expr) bool {
	f := e.frames[len(e.frames)-1]
	for {
		x = stripRelabel(x)
		v, ok := x.(*analyze.Var)
		if !ok || v.LevelsUp != 0 || v.RT < 1 || v.RT > len(f.q.RTable) {
			break
		}
		rte := f.q.RTable[v.RT-1]
		if rte.Kind == analyze.RTESubquery {
			// A column of an inlined LATERAL sub-select is written as its target expression (inlineVar).
			if m, err := e.lateralMode(f, v.RT); err != nil || m != lateralInline {
				break
			}
			for _, te := range rte.Subquery.TargetList {
				if int(te.ResNo) == int(v.Att) {
					_, ok := stripRelabel(te.Expr).(*analyze.Const)
					return ok
				}
			}
			break
		}
		if rte.Kind != analyze.RTEGroup || v.Att < 1 || int(v.Att) > len(rte.GroupExprs) || rte.GroupExprs[v.Att-1] == nil {
			break
		}
		x = rte.GroupExprs[v.Att-1]
	}
	_, ok := x.(*analyze.Const)
	return ok
}

// selectQuery is a SELECT of one query level. Three things need a second SELECT around the first,
// whose columns are then c<resno> of every target entry, junk ones included: HAVING or aggregates
// without GROUP BY (R1, the junk count(*) cj makes SQLite see one group even when HAVING is the only
// aggregate), DISTINCT ON and WITH TIES (R14, a window function numbers the rows). The outer SELECT
// has the rows' filter, the ORDER BY over the c columns, and LIMIT and OFFSET.
func (e *emitter) selectQuery(q *analyze.Query, f *frame) (string, error) {
	lim, err := e.queryLimits(q)
	if err != nil {
		return "", err
	}
	ties := lim.withTies(q)
	distinct := len(q.DistinctClause) > 0 && !q.HasDistinctOn
	switch {
	case ties && q.HasDistinctOn:
		return "", unsupported("DISTINCT ON with WITH TIES")
	case ties && distinct:
		// rank() numbers the rows before the duplicates go, so the ties would be counted wrongly.
		return "", unsupported("DISTINCT with WITH TIES")
	}
	// A query with grouping sets is the union of its sets (groupingSets), which the outer SELECT then sorts and limits.
	gsets := len(q.GroupingSets) > 0
	junkCount := !gsets && len(q.GroupClause) == 0 && (q.HavingQual != nil || q.HasAggs)
	wrapped := gsets || junkCount || q.HasDistinctOn || ties || q.HasWindowFuncs
	// A Key column cannot go to SQLite's DISTINCT, which keeps any one of the equal keys: such a
	// query is grouped by the keys instead (distinctKeyed).
	keyedDistinct := false
	if distinct {
		for _, te := range q.TargetList {
			_, keyed, err := e.keySQL(analyze.ExprType(te.Expr), "")
			if err != nil {
				return "", err
			}
			if keyed && !te.ResJunk {
				keyedDistinct = true
			}
		}
	}
	distinctNative := distinct && !keyedDistinct

	srfs, err := targetSRFs(q)
	if err != nil {
		return "", err
	}
	if len(srfs) > 0 && q.HasWindowFuncs {
		// pqlite joins the table functions before the window, PostgreSQL projects them after it.
		return "", unsupported("window functions with set-returning functions in the select list")
	}
	if gsets && q.HasWindowFuncs {
		return "", unsupported("window functions with GROUPING SETS")
	}
	srfName := "s" + strconv.Itoa(f.id)
	if len(srfs) > 0 && e.srfSlots == nil {
		e.srfSlots = map[*analyze.FuncExpr]string{}
	}
	for i, c := range srfs {
		e.srfSlots[c] = srfName + ".c" + strconv.Itoa(i+1)
	}

	// A window function inside a key cannot be written again in the numbering window of the same SELECT, so
	// the numbering goes one level out, over the columns of the target entries. So does that of a query
	// with grouping sets, whose union is the sub-select.
	numberOut := wrapped && (gsets && (q.HasDistinctOn || ties) || keyHasWindow(q, ties))
	var inner strings.Builder
	if gsets {
		g, err := e.groupingSets(q, f)
		if err != nil {
			return "", err
		}
		inner.WriteString(g)
	} else {
		inner.WriteString("SELECT ")
		if distinctNative && !wrapped {
			inner.WriteString("DISTINCT ")
		}
		var list []string
		for _, te := range q.TargetList {
			if te.ResJunk && !wrapped {
				continue
			}
			var s string
			var row bool
			v, isVar := wholeRowVar(te.Expr)
			var err error
			if isVar && q == e.top && !te.ResJunk {
				row, err = e.isRowType(v.Type) // a result column that is a record (columns)
			}
			if err == nil && row {
				s, err = e.wholeRow(v)
			} else if err == nil {
				s, err = e.expr(te.Expr)
			}
			if err != nil {
				return "", err
			}
			if distinctNative && !wrapped {
				coll, err := e.collation(analyze.ExprType(te.Expr))
				if err != nil {
					return "", err
				}
				s += coll
			}
			list = append(list, s+" AS "+colName(te.ResNo))
		}
		if junkCount {
			list = append(list, "count(*) AS cj")
		}
		if wrapped && !numberOut {
			w, err := e.windows(q, ties, false)
			if err != nil {
				return "", err
			}
			list = append(list, w...)
		}
		if len(list) == 0 {
			// An empty target list: PostgreSQL's rows have no columns, which SQLite cannot select.
			list = []string{"NULL"}
		}
		hidden, lockConds, err := e.lockSQL(q, f)
		if err != nil {
			return "", err
		}
		inner.WriteString(strings.Join(append(list, hidden...), ", "))

		from, where, err := e.fromWhere(q, f)
		if err != nil {
			return "", err
		}
		if len(lockConds) > 0 {
			// The clause's own test goes after the others: only the rows that they keep are locked.
			if where != "" {
				where = "(" + where + ") AND "
			}
			where += strings.Join(lockConds, " AND ")
		}
		if len(srfs) > 0 {
			t, err := e.srfTable(srfs, " AS "+srfName)
			if err != nil {
				return "", err
			}
			if from != "" {
				t = " CROSS JOIN " + t
			}
			from += t
		}
		if from != "" {
			inner.WriteString(" FROM " + from)
		}
		if where != "" {
			inner.WriteString(" WHERE " + where)
		}
		// A GROUP BY key is the target entry's expression written a second time, so a volatile key runs
		// twice per row where PostgreSQL runs it once (the same as DISTINCT ON, which windows() refuses).
		// A constant key is left out: SQLite reads an integer as a column ordinal, and a constant makes
		// no groups anyway.
		var groups []string
		for _, sc := range q.GroupClause {
			te, err := tle(q.TargetList, sc.TLESortGroupRef)
			if err != nil {
				return "", err
			}
			if e.isConst(te.Expr) {
				continue
			}
			if isVolatile(groupExpr(q, te.Expr)) {
				return "", unsupported("GROUP BY a volatile expression")
			}
			e.plainGroup = true
			g, err := e.expr(te.Expr)
			e.plainGroup = false
			if err != nil {
				return "", err
			}
			if g, err = e.cmpText(analyze.ExprType(te.Expr), g); err != nil {
				return "", err
			}
			groups = append(groups, g)
		}
		if len(groups) == 0 && len(q.GroupClause) > 0 {
			// Only constant keys: one group when there are rows, none when there are none.
			groups = []string{"NULL"}
		}
		if len(groups) > 0 {
			inner.WriteString(" GROUP BY " + strings.Join(groups, ", "))
		}
		if q.HavingQual != nil {
			h, err := e.expr(q.HavingQual)
			if err != nil {
				return "", err
			}
			inner.WriteString(" HAVING " + h)
		}
	}

	var b strings.Builder
	if keyedDistinct {
		d, cols, err := e.distinctKeyed(q, inner.String())
		if err != nil {
			return "", err
		}
		b.WriteString("SELECT " + cols + " FROM (" + d + ")")
	} else if !wrapped {
		b.WriteString(inner.String())
	} else {
		var cols []string
		for _, te := range q.TargetList {
			if te.ResJunk {
				continue
			}
			c := colName(te.ResNo)
			if distinctNative {
				coll, err := e.collation(analyze.ExprType(te.Expr))
				if err != nil {
					return "", err
				}
				c += coll + " AS " + c
			}
			cols = append(cols, c)
		}
		if len(cols) == 0 {
			cols = []string{"NULL"}
		}
		b.WriteString("SELECT ")
		if distinctNative {
			b.WriteString("DISTINCT ")
		}
		from := inner.String()
		if numberOut {
			w, err := e.windows(q, ties, true)
			if err != nil {
				return "", err
			}
			from = "SELECT *, " + strings.Join(w, ", ") + " FROM (" + from + ")"
		}
		b.WriteString(strings.Join(cols, ", ") + " FROM (" + from + ")")
		switch {
		case q.HasDistinctOn:
			b.WriteString(" WHERE rn = 1")
		case ties && lim.dynamic:
			b.WriteString(" WHERE rk <= " + lim.call(pgfunc.LimitTiesBound) + " AND rn > " + lim.call(pgfunc.LimitOffset))
		case ties:
			b.WriteString(" WHERE rk <= " + strconv.FormatInt(satAdd(lim.offset, lim.count), 10) + " AND rn > " + strconv.FormatInt(lim.offset, 10))
		}
	}

	var order []string
	for _, sc := range q.SortClause {
		te, err := tle(q.TargetList, sc.TLESortGroupRef)
		if err != nil {
			return "", err
		}
		constKey := e.isConst(te.Expr)
		if gsets {
			// A grouped constant is NULL in the rows of a set that does not group by it.
			_, constKey = stripRelabel(te.Expr).(*analyze.Const)
		}
		if constKey {
			// SQLite reads an integer sort key as a column ordinal; a constant sorts nothing.
			continue
		}
		// A key is a function of the column, and SQLite resolves a name inside a function against the
		// FROM items before the output aliases, so an unwrapped query writes the expression again.
		typ := analyze.ExprType(te.Expr)
		_, keyed, err := e.keySQL(typ, "")
		if err != nil {
			return "", err
		}
		var s string
		if (te.ResJunk || keyed) && !wrapped && !keyedDistinct {
			if keyed && !te.ResJunk && isVolatile(te.Expr) {
				name, err := e.typeName(typ)
				if err != nil {
					return "", err
				}
				return "", unsupported("ORDER BY a volatile expression of type " + name)
			}
			// A bare group column is a key of its group, so it needs no first-value wrapper.
			_, bare := stripRelabel(te.Expr).(*analyze.Var)
			e.plainGroup = keyed && bare
			s, err = e.expr(te.Expr)
			e.plainGroup = false
			if err != nil {
				return "", err
			}
		} else {
			s = colName(te.ResNo)
		}
		if s, err = e.orderTerm(s, typ, sc); err != nil {
			return "", err
		}
		order = append(order, s)
	}
	if len(order) > 0 {
		b.WriteString(" ORDER BY " + strings.Join(order, ", "))
	}
	switch {
	case !ties:
		b.WriteString(lim.text())
	case lim.dynamic:
		// The filter calls the helper only for a row; this LIMIT runs it once before the first, so that
		// the errors of the count and the offset come when no row does (recompute_limits). It is -1.
		b.WriteString(" LIMIT -1 + 0 * " + lim.call(pgfunc.LimitOffset))
	}
	return b.String(), nil
}

// distinctKeyed is SELECT DISTINCT over a query with a Key column: the rows of from, whose columns
// are c<resno>, grouped by every column (a Key column by its sort key), each group printing the
// first row's value (for a column that is compared by more than its text) as PostgreSQL's hashed
// DISTINCT does. cols are the columns to select from it.
func (e *emitter) distinctKeyed(q *analyze.Query, from string) (sql, cols string, err error) {
	var sel, groups, names []string
	for _, te := range q.TargetList {
		if te.ResJunk {
			continue
		}
		c := colName(te.ResNo)
		typ := analyze.ExprType(te.Expr)
		// SQLite flattens the plain inner query, so a volatile column would run once for the group
		// key and again for the value that is printed.
		if isVolatile(te.Expr) {
			name, err := e.typeName(typ)
			if err != nil {
				return "", "", err
			}
			return "", "", unsupported("DISTINCT over a volatile expression of type " + name)
		}
		g, err := e.cmpText(typ, c)
		if err != nil {
			return "", "", err
		}
		groups = append(groups, g)
		names = append(names, c)
		// A column whose comparison text differs from the column (a key, bpchar) prints the first row.
		if g != c {
			c = "pga(" + strconv.Itoa(pgfunc.HelperFirst) + ", " + c + ") AS " + c
		}
		sel = append(sel, c)
	}
	return "SELECT " + strings.Join(sel, ", ") + " FROM (" + from + ") GROUP BY " + strings.Join(groups, ", "), strings.Join(names, ", "), nil
}

// satAdd is a+b, held at the largest int64.
func satAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// windows are the numbering columns of a DISTINCT ON or WITH TIES query. DISTINCT ON keeps the
// first row of each group of the DISTINCT ON expressions in ORDER BY order, which is row_number()
// over that partition and order equal to 1 (ExecUnique after the sort, nodeUnique.c:46). WITH TIES
// returns the rows from OFFSET up to the last row of the count plus the rows that tie with it, which
// is rank() <= offset + count and row_number() > offset (ExecLimit, nodeLimit.c:110-190). The
// expressions come again inside the window, so a volatile one is 0A000. With byColumn the windows are over
// the columns c<resno> of a sub-select that holds every target entry, where a window function in a key has
// been computed already.
func (e *emitter) windows(q *analyze.Query, ties, byColumn bool) ([]string, error) {
	if !q.HasDistinctOn && !ties {
		return nil, nil
	}
	what := "DISTINCT ON"
	if ties {
		what = "WITH TIES"
	}
	key := func(sc *analyze.SortGroupClause) (string, uint32, error) {
		te, err := tle(q.TargetList, sc.TLESortGroupRef)
		if err != nil {
			return "", 0, err
		}
		if isVolatile(te.Expr) {
			return "", 0, unsupported(what + " with a volatile sort key")
		}
		if byColumn {
			return colName(te.ResNo), analyze.ExprType(te.Expr), nil
		}
		s, err := e.expr(te.Expr)
		return s, analyze.ExprType(te.Expr), err
	}
	var order []string
	for _, sc := range q.SortClause {
		s, typ, err := key(sc)
		if err != nil {
			return nil, err
		}
		if s, err = e.orderTerm(s, typ, sc); err != nil {
			return nil, err
		}
		order = append(order, s)
	}
	over := ""
	if len(order) > 0 {
		over = "ORDER BY " + strings.Join(order, ", ")
	}
	if ties {
		return []string{"rank() OVER (" + over + ") AS rk", "row_number() OVER (" + over + ") AS rn"}, nil
	}
	var part []string
	for _, sc := range q.DistinctClause {
		s, typ, err := key(sc)
		if err != nil {
			return nil, err
		}
		if s, err = e.cmpText(typ, s); err != nil {
			return nil, err
		}
		part = append(part, s)
	}
	if over != "" {
		over = " " + over
	}
	return []string{"row_number() OVER (PARTITION BY " + strings.Join(part, ", ") + over + ") AS rn"}, nil
}

// keyHasWindow says that a key of the numbering windows of windows (the ORDER BY keys, and the DISTINCT ON ones)
// holds a window function.
func keyHasWindow(q *analyze.Query, ties bool) bool {
	if !q.HasDistinctOn && !ties {
		return false
	}
	clauses := [][]*analyze.SortGroupClause{q.SortClause}
	if q.HasDistinctOn {
		clauses = append(clauses, q.DistinctClause)
	}
	found := false
	for _, cl := range clauses {
		for _, sc := range cl {
			te, err := tle(q.TargetList, sc.TLESortGroupRef)
			if err != nil {
				continue
			}
			analyze.Walk(te.Expr, func(n analyze.Expr) bool {
				_, ok := n.(*analyze.WindowFunc)
				found = found || ok
				return !found
			})
		}
	}
	return found
}

// fromWhere are the FROM items and the WHERE condition of q, as get_from_clause (ruleutils.c:12402)
// writes them, with the cross join of SQLite for its commas. A LATERAL sub-select that is replaced
// by its expressions leaves its join condition to the WHERE.
func (e *emitter) fromWhere(q *analyze.Query, f *frame) (from, where string, err error) {
	var conds []string
	var items []string
	var joins []bool
	var comma []analyze.JoinNode
	for _, item := range q.JoinTree.FromList {
		s, join, err := e.fromItem(f, item, true, &conds)
		if err != nil {
			return "", "", err
		}
		if s == "" {
			continue
		}
		items = append(items, s)
		joins = append(joins, join)
		comma = append(comma, item)
	}
	if len(items) > 1 {
		for i, s := range items {
			if !joins[i] {
				continue
			}
			// SQLite reads a parenthesised join as a sub-select, which a table function in it cannot pass the items
			// before it to. A x (B left join C) is (A x B) left join C, so the parentheses go when a row set needs them:
			// the item's join must then have no RIGHT or FULL join on its left spine.
			if e.rowSetOutside(f, comma[i]) {
				if !leftSpineKeeps(comma[i]) {
					return "", "", unsupported(parenthesisedRowSet)
				}
				continue
			}
			if err := e.groupWidth(f, comma[i]); err != nil {
				return "", "", err
			}
			items[i] = "(" + s + ")"
		}
	}
	if q.JoinTree.Quals != nil {
		w, err := e.expr(q.JoinTree.Quals)
		if err != nil {
			return "", "", err
		}
		conds = append(conds, w)
	}
	if q.CommandType == analyze.CmdUpdate || q.CommandType == analyze.CmdDelete {
		root, err := e.treeRoot(q.RTable[q.ResultRelation-1].RelID)
		if err != nil {
			return "", "", err
		}
		if keys, ok := e.rowids[root]; ok {
			conds = append(conds, "r"+strconv.Itoa(f.id)+"_"+strconv.Itoa(q.ResultRelation)+".rowid IN (SELECT rid FROM "+keys+")")
		}
	}
	return strings.Join(items, " CROSS JOIN "), strings.Join(conds, " AND "), nil
}

// fromItem is one FROM item of the query of frame f (get_from_clause_item, ruleutils.c:12496); "" for a LATERAL sub-select that is inlined.
// innerOnly says that only inner joins lie between the item and the FROM list, so that the join
// condition of an inlined LATERAL item can move to the WHERE (lateralMode lets only such an item be inlined). join says
// that the text is a join of two items, which needs parentheses where it is an operand; a single item
// must not get them, because SQLite then reads its alias as the alias of the parentheses.
func (e *emitter) fromItem(f *frame, n analyze.JoinNode, innerOnly bool, conds *[]string) (text string, join bool, err error) {
	switch n := n.(type) {
	case *analyze.RangeTblRef:
		s, err := e.rangeTblRef(f, n)
		if s == "" && err == nil && !innerOnly {
			// lateralMode inlines only under inner joins, so this does not happen; the condition would leave the outer join's ON.
			return "", false, unsupported("LATERAL")
		}
		return s, false, err
	case *analyze.JoinExpr:
		inner := innerOnly && n.JoinType == analyze.JoinInner
		l, lj, err := e.fromItem(f, n.Larg, inner, conds)
		if err != nil {
			return "", false, err
		}
		r, rj, err := e.fromItem(f, n.Rarg, inner, conds)
		if err != nil {
			return "", false, err
		}
		var on string
		if n.Quals != nil {
			if on, err = e.expr(n.Quals); err != nil {
				return "", false, err
			}
		}
		if l == "" || r == "" {
			// A side was inlined, which only an inner join allows: the condition filters the other.
			if on != "" {
				*conds = append(*conds, on)
			}
			return l + r, lj || rj, nil
		}
		if rj {
			if e.rowSetOutside(f, n.Rarg) {
				return "", false, unsupported(parenthesisedRowSet)
			}
			if err := e.groupWidth(f, n.Rarg); err != nil {
				return "", false, err
			}
			r = "(" + r + ")"
		}
		var kind string
		switch n.JoinType {
		case analyze.JoinInner:
			kind = " JOIN "
			if n.Quals == nil {
				kind = " CROSS JOIN "
			}
		case analyze.JoinLeft:
			kind = " LEFT JOIN "
		case analyze.JoinRight:
			kind = " RIGHT JOIN "
		case analyze.JoinFull:
			kind = " FULL JOIN "
		default:
			return "", false, pgerr.New(pgerr.InternalError, "join of type %d", n.JoinType)
		}
		s := l + kind + r
		if on != "" {
			s += " ON " + on
		}
		return s, true, nil
	}
	return "", false, pgerr.New(pgerr.InternalError, "FROM item of type %T", n)
}

// rangeTblRef is a table, sub-select or VALUES list of the FROM clause with its alias r<id>_<rtindex>.
func (e *emitter) rangeTblRef(f *frame, ref *analyze.RangeTblRef) (string, error) {
	if ref.RTIndex < 1 || ref.RTIndex > len(f.q.RTable) {
		return "", pgerr.New(pgerr.InternalError, "range table index %d of %d", ref.RTIndex, len(f.q.RTable))
	}
	rte := f.q.RTable[ref.RTIndex-1]
	alias := " AS r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(ref.RTIndex)
	mode, err := e.lateralMode(f, ref.RTIndex)
	if err != nil {
		return "", err
	}
	switch mode {
	case lateralInline:
		return "", nil
	case lateralRows:
		return e.rowSet(f, ref.RTIndex, alias)
	}
	switch rte.Kind {
	case analyze.RTERelation:
		if rte.RelKind != 'r' && rte.RelKind != 'S' && rte.RelKind != 'p' {
			return "", unsupported("a relation that is not a table")
		}
		cl, err := e.r.Cat.Class(e.ctx, rte.RelID)
		if err != nil {
			return "", err
		}
		if cl == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", rte.RelID)
		}
		if cl.Kind == 'p' && !rte.Inh {
			// ONLY a partitioned table: the table has no rows of its own, its partitions have them all.
			return "(SELECT rowid, * FROM " + catalog.PhysTable(cl) + " WHERE 0)" + alias, nil
		}
		read := f.q.CommandType == analyze.CmdSelect || f.q.ResultRelation != ref.RTIndex
		if snap, ok := e.snap[rte.RelID]; ok && read {
			return snap + alias, nil
		}
		// The target of a MERGE is read through the join of its worklist, and the worklist keeps the row ids of the table.
		mergeTarget := f.q.CommandType == analyze.CmdMerge && ref.RTIndex == f.q.MergeTargetRelation
		if cl.IsPartition && (read || mergeTarget) {
			// A partition is the rows of the table of its tree that its bound takes, as the statement found them if a
			// part of a WITH statement changes the tree. The target of an UPDATE or DELETE has them in the condition
			// that partitionTarget adds.
			tbl := catalog.PhysTable(cl)
			if snap, ok := e.snap[cl.TreeRoot()]; ok && !mergeTarget {
				tbl = snap
			}
			qual, err := analyze.PartitionQual(e.ctx, e.r.Cat, cl)
			if err != nil {
				return "", err
			}
			if qual == nil {
				return tbl + alias, nil
			}
			cond, err := RelExprSQL(e.ctx, e.r.Cat, cl, qual)
			if err != nil {
				return "", err
			}
			return "(SELECT rowid, * FROM " + tbl + " WHERE " + cond + ")" + alias, nil
		}
		return catalog.PhysTable(cl) + alias, nil
	case analyze.RTESubquery:
		if e.fromItems == nil {
			e.fromItems = map[*analyze.Query]bool{}
		}
		e.fromItems[rte.Subquery] = true
		s, err := e.query(rte.Subquery)
		if err != nil {
			return "", err
		}
		if queryVolatile(rte.Subquery) {
			return e.barrier(s) + alias, nil
		}
		return "(" + s + ")" + alias, nil
	case analyze.RTEValues:
		return e.values(rte, alias)
	case analyze.RTECTE:
		return e.cteRef(f, rte, alias)

	case analyze.RTEFunction:
		if rte.TableFunc != nil {
			return e.jsonTable(f, ref.RTIndex, rte, alias)
		}
		return e.functions(rte, alias)
	}
	return "", unsupported("this kind of FROM item")
}

// barrier is the FROM item for the volatile query text s. A volatile output column runs once per row of the query in
// PostgreSQL (is_simple_subquery refuses to pull up such a sub-select, prepjointree.c:1960), but SQLite's flattener
// would substitute the expression at each place that names the column and push the outer WHERE into it. A
// MATERIALIZED common table expression is its barrier, as for a WITH item (withClause).
func (e *emitter) barrier(s string) string {
	e.ctes++
	name := e.tempName("c" + strconv.Itoa(e.ctes))
	return "(WITH " + name + " AS MATERIALIZED (" + s + ") SELECT * FROM " + name + ")"
}

// functions is the functions of a FROM item, unnest, generate_subscripts and the jsonb ones, as the table function
// temp.srf_unnest (srf.TableFuncs) with the columns c1 to c4 and ord. Its four arguments are, for each column of each
// function, its array (a NULL array as 0, which has no rows) or, for generate_subscripts, the descriptor of the range
// of subscripts that helper -55 makes, and 0 for each place that no function takes. The functions run side by side,
// the shorter ones padded with NULL, as ROWS FROM does.
func (e *emitter) functions(rte *analyze.RangeTblEntry, alias string) (string, error) {
	if isUserFunction(rte) {
		return e.userFunction(rte, alias)
	}
	calls := make([]*analyze.FuncExpr, len(rte.Funcs))
	for i, x := range rte.Funcs {
		f, ok := x.(*analyze.FuncExpr)
		if !ok {
			return "", unsupported("this kind of FROM item")
		}
		calls[i] = f
	}
	table, err := e.srfTable(calls, alias)
	if err != nil {
		return "", err
	}
	// PostgreSQL runs a volatile call that uses no column of the query once (FunctionScan), where SQLite would run the
	// table function again for each row of the items before it.
	if slices.ContainsFunc(calls, func(f *analyze.FuncExpr) bool { return isVolatile(f) }) && !usesQueryColumn(rte.Funcs) {
		return e.barrier("SELECT * FROM "+strings.TrimSuffix(table, alias)) + alias, nil
	}
	return table, nil
}

// usesQueryColumn says that xs use a column of the query that they are in, as the arguments of a LATERAL function do.
func usesQueryColumn(xs []analyze.Expr) bool {
	used := false
	for _, x := range xs {
		analyze.WalkLevels(x, func(n analyze.Expr, sub int) bool {
			if v, ok := n.(*analyze.Var); ok && int(v.LevelsUp) == sub {
				used = true
			}
			return !used
		})
	}
	return used
}

// isUserFunction says that the FROM item rte is a call of a user function, a LANGUAGE sql or plpgsql one.
func isUserFunction(rte *analyze.RangeTblEntry) bool {
	f, ok := rte.Funcs[0].(*analyze.FuncExpr)
	return ok && f.FuncID >= firstUserOID
}

// userFunction is a user function in FROM: a FuncScan step before the statement calls it with its arguments, and the
// statement reads the rows from the temporary table that the step fills. A call with WITH ORDINALITY, with other
// functions beside it (ROWS FROM), with an argument that reads a column of a query (LATERAL), and one that returns a
// composite value that is not a set, is 0A000.
func (e *emitter) userFunction(rte *analyze.RangeTblEntry, alias string) (string, error) {
	f, ok := rte.Funcs[0].(*analyze.FuncExpr)
	switch {
	case len(rte.Funcs) > 1 || !ok:
		return "", unsupported("ROWS FROM with a user function")
	case rte.FuncOrdinality:
		return "", unsupported("WITH ORDINALITY on a user function")
	}
	for _, a := range f.Args {
		correlated := false
		analyze.WalkLevels(a, func(n analyze.Expr, sub int) bool {
			if v, ok := n.(*analyze.Var); ok && int(v.LevelsUp) >= sub {
				correlated = true
			}
			return !correlated
		})
		if correlated {
			return "", unsupported("a user function in FROM with an argument that reads a column of the query")
		}
	}
	_, _, composite, err := e.funcShape(f)
	if err != nil {
		return "", err
	}
	if composite && !f.RetSet {
		return "", unsupported("a user function in FROM that returns a composite value")
	}
	if i, ok := e.scans[rte]; ok {
		return "temp." + e.pre[i].(FuncScan).Into + alias, nil
	}
	callsPL := e.callsPL // the function and its arguments run in a step before the statement, not in it
	defer func() { e.callsPL = callsPL }()
	if err := e.checkFunc(f.FuncID); err != nil {
		return "", err
	}
	step := FuncScan{Func: f.FuncID, NCols: len(rte.Eref.ColNames)}
	if len(f.Args) > 0 {
		step.Args, err = e.scoped(func() error {
			xs, err := e.exprs(f.Args)
			step.Select = "SELECT " + strings.Join(xs, ", ")
			return err
		})
		if err != nil {
			return "", err
		}
	}
	e.funcs++
	step.Into = e.tempName("f" + strconv.Itoa(e.funcs))
	if e.scans == nil {
		e.scans = map[*analyze.RangeTblEntry]int{}
	}
	e.scans[rte] = len(e.pre)
	e.pre = append(e.pre, step)
	return "temp." + step.Into + alias, nil
}

// srfWidth is the number of columns, and so of places of temp.srf_unnest, of a call: the two of jsonb_each and
// jsonb_each_text, one for any other.
func srfWidth(f *analyze.FuncExpr) int {
	if f.FuncID == pgoid.F_JSONB_EACH || f.FuncID == pgoid.F_JSONB_EACH_TEXT {
		return 2
	}
	return 1
}

// funcShape is the shape of a function in FROM: its columns, the places of temp.srf_unnest that it takes, and whether
// its result is a composite value, which takes one place and has a column for each live field of the type.
func (e *emitter) funcShape(f *analyze.FuncExpr) (cols, places int, composite bool, err error) {
	fields, err := e.r.Cat.CompositeFields(e.ctx, analyze.ExprType(f))
	if err != nil || fields != nil {
		return len(fields), 1, fields != nil, err
	}
	if f.FuncID < firstUserOID && !f.RetSet && analyze.ExprType(f) == pgoid.RECORDOID {
		// A built-in function with OUT parameters that is no set returns a record of them.
		proc, err := e.r.Cat.Proc(e.ctx, f.FuncID)
		if err != nil || proc == nil {
			return 0, 0, false, err
		}
		n := 0
		for _, m := range proc.ArgModes {
			if m == 'o' || m == 'b' || m == 't' {
				n++
			}
		}
		if n > 1 {
			return n, 1, true, nil
		}
	}
	w := srfWidth(f)
	return w, w, false, nil
}

// funcColumn is the place of temp.srf_unnest that column att of the functions of a FROM item reads, the position
// in the record of that place when the column is a field of a composite value (else -1), and the number of columns
// of the functions, after which the ordinality comes.
func (e *emitter) funcColumn(rte *analyze.RangeTblEntry, att int) (place, field, total int, err error) {
	place, field = 0, -1
	base := 0
	for _, x := range rte.Funcs {
		f, ok := x.(*analyze.FuncExpr)
		if !ok {
			continue
		}
		cols, places, composite, err := e.funcShape(f)
		if err != nil {
			return 0, 0, 0, err
		}
		if att > total && att <= total+cols {
			if composite {
				place, field = base+1, att-total-1
			} else {
				place = base + att - total
			}
		}
		total += cols
		base += places
	}
	return place, field, total, nil
}

// srfTable is the table function over calls, the functions that run side by side, with the alias that its
// columns c1 to c4 and ord are named through.
func (e *emitter) srfTable(calls []*analyze.FuncExpr, alias string) (string, error) {
	args := []string{"0", "0", "0", "0"}
	place := 0
	for _, f := range calls {
		xs, err := e.srfArgs(f)
		if err != nil {
			return "", err
		}
		if place+len(xs) > srf.Places {
			return "", unsupported("more than " + strconv.Itoa(srf.Places) + " columns of set-returning functions")
		}
		place += copy(args[place:], xs)
	}
	return "temp.srf_unnest(" + strings.Join(args, ", ") + ")" + alias, nil
}

// srfArgs are the arguments of temp.srf_unnest for a call of unnest, generate_subscripts or string_to_table, the descriptor of helper
// -57 for generate_series, and for each column of a jsonb function the text array of helper -56, a NULL jsonb as 0.
func (e *emitter) srfArgs(f *analyze.FuncExpr) ([]string, error) {
	if !f.RetSet {
		// A function that returns one value is one row: the array of that value.
		if err := e.checkType(analyze.ExprType(f)); err != nil {
			return nil, err
		}
		x, err := e.expr(f)
		if err != nil {
			return nil, err
		}
		vol := byte('i')
		if isVolatile(f) {
			vol = 'v'
		}
		return []string{call(vol, pgfunc.HelperArray, strconv.Itoa(int(analyze.ExprType(f))), x)}, nil
	}
	if err := e.checkType(analyze.ExprType(f.Args[0])); err != nil {
		return nil, err
	}
	xs, err := e.exprs(f.Args)
	if err != nil {
		return nil, err
	}
	vol := byte('i')
	if isVolatile(f) {
		vol = 'v'
	}
	switch f.FuncID {
	case pgoid.F_UNNEST_ANYARRAY:
		return []string{"COALESCE(" + xs[0] + ", 0)"}, nil
	case pgoid.F_GENERATE_SUBSCRIPTS_ANYARRAY_INT4, pgoid.F_GENERATE_SUBSCRIPTS_ANYARRAY_INT4_BOOL:
		if len(xs) == 2 {
			xs = append(xs, "0")
		}
		return []string{"COALESCE(" + call(vol, pgfunc.HelperSubscripts, xs...) + ", 0)"}, nil
	case pgoid.F_STRING_TO_TABLE_TEXT_TEXT, pgoid.F_STRING_TO_TABLE_TEXT_TEXT_TEXT:
		// string_to_table is unnest(string_to_array(...)): a NULL string gives NULL, which has no rows, and an empty one {}.
		id := pgoid.F_STRING_TO_ARRAY_TEXT_TEXT
		if len(xs) == 3 {
			id = pgoid.F_STRING_TO_ARRAY_TEXT_TEXT_TEXT
		}
		x, err := e.apply(uint32(id), vol, xs...)
		return []string{"COALESCE(" + x + ", 0)"}, err
	case pgoid.F_GENERATE_SERIES_INT4_INT4, pgoid.F_GENERATE_SERIES_INT4_INT4_INT4, pgoid.F_GENERATE_SERIES_INT8_INT8,
		pgoid.F_GENERATE_SERIES_INT8_INT8_INT8, pgoid.F_GENERATE_SERIES_NUMERIC_NUMERIC, pgoid.F_GENERATE_SERIES_NUMERIC_NUMERIC_NUMERIC,
		pgoid.F_GENERATE_SERIES_TIMESTAMP_TIMESTAMP_INTERVAL, pgoid.F_GENERATE_SERIES_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL,
		pgoid.F_GENERATE_SERIES_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL_TEXT:
		// The functions of timestamptz read the time zone: provolatile is 's' for them.
		if f.Vol != 'i' {
			vol = 'v'
		}
		return []string{"COALESCE(" + call(vol, pgfunc.HelperSeries, append([]string{strconv.Itoa(int(f.FuncID))}, xs...)...) + ", 0)"}, nil
	case pgoid.F_JSONB_PATH_QUERY, pgoid.F_JSONB_PATH_QUERY_TZ:
		// The document, the path, the variables and silent: the items of the path as the rows.
		return []string{"COALESCE(" + call(vol, pgfunc.HelperJsonbRows, append([]string{strconv.Itoa(int(f.FuncID)), "0"}, xs...)...) + ", 0)"}, nil
	case pgoid.F_JSONB_ARRAY_ELEMENTS, pgoid.F_JSONB_ARRAY_ELEMENTS_TEXT, pgoid.F_JSONB_OBJECT_KEYS, pgoid.F_JSONB_EACH, pgoid.F_JSONB_EACH_TEXT:
		args := make([]string, srfWidth(f))
		if len(args) > 1 && isVolatile(f.Args[0]) {
			// Each column evaluates the argument, so a volatile one would pair the keys of one document with the
			// values of another.
			return nil, unsupported("jsonb_each and jsonb_each_text with a volatile argument")
		}
		for col := range args {
			args[col] = "COALESCE(" + call(vol, pgfunc.HelperJsonbRows, strconv.Itoa(int(f.FuncID)), strconv.Itoa(col), xs[0]) + ", 0)"
		}
		return args, nil
	}
	return nil, unsupported("this set-returning function")
}

// targetSRFs are the set-returning function calls of the target list of q, in order, each of which takes a column
// of one temp.srf_unnest that selectQuery joins to the FROM items: the functions run side by side, the shorter
// ones padded with NULL, one row for each position up to the longest, as ProjectSet does (nodeProjectSet.c:40).
// What it cannot express is 0A000: a level that aggregates or groups, a call inside the arguments of another, a
// call that returns a record (jsonb_each), more calls than the table function has places, and a call that only an
// ORDER BY or DISTINCT ON uses.
func targetSRFs(q *analyze.Query) ([]*analyze.FuncExpr, error) {
	if !q.HasTargetSRFs {
		return nil, nil
	}
	var calls []*analyze.FuncExpr
	var err error
	for _, te := range q.TargetList {
		before := len(calls)
		analyze.Walk(te.Expr, func(n analyze.Expr) bool {
			f, ok := n.(*analyze.FuncExpr)
			if !ok || !f.RetSet {
				return true
			}
			if srfWidth(f) > 1 {
				err = unsupported("a set-returning function that returns a record in the select list")
			}
			calls = append(calls, f)
			for _, a := range f.Args {
				analyze.Walk(a, func(m analyze.Expr) bool {
					if g, ok := m.(*analyze.FuncExpr); ok && g.RetSet {
						err = unsupported("a set-returning function in the arguments of another")
					}
					return true
				})
			}
			return false
		})
		if te.ResJunk && len(calls) > before {
			return nil, unsupported("a set-returning function that only ORDER BY or DISTINCT ON uses")
		}
	}
	switch {
	case err != nil:
		return nil, err
	case q.HasAggs:
		return nil, unsupported("a set-returning function in the select list with aggregates")
	case len(q.GroupClause) > 0 || len(q.GroupingSets) > 0 || q.HavingQual != nil:
		return nil, unsupported("a set-returning function in the select list with GROUP BY or HAVING")
	case len(calls) > srf.Places:
		return nil, unsupported("more than " + strconv.Itoa(srf.Places) + " set-returning functions in the select list")
	}
	return calls, nil
}

// values is a VALUES list as a sub-select with the columns c<n> (rule 3); SQLite names the columns
// of a VALUES list column<n>, except that an item which is a column reference (a VALUES list that
// reads an outer query or a WITH item) gives its column's name.
func (e *emitter) values(rte *analyze.RangeTblEntry, alias string) (string, error) {
	if len(rte.ValuesLists) == 0 || len(rte.ValuesLists[0]) == 0 {
		return "", pgerr.New(pgerr.InternalError, "VALUES without rows")
	}
	rows := make([]string, len(rte.ValuesLists))
	var first []string
	for i, row := range rte.ValuesLists {
		if defs := e.valuesDefault[rte]; defs != nil {
			// The DEFAULTs of an INSERT take the default of the column they feed.
			row = slices.Clone(row)
			for j, x := range row {
				if _, ok := x.(*analyze.SetToDefault); ok && defs[j] != nil {
					row[j] = defs[j]
				}
			}
		}
		xs, err := e.exprs(row)
		if err != nil {
			return "", err
		}
		if i == 0 {
			first = xs
		}
		rows[i] = "(" + strings.Join(xs, ", ") + ")"
	}
	cols := make([]string, len(first))
	for i := range cols {
		n := strconv.Itoa(i + 1)
		cols[i] = "column" + n + " AS c" + n
	}
	list := "VALUES " + strings.Join(rows, ", ")
	if slices.ContainsFunc(first, func(x string) bool { return !plainLiteral.MatchString(x) }) {
		// SQLite names a compound by its first SELECT, so the first row says the names.
		sel := make([]string, len(first))
		for i, x := range first {
			sel[i] = x + " AS column" + strconv.Itoa(i+1)
		}
		list = "SELECT " + strings.Join(sel, ", ")
		if len(rows) > 1 {
			list += " UNION ALL VALUES " + strings.Join(rows[1:], ", ")
		}
	}
	return "(SELECT " + strings.Join(cols, ", ") + " FROM (" + list + "))" + alias, nil
}

// plainLiteral matches the SQLite text of a literal or a parameter: a number, a string, a blob, NULL, TRUE,
// FALSE, ? or ?NNN. Any other text may be a column reference (quoted or in parentheses too), which gives its
// name to a VALUES column.
var plainLiteral = regexp.MustCompile(`^(?i:-?[0-9]+(\.[0-9]+)?(e[+-]?[0-9]+)?|'([^']|'')*'|x'[0-9a-f]*'|null|true|false|\?[0-9]*)$`)

// setOperation is a UNION, INTERSECT or EXCEPT tree (transformSetOperationStmt, analyze.c:1757;
// get_setop_query, ruleutils.c:6432). SQLite has no parentheses and gives every
// compound operator the same precedence, where PostgreSQL's INTERSECT binds tighter, so each arm is
// a SELECT over its own sub-select: SELECT * FROM (<leaf or compound>). The tree is wrapped once
// more when ORDER BY or LIMIT is present, because those belong to the whole of a SQLite compound
// only there. EXCEPT ALL numbers the equal rows of each arm with row_number() first (see
// setOpCompound); INTERSECT ALL has no SQLite form yet.
func (e *emitter) setOperation(q *analyze.Query) (string, error) {
	lim, err := e.queryLimits(q)
	if err != nil {
		return "", err
	}
	if lim.withTies(q) {
		return "", unsupported("WITH TIES on a set operation")
	}
	root, ok := q.SetOperations.(*analyze.SetOperationStmt)
	if !ok {
		return "", pgerr.New(pgerr.InternalError, "set operation tree without an operation")
	}
	compound, err := e.setOpCompound(q, root)
	if err != nil {
		return "", err
	}
	var order []string
	for _, sc := range q.SortClause {
		te, err := tle(q.TargetList, sc.TLESortGroupRef)
		if err != nil {
			return "", err
		}
		s, err := e.orderTerm(colName(te.ResNo), analyze.ExprType(te.Expr), sc)
		if err != nil {
			return "", err
		}
		order = append(order, s)
	}
	if len(order) == 0 && lim.text() == "" {
		return compound, nil
	}
	s := "SELECT * FROM (" + compound + ")"
	if len(order) > 0 {
		s += " ORDER BY " + strings.Join(order, ", ")
	}
	return s + lim.text(), nil
}

// setOpCompound is <arm> <operator> <arm> for one node of the tree (get_setop_query, ruleutils.c:6432).
func (e *emitter) setOpCompound(q *analyze.Query, n *analyze.SetOperationStmt) (string, error) {
	var op string
	unionAll := n.Op == byte(nodes.SETOP_UNION) && n.All
	switch {
	case unionAll:
		op = "UNION ALL"
	case n.Op == byte(nodes.SETOP_UNION):
		op = "UNION"
	case n.All && n.Op == byte(nodes.SETOP_INTERSECT):
		return "", unsupported("INTERSECT ALL")
	case n.Op == byte(nodes.SETOP_INTERSECT):
		op = "INTERSECT"
	case n.Op == byte(nodes.SETOP_EXCEPT):
		op = "EXCEPT"
	default:
		return "", pgerr.New(pgerr.InternalError, "set operation %d", n.Op)
	}
	// EXCEPT ALL keeps as many copies of a row as the left arm has more than the right one. Each
	// arm numbers the copies of a row, and EXCEPT then removes the rows with the numbers that the
	// right arm has: a row that occurs a times on the left and b times on the right keeps the numbers
	// b+1 to a.
	exceptAll := n.All && n.Op == byte(nodes.SETOP_EXCEPT)
	// A Key column needs its sort key to compare and the first row's value to print, which SQLite's
	// compound operators give neither of: taggedSetOp groups the arms instead.
	keyed := false
	for _, typ := range n.ColTypes {
		_, ok, err := e.keySQL(typ, "")
		if err != nil {
			return "", err
		}
		if ok && !unionAll {
			keyed = true
		}
		if !ok && n.Op == byte(nodes.SETOP_UNION) && !unionAll {
			// SQLite's UNION keeps the later of two rows that are equal under RTRIM, PostgreSQL's hashed one the first.
			coll, err := e.collation(typ)
			if err != nil {
				return "", err
			}
			keyed = keyed || coll != ""
		}
	}
	// The operators that remove duplicates compare the columns: bpchar ignores trailing blanks.
	names := make([]string, len(n.ColTypes))
	cols := make([]string, len(n.ColTypes))
	parts := make([]string, len(n.ColTypes))
	star := true
	for i, typ := range n.ColTypes {
		names[i] = "c" + strconv.Itoa(i+1)
		cols[i], parts[i] = names[i], names[i]
		if unionAll || keyed {
			continue
		}
		coll, err := e.collation(typ)
		if err != nil {
			return "", err
		}
		if coll != "" {
			cols[i] += coll + " AS c" + strconv.Itoa(i+1)
			parts[i] += coll
			star = false
		}
	}
	list := "*"
	if !star {
		list = strings.Join(cols, ", ")
	}
	// The copies that EXCEPT ALL keeps are the later ones, and PostgreSQL prints the first copy's
	// value for each: a column with a collation also reads it (f<n>, compared with the collation too).
	var firsts string
	out := append([]string(nil), names...)
	if exceptAll && !keyed {
		for i := range names {
			if parts[i] != names[i] {
				f := "f" + strconv.Itoa(i+1)
				firsts += ", first_value(" + names[i] + ") OVER (" + partitionBy(parts) + ")" + strings.TrimPrefix(parts[i], names[i]) + " AS " + f
				out[i] = f + " AS " + names[i]
			}
		}
	}
	var arms, inners [2]string
	for i, child := range []analyze.SetOpNode{n.Larg, n.Rarg} {
		inner, err := e.setOpArm(q, n, child, [2][]analyze.Expr{n.LCoerce, n.RCoerce}[i])
		if err != nil {
			return "", err
		}
		inners[i] = inner
		if keyed {
			continue
		}
		arms[i] = "SELECT " + list + firsts
		if exceptAll {
			arms[i] += ", row_number() OVER (" + partitionBy(parts) + ") AS rn"
		}
		arms[i] += " FROM (" + inner + ")"
	}
	if keyed {
		return e.taggedSetOp(n, names, inners, exceptAll)
	}
	if exceptAll {
		sel := strings.Join(out, ", ")
		if sel == "" {
			sel = "NULL" // no columns: one NULL, as a leaf with an empty target list emits
		}
		return "SELECT " + sel + " FROM (" + arms[0] + " " + op + " " + arms[1] + ")", nil
	}
	return arms[0] + " " + op + " " + arms[1], nil
}

// setOpArm is an input of the set operation n of q, with its columns coerced to the types of n.
func (e *emitter) setOpArm(q *analyze.Query, n *analyze.SetOperationStmt, child analyze.SetOpNode, coerce []analyze.Expr) (string, error) {
	var inner string
	var err error
	switch c := child.(type) {
	case *analyze.RangeTblRef:
		inner, err = e.setOpLeaf(q, c, n, coerce)
	case *analyze.SetOperationStmt:
		if err = sameColumns(n, c.ColTypes, c.ColTypMods, coerce); err == nil {
			inner, err = e.setOpCompound(q, c)
		}
	default:
		err = pgerr.New(pgerr.InternalError, "set operation input of type %T", child)
	}
	if err != nil {
		return "", err
	}
	return e.coerceArm(inner, coerce)
}

// taggedSetOp is a UNION, INTERSECT, EXCEPT or EXCEPT ALL node over a Key column. The arms are
// tagged s = 0 (left) and s = 1 (right) and put in one stream, which is grouped by the columns, a
// Key column by its sort key; GROUP BY treats NULLs as equal, as the set operations do. UNION keeps
// every group, INTERSECT those with rows of both arms, EXCEPT those with rows of the left one only.
// A group prints the first row's value of such a column, from the left arm for INTERSECT and EXCEPT, as
// PostgreSQL's hashed plans do. EXCEPT ALL numbers the equal rows of each arm (rn), which makes the
// groups of the rows to keep: see setOpCompound. The rows to keep are the later copies of a row, so
// each arm also reads the first copy's value (f<n>), which PostgreSQL prints for every copy.
func (e *emitter) taggedSetOp(n *analyze.SetOperationStmt, names []string, inners [2]string, exceptAll bool) (string, error) {
	groups := make([]string, len(names))
	for i, typ := range n.ColTypes {
		g, err := e.cmpText(typ, names[i])
		if err != nil {
			return "", err
		}
		groups[i] = g
	}
	out := append([]string(nil), names...)
	var firsts string
	for i := range n.ColTypes {
		// A column that is compared by more than its text (a key, bpchar) prints the first row's value.
		if groups[i] == names[i] {
			continue
		}
		in := names[i]
		if exceptAll {
			in = "f" + strconv.Itoa(i+1)
			firsts += ", first_value(" + names[i] + ") OVER (" + partitionBy(groups) + ") AS " + in
		}
		out[i] = "pga(" + strconv.Itoa(pgfunc.HelperFirst) + ", " + in + ")"
		if n.Op != byte(nodes.SETOP_UNION) {
			out[i] += " FILTER (WHERE s = 0)"
		}
		out[i] += " AS " + names[i]
	}
	var arms [2]string
	for i := range arms {
		arms[i] = "SELECT " + strconv.Itoa(i) + " AS s, *" + firsts
		if exceptAll {
			arms[i] += ", row_number() OVER (" + partitionBy(groups) + ") AS rn"
		}
		arms[i] += " FROM (" + inners[i] + ")"
	}
	if exceptAll {
		groups = append(groups, "rn")
	}
	having := ""
	switch {
	case n.Op == byte(nodes.SETOP_INTERSECT):
		having = " HAVING min(s) = 0 AND max(s) = 1"
	case n.Op == byte(nodes.SETOP_EXCEPT):
		having = " HAVING max(s) = 0"
	}
	return "SELECT " + strings.Join(out, ", ") + " FROM (" + arms[0] + " UNION ALL " + arms[1] + ") GROUP BY " + strings.Join(groups, ", ") + having, nil
}

// partitionBy is the window clause that numbers the copies of a row: with no columns every row
// is a copy of the same one.
func partitionBy(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return "PARTITION BY " + strings.Join(parts, ", ")
}

// coerceArm is the arm with its columns coerced to the types of the operation: SELECT <coercion of
// each column> FROM (<arm>), where the CaseTestExpr of a coercion stands for the column c<n> of the
// arm (generate_setop_tlist, prepunion.c:1357). An arm that needs no coercion is as it is.
func (e *emitter) coerceArm(inner string, coerce []analyze.Expr) (string, error) {
	need := false
	cols := make([]string, len(coerce))
	for i, x := range coerce {
		cols[i] = colName(int16(i + 1))
		if x == nil {
			continue
		}
		need = true
		e.cases = append(e.cases, &caseArg{text: cols[i]})
		s, err := e.expr(x)
		e.cases = e.cases[:len(e.cases)-1]
		if err != nil {
			return "", err
		}
		cols[i] = s + " AS " + cols[i]
	}
	if !need {
		return inner, nil
	}
	return "SELECT " + strings.Join(cols, ", ") + " FROM (" + inner + ")", nil
}

// setOpLeaf is the query of a leaf of the tree.
func (e *emitter) setOpLeaf(q *analyze.Query, ref *analyze.RangeTblRef, parent *analyze.SetOperationStmt, coerce []analyze.Expr) (string, error) {
	if ref.RTIndex < 1 || ref.RTIndex > len(q.RTable) || q.RTable[ref.RTIndex-1].Subquery == nil {
		return "", pgerr.New(pgerr.InternalError, "set operation input %d is not a sub-select", ref.RTIndex)
	}
	sub := q.RTable[ref.RTIndex-1].Subquery
	types, mods := leafColumns(sub)
	if err := sameColumns(parent, types, mods, coerce); err != nil {
		return "", err
	}
	return e.query(sub)
}

// leafColumns are the types and typmods of the output columns of the leaf sub.
func leafColumns(sub *analyze.Query) (types []uint32, mods []int32) {
	for _, te := range sub.TargetList {
		if !te.ResJunk {
			types = append(types, analyze.ExprType(te.Expr))
			mods = append(mods, analyze.ExprTypMod(te.Expr))
		}
	}
	return types, mods
}

// sameColumns hands up an input that has other columns than the operation has. A tree that has no
// coercions (LCoerce and RCoerce are the fields of a later build, so a stored view of an older one has
// none) can only have inputs of the operation's own types and typmods.
func sameColumns(n *analyze.SetOperationStmt, types []uint32, mods []int32, coerce []analyze.Expr) error {
	if len(types) != len(n.ColTypes) {
		return pgerr.New(pgerr.InternalError, "set operation input has %d columns, want %d", len(types), len(n.ColTypes))
	}
	if len(coerce) > 0 {
		return nil
	}
	for i, t := range types {
		if t != n.ColTypes[i] || mods[i] != n.ColTypMods[i] {
			return unsupported("a set operation over columns of different types")
		}
	}
	return nil
}

// subLink is a sub-SELECT in an expression (plan WP2.5, R3 and R8). EXISTS is native. ARRAY(...) is array_agg over
// the rows of the sub-select, in its order (arraySubLink). A scalar
// sub-select goes through the aggregate -30, which raises 21000 at a second row
// (ExecScanSubPlan, nodeSubplan.c:297); LIMIT 2 stops the sub-select there. IN with a native = is
// native. Any other ANY and ALL (ExecScanSubPlan, nodeSubplan.c:271-340) compute the three-valued
// result from the comparisons b of the left side (a row is compared a column at a time) with each row: ANY is true if one b is true,
// else NULL if one is NULL, else false (also for no row); ALL is the dual. A row comparison with the one row of the
// sub-select (ROWCOMPARE) is the comparison b of that row, and NULL for none.
func (e *emitter) subLink(s *analyze.SubLink) (string, error) {
	switch s.Kind {
	case analyze.SubLinkExists, analyze.SubLinkExpr, analyze.SubLinkArray, analyze.SubLinkAny, analyze.SubLinkAll, analyze.SubLinkRowCompare:
	default:
		return "", unsupported("a sub-query of this kind")
	}
	if s.Kind != analyze.SubLinkAny && s.Kind != analyze.SubLinkAll && s.Kind != analyze.SubLinkRowCompare {
		sub, err := e.subSelect(s)
		if err != nil {
			return "", err
		}
		if s.Kind == analyze.SubLinkExists {
			return "EXISTS (" + sub + ")", nil
		}
		c, err := firstColumn(s.Subselect)
		if err != nil {
			return "", err
		}
		if s.Kind == analyze.SubLinkArray {
			return e.arraySubLink(s, sub, c)
		}
		return "(SELECT pga(" + strconv.Itoa(pgfunc.HelperSingleRow) + ", " + c + ") FROM (SELECT * FROM (" + sub + ") LIMIT 2))", nil
	}
	hashed, err := e.hashedSubPlan(s)
	if err != nil {
		return "", err
	}
	if op, ok := s.TestExpr.(*analyze.OpExpr); ok && s.Kind == analyze.SubLinkAny && len(op.Args) == 2 && !noCollation(op) {
		if n, isEq := nativeEq(op.OpFuncID); isEq {
			if p, ok := stripRelabel(op.Args[1]).(*analyze.Param); ok && p.Kind == 2 {
				l, err := e.expr(op.Args[0])
				if err != nil {
					return "", err
				}
				r := colName(int16(p.ID))
				if n.isKey() {
					r = n.operand(r)
				}
				l = n.operand(l)
				sub, err := e.subSelect(s)
				if err != nil {
					return "", err
				}
				return "(" + l + " IN (SELECT " + r + " FROM (" + sub + ")))", nil
			}
		}
	}
	// The operands of the comparison are evaluated once per statement in PostgreSQL and once per
	// row of the sub-select here.
	operands := []analyze.Expr{s.TestExpr}
	if t, ok := s.TestExpr.(*analyze.OpExpr); ok {
		operands = t.Args
	}
	for _, x := range operands {
		if isVolatile(x) {
			if s.Kind == analyze.SubLinkRowCompare {
				return "", unsupported("a row comparison with a sub-select and a volatile left operand")
			}
			return "", unsupported("ANY/ALL over a sub-select with a volatile left operand")
		}
	}
	for _, op := range hashed {
		if e.hashed == nil {
			e.hashed = map[*analyze.OpExpr]bool{}
		}
		e.hashed[op] = true
	}
	test, err := e.expr(s.TestExpr)
	for _, op := range hashed {
		delete(e.hashed, op)
	}
	if err != nil {
		return "", err
	}
	sub, err := e.subSelect(s)
	if err != nil {
		return "", err
	}
	if s.Kind == analyze.SubLinkRowCompare {
		// The comparison of each row, of which there is one at most (ExecScanSubPlan, nodeSubplan.c:297); NULL for none.
		return "(SELECT pga(" + strconv.Itoa(pgfunc.HelperSingleRow) + ", b) FROM (SELECT " + test + " AS b FROM (" + sub + ") LIMIT 2))", nil
	}
	verdict := "CASE WHEN max(b) = 1 THEN 1 WHEN count(*) > count(b) THEN NULL ELSE 0 END"
	if s.Kind == analyze.SubLinkAll {
		verdict = "CASE WHEN min(b) = 0 THEN 0 WHEN count(*) > count(b) THEN NULL ELSE 1 END"
	}
	return "(SELECT " + verdict + " FROM (SELECT " + test + " AS b FROM (" + sub + ")))", nil
}

// noCollation says that op is a comparison of text or bpchar values with no collation to use: PostgreSQL refuses it when it runs.
func noCollation(op *analyze.OpExpr) bool {
	return op.InputColl == 0 && collatedComparison(op.OpFuncID) && len(op.Args) == 2
}

// hashedSubPlan is the list of the comparisons of the test of s if PostgreSQL runs s as a hashed SubPlan, which holds the
// rows of the sub-select in a hash table, and nil if it does not: an ANY over an uncorrelated sub-select, the test of which
// is an equality of hashable operands or an AND of them (a row), as subplan_is_hashable and test_expr_is_hashable have it.
// PostgreSQL also gives up hashing when the table would not fit in hash_mem; that is not known here.
func (e *emitter) hashedSubPlan(s *analyze.SubLink) ([]*analyze.OpExpr, error) {
	if s.Kind != analyze.SubLinkAny || outsideRefs(s.Subselect, 0) {
		return nil, nil
	}
	var ops []*analyze.OpExpr
	switch t := s.TestExpr.(type) {
	case *analyze.OpExpr:
		ops = []*analyze.OpExpr{t}
	case *analyze.BoolExpr:
		if t.Op != analyze.AndExpr {
			return nil, nil
		}
		for _, a := range t.Args {
			op, ok := a.(*analyze.OpExpr)
			if !ok {
				return nil, nil
			}
			ops = append(ops, op)
		}
	}
	for _, op := range ops {
		o, err := e.r.Cat.Operator(e.ctx, op.OpNo)
		if err != nil {
			return nil, err
		}
		if o == nil || !o.CanHash || len(op.Args) != 2 {
			return nil, nil
		}
	}
	return ops, nil
}

// firstColumn is the name of the first output column of q.
func firstColumn(q *analyze.Query) (string, error) {
	for _, te := range q.TargetList {
		if !te.ResJunk {
			return colName(te.ResNo), nil
		}
	}
	return "", pgerr.New(pgerr.InternalError, "sub-select without an output column")
}

// aggref is an aggregate call (Aggref, built by transformAggregateCall, parse_agg.c:112; run by
// advance_transition_function, nodeAgg.c:708, from the initial state of initialize_aggregate, :580;
// plan WP2.5, R20). count, min and max over a type that SQLite orders
// as PostgreSQL does are native; every other aggregate is pga(<oid>, ...) when package pgfunc has
// it, with ORDER BY inside the call and FILTER native. pga gives NULL for no input, which is
// PostgreSQL's answer for the aggregates that can be registered; one whose answer for no input is
// not NULL must not be. An aggregate of an outer query is 0A000. moving is set for the aggregate of a window whose
// frame start moves (windowFunc): pga then tells pgfunc.AggMoving apart.
func (e *emitter) aggref(a *analyze.Aggref, moving bool) (string, error) {
	if a.LevelsUp > 0 {
		return "", unsupported("an aggregate of an outer query")
	}
	p, err := e.r.Cat.Proc(e.ctx, a.FnOID)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", a.FnOID)
	}
	var args []*analyze.TargetEntry
	for _, te := range a.Args {
		if !te.ResJunk {
			args = append(args, te)
		}
	}
	filter := ""
	if a.Filter != nil {
		f, err := e.expr(a.Filter)
		if err != nil {
			return "", err
		}
		filter = " FILTER (WHERE " + f + ")"
	}
	if a.FnOID < firstUserOID && len(args) <= 1 {
		var typ uint32
		var arg string
		if len(args) == 1 {
			typ = analyze.ExprType(args[0].Expr)
			switch v, whole := wholeRowVar(args[0].Expr); {
			case whole && p.Name == "count" && len(a.Distinct) == 0:
				// A whole row is never NULL, so count(s) counts the rows.
				if err := e.checkWholeRow(v); err != nil {
					return "", err
				}
				arg = "1"
			case whole && p.Name != "count" && p.Name != "min" && p.Name != "max":
				// The row is the argument of a json aggregate below; any other aggregate reaches variable there.
			default:
				if arg, err = e.expr(args[0].Expr); err != nil {
					return "", err
				}
			}
		}
		switch p.Name {
		case "count":
			switch {
			case len(args) == 0:
				return "count(*)" + filter, nil
			case len(a.Distinct) > 0:
				arg, err := e.cmpText(typ, arg)
				if err != nil {
					return "", err
				}
				return "count(DISTINCT " + arg + ")" + filter, nil
			}
			return "count(" + arg + ")" + filter, nil
		case "min", "max":
			// SQLite's min and max compare with the collation of their argument, which RTRIM
			// makes bpchar's.
			if t, ok, err := e.r.Cat.Codec(e.ctx, typ); err != nil {
				return "", err
			} else if ok && len(args) == 1 {
				switch t.Compare() {
				case pgtypes.Native:
					return p.Name + "(" + arg + ")" + filter, nil
				case pgtypes.NativeRTrim:
					return p.Name + "(" + arg + " COLLATE RTRIM)" + filter, nil
				}
			}
		}
	}
	if a.FnOID == pgoid.F_ARRAY_AGG_ANYARRAY {
		return "", unsupported("array_agg of arrays")
	}
	if _, ok := pgfunc.LookupAgg(int64(a.FnOID)); !ok {
		return "", unsupported("aggregate function " + p.Name)
	}
	if a.Variadic || len(a.DirectArgs) > 0 {
		return "", unsupported("aggregate function " + p.Name + " with VARIADIC or direct arguments")
	}
	id := int64(a.FnOID)
	if moving {
		id |= pgfunc.AggMoving
	}
	parts := []string{strconv.FormatInt(id, 10)}
	order := a.Order
	if len(a.Distinct) > 0 {
		// DISTINCT sorts the input by the distinct list, which starts with the ORDER BY items, and
		// pga passes on a row only if its keys differ from those of the row before
		// (process_ordered_aggregate_single, nodeAgg.c:847). SQLite's own DISTINCT takes one argument only.
		order = a.Distinct
		parts[0] = strconv.FormatInt(int64(a.FnOID)|pgfunc.AggDistinct, 10)
		parts = append(parts, strconv.Itoa(len(a.Distinct)))
		for _, sc := range a.Distinct {
			te, err := tle(a.Args, sc.TLESortGroupRef)
			if err != nil {
				return "", err
			}
			typ := analyze.ExprType(te.Expr)
			t, ok, err := e.r.Cat.Codec(e.ctx, typ)
			if err != nil {
				return "", err
			}
			if isVolatile(te.Expr) || (ok && t.Compare() == pgtypes.NativeRTrim) {
				return "", unsupported("DISTINCT in aggregate function " + p.Name + " over a volatile expression or a bpchar")
			}
			x, err := e.expr(te.Expr)
			if err != nil {
				return "", err
			}
			if x, err = e.cmpText(typ, x); err != nil {
				return "", err
			}
			parts = append(parts, x)
		}
	}
	if a.FnOID == pgoid.F_ARRAY_AGG_ANYNONARRAY {
		// The element type comes first: a stored value does not carry its type.
		elem := analyze.ExprType(args[0].Expr)
		if err := e.checkType(elem); err != nil {
			return "", err
		}
		parts = append(parts, strconv.Itoa(int(elem)))
	}
	var vals []string // the values of a json aggregate, which a whole row makes
	switch a.FnOID {
	case pgoid.F_JSON_AGG, pgoid.F_JSON_AGG_STRICT, pgoid.F_JSON_OBJECT_AGG, pgoid.F_JSON_OBJECT_AGG_STRICT,
		pgoid.F_JSON_OBJECT_AGG_UNIQUE, pgoid.F_JSON_OBJECT_AGG_UNIQUE_STRICT, pgoid.F_JSONB_AGG, pgoid.F_JSONB_OBJECT_AGG,
		pgoid.F_JSONB_AGG_STRICT, pgoid.F_JSONB_OBJECT_AGG_STRICT, pgoid.F_JSONB_OBJECT_AGG_UNIQUE, pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT:
		// The type of each argument comes first, for the same reason.
		for _, te := range args {
			t, s, err := e.jsonValue(te.Expr)
			if err != nil {
				return "", err
			}
			parts = append(parts, strconv.Itoa(int(t)))
			vals = append(vals, s)
		}
	}
	if vals != nil {
		parts = append(parts, vals...)
	} else {
		for _, te := range args {
			s, err := e.expr(te.Expr)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
	}
	s := "pga(" + strings.Join(parts, ", ")
	for i, sc := range order {
		te, err := tle(a.Args, sc.TLESortGroupRef)
		if err != nil {
			return "", err
		}
		x, err := e.expr(te.Expr)
		if err != nil {
			return "", err
		}
		if x, err = e.orderTerm(x, analyze.ExprType(te.Expr), sc); err != nil {
			return "", err
		}
		if i == 0 {
			s += " ORDER BY "
		} else {
			s += ", "
		}
		s += x
	}
	return s + ")" + filter, nil
}

// lateralMode is how the LATERAL item idx of the query of frame f is written (R13). SQLite has no LATERAL, so an item
// that uses columns of its own query level is one of:
//   - lateralInline: its expressions replace it (pull_up_simple_subquery, prepjointree.c:1299, whose test
//     is_simple_subquery :1841 also refuses a volatile target list, :1960), when it is that simple and only inner joins
//     lie above it, so that its join condition can move to the WHERE;
//   - lateralRows: every other sub-select, as a row set (rowSet).
//
// An item that uses no such column is lateralPlain, as is every item that is not LATERAL.
func (e *emitter) lateralMode(f *frame, idx int) (lateralMode, error) {
	rte := f.q.RTable[idx-1]
	if !rte.Lateral {
		return lateralPlain, nil
	}
	switch rte.Kind {
	case analyze.RTESubquery:
		if !outsideRefs(rte.Subquery, 0) {
			return lateralPlain, nil
		}
		if inlinable(rte.Subquery) && f.joinsAbove(idx) == joinNone {
			return lateralInline, nil
		}
		return lateralRows, nil
	case analyze.RTEValues:
		for _, row := range rte.ValuesLists {
			for _, x := range row {
				if exprOutsideRefs(x, 0) {
					return lateralPlain, unsupported("LATERAL")
				}
			}
		}
	}
	return lateralPlain, nil
}

type lateralMode int

const (
	lateralPlain lateralMode = iota
	lateralInline
	lateralRows
)

// joinAbove is the outermost outer join above a FROM item.
type joinAbove int

const (
	joinNone  joinAbove = iota // only inner joins
	joinLeft                   // a LEFT join
	joinRight                  // a RIGHT or FULL join
)

// joinsAbove is the kind of the outermost outer join that lies above the range table entry idx of the FROM clause of
// f.q: the joins that the item is an operand of, directly or through other joins.
func (f *frame) joinsAbove(idx int) joinAbove {
	if f.above == nil {
		f.above = map[int]joinAbove{}
		var walk func(n analyze.JoinNode, above joinAbove)
		walk = func(n analyze.JoinNode, above joinAbove) {
			switch n := n.(type) {
			case *analyze.RangeTblRef:
				f.above[n.RTIndex] = above
			case *analyze.JoinExpr:
				switch n.JoinType {
				case analyze.JoinLeft:
					above = max(above, joinLeft)
				case analyze.JoinRight, analyze.JoinFull:
					above = joinRight
				}
				walk(n.Larg, above)
				walk(n.Rarg, above)
			}
		}
		for _, n := range f.q.JoinTree.FromList {
			walk(n, joinNone)
		}
	}
	return f.above[idx]
}

// parenthesisedRowSet is the 0A000 subject of a LATERAL row set in a parenthesised join that uses an item outside it.
const parenthesisedRowSet = "a LATERAL sub-select in a parenthesised join that uses a column of an item outside the parentheses"

// maxGroupColumns is the most columns that a parenthesised join of the SQL can have: SQLite reads it as a sub-select of
// all the columns of its items, the hidden ones of a table function too, and refuses 2000 (SQLITE_MAX_COLUMN) with
// "too many columns in result set". The limit was found by running joins of two srf_rows998 and a table of 1 and of 2
// columns: 1999 columns ran, 2000 did not.
const maxGroupColumns = 1999

// wideGroup is the 0A000 subject of a parenthesised join with a LATERAL row set that is too wide.
var wideGroup = "a parenthesised join of LATERAL sub-selects of more than " + strconv.Itoa(maxGroupColumns) + " columns"

// groupWidth refuses the parenthesised join n of f when it holds a LATERAL row set and its items have more than
// maxGroupColumns columns together: a row set counts the columns and the hidden argument of its table function
// srf_rows<K>, which is more than its own columns.
func (e *emitter) groupWidth(f *frame, n analyze.JoinNode) error {
	width, rows := 0, false
	var walk func(analyze.JoinNode)
	walk = func(n analyze.JoinNode) {
		switch n := n.(type) {
		case *analyze.JoinExpr:
			walk(n.Larg)
			walk(n.Rarg)
		case *analyze.RangeTblRef:
			rte := f.q.RTable[n.RTIndex-1]
			m, _ := e.lateralMode(f, n.RTIndex)
			var name string
			switch {
			case m == lateralInline:
			case m == lateralRows:
				cols := 0
				for _, te := range rte.Subquery.TargetList {
					if !te.ResJunk {
						cols++
					}
				}
				name = srf.RowsName(cols)
				rows = true
			case rte.TableFunc != nil:
				name = srf.RowsName(len(rte.Eref.ColNames))
				rows = rte.Lateral
			case rte.Kind == analyze.RTEFunction:
				name = srf.Name
			case rte.Eref != nil:
				width += len(rte.Eref.ColNames)
			}
			if tf, ok := srf.TableFuncs[name]; ok {
				width += len(tf.Columns) + tf.NArgs
			}
		}
	}
	walk(n)
	if rows && width > maxGroupColumns {
		return unsupported(wideGroup)
	}
	return nil
}

// rowSetOutside says that a LATERAL item of the join n that is a row set (rowSet) or a function (functions) uses a
// column of an item of the query of f that n does not hold.
func (e *emitter) rowSetOutside(f *frame, n analyze.JoinNode) bool {
	inside := map[int]bool{}
	var items []int
	var walk func(analyze.JoinNode)
	walk = func(n analyze.JoinNode) {
		switch n := n.(type) {
		case *analyze.RangeTblRef:
			inside[n.RTIndex] = true
			items = append(items, n.RTIndex)
		case *analyze.JoinExpr:
			inside[n.RTIndex] = true
			walk(n.Larg)
			walk(n.Rarg)
		}
	}
	walk(n)
	for _, idx := range items {
		rte := f.q.RTable[idx-1]
		if m, _ := e.lateralMode(f, idx); m == lateralRows && e.usesOutside(f, rte.Subquery, inside) {
			return true
		}
		if rte.Kind == analyze.RTEFunction && rte.Lateral {
			out := false
			for _, x := range rte.Funcs {
				exprLevelRefs(x, 0, func(rt int) { out = out || e.outsideRef(f, rt, inside) })
			}
			if out {
				return true
			}
		}
	}
	return false
}

// usesOutside says that the sub-select q of a FROM item of f uses a range table entry of f that is not in inside, the
// columns of an inlined item counting as those of the entries its expressions use.
func (e *emitter) usesOutside(f *frame, q *analyze.Query, inside map[int]bool) bool {
	out := false
	queryLevelRefs(q, 1, func(rt int) { out = out || e.outsideRef(f, rt, inside) })
	return out
}

// outsideRef says that the entry rt of f is not in inside, or is an inlined item that uses one that is not.
func (e *emitter) outsideRef(f *frame, rt int, inside map[int]bool) bool {
	switch r := f.q.RTable[rt-1]; {
	case !inside[rt]:
		return true
	case r.Kind == analyze.RTESubquery:
		if m, _ := e.lateralMode(f, rt); m == lateralInline {
			return e.usesOutside(f, r.Subquery, inside)
		}
	}
	return false
}

// leftSpineKeeps says that the join n has only inner and left joins on its left spine, so that A x n is the same as
// the joins of n written after A without parentheses.
func leftSpineKeeps(n analyze.JoinNode) bool {
	for {
		j, ok := n.(*analyze.JoinExpr)
		if !ok {
			return true
		}
		if j.JoinType != analyze.JoinInner && j.JoinType != analyze.JoinLeft {
			return false
		}
		n = j.Larg
	}
}

// queryLevelRefs calls add with the range table entry of each Var in q, depth levels below the query in question, that
// names the entry of a query at that level, which a Var that has LevelsUp = depth does.
func queryLevelRefs(q *analyze.Query, depth int, add func(rt int)) {
	for _, x := range queryExprs(q) {
		exprLevelRefs(x, depth, add)
	}
	for _, cte := range q.CTEList {
		queryLevelRefs(cte.Query, depth+1, add)
	}
	for _, rte := range q.RTable {
		if rte.Kind == analyze.RTESubquery {
			queryLevelRefs(rte.Subquery, depth+1, add)
		}
	}
}

func exprLevelRefs(x analyze.Expr, depth int, add func(rt int)) {
	analyze.Walk(x, func(n analyze.Expr) bool {
		switch n := n.(type) {
		case *analyze.Var:
			if int(n.LevelsUp) == depth {
				add(n.RT)
			}
		case *analyze.SubLink:
			queryLevelRefs(n.Subselect, depth+1, add)
		}
		return true
	})
}

// rowSet is the LATERAL sub-select idx of f as the table function srf_rows<K>, which SQLite calls again for each row of
// the items before it: the argument is the BLOB (helper -32) that holds every row the sub-select gives for that row,
// and no row is 0. The sub-select is written as the scalar sub-select of that argument, in the order that it gives its
// rows. Its columns c1 to cN are the columns of the item, and the others of the tier are NULL.
func (e *emitter) rowSet(f *frame, idx int, alias string) (string, error) {
	sub := f.q.RTable[idx-1].Subquery
	if f.joinsAbove(idx) == joinRight {
		return "", unsupported("LATERAL under a RIGHT or FULL JOIN")
	}
	var cols []string
	for _, te := range sub.TargetList {
		if te.ResJunk {
			continue
		}
		if int(te.ResNo) != len(cols)+1 {
			return "", pgerr.New(pgerr.InternalError, "column %d of a LATERAL sub-select is numbered %d", len(cols)+1, te.ResNo)
		}
		cols = append(cols, colName(te.ResNo))
	}
	name := srf.RowsName(len(cols))
	if name == "" {
		return "", unsupported("a LATERAL sub-select of more than " + strconv.Itoa(srf.MaxRowCols) + " columns")
	}
	if e.fromItems == nil {
		e.fromItems = map[*analyze.Query]bool{}
	}
	e.fromItems[sub] = true
	s, err := e.query(sub)
	if err != nil {
		return "", err
	}
	agg := "(SELECT pga(" + strings.Join(append([]string{strconv.Itoa(pgfunc.HelperRowSet)}, cols...), ", ") + ") FROM (" + s + "))"
	return "temp." + name + "(COALESCE(" + agg + ", 0))" + alias, nil
}

// inlinable says that a sub-select is a row of expressions: no FROM, no WHERE, and nothing that
// aggregates, sorts, limits, removes duplicates or combines.
func inlinable(q *analyze.Query) bool {
	if len(q.JoinTree.FromList) > 0 || q.JoinTree.Quals != nil || q.HasAggs || q.HavingQual != nil ||
		len(q.GroupClause) > 0 || len(q.GroupingSets) > 0 || len(q.SortClause) > 0 || len(q.DistinctClause) > 0 || q.LimitCount != nil || q.LimitOffset != nil ||
		q.SetOperations != nil || len(q.RowMarks) > 0 || q.HasWindowFuncs {
		return false
	}
	for _, te := range q.TargetList {
		if te.ResJunk || isVolatile(te.Expr) {
			return false
		}
	}
	return !q.HasTargetSRFs
}

// inlineVar is the target expression of an inlined sub-select that a Var names, written in the
// frame of the sub-select above the query of f: its Vars of one level up are those of f.
func (e *emitter) inlineVar(f *frame, rte *analyze.RangeTblEntry, att int) (string, error) {
	for _, te := range rte.Subquery.TargetList {
		if int(te.ResNo) == att {
			return e.exprAt(f, &frame{q: rte.Subquery}, te.Expr)
		}
	}
	return "", pgerr.New(pgerr.InternalError, "no expression for column %d", att)
}

// hasVolatileSubLink says that x holds a sub-SELECT that calls a volatile function. analyze.Volatility
// does not descend into the query of a SubLink (R22), so this does.
func hasVolatileSubLink(x analyze.Expr) bool {
	found := false
	analyze.Walk(x, func(n analyze.Expr) bool {
		if s, ok := n.(*analyze.SubLink); ok {
			found = found || queryVolatile(s.Subselect)
		}
		return !found
	})
	return found
}

// queryVolatile says that q, or a sub-select of it, calls a volatile function.
func queryVolatile(q *analyze.Query) bool {
	for _, x := range queryExprs(q) {
		if isVolatile(x) {
			return true
		}
	}
	for _, cte := range q.CTEList {
		if queryVolatile(cte.Query) {
			return true
		}
	}
	for _, rte := range q.RTable {
		if rte.Kind == analyze.RTESubquery && queryVolatile(rte.Subquery) {
			return true
		}
	}
	return false
}

// queryExprs are the expressions of q itself: its target list, HAVING, LIMIT and OFFSET, join
// conditions, WHERE and VALUES rows, and for an INSERT, UPDATE, DELETE or MERGE its RETURNING list and the expressions
// of ON CONFLICT or of the actions and the join condition of a MERGE. The sub-selects in its range table are not included.
func queryExprs(q *analyze.Query) []analyze.Expr {
	var xs []analyze.Expr
	for _, te := range q.TargetList {
		xs = append(xs, te.Expr)
	}
	xs = append(xs, q.HavingQual, q.LimitCount, q.LimitOffset, q.JoinTree.Quals)
	for _, te := range q.ReturningList {
		xs = append(xs, te.Expr)
	}
	if oc := q.OnConflict; oc != nil {
		for _, te := range oc.Set {
			xs = append(xs, te.Expr)
		}
		xs = append(xs, oc.Where, oc.ArbiterWhere)
	}
	for _, a := range q.MergeActionList {
		xs = append(xs, a.Qual)
		for _, te := range a.TargetList {
			xs = append(xs, te.Expr)
		}
	}
	xs = append(xs, q.MergeJoinCondition)
	for _, wc := range q.WindowClause {
		xs = append(xs, wc.StartOffset, wc.EndOffset)
	}
	var join func(n analyze.JoinNode)
	join = func(n analyze.JoinNode) {
		if j, ok := n.(*analyze.JoinExpr); ok {
			xs = append(xs, j.Quals)
			join(j.Larg)
			join(j.Rarg)
		}
	}
	for _, n := range q.JoinTree.FromList {
		join(n)
	}
	for _, rte := range q.RTable {
		for _, row := range rte.ValuesLists {
			xs = append(xs, row...)
		}
		xs = append(xs, rte.Funcs...)
	}
	return slices.DeleteFunc(xs, func(x analyze.Expr) bool { return x == nil })
}

// exprOutsideRefs says that x, at depth levels below the query in question, uses a column of a query
// above that one.
func exprOutsideRefs(x analyze.Expr, depth int) bool {
	found := false
	analyze.Walk(x, func(n analyze.Expr) bool {
		switch n := n.(type) {
		case *analyze.Var:
			found = found || n.LevelsUp > depth
		case *analyze.Aggref:
			found = found || n.LevelsUp > depth
		case *analyze.SubLink:
			found = found || outsideRefs(n.Subselect, depth+1)
		}
		return !found
	})
	return found
}

// outsideRefs says that q, depth levels below the query in question, uses a column of a query above
// that one.
func outsideRefs(q *analyze.Query, depth int) bool {
	for _, x := range queryExprs(q) {
		if exprOutsideRefs(x, depth) {
			return true
		}
	}
	for _, cte := range q.CTEList {
		if outsideRefs(cte.Query, depth+1) {
			return true
		}
	}
	for _, rte := range q.RTable {
		if rte.Kind == analyze.RTESubquery && outsideRefs(rte.Subquery, depth+1) {
			return true
		}
	}
	return false
}
