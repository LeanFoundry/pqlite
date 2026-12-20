package rewrite

import (
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// groupBranch is the grouping set that the SELECT being emitted is for. The sets are the rows of a table of
// flags, one column for each group column, 1 when the set does not group by it: a group column is read from
// the materialized input when its flag is 0, and is NULL when it is 1. none is the empty set alone, which is
// emitted apart.
type groupBranch struct {
	refs  []int    // the sort group reference of each column of the *GROUP* entry
	cols  []string // the text of each column of the *GROUP* entry: a column of the materialized input
	flags string   // the SQLite name of the table of flags
	none  bool
}

// flag is the SQLite text of the flag of column i of the *GROUP* entry: 1 when the set has no such column.
func (g *groupBranch) flag(i int) string {
	if g.none {
		return "1"
	}
	return g.flags + ".o" + strconv.Itoa(i+1)
}

// column is the text of column i of the *GROUP* entry in the rows of the set.
func (g *groupBranch) column(i int) string {
	if g.none {
		return "NULL"
	}
	return "CASE WHEN " + g.flag(i) + " = 0 THEN " + g.cols[i] + " END"
}

// groupingSets is the SQLite text of a query with grouping sets, as the columns c<resno> of every target
// entry. The input is materialized once, with the group expressions evaluated once per row and the columns
// that the aggregates read. It is joined with a table of flags that has a row for each grouping set, and
// grouped by the row and by the columns of the set, so that a set is a group of rows of the join and the
// input is read once however many sets there are. The empty set always gives one row, as an aggregate
// without GROUP BY does: for an input without rows it comes from a SELECT of its own.
func (e *emitter) groupingSets(q *analyze.Query, f *frame) (string, error) {
	sets := analyze.ExpandGroupingSets(q.GroupingSets, q.GroupDistinct, -1)
	var groupRTE *analyze.RangeTblEntry
	for _, rte := range q.RTable {
		if rte.Kind == analyze.RTEGroup {
			groupRTE = rte
		}
	}
	input := "pqgs" + strconv.Itoa(f.id)

	// The group expressions come first among the columns of the input.
	b := &groupBranch{flags: input + "_s"}
	var cols []string
	for i, sc := range q.GroupClause {
		x, err := e.inFrame(f, groupRTE.GroupExprs, i+1)
		if err != nil {
			return "", err
		}
		cols = append(cols, x+" AS g"+strconv.Itoa(i+1))
		b.refs = append(b.refs, sc.TLESortGroupRef)
		b.cols = append(b.cols, input+".g"+strconv.Itoa(i+1))
	}
	// The other columns are those that the rest of the query reads, which only aggregates may.
	vars, err := e.inputVars(q, f)
	if err != nil {
		return "", err
	}
	subst := map[varKey]string{}
	for k, v := range e.subst {
		subst[k] = v
	}
	for i, v := range vars {
		x, err := e.variable(v)
		if err != nil {
			return "", err
		}
		name := "m" + strconv.Itoa(i+1)
		cols = append(cols, x+" AS "+name)
		subst[varKey{f, v.RT, v.Att}] = input + "." + name
	}
	if len(cols) == 0 {
		cols = []string{"1 AS m0"}
	}
	from, where, err := e.fromWhere(q, f)
	if err != nil {
		return "", err
	}
	mat := "SELECT " + strings.Join(cols, ", ")
	if from != "" {
		mat += " FROM " + from
	}
	if where != "" {
		mat += " WHERE " + where
	}

	// The finest set comes first. Rows that an ORDER BY does not tell apart come out in the order of the
	// sets; PostgreSQL does not promise an order for them, and this is the one its output for ROLLUP shows.
	slices.Reverse(sets)
	names := []string{"id"}
	for i := range b.refs {
		names = append(names, "o"+strconv.Itoa(i+1))
	}
	var rows []string
	hasEmpty := false
	emptyCond := []string{"1"} // true of the rows of the table that are an empty set
	for i := range b.refs {
		emptyCond = append(emptyCond, b.flags+".o"+strconv.Itoa(i+1)+" = 1")
	}
	for i, set := range sets {
		row := []string{strconv.Itoa(i)}
		for _, ref := range b.refs {
			if slices.Contains(set, ref) {
				row = append(row, "0")
			} else {
				row = append(row, "1")
			}
		}
		rows = append(rows, "("+strings.Join(row, ", ")+")")
		hasEmpty = hasEmpty || len(set) == 0
	}

	saved := e.subst
	e.subst, f.gset = subst, b
	defer func() { e.subst, f.gset = saved, nil }()
	list, having, err := e.groupingList(q)
	if err != nil {
		return "", err
	}
	groups := []string{b.flags + ".id"}
	for i, ref := range b.refs {
		te, err := tle(q.TargetList, ref)
		if err != nil {
			return "", err
		}
		g, err := e.cmpText(analyze.ExprType(te.Expr), b.cols[i])
		if err != nil {
			return "", err
		}
		groups = append(groups, "CASE WHEN "+b.flag(i)+" = 0 THEN "+g+" END")
	}
	out := "WITH " + input + " AS MATERIALIZED (" + mat + "), " + b.flags + "(" + strings.Join(names, ", ") + ") AS (VALUES " + strings.Join(rows, ", ") + ") " +
		"SELECT " + list + " FROM " + input + ", " + b.flags + " GROUP BY " + strings.Join(groups, ", ")
	if having != "" {
		out += " HAVING " + having
	}
	if !hasEmpty {
		return out, nil
	}
	// The empty set over an input without rows: the aggregates over no rows, one row unless HAVING drops it.
	// The count makes sure of a row for a select list that has no aggregate.
	b.none = true
	list, having, err = e.groupingList(q)
	if err != nil {
		return "", err
	}
	var cs []string
	for _, te := range q.TargetList {
		cs = append(cs, colName(te.ResNo))
	}
	if len(cs) == 0 {
		cs = []string{"NULL"}
	}
	if having != "" {
		having = " HAVING " + having
	}
	// There is one such row for each empty set, so the row is joined with the empty sets of the table of flags.
	return out + " UNION ALL SELECT " + strings.Join(cs, ", ") + " FROM (SELECT " + list + ", count(*) AS cj FROM " + input + having + "), " + b.flags +
		" WHERE " + strings.Join(emptyCond, " AND ") + " AND NOT EXISTS (SELECT 1 FROM " + input + ")", nil
}

// groupingList is the select list of a SELECT of a query with grouping sets, as the columns c<resno> of the
// target entries, and its HAVING.
func (e *emitter) groupingList(q *analyze.Query) (list, having string, err error) {
	var l []string
	for _, te := range q.TargetList {
		s, err := e.expr(te.Expr)
		if err != nil {
			return "", "", err
		}
		l = append(l, s+" AS "+colName(te.ResNo))
	}
	if len(l) == 0 {
		l = []string{"NULL"}
	}
	if q.HavingQual != nil {
		if having, err = e.expr(q.HavingQual); err != nil {
			return "", "", err
		}
	}
	return strings.Join(l, ", "), having, nil
}

// inputVars are the Vars of the query level of f that its target list and HAVING read, other than the
// columns of the *GROUP* entry, once each. A whole row is 0A000, and so is a volatile aggregate argument,
// which PostgreSQL computes once per input row for all the sets.
func (e *emitter) inputVars(q *analyze.Query, f *frame) ([]*analyze.Var, error) {
	var vars []*analyze.Var
	var err error
	scan := func(x analyze.Expr) {
		analyze.WalkLevels(x, func(n analyze.Expr, sub int) bool {
			switch n := n.(type) {
			case *analyze.Var:
				if n.LevelsUp != sub || n.RT < 1 || n.RT > len(q.RTable) || q.RTable[n.RT-1].Kind == analyze.RTEGroup {
					return true
				}
				if n.Att == 0 && err == nil {
					err = unsupported("a whole-row reference with GROUPING SETS")
				}
				for _, v := range vars {
					if v.RT == n.RT && v.Att == n.Att {
						return true
					}
				}
				c := *n
				c.LevelsUp = 0
				vars = append(vars, &c)
			case *analyze.Aggref:
				if n.LevelsUp != sub || err != nil {
					return true
				}
				for _, a := range n.Args {
					if isVolatile(a.Expr) {
						err = unsupported("a volatile aggregate argument with GROUPING SETS")
					}
				}
				if n.Filter != nil && isVolatile(n.Filter) {
					err = unsupported("a volatile aggregate argument with GROUPING SETS")
				}
			}
			return true
		})
	}
	for _, te := range q.TargetList {
		scan(te.Expr)
	}
	scan(q.HavingQual)
	return vars, err
}

// groupingFunc is GROUPING (ExecEvalGroupingFunc, execExprInterp.c:4175): a bit for each argument, the
// first the highest, set when the argument is not grouped in the grouping set of the row. Outside a
// grouping sets query every argument is grouped.
func (e *emitter) groupingFunc(g *analyze.GroupingFunc) (string, error) {
	if g.LevelsUp >= len(e.frames) {
		return "", pgerr.New(pgerr.InternalError, "GROUPING refers to query level %d of %d", g.LevelsUp, len(e.frames))
	}
	f := e.frames[len(e.frames)-1-g.LevelsUp]
	var terms []string
	for k, ref := range g.Refs {
		if f.gset == nil {
			terms = append(terms, "0")
			continue
		}
		i := slices.Index(f.gset.refs, ref)
		terms = append(terms, f.gset.flag(i)+" * "+strconv.Itoa(1<<(len(g.Refs)-1-k)))
	}
	if len(terms) == 0 {
		return "0", nil
	}
	return "(" + strings.Join(terms, " + ") + ")", nil
}
