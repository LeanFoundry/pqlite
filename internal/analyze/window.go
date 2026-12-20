package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// locateWindowFunc is locate_windowfunc (rewriteManip.c): the location of the first window function in
// e, -1 if there is none. It does not look into sub-SELECTs.
func locateWindowFunc(e Expr) int {
	loc := -1
	Walk(e, func(n Expr) bool {
		if w, ok := n.(*WindowFunc); ok && w.Loc >= 0 && loc < 0 {
			loc = w.Loc
		}
		return loc < 0
	})
	return loc
}

// containsWindowFuncs is contain_windowfuncs (rewriteManip.c): e holds a window function, outside of
// its sub-SELECTs.
func containsWindowFuncs(e Expr) bool {
	found := false
	Walk(e, func(n Expr) bool {
		_, ok := n.(*WindowFunc)
		found = found || ok
		return !found
	})
	return found
}

// windowFuncCall builds the WindowFunc of a call with an OVER clause, the end of ParseFuncOrColumn
// (parse_func.c:863) with its errors in that order; isAgg says that the function is an aggregate and last is
// lastSRF from before the arguments of the call.
func (p *pstate) windowFuncCall(fn *nodes.FuncCall, n opName, funcID, rettype uint32, isAgg bool, args []Expr, filter Expr, last Expr, loc int) (Expr, error) {
	w := &WindowFunc{FnOID: funcID, Type: rettype, Args: args, Filter: filter, Star: fn.AggStar, Agg: isAgg, Loc: loc}
	if fn.AggDistinct {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "DISTINCT is not implemented for window functions")
	}
	if isAgg && len(args) > funcMaxArgs-1 {
		return nil, p.errAt(pgerr.TooManyArguments, loc, "aggregates cannot have more than %d arguments", funcMaxArgs-1)
	}
	if isAgg && len(args) == 0 && !fn.AggStar {
		return nil, p.errAt(pgerr.WrongObjectType, loc, "%s(*) must be used to call a parameterless aggregate function", n)
	}
	if fn.AggOrder != nil {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "aggregate ORDER BY is not implemented for window functions")
	}
	if !isAgg && filter != nil {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "FILTER is not implemented for non-aggregate window functions")
	}
	if p.lastSRF != last {
		e := p.errAt(pgerr.FeatureNotSupported, ExprLocation(p.lastSRF), "window function calls cannot contain set-returning function calls")
		e.Hint = "You might be able to move the set-returning function into a LATERAL FROM item."
		return nil, e
	}
	if err := p.transformWindowFuncCall(w, fn.Over.(*nodes.WindowDef)); err != nil {
		return nil, err
	}
	return w, nil
}

// transformWindowFuncCall is transformWindowFuncCall (parse_agg.c:878): a window function stands where
// the clause allows it, does not contain another, and gets the number of its window in p.windowDefs.
func (p *pstate) transformWindowFuncCall(w *WindowFunc, def *nodes.WindowDef) error {
	if p.hasWindowFuncs {
		for _, a := range w.Args {
			if containsWindowFuncs(a) {
				return p.errAt(pgerr.WindowingError, locateWindowFunc(a), "window function calls cannot be nested")
			}
		}
	}
	switch k := p.kind; k {
	case ExprKindSelectTarget, ExprKindOrderBy, ExprKindDistinctOn:
	case ExprKindJoinOn:
		return p.errAt(pgerr.WindowingError, w.Loc, "window functions are not allowed in JOIN conditions")
	case ExprKindFromFunction:
		return p.errAt(pgerr.WindowingError, w.Loc, "window functions are not allowed in functions in FROM")
	case ExprKindWindowPartition, ExprKindWindowOrder, ExprKindWindowFrameRange, ExprKindWindowFrameRows, ExprKindWindowFrameGroups:
		return p.errAt(pgerr.WindowingError, w.Loc, "window functions are not allowed in window definitions")
	default:
		if plural := storedExprName(k); plural != "" {
			return p.errAt(pgerr.WindowingError, w.Loc, "window functions are not allowed in %s", plural)
		}
		return p.errAt(pgerr.WindowingError, w.Loc, "window functions are not allowed in %s", exprKindName(k))
	}
	// OVER name finds that window of the WINDOW clause. Another OVER clause matches the properties of
	// an earlier one that refers to the same window, or is a new window.
	if def.Name != "" {
		i := slices.IndexFunc(p.windowDefs, func(d *nodes.WindowDef) bool { return d.Name == def.Name })
		if i < 0 {
			return p.errAt(pgerr.UndefinedObject, def.Loc.Start, "window \"%s\" does not exist", def.Name)
		}
		w.WinRef = i + 1
	} else {
		i := slices.IndexFunc(p.windowDefs, func(d *nodes.WindowDef) bool {
			return d.Refname == def.Refname && rawEqual(d.PartitionClause, def.PartitionClause) &&
				rawEqual(d.OrderClause, def.OrderClause) && d.FrameOptions == def.FrameOptions &&
				rawEqual(d.StartOffset, def.StartOffset) && rawEqual(d.EndOffset, def.EndOffset)
		})
		if i < 0 {
			p.windowDefs = append(p.windowDefs, def)
			i = len(p.windowDefs) - 1
		}
		w.WinRef = i + 1
	}
	p.hasWindowFuncs = true
	return nil
}

// findWindowClause is findWindowClause (parse_clause.c:3856): the window named name among wcs, nil if none.
func findWindowClause(wcs []*WindowClause, name string) *WindowClause {
	for _, wc := range wcs {
		if wc.Name == name {
			return wc
		}
	}
	return nil
}

// transformWindowDefinitions is transformWindowDefinitions (parse_clause.c:2765): the window clauses of
// the WINDOW clause and of the OVER clauses, with the sort and partition entries added to tlist.
func (p *pstate) transformWindowDefinitions(defs []*nodes.WindowDef, tlist *[]*TargetEntry) ([]*WindowClause, error) {
	var result []*WindowClause
	for i, def := range defs {
		loc := def.Loc.Start
		if def.Name != "" && findWindowClause(result, def.Name) != nil {
			return nil, p.errAt(pgerr.WindowingError, loc, "window \"%s\" is already defined", def.Name)
		}
		var refwc *WindowClause
		if def.Refname != "" {
			if refwc = findWindowClause(result, def.Refname); refwc == nil {
				return nil, p.errAt(pgerr.UndefinedObject, loc, "window \"%s\" does not exist", def.Refname)
			}
		}
		// PARTITION and ORDER are treated almost as top-level GROUP BY and ORDER BY, with SQL99 rules.
		orderClause, err := p.transformSortClause(def.OrderClause, tlist, ExprKindWindowOrder, true)
		if err != nil {
			return nil, err
		}
		partitionClause, _, err := p.transformGroupClause(def.PartitionClause, tlist, orderClause, ExprKindWindowPartition, true)
		if err != nil {
			return nil, err
		}
		wc := &WindowClause{Name: def.Name, RefName: def.Refname, FrameOptions: def.FrameOptions, WinRef: i + 1}
		// A window that refers to one copies its PARTITION BY and cannot have its own; it has its own ORDER
		// BY only if the other has none; and the other must have no frame clause.
		if refwc != nil {
			if partitionClause != nil {
				return nil, p.errAt(pgerr.WindowingError, loc, "cannot override PARTITION BY clause of window \"%s\"", def.Refname)
			}
			wc.PartitionClause = slices.Clone(refwc.PartitionClause)
			if orderClause != nil && refwc.OrderClause != nil {
				return nil, p.errAt(pgerr.WindowingError, loc, "cannot override ORDER BY clause of window \"%s\"", def.Refname)
			}
			if orderClause != nil {
				wc.OrderClause = orderClause
			} else {
				wc.OrderClause = slices.Clone(refwc.OrderClause)
				wc.CopiedOrder = true
			}
			if refwc.FrameOptions != nodes.FRAMEOPTION_DEFAULTS {
				e := p.errAt(pgerr.WindowingError, loc, "cannot copy window \"%s\" because it has a frame clause", def.Refname)
				if def.Name == "" && orderClause == nil && def.FrameOptions == nodes.FRAMEOPTION_DEFAULTS {
					e.Hint = "Omit the parentheses in this OVER clause."
				}
				return nil, e
			}
		} else {
			wc.PartitionClause, wc.OrderClause = partitionClause, orderClause
		}
		// RANGE with an offset needs exactly one ORDER BY column, whose operator family gives the
		// in_range functions.
		var family, cintype uint32
		if wc.FrameOptions&nodes.FRAMEOPTION_RANGE != 0 && wc.FrameOptions&(nodes.FRAMEOPTION_START_OFFSET|nodes.FRAMEOPTION_END_OFFSET) != 0 {
			if len(wc.OrderClause) != 1 {
				return nil, p.errAt(pgerr.WindowingError, loc, "RANGE with offset PRECEDING/FOLLOWING requires exactly one ORDER BY column")
			}
			sortcl := wc.OrderClause[0]
			tle, err := sortGroupTLE(sortcl.TLESortGroupRef, *tlist)
			if err != nil {
				return nil, err
			}
			var ok bool
			if family, cintype, ok, err = p.getOrderingOpProperties(sortcl.SortOp); err != nil {
				return nil, err
			}
			if !ok {
				return nil, pgerr.New(pgerr.InternalError, "operator %d is not a valid ordering operator", sortcl.SortOp)
			}
			wc.InRangeColl = ExprCollation(tle.Expr)
			wc.InRangeAsc = !sortcl.ReverseSort
			wc.InRangeNullsFirst = sortcl.NullsFirst
		}
		if wc.FrameOptions&nodes.FRAMEOPTION_GROUPS != 0 && wc.OrderClause == nil {
			return nil, p.errAt(pgerr.WindowingError, loc, "GROUPS mode requires an ORDER BY clause")
		}
		if wc.StartOffset, wc.StartInRangeFunc, err = p.transformFrameOffset(wc.FrameOptions, family, cintype, def.StartOffset); err != nil {
			return nil, err
		}
		if wc.EndOffset, wc.EndInRangeFunc, err = p.transformFrameOffset(wc.FrameOptions, family, cintype, def.EndOffset); err != nil {
			return nil, err
		}
		result = append(result, wc)
	}
	return result, nil
}

// inRangeProcs are the in_range functions that RANGE with an offset uses where pqlite runs them: those of the
// integer_ops btree family, by the type of the sort column and then the type of the offset (pg_amproc.dat,
// amprocnum 3).
var inRangeProcs = map[[2]uint32]uint32{
	{pgoid.INT8OID, pgoid.INT8OID}: pgoid.F_IN_RANGE_INT8_INT8_INT8_BOOL_BOOL,
	{pgoid.INT4OID, pgoid.INT8OID}: pgoid.F_IN_RANGE_INT4_INT4_INT8_BOOL_BOOL,
	{pgoid.INT4OID, pgoid.INT4OID}: pgoid.F_IN_RANGE_INT4_INT4_INT4_BOOL_BOOL,
	{pgoid.INT4OID, pgoid.INT2OID}: pgoid.F_IN_RANGE_INT4_INT4_INT2_BOOL_BOOL,
	{pgoid.INT2OID, pgoid.INT8OID}: pgoid.F_IN_RANGE_INT2_INT2_INT8_BOOL_BOOL,
	{pgoid.INT2OID, pgoid.INT4OID}: pgoid.F_IN_RANGE_INT2_INT2_INT4_BOOL_BOOL,
	{pgoid.INT2OID, pgoid.INT2OID}: pgoid.F_IN_RANGE_INT2_INT2_INT2_BOOL_BOOL,
}

// inRangeOtherTypes are the sort column types that have in_range functions in PostgreSQL and none here.
var inRangeOtherTypes = []uint32{pgoid.FLOAT4OID, pgoid.FLOAT8OID, pgoid.NUMERICOID, pgoid.DATEOID, pgoid.TIMEOID,
	pgoid.TIMETZOID, pgoid.TIMESTAMPOID, pgoid.TIMESTAMPTZOID, pgoid.INTERVALOID}

// transformFrameOffset is transformFrameOffset (parse_clause.c:3689): the offset of a frame bound as the
// frame mode wants it, and for RANGE the in_range function of the sort column type and the offset type.
// family and cintype are those of the ORDER BY operator.
func (p *pstate) transformFrameOffset(frameOptions int, family, cintype uint32, clause nodes.Node) (Expr, uint32, error) {
	if clause == nil {
		return nil, 0, nil
	}
	// ROWS and GROUPS take a bigint, as LIMIT does.
	if frameOptions&nodes.FRAMEOPTION_RANGE == 0 {
		kind, construct := ExprKindWindowFrameRows, "ROWS"
		if frameOptions&nodes.FRAMEOPTION_GROUPS != 0 {
			kind, construct = ExprKindWindowFrameGroups, "GROUPS"
		}
		e, err := p.transformExprKind(clause, kind)
		if err != nil {
			return nil, 0, err
		}
		if e, err = p.coerceToSpecificType(e, pgoid.INT8OID, "bigint", construct); err != nil {
			return nil, 0, err
		}
		return e, 0, p.checkExprIsVarFree(e, construct)
	}
	// RANGE: the in_range function is chosen by the offset type, preferring the one that the offset has, or
	// for an unknown literal the sort column type.
	e, err := p.transformExprKind(clause, ExprKindWindowFrameRange)
	if err != nil {
		return nil, 0, err
	}
	nodeType := ExprType(e)
	preferred := nodeType
	if nodeType == pgoid.UNKNOWNOID {
		preferred = cintype
	}
	colName, err := p.typeName(cintype)
	if err != nil {
		return nil, 0, err
	}
	var candidates []uint32
	if family == pgoid.INTEGER_BTREE_FAM_OID {
		for _, off := range []uint32{pgoid.INT8OID, pgoid.INT4OID, pgoid.INT2OID} {
			if _, ok := inRangeProcs[[2]uint32{cintype, off}]; ok {
				candidates = append(candidates, off)
			}
		}
	}
	if len(candidates) == 0 {
		if slices.Contains(inRangeOtherTypes, cintype) {
			return nil, 0, p.unsupported(ExprLocation(e), "RANGE with offset PRECEDING/FOLLOWING for column type %s", colName)
		}
		return nil, 0, p.errAt(pgerr.FeatureNotSupported, ExprLocation(e), "RANGE with offset PRECEDING/FOLLOWING is not supported for column type %s", colName)
	}
	var selected uint32
	matches := 0
	for _, off := range candidates {
		ok, err := p.canCoerce([]uint32{nodeType}, []uint32{off}, coerceImplicit)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			continue
		}
		matches++
		if selected != preferred {
			selected = off
		}
	}
	if matches == 0 || (matches != 1 && selected != preferred) {
		offName, err := p.typeName(nodeType)
		if err != nil {
			return nil, 0, err
		}
		if matches == 0 {
			pe := p.errAt(pgerr.FeatureNotSupported, ExprLocation(e), "RANGE with offset PRECEDING/FOLLOWING is not supported for column type %s and offset type %s", colName, offName)
			pe.Hint = "Cast the offset value to an appropriate type."
			return nil, 0, pe
		}
		pe := p.errAt(pgerr.FeatureNotSupported, ExprLocation(e), "RANGE with offset PRECEDING/FOLLOWING has multiple interpretations for column type %s and offset type %s", colName, offName)
		pe.Hint = "Cast the offset value to the exact intended type."
		return nil, 0, pe
	}
	selName, err := p.typeName(selected)
	if err != nil {
		return nil, 0, err
	}
	if e, err = p.coerceToSpecificType(e, selected, selName, "RANGE"); err != nil {
		return nil, 0, err
	}
	return e, inRangeProcs[[2]uint32{cintype, selected}], p.checkExprIsVarFree(e, "RANGE")
}
