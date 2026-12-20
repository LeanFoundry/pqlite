// Package wire serves the PostgreSQL frontend/backend protocol: listeners,
// startup, authentication, the simple-query loop, cancel keys and I/O
// deadlines. It hands every query to a Handler and knows nothing of SQL.
package wire

import (
	"context"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// Handler opens one Session per authenticated connection.
type Handler interface {
	// Open runs after authentication. An error is sent to the client as a
	// FATAL ErrorResponse (a *pgerr.Error keeps its SQLSTATE) and the
	// connection is closed.
	Open(ctx context.Context, st Startup) (Session, error)
}

// Startup is what the client sent in its startup packet.
type Startup struct {
	User, Database string
	// Params holds the other startup parameters, without the _pq_. options.
	Params map[string]string
	// Minor is the negotiated protocol minor version: 0, 1 or 2.
	Minor int
	// Forwarded says that another node forwards the connection (ServeTrusted) for one of its own sessions, whose process
	// ID is PID: the notifications that this session sends carry it. A client that is not trusted cannot set them.
	Forwarded bool
	PID       uint32
}

// ForwardedPIDParam is the startup parameter in which a node that forwards a session (see Startup.Forwarded) gives its
// process ID. A trusted connection strips it from Startup.Params.
const ForwardedPIDParam = "pqlite.pid"

// Param is one ParameterStatus entry.
type Param struct{ Name, Value string }

// Column describes one result column in a RowDescription.
type Column = pgproto3.FieldDescription

// Session serves one connection. The connection calls it from one goroutine.
type Session interface {
	// Params returns the reported parameters with their current values, in
	// sending order. The connection sends them all at startup and, after each
	// query, those whose value changed.
	Params() []Param
	// TxStatus is the ReadyForQuery status: 'I', 'T' or 'E'.
	TxStatus() byte
	// Simple runs the text of one Query message and writes its results to w.
	// A returned error becomes an ErrorResponse: a *pgerr.Error is sent as is,
	// a context.Canceled error as 57014, anything else as XX000. The
	// connection sends ReadyForQuery afterwards, except after an error with
	// severity FATAL: it is sent and the connection closes. The methods of
	// Extended follow the same rule. ctx is cancelled by a cancel
	// request and when the server closes.
	Simple(ctx context.Context, sql string, w Results) error
	// Close runs when the connection ends.
	Close()
}

// Notification is one NOTIFY for a session that listens: the process ID of the session that sent it, the channel
// and the payload.
type Notification struct {
	PID              uint32
	Channel, Payload string
}

// Notifier is implemented by a Session that supports LISTEN. The connection sends the notifications as
// NotificationResponse, before each ReadyForQuery with status 'I' and while it waits for the next message, but
// never inside a transaction block (ProcessNotifyInterrupt, async.c:1834).
type Notifier interface {
	// SetPID gives the session the process ID that the connection reported in BackendKeyData, which is the PID of its
	// own notifications.
	SetPID(pid uint32)
	// Wake receives a value when Notifications has something new. It has room for one value and is never closed.
	Wake() <-chan struct{}
	// Notifications returns and forgets the notifications that wait, oldest first.
	Notifications() []Notification
}

// IdleTimer is implemented by a Session that limits how long its connection
// waits for the next message. The connection asks before each wait; when the
// time passes it sends FATAL 25P03, or FATAL 25P04 if the limit is that of the
// transaction, and closes, which calls Session.Close.
type IdleTimer interface {
	// IdleTimeout returns the wait allowed now, or 0 for no limit. txTimeout
	// says that the limit is the end of the transaction (transaction_timeout)
	// and not the idle time in it.
	IdleTimeout() (d time.Duration, txTimeout bool)
}

// Extended is implemented by a Session that serves the extended query
// protocol. A Session without it answers Parse, Bind, Describe, Execute, Close,
// Flush and Sync with FATAL 08P01, as for any unknown message. Each method
// serves one message: a returned error becomes an ErrorResponse as for Simple,
// and the connection then discards messages until Sync. Names reach the
// methods as the client sent them, unchecked for UTF-8. ctx is cancelled by a
// cancel request and when the server closes.
type Extended interface {
	// Parse stores the statement name ("" is the unnamed one). A type of 0 in
	// paramTypes is left to the session to infer.
	Parse(ctx context.Context, name, sql string, paramTypes []uint32) error
	// Bind creates the portal. params alias the message buffer: keep copies only.
	// A nil param is NULL. Format codes are as sent: one code applies to all.
	Bind(ctx context.Context, portal, statement string, paramFormats []int16, params [][]byte, resultFormats []int16) error
	// DescribeStatement answers with ParameterDescription, then RowDescription
	// if rows, else NoData. paramTypes is non-nil (empty for no parameters)
	// once the statement is found. With an error, a non-nil paramTypes is sent
	// as ParameterDescription before the error, as PostgreSQL does when
	// revalidating the statement fails; a nil one sends nothing.
	DescribeStatement(ctx context.Context, name string) (paramTypes []uint32, cols []Column, rows bool, err error)
	// DescribePortal answers with RowDescription if rows, else NoData.
	DescribePortal(ctx context.Context, name string) (cols []Column, rows bool, err error)
	// Execute calls w.DataRow, then w.Complete or w.Empty when the portal is
	// done. w.RowDescription sends nothing here: Describe does. maxRows is 0 or
	// less for all rows. suspended means PortalSuspended instead of a
	// completion.
	Execute(ctx context.Context, portal string, maxRows int, w Results) (suspended bool, err error)
	// CloseStatement and ClosePortal drop the named object; a missing one is not
	// an error.
	CloseStatement(name string) error
	ClosePortal(name string) error
	// Sync ends the implicit transaction. The connection sends ReadyForQuery
	// after it, also when it fails.
	Sync(ctx context.Context) error
}

// Failer is implemented by a Session whose transaction block an error aborts. The connection calls Fail after it has
// sent err itself, for a message that it could not decode, which the session never saw: PostgreSQL's ERROR aborts
// the transaction then too, so the next statement is 25P02.
type Failer interface {
	Fail(err error)
}

// Texter is implemented by a Session that can tell the text of its statements and portals. The connection logs it
// with the error of a Bind or an Execute, and asks the session for it so that it keeps no text of its own, which
// would outlive a statement that DEALLOCATE or the end of a transaction drops.
type Texter interface {
	// StatementText returns the text of the statement name, "" if there is none.
	StatementText(name string) string
	// PortalText returns the text of the statement of the portal name, "" if there is none.
	PortalText(name string) string
}

// Results receives the output of one simple query. A statement-by-statement
// sequence is RowDescription, DataRow*, Complete; a statement without rows
// calls Complete alone; an empty query calls Empty. Notice may come between
// any two of them.
type Results interface {
	RowDescription(cols []Column)
	// DataRow sends one row; a nil value is NULL. The error is the client's
	// (stopped reading, gone): the statement should stop and return it.
	DataRow(values [][]byte) error
	Complete(tag string)
	Empty()
	// Notice sends e as a NoticeResponse.
	Notice(e *pgerr.Error)
}
