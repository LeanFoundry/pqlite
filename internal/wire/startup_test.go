package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

// startServer serves cfg with stubHandler on a loopback port.
func startServer(t *testing.T, cfg Config) string {
	t.Helper()
	cfg.Handler = stubHandler{}
	cfg.User = "postgres"
	s, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
	return ln.Addr().String()
}

func rawDial(t *testing.T, addr string) net.Conn {
	t.Helper()
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	return nc
}

// expectSilentClose fails unless the server closes nc within d without
// sending anything.
func expectSilentClose(t *testing.T, nc net.Conn, d time.Duration) {
	t.Helper()
	nc.SetReadDeadline(time.Now().Add(d))
	m, err := pgproto3.NewFrontend(nc, nc).Receive()
	if m != nil || !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Receive = %v, %v; want EOF and no message", m, err)
	}
}

type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) log(format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

func (l *logLines) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, s) {
			n++
		}
	}
	return n
}

// As in PostgreSQL, the authentication timeout closes the connection without
// a message to the client and writes a log line.
func TestAuthTimeoutClosesSilentlyAndLogs(t *testing.T) {
	var logs logLines
	addr := startServer(t, Config{AuthTimeout: 200 * time.Millisecond, Auth: AuthSCRAM, Password: "secret", Log: logs.log})

	t.Run("before the startup packet", func(t *testing.T) {
		expectSilentClose(t, rawDial(t, addr), 5*time.Second)
	})
	t.Run("after the SASL offer", func(t *testing.T) {
		nc := rawDial(t, addr)
		fe := pgproto3.NewFrontend(nc, nc)
		fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres"}})
		if err := fe.Flush(); err != nil {
			t.Fatal(err)
		}
		nc.SetReadDeadline(time.Now().Add(5 * time.Second))
		if m, err := fe.Receive(); err != nil {
			t.Fatal(err)
		} else if _, ok := m.(*pgproto3.AuthenticationSASL); !ok {
			t.Fatalf("got %T, want AuthenticationSASL", m)
		}
		expectSilentClose(t, nc, 5*time.Second)
	})
	if n := logs.count("canceling authentication due to timeout"); n != 2 {
		t.Errorf("%d log lines about the authentication timeout, want 2: %q", n, logs.lines)
	}
}

// PostgreSQL checks the user name before max_connections.
func TestNoUserNameOnAFullServer(t *testing.T) {
	addr := startServer(t, Config{MaxConns: 1})
	connectClient(t, addr)
	nc := rawDial(t, addr)
	c := &testClient{cli: nc, fe: pgproto3.NewFrontend(nc, nc)}
	c.fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"database": "postgres"}})
	if err := c.fe.Flush(); err != nil {
		t.Fatal(err)
	}
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "28000" || e.Message != "no PostgreSQL user name specified in startup packet" {
		t.Fatalf("got %+v, want FATAL 28000", e)
	}
}

// At most 2 × max_connections connections may be in startup; the server closes
// extra ones at once. Sessions past startup do not count.
func TestStartupConnectionsAreCapped(t *testing.T) {
	addr := startServer(t, Config{MaxConns: 1})
	connectClient(t, addr)
	first := rawDial(t, addr)
	rawDial(t, addr)

	expectSilentClose(t, rawDial(t, addr), time.Second)

	// A slot frees once a starting connection closes; the next one is served
	// and told the server is full.
	first.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		nc := rawDial(t, addr)
		fe := pgproto3.NewFrontend(nc, nc)
		fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "postgres"}})
		fe.Flush()
		nc.SetReadDeadline(time.Now().Add(5 * time.Second))
		m, err := fe.Receive()
		if e, ok := m.(*pgproto3.ErrorResponse); ok && err == nil {
			if e.Code != "53300" {
				t.Fatalf("got %s %s, want 53300", e.Code, e.Message)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no connection served 5 s after a starting one closed: %v, %v", m, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A message over 64 KB must arrive within recv_timeout plus 1 s per 64 KB,
// even if each read finishes within recv_timeout.
func TestLargeMessageHasAnOverallDeadline(t *testing.T) {
	const recv = time.Second
	addr := startServer(t, Config{RecvTimeout: recv})
	c := connectClient(t, addr)

	body := smallMessage + 1 // deadline 1 s + 1 s
	hdr := []byte{'Q', 0, 0, 0, 0}
	binary.BigEndian.PutUint32(hdr[1:], uint32(4+body))
	start := time.Now()
	if _, err := c.cli.Write(hdr); err != nil {
		t.Fatal(err)
	}
	closed := make(chan time.Duration, 1)
	go func() {
		var b [1]byte
		c.cli.SetReadDeadline(time.Now().Add(10 * time.Second))
		c.cli.Read(b[:])
		closed <- time.Since(start)
	}()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case d := <-closed:
			if d < 1900*time.Millisecond || d > 3500*time.Millisecond {
				t.Fatalf("closed after %v, want 2 s", d)
			}
			return
		case <-tick.C:
			c.cli.Write([]byte{'x'}) // one byte per 100 ms keeps every read short
		}
	}
}
