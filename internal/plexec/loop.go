package plexec

import (
	"context"
	"errors"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// interrupted is CHECK_FOR_INTERRUPTS: a loop that runs no SQL must still end when the statement is cancelled or
// times out.
func interrupted(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if pe, ok := context.Cause(ctx).(*pgerr.Error); ok {
		return pe
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return pgerr.New(pgerr.QueryCanceled, "canceling statement due to statement timeout")
	}
	return pgerr.New(pgerr.QueryCanceled, "canceling statement due to user request")
}

// loopCtl is LOOP_RC_PROCESSING: what a loop does with the way its body ended. stop says that the loop is over, and
// out is what the loop passes on to the statement that holds it.
func (fr *frame) loopCtl(c ctl, label string) (stop bool, out ctl) {
	switch c {
	case ctlReturn:
		return true, c
	case ctlExit, ctlContinue:
		if fr.label != "" && fr.label != label {
			return true, c // an outer loop is the one that is named
		}
		fr.label = ""
		return c == ctlExit, ctlNone
	}
	return false, ctlNone
}

// iterate runs the body of a loop once and says what the loop does next.
func (fr *frame) iterate(ctx context.Context, body []plpgsql.Stmt, label string) (stop bool, out ctl, err error) {
	if err := interrupted(ctx); err != nil {
		return true, ctlNone, err
	}
	c, err := fr.execStmts(ctx, body)
	if err != nil {
		return true, ctlNone, err
	}
	stop, out = fr.loopCtl(c, label)
	return stop, out, nil
}

// execLoop is exec_stmt_loop.
func (fr *frame) execLoop(ctx context.Context, s *plpgsql.LoopStmt) (ctl, error) {
	for {
		if stop, out, err := fr.iterate(ctx, s.Body, s.Label); stop || err != nil {
			return out, err
		}
	}
}

// execWhile is exec_stmt_while.
func (fr *frame) execWhile(ctx context.Context, sc *scope, s *plpgsql.WhileStmt) (ctl, error) {
	for {
		fr.cur = s
		ok, err := fr.evalBool(ctx, sc, &s.Cond)
		if err != nil || !ok {
			return ctlNone, err
		}
		if stop, out, err := fr.iterate(ctx, s.Body, s.Label); stop || err != nil {
			return out, err
		}
	}
}

// intBound is the value of a bound or the step of an integer loop, as an integer.
func (fr *frame) intBound(ctx context.Context, sc *scope, e *plpgsql.Expr, what string) (int64, error) {
	v, col, err := fr.eval(ctx, sc, e)
	if err != nil {
		return 0, err
	}
	if v != nil && col.Type != pgoid.INT4OID {
		if v, err = fr.h.Cast(ctx, v, col.Type, pgoid.INT4OID, -1); err != nil {
			return 0, err
		}
	}
	if v == nil {
		return 0, pgerr.New(pgerr.NullValueNotAllowed, "%s cannot be null", what)
	}
	n, _ := v.(int64)
	return n, nil
}

// execForInt is exec_stmt_fori. The bounds and the step are evaluated once, in that order.
func (fr *frame) execForInt(ctx context.Context, sc *scope, s *plpgsql.ForIntStmt) (ctl, error) {
	counter := fr.f.loops[s]
	lower, err := fr.intBound(ctx, sc, &s.Lower, "lower bound of FOR loop")
	if err != nil {
		return ctlNone, err
	}
	upper, err := fr.intBound(ctx, sc, &s.Upper, "upper bound of FOR loop")
	if err != nil {
		return ctlNone, err
	}
	step := int64(1)
	if s.Step != nil {
		if step, err = fr.intBound(ctx, sc, s.Step, "BY value of FOR loop"); err != nil {
			return ctlNone, err
		}
		if step <= 0 {
			return ctlNone, pgerr.New(pgerr.InvalidParameterValue, "BY value of FOR loop must be greater than zero")
		}
	}
	found := false
	var res ctl
	// The values are 32 bit and the arithmetic is 64 bit, so that i + step cannot wrap.
	for i := lower; (s.Reverse && i >= upper) || (!s.Reverse && i <= upper); {
		fr.vals[counter.Slot-1] = i
		found = true
		stop, out, err := fr.iterate(ctx, s.Body, s.Label)
		if err != nil {
			return ctlNone, err
		}
		if stop {
			res = out
			break
		}
		if s.Reverse {
			i -= step
		} else {
			i += step
		}
	}
	fr.setFound(found)
	return res, nil
}

// execForQuery is exec_stmt_fors. The rows are those that the query gave when it started, which is what a cursor
// that PostgreSQL opens on the query shows to the body, and the loop takes them from the cursor a batch at a time.
func (fr *frame) execForQuery(ctx context.Context, sc *scope, s *plpgsql.ForQueryStmt) (ctl, error) {
	p, sql, err := fr.prepareSQL(ctx, sc, s.Query.SQL, s.Query.Offset)
	if err != nil {
		return ctlNone, err
	}
	return fr.forRows(ctx, sc, p, sql, fr.params(), s.Targets, s.Body, s.Label)
}

// execForDyn is exec_stmt_dynfors: the query string is evaluated and planned as EXECUTE does, with the USING values for
// $1, $2 and so on and no variable of the function in scope, and the loop reads its rows as one over a query does.
func (fr *frame) execForDyn(ctx context.Context, sc *scope, s *plpgsql.ForDynStmt) (ctl, error) {
	sql, args, types, err := fr.dynQuery(ctx, sc, &s.Query, s.Params)
	if err != nil {
		return ctlNone, err
	}
	sql = strings.TrimRight(sql, " \t\r\n")
	p, err := fr.openable(ctx, sql, types)
	if err != nil {
		return ctlNone, err
	}
	return fr.forRows(ctx, sc, p, sql, args, s.Targets, s.Body, s.Label)
}

// openable prepares the query string sql of a cursor, whose parameters have the types types: a single query that
// returns rows (SPI_cursor_open_internal, spi.c:1458), else 42P11.
func (fr *frame) openable(ctx context.Context, sql string, types []uint32) (*Prepared, error) {
	if n := fr.h.Count(sql); n >= 0 && n != 1 {
		return nil, pgerr.New(pgerr.InvalidCursorDefinition, "cannot open multi-query plan as cursor")
	}
	tag := fr.h.Tag(sql)
	switch tag {
	case "EXPLAIN":
		return nil, notYet("EXPLAIN") // as at the top level; it returns rows in PostgreSQL
	case "SHOW", "FETCH", "EXECUTE":
		return nil, notYet("a cursor on " + tag) // these return rows in PostgreSQL
	}
	if w := firstWord(sql); tag != "" && (!isQuery(w) && w != "table" || tag == "SELECT INTO") {
		return nil, pgerr.New(pgerr.InvalidCursorDefinition, "cannot open %s query as cursor", tag)
	}
	p, err := fr.h.Prepare(ctx, PrepareReq{SQL: sql, ParamTypes: types, Resolve: func([]string, int) (*Ref, error) { return nil, nil }})
	if err != nil {
		return nil, fr.sqlError(atQuery(err, sql, 0), sql)
	}
	if !p.Returns {
		return nil, pgerr.New(pgerr.InvalidCursorDefinition, "cannot open %s query as cursor", p.Tag)
	}
	return p, nil
}

// forRows runs the body of a loop once for each row of p, which runs with params, assigns the row to targets and sets
// FOUND at the end (exec_for_query).
func (fr *frame) forRows(ctx context.Context, sc *scope, p *Prepared, sql string, params []Datum, targets []plpgsql.Target, body []plpgsql.Stmt, label string) (ctl, error) {
	cur, err := fr.h.Open(ctx, p, params)
	if err != nil {
		return ctlNone, fr.sqlContext(err, sql)
	}
	return fr.loopRows(ctx, sc, cur, cursorBatch, p.Cols, sql, targets, body, label)
}

// loopRows is exec_for_query on the rows of cur, which it closes: it takes them batch at a time, with the columns cols.
func (fr *frame) loopRows(ctx context.Context, sc *scope, cur Cursor, batch int, cols []Col, sql string, targets []plpgsql.Target, body []plpgsql.Stmt, label string) (ctl, error) {
	defer cur.Close()
	var out ctl
	found := false
	for more := true; more; {
		rows, err := cur.Fetch(batch)
		if err != nil {
			return ctlNone, fr.sqlContext(err, sql)
		}
		if more = len(rows) > 0; !more {
			break
		}
		for _, row := range rows {
			found = true
			if err := fr.assignRow(ctx, sc, targets, cols, row); err != nil {
				return ctlNone, err
			}
			var stop bool
			if stop, out, err = fr.iterate(ctx, body, label); err != nil {
				return ctlNone, err
			} else if stop {
				more = false
				break
			}
		}
	}
	if !found {
		if err := fr.assignRow(ctx, sc, targets, cols, nil); err != nil {
			return ctlNone, err
		}
	}
	fr.setFound(found)
	return out, nil
}

// cursorBatch is how many rows a loop takes from its cursor at a time.
const cursorBatch = 50

// execExit is exec_stmt_exit: EXIT and CONTINUE, with the label that they name, if their condition holds.
func (fr *frame) execExit(ctx context.Context, sc *scope, s *plpgsql.ExitStmt) (ctl, error) {
	if s.Cond != nil {
		ok, err := fr.evalBool(ctx, sc, s.Cond)
		if err != nil || !ok {
			return ctlNone, err
		}
	}
	fr.label = s.Label
	if s.Continue {
		return ctlContinue, nil
	}
	return ctlExit, nil
}
