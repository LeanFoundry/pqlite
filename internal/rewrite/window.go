package rewrite

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// windowFunc is a window function call: SQLite's own function of the name for the built-in ones, or an
// aggregate (aggref) followed by its OVER clause. The OVER clause is always written out, from the
// WindowClause that the call names, whose inheritance from other windows analysis has resolved
// (transformWindowFuncCall, parse_agg.c:1012); SQLite merges equal windows itself. The checks of
// ntile and nth_value happen when a row runs (pgfunc.HelperWindowArg), and PostgreSQL answers NULL for
// a NULL argument of ntile, nth_value, or the offset of lag and lead that has a default, where SQLite
// raises an error or uses the default: a CASE gives the NULL.
func (e *emitter) windowFunc(w *analyze.WindowFunc) (string, error) {
	q := e.frames[len(e.frames)-1].q
	if w.WinRef < 1 || w.WinRef > len(q.WindowClause) {
		return "", pgerr.New(pgerr.InternalError, "window function refers to window %d of %d", w.WinRef, len(q.WindowClause))
	}
	wc := q.WindowClause[w.WinRef-1]
	over, err := e.windowSpec(q, wc)
	if err != nil {
		return "", err
	}
	if w.Agg {
		a := &analyze.Aggref{FnOID: w.FnOID, Type: w.Type, Coll: w.Coll, InputColl: w.InputColl, Filter: w.Filter, Star: w.Star}
		for _, x := range w.Args {
			a.Args = append(a.Args, &analyze.TargetEntry{Expr: x})
		}
		// A frame whose start moves removes rows from the aggregate; one with EXCLUDE starts it again for each row.
		const exclude = nodes.FRAMEOPTION_EXCLUDE_CURRENT_ROW | nodes.FRAMEOPTION_EXCLUDE_GROUP | nodes.FRAMEOPTION_EXCLUDE_TIES
		moving := wc.FrameOptions&(nodes.FRAMEOPTION_START_UNBOUNDED_PRECEDING|exclude) == 0
		s, err := e.aggref(a, moving)
		return s + " OVER (" + over + ")", err
	}
	p, err := e.r.Cat.Proc(e.ctx, w.FnOID)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", w.FnOID)
	}
	if w.FnOID >= firstUserOID {
		return "", unsupportedPlural("user-defined window functions")
	}
	args := make([]string, len(w.Args))
	for i, x := range w.Args {
		if args[i], err = e.expr(x); err != nil {
			return "", err
		}
	}
	// guard is the argument whose NULL gives a NULL result, and guardText its text.
	var guard analyze.Expr
	var guardText, text string
	switch p.Name {
	case "row_number", "rank", "dense_rank", "percent_rank", "cume_dist":
		text = p.Name + "()"
	case "first_value", "last_value":
		text = p.Name + "(" + args[0] + ")"
	case "lag", "lead":
		if len(args) == 3 {
			guard, guardText = w.Args[1], args[1]
		}
		name := p.Name
		// SQLite's lag does only the offset -1 of a negative one (any other gives NULL or the default), its lead does all.
		if name == "lag" && len(args) > 1 {
			name, args[1] = "lead", "-("+args[1]+")"
		}
		text = name + "(" + strings.Join(args, ", ") + ")"
	case "ntile":
		// PostgreSQL reads the argument once for a partition, at its first row (window_ntile), and so does SQLite;
		// the NULL guard and the check of pgv run for every row, so the value must be the same at every row.
		if !statementConstant(w.Args[0]) {
			return "", unsupported("window function ntile with an argument that is not a constant or a parameter")
		}
		text = "ntile(" + callArg(pgfunc.WindowNtile, args[0]) + ")"
		guard, guardText = w.Args[0], args[0]
	case "nth_value":
		text = "nth_value(" + args[0] + ", " + callArg(pgfunc.WindowNthValue, args[1]) + ")"
		guard, guardText = w.Args[1], args[1]
	default:
		return "", unsupported("window function " + p.Name)
	}
	text += " OVER (" + over + ")"
	if c, ok := guard.(*analyze.Const); guard == nil || (ok && !c.IsNull) {
		return text, nil
	}
	if isVolatile(guard) {
		return "", unsupported("window function " + p.Name + " with a volatile argument")
	}
	return "CASE WHEN (" + guardText + ") IS NULL THEN NULL ELSE " + text + " END", nil
}

// statementConstant says that x has one value for the whole statement: constants and parameters under
// coercions and non-volatile functions, with no column, aggregate, window function or sub-select.
func statementConstant(x analyze.Expr) bool {
	ok := true
	analyze.Walk(x, func(n analyze.Expr) bool {
		switch n.(type) {
		case *analyze.Var, *analyze.Aggref, *analyze.WindowFunc, *analyze.SubLink:
			ok = false
		}
		return ok
	})
	return ok && !isVolatile(x)
}

// callArg is the argument of ntile and nth_value, checked when the row runs. pgv, so that SQLite does not
// run it before the first row, where PostgreSQL gives no error for a window without rows.
func callArg(what int, arg string) string {
	return call('v', pgfunc.HelperWindowArg, strconv.Itoa(what), arg)
}

// windowSpec is the inside of OVER (...): PARTITION BY, ORDER BY and the frame of wc.
func (e *emitter) windowSpec(q *analyze.Query, wc *analyze.WindowClause) (string, error) {
	var parts []string
	var keys []string
	for _, sc := range wc.PartitionClause {
		s, typ, err := e.windowKey(q, sc)
		if err != nil {
			return "", err
		}
		if s, err = e.cmpText(typ, s); err != nil {
			return "", err
		}
		keys = append(keys, s)
	}
	if len(keys) > 0 {
		parts = append(parts, "PARTITION BY "+strings.Join(keys, ", "))
	}
	keys = nil
	for _, sc := range wc.OrderClause {
		s, typ, err := e.windowKey(q, sc)
		if err != nil {
			return "", err
		}
		if s, err = e.orderTerm(s, typ, sc); err != nil {
			return "", err
		}
		keys = append(keys, s)
	}
	if len(keys) > 0 {
		parts = append(parts, "ORDER BY "+strings.Join(keys, ", "))
	}
	frame, err := e.windowFrame(wc)
	if err != nil {
		return "", err
	}
	if frame != "" {
		parts = append(parts, frame)
	}
	return strings.Join(parts, " "), nil
}

// windowKey is the expression of the target entry that a PARTITION BY or ORDER BY item of a window names,
// and its type. The expression is written a second time (the target entry is a column of the same
// SELECT), so a volatile one is 0A000. A bare grouped column is a key of its group, which needs no
// first-value wrapper, as in the ORDER BY of selectQuery.
func (e *emitter) windowKey(q *analyze.Query, sc *analyze.SortGroupClause) (string, uint32, error) {
	te, err := tle(q.TargetList, sc.TLESortGroupRef)
	if err != nil {
		return "", 0, err
	}
	if isVolatile(te.Expr) {
		return "", 0, unsupported("window functions with a volatile PARTITION BY or ORDER BY expression")
	}
	typ := analyze.ExprType(te.Expr)
	_, keyed, err := e.keySQL(typ, "")
	if err != nil {
		return "", 0, err
	}
	_, bare := stripRelabel(te.Expr).(*analyze.Var)
	e.plainGroup = keyed && bare
	s, err := e.expr(te.Expr)
	e.plainGroup = false
	return s, typ, err
}

// windowFrame is the frame clause of wc, one to one from its FRAMEOPTION bits, or "" for the default
// frame.
func (e *emitter) windowFrame(wc *analyze.WindowClause) (string, error) {
	fo := wc.FrameOptions
	if fo&nodes.FRAMEOPTION_NONDEFAULT == 0 {
		return "", nil
	}
	mode := "ROWS"
	switch {
	case fo&nodes.FRAMEOPTION_RANGE != 0:
		mode = "RANGE"
	case fo&nodes.FRAMEOPTION_GROUPS != 0:
		mode = "GROUPS"
	}
	start, err := e.frameBound(fo, "starting", wc.StartOffset, [5]int{
		nodes.FRAMEOPTION_START_UNBOUNDED_PRECEDING, nodes.FRAMEOPTION_START_UNBOUNDED_FOLLOWING, nodes.FRAMEOPTION_START_CURRENT_ROW,
		nodes.FRAMEOPTION_START_OFFSET_PRECEDING, nodes.FRAMEOPTION_START_OFFSET_FOLLOWING})
	if err != nil {
		return "", err
	}
	end, err := e.frameBound(fo, "ending", wc.EndOffset, [5]int{
		nodes.FRAMEOPTION_END_UNBOUNDED_PRECEDING, nodes.FRAMEOPTION_END_UNBOUNDED_FOLLOWING, nodes.FRAMEOPTION_END_CURRENT_ROW,
		nodes.FRAMEOPTION_END_OFFSET_PRECEDING, nodes.FRAMEOPTION_END_OFFSET_FOLLOWING})
	if err != nil {
		return "", err
	}
	s := mode + " BETWEEN " + start + " AND " + end
	switch {
	case fo&nodes.FRAMEOPTION_EXCLUDE_CURRENT_ROW != 0:
		s += " EXCLUDE CURRENT ROW"
	case fo&nodes.FRAMEOPTION_EXCLUDE_GROUP != 0:
		s += " EXCLUDE GROUP"
	case fo&nodes.FRAMEOPTION_EXCLUDE_TIES != 0:
		s += " EXCLUDE TIES"
	}
	return s, nil
}

// frameBound is one bound of a frame. bits are the FRAMEOPTION bits of the bound for UNBOUNDED PRECEDING,
// UNBOUNDED FOLLOWING, CURRENT ROW, offset PRECEDING and offset FOLLOWING.
func (e *emitter) frameBound(fo int, which string, offset analyze.Expr, bits [5]int) (string, error) {
	switch {
	case fo&bits[0] != 0:
		return "UNBOUNDED PRECEDING", nil
	case fo&bits[1] != 0:
		return "UNBOUNDED FOLLOWING", nil
	case fo&bits[2] != 0:
		return "CURRENT ROW", nil
	}
	dir := " PRECEDING"
	if fo&bits[4] != 0 {
		dir = " FOLLOWING"
	}
	if fo&(bits[3]|bits[4]) == 0 {
		return "", pgerr.New(pgerr.InternalError, "frame %s bound is not known", which)
	}
	// SQLite takes a literal as an offset, not a call of a function. A constant offset is checked here, when
	// PostgreSQL does it at the first row of the window (calculate_frame_offsets, nodeWindowAgg.c:2144; for RANGE
	// the negative one by the in_range function).
	c, ok := offset.(*analyze.Const)
	if !ok {
		return "", unsupported("a window frame offset that is not a constant")
	}
	v, _ := c.Val.(int64)
	switch {
	case c.IsNull:
		return "", pgerr.New(pgerr.NullValueNotAllowed, "frame %s offset must not be null", which)
	case v < 0 && fo&nodes.FRAMEOPTION_RANGE != 0:
		return "", pgerr.New(pgerr.InvalidPrecedingOrFollowingSize, "invalid preceding or following size in window function")
	case v < 0:
		return "", pgerr.New(pgerr.InvalidPrecedingOrFollowingSize, "frame %s offset must not be negative", which)
	}
	return strconv.FormatInt(v, 10) + dir, nil
}
