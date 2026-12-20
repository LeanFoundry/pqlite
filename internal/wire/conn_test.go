package wire

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// A second large message read before endMessage must not strand the first
// one's reservation.
func TestReadMsgReleasesEarlierReservation(t *testing.T) {
	s, err := NewServer(Config{})
	if err != nil {
		t.Fatal(err)
	}
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()
	const body = 100 << 10
	go func() {
		msg := make([]byte, 5, 5+body)
		msg[0] = 'Q'
		binary.BigEndian.PutUint32(msg[1:], 4+body)
		msg = append(msg, bytes.Repeat([]byte("x"), body-1)...)
		msg = append(msg, 0)
		cli.Write(msg)
		cli.Write(msg)
	}()
	c := newConn(s, srv)
	for i := 0; i < 2; i++ {
		if _, err := c.readMsg(0); err != nil {
			t.Fatalf("readMsg %d: %v", i, err)
		}
	}
	s.budget.mu.Lock()
	free := s.budget.free
	s.budget.mu.Unlock()
	if want := s.cfg.InboundBudget - body; free != want {
		t.Fatalf("budget free = %d, want %d: a reservation was lost", free, want)
	}
}

func TestSendTimeoutIsLogged(t *testing.T) {
	var logged []string
	s, err := NewServer(Config{SendTimeout: 50 * time.Millisecond, Log: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}})
	if err != nil {
		t.Fatal(err)
	}
	cli, srv := net.Pipe() // nobody reads cli: every write stalls
	defer cli.Close()
	defer srv.Close()
	if _, err := newConn(s, srv).Write([]byte("x")); !isTimeout(err) {
		t.Fatalf("Write = %v, want a timeout", err)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "pqlite.send_timeout") {
		t.Fatalf("logged %q, want one line naming pqlite.send_timeout", logged)
	}
}
