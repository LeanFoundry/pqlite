package wire

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

const scramBadPassword = `password authentication failed for user "postgres"`

// scramStart sends the startup packet and reads the AuthenticationSASL offer.
func scramStart(t *testing.T, s *server) *client {
	t.Helper()
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres", "database": "postgres"}})
	if m, ok := c.recv().(*pgproto3.AuthenticationSASL); !ok {
		t.Fatalf("got %T, want AuthenticationSASL", m)
	}
	return c
}

// TestOversizedSASLMessageIsRefusedBeforeItsBody sends only the header of a
// 'p' message over PostgreSQL's 1024-byte SASL limit.
func TestOversizedSASLMessageIsRefusedBeforeItsBody(t *testing.T) {
	s := startServer(t, "-auth", "scram-sha-256")
	c := scramStart(t, s)
	hdr := binary.BigEndian.AppendUint32([]byte{'p'}, 5<<20)
	if _, err := c.conn.Write(hdr); err != nil {
		t.Fatal(err)
	}
	c.expectFatal("28P01", scramBadPassword)
}

// TestSCRAMLoginsDoNotLeakInboundBudget runs two logins whose SASL messages
// are 5 MB and checks that a 7 MB query is still admitted from the 16 MB
// inbound budget afterwards, as it was before.
func TestSCRAMLoginsDoNotLeakInboundBudget(t *testing.T) {
	s := startServer(t, "-auth", "scram-sha-256", "-recv-timeout", "3s")
	dsn := fmt.Sprintf("postgres://postgres:secret@%s/postgres?sslmode=disable&default_query_exec_mode=simple_protocol", s.tcp)
	conn, err := pgxConnect(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	big := func(when string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, "SELECT 1 /*"+strings.Repeat("x", 7<<20)+"*/"); err != nil {
			t.Fatalf("7 MB query %s: %v", when, err)
		}
	}
	big("before the logins")

	for i := 0; i < 2; i++ {
		c := scramStart(t, s)
		// The send may fail once the server has refused the message and closed.
		c.fe.Send(&pgproto3.SASLInitialResponse{AuthMechanism: "SCRAM-SHA-256", Data: []byte("n,,n=,r=" + strings.Repeat("A", 5<<20))})
		c.fe.Flush()
		m := c.recv()
		if _, ok := m.(*pgproto3.AuthenticationSASLContinue); ok {
			c.fe.Send(&pgproto3.SASLResponse{Data: []byte(strings.Repeat("B", 5<<20))})
			c.fe.Flush()
			m = c.recv()
		}
		if e, ok := m.(*pgproto3.ErrorResponse); !ok || e.Severity != "FATAL" {
			t.Fatalf("login %d: got %+v, want a FATAL ErrorResponse", i, m)
		}
	}
	big("after the logins")
}
