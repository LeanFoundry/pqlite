package session

import (
	"context"
	"database/sql/driver"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/plexec"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/spool"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// generatedCursorName is the name that SPI_cursor_open gives a cursor that has none (spi.c:1648): one that is not in use.
func (s *Session) generatedCursorName() string {
	for {
		s.portalSeq++
		name := "<unnamed portal " + strconv.Itoa(s.portalSeq) + ">"
		if s.sqlCursors[name] == nil {
			return name
		}
	}
}

// OpenPortal is SPI_cursor_open for a query of a function: it runs the query to its end into the spool of a cursor, as
// DECLARE does, in the text format, so that SQL can fetch from it too. The rows wait in memory up to the window of the
// spool and in its file beyond that, and count against the memory of the connection while they wait in memory.
func (h *plHost) OpenPortal(ctx context.Context, name string, p *plexec.Prepared, params []plexec.Datum, scroll plpgsql.Scroll) (string, error) {
	s := h.s
	plan := p.Impl.(*rewrite.Plan)
	if err := h.allowed(plan); err != nil {
		return "", err
	}
	if name == "" {
		name = s.generatedCursorName()
	}
	c := &cursor{name: name, desc: plan.Described, res: plan.Result, rows: spool.New(s.spoolDir, s.retain), noScrol: scroll == plpgsql.ScrollNo, depth: len(s.frames)}
	if err := h.fill(ctx, c, p, plan, params); err != nil {
		c.rows.Close()
		return "", h.pgError(err)
	}
	if c.cols == nil {
		for _, col := range p.Cols {
			c.cols = append(c.cols, wire.Column{Name: []byte(col.Name), DataTypeOID: col.Type, TypeModifier: col.TypMod, DataTypeSize: -1})
		}
	}
	c.n = c.rows.Len()
	if err := c.rows.Rewind(); err != nil {
		c.rows.Close()
		return "", err
	}
	if s.sqlCursors == nil {
		s.sqlCursors = map[string]*cursor{}
	}
	s.sqlCursors[name] = c
	return name, nil
}

// fill gives the cursor c the rows of the plan: a query streams into the spool, and a DML statement with RETURNING runs first
// and its rows are written out.
func (h *plHost) fill(ctx context.Context, c *cursor, p *plexec.Prepared, plan *rewrite.Plan, params []plexec.Datum) error {
	s := h.s
	var packed [][]byte
	keep := func(row []driver.Value) (err error) {
		if packed, err = packRow(row, packed); err == nil {
			err = c.rows.Append(packed)
		}
		return err
	}
	if plan.Tag == "SELECT" && !plan.ModifyingCTE {
		if s.pin != nil && h.conn == s.pin.Conn {
			s.pinRead = true
		}
		sink := &cursorSink{Results: &plResults{s: s}, c: c}
		_, err := exec.Run(&rewrite.ExecCtx{Ctx: ctx, Conn: h.conn, Fn: h.fctx, Params: params, Tap: keep}, plan, sink, s)
		return err
	}
	res, err := h.Run(ctx, p, params, 0)
	if err != nil {
		return err
	}
	for _, row := range res.Rows {
		vals := make([]driver.Value, len(row))
		for i, d := range row {
			vals[i] = d
		}
		if err := keep(vals); err != nil {
			return err
		}
	}
	return nil
}

func (h *plHost) PortalExists(name string) bool { return h.s.sqlCursors[name] != nil }

// FetchPortal is SPI_scroll_cursor_fetch and SPI_scroll_cursor_move: the move that FETCH or MOVE makes, as it runs on a
// cursor of SQL, with the rows that it gives read as values.
func (h *plHost) FetchPortal(ctx context.Context, name string, dir plpgsql.FetchDir, count int64, move bool) ([]plexec.Col, [][]plexec.Datum, int64, error) {
	c, err := h.s.lookupCursor(name)
	if err != nil {
		return nil, nil, 0, err
	}
	if c.failed {
		return nil, nil, 0, pgerr.New(pgerr.ObjectNotInPrerequisiteState, `portal "%s" cannot be run`, c.name)
	}
	cols := make([]plexec.Col, len(c.res))
	for i, col := range c.res {
		cols[i] = plexec.Col{Name: col.Name, Type: col.Type, TypMod: col.TypMod}
	}
	var rows [][]plexec.Datum
	var send func(int64) error
	if !move {
		var vals []driver.Value
		send = func(i int64) error {
			if err := c.rows.SeekRow(i); err != nil {
				return err
			}
			raw, ok, err := c.rows.Next()
			if err != nil || !ok {
				return err
			}
			vals = unpackRow(raw, vals)
			row := make([]plexec.Datum, len(vals))
			for j, v := range vals {
				row[j] = v
			}
			rows = append(rows, row)
			return nil
		}
	}
	nd := [...]nodes.FetchDirection{plpgsql.FetchForward: nodes.FETCH_FORWARD, plpgsql.FetchBackward: nodes.FETCH_BACKWARD,
		plpgsql.FetchAbsolute: nodes.FETCH_ABSOLUTE, plpgsql.FetchRelative: nodes.FETCH_RELATIVE}[dir]
	// A loop fetches a row at a time, so the file of the cursor stays open between the calls; it is closed when another
	// cursor is read through here, as FETCH of SQL closes it at its end, so that at most one is open.
	if h.s.plActive != c {
		if h.s.plActive != nil {
			h.s.plActive.rows.Suspend()
		}
		h.s.plActive = c
	}
	n, err := c.run(nd, count, send)
	if err != nil {
		c.failed = true
		return nil, nil, 0, err
	}
	return cols, rows, n, nil
}

func (h *plHost) ClosePortal(name string) { h.s.dropCursor(name) }
