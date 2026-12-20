package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// insertCol is one entry of the column list of an INSERT, or one target of an UPDATE, a ResTarget: the
// column's name, its attribute number and the location of the name, -1 for the default list.
type insertCol struct {
	name  string
	attno int
	loc   int
	// indirection is the first subscript or field name when the entry names an array element or a
	// subfield, not the whole column; nil otherwise.
	indirection nodes.Node
}

// transformInsertStmt is transformInsertStmt (analyze.c:633).
func (p *pstate) transformInsertStmt(s *nodes.InsertStmt) (*Query, error) {
	q := &Query{CommandType: CmdInsert}
	if err := p.withClause(q, s.WithClause); err != nil {
		return nil, err
	}
	q.Override = byte(s.Override)

	var sel *nodes.SelectStmt
	if s.SelectStmt != nil {
		var ok bool
		if sel, ok = s.SelectStmt.(*nodes.SelectStmt); !ok {
			return nil, p.unsupported(-1, "%T", s.SelectStmt)
		}
	}
	// A VALUES list with ORDER BY, LIMIT, FOR UPDATE or WITH is a general SELECT.
	isGeneralSelect := sel != nil && (p.source != nil || sel.ValuesLists == nil || sel.SortClause != nil || sel.LimitOffset != nil ||
		sel.LimitCount != nil || sel.LockingClause != nil || sel.WithClause != nil)

	// setTargetTable: the target is in the range table, not in the join list or the namespace.
	target, err := p.addRelation(s.Relation, false, false)
	if err != nil {
		return nil, err
	}
	if err := p.checkTargetKind(target, s.Relation); err != nil {
		return nil, err
	}
	q.ResultRelation = target.RTIndex
	icols, err := p.checkInsertTargets(s.Cols, target, s.Relation.Relname)
	if err != nil {
		return nil, err
	}

	var exprs []Expr
	switch {
	case sel == nil:
		// INSERT ... DEFAULT VALUES: no target entries, every column is defaulted.
	case isGeneralSelect:
		if exprs, err = p.insertSelect(sel, s.Cols != nil, icols, target); err != nil {
			return nil, err
		}
	case len(sel.ValuesLists.Items) > 1:
		if exprs, err = p.insertValuesRows(sel, s.Cols != nil, icols, target); err != nil {
			return nil, err
		}
	default:
		// A single row is the target list itself, as in a SELECT without FROM.
		if exprs, err = p.transformExpressionList(sel.ValuesLists.Items[0].(*nodes.List), ExprKindValuesSingle, true); err != nil {
			return nil, err
		}
		if exprs, err = p.transformInsertRow(exprs, s.Cols != nil, icols, target); err != nil {
			return nil, err
		}
	}
	for i, e := range exprs {
		q.TargetList = append(q.TargetList, &TargetEntry{Expr: e, ResNo: int16(icols[i].attno), ResName: icols[i].name})
	}

	if s.OnConflictClause != nil || s.ReturningList != nil {
		// The namespace is the target alone, without what a sub-SELECT or a VALUES list added.
		p.sc.Items = []*ScopeItem{target}
	}
	if s.OnConflictClause != nil {
		if q.OnConflict, err = p.transformOnConflictClause(s.OnConflictClause, target, s.Relation.Relname); err != nil {
			return nil, err
		}
	}
	if s.ReturningList != nil {
		if err := p.transformReturningClause(q, s.ReturningList, s.ReturningOptions, target, ExprKindReturning); err != nil {
			return nil, err
		}
	}
	for _, item := range p.sc.All {
		q.RTable = append(q.RTable, item.RTE)
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist}
	q.HasSubLinks = p.hasSubLinks
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	if q.OnConflict != nil {
		if err := p.checkAssignedOnce(q.OnConflict.Set); err != nil {
			return nil, err
		}
	}
	return q, nil
}

// insertSelect is the general SELECT branch of transformInsertStmt: the source is a subquery entry
// named *SELECT*, in the join list but not the namespace, and the expressions are Vars of its
// columns.
func (p *pstate) insertSelect(sel *nodes.SelectStmt, hasCols bool, icols []insertCol, target *ScopeItem) ([]Expr, error) {
	// The source is a query of its own, a level below this one, that keeps unknown-type outputs
	// to coerce them to the target column. The target, in the range table of this level, is not in
	// the namespace, so a reference to it is the error of a table missing from FROM.
	sub, err := p.source, error(nil)
	if sub == nil {
		sub, err = p.subAnalyzeUnknowns(sel, false)
	}
	if err != nil {
		return nil, err
	}
	item, err := p.addSubquery(sub, &Alias{Name: "*SELECT*"}, false, false)
	if err != nil {
		return nil, err
	}
	p.joinlist = append(p.joinlist, &RangeTblRef{RTIndex: item.RTIndex})

	// An unknown-type constant or parameter is copied up as it is, so that coercing it to the
	// column's type has the effect of a literal; the other outputs are Vars of the subquery.
	var exprs []Expr
	i := 0
	for _, te := range sub.TargetList {
		if te.ResJunk {
			continue
		}
		switch te.Expr.(type) {
		case *Const, *Param:
			if ExprType(te.Expr) == pgoid.UNKNOWNOID {
				exprs = append(exprs, te.Expr)
				i++
				continue
			}
		}
		exprs = append(exprs, p.varFromCol(item, &item.Cols[i], 0, ExprLocation(te.Expr)))
		i++
	}
	return p.transformInsertRow(exprs, hasCols, icols, target)
}

// insertValuesRows is the branch of transformInsertStmt for a VALUES list of several rows: a VALUES
// entry holds the rows, coerced to the types of the target columns, and the expressions are Vars of
// its columns.
func (p *pstate) insertValuesRows(sel *nodes.SelectStmt, hasCols bool, icols []insertCol, target *ScopeItem) ([]Expr, error) {
	var rows [][]Expr
	for _, row := range sel.ValuesLists.Items {
		exprs, err := p.transformExpressionList(row.(*nodes.List), ExprKindValues, true)
		if err != nil {
			return nil, err
		}
		// The length after "*" is expanded.
		if rows != nil && len(exprs) != len(rows[0]) {
			return nil, p.errAt(pgerr.SyntaxError, listLocation(exprs), "VALUES lists must all be the same length")
		}
		if exprs, err = p.transformInsertRow(exprs, hasCols, icols, target); err != nil {
			return nil, err
		}
		// The collations are assigned in each row alone, not across the rows.
		for _, e := range exprs {
			if err := p.assignExprCollations(e); err != nil {
				return nil, err
			}
		}
		rows = append(rows, exprs)
	}
	// Every expression has the type of its target column, so the first row gives the column types.
	var types []uint32
	var mods []int32
	var colls []uint32
	for _, e := range rows[0] {
		types = append(types, ExprType(e))
		mods = append(mods, ExprTypMod(e))
		colls = append(colls, 0)
	}
	item := p.addValues(rows, types, mods, colls, true)
	p.joinlist = append(p.joinlist, &RangeTblRef{RTIndex: item.RTIndex})
	var exprs []Expr
	for i := range item.Cols {
		exprs = append(exprs, p.varFromCol(item, &item.Cols[i], 0, -1))
	}
	return p.transformInsertRow(exprs, hasCols, icols, target)
}

// checkInsertTargets is checkInsertTargets (parse_target.c:1017): the columns an INSERT assigns,
// the user's list checked against the target relation, named relname, or all the columns that are
// not dropped.
func (p *pstate) checkInsertTargets(cols *nodes.List, target *ScopeItem, relname string) ([]insertCol, error) {
	var icols []insertCol
	if cols == nil {
		for i, c := range target.Cols {
			if !c.Dropped {
				icols = append(icols, insertCol{name: c.Name, attno: i + 1, loc: -1})
			}
		}
		return icols, nil
	}
	whole, partial := map[int]bool{}, map[int]bool{}
	for _, n := range cols.Items {
		rt := n.(*nodes.ResTarget)
		attno := 0
		for i, c := range target.Cols {
			if !c.Dropped && c.Name == rt.Name {
				attno = i + 1
				break
			}
		}
		if attno == 0 {
			return nil, p.errAt(pgerr.UndefinedColumn, rt.Loc.Start, "column \"%s\" of relation \"%s\" does not exist", rt.Name, relname)
		}
		// Only whole columns are duplicates of each other: col.a and col.b are fine.
		if rt.Indirection == nil {
			if whole[attno] || partial[attno] {
				return nil, p.errAt(pgerr.DuplicateColumn, rt.Loc.Start, "column \"%s\" specified more than once", rt.Name)
			}
			whole[attno] = true
		} else {
			if whole[attno] {
				return nil, p.errAt(pgerr.DuplicateColumn, rt.Loc.Start, "column \"%s\" specified more than once", rt.Name)
			}
			partial[attno] = true
		}
		icols = append(icols, insertCol{name: rt.Name, attno: attno, loc: rt.Loc.Start, indirection: firstIndirection(rt.Indirection)})
	}
	return icols, nil
}

// transformInsertRow is transformInsertRow (analyze.c:1060): the expressions of one row, as many as
// the columns or, without a column list, fewer, each assigned to its column. The hint of the error for a row expression
// is that of count_rowexpr_columns (analyze.c:1353).
func (p *pstate) transformInsertRow(exprs []Expr, hasCols bool, icols []insertCol, target *ScopeItem) ([]Expr, error) {
	if len(exprs) > len(icols) {
		return nil, p.errAt(pgerr.SyntaxError, ExprLocation(exprs[len(icols)]), "INSERT has more expressions than target columns")
	}
	if hasCols && len(exprs) < len(icols) {
		pe := p.errAt(pgerr.SyntaxError, icols[len(exprs)].loc, "INSERT has more target columns than expressions")
		if len(exprs) == 1 && p.countRowexprColumns(exprs[0]) == len(icols) {
			pe.Hint = "The insertion source is a row expression containing the same number of columns expected by the INSERT. Did you accidentally use extra parentheses?"
		}
		return nil, pe
	}
	res := make([]Expr, len(exprs))
	for i, e := range exprs {
		var err error
		if res[i], err = p.transformAssignedExpr(e, icols[i], &target.Cols[icols[i].attno-1]); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// countRowexprColumns is count_rowexpr_columns (analyze.c:1353): the number of columns of a ROW
// expression, or of a RECORD column of a sub-SELECT whose output is one, else -1.
func (p *pstate) countRowexprColumns(e Expr) int {
	switch e := e.(type) {
	case *RowExpr:
		return len(e.Args)
	case *Var:
		if e.Att > 0 && e.Type == pgoid.RECORDOID && e.LevelsUp == 0 && e.RT >= 1 && e.RT <= len(p.sc.All) {
			if rte := p.sc.All[e.RT-1].RTE; rte.Kind == RTESubquery {
				for _, te := range rte.Subquery.TargetList {
					if te.ResNo == e.Att {
						if row, ok := te.Expr.(*RowExpr); ok && !te.ResJunk {
							return len(row.Args)
						}
						break
					}
				}
			}
		}
	}
	return -1
}

// firstIndirection is the first subscript or field name of a target column, nil for none.
func firstIndirection(l *nodes.List) nodes.Node {
	if l == nil || len(l.Items) == 0 {
		return nil
	}
	return l.Items[0]
}

// checkTargetKind refuses a target that PostgreSQL's rewriter or executor would have to handle: a
// view (WP5.4, WP6.4), a materialized view or a foreign table.
func (p *pstate) checkTargetKind(target *ScopeItem, rv *nodes.RangeVar) error {
	switch target.RTE.RelKind {
	case 'v':
		return p.unsupported(rv.Loc.Start, "changing the view \"%s\"", rv.Relname)
	case 'm':
		return p.unsupported(rv.Loc.Start, "changing the materialized view \"%s\"", rv.Relname)
	case 'f':
		return p.unsupported(rv.Loc.Start, "changing the foreign table \"%s\"", rv.Relname)
	}
	return nil
}

// transformAssignedExpr is transformAssignedExpr (parse_target.c:455): the expression of a column,
// coerced to the column's type as in an assignment. A DEFAULT takes the column's type, typmod and
// collation. A subfield or an array element of the column is 0A000.
func (p *pstate) transformAssignedExpr(e Expr, col insertCol, att *ScopeCol) (Expr, error) {
	if def, ok := e.(*SetToDefault); ok {
		def.Type, def.TypMod, def.Coll = att.Type, att.TypMod, att.Coll
		if _, ok := col.indirection.(*nodes.A_Indices); ok {
			return nil, p.errAt(pgerr.FeatureNotSupported, col.loc, "cannot set an array element to DEFAULT")
		} else if col.indirection != nil {
			return nil, p.errAt(pgerr.FeatureNotSupported, col.loc, "cannot set a subfield to DEFAULT")
		}
	}
	if col.indirection != nil {
		return nil, p.unsupported(col.loc, "an indirection in a target column")
	}
	r, err := p.coerceToTargetType(e, ExprType(e), att.Type, att.TypMod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		have, err := p.typeName(ExprType(e))
		if err != nil {
			return nil, err
		}
		want, err := p.typeName(att.Type)
		if err != nil {
			return nil, err
		}
		pe := p.errAt(pgerr.DatatypeMismatch, ExprLocation(e), "column \"%s\" is of type %s but expression is of type %s", col.name, want, have)
		pe.Hint = "You will need to rewrite or cast the expression."
		return nil, pe
	}
	if err := p.fenceComposite(r, att.Type, ExprLocation(e)); err != nil {
		return nil, err
	}
	return r, nil
}

// fenceComposite refuses the expression r, which is coerced to the type typ of a table column, unless it is a NULL
// constant, a DEFAULT, or the type is not a composite one: a table does not store a composite value yet. An
// expression that reads a column of a query may give NULL, so the rewriter checks its value when the statement runs.
func (p *pstate) fenceComposite(r Expr, typ uint32, loc int) error {
	switch c := r.(type) {
	case *Const:
		if c.IsNull {
			return nil
		}
	case *SetToDefault:
		return nil
	}
	if containsVars(r) {
		return nil
	}
	if comp, err := p.isCompositeType(typ); err != nil {
		return err
	} else if comp {
		return p.unsupported(loc, "storing a composite value in a table column")
	}
	return nil
}

// isCompositeType says that oid is a composite type or an array of one, whose values a table column cannot hold yet.
func (p *pstate) isCompositeType(oid uint32) (bool, error) {
	t, err := p.Cat.Type(p.ctx, oid)
	if err != nil || t == nil {
		return false, err
	}
	if t.Category == 'A' && t.Elem != 0 {
		if t, err = p.Cat.Type(p.ctx, t.Elem); err != nil || t == nil {
			return false, err
		}
	}
	return t.Typtype == 'c', nil
}

// transformDMLSource is the part of transformUpdateStmt and transformDeleteStmt (analyze.c:2478,
// 553) that builds the range table and the join tree: setTargetTable with the target in the join list
// and the namespace, then FROM or USING, which cannot see the target, then WHERE. It returns the
// target and the condition.
func (p *pstate) transformDMLSource(rv *nodes.RangeVar, from *nodes.List, where nodes.Node) (*ScopeItem, Expr, error) {
	target, err := p.addRelation(rv, rv.Inh, false)
	if err != nil {
		return nil, nil, err
	}
	if err := p.checkTargetKind(target, rv); err != nil {
		return nil, nil, err
	}
	p.joinlist = append(p.joinlist, &RangeTblRef{RTIndex: target.RTIndex})
	p.sc.Items = append(p.sc.Items, target)
	p.target = target

	// A sub-SELECT in FROM cannot refer to the target, even with LATERAL.
	target.LateralOnly, target.LateralOK = true, false
	if err := p.transformFromClause(from); err != nil {
		return nil, nil, err
	}
	target.LateralOnly, target.LateralOK = false, true

	if c, ok := where.(*nodes.CurrentOfExpr); ok {
		return nil, nil, p.unsupported(c.Loc.Start, "WHERE CURRENT OF")
	}
	qual, err := p.transformWhereClause(where, ExprKindWhere, "WHERE")
	return target, qual, err
}

// transformDeleteStmt is transformDeleteStmt (analyze.c:553). An aggregate in the
// query is an error before it gets to parseCheckAggregates, so that is not called.
func (p *pstate) transformDeleteStmt(s *nodes.DeleteStmt) (*Query, error) {
	q := &Query{CommandType: CmdDelete}
	if err := p.withClause(q, s.WithClause); err != nil {
		return nil, err
	}
	target, qual, err := p.transformDMLSource(s.Relation, s.UsingClause, s.WhereClause)
	if err != nil {
		return nil, err
	}
	q.ResultRelation = target.RTIndex
	if s.ReturningList != nil {
		if err := p.transformReturningClause(q, s.ReturningList, s.ReturningOptions, target, ExprKindReturning); err != nil {
			return nil, err
		}
	}
	for _, item := range p.sc.All {
		q.RTable = append(q.RTable, item.RTE)
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist, Quals: qual}
	q.HasSubLinks = p.hasSubLinks
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	return q, nil
}

// transformUpdateStmt is transformUpdateStmt (analyze.c:2478). The rewriter's check
// that no column is assigned twice is made at the end.
func (p *pstate) transformUpdateStmt(s *nodes.UpdateStmt) (*Query, error) {
	q := &Query{CommandType: CmdUpdate}
	if err := p.withClause(q, s.WithClause); err != nil {
		return nil, err
	}
	target, qual, err := p.transformDMLSource(s.Relation, s.FromClause, s.WhereClause)
	if err != nil {
		return nil, err
	}
	q.ResultRelation = target.RTIndex
	if s.ReturningList != nil {
		if err := p.transformReturningClause(q, s.ReturningList, s.ReturningOptions, target, ExprKindReturning); err != nil {
			return nil, err
		}
	}
	if q.TargetList, err = p.transformUpdateTargetList(s.TargetList, target, s.Relation.Relname); err != nil {
		return nil, err
	}
	for _, item := range p.sc.All {
		q.RTable = append(q.RTable, item.RTE)
	}
	q.JoinTree = &FromExpr{FromList: p.joinlist, Quals: qual}
	q.HasSubLinks = p.hasSubLinks
	if err := p.assignQueryCollations(q); err != nil {
		return nil, err
	}
	if err := p.checkAssignedOnce(q.TargetList); err != nil {
		return nil, err
	}
	return q, nil
}

// checkAssignedOnce is the check of rewriteTargetListIU, process_matched_tle, that no column is assigned twice by the
// SET list tl. A column can only be assigned whole, as a subfield or an element is 0A000, so any two are an error.
func (p *pstate) checkAssignedOnce(tl []*TargetEntry) error {
	assigned := map[int16]bool{}
	for _, te := range tl {
		if assigned[te.ResNo] {
			return p.errAt(pgerr.SyntaxError, -1, "multiple assignments to same column \"%s\"", te.ResName)
		}
		assigned[te.ResNo] = true
	}
	return nil
}

// transformUpdateTargetList is transformUpdateTargetList (analyze.c:2552): the SET items of an UPDATE
// of the relation named relname. The expressions are analyzed first, as transformTargetList does for
// the kind UpdateSource: "*" is not expanded, DEFAULT is kept, and the items of a multiple
// assignment are taken from its source. Then each is assigned to its column.
func (p *pstate) transformUpdateTargetList(list *nodes.List, target *ScopeItem, relname string) ([]*TargetEntry, error) {
	saved := p.kind
	p.kind = ExprKindUpdateSource
	defer func() { p.kind = saved }()

	var tl []*TargetEntry
	var row []Expr
	for _, n := range list.Items {
		res := n.(*nodes.ResTarget)
		var e Expr
		var err error
		switch v := res.Val.(type) {
		case *nodes.SetToDefault:
			e = &SetToDefault{Loc: v.Loc.Start}
		case *nodes.MultiAssignRef:
			// The source is analyzed with its first item, and the others take theirs from it.
			if v.Colno == 1 {
				if row, err = p.transformMultiAssignSource(v); err != nil {
					return nil, err
				}
			}
			e = row[v.Colno-1]
		default:
			e, err = p.transformExpr(res.Val)
		}
		if err != nil {
			return nil, err
		}
		tl = append(tl, &TargetEntry{Expr: e, ResNo: p.nextResNo})
		p.nextResNo++
	}

	for i, te := range tl {
		res := list.Items[i].(*nodes.ResTarget)
		attno := 0
		for j, c := range target.Cols {
			if !c.Dropped && c.Name == res.Name {
				attno = j + 1
				break
			}
		}
		if sys, _ := systemColumn(res.Name); attno == 0 && sys != 0 {
			return nil, p.errAt(pgerr.FeatureNotSupported, res.Loc.Start, "cannot assign to system column \"%s\"", res.Name)
		}
		if attno == 0 {
			e := p.errAt(pgerr.UndefinedColumn, res.Loc.Start, "column \"%s\" of relation \"%s\" does not exist", res.Name, relname)
			if res.Indirection != nil && res.Name == target.Name {
				e.Hint = "SET target columns cannot be qualified with the relation name."
			}
			return nil, e
		}
		var err error
		col := insertCol{name: res.Name, attno: attno, loc: res.Loc.Start, indirection: firstIndirection(res.Indirection)}
		if te.Expr, err = p.transformAssignedExpr(te.Expr, col, &target.Cols[attno-1]); err != nil {
			return nil, err
		}
		te.ResNo, te.ResName = int16(attno), res.Name
	}
	return tl, nil
}

// transformMultiAssignSource is the first-column part of transformMultiAssignRef (parse_expr.c:1494):
// the items of the source of SET (a, b) = source, which must be a ROW or a parenthesized list. A
// sub-SELECT as the source is 0A000.
func (p *pstate) transformMultiAssignSource(m *nodes.MultiAssignRef) ([]Expr, error) {
	switch src := m.Source.(type) {
	case *nodes.SubLink:
		if nodes.SubLinkType(src.SubLinkType) == nodes.EXPR_SUBLINK {
			return nil, p.unsupported(src.Loc.Start, "SET (...) = (SELECT ...)")
		}
	case *nodes.RowExpr:
		exprs, err := p.transformExpressionList(src.Args, ExprKindUpdateSource, true)
		if err != nil {
			return nil, err
		}
		if len(exprs) != m.Ncolumns {
			return nil, p.errAt(pgerr.SyntaxError, src.Loc.Start, "number of columns does not match number of values")
		}
		return exprs, nil
	}
	return nil, p.errAt(pgerr.FeatureNotSupported, rawLoc(m.Source), "source for a multiple-column UPDATE item must be a sub-SELECT or ROW() expression")
}

// addNSItemForReturning is addNSItemForReturning (analyze.c:2635): the item for the OLD or NEW alias
// of RETURNING, returning type rt. It is of the entry of the target and has its columns, and only
// its name can be used: the "*" of a list does not take its columns.
func (p *pstate) addNSItemForReturning(target *ScopeItem, alias string, rt byte) {
	p.sc.Items = append(p.sc.Items, &ScopeItem{Name: alias, RTIndex: target.RTIndex, RelID: target.RelID, Aliased: target.Aliased,
		Cols: slices.Clone(target.Cols), RelVisible: true, LateralOK: true, RTE: target.RTE, ReturningType: rt})
}

// transformReturningClause is transformReturningClause (analyze.c:2686): the RETURNING list of q, with
// the OLD and NEW aliases that its options name, or "old" and "new" unless a relation of that name
// is in scope. The list is numbered from 1 and analyzed as a SELECT list of the kind, ExprKindReturning or, for a
// MERGE, ExprKindMergeReturning; the aliases are in scope for it alone.
func (p *pstate) transformReturningClause(q *Query, list, options *nodes.List, target *ScopeItem, kind ExprKind) error {
	saveNSLen := len(p.sc.Items)
	if options != nil {
		for _, n := range options.Items {
			opt := n.(*nodes.ReturningOption)
			rt, what, alias := byte(2), "NEW", &q.ReturningNewAlias
			if opt.Option == nodes.RETURNING_OPTION_OLD {
				rt, what, alias = 1, "OLD", &q.ReturningOldAlias
			}
			if *alias != "" {
				return p.errAt(pgerr.SyntaxError, opt.Loc.Start, "%s cannot be specified multiple times", what)
			}
			*alias = opt.Value
			if item, _, err := p.refnameNamespaceItem("", opt.Value, -1); err != nil {
				return err
			} else if item != nil {
				return p.errAt(pgerr.DuplicateAlias, opt.Loc.Start, "table name \"%s\" specified more than once", opt.Value)
			}
			p.addNSItemForReturning(target, opt.Value, rt)
		}
	}
	for _, d := range []struct {
		alias *string
		name  string
		rt    byte
	}{{&q.ReturningOldAlias, "old", 1}, {&q.ReturningNewAlias, "new", 2}} {
		if *d.alias != "" {
			continue
		}
		item, _, err := p.refnameNamespaceItem("", d.name, -1)
		if err != nil {
			return err
		}
		if item == nil {
			*d.alias = d.name
			p.addNSItemForReturning(target, d.name, d.rt)
		}
	}

	// The list is numbered from 1; the numbering of the main list is kept.
	saveNextResNo := p.nextResNo
	p.nextResNo = 1
	saveKind := p.kind
	p.kind = kind
	tl, err := p.transformTargetList(list)
	p.kind = saveKind
	if err != nil {
		return err
	}
	if tl == nil {
		return p.errAt(pgerr.SyntaxError, list.Items[0].(*nodes.ResTarget).Loc.Start, "RETURNING must have at least one column")
	}
	for _, te := range tl {
		p.markTargetListOrigin(te)
	}
	if p.resolveUnknowns {
		if err := p.resolveTargetListUnknowns(tl); err != nil {
			return err
		}
	}
	q.ReturningList = tl
	p.sc.Items = p.sc.Items[:saveNSLen]
	p.nextResNo = saveNextResNo
	return nil
}
