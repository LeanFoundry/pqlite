package session

import (
	"context"
	"database/sql/driver"
	"errors"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// Writer is the writer connection inside a write transaction: a Commit hook gets the one of the transaction it
// commits, and the server's BeginWrite opens one. Its statements are SQLite's, not PostgreSQL's, and a Commit hook's
// writes through it are not in the segments. Another goroutine may use it while the hook waits.
type Writer struct {
	conn      *sqlitex.Conn
	commit    func() error
	rollback  func() error // nil in a Commit hook, whose transaction rolls back when the hook returns an error
	done      bool
	committed bool // commit ran and succeeded
	notes     []wire.Notification
}

// NewWriter is the Writer of conn, which commit and rollback end.
func NewWriter(conn *sqlitex.Conn, commit, rollback func() error) *Writer {
	return &Writer{conn: conn, commit: commit, rollback: rollback}
}

var (
	errWriterDone   = errors.New("the write transaction has ended")
	errHookRollback = errors.New("a Commit hook rolls its transaction back by returning an error")
)

// Notifications are the notifications that the transaction sends when it commits, in the order of their first sending,
// each channel and payload once; only a Commit hook of a server with Config.ReplicateNotify has any. The hook delivers
// them on every node once the change applies, with Handler.DeliverNotifications.
func (w *Writer) Notifications() []wire.Notification { return w.notes }

// Exec runs a statement and returns the number of rows it changed.
func (w *Writer) Exec(ctx context.Context, sql string, args ...driver.Value) (int64, error) {
	if w.done {
		return 0, errWriterDone
	}
	return w.conn.Exec(ctx, sql, args...)
}

// Query runs a statement and returns its rows, which the caller must close.
func (w *Writer) Query(ctx context.Context, sql string, args ...driver.Value) (driver.Rows, error) {
	if w.done {
		return nil, errWriterDone
	}
	rows, err := w.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ApplySegments applies another node's segments: each Changeset, which must apply with no conflict, then each DDL.
// A DDL such as CREATE INDEX on an expression calls pqlite's functions for the rows already there, with the default
// environment (an index expression is immutable).
func (w *Writer) ApplySegments(ctx context.Context, segs []sqlitex.Segment) error {
	if w.done {
		return errWriterDone
	}
	saved := w.conn.Data
	w.conn.Data = &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	defer func() { w.conn.Data = saved }()
	return w.conn.ApplySegments(ctx, segs)
}

// Commit commits the transaction and ends the Writer.
func (w *Writer) Commit() error {
	if w.done {
		return errWriterDone
	}
	w.done = true
	err := w.commit()
	w.committed = err == nil
	return err
}

// callCommit runs the Commit hook with a Writer of conn and tells whether the transaction committed. The hook must
// commit before it returns nil, and one that commits and then returns an error has committed all the same: the error
// says so, and the session goes on as after a commit.
func (h *Handler) callCommit(ctx context.Context, conn *sqlitex.Conn, segs []sqlitex.Segment, notes []wire.Notification, commit func() error) (committed bool, err error) {
	w := NewWriter(conn, commit, nil)
	w.notes = notes
	err = h.commit(ctx, segs, w)
	switch {
	case err == nil && !w.committed:
		err = pgerr.PqliteInternal("the Commit hook returned without committing the transaction")
	case err != nil && w.committed:
		const text = "the transaction committed on this node, but the Commit hook failed: "
		var pe *pgerr.Error
		if errors.As(err, &pe) {
			c := *pe
			c.Message = text + pe.Message
			err = &c
		} else {
			err = pgerr.New("58000", "%s%v", text, err)
		}
	}
	return w.committed, err
}

// Rollback rolls the transaction back and ends the Writer. A Commit hook's Writer refuses it.
func (w *Writer) Rollback() error {
	if w.rollback == nil {
		return errHookRollback
	}
	if w.done {
		return errWriterDone
	}
	w.done = true
	return w.rollback()
}
