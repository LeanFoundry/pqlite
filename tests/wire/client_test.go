package wire

import (
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

type client struct {
	t    *testing.T
	conn net.Conn
	fe   *pgproto3.Frontend
}

func dial(t *testing.T, network, addr string) *client {
	t.Helper()
	conn, err := net.Dial(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &client{t: t, conn: conn, fe: pgproto3.NewFrontend(conn, conn)}
}

func (c *client) send(msgs ...pgproto3.FrontendMessage) {
	c.t.Helper()
	for _, m := range msgs {
		c.fe.Send(m)
	}
	if err := c.fe.Flush(); err != nil {
		c.t.Fatal(err)
	}
}

// recv returns the next backend message, valid until the next call.
func (c *client) recv() pgproto3.BackendMessage {
	c.t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	m, err := c.fe.Receive()
	if err != nil {
		c.t.Fatalf("receive: %v", err)
	}
	return m
}

// expectClosed fails unless the server closes the connection within d.
func (c *client) expectClosed(d time.Duration) {
	c.t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(d))
	if m, err := c.fe.Receive(); err == nil {
		c.t.Fatalf("expected the connection to close, got %T", m)
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		c.t.Fatalf("connection still open after %v", d)
	}
}

type startupResult struct {
	negotiate *pgproto3.NegotiateProtocolVersion
	params    [][2]string
	key       pgproto3.BackendKeyData
	txStatus  byte
}

// startup sends a startup packet with the given version code and reads up to
// ReadyForQuery. It fails on an ErrorResponse.
func (c *client) startup(version uint32, params map[string]string) startupResult {
	c.t.Helper()
	c.send(&pgproto3.StartupMessage{ProtocolVersion: version, Parameters: params})
	var r startupResult
	for {
		switch m := c.recv().(type) {
		case *pgproto3.NegotiateProtocolVersion:
			cp := *m
			cp.UnrecognizedOptions = append([]string(nil), m.UnrecognizedOptions...)
			r.negotiate = &cp
		case *pgproto3.AuthenticationOk:
		case *pgproto3.ParameterStatus:
			r.params = append(r.params, [2]string{m.Name, m.Value})
		case *pgproto3.BackendKeyData:
			r.key = pgproto3.BackendKeyData{ProcessID: m.ProcessID, SecretKey: append([]byte(nil), m.SecretKey...)}
		case *pgproto3.ReadyForQuery:
			r.txStatus = m.TxStatus
			return r
		case *pgproto3.ErrorResponse:
			c.t.Fatalf("startup failed: %s %s", m.Code, m.Message)
		default:
			c.t.Fatalf("unexpected %T during startup", m)
		}
	}
}

type queryResult struct {
	rows []string
	tags []string
	err  *pgproto3.ErrorResponse
}

// readUntilReady collects DataRow first values, command tags and the error
// until ReadyForQuery.
func (c *client) readUntilReady() queryResult {
	c.t.Helper()
	var r queryResult
	for {
		switch m := c.recv().(type) {
		case *pgproto3.RowDescription, *pgproto3.EmptyQueryResponse:
		case *pgproto3.DataRow:
			r.rows = append(r.rows, string(m.Values[0]))
		case *pgproto3.CommandComplete:
			r.tags = append(r.tags, string(m.CommandTag))
		case *pgproto3.ErrorResponse:
			cp := *m
			r.err = &cp
		case *pgproto3.ReadyForQuery:
			return r
		default:
			c.t.Fatalf("unexpected %T", m)
		}
	}
}

func (c *client) query(sql string) queryResult {
	c.t.Helper()
	c.send(&pgproto3.Query{String: sql})
	return c.readUntilReady()
}

func trustStartup(c *client) startupResult {
	c.t.Helper()
	return c.startup(pgproto3.ProtocolVersion30, map[string]string{"user": "postgres", "database": "postgres"})
}
