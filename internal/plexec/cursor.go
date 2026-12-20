package plexec

import (
	"context"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// cursorName is the name that the cursor variable v holds; null is true when it holds none.
func (fr *frame) cursorName(v *Var) (name string, null bool) {
	d := fr.vals[v.Slot-1]
	if d == nil {
		return "", true
	}
	name, _ = d.(string)
	return name, false
}

// openCursor is what OPEN and a loop over a cursor do first (exec_stmt_open, exec_stmt_forc): the cursor of the variable v
// opens on a query. cu.args are the arguments of a bound cursor, which become the values of its parameters. It gives the
// name of the cursor, which a variable that was NULL takes, and the columns of the query.
func (fr *frame) openCursor(ctx context.Context, sc *scope, v *Var, name string, null bool, p *Prepared, sql string, params []Datum, scroll plpgsql.Scroll) (string, error) {
	got, err := fr.h.OpenPortal(ctx, name, p, params, scroll)
	if err != nil {
		return "", fr.sqlContext(err, sql)
	}
	if null {
		if v.Const {
			return "", pgerr.New(pgerr.ErrorInAssignment, `variable "%s" is declared CONSTANT`, v.Name)
		}
		fr.vals[v.Slot-1] = got
	}
	return got, nil
}

// checkFree is the check of OPEN that the cursor that the variable names does not exist.
func (fr *frame) checkFree(v *Var) (name string, null bool, err error) {
	name, null = fr.cursorName(v)
	if !null && fr.h.PortalExists(name) {
		return "", false, pgerr.New(pgerr.DuplicateCursor, `cursor "%s" already in use`, name)
	}
	return name, null, nil
}

// boundQuery sets the parameters of the bound cursor of v to the values of args, which the statement evaluates in its own
// scope, and prepares the query of the cursor.
func (fr *frame) boundQuery(ctx context.Context, sc *scope, v *Var, args []plpgsql.Expr) (*Prepared, string, error) {
	bc := v.Cursor
	vals := make([]Datum, len(args))
	cols := make([]Col, len(args))
	for i := range args {
		var err error
		if vals[i], cols[i], err = fr.eval(ctx, sc, &args[i]); err != nil {
			return nil, "", err
		}
	}
	for i, a := range bc.args {
		if err := fr.setVar(ctx, a, vals[i], cols[i].Type, cols[i].TypMod); err != nil {
			return nil, "", err
		}
	}
	return fr.preparedCursor(ctx, bc.sc, bc.query)
}

// preparedCursor prepares the query of a cursor, which has to return rows.
func (fr *frame) preparedCursor(ctx context.Context, sc *scope, q *plpgsql.Expr) (*Prepared, string, error) {
	p, sql, err := fr.prepareSQL(ctx, sc, q.SQL, q.Offset)
	if err != nil {
		return nil, sql, err
	}
	if !p.Returns {
		return nil, sql, pgerr.New(pgerr.InvalidCursorDefinition, "cannot open %s query as cursor", p.Tag)
	}
	return p, sql, nil
}

// execOpen is exec_stmt_open.
func (fr *frame) execOpen(ctx context.Context, sc *scope, s *plpgsql.OpenStmt) error {
	cu := fr.f.cursors[s]
	name, null, err := fr.checkFree(cu.v)
	if err != nil {
		return err
	}
	var p *Prepared
	var sql string
	var params []Datum
	scroll := s.Scroll
	switch {
	case s.Query != nil:
		if p, sql, err = fr.preparedCursor(ctx, sc, s.Query); err != nil {
			return err
		}
		params = fr.params()
	case s.Dyn != nil:
		var types []uint32
		if sql, params, types, err = fr.dynQuery(ctx, sc, s.Dyn, s.Params); err != nil {
			return err
		}
		sql = strings.TrimRight(sql, " \t\r\n")
		if p, err = fr.openable(ctx, sql, types); err != nil {
			return err
		}
	default:
		scroll = cu.v.Cursor.scroll
		if p, sql, err = fr.boundQuery(ctx, sc, cu.v, cu.args); err != nil {
			return err
		}
		params = fr.params()
	}
	_, err = fr.openCursor(ctx, sc, cu.v, name, null, p, sql, params, scroll)
	return err
}

// execForCursor is exec_stmt_forc: the cursor opens as OPEN opens it, the loop takes its rows a row at a time, because the
// body may use the cursor, and the cursor closes at the end, and the variable goes back to NULL if the loop gave it its name.
func (fr *frame) execForCursor(ctx context.Context, sc *scope, s *plpgsql.ForCursorStmt) (ctl, error) {
	cu := fr.f.cursors[s]
	name, null, err := fr.checkFree(cu.v)
	if err != nil {
		return ctlNone, err
	}
	p, sql, err := fr.boundQuery(ctx, sc, cu.v, cu.args)
	if err != nil {
		return ctlNone, err
	}
	if name, err = fr.openCursor(ctx, sc, cu.v, name, null, p, sql, fr.params(), cu.v.Cursor.scroll); err != nil {
		return ctlNone, err
	}
	c, err := fr.loopRows(ctx, cu.sc, &portalCursor{ctx: ctx, h: fr.h, name: name}, 1, p.Cols, sql, s.Targets, s.Body, s.Label)
	if null && err == nil {
		fr.vals[cu.v.Slot-1] = nil
	}
	return c, err
}

// portalCursor reads the rows of a cursor of the Host forward.
type portalCursor struct {
	ctx  context.Context
	h    Host
	name string
}

func (c *portalCursor) Fetch(n int) ([][]Datum, error) {
	_, rows, _, err := c.h.FetchPortal(c.ctx, c.name, plpgsql.FetchForward, int64(n), false)
	return rows, err
}

func (c *portalCursor) Close() { c.h.ClosePortal(c.name) }

// cursorOf is the name of the cursor that FETCH, MOVE or CLOSE reads from the variable v, which has to hold one.
func (fr *frame) cursorOf(v *Var) (string, error) {
	name, null := fr.cursorName(v)
	if null {
		return "", pgerr.New(pgerr.NullValueNotAllowed, `cursor variable "%s" is null`, v.Name)
	}
	if !fr.h.PortalExists(name) {
		return "", pgerr.New(pgerr.UndefinedCursor, `cursor "%s" does not exist`, name)
	}
	return name, nil
}

// execFetch is exec_stmt_fetch: FETCH puts the row in the targets, NULL in each if there is none, and MOVE only moves.
func (fr *frame) execFetch(ctx context.Context, sc *scope, s *plpgsql.FetchStmt) error {
	cu := fr.f.cursors[s]
	name, err := fr.cursorOf(cu.v)
	if err != nil {
		return err
	}
	count := s.Count
	if s.Expr != nil {
		val, col, err := fr.eval(ctx, sc, s.Expr)
		if err != nil {
			return err
		}
		if val == nil {
			return pgerr.New(pgerr.NullValueNotAllowed, "relative or absolute cursor position is null")
		}
		if col.Type != pgoid.INT4OID {
			if val, err = fr.h.Cast(ctx, val, col.Type, pgoid.INT4OID, -1); err != nil {
				return err
			}
		}
		count, _ = val.(int64)
	}
	cols, rows, n, err := fr.h.FetchPortal(ctx, name, s.Dir, count, s.Move)
	if err != nil {
		return err
	}
	if !s.Move {
		var row []Datum
		if len(rows) > 0 {
			row = rows[0]
		}
		if err := fr.assignRow(ctx, sc, s.Targets, cols, row); err != nil {
			return err
		}
	}
	fr.setFound(n != 0)
	return nil
}

// execClose is exec_stmt_close.
func (fr *frame) execClose(v *Var) error {
	name, err := fr.cursorOf(v)
	if err != nil {
		return err
	}
	fr.h.ClosePortal(name)
	return nil
}
