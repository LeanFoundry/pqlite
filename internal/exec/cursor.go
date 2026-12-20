package exec

import (
	"context"
	"database/sql/driver"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// Cursor is the rows of a SELECT, held in a temporary table of SQLite instead of in Go, which the caller reads in
// batches while it runs other statements on the same connection. The rows are those of the moment the cursor opened,
// as with a cursor of PostgreSQL.
type Cursor struct {
	x     *rewrite.ExecCtx
	table string
	last  int64
}

// OpenCursor runs the steps of the SELECT p, and keeps the rows of its last query, in order, in the temporary table
// name, which Close drops. A temporary table that a step of p made is dropped before OpenCursor returns.
func OpenCursor(x *rewrite.ExecCtx, p *rewrite.Plan, name string) (_ *Cursor, err error) {
	var c *Cursor
	saved := x.Conn.Data
	x.Conn.Data = x.Fn
	if x.Fn != nil {
		x.Fn.Cancel = x.Conn.CancelErr // pg_sleep polls it
	}
	defer func() { x.Conn.Data = saved }()
	r := &run{x: x, p: p}
	defer func() {
		if derr := r.dropTemps(); err == nil {
			err = derr
		}
		if err != nil && c != nil {
			c.Close()
		}
	}()
	for _, s := range p.Steps {
		q, ok := s.(rewrite.ExecSQL)
		if !ok || !q.Returns {
			if err := r.step(s); err != nil {
				return nil, err
			}
			continue
		}
		cols := max(len(p.Result), 1)
		names := make([]string, cols)
		marks := make([]string, cols)
		for i := range names {
			names[i], marks[i] = "c"+strconv.Itoa(i+1), "?"
		}
		create := "CREATE TEMP TABLE " + name + " (" + strings.Join(names, ", ") + ")"
		if _, err := x.Conn.Exec(x.Ctx, create); err != nil {
			return nil, r.fail(create, err)
		}
		c = &Cursor{x: x, table: name}
		insert := "INSERT INTO temp." + name + " VALUES (" + strings.Join(marks, ", ") + ")"
		err := r.rows(q, nil, func(dest []driver.Value) error {
			_, err := x.Conn.Exec(x.Ctx, insert, dest[:min(len(dest), cols)]...)
			return r.fail(insert, err)
		})
		if err != nil {
			return nil, err
		}
	}
	return c, nil // a plan without a returning query gives no cursor
}

// Fetch gives the next n rows, none when the rows are all read.
func (c *Cursor) Fetch(n int) ([][]pgtypes.Datum, error) {
	var out [][]pgtypes.Datum
	r := &run{x: c.x}
	err := r.rows(rewrite.ExecSQL{SQL: "SELECT rowid, * FROM temp." + c.table + " WHERE rowid > " + strconv.FormatInt(c.last, 10) + " ORDER BY rowid LIMIT " + strconv.Itoa(n)}, nil, func(dest []driver.Value) error {
		c.last, _ = dest[0].(int64)
		out = append(out, copyRow(dest[1:]))
		return nil
	})
	return out, err
}

// Close drops the table of the rows. It is for a cursor that is not needed any more, whether or not the caller can
// still use the connection. SQLite refuses the DROP while another statement is active on the connection, as when a
// function runs in a statement that scans rows: the caller then has the table to drop later.
func (c *Cursor) Close() error {
	_, err := c.x.Conn.Exec(context.WithoutCancel(c.x.Ctx), "DROP TABLE IF EXISTS temp."+c.table)
	return err
}

// copyRow is the Datums of a row of SQLite, which the driver reuses for the next one.
func copyRow(dest []driver.Value) []pgtypes.Datum {
	row := make([]pgtypes.Datum, len(dest))
	for i, v := range dest {
		if b, ok := v.([]byte); ok {
			v = append([]byte{}, b...)
		}
		row[i] = v
	}
	return row
}
