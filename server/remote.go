package server

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/wire"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

// Errorf is an error that a client gets with SQLSTATE code, for hooks such as Route and Commit to return.
func Errorf(code, format string, args ...any) error { return pgerr.New(code, format, args...) }

// DialBackend gives a Backend that runs a session on the server at the other end of nc, which ServeBackend serves
// there: what Route returns on a server whose writes another server runs. The session starts with info. ended, if
// set, runs after each message that leaves that session outside a transaction, before the client gets the result:
// a node waits there until it has applied what the other server committed. A broken nc fails the statement with
// 40001 (serialization_failure, safe to retry) before a commit and with 08007 (transaction_resolution_unknown)
// during one, and leaves the Backend idle, so that the session drops it.
func DialBackend(ctx context.Context, nc net.Conn, info RouteInfo, ended func(context.Context) error) (Backend, error) {
	return dialBackend(ctx, nc, info, ended, nil)
}

// DialBackendCancelable is DialBackend for a server that dial can reach again. dial gives the connection that the
// Backend runs on and, when the client cancels a statement, one more that carries a cancel request, so that the
// leader cancels its statement and answers it (57014 and a failed block, as in PostgreSQL) while the connection stays:
// ROLLBACK TO revives the block, and a session that keeps its Backend keeps its state. A cancel that the leader does
// not answer within a minute ends the connection as DialBackend's does.
func DialBackendCancelable(ctx context.Context, dial func(context.Context) (net.Conn, error), info RouteInfo, ended func(context.Context) error) (Backend, error) {
	nc, err := dial(ctx)
	if err != nil {
		return nil, pgerr.New("08006", "cannot reach the server that writes: %v", err)
	}
	return dialBackend(ctx, nc, info, ended, dial)
}

func dialBackend(ctx context.Context, nc net.Conn, info RouteInfo, ended func(context.Context) error, dial func(context.Context) (net.Conn, error)) (Backend, error) {
	cfg, err := pgconn.ParseConfig("host=127.0.0.1 sslmode=disable")
	if err != nil {
		nc.Close()
		return nil, err
	}
	cfg.User, cfg.Database, cfg.Password = info.User, info.Database, ""
	cfg.RuntimeParams = map[string]string{}
	for k, v := range info.Settings {
		cfg.RuntimeParams[k] = v
	}
	if info.PID != 0 {
		cfg.RuntimeParams[wire.ForwardedPIDParam] = strconv.FormatUint(uint64(info.PID), 10)
	}
	cfg.Fallbacks = nil
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return nc, nil }
	c, err := pgconn.ConnectConfig(ctx, cfg)
	if err != nil {
		nc.Close()
		var pe *pgconn.PgError
		if errors.As(err, &pe) {
			return nil, fromPgconn(pe)
		}
		return nil, pgerr.New("08006", "cannot reach the server that writes: %v", err)
	}
	h, err := c.Hijack()
	if err != nil {
		nc.Close()
		return nil, err
	}
	r := &remote{nc: h.Conn, fe: h.Frontend, tx: h.TxStatus, ended: ended, stmts: map[string]string{}, portals: map[string]string{}}
	if dial != nil {
		r.cancel = func() bool { return sendCancel(dial, h.PID, h.SecretKey) }
	}
	return r, nil
}

// sendCancel asks the server that dial reaches to cancel the statement of the backend pid, and waits until it has
// taken the request (it closes the connection then). It tells whether it did.
func sendCancel(dial func(context.Context) (net.Conn, error), pid uint32, key []byte) bool {
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	nc, err := dial(ctx)
	if err != nil {
		return false
	}
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(10 * time.Second))
	buf, err := (&pgproto3.CancelRequest{ProcessID: pid, SecretKey: key}).Encode(nil)
	if err != nil {
		return false
	}
	if _, err := nc.Write(buf); err != nil {
		return false
	}
	io.Copy(io.Discard, nc)
	return true
}

// remote is a Backend on another server, spoken to over the PostgreSQL protocol.
type remote struct {
	nc    net.Conn
	fe    *pgproto3.Frontend
	tx    byte
	ended func(context.Context) error
	skip  bool  // an extended-protocol message failed: the server ignores the rest until Sync
	err   error // the connection broke: every later call returns it

	cancel         func() bool       // asks the server to cancel the statement in flight, nil if it cannot be asked: see watch
	pipe           bool              // extended-protocol messages have gone since the last Sync or query string
	keeps          bool              // the server said pqlite.keeps: see Backend.Keeps
	catGen         uint64            // the last pqlite.catgen of the server: see Backend.CatalogGen
	commits        bool              // the message in flight may commit a transaction
	cut            bool              // watch cuts the link when ctx ends, with no cancel request: see Fail
	stmts, portals map[string]string // the SQL of each prepared statement and portal
}

var _ Backend = (*remote)(nil)

func (r *remote) Simple(ctx context.Context, sql string, w wire.Results) error {
	r.pipe = false
	r.commits = r.tx == 'I' || mayCommit(sql)
	return r.run(ctx, w, func() error { return r.send(&pgproto3.Query{String: sql}) }, nil)
}

func (r *remote) Parse(ctx context.Context, name, sql string, paramTypes []uint32) error {
	r.pipe = true
	r.stmts[name] = sql
	return r.step(ctx, &pgproto3.Parse{Name: name, Query: sql, ParameterOIDs: paramTypes})
}

func (r *remote) Bind(ctx context.Context, portal, statement string, paramFormats []int16, params [][]byte, resultFormats []int16) error {
	r.pipe = true
	r.portals[portal] = r.stmts[statement]
	return r.step(ctx, &pgproto3.Bind{DestinationPortal: portal, PreparedStatement: statement, ParameterFormatCodes: paramFormats, Parameters: params, ResultFormatCodes: resultFormats})
}

func (r *remote) DescribeStatement(ctx context.Context, name string) ([]uint32, []wire.Column, bool, error) {
	if r.err != nil {
		return nil, nil, false, r.err
	}
	if r.skip {
		return nil, nil, false, pgerr.New("25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	r.pipe, r.commits = true, false
	defer r.watch(ctx)()
	r.fe.Send(&pgproto3.Describe{ObjectType: 'S', Name: name})
	if err := r.send(&pgproto3.Flush{}); err != nil {
		return nil, nil, false, r.fail(ctx, err)
	}
	var types []uint32
	for {
		msg, err := r.fe.Receive()
		if err != nil {
			return nil, nil, false, r.fail(ctx, err)
		}
		switch msg := msg.(type) {
		case *pgproto3.ParameterDescription:
			types = append([]uint32(nil), msg.ParameterOIDs...)
		case *pgproto3.NoData:
			return types, nil, false, nil
		case *pgproto3.RowDescription:
			cols := make([]wire.Column, len(msg.Fields))
			for i, f := range msg.Fields {
				cols[i] = f
				cols[i].Name = append([]byte(nil), f.Name...)
			}
			return types, cols, true, nil
		case *pgproto3.ErrorResponse:
			r.skip = true
			return nil, nil, false, fromWire(msg)
		}
	}
}

func (r *remote) ClosePortal(name string) error {
	r.pipe = true
	delete(r.portals, name)
	return r.step(context.Background(), &pgproto3.Close{ObjectType: 'P', Name: name})
}

func (r *remote) Execute(ctx context.Context, portal string, maxRows int, w wire.Results) (bool, error) {
	r.pipe = true
	if r.skip {
		return false, pgerr.New("25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	r.commits = mayCommit(r.portals[portal])
	suspended := false
	err := r.run(ctx, w, func() error {
		r.fe.Send(&pgproto3.Execute{Portal: portal, MaxRows: uint32(maxRows)})
		return r.send(&pgproto3.Flush{})
	}, &suspended)
	return suspended, err
}

func (r *remote) Sync(ctx context.Context) error {
	if r.err != nil {
		return nil // the message that broke the connection reported it
	}
	r.skip, r.pipe = false, false
	r.commits = r.tx == 'I'
	return r.run(ctx, nil, func() error { return r.send(&pgproto3.Sync{}) }, nil)
}

func (r *remote) TxStatus() byte { return r.tx }

func (r *remote) Keeps() bool { return r.keeps }

func (r *remote) Broken() error { return r.err }

func (r *remote) CatalogGen() uint64 { return r.catGen }

// failQuery is what Fail sends to make the server fail the transaction: it names a column that does not exist.
const failQuery = "SELECT pqlite_this_transaction_failed_on_the_node_that_routes_it"

// failTimeout is how long Fail waits for the server: a server that does not answer ends the connection.
var failTimeout = 30 * time.Second

// Fail makes the server's transaction fail by an error of its own, as an error here fails the session's. Inside a
// pipeline the server then skips what follows up to Sync, which rolls back an implicit transaction; in a block
// the query string leaves it failed, so that COMMIT rolls it back. A server that has failed or ended its transaction
// needs nothing. Once failTimeout has passed it cuts the link at once, with no cancel request and no grace.
func (r *remote) Fail(error) {
	if r.err != nil || r.skip {
		return
	}
	r.cut = true
	defer func() { r.cut = false }()
	ctx, stop := context.WithTimeout(context.Background(), failTimeout)
	defer stop()
	if r.pipe {
		r.step(ctx, &pgproto3.Parse{Name: "pqlite_failed", Query: failQuery})
	} else if r.tx == 'T' {
		r.Simple(ctx, failQuery, nil)
	}
}

func (r *remote) Close() {
	if r.err == nil {
		r.fe.Send(&pgproto3.Terminate{})
		_ = r.fe.Flush()
		r.err = pgerr.New("08003", "the connection to the server that writes is closed")
	}
	r.nc.Close()
}

// send writes m and every message buffered before it.
func (r *remote) send(m pgproto3.FrontendMessage) error {
	r.fe.Send(m)
	return r.fe.Flush()
}

// step sends one extended-protocol message that the server answers with a completion or an error.
func (r *remote) step(ctx context.Context, m pgproto3.FrontendMessage) error {
	if r.err != nil {
		return r.err
	}
	if r.skip {
		return pgerr.New("25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	r.commits = false
	defer r.watch(ctx)()
	r.fe.Send(m)
	if err := r.send(&pgproto3.Flush{}); err != nil {
		return r.fail(ctx, err)
	}
	for {
		msg, err := r.fe.Receive()
		if err != nil {
			return r.fail(ctx, err)
		}
		switch msg := msg.(type) {
		case *pgproto3.ParseComplete, *pgproto3.BindComplete, *pgproto3.CloseComplete:
			return nil
		case *pgproto3.ErrorResponse:
			r.skip = true
			return fromWire(msg)
		}
	}
}

// run sends what start sends and passes the results to w. With suspended set it is an Execute, which ends at its
// completion; otherwise it reads up to ReadyForQuery.
func (r *remote) run(ctx context.Context, w wire.Results, start func() error, suspended *bool) error {
	if r.err != nil {
		return r.err
	}
	defer r.watch(ctx)()
	if err := start(); err != nil {
		if r.tx == 'I' {
			r.commits = false // a statement that was not sent whole began no transaction there
		}
		return r.fail(ctx, err)
	}
	var first error
	keep := func(err error) {
		if first == nil {
			first = err
		}
	}
	var cp wire.Copier
	for {
		msg, err := r.fe.Receive()
		if err != nil {
			return r.fail(ctx, err)
		}
		switch msg := msg.(type) {
		case *pgproto3.RowDescription:
			w.RowDescription(msg.Fields)
		case *pgproto3.DataRow:
			if err := w.DataRow(msg.Values); err != nil {
				keep(err)
			}
		case *pgproto3.CommandComplete:
			w.Complete(string(msg.CommandTag))
			if suspended != nil {
				return first
			}
		case *pgproto3.EmptyQueryResponse:
			w.Empty()
			if suspended != nil {
				return first
			}
		case *pgproto3.PortalSuspended:
			*suspended = true
			return first
		case *pgproto3.ParameterStatus:
			r.keeps = r.keeps || msg.Name == "pqlite.keeps"
			if msg.Name == "pqlite.catgen" {
				r.catGen, _ = strconv.ParseUint(msg.Value, 10, 64)
			}
		case *pgproto3.NoticeResponse:
			if w != nil {
				w.Notice(fromWire((*pgproto3.ErrorResponse)(msg)))
			}
		case *pgproto3.ErrorResponse:
			keep(fromWire(msg))
			if suspended != nil {
				r.skip = true
				return first
			}
		case *pgproto3.CopyInResponse:
			if err := r.copyIn(ctx, w, len(msg.ColumnFormatCodes)); err != nil {
				return r.fail(ctx, err)
			}
		case *pgproto3.CopyOutResponse:
			if cp = copierOf(w); cp != nil {
				cp.CopyOut(len(msg.ColumnFormatCodes))
			}
		case *pgproto3.CopyData:
			if cp != nil {
				if err := cp.CopyData(msg.Data); err != nil {
					keep(err)
				}
			}
		case *pgproto3.CopyDone:
			if cp != nil {
				cp.CopyDone()
			}
		case *pgproto3.ReadyForQuery:
			r.tx = msg.TxStatus
			if first == nil && r.tx == 'I' && r.ended != nil {
				first = r.ended(ctx)
			}
			return first
		}
	}
}

// copyIn passes the client's COPY FROM STDIN data to the server; the server answers with the statement's result.
func (r *remote) copyIn(ctx context.Context, w wire.Results, ncols int) error {
	cp := copierOf(w)
	if cp == nil {
		return r.send(&pgproto3.CopyFail{Message: "COPY FROM STDIN has no client here"})
	}
	cr, err := cp.CopyIn(ncols)
	if err != nil {
		return r.send(&pgproto3.CopyFail{Message: err.Error()})
	}
	n := 0
	for {
		p, err := cr.Next(ctx)
		if err == io.EOF {
			return r.send(&pgproto3.CopyDone{})
		}
		if err != nil {
			return r.send(&pgproto3.CopyFail{Message: err.Error()})
		}
		r.fe.Send(&pgproto3.CopyData{Data: p})
		if n += len(p); n >= 64<<10 {
			n = 0
			if err := r.fe.Flush(); err != nil {
				return err
			}
		}
	}
}

// cancelGrace is how long a canceled statement has to end on a server that was asked to cancel it.
const cancelGrace = time.Minute

// watch makes reads and writes fail once ctx ends, or, for a Backend that can ask the server, asks the server to cancel
// the statement and leaves the connection to carry its answer, which fails them only after cancelGrace (Fail's calls cut at once instead); the call it
// returns stops that.
func (r *remote) watch(ctx context.Context) func() {
	if r.cancel == nil || r.cut {
		stop := context.AfterFunc(ctx, func() { r.nc.SetDeadline(time.Unix(1, 0)) })
		return func() { stop() }
	}
	var mu sync.Mutex
	var grace *time.Timer
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		if !r.cancel() {
			r.nc.SetDeadline(time.Unix(1, 0))
			return
		}
		mu.Lock()
		grace = time.AfterFunc(cancelGrace, func() { r.nc.SetDeadline(time.Unix(1, 0)) })
		mu.Unlock()
	})
	return func() {
		if stop() {
			return
		}
		<-done // the request is on its way: it must not reach the next statement
		mu.Lock()
		if grace != nil {
			grace.Stop()
		}
		mu.Unlock()
	}
}

// fail breaks the Backend after an error of the connection. A cancel ends the connection too, and while a message that
// may commit is in flight the outcome there is not known: it is 08007 then, not a cancel.
func (r *remote) fail(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if r.commits {
		r.err = pgerr.New("08007", "the connection to the server that writes ended during a commit, whose outcome is unknown: %v", err)
	} else {
		r.err = pgerr.New("40001", "the connection to the server that writes ended before the transaction committed: %v", err)
	}
	r.tx = 'I'
	r.nc.Close()
	if errors.Is(err, context.Canceled) && !r.commits {
		return err // the transaction there went with the connection: the session's block fails (endedThere)
	}
	return r.err
}

// mayCommit tells whether sql, run inside a transaction, may commit it; when unsure it says yes.
func mayCommit(sql string) bool {
	s := strings.ToUpper(sql)
	return strings.Contains(s, "COMMIT") || strings.Contains(s, "END")
}

func copierOf(w wire.Results) wire.Copier {
	for w != nil {
		if c, ok := w.(wire.Copier); ok {
			return c
		}
		u, ok := w.(interface{ Unwrap() wire.Results })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}

func fromWire(m *pgproto3.ErrorResponse) *pgerr.Error {
	return &pgerr.Error{Severity: m.Severity, Code: m.Code, Message: m.Message, Detail: m.Detail, Hint: m.Hint, Where: m.Where,
		Position: int(m.Position), InternalPosition: int(m.InternalPosition), InternalQuery: m.InternalQuery,
		Schema: m.SchemaName, Table: m.TableName, Column: m.ColumnName, DataType: m.DataTypeName, Constraint: m.ConstraintName}
}

func fromPgconn(e *pgconn.PgError) *pgerr.Error {
	return &pgerr.Error{Severity: e.Severity, Code: e.Code, Message: e.Message, Detail: e.Detail, Hint: e.Hint, Where: e.Where,
		Position: int(e.Position), InternalPosition: int(e.InternalPosition), InternalQuery: e.InternalQuery,
		Schema: e.SchemaName, Table: e.TableName, Column: e.ColumnName, DataType: e.DataTypeName, Constraint: e.ConstraintName}
}
