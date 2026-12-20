package conc

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// rawConn is a protocol-level client for tests that pgx would hide: it can
// stall, stop reading, and see the server's FATAL errors in order.
type rawConn struct {
	t    *testing.T
	conn net.Conn
	fe   *pgproto3.Frontend
}

// dialRaw connects over TCP; see harness.DialTCP for rcvbuf.
func dialRaw(t *testing.T, addr string, rcvbuf int) *rawConn {
	t.Helper()
	conn, err := harness.DialTCP(addr, rcvbuf, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &rawConn{t: t, conn: conn, fe: pgproto3.NewFrontend(conn, conn)}
}

func (c *rawConn) send(msgs ...pgproto3.FrontendMessage) {
	c.t.Helper()
	for _, m := range msgs {
		c.fe.Send(m)
	}
	if err := c.fe.Flush(); err != nil {
		c.t.Fatal(err)
	}
}

// untilReady reads to the next ReadyForQuery and returns the server error on
// the way, if any.
func (c *rawConn) untilReady() *pgproto3.ErrorResponse {
	c.t.Helper()
	var errResp *pgproto3.ErrorResponse
	for {
		c.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		m, err := c.fe.Receive()
		if err != nil {
			c.t.Fatalf("receive: %v", err)
		}
		switch m := m.(type) {
		case *pgproto3.ErrorResponse:
			e := *m
			errResp = &e
		case *pgproto3.ReadyForQuery:
			return errResp
		}
	}
}

func (c *rawConn) startup() {
	c.t.Helper()
	c.send(&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersionNumber,
		Parameters:      map[string]string{"user": harness.User, "database": harness.Database},
	})
	if e := c.untilReady(); e != nil {
		c.t.Fatalf("startup: %s %s", e.Code, e.Message)
	}
}

func (c *rawConn) query(sql string) {
	c.t.Helper()
	c.send(&pgproto3.Query{String: sql})
	if e := c.untilReady(); e != nil {
		c.t.Fatalf("%s: %s %s", sql, e.Code, e.Message)
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// expectFatal reads until the server sends a FATAL error with the SQLSTATE
// code and a message containing msg, between min and max after since, and
// then closes the connection.
func (c *rawConn) expectFatal(code, msg string, since time.Time, min, max time.Duration) {
	c.t.Helper()
	c.conn.SetReadDeadline(since.Add(max + 5*time.Second))
	for {
		m, err := c.fe.Receive()
		if err != nil {
			c.t.Fatalf("no FATAL %s from the server after %v: %v", code, time.Since(since), err)
		}
		e, ok := m.(*pgproto3.ErrorResponse)
		if !ok {
			continue
		}
		elapsed := time.Since(since)
		if e.Severity != "FATAL" || e.Code != code || !strings.Contains(e.Message, msg) {
			c.t.Fatalf("got %s %s %q, want FATAL %s containing %q", e.Severity, e.Code, e.Message, code, msg)
		}
		if elapsed < min || elapsed > max {
			c.t.Errorf("FATAL %s after %v, want between %v and %v", code, elapsed, min, max)
		}
		break
	}
	c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if m, err := c.fe.Receive(); err == nil {
		c.t.Fatalf("got %T after the FATAL, want the connection closed", m)
	} else if isTimeout(err) {
		c.t.Fatal("connection still open 5 s after the FATAL")
	}
}

// expectSilentClose fails unless the server closes the connection without a
// message, between min and max after since.
func (c *rawConn) expectSilentClose(since time.Time, min, max time.Duration) {
	c.t.Helper()
	c.conn.SetReadDeadline(since.Add(max + 5*time.Second))
	m, err := c.fe.Receive()
	elapsed := time.Since(since)
	if err == nil {
		c.t.Fatalf("got %T, want the connection closed without a message", m)
	} else if isTimeout(err) {
		c.t.Fatalf("connection still open after %v", elapsed)
	}
	if elapsed < min || elapsed > max {
		c.t.Errorf("closed after %v, want between %v and %v", elapsed, min, max)
	}
}

func TestIdleInTransactionTerminated(t *testing.T) {
	srv := harness.Start(t, "idle_in_transaction_session_timeout=2s")
	other := srv.ConnectN(t, 1)[0]
	setup(t, other)
	c := dialRaw(t, srv.Addr(), 0)
	c.startup()
	c.query("BEGIN")
	c.query("UPDATE counter SET n = n + 1")
	since := time.Now()
	c.expectFatal("25P03", "idle-in-transaction", since, 1800*time.Millisecond, 5*time.Second)

	// The transaction was rolled back and the writer lock released.
	if err := harness.Exec(ctxFor(t, 5*time.Second), other, "INSERT INTO log VALUES (1)"); err != nil {
		t.Fatalf("write after the idle transaction was ended: %v", err)
	}
	if n := queryInt(t, other, "SELECT n FROM counter"); n != 0 {
		t.Errorf("counter is %d, want 0: the ended transaction's write must be rolled back", n)
	}
}

func TestSendTimeoutDropsStalledReader(t *testing.T) {
	const (
		limit   = 2 * time.Second
		queries = 16
		bodyLen = 1 << 20
	)
	srv := harness.Start(t, "pqlite.send_timeout=2s")
	literal := "SELECT '" + strings.Repeat("x", bodyLen) + "'"

	// The server serves this query to a client that reads: only the missing
	// reads make the next client's failure.
	good := srv.ConnectN(t, 1)[0]
	results, err := good.Exec(ctxFor(t, 30*time.Second), literal).ReadAll()
	if err != nil {
		t.Fatalf("1 MB literal for a client that reads: %v", err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0][0]) != bodyLen {
		t.Fatalf("1 MB literal came back as %d results, want one row of %d bytes", len(results), bodyLen)
	}

	c := dialRaw(t, srv.Addr(), 4096)
	c.startup()

	// Sixteen of those queries are far more than the socket buffers hold. The
	// writer runs apart because the server stops reading once it blocks on
	// sending.
	q, err := (&pgproto3.Query{String: literal}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range queries {
			if _, err := c.conn.Write(q); err != nil {
				return
			}
		}
	}()

	time.Sleep(limit + 1500*time.Millisecond)

	// Now read. A server that is still waiting for this client would deliver
	// all sixteen replies and then go quiet; a dropped client sees the
	// connection end first.
	buf := make([]byte, 64<<10)
	total := 0
	deadline := time.Now().Add(20 * time.Second)
	for {
		c.conn.SetReadDeadline(deadline)
		n, err := c.conn.Read(buf)
		total += n
		if err == nil {
			if total >= queries*bodyLen {
				t.Fatalf("read all %d replies: the server did not drop a client that stopped reading for %v", queries, limit)
			}
			continue
		}
		if isTimeout(err) {
			t.Fatalf("connection still open after %v without reading; read %d bytes", limit+1500*time.Millisecond, total)
		}
		t.Logf("connection ended after %d bytes: %v", total, err)
		break
	}
	if total >= queries*bodyLen {
		t.Errorf("client received all %d replies before the connection ended", queries)
	}

	// The server still answers, and the read slot of the dropped statement is
	// free: five reads at once all finish within a few seconds.
	if err := harness.Exec(ctxFor(t, 15*time.Second), good, "SELECT 1"); err != nil {
		t.Fatalf("server after the drop: %v", err)
	}
	conns := srv.ConnectN(t, 5)
	errs := make([]error, len(conns))
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = harness.Exec(ctxFor(t, 5*time.Second), c, "SELECT pqlite_test_read(200)")
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("read %d after the drop: %v", i, err)
		}
	}
}

func TestStalledStartupDropped(t *testing.T) {
	const limit = 2 * time.Second
	srv := harness.Start(t, "authentication_timeout=2s")
	for name, prefix := range map[string][]byte{
		"silent":                 nil,
		"partial startup packet": {0, 0, 0, 8},
	} {
		t.Run(name, func(t *testing.T) {
			c := dialRaw(t, srv.Addr(), 0)
			since := time.Now()
			if len(prefix) > 0 {
				if _, err := c.conn.Write(prefix); err != nil {
					t.Fatal(err)
				}
			}
			c.expectSilentClose(since, limit*9/10, limit+2*time.Second)
		})
	}
	c := srv.ConnectN(t, 1)[0]
	if err := harness.Exec(ctxFor(t, 15*time.Second), c, "SELECT 1"); err != nil {
		t.Errorf("server after the stalled startups: %v", err)
	}
}

// TestStalledAuthenticationDropped stops after the server's SCRAM offer.
func TestStalledAuthenticationDropped(t *testing.T) {
	const limit = 2 * time.Second
	srv := harness.StartWith(t, harness.Options{
		Auth:     "scram-sha-256",
		Password: "secret",
		Settings: []string{"authentication_timeout=2s"},
	})
	c := dialRaw(t, srv.Addr(), 0)
	since := time.Now()
	c.send(&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersionNumber,
		Parameters:      map[string]string{"user": harness.User, "database": harness.Database},
	})
	c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	m, err := c.fe.Receive()
	if err != nil {
		t.Fatalf("receive: %v", err)
	}
	if _, ok := m.(*pgproto3.AuthenticationSASL); !ok {
		t.Fatalf("got %T, want AuthenticationSASL", m)
	}
	c.expectSilentClose(since, limit*9/10, limit+2*time.Second)

	conn, err := srv.Connect(ctxFor(t, 15*time.Second))
	if err != nil {
		t.Fatalf("login after the stalled one: %v", err)
	}
	conn.Close(context.Background())
}
