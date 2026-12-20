package wire

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// call runs f under a context that a cancel request ends, as simpleQuery does.
func (c *conn) call(f func(ctx context.Context) error) error {
	ctx, cancel := c.cancelable()
	err := f(ctx)
	c.key.set(nil)
	cancel()
	return err
}

// execResults is the Results of Execute: the RowDescription comes from
// Describe.
type execResults struct{ *results }

func (execResults) RowDescription([]Column) {}

// flush writes everything buffered.
func (c *conn) flush() error {
	c.pending = 0
	return c.be.Flush()
}

// queue counts n bytes of replies buffered since the last flush and flushes at
// flushThreshold, so a long pipeline does not grow pgproto3's buffer without
// bound.
func (c *conn) queue(n int) error {
	c.pending += n
	if c.pending >= flushThreshold {
		return c.flush()
	}
	return nil
}

// shape sends the RowDescription or NoData that answers a Describe, and
// returns its size.
func (c *conn) shape(cols []Column, rows bool) int {
	if !rows {
		c.be.Send(&pgproto3.NoData{})
		return 5
	}
	c.be.Send(&pgproto3.RowDescription{Fields: cols})
	return 7 + 64*len(cols)
}

// extended serves one message of the extended query protocol. Replies are
// buffered until a flush, so a client may send many messages before reading.
// After an error the connection discards messages until Sync (postgres.c
// ignore_till_sync).
func (c *conn) extended(x Extended, msg pgproto3.FrontendMessage) bool {
	var err error
	defer func() { c.query = "" }() // an idle connection keeps no statement text
	n := 5                          // size of the reply
	switch m := msg.(type) {
	case *pgproto3.Parse:
		c.query = m.Query
		err = c.call(func(ctx context.Context) error { return x.Parse(ctx, m.Name, m.Query, m.ParameterOIDs) })
		if err == nil {
			c.be.Send(&pgproto3.ParseComplete{})
		}
	case *pgproto3.Bind:
		if t, ok := c.sess.(Texter); ok {
			c.query = t.StatementText(m.PreparedStatement)
		}
		err = c.call(func(ctx context.Context) error {
			return x.Bind(ctx, m.DestinationPortal, m.PreparedStatement, m.ParameterFormatCodes, m.Parameters, m.ResultFormatCodes)
		})
		if err == nil {
			c.be.Send(&pgproto3.BindComplete{})
		}
	case *pgproto3.Describe:
		switch m.ObjectType {
		case 'S':
			var types []uint32
			var cols []Column
			var rows bool
			err = c.call(func(ctx context.Context) (e error) {
				types, cols, rows, e = x.DescribeStatement(ctx, m.Name)
				return e
			})
			if err == nil || types != nil { // the statement was found: its parameters come before a revalidation error
				c.be.Send(&pgproto3.ParameterDescription{ParameterOIDs: types})
				n = 7 + 4*len(types)
			}
			if err == nil {
				n += c.shape(cols, rows)
			}
		case 'P':
			var cols []Column
			var rows bool
			err = c.call(func(ctx context.Context) (e error) {
				cols, rows, e = x.DescribePortal(ctx, m.Name)
				return e
			})
			if err == nil {
				n = c.shape(cols, rows)
			}
		default:
			err = pgerr.New("08P01", "invalid DESCRIBE message subtype %d", m.ObjectType)
		}
	case *pgproto3.Execute:
		if t, ok := c.sess.(Texter); ok {
			c.query = t.PortalText(m.Portal)
		}
		res := &results{c: c, pending: c.pending}
		var suspended bool
		err = c.call(func(ctx context.Context) (e error) {
			suspended, e = x.Execute(ctx, m.Portal, int(int32(m.MaxRows)), execResults{res})
			return e
		})
		c.pending = res.pending
		if res.err != nil {
			return false
		}
		if err == nil && suspended {
			c.be.Send(&pgproto3.PortalSuspended{})
		}
	case *pgproto3.Close:
		switch m.ObjectType {
		case 'S':
			err = x.CloseStatement(m.Name)
		case 'P':
			err = x.ClosePortal(m.Name)
		default:
			err = pgerr.New("08P01", "invalid CLOSE message subtype %d", m.ObjectType)
		}
		if err == nil {
			c.be.Send(&pgproto3.CloseComplete{})
		}
	case *pgproto3.Flush:
		return c.flush() == nil
	case *pgproto3.Sync:
		c.skip = false
		err = c.call(x.Sync)
		if c.s.stopping.Load() {
			c.sendFatal(adminShutdown())
			return false
		}
		if err != nil && !c.sendError(err) {
			return false
		}
		c.reportChanges()
		c.sendNotifies()
		c.be.Send(&pgproto3.ReadyForQuery{TxStatus: c.sess.TxStatus()})
		return c.flush() == nil
	}
	if c.s.stopping.Load() {
		c.sendFatal(adminShutdown())
		return false
	}
	if err != nil {
		c.skip = true
		return c.sendError(err) && !c.syncLost() && c.flush() == nil // PostgreSQL flushes after every error
	}
	return c.queue(n) == nil
}
