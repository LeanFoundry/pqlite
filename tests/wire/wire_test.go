package wire

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
	"github.com/jackc/pgx/v5/pgproto3"
)

const protocol39 = 3<<16 | 9

func TestSSLRequestAnsweredN(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.SSLRequest{})
	var b [1]byte
	c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.conn.Read(b[:]); err != nil || b[0] != 'N' {
		t.Fatalf("SSLRequest answer = %q, %v; want N", b[:], err)
	}
	trustStartup(c) // the same connection continues in plain text
}

func TestStartup(t *testing.T) {
	s := startServer(t)
	for _, tc := range []struct {
		name    string
		version uint32
		keyLen  int
	}{
		{"protocol 3.0", pgproto3.ProtocolVersion30, 4},
		{"protocol 3.2", pgproto3.ProtocolVersion32, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dial(t, "tcp", s.tcp)
			r := c.startup(tc.version, map[string]string{"user": "postgres", "database": "postgres"})
			if r.negotiate != nil {
				t.Fatalf("unexpected NegotiateProtocolVersion %+v", r.negotiate)
			}
			if r.txStatus != 'I' || r.key.ProcessID == 0 || len(r.key.SecretKey) != tc.keyLen {
				t.Fatalf("txStatus %c, key %+v; want I and a %d-byte key", r.txStatus, r.key, tc.keyLen)
			}
			if q := c.query("SELECT 1"); q.err != nil || len(q.rows) != 1 || q.rows[0] != "1" || q.tags[0] != "SELECT 1" {
				t.Fatalf("SELECT 1 = %+v", q)
			}
		})
	}
}

func TestUnknownMinorVersionIsNegotiated(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	r := c.startup(protocol39, map[string]string{"user": "postgres", "database": "postgres"})
	if r.negotiate == nil || r.negotiate.NewestMinorProtocol != pgproto3.ProtocolVersion32 || len(r.negotiate.UnrecognizedOptions) != 0 {
		t.Fatalf("negotiate = %+v, want protocol 3.2 and no options", r.negotiate)
	}
	if q := c.query("SELECT 1"); q.err != nil || q.rows[0] != "1" {
		t.Fatalf("SELECT 1 after negotiation = %+v", q)
	}
}

func TestUnknownProtocolOptionIsNegotiated(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	r := c.startup(pgproto3.ProtocolVersion30, map[string]string{"user": "postgres", "_pq_.zz": "1", "_pq_.aa": "1"})
	if r.negotiate == nil || r.negotiate.NewestMinorProtocol != pgproto3.ProtocolVersion30 ||
		strings.Join(r.negotiate.UnrecognizedOptions, ",") != "_pq_.aa,_pq_.zz" {
		t.Fatalf("negotiate = %+v, want protocol 3.0 and the sorted options", r.negotiate)
	}
}

func TestUnsupportedMajorVersion(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.StartupMessage{ProtocolVersion: 2 << 16, Parameters: map[string]string{"user": "postgres"}})
	e, ok := c.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "0A000" {
		t.Fatalf("got %+v, want FATAL 0A000", e)
	}
	c.expectClosed(5 * time.Second)
}

// TestParameterStatusMatchesRecording compares the startup ParameterStatus
// messages with tests/golden/wire/startup_params.tsv, recorded from
// PostgreSQL 18.7 by tests/golden/wire/record.sh as user postgres. The sets
// must have the same names and the same values, except server_version: the
// recording has the distribution suffix ("18.7 (Debian ...)"), so pqlite's
// value must be the recording's first word and its own suffix, "(pqlite <version>)".
func TestParameterStatusMatchesRecording(t *testing.T) {
	raw, err := os.ReadFile("../golden/wire/startup_params.tsv")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		name, value, _ := strings.Cut(line, "\t")
		want[name] = value
	}
	if len(want) != 15 {
		t.Fatalf("recording has %d parameters, want 15", len(want))
	}
	s := harness.Start(t)
	for _, version := range []uint32{pgproto3.ProtocolVersion30, pgproto3.ProtocolVersion32} {
		c := dial(t, "tcp", s.Addr())
		r := c.startup(version, map[string]string{"user": "postgres", "database": "postgres"})
		got := map[string]string{}
		for _, p := range r.params {
			got[p[0]] = p[1]
		}
		if len(got) != len(r.params) {
			t.Fatalf("a parameter was sent twice: %v", r.params)
		}
		for name, w := range want {
			g, ok := got[name]
			if !ok {
				t.Errorf("parameter %s missing", name)
				continue
			}
			if name == "server_version" {
				w, _, _ = strings.Cut(w, " ")
				if !strings.HasPrefix(g, w+" (pqlite ") || !strings.HasSuffix(g, ")") {
					t.Errorf("server_version = %q, want %q followed by (pqlite <version>)", g, w)
				}
				continue
			}
			if g != w {
				t.Errorf("%s = %q, recording has %q", name, g, w)
			}
		}
		for name := range got {
			if _, ok := want[name]; !ok {
				t.Errorf("parameter %s is not in the recording", name)
			}
		}
	}
}

func TestCancelRequest(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	r := trustStartup(c)
	c.send(&pgproto3.Query{String: "SELECT sleep"})

	cancel := func(key []byte) {
		cc := dial(t, "tcp", s.tcp)
		cc.send(&pgproto3.CancelRequest{ProcessID: r.key.ProcessID, SecretKey: key})
		cc.expectClosed(5 * time.Second)
	}
	wrong := append([]byte(nil), r.key.SecretKey...)
	wrong[0] ^= 0xff
	cancel(wrong)
	c.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if m, err := c.fe.Receive(); err == nil {
		t.Fatalf("a cancel with the wrong key got %T", m)
	}

	cancel(r.key.SecretKey)
	q := c.readUntilReady()
	if q.err == nil || q.err.Code != "57014" || q.err.Message != "canceling statement due to user request" || q.err.Severity != "ERROR" {
		t.Fatalf("after cancel: %+v", q.err)
	}
	if q := c.query("SELECT 1"); q.err != nil || q.rows[0] != "1" {
		t.Fatalf("connection unusable after cancel: %+v", q)
	}
}

func TestOversizedMessageIsRefusedBeforeItsBody(t *testing.T) {
	s := startServer(t) // pqlite.max_message_size 8 MB
	c := dial(t, "tcp", s.tcp)
	trustStartup(c)
	var hdr [5]byte
	hdr[0] = 'Q'
	binary.BigEndian.PutUint32(hdr[1:], 4+8<<20+1) // body of 8 MB + 1, never sent
	if _, err := c.conn.Write(hdr[:]); err != nil {
		t.Fatal(err)
	}
	e, ok := c.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "54000" {
		t.Fatalf("got %+v, want FATAL 54000", e)
	}
	c.expectClosed(5 * time.Second)
}

func TestHalfOpenClientIsDropped(t *testing.T) {
	s := startServer(t, "-recv-timeout", "300ms")
	idle := dial(t, "tcp", s.tcp)
	trustStartup(idle)

	stalled := dial(t, "tcp", s.tcp)
	trustStartup(stalled)
	var hdr [5]byte
	hdr[0] = 'Q'
	binary.BigEndian.PutUint32(hdr[1:], 4+100)
	stalled.conn.Write(append(hdr[:], "SEL"...)) // 97 body bytes missing
	stalled.expectClosed(5 * time.Second)

	// A client between messages is not subject to recv_timeout.
	if q := idle.query("SELECT 1"); q.err != nil || q.rows[0] != "1" {
		t.Fatalf("idle client dropped: %+v", q)
	}
}

func TestAuthenticationTimeout(t *testing.T) {
	s := startServer(t, "-auth-timeout", "300ms")
	c := dial(t, "tcp", s.tcp)
	c.expectClosed(5 * time.Second)
}

func TestMaxConnections(t *testing.T) {
	s := startServer(t, "-max-conns", "1")
	first := dial(t, "tcp", s.tcp)
	trustStartup(first)
	second := dial(t, "tcp", s.tcp)
	second.send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres"}})
	e, ok := second.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "53300" || e.Message != "sorry, too many clients already" {
		t.Fatalf("got %+v", e)
	}
	second.expectClosed(5 * time.Second)
	if q := first.query("SELECT 1"); q.err != nil {
		t.Fatalf("first connection broken: %+v", q.err)
	}
}

func TestUnknownUserIsRefused(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "nobody"}})
	e, ok := c.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "28000" {
		t.Fatalf("got %+v, want FATAL 28000", e)
	}
	c.expectClosed(5 * time.Second)
}

func TestUnixSocket(t *testing.T) {
	s := startServer(t)
	c := dial(t, "unix", s.unix)
	trustStartup(c)
	if q := c.query("SELECT 1"); q.err != nil || q.rows[0] != "1" {
		t.Fatalf("SELECT 1 over the socket = %+v", q)
	}
}

func TestSimpleQueryLoop(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	trustStartup(c)

	// Two pipelined queries and one over 64 KB (read through the inbound budget).
	big := "SELECT 1 /*" + strings.Repeat("x", 100<<10) + "*/"
	c.send(&pgproto3.Query{String: "SELECT 1"}, &pgproto3.Query{String: big}, &pgproto3.Query{String: ""})
	for i, want := range []string{"1", "1"} {
		if q := c.readUntilReady(); q.err != nil || len(q.rows) != 1 || q.rows[0] != want {
			t.Fatalf("query %d = %+v", i, q)
		}
	}
	if q := c.readUntilReady(); q.err != nil || len(q.rows) != 0 {
		t.Fatalf("empty query = %+v", q)
	}

	// An error ends the statement; the session continues.
	q := c.query("SELECT error")
	if q.err == nil || q.err.Code != "22012" || q.err.Severity != "ERROR" {
		t.Fatalf("SELECT error = %+v", q)
	}
	if q := c.query("SELECT 1"); q.err != nil {
		t.Fatalf("after error: %+v", q.err)
	}

	// A message type the loop does not serve closes the connection.
	c.send(&pgproto3.Sync{})
	e, ok := c.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "08P01" {
		t.Fatalf("got %+v, want FATAL 08P01", e)
	}
	c.expectClosed(5 * time.Second)

	c = dial(t, "tcp", s.tcp)
	trustStartup(c)
	c.send(&pgproto3.Terminate{})
	c.expectClosed(5 * time.Second)
}

func TestMessageLengthBelowFour(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	trustStartup(c)
	c.conn.Write(bytes.Join([][]byte{{'Q'}, {0, 0, 0, 3}}, nil))
	e, ok := c.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "08P01" {
		t.Fatalf("got %+v, want FATAL 08P01", e)
	}
	c.expectClosed(5 * time.Second)
}

// readN reads the one-byte answer to an SSLRequest or GSSENCRequest.
func (c *client) readN() {
	c.t.Helper()
	var b [1]byte
	c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.conn.Read(b[:]); err != nil || b[0] != 'N' {
		c.t.Fatalf("answer = %q, %v; want N", b[:], err)
	}
}

func (c *client) expectFatal(code, message string) {
	c.t.Helper()
	e, ok := c.recv().(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != code || e.Message != message {
		c.t.Fatalf("got %+v, want FATAL %s %q", e, code, message)
	}
	c.expectClosed(5 * time.Second)
}

func TestGSSENCRequestAnsweredN(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.GSSEncRequest{})
	c.readN()
	c.send(&pgproto3.SSLRequest{}) // the other layer may still be requested
	c.readN()
	trustStartup(c)
}

func TestDataAfterEncryptionRequest(t *testing.T) {
	s := startServer(t)
	startup := &pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres"}}
	for _, tc := range []struct {
		name    string
		request pgproto3.FrontendMessage
		message string
	}{
		{"SSLRequest", &pgproto3.SSLRequest{}, "received unencrypted data after SSL request"},
		{"GSSENCRequest", &pgproto3.GSSEncRequest{}, "received unencrypted data after GSSAPI encryption request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dial(t, "tcp", s.tcp)
			c.send(tc.request, startup) // one write: the startup packet is already buffered
			c.readN()
			c.expectFatal("08P01", tc.message)
		})
	}
}

func TestRepeatedEncryptionRequestIsUnsupportedProtocol(t *testing.T) {
	s := startServer(t)
	for _, tc := range []struct {
		name    string
		request pgproto3.FrontendMessage
		message string
	}{
		{"SSLRequest", &pgproto3.SSLRequest{}, "unsupported frontend protocol 1234.5679: server supports 3.0 to 3.2"},
		{"GSSENCRequest", &pgproto3.GSSEncRequest{}, "unsupported frontend protocol 1234.5680: server supports 3.0 to 3.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dial(t, "tcp", s.tcp)
			c.send(tc.request)
			c.readN()
			c.send(tc.request)
			c.expectFatal("0A000", tc.message)
		})
	}
}

func TestUnknownMessageType(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	trustStartup(c)
	c.conn.Write([]byte{'Z', 0, 0, 0, 4})
	c.expectFatal("08P01", "invalid frontend message type 90")
}

func TestInvalidStartupPacketIsDroppedSilently(t *testing.T) {
	s := startServer(t)
	cancel := func(keyLen int) []byte {
		pkt := binary.BigEndian.AppendUint32(nil, uint32(12+keyLen))
		pkt = binary.BigEndian.AppendUint32(pkt, 80877102)
		pkt = binary.BigEndian.AppendUint32(pkt, 1)
		return append(pkt, make([]byte, keyLen)...)
	}
	for _, tc := range []struct {
		name string
		pkt  []byte
	}{
		{"length below 8", []byte{0, 0, 0, 7, 0, 3, 0, 0}},
		{"body over 10000 bytes", binary.BigEndian.AppendUint32(nil, 10005)},
		{"cancel without a key", cancel(0)},
		{"cancel with a short key", cancel(3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dial(t, "tcp", s.tcp)
			c.conn.Write(tc.pkt)
			c.expectClosed(5 * time.Second)
		})
	}
}

func TestStartupPacketOfMaximumLength(t *testing.T) {
	s := startServer(t)
	m := &pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres", "options": ""}}
	base, err := m.Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Parameters["options"] = strings.Repeat("x", 10004-len(base)) // the body, 10000 bytes, is the limit
	c := dial(t, "tcp", s.tcp)
	c.send(m)
	for {
		switch m := c.recv().(type) {
		case *pgproto3.ReadyForQuery:
			return
		case *pgproto3.ErrorResponse:
			t.Fatalf("startup failed: %s %s", m.Code, m.Message)
		}
	}
}

func TestTooManyClientsFollowsNegotiation(t *testing.T) {
	s := startServer(t, "-max-conns", "1")
	trustStartup(dial(t, "tcp", s.tcp))
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.StartupMessage{ProtocolVersion: protocol39, Parameters: map[string]string{"user": "postgres"}})
	m := c.recv()
	if _, ok := m.(*pgproto3.NegotiateProtocolVersion); !ok {
		t.Fatalf("got %T, want NegotiateProtocolVersion first", m)
	}
	c.expectFatal("53300", "sorry, too many clients already")
}

func TestUserNameIsQuotedRaw(t *testing.T) {
	s := startServer(t)
	c := dial(t, "tcp", s.tcp)
	c.send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": `a"b\c`}})
	c.expectFatal("28000", `role "a"b\c" does not exist`)
}
