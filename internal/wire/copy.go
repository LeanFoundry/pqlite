package wire

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// Copier is implemented by the Results the connection passes to Simple and
// Execute, for a statement that moves rows over the COPY sub-protocol (text
// format only). A wrapper around the Results that embeds the interface hides it.
// CopyIn and CopyOut send the response that starts the transfer; the session
// finishes with Complete as for any statement. A statement that fails after
// CopyIn returns the error: the client's remaining CopyData, CopyDone and
// CopyFail messages are dropped.
type Copier interface {
	// CopyIn sends CopyInResponse for ncols columns, flushes it and returns the
	// reader of what the client sends.
	CopyIn(ncols int) (CopyReader, error)
	// CopyOut sends CopyOutResponse for ncols columns.
	CopyOut(ncols int)
	// CopyData sends one CopyData message. The error is the client's, as for
	// DataRow. p is copied before CopyData returns.
	CopyData(p []byte) error
	// CopyDone sends CopyDone.
	CopyDone()
}

// CopyReader gives the messages of a COPY FROM STDIN.
type CopyReader interface {
	// Next waits for the next CopyData and returns a copy of its payload (empty
	// payloads are possible), or io.EOF at CopyDone. CopyFail is 57014 "COPY from
	// stdin failed", any other message type but Flush and Sync (which are
	// ignored) is 08P01 (the message is not read, and the connection ends with
	// FATAL 08P01 after the statement's error is sent), and a closed connection
	// is 08006. When ctx ends while the
	// connection waits for a message, Next returns context.Cause(ctx); a message
	// that is arriving is still read to its end. Every error is final: Next
	// returns it again.
	Next(ctx context.Context) ([]byte, error)
}

var _ Copier = (*results)(nil)

func (r *results) CopyIn(ncols int) (CopyReader, error) {
	r.c.be.Send(&pgproto3.CopyInResponse{ColumnFormatCodes: make([]uint16, ncols)})
	r.pending = 0
	if r.err = r.c.flush(); r.err != nil {
		return nil, r.err
	}
	return &copyReader{r: r}, nil
}

func (r *results) CopyOut(ncols int) {
	r.c.be.Send(&pgproto3.CopyOutResponse{ColumnFormatCodes: make([]uint16, ncols)})
}

func (r *results) CopyData(p []byte) error {
	if r.err != nil {
		return r.err
	}
	r.c.be.Send(&pgproto3.CopyData{Data: p})
	r.pending += 5 + len(p)
	if r.pending >= flushThreshold {
		r.pending = 0
		r.err = r.c.be.Flush()
	}
	return r.err
}

func (r *results) CopyDone() { r.c.be.Send(&pgproto3.CopyDone{}) }

// copyMsgType reports whether a message of type t may arrive during COPY IN:
// CopyData, CopyDone, CopyFail, Flush or Sync.
func copyMsgType(t byte) bool {
	switch t {
	case 'd', 'c', 'f', 'H', 'S':
		return true
	}
	return false
}

// errCopyStray is what readMsg returns for a message type that may not arrive
// during COPY IN, before it reads the length of the message.
var errCopyStray = errors.New("wire: unexpected message type during COPY from stdin")

type copyReader struct {
	r   *results
	err error
}

func (cr *copyReader) Next(ctx context.Context) ([]byte, error) {
	for cr.err == nil {
		msg, err := cr.read(ctx)
		if err != nil {
			cr.err = err
			break
		}
		switch m := msg.(type) {
		case *pgproto3.CopyData:
			return append([]byte(nil), m.Data...), nil
		case *pgproto3.CopyDone:
			cr.err = io.EOF
		case *pgproto3.CopyFail:
			cr.err = pgerr.New("57014", "COPY from stdin failed: %s", m.Message)
		case *pgproto3.Flush, *pgproto3.Sync:
		}
	}
	return nil, cr.err
}

// read waits for one message. While it waits at a message boundary, the end of
// ctx wakes the read (conn.intr); netReader keeps a message that has begun
// going.
func (cr *copyReader) read(ctx context.Context) (pgproto3.FrontendMessage, error) {
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	c := cr.r.c
	if cr.r.pending > 0 || c.pending > 0 { // readMsg may drop what is buffered, as a Notice since the last call
		cr.r.pending = 0
		if err := c.flush(); err != nil {
			cr.r.err = err
			return nil, err
		}
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		c.intr.Store(true)
		c.nc.SetReadDeadline(time.Now())
	})
	c.copying = true
	msg, err := c.readMsg(0)
	c.copying = false
	if !stop() {
		<-done
	}
	c.intr.Store(false)
	if err == nil {
		return msg, nil
	}
	var pe *pgerr.Error
	switch {
	case err == errCopyStray:
		c.lost = true
		return nil, pgerr.New("08P01", "unexpected message type 0x%02X during COPY from stdin", c.msgType)
	case errors.As(err, &pe), c.s.stopping.Load():
		return nil, err
	case isTimeout(err) && !c.midMsg && ctx.Err() != nil:
		return nil, context.Cause(ctx)
	case isTimeout(err) || err == errBudgetTimeout:
		cr.r.err = err // the stream has lost its place: close without a reply
		return nil, err
	}
	return nil, pgerr.New("08006", "unexpected EOF on client connection with an open transaction")
}
