package wire

import (
	"context"
	"net"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

// notifyHandler serves one session that sends notifications: "begin" and "commit" set its transaction state, "ping"
// completes, "notify" queues a notification for the session itself.
type notifyHandler struct{ s *notifySession }

func (h notifyHandler) Open(context.Context, Startup) (Session, error) { return h.s, nil }

type notifySession struct {
	mu    sync.Mutex
	tx    bool
	inbox []Notification
	wake  chan struct{}
	pid   uint32
}

func newNotifySession() *notifySession { return &notifySession{wake: make(chan struct{}, 1)} }

func (*notifySession) Params() []Param { return nil }
func (s *notifySession) TxStatus() byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tx {
		return 'T'
	}
	return 'I'
}
func (*notifySession) Close() {}

func (s *notifySession) SetPID(pid uint32)     { s.pid = pid }
func (s *notifySession) Wake() <-chan struct{} { return s.wake }
func (s *notifySession) Notifications() []Notification {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.inbox
	s.inbox = nil
	return in
}

// push is what another session's COMMIT does: it queues a notification and wakes the connection.
func (s *notifySession) push(n Notification) {
	s.mu.Lock()
	s.inbox = append(s.inbox, n)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *notifySession) Simple(_ context.Context, sql string, w Results) error {
	switch sql {
	case "begin":
		s.mu.Lock()
		s.tx = true
		s.mu.Unlock()
		w.Complete("BEGIN")
	case "commit":
		s.mu.Lock()
		s.tx = false
		s.mu.Unlock()
		w.Complete("COMMIT")
	case "notify":
		s.mu.Lock()
		s.inbox = append(s.inbox, Notification{PID: s.pid, Channel: "self", Payload: "p"})
		s.mu.Unlock()
		w.Complete("NOTIFY")
	default:
		w.Complete("PING")
	}
	return nil
}

func wantNotification(t *testing.T, c *testClient, want Notification) {
	t.Helper()
	n, ok := c.receive(t).(*pgproto3.NotificationResponse)
	if !ok || n.PID != want.PID || n.Channel != want.Channel || n.Payload != want.Payload {
		t.Fatalf("got %+v, want NotificationResponse %+v", n, want)
	}
}

func wantReady(t *testing.T, c *testClient, status byte) {
	t.Helper()
	r, ok := c.receive(t).(*pgproto3.ReadyForQuery)
	if !ok || r.TxStatus != status {
		t.Fatalf("got %+v, want ReadyForQuery %c", r, status)
	}
}

// An idle connection sends a notification as it arrives, without a message from the client, and goes on serving.
func TestNotificationReachesAnIdleConnection(t *testing.T) {
	s := newNotifySession()
	c := connectClient(t, idleServer(t, notifyHandler{s}))
	s.push(Notification{PID: 7, Channel: "foo", Payload: "a"})
	wantNotification(t, c, Notification{7, "foo", "a"})
	s.push(Notification{PID: 8, Channel: "bar"})
	wantNotification(t, c, Notification{8, "bar", ""})
	c.query(t, "ping")
	if _, ok := c.receive(t).(*pgproto3.CommandComplete); !ok {
		t.Fatal("no CommandComplete after the notifications")
	}
	wantReady(t, c, 'I')
}

// A notification for the session that sends it comes after the command's completion and before ReadyForQuery.
func TestNotificationBeforeReadyForQuery(t *testing.T) {
	s := newNotifySession()
	c := connectClient(t, idleServer(t, notifyHandler{s}))
	c.query(t, "notify")
	if cc, ok := c.receive(t).(*pgproto3.CommandComplete); !ok || string(cc.CommandTag) != "NOTIFY" {
		t.Fatalf("got %+v, want CommandComplete NOTIFY", cc)
	}
	wantNotification(t, c, Notification{s.pid, "self", "p"})
	wantReady(t, c, 'I')
}

// In a transaction block the notifications wait; the end of the block sends them before its ReadyForQuery.
func TestNotificationWaitsForTheEndOfTheTransaction(t *testing.T) {
	s := newNotifySession()
	c := connectClient(t, idleServer(t, notifyHandler{s}))
	c.query(t, "begin")
	c.readUntilReady(t)
	s.push(Notification{PID: 7, Channel: "foo", Payload: "a"})
	time.Sleep(100 * time.Millisecond)
	c.query(t, "ping")
	if _, ok := c.receive(t).(*pgproto3.CommandComplete); !ok {
		t.Fatal("a notification came before the CommandComplete in a transaction")
	}
	wantReady(t, c, 'T')
	c.query(t, "commit")
	if _, ok := c.receive(t).(*pgproto3.CommandComplete); !ok {
		t.Fatal("no CommandComplete for the commit")
	}
	wantNotification(t, c, Notification{7, "foo", "a"})
	wantReady(t, c, 'I')
}

// A notification that arrives while a message is half read does not cut the message.
func TestNotificationDoesNotCutAMessage(t *testing.T) {
	s := newNotifySession()
	c := connectClient(t, idleServer(t, notifyHandler{s}))
	raw, err := (&pgproto3.Query{String: "ping"}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	c.cli.Write(raw[:3])
	time.Sleep(50 * time.Millisecond)
	s.push(Notification{PID: 7, Channel: "foo"})
	time.Sleep(100 * time.Millisecond)
	c.cli.Write(raw[3:])
	if _, ok := c.receive(t).(*pgproto3.CommandComplete); !ok {
		t.Fatal("no CommandComplete for the message that a notification arrived in")
	}
	wantNotification(t, c, Notification{7, "foo", ""})
	wantReady(t, c, 'I')
}

// A listener that is busy with its own queries while other sessions notify it all the time keeps its connection and
// gets every notification.
func TestBusyListenerKeepsItsConnection(t *testing.T) {
	const senders, each = 4, 5000
	s := newNotifySession()
	c := connectClient(t, idleServer(t, notifyHandler{s}))
	for range senders {
		go func() {
			for i := range each {
				s.push(Notification{PID: 7, Channel: "c", Payload: strconv.Itoa(i)})
				if i%16 == 0 {
					runtime.Gosched()
				}
			}
		}()
	}
	got := 0
	for pings := 0; got < senders*each || pings < senders*each; pings++ {
		if pings > 4*senders*each {
			t.Fatalf("%d of %d notifications after %d queries", got, senders*each, pings)
		}
		c.query(t, "ping")
		for {
			m := c.receive(t)
			if _, ok := m.(*pgproto3.NotificationResponse); ok {
				got++
			}
			if _, ok := m.(*pgproto3.ReadyForQuery); ok {
				break
			}
		}
	}
}

// A read deadline that the watcher of the notifications set late, after the connection sent what it had and cleared
// the flag, is stale: the read goes on instead of failing with a timeout, and so does a read inside a message.
func TestStaleWakeDeadlineDoesNotEndTheRead(t *testing.T) {
	s, err := NewServer(Config{Handler: notifyHandler{newNotifySession()}, User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	for _, inMsg := range []bool{false, true} {
		cli, srv := net.Pipe()
		c := newConn(s, srv)
		c.waiting.Store(true)
		c.inMsg = inMsg
		type result struct {
			n   int
			err error
		}
		done := make(chan result, 1)
		go func() {
			buf := make([]byte, 8)
			n, err := netReader{c}.Read(buf)
			done <- result{n, err}
		}()
		time.Sleep(50 * time.Millisecond)
		srv.SetReadDeadline(time.Now()) // the stale deadline: wake is false
		time.Sleep(50 * time.Millisecond)
		go cli.Write([]byte{1})
		select {
		case r := <-done:
			if r.err != nil || r.n != 1 {
				t.Errorf("inMsg %v: read %d bytes, %v; want 1 byte and no error", inMsg, r.n, r.err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("inMsg %v: the read did not return", inMsg)
		}
		cli.Close()
		srv.Close()
	}
}
