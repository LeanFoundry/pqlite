package wire

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

const (
	maxStartupPacket = 10000 // MAX_STARTUP_PACKET_LENGTH
	maxSASLMessage   = 1024  // PG_MAX_SASL_MESSAGE_LENGTH
	readBufferSize   = 4096
	flushThreshold   = 8192 // bytes of result rows buffered before a write

	cancelRequestCode = 1234<<16 | 5678
	sslRequestCode    = 1234<<16 | 5679
	gssEncRequestCode = 1234<<16 | 5680
)

// conn is one client connection. Its buffers are a 4 KB read buffer plus
// pgproto3's 8 KB chunk and write buffers; a message over 64 KB holds a
// buffer only while it is handled.
type conn struct {
	s   *Server
	nc  net.Conn
	br  *bufio.Reader
	fr  frameReader
	be  *pgproto3.Backend
	ctx context.Context

	trusted bool   // ServeTrusted: no password
	keeps   bool   // pqlite.keeps was sent, see reportChanges
	catGen  uint64 // the last pqlite.catgen sent, see reportChanges

	rdl     time.Time // deadline for a message's first byte: authentication_timeout, then idle_in_transaction_session_timeout or transaction_timeout in a transaction; zero otherwise
	rdlTx   bool      // rdl is the end of the transaction, not the idle time in it
	inMsg   bool      // a message is arriving: every read gets recv_timeout
	mdl     time.Time // deadline for all of a message over 64 KB: recv_timeout + 1 s per 64 KB; zero otherwise
	held    int64     // inbound budget reserved for the current message
	msgType byte
	badBody bool // the last readMsg could not decode a message that it read whole: the stream is still in step

	midMsg  bool        // the first byte of the current message has arrived; kept after readMsg returns
	copying bool        // readMsg is waiting for COPY IN data: a type other than d, c, f, H, S fails before its length is checked
	lost    bool        // a stray message was read in COPY IN: the connection ends after the statement's error
	intr    atomic.Bool // a COPY wait is interrupted: a read at a message boundary returns at once (copy.go)
	wake    atomic.Bool // the session has notifications to send (Notifier): set by watchNotify, cleared by sendNotifies
	waiting atomic.Bool // serve waits for the next message, so that wake may end the wait

	sess     Session
	key      *cancelKey
	reported []Param // the parameter values the client has been sent
	skip     bool    // an extended-protocol message failed: discard messages until Sync
	pending  int     // bytes of extended-protocol replies buffered since the last flush

	query string // text of the statement being served, for the error log
}

func newConn(s *Server, nc net.Conn) *conn {
	c := &conn{s: s, nc: nc}
	c.br = bufio.NewReaderSize(netReader{c}, readBufferSize)
	c.fr.br = c.br
	c.resetBackend()
	return c
}

func (c *conn) resetBackend() {
	c.be = pgproto3.NewBackend(&c.fr, c)
	c.be.SetMaxBodyLen(c.s.cfg.MaxMessageSize)
}

// netReader applies the read deadline before every read of the socket.
type netReader struct{ c *conn }

func (r netReader) Read(p []byte) (int, error) {
	c := r.c
	for {
		d := c.rdl
		if c.inMsg {
			if t := time.Now().Add(c.s.cfg.RecvTimeout); d.IsZero() || t.Before(d) {
				d = t
			}
			if !c.mdl.IsZero() && c.mdl.Before(d) {
				d = c.mdl
			}
		}
		c.nc.SetReadDeadline(d)
		if c.s.stopping.Load() || c.intr.Load() && !c.inMsg || c.wake.Load() && c.waiting.Load() && !c.inMsg { // checked after the set: Shutdown's and the interrupt's own deadline must win
			c.nc.SetReadDeadline(time.Now())
		}
		n, err := c.nc.Read(p)
		// A timeout before the deadline d is an interrupt, and only two end the read: the end of a COPY wait at a message
		// boundary (conn.intr), and a wake of the wait for the next message. The others read on: an interrupt inside
		// a message, a wake that cannot end the wait (a COPY), and a deadline that watchNotify set late, after the
		// connection had sent the notifications and cleared wake.
		if n == 0 && isTimeout(err) && !c.s.stopping.Load() && (d.IsZero() || time.Now().Before(d)) {
			cut := c.intr.Load() && !c.inMsg
			woken := c.wake.Load() && c.waiting.Load() && !c.inMsg
			if !cut && !woken {
				continue
			}
		}
		return n, err
	}
}

// Write applies the write deadline; pgproto3 flushes through it.
func (c *conn) Write(p []byte) (int, error) {
	c.nc.SetWriteDeadline(time.Now().Add(c.s.cfg.SendTimeout))
	n, err := c.nc.Write(p)
	if err != nil && isTimeout(err) && c.s.cfg.Log != nil {
		c.s.cfg.Log("client %s stopped reading: dropped after pqlite.send_timeout (%v)", c.nc.RemoteAddr(), c.s.cfg.SendTimeout)
	}
	return n, err
}

func fatal(code, format string, args ...any) *pgerr.Error {
	e := pgerr.New(code, format, args...)
	e.Severity = "FATAL"
	return e
}

func adminShutdown() *pgerr.Error {
	return fatal(pgerr.AdminShutdown, "terminating connection due to administrator command")
}

// sendFatal sends e as FATAL and gives up on write errors.
func (c *conn) sendFatal(e *pgerr.Error) {
	if e.Severity != "FATAL" {
		cp := *e
		cp.Severity = "FATAL"
		e = &cp
	}
	c.be.Send(errorFrame{e})
	c.be.Flush()
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isNetErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// endMessage releases the inbound budget of the message just handled and, for
// a large message, drops pgproto3's buffer for it so an idle connection holds
// none.
func (c *conn) endMessage() {
	if c.held > 0 {
		if c.pending > 0 {
			c.flush() // resetBackend drops replies still buffered; a write error shows on the next one
		}
		c.s.budget.release(c.held)
		c.held = 0
		c.resetBackend()
	}
}

// errSASLLength reports a SASL message over maxSASLMessage.
var errSASLLength = errors.New("wire: SASL message too long")

// readMsg reads the next message. It releases the reservation of the previous
// message, reads the 5-byte header itself, refuses an oversized message before
// its body is read (one over maxLen bytes, if maxLen is not 0, with
// errSASLLength), reserves budget for a large one, and only then lets pgproto3
// decode it. A *pgerr.Error result is a protocol violation to report; any
// other error is a closed or stalled connection.
func (c *conn) readMsg(maxLen int) (pgproto3.FrontendMessage, error) {
	c.endMessage()
	c.inMsg, c.midMsg, c.badBody = false, false, false
	if _, err := c.br.Peek(1); err != nil {
		return nil, err
	}
	c.inMsg, c.midMsg = true, true
	defer func() { c.inMsg, c.mdl = false, time.Time{} }()
	hdr, err := c.br.Peek(5)
	if err != nil {
		return nil, err
	}
	c.msgType = hdr[0]
	if c.copying && !copyMsgType(c.msgType) {
		return nil, errCopyStray
	}
	n := int(int32(binary.BigEndian.Uint32(hdr[1:])))
	if n < 4 {
		return nil, fatal("08P01", "invalid message length: %d", n)
	}
	if maxLen > 0 && n > maxLen {
		return nil, errSASLLength
	}
	body := n - 4
	if body > c.s.cfg.MaxMessageSize {
		return nil, fatal("54000", "message of %d bytes exceeds pqlite.max_message_size (%d bytes)", body, c.s.cfg.MaxMessageSize)
	}
	if body > smallMessage {
		if !c.s.budget.acquire(int64(body), c.s.cfg.RecvTimeout, c.s.ctx.Done()) {
			return nil, errBudgetTimeout
		}
		c.held = int64(body)
		c.mdl = time.Now().Add(c.s.cfg.RecvTimeout + time.Duration(body)*time.Second/smallMessage)
	}
	c.fr.remain = 5 + body
	msg, err := c.be.Receive()
	if err != nil {
		if isNetErr(err) && c.fr.remain > 0 { // the body did not arrive; pgproto3 reports a short body as io.EOF
			return nil, err
		}
		if strings.HasPrefix(err.Error(), "unknown message type") {
			return nil, fatal("08P01", "invalid frontend message type %d", c.msgType)
		}
		c.badBody = true
		return nil, fatal("08P01", "%s", badBodyText(c.msgType))
	}
	return msg, nil
}

// badBodyText is the text of PostgreSQL's ERROR 08P01 for a malformed message of type typ: pgproto3 does not say
// which of its checks failed, so this is the one that the usual fault of that type raises (a string without its
// NUL, a field cut short, data after the end).
func badBodyText(typ byte) string {
	switch typ {
	case 'Q', 'P', 'D', 'C':
		return "invalid string in message"
	case 'B', 'E', 'F':
		return "insufficient data left in message"
	}
	return "invalid message format"
}

// rejectMessage answers the message just read, which could not be served, with e. As for any error in the extended
// protocol, the connection then discards messages until Sync (postgres.c ignore_till_sync); the other messages are
// answered with ReadyForQuery. PostgreSQL decodes a message after it has decided to ignore it, so a malformed one
// that is ignored is no error.
func (c *conn) rejectMessage(e *pgerr.Error) bool {
	if c.skip && c.msgType != 'S' {
		return true
	}
	if !c.sendError(e) {
		return false
	}
	if f, ok := c.sess.(Failer); ok {
		f.Fail(e)
	}
	switch c.msgType {
	case 'P', 'B', 'E', 'D', 'C', 'H':
		c.skip = true
	default:
		c.skip = false
		c.be.Send(&pgproto3.ReadyForQuery{TxStatus: c.sess.TxStatus()})
	}
	return c.flush() == nil
}

var errBudgetTimeout = errors.New("wire: timed out waiting for inbound message budget")

func (c *conn) serve() {
	// A panic that nothing below recovered (the session recovers those of its statements) ends this connection only: the
	// client is told if it can still be, the stack goes to the log, and the server goes on. It runs after the other
	// deferred calls, which release what the connection holds.
	defer func() {
		if r := recover(); r != nil {
			if c.s.cfg.Log != nil {
				c.s.cfg.Log("panic in a connection: %v\n%s", r, debug.Stack())
			}
			c.sendFatal(pgerr.PqliteInternal("%v", r))
		}
	}()
	defer c.endMessage()
	c.rdl = time.Now().Add(c.s.cfg.AuthTimeout)
	st, ok := c.handshake()
	if !ok {
		return
	}
	defer c.s.leave()

	ctx, cancel := context.WithCancel(c.s.ctx)
	defer cancel()
	c.ctx = ctx
	c.rdl = time.Time{}

	c.be.Send(&pgproto3.AuthenticationOk{})
	sess, err := c.s.cfg.Handler.Open(ctx, st)
	if err != nil {
		c.sendFatal(asPgErr(err))
		return
	}
	defer sess.Close()
	c.sess = sess
	pid, key := c.s.register(st.Minor)
	defer c.s.unregister(pid)
	c.key = key
	c.reported = sess.Params()
	for _, p := range c.reported {
		c.be.Send(&pgproto3.ParameterStatus{Name: p.Name, Value: p.Value})
	}
	c.be.Send(&pgproto3.BackendKeyData{ProcessID: pid, SecretKey: key.key})
	if n, ok := sess.(Notifier); ok {
		n.SetPID(pid)
		go c.watchNotify(ctx, n)
	}
	c.be.Send(&pgproto3.ReadyForQuery{TxStatus: sess.TxStatus()})
	if c.be.Flush() != nil {
		return
	}

	for {
		c.rdlTx = false
		if it, ok := sess.(IdleTimer); ok {
			if d, tx := it.IdleTimeout(); d > 0 {
				c.rdl, c.rdlTx = time.Now().Add(d), tx
			}
		}
		var msg pgproto3.FrontendMessage
		for {
			if c.sendNotifies() && c.flush() != nil {
				return
			}
			c.waiting.Store(true)
			msg, err = c.readMsg(0)
			c.waiting.Store(false)
			if err != nil && c.wake.Load() && isTimeout(err) && !c.midMsg && (c.rdl.IsZero() || time.Now().Before(c.rdl)) {
				continue // the wait was cut for notifications: send them, then wait on with the same deadline
			}
			break
		}
		if c.badBody {
			e := *asPgErr(err)
			e.Severity = "ERROR"
			if !c.rejectMessage(&e) {
				return
			}
			continue
		}
		if err != nil {
			c.fail(err)
			return
		}
		c.rdl = time.Time{}
		more := c.dispatch(msg)
		c.endMessage()
		if !more {
			return
		}
	}
}

// watchNotify ends the wait for a message when the session has notifications to send. It only sets the flag and the
// deadline; the goroutine of the connection does the sending.
func (c *conn) watchNotify(ctx context.Context, n Notifier) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.Wake():
			c.wake.Store(true)
			c.nc.SetReadDeadline(time.Now())
		}
	}
}

// sendNotifies sends the notifications that wait and reports whether there were any, unless the session is in a transaction block: they wait for its
// end, and are sent before the ReadyForQuery that follows it (PostgresMain, postgres.c:4615).
func (c *conn) sendNotifies() (sent bool) {
	n, ok := c.sess.(Notifier)
	if !ok {
		return false
	}
	c.wake.Store(false)
	if c.sess.TxStatus() != 'I' {
		return false
	}
	for _, m := range n.Notifications() {
		c.be.Send(&pgproto3.NotificationResponse{PID: m.PID, Channel: m.Channel, Payload: m.Payload})
		sent = true
	}
	return sent
}

// fail reports a protocol violation to the client, or the end of an idle
// transaction or of a transaction that outlived transaction_timeout (c.rdl is
// only set then, once authenticated); a closed or stalled connection is just
// dropped.
func (c *conn) fail(err error) {
	var pe *pgerr.Error
	switch {
	case c.s.stopping.Load():
		c.sendFatal(adminShutdown())
	case errors.As(err, &pe):
		c.sendFatal(pe)
	case isTimeout(err) && !c.rdl.IsZero() && !time.Now().Before(c.rdl) && c.rdlTx:
		c.sendFatal(fatal(pgerr.TransactionTimeout, "terminating connection due to transaction timeout"))
	case isTimeout(err) && !c.rdl.IsZero() && !time.Now().Before(c.rdl):
		c.sendFatal(fatal(pgerr.IdleInTransactionSessionTimeout, "terminating connection due to idle-in-transaction timeout"))
	}
}

func (c *conn) dispatch(msg pgproto3.FrontendMessage) bool {
	if c.skip {
		switch msg.(type) {
		case *pgproto3.Sync, *pgproto3.Terminate:
		default:
			return true
		}
	}
	switch m := msg.(type) {
	case *pgproto3.Query:
		return c.simpleQuery(m.String)
	case *pgproto3.Terminate:
		return false
	case *pgproto3.CopyData, *pgproto3.CopyDone, *pgproto3.CopyFail:
		return true // what a failed COPY left in flight; postgres.c accepts and ignores it
	case *pgproto3.FunctionCall:
		return c.rejectMessage(pgerr.New("0A000", "fast-path function calls are not supported in pqlite yet"))
	case *pgproto3.Parse, *pgproto3.Bind, *pgproto3.Describe, *pgproto3.Execute, *pgproto3.Close, *pgproto3.Flush, *pgproto3.Sync:
		if x, ok := c.sess.(Extended); ok {
			return c.extended(x, msg)
		}
	}
	c.sendFatal(fatal("08P01", "invalid frontend message type %d", c.msgType))
	return false
}

// sendError sends err as an ErrorResponse. An error with severity FATAL is sent
// and ends the connection, as ereport(FATAL) ends the backend: sendError
// reports false for it, and no ReadyForQuery follows.
func (c *conn) sendError(err error) bool {
	e := asPgErr(err)
	if e.Severity == "FATAL" {
		c.sendFatal(e)
		return false
	}
	if c.s.cfg.Log != nil {
		c.s.cfg.Log("ERROR:  %s (SQLSTATE %s)\nSTATEMENT:  %s", e.Message, e.Code, c.query)
	}
	c.be.Send(errorFrame{e})
	return true
}

func asPgErr(err error) *pgerr.Error {
	var pe *pgerr.Error
	switch {
	case errors.As(err, &pe):
		return pe
	case errors.Is(err, context.Canceled):
		return pgerr.New("57014", "canceling statement due to user request")
	}
	return pgerr.PqliteInternal("%s", err)
}

// cancelable is the context of a statement, which a cancel request ends. A statement that goes on after it caught the
// cancel gets another from Rearm; cancel ends them all.
func (c *conn) cancelable() (context.Context, context.CancelFunc) {
	var mu sync.Mutex
	var cancels []context.CancelFunc
	var arm func() context.Context
	arm = func() context.Context {
		ctx, cancel := context.WithCancel(c.ctx)
		mu.Lock()
		cancels = append(cancels, cancel)
		mu.Unlock()
		c.key.set(cancel)
		return WithRearm(ctx, arm)
	}
	ctx := arm()
	return ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		for _, cancel := range cancels {
			cancel()
		}
	}
}

func (c *conn) simpleQuery(sql string) bool {
	ctx, cancel := c.cancelable()
	res := &results{c: c}
	c.query = sql
	defer func() { c.query = "" }() // an idle connection keeps no statement text
	err := c.sess.Simple(ctx, sql, res)
	c.key.set(nil)
	cancel()
	if res.err != nil {
		return false
	}
	if c.s.stopping.Load() {
		c.sendFatal(adminShutdown())
		return false
	}
	if err != nil {
		if !c.sendError(err) || c.syncLost() {
			return false
		}
	}
	c.reportChanges()
	c.sendNotifies()
	c.be.Send(&pgproto3.ReadyForQuery{TxStatus: c.sess.TxStatus()})
	return c.flush() == nil
}

// syncLost ends the connection after the error of a statement that read a
// message it could not accept, as postgres.c does: PostgreSQL cannot tell
// where the next message begins. It reports whether it did.
func (c *conn) syncLost() bool {
	if c.lost {
		c.sendFatal(fatal("08P01", "terminating connection because protocol synchronization was lost"))
	}
	return c.lost
}

// reportChanges sends a ParameterStatus for each reported parameter whose
// value differs from the last one sent, as PostgreSQL does before
// ReadyForQuery.
func (c *conn) reportChanges() {
	now := c.sess.Params()
	for i, p := range now {
		if i >= len(c.reported) || c.reported[i] != p {
			c.be.Send(&pgproto3.ParameterStatus{Name: p.Name, Value: p.Value})
		}
	}
	c.reported = now
	// A forwarded connection learns when the session starts to hold state that only it has (Backend.Keeps).
	if k, ok := c.sess.(interface{ Keeps() bool }); ok && c.trusted && !c.keeps && k.Keeps() {
		c.be.Send(&pgproto3.ParameterStatus{Name: "pqlite.keeps", Value: "on"})
		c.keeps = true
	}
	// and when its catalog writes have grown, which may change what a statement that it described returns
	if g, ok := c.sess.(interface{ CatalogGen() uint64 }); ok && c.trusted && g.CatalogGen() != c.catGen {
		c.catGen = g.CatalogGen()
		c.be.Send(&pgproto3.ParameterStatus{Name: "pqlite.catgen", Value: strconv.FormatUint(c.catGen, 10)})
	}
}

// results streams one query's output through pgproto3's write buffer,
// flushing every flushThreshold bytes.
type results struct {
	c       *conn
	dr      pgproto3.DataRow
	pending int
	err     error
}

func (r *results) RowDescription(cols []Column) {
	r.c.be.Send(&pgproto3.RowDescription{Fields: cols})
	r.pending += 64 * len(cols)
}

func (r *results) DataRow(values [][]byte) error {
	if r.err != nil {
		return r.err
	}
	r.dr.Values = values
	r.c.be.Send(&r.dr)
	r.pending += 7 + 4*len(values)
	for _, v := range values {
		r.pending += len(v)
	}
	if r.pending >= flushThreshold {
		r.pending = 0
		r.err = r.c.be.Flush()
	}
	return r.err
}

func (r *results) Complete(tag string) {
	r.c.be.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
}

func (r *results) Empty() { r.c.be.Send(&pgproto3.EmptyQueryResponse{}) }

func (r *results) Notice(e *pgerr.Error) {
	r.c.be.Send(noticeFrame{e})
	r.pending += 64 + len(e.Message)
	if r.err == nil && r.pending >= flushThreshold {
		r.pending = 0
		r.err = r.c.be.Flush()
	}
}

// handshake reads the startup packets, answers SSL and GSS requests with N,
// serves cancel requests, negotiates the protocol version and authenticates.
// It reports whether a session may start; on false it has already told the
// client why, if there was anything to tell. As in PostgreSQL, each of the SSL
// and GSS requests is answered once, and data the client sent before the
// answer is a protocol violation.
func (c *conn) handshake() (Startup, bool) {
	var st Startup
	var sslDone, gssDone bool
	for {
		msg, minor, err := c.readStartupPacket()
		if err != nil {
			c.failStartup(err)
			return st, false
		}
		switch m := msg.(type) {
		case *pgproto3.SSLRequest, *pgproto3.GSSEncRequest:
			done, code, what := &sslDone, uint32(sslRequestCode), "SSL request"
			if _, ok := m.(*pgproto3.GSSEncRequest); ok {
				done, code, what = &gssDone, gssEncRequestCode, "GSSAPI encryption request"
			}
			if *done {
				c.sendFatal(unsupportedProtocol(code))
				return st, false
			}
			*done = true
			if _, err := c.Write([]byte{'N'}); err != nil {
				return st, false
			}
			if c.br.Buffered() > 0 {
				e := fatal("08P01", "received unencrypted data after %s", what)
				e.Detail = "This could be either a client-software bug or evidence of an attempted man-in-the-middle attack."
				c.sendFatal(e)
				return st, false
			}
		case *pgproto3.CancelRequest:
			c.s.cancelRequest(m.ProcessID, m.SecretKey)
			return st, false
		case *pgproto3.StartupMessage:
			return c.startupMessage(m, minor)
		}
	}
}

// failStartup reports a startup failure. A timeout here is the authentication
// timeout, which PostgreSQL only logs.
func (c *conn) failStartup(err error) {
	var pe *pgerr.Error
	switch {
	case c.s.stopping.Load(): // PostgreSQL drops a starting backend silently
	case errors.As(err, &pe):
		c.sendFatal(pe)
	case isTimeout(err) && !time.Now().Before(c.rdl) && c.s.cfg.Log != nil:
		c.s.cfg.Log("client %s: canceling authentication due to timeout", c.nc.RemoteAddr())
	}
}

// readStartupPacket reads one length-prefixed startup-phase packet. A 3.x
// version other than 3.0 and 3.2 is decoded as 3.2; minor is the minor
// version the client asked for.
func (c *conn) readStartupPacket() (msg pgproto3.FrontendMessage, minor int, err error) {
	hdr, err := c.br.Peek(4)
	if err != nil {
		return nil, 0, err
	}
	n := int(binary.BigEndian.Uint32(hdr))
	if n < 8 || n-4 > maxStartupPacket {
		return nil, 0, errInvalidStartup
	}
	pkt := make([]byte, n)
	if _, err := io.ReadFull(c.br, pkt); err != nil {
		return nil, 0, err
	}
	code := binary.BigEndian.Uint32(pkt[4:8])
	if code>>16 != 1234 { // not SSLRequest, GSSENCRequest or CancelRequest
		if code>>16 != 3 {
			return nil, 0, unsupportedProtocol(code)
		}
		minor = int(code & 0xffff)
		if code != pgproto3.ProtocolVersion30 && code != pgproto3.ProtocolVersion32 {
			binary.BigEndian.PutUint32(pkt[4:8], pgproto3.ProtocolVersion32)
		}
	}
	if n == 9 && pkt[8] == 0 && code>>16 == 3 { // no parameters: pgproto3 wants a pair, PostgreSQL lacks a user name
		return &pgproto3.StartupMessage{ProtocolVersion: code, Parameters: map[string]string{}}, minor, nil
	}
	c.fr.pre = pkt
	msg, err = c.be.ReceiveStartupMessage()
	if err != nil {
		if code == cancelRequestCode {
			return nil, 0, errInvalidStartup
		}
		return nil, 0, fatal("08P01", "%v", err)
	}
	return msg, minor, nil
}

// errInvalidStartup is a startup packet PostgreSQL drops without telling the
// client.
var errInvalidStartup = errors.New("wire: invalid startup packet")

func unsupportedProtocol(code uint32) *pgerr.Error {
	return fatal("0A000", "unsupported frontend protocol %d.%d: server supports 3.0 to 3.2", code>>16, code&0xffff)
}

func (c *conn) startupMessage(m *pgproto3.StartupMessage, minor int) (Startup, bool) {
	st := Startup{Params: map[string]string{}}
	var unknown []string
	for k, v := range m.Parameters {
		switch {
		case strings.HasPrefix(k, "_pq_."):
			unknown = append(unknown, k)
		case k == "user":
			st.User = v
		case k == "database":
			st.Database = v
		case k == ForwardedPIDParam && c.trusted:
			if pid, err := strconv.ParseUint(v, 10, 32); err == nil {
				st.Forwarded, st.PID = true, uint32(pid)
			}
		default:
			st.Params[k] = v
		}
	}
	st.Minor = min(minor, 2)
	if minor > 2 || len(unknown) > 0 {
		sort.Strings(unknown)
		c.be.Send(&pgproto3.NegotiateProtocolVersion{
			NewestMinorProtocol: uint32(3<<16 | st.Minor),
			UnrecognizedOptions: unknown,
		})
	}
	if st.User == "" {
		c.sendFatal(fatal("28000", "no PostgreSQL user name specified in startup packet"))
		return st, false
	}
	if !c.s.admit() {
		c.sendFatal(fatal("53300", "sorry, too many clients already"))
		return st, false
	}
	ok := false
	defer func() {
		if !ok {
			c.s.leave()
		}
	}()
	if st.Database == "" {
		st.Database = st.User
	}
	if e := c.authenticate(st.User); e != nil {
		c.failStartup(e)
		return st, false
	}
	ok = true
	return st, true
}

// authenticate checks the user against the configured one. It returns the
// error to report, or an I/O error to drop the connection with.
func (c *conn) authenticate(user string) error {
	if c.s.cfg.Auth == AuthTrust || c.trusted {
		if user != c.s.cfg.User {
			return fatal("28000", `role "%s" does not exist`, user)
		}
		return nil
	}
	c.be.Send(&pgproto3.AuthenticationSASL{AuthMechanisms: []string{scramMechanism}})
	if err := c.be.Flush(); err != nil {
		return err
	}
	c.be.SetAuthType(pgproto3.AuthTypeSASL)
	msg, err := c.readSASL(user)
	if err != nil {
		return err
	}
	first, ok := msg.(*pgproto3.SASLInitialResponse)
	if !ok {
		return fatal("08P01", "expected SASL response, got message type %d", c.msgType)
	}
	if first.AuthMechanism != scramMechanism {
		return fatal("08P01", "client selected an invalid SASL authentication mechanism")
	}
	x := &scramExchange{v: c.s.verifier}
	serverFirst, err := x.first(string(first.Data))
	if err != nil {
		return fatal("08P01", "%v", err)
	}
	c.be.Send(&pgproto3.AuthenticationSASLContinue{Data: []byte(serverFirst)})
	if err := c.be.Flush(); err != nil {
		return err
	}
	c.be.SetAuthType(pgproto3.AuthTypeSASLContinue)
	msg, err = c.readSASL(user)
	if err != nil {
		return err
	}
	resp, ok := msg.(*pgproto3.SASLResponse)
	if !ok {
		return fatal("08P01", "expected SASL response, got message type %d", c.msgType)
	}
	serverFinal, proved, err := x.final(string(resp.Data))
	if err != nil {
		return fatal("08P01", "%v", err)
	}
	if !proved || user != c.s.cfg.User {
		return passwordFailed(user)
	}
	c.be.Send(&pgproto3.AuthenticationSASLFinal{Data: []byte(serverFinal)})
	return nil
}

func passwordFailed(user string) *pgerr.Error {
	return fatal("28P01", `password authentication failed for user "%s"`, user)
}

// readSASL reads one SASL message. As PostgreSQL does, it fails a message over
// maxSASLMessage bytes like a wrong password, before any of its body is read.
func (c *conn) readSASL(user string) (pgproto3.FrontendMessage, error) {
	msg, err := c.readMsg(maxSASLMessage)
	if err == errSASLLength {
		return nil, passwordFailed(user)
	}
	return msg, err
}
