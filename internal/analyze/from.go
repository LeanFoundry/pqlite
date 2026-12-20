package analyze

import (
	"slices"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformFromClause is transformFromClause (parse_clause.c:112): each FROM item is transformed
// left to right, for the visibility of LATERAL references, then its names are checked against those
// before and added to the join list and the namespace.
func (p *pstate) transformFromClause(from *nodes.List) error {
	if from == nil {
		return nil
	}
	for _, n := range from.Items {
		jn, _, ns, err := p.transformFromClauseItem(n)
		if err != nil {
			return err
		}
		if err := p.checkNameSpaceConflicts(p.sc.Items, ns); err != nil {
			return err
		}
		// The new items are visible only to LATERAL until the whole list is done.
		setNamespaceLateralState(ns, true, true)
		p.joinlist = append(p.joinlist, jn)
		p.sc.Items = append(p.sc.Items, ns...)
	}
	setNamespaceLateralState(p.sc.Items, false, true)
	return nil
}

// transformFromClauseItem is transformFromClauseItem (parse_clause.c:1054): the join tree node of a
// FROM item, its top item, and the namespace it adds.
func (p *pstate) transformFromClauseItem(n nodes.Node) (JoinNode, *ScopeItem, []*ScopeItem, error) {
	switch n := n.(type) {
	case *nodes.RangeVar:
		// A name without a schema may be a WITH item.
		item, err := p.cteItem(n)
		if item == nil && err == nil {
			item, err = p.addRelation(n, n.Inh, true)
		}
		if err != nil {
			return nil, nil, nil, err
		}
		return &RangeTblRef{RTIndex: item.RTIndex}, item, []*ScopeItem{item}, nil
	case *nodes.RangeSubselect:
		item, err := p.transformRangeSubselect(n)
		if err != nil {
			return nil, nil, nil, err
		}
		return &RangeTblRef{RTIndex: item.RTIndex}, item, []*ScopeItem{item}, nil
	case *nodes.JoinExpr:
		return p.transformJoin(n)
	case *nodes.RangeFunction:
		item, err := p.transformRangeFunction(n)
		if err != nil {
			return nil, nil, nil, err
		}
		return &RangeTblRef{RTIndex: item.RTIndex}, item, []*ScopeItem{item}, nil
	case *nodes.RangeTableSample:
		return nil, nil, nil, p.unsupported(n.Loc.Start, "TABLESAMPLE")
	case *nodes.RangeTableFunc:
		return nil, nil, nil, p.unsupported(n.Loc.Start, "a table function in FROM")
	case *nodes.JsonTable:
		item, err := p.transformJsonTable(n)
		if err != nil {
			return nil, nil, nil, err
		}
		return &RangeTblRef{RTIndex: item.RTIndex}, item, []*ScopeItem{item}, nil
	}
	return nil, nil, nil, p.unsupported(-1, "%T", n)
}

// transformRangeSubselect is transformRangeSubselect (parse_clause.c:405): a sub-SELECT in FROM. A
// LATERAL one sees the items of this level that are marked for LATERAL.
func (p *pstate) transformRangeSubselect(r *nodes.RangeSubselect) (*ScopeItem, error) {
	p.sc.LateralActive = r.Lateral
	saved := p.kind
	p.kind = ExprKindFromSubselect
	q, err := p.subAnalyze(r.Subquery)
	p.kind = saved
	p.sc.LateralActive = false
	if err != nil {
		return nil, err
	}
	return p.addSubquery(q, aliasOf(r.Alias), r.Lateral, true)
}

// maxFromFuncs is the number of places that the functions of one FROM item can have: the hidden arguments of the
// table function that runs them (srf.TableFuncs), one for each place. A function that returns a composite type has one
// place, which holds the row and from which the columns are read; jsonb_each and jsonb_each_text have two; any other
// function has one.
const maxFromFuncs = 4

// transformRangeFunction is transformRangeFunction (parse_clause.c:463) with the part of
// addRangeTableEntryForFunction (parse_relation.c:1783) for the functions that pqlite runs: unnest, generate_subscripts
// and the jsonb ones, alone, as ROWS FROM items or with WITH ORDINALITY. The arguments see the items before this one
// whether or not LATERAL is written.
func (p *pstate) transformRangeFunction(r *nodes.RangeFunction) (*ScopeItem, error) {
	p.sc.LateralActive = true
	saved := p.kind
	p.kind = ExprKindFromFunction
	exprs, names, err := p.rangeFunctionExprs(r)
	p.kind = saved
	p.sc.LateralActive = false
	if err != nil {
		return nil, err
	}

	// The column of a function that returns one is named for the function, or for the table alias when it is the only
	// function; a function with OUT parameters has the columns of those.
	alias := aliasOf(r.Alias)
	eref := &Alias{Name: names[0]}
	if alias != nil {
		eref.Name = alias.Name
	}
	var cols []ScopeCol
	places := 0
	for i, e := range exprs {
		fc, composite, err := p.functionColumns(e.(*FuncExpr), names[i], alias, len(exprs))
		if err != nil {
			return nil, err
		}
		cols = append(cols, fc...)
		switch {
		case e.(*FuncExpr).FuncID >= firstUserOID: // a user function has a temporary table of its own
		case composite:
			places++
		default:
			places += len(fc)
		}
	}
	if places > maxFromFuncs {
		return nil, p.unsupported(r.Loc.Start, "more than %d places of functions in one FROM item", maxFromFuncs)
	}
	if r.Ordinality {
		cols = append(cols, ScopeCol{Name: "ordinality", Type: pgoid.INT8OID, TypMod: -1})
	}
	// buildRelationAliases (parse_relation.c:1224).
	var aliasNames []string
	if alias != nil {
		aliasNames, alias.ColNames = alias.ColNames, nil
	}
	for i := range cols {
		if i < len(aliasNames) {
			cols[i].Name = aliasNames[i]
			alias.ColNames = append(alias.ColNames, aliasNames[i])
		}
		cols[i].AttNum = int16(i + 1)
		eref.ColNames = append(eref.ColNames, cols[i].Name)
	}
	if len(aliasNames) > len(cols) {
		return nil, p.errAt(pgerr.InvalidColumnReference, -1, "table \"%s\" has %d columns available but %d columns specified",
			eref.Name, len(cols), len(aliasNames))
	}

	// The entry is LATERAL when the user says so or an argument uses a column of this query level.
	lateral := r.Lateral
	for _, e := range exprs {
		walkLevels(e, 0, func(n Expr, sub int) bool {
			if v, ok := n.(*Var); ok && v.LevelsUp == sub {
				lateral = true
			}
			return !lateral
		})
	}
	item := &ScopeItem{Name: eref.Name, Aliased: alias != nil, RelVisible: true, ColsVisible: true, LateralOK: true}
	item.RTE = &RangeTblEntry{Kind: RTEFunction, Alias: alias, Eref: eref, Funcs: exprs, FuncOrdinality: r.Ordinality, Lateral: lateral, InFromCl: true}
	p.addItem(item)
	for i := range cols {
		cols[i].RT, cols[i].RTSyn, cols[i].AttSyn = item.RTIndex, item.RTIndex, cols[i].AttNum
	}
	item.Cols = cols
	return item, nil
}

// functionColumns are the columns of the function f in FROM (addRangeTableEntryForFunction, parse_relation.c:1861). A
// function with OUT parameters returns a column for each, named and typed for it, unless it has one, which is a scalar
// that takes the name of the parameter. Another one returns a column named by chooseScalarFunctionAlias
// (parse_relation.c:1692): for the alias of the item when it has one function, else for the function. One that
// returns a composite type returns a column for each live field of the type, and composite says so.
func (p *pstate) functionColumns(f *FuncExpr, funcname string, alias *Alias, nfuncs int) (cols []ScopeCol, composite bool, err error) {
	proc, err := p.Cat.Proc(p.ctx, f.FuncID)
	if err != nil {
		return nil, false, err
	}
	if proc == nil {
		return nil, false, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", f.FuncID)
	}
	out := outParams(proc)
	if len(out) > 1 {
		cols, err := p.outColumns(proc, out)
		return cols, f.FuncID < firstUserOID && !f.RetSet, err // a built-in one that is no set returns its record in one place
	}
	if cols, err = p.compositeColumns(ExprType(f)); err != nil || cols != nil {
		return cols, cols != nil, err
	}
	name := funcname
	switch {
	case len(out) == 1 && out[0] < len(proc.ArgNames) && proc.ArgNames[out[0]] != "":
		name = proc.ArgNames[out[0]]
	case nfuncs == 1 && alias != nil:
		name = alias.Name
	}
	return []ScopeCol{{Name: name, Type: ExprType(f), TypMod: ExprTypMod(f), Coll: ExprCollation(f)}}, false, nil
}

// outParams are the places among the arguments of proc of its OUT, INOUT and TABLE parameters.
func outParams(proc *catalog.Proc) []int {
	var out []int
	for i, m := range proc.ArgModes {
		if m == 'o' || m == 'b' || m == 't' {
			out = append(out, i)
		}
	}
	return out
}

// outColumns are the fields of the record that a function with the OUT parameters out returns, as
// build_function_result_tupdesc_t makes them.
func (p *pstate) outColumns(proc *catalog.Proc, out []int) ([]ScopeCol, error) {
	cols := make([]ScopeCol, len(out))
	for i, j := range out {
		t, err := p.typeRow(proc.AllArgTypes[j])
		if err != nil {
			return nil, err
		}
		name := "column" + strconv.Itoa(i+1) // the name that build_function_result_tupdesc_d gives a parameter without one
		if j < len(proc.ArgNames) && proc.ArgNames[j] != "" {
			name = proc.ArgNames[j]
		}
		cols[i] = ScopeCol{Name: name, Type: proc.AllArgTypes[j], TypMod: -1, Coll: t.Collation}
	}
	return cols, nil
}

// OutColumnNames are the names of the columns of a function with more than one OUT parameter (nil for any other
// function), as the analyzer gave them to its entry in FROM.
func OutColumnNames(proc *catalog.Proc) []string {
	out := outParams(proc)
	if len(out) < 2 {
		return nil
	}
	names := make([]string, len(out))
	for i, j := range out {
		names[i] = "column" + strconv.Itoa(i+1)
		if j < len(proc.ArgNames) && proc.ArgNames[j] != "" {
			names[i] = proc.ArgNames[j]
		}
	}
	return names
}

// outFields are the fields of the record that the call f returns, if f is a call of a function with more than one OUT
// parameter; nil for any other expression.
func (p *pstate) outFields(f Expr) ([]ScopeCol, error) {
	call, ok := f.(*FuncExpr)
	if !ok || call.FuncID < firstUserOID || ExprType(call) != pgoid.RECORDOID {
		return nil, nil
	}
	proc, err := p.Cat.Proc(p.ctx, call.FuncID)
	if err != nil || proc == nil {
		return nil, err
	}
	if out := outParams(proc); len(out) > 1 {
		return p.outColumns(proc, out)
	}
	return nil, nil
}

// rangeFunctionExprs transforms the functions of r and gives them with the names that FigureColname makes of them. A
// call of unnest with more than one argument is one unnest of each argument, as the parser makes it (:513).
func (p *pstate) rangeFunctionExprs(r *nodes.RangeFunction) ([]Expr, []string, error) {
	var exprs []Expr
	var names []string
	add := func(fexpr nodes.Node) error {
		last := p.lastSRF
		e, err := p.transformExpr(fexpr)
		if err != nil {
			return err
		}
		// nodeFunctionscan.c requires the set-returning functions to be at the top level.
		if p.lastSRF != last && p.lastSRF != e {
			return p.errAt(pgerr.FeatureNotSupported, ExprLocation(p.lastSRF), "set-returning functions must appear at top level of FROM")
		}
		if _, ok := e.(*FuncExpr); !ok {
			return p.unsupported(ExprLocation(e), "a function in FROM that does not return a set")
		}
		if err := p.assignExprCollations(e); err != nil {
			return err
		}
		exprs = append(exprs, e)
		names = append(names, p.figureColname(fexpr))
		return nil
	}
	// coldefs is the first column definition list of the call: the one of ROWS FROM (f() AS (...)) or of the alias.
	var coldefs []*nodes.List
	for _, item := range r.Functions.Items {
		pair := item.(*nodes.List).Items
		var coldef *nodes.List
		if len(pair) > 1 {
			coldef = pair[1].(*nodes.List)
		}
		fc, ok := pair[0].(*nodes.FuncCall)
		if ok && len(fc.Funcname.Items) == 1 && fc.Funcname.Items[0].(*nodes.String).Str == "unnest" && fc.Args != nil && len(fc.Args.Items) > 1 &&
			fc.AggOrder == nil && fc.AggFilter == nil && fc.Over == nil && !fc.AggStar && !fc.AggDistinct && !fc.FuncVariadic && coldef == nil {
			for _, arg := range fc.Args.Items {
				one := &nodes.FuncCall{Loc: fc.Loc,
					Funcname: &nodes.List{Items: []nodes.Node{&nodes.String{Str: "pg_catalog"}, &nodes.String{Str: "unnest"}}},
					Args:     &nodes.List{Items: []nodes.Node{arg}}}
				if err := add(one); err != nil {
					return nil, nil, err
				}
				coldefs = append(coldefs, nil)
			}
			continue
		}
		if err := add(pair[0]); err != nil {
			return nil, nil, err
		}
		if coldef != nil && r.Coldeflist != nil {
			return nil, nil, p.errAt(pgerr.SyntaxError, coldefLoc(r.Coldeflist), "multiple column definition lists are not allowed for the same function")
		}
		coldefs = append(coldefs, coldef)
	}

	// The list of the alias goes to the only function, and (parse_clause.c:625) only to it.
	if r.Coldeflist != nil {
		loc := coldefLoc(r.Coldeflist)
		withHint := func(loc int, msg, hint string) error {
			e := p.errAt(pgerr.SyntaxError, loc, "%s", msg)
			e.Hint = hint
			return e
		}
		switch {
		case len(exprs) != 1 && r.IsRowsfrom:
			return nil, nil, withHint(loc, "ROWS FROM() with multiple functions cannot have a column definition list",
				"Put a separate column definition list for each function inside ROWS FROM().")
		case len(exprs) != 1:
			return nil, nil, withHint(loc, "UNNEST() with multiple arguments cannot have a column definition list",
				"Use separate UNNEST() calls inside ROWS FROM(), and attach a column definition list to each one.")
		case r.Ordinality:
			return nil, nil, withHint(loc, "WITH ORDINALITY cannot be used with a column definition list",
				"Put the column definition list inside ROWS FROM().")
		}
		coldefs = []*nodes.List{r.Coldeflist}
	}

	// addRangeTableEntryForFunction (parse_relation.c:1861): unnest and generate_subscripts return one scalar column,
	// never a "record".
	for i, coldef := range coldefs {
		if coldef != nil {
			if err := p.coldefError(exprs[i].(*FuncExpr), coldef); err != nil {
				return nil, nil, err
			}
		}
	}
	return exprs, names, nil
}

// coldefError is the error of a column definition list on the function f (addRangeTableEntryForFunction,
// parse_relation.c:1868). pqlite has no built-in function that takes one, and a user function that returns record is
// refused for it too.
func (p *pstate) coldefError(f *FuncExpr, coldef *nodes.List) error {
	loc := coldefLoc(coldef)
	if f.FuncID < firstUserOID {
		proc, err := p.Cat.Proc(p.ctx, f.FuncID)
		if err != nil || proc == nil {
			return err
		}
		switch cols, err := p.compositeColumns(ExprType(f)); {
		case err != nil:
			return err
		case ExprType(f) == pgoid.RECORDOID && len(outParams(proc)) > 1:
			return p.errAt(pgerr.SyntaxError, loc, "a column definition list is redundant for a function with OUT parameters")
		case cols != nil:
			return p.errAt(pgerr.SyntaxError, loc, "a column definition list is redundant for a function returning a named composite type")
		case ExprType(f) == pgoid.RECORDOID:
			return p.unsupported(loc, "a built-in function that returns record with a column definition list")
		}
	}
	return p.errAt(pgerr.SyntaxError, loc, "a column definition list is only allowed for functions returning \"record\"")
}

// coldefLoc is exprLocation of a column definition list: where its first column starts.
func coldefLoc(l *nodes.List) int { return nodes.NodeLoc(l.Items[0]).Start }

// transformJoin is the JoinExpr branch of transformFromClauseItem.
func (p *pstate) transformJoin(j *nodes.JoinExpr) (JoinNode, *ScopeItem, []*ScopeItem, error) {
	// The left subtree first, then the right, for the visibility of LATERAL references.
	larg, lItem, lNS, err := p.transformFromClauseItem(j.Larg)
	if err != nil {
		return nil, nil, nil, err
	}
	// The left items are in the namespace of the right side, and it is an error to name them unless
	// the join type is INNER or LEFT.
	jt := byte(j.Jointype)
	setNamespaceLateralState(lNS, true, jt == JoinInner || jt == JoinLeft)
	saved := p.sc.Items
	p.sc.Items = slices.Concat(saved, lNS)
	rarg, rItem, rNS, err := p.transformFromClauseItem(j.Rarg)
	p.sc.Items = saved
	if err != nil {
		return nil, nil, nil, err
	}
	if err := p.checkNameSpaceConflicts(lNS, rNS); err != nil {
		return nil, nil, nil, err
	}
	myNS := slices.Concat(lNS, rNS)

	// The columns of each input include dropped ones, to keep the physical numbers.
	lCols, rCols := lItem.Cols, rItem.Cols
	var using []string
	if j.UsingClause != nil {
		for _, u := range j.UsingClause.Items {
			using = append(using, u.(*nodes.String).Str)
		}
	}
	if j.IsNatural {
		// The names of the left columns that the right has: the USING list of the join.
		for _, l := range lCols {
			if l.Name == "" {
				continue
			}
			if slices.ContainsFunc(rCols, func(r ScopeCol) bool { return r.Name == l.Name }) {
				using = append(using, l.Name)
			}
		}
	}
	res := &JoinExpr{JoinType: jt, IsNatural: j.IsNatural, Larg: larg, Rarg: rarg, UsingClause: using, Alias: aliasOf(j.Alias)}
	if j.JoinUsing != nil {
		res.JoinUsingAlias = &Alias{Name: j.JoinUsing.Aliasname, ColNames: using}
	}

	var lColNos, rColNos []int16
	var resNames []string
	var resCols []ScopeCol
	if len(using) > 0 {
		var lVars, rVars []Expr
		for _, u := range using {
			if slices.Contains(resNames, u) {
				return nil, nil, nil, p.errAt(pgerr.DuplicateColumn, -1, "column name \"%s\" appears more than once in USING clause", u)
			}
			li, err := p.findUsingColumn(lCols, u, "left")
			if err != nil {
				return nil, nil, nil, err
			}
			lColNos = append(lColNos, int16(li+1))
			ri, err := p.findUsingColumn(rCols, u, "right")
			if err != nil {
				return nil, nil, nil, err
			}
			rColNos = append(rColNos, int16(ri+1))
			lVars = append(lVars, p.varFromCol(lItem, &lCols[li], 0, -1))
			rVars = append(rVars, p.varFromCol(rItem, &rCols[ri], 0, -1))
			resNames = append(resNames, u)
		}
		res.Quals, err = p.transformJoinUsingClause(lVars, rVars)
		if err != nil {
			return nil, nil, nil, err
		}
	} else if j.Quals != nil {
		// The namespace of the condition is the two subtrees, and every item in it is visible.
		setNamespaceLateralState(myNS, false, true)
		saved := p.sc.Items
		p.sc.Items = myNS
		res.Quals, err = p.transformWhereClause(j.Quals, ExprKindJoinOn, "JOIN/ON")
		p.sc.Items = saved
		if err != nil {
			return nil, nil, nil, err
		}
	}

	// The outer join now nulls the inputs it makes optional, for the Vars made from here on. Its own
	// index is that of the next entry.
	res.RTIndex = len(p.sc.All) + 1
	switch jt {
	case JoinLeft:
		p.markRelsAsNulledBy(rarg, res.RTIndex)
	case JoinFull:
		p.markRelsAsNulledBy(larg, res.RTIndex)
		p.markRelsAsNulledBy(rarg, res.RTIndex)
	case JoinRight:
		p.markRelsAsNulledBy(larg, res.RTIndex)
	}

	var aliasVars []Expr
	for i := range using {
		// The Vars are made again: the nulling may have changed them.
		lv := p.varFromCol(lItem, &lCols[lColNos[i]-1], 0, -1)
		rv := p.varFromCol(rItem, &rCols[rColNos[i]-1], 0, -1)
		u, err := p.buildMergedJoinVar(jt, lv, rv)
		if err != nil {
			return nil, nil, nil, err
		}
		aliasVars = append(aliasVars, u)
		k := len(resCols) + 1
		switch u {
		case Expr(lv):
			resCols = append(resCols, lCols[lColNos[i]-1])
		case Expr(rv):
			resCols = append(resCols, rCols[rColNos[i]-1])
		default:
			// Not equal to either input, so it is the join's own output column.
			resCols = append(resCols, ScopeCol{AttNum: int16(k), Type: ExprType(u), TypMod: ExprTypMod(u), Coll: ExprCollation(u),
				RT: res.RTIndex, RTSyn: res.RTIndex, AttSyn: int16(k)})
		}
	}
	// The columns that were not merged.
	extract := func(it *ScopeItem, cols []ScopeCol, colNos *[]int16) {
		merged := slices.Clone(*colNos)
		for i := range cols {
			if cols[i].Name == "" || slices.Contains(merged, int16(i+1)) {
				continue
			}
			*colNos = append(*colNos, int16(i+1))
			resNames = append(resNames, cols[i].Name)
			aliasVars = append(aliasVars, p.varFromCol(it, &cols[i], 0, -1))
			resCols = append(resCols, cols[i])
		}
	}
	extract(lItem, lCols, &lColNos)
	extract(rItem, rCols, &rColNos)

	// A join with an alias hides its inputs syntactically.
	if res.Alias != nil {
		for k := range resCols {
			resCols[k].RTSyn, resCols[k].AttSyn = res.RTIndex, int16(k+1)
		}
	}

	item, err := p.addJoin(resNames, resCols, res, aliasVars, lColNos, rColNos, len(using))
	if err != nil {
		return nil, nil, nil, err
	}

	// A USING alias is one more item, for the same entry.
	if res.JoinUsingAlias != nil {
		ua := &ScopeItem{Name: res.JoinUsingAlias.Name, RTIndex: item.RTIndex, RTE: item.RTE, RelVisible: true, ColsVisible: true, LateralOK: true}
		for i, u := range using {
			c := resCols[i]
			c.Name = u
			ua.Cols = append(ua.Cols, c)
		}
		if err := p.checkNameSpaceConflicts([]*ScopeItem{ua}, myNS); err != nil {
			return nil, nil, nil, err
		}
		myNS = append(myNS, ua)
	}

	// An alias hides the inputs; without one they stay visible as table names, but not for
	// unqualified column names.
	if res.Alias != nil {
		myNS = nil
	} else {
		setNamespaceColumnVisibility(myNS, false)
	}
	// The join itself is always visible for unqualified column names, and as a table name only
	// with an alias.
	item.RelVisible, item.ColsVisible, item.LateralOnly, item.LateralOK = res.Alias != nil, true, false, true
	return res, item, append(myNS, item), nil
}

// findUsingColumn is the search of the USING column u in the columns of one input: its index, or
// 42702 or 42703. side is "left" or "right".
func (p *pstate) findUsingColumn(cols []ScopeCol, u, side string) (int, error) {
	idx := -1
	for i := range cols {
		if cols[i].Name != u {
			continue
		}
		if idx >= 0 {
			return 0, p.errAt(pgerr.AmbiguousColumn, -1, "common column name \"%s\" appears more than once in %s table", u, side)
		}
		idx = i
	}
	if idx < 0 {
		return 0, p.errAt(pgerr.UndefinedColumn, -1, "column \"%s\" specified in USING clause does not exist in %s table", u, side)
	}
	return idx, nil
}

// transformJoinUsingClause is transformJoinUsingClause (parse_clause.c:306): the condition that the
// pairs of Vars are equal, AND-ed when there is more than one.
func (p *pstate) transformJoinUsingClause(lVars, rVars []Expr) (Expr, error) {
	var args []Expr
	for i := range lVars {
		e, err := p.makeOp(opName{name: "="}, lVars[i], rVars[i], -1)
		if err != nil {
			return nil, err
		}
		args = append(args, e)
	}
	var res Expr = args[0]
	if len(args) > 1 {
		res = &BoolExpr{Op: AndExpr, Args: args, Loc: -1}
	}
	return p.coerceToBoolean(res, "JOIN/USING")
}

// buildMergedJoinVar is buildMergedJoinVar (parse_clause.c:1666): the join alias expression of a
// USING column.
func (p *pstate) buildMergedJoinVar(jt byte, l, r *Var) (Expr, error) {
	pair := []Expr{l, r}
	typ, _, err := p.selectCommonType(pair, "JOIN/USING")
	if err != nil {
		return nil, err
	}
	typmod := commonTypMod(typ, pair)
	coerce := func(v *Var) (Expr, error) {
		switch {
		case v.Type != typ:
			return p.coerceType(v, v.Type, typ, typmod, coerceImplicit, CoerceImplicitCast, -1)
		case v.TypMod != typmod:
			// Only a typmod difference, from a typmod to none: say that the result has none.
			return &RelabelType{Arg: v, ResultType: typ, ResultTypMod: typmod, Format: CoerceImplicitCast, Loc: -1}, nil
		}
		return v, nil
	}
	ln, err := coerce(l)
	if err != nil {
		return nil, err
	}
	rn, err := coerce(r)
	if err != nil {
		return nil, err
	}
	var res Expr
	switch jt {
	case JoinInner:
		// Either will do, but not a coerced one if there is a plain one.
		if _, ok := ln.(*Var); ok {
			res = ln
		} else if _, ok := rn.(*Var); ok {
			res = rn
		} else {
			res = ln
		}
	case JoinLeft:
		res = ln
	case JoinRight:
		res = rn
	default:
		// The output is non-null if either input is.
		res = &CoalesceExpr{Type: typ, Args: []Expr{ln, rn}, Loc: -1}
	}
	if err := p.assignExprCollations(res); err != nil {
		return nil, err
	}
	return res, nil
}

// markRelsAsNulledBy is markRelsAsNulledBy (parse_clause.c:1774): the entries of the join tree node
// and its children are nulled by the join jindex.
func (p *pstate) markRelsAsNulledBy(n JoinNode, jindex int) {
	var varno int
	switch n := n.(type) {
	case *RangeTblRef:
		varno = n.RTIndex
	case *JoinExpr:
		p.markRelsAsNulledBy(n.Larg, jindex)
		p.markRelsAsNulledBy(n.Rarg, jindex)
		varno = n.RTIndex
	}
	for len(p.sc.NullingRels) < varno {
		p.sc.NullingRels = append(p.sc.NullingRels, nil)
	}
	p.sc.NullingRels[varno-1] = unionInts(p.sc.NullingRels[varno-1], []int{jindex})
}

// addJoin is addRangeTableEntryForJoin (parse_relation.c:2265): the entry for the join j, with its
// result columns.
func (p *pstate) addJoin(names []string, cols []ScopeCol, j *JoinExpr, aliasVars []Expr, lColNos, rColNos []int16, merged int) (*ScopeItem, error) {
	if len(aliasVars) > 32767 {
		return nil, p.errAt(pgerr.ProgramLimitExceeded, -1, "joins can have at most %d columns", 32767)
	}
	eref := copyAlias(j.Alias)
	if eref == nil {
		eref = &Alias{Name: "unnamed_join"}
	}
	numAliases := len(eref.ColNames)
	if numAliases < len(names) {
		eref.ColNames = append(eref.ColNames, names[numAliases:]...)
	}
	if numAliases > len(names) {
		return nil, p.errAt(pgerr.InvalidColumnReference, -1, "join expression \"%s\" has %d columns available but %d columns specified",
			eref.Name, len(names), numAliases)
	}
	rte := &RangeTblEntry{Kind: RTEJoin, JoinType: j.JoinType, JoinMergedCols: merged, JoinAliasVars: aliasVars,
		JoinLeftCols: lColNos, JoinRightCols: rColNos, JoinUsingAlias: j.JoinUsingAlias, Alias: j.Alias, Eref: eref, InFromCl: true}
	item := &ScopeItem{Name: eref.Name, RelVisible: true, ColsVisible: true, LateralOK: true, RTE: rte, Cols: cols}
	for i := range item.Cols {
		item.Cols[i].Name = eref.ColNames[i]
	}
	p.addItem(item)
	return item, nil
}
