package rewrite

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
)

// varKey is a column of the query of frame f: the range table entry and attribute that a Var names once its
// LevelsUp has been followed to f.
type varKey struct {
	f   *frame
	rt  int
	att int16
}

// initPlans are the sub-selects of a RETURNING list that read one of the tables rels, the target and those that its
// foreign key actions change (changes), and are evaluated before the write (R21); steps are the Materialize steps
// that evaluate them, in order.
type initPlans struct {
	rels  map[uint32]bool
	steps []Step
}

// worklist is the temporary table of an UPDATE ... FROM or DELETE ... USING with RETURNING (plan WP2.6, Part D):
// the rowid of each target row that the statement changes, once however often the join finds it, and the
// columns of the other FROM items that SET and RETURNING read. Columns v1 to v<first> are values that the
// statement computes before it writes; the columns after them are the Vars of frame that its expressions
// name, which the emitter replaces by w.v<n> while the worklist is e.work.
type worklist struct {
	name   string // temp table name, private to the connection and dropped at the end of the statement: e.tempName("w1")
	frame  *frame
	target int // range table index of the result relation
	first  int
	vars   []*analyze.Var
	// rowid, if not empty, is the rowid of the table that a native DELETE ... RETURNING deletes from: the list
	// is in the statement itself, and a column of the worklist is a sub-select on that row.
	rowid string
}

func (w *worklist) tableName() string { return w.name }

// column is the text of v, a column of a FROM item of the statement: a column of the worklist, which takes it
// in if it has not got it.
func (w *worklist) column(v *analyze.Var) string {
	n := 0
	for i, c := range w.vars {
		if c.RT == v.RT && c.Att == v.Att {
			n = i + 1
		}
	}
	if n == 0 {
		c := *v
		c.LevelsUp = 0
		w.vars = append(w.vars, &c)
		n = len(w.vars)
	}
	name := "v" + strconv.Itoa(w.first+n)
	if w.rowid != "" {
		return "(SELECT " + name + " FROM temp." + w.tableName() + " WHERE rid = " + w.rowid + ")"
	}
	return "w." + name
}

// scoped runs emit with an argument list of its own and returns the arguments that the text it emitted
// binds: the SQL of each step of a plan counts its parameters from ?1.
func (e *emitter) scoped(emit func() error) ([]ArgRef, error) {
	saved, savedBase := e.args, e.base
	e.args, e.base = nil, 0
	err := emit()
	args := e.args
	e.args, e.base = saved, savedBase
	return args, err
}

// scopedFrom is scoped for a text that has base parameters of its own before the extern ones: its ?n start at base+1.
func (e *emitter) scopedFrom(base int, emit func() error) ([]ArgRef, error) {
	saved := e.args
	e.args = nil
	savedBase := e.base
	e.base = base
	err := emit()
	args := e.args
	e.args, e.base = saved, savedBase
	return args, err
}

// targetColumns are the columns of the target rel of the statement q of frame f, as t<oid>.c<n>.
func (e *emitter) targetColumns(q *analyze.Query, f *frame, rel *catalog.Class) (map[varKey]string, error) {
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	m := make(map[varKey]string, len(attrs))
	for _, a := range attrs {
		m[varKey{f, q.ResultRelation, a.Num}] = catalog.PhysTable(rel) + "." + catalog.PhysColumn(rel, a)
	}
	return m, nil
}

// returning emits the RETURNING list of q, a statement of frame f on the table rel. R4: the columns of the
// target are t<oid>.c<n>, because the RETURNING of SQLite sees the table by its name only, and a bare name
// would be taken by a sub-select that has the column too. R21: a sub-select that reads the target, or a table that its foreign key actions change, is PostgreSQL's
// InitPlan, evaluated once on the table as the statement found it; here it is a Materialize step of pre, run
// before the write, and the list reads its value. If it uses the returned row, SQLite would give it the table
// as the statement has changed it so far: 0A000.
func (e *emitter) returning(q *analyze.Query, f *frame, rel *catalog.Class) (xs []string, pre []Step, err error) {
	if e.subst, err = e.targetColumns(q, f, rel); err != nil {
		return nil, nil, err
	}
	p := &initPlans{rels: map[uint32]bool{}}
	e.initPlans = p
	defer func() { e.subst, e.initPlans = nil, nil }()
	if err = e.changes(q, q.CommandType == analyze.CmdDelete, p.rels); err != nil {
		return nil, nil, err
	}
	exprs := make([]analyze.Expr, len(q.ReturningList))
	for i, te := range q.ReturningList {
		exprs[i] = te.Expr
	}
	xs, err = e.exprs(exprs)
	return xs, p.steps, err
}

// returningClause is " RETURNING <list>" for a statement of SQLite that has RETURNING natively, "" for one
// without it.
func (e *emitter) returningClause(q *analyze.Query, f *frame, rel *catalog.Class) (string, []Step, error) {
	if len(q.ReturningList) == 0 {
		return "", nil, nil
	}
	xs, pre, err := e.returning(q, f, rel)
	if err != nil {
		return "", nil, err
	}
	return " RETURNING " + strings.Join(xs, ", "), pre, nil
}

// initPlan is the sub-select x of a RETURNING list, evaluated by a Materialize step before the write. A
// sub-select that uses the returned row is 0A000. The step holds the rows of the sub-select, and the statement
// tests them as it would test the sub-select (the test expression of ANY may use the returned row, which is
// evaluated by the statement, over the rows as they were). Only what the test can need is kept: one row for EXISTS,
// two for a scalar sub-select, whose second row is 21000 where the statement projects it and not before, so that a
// statement that writes no row raises nothing (as PostgreSQL's InitPlan, evaluated on first use, ExecSetParamPlan,
// nodeSubplan.c:1085). A volatile function in the sub-select is called at the step, whether or not the statement
// uses its value.
func (e *emitter) initPlan(x *analyze.SubLink) (string, error) {
	if outsideRefs(x.Subselect, 0) {
		return "", unsupported("RETURNING subquery over the target table")
	}
	p := e.initPlans
	name := e.tempName("i" + strconv.Itoa(len(p.steps)+1))
	e.initPlans = nil
	var text string
	args, err := e.scoped(func() (err error) {
		text, err = e.query(x.Subselect)
		return err
	})
	e.initPlans = p
	if err != nil {
		return "", err
	}
	switch x.Kind {
	case analyze.SubLinkExists:
		text = "SELECT * FROM (" + text + ") LIMIT 1"
	case analyze.SubLinkExpr, analyze.SubLinkRowCompare:
		text = "SELECT * FROM (" + text + ") LIMIT 2"
	}
	p.steps = append(p.steps, Materialize{SQL: text, Args: args, Into: name})
	if e.subRows == nil {
		e.subRows = map[*analyze.Query]string{}
	}
	e.subRows[x.Subselect] = "SELECT * FROM temp." + name
	return e.subLink(x)
}

// subSelect is the text of the sub-select of a sub-link: its rows, as initPlan has them if it has.
func (e *emitter) subSelect(s *analyze.SubLink) (string, error) {
	if t, ok := e.subRows[s.Subselect]; ok {
		return t, nil
	}
	return e.query(s.Subselect)
}

// write is the steps of an INSERT, UPDATE or DELETE that is one statement of SQLite: the evaluation of the
// sub-selects of RETURNING, then the statement. A statement with RETURNING sends its rows, and its tag counts them.
func (e *emitter) write(pre []Step, sql string, returns bool) []Step {
	return append(pre, ExecSQL{SQL: sql, Args: e.args, Returns: returns, Counts: true})
}

// workStep is the Materialize of the worklist w of the statement q of frame f: the rowid of the target in the
// full join, the values that set computes, then the columns that w has taken. It runs last in the emitter, once w
// is complete.
func (e *emitter) workStep(q *analyze.Query, f *frame, w *worklist, set []analyze.Expr) (Materialize, error) {
	var sql, cols string
	args, err := e.scoped(func() error {
		from, where, err := e.fromWhere(q, f)
		if err != nil {
			return err
		}
		sql = "SELECT r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.ResultRelation) + ".rowid AS rid"
		cols = "rid INTEGER PRIMARY KEY"
		xs, err := e.exprs(set)
		if err != nil {
			return err
		}
		for i, x := range xs {
			sql += ", " + x + " AS v" + strconv.Itoa(i+1)
			cols += ", v" + strconv.Itoa(i+1)
		}
		for i, v := range w.vars {
			x, err := e.expr(v)
			if err != nil {
				return err
			}
			n := strconv.Itoa(w.first + i + 1)
			sql += ", " + x + " AS v" + n
			cols += ", v" + n
		}
		sql += " FROM " + from
		if where != "" {
			sql += " WHERE " + where
		}
		return nil
	})
	return Materialize{SQL: sql, Args: args, Into: w.tableName(), Cols: cols}, err
}

// workSelect is the SELECT of RETURNING list xs over the rows of the worklist and the target table, in rowid order.
func (e *emitter) workSelect(table string, xs []string) string {
	return "SELECT " + strings.Join(xs, ", ") + " FROM temp." + e.tempName("w1") + " AS w CROSS JOIN " + table +
		" ON " + table + ".rowid = w.rid ORDER BY w.rid"
}
