package wire

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
)

// panicHandler serves sessions whose "boom" query panics.
type panicHandler struct{}

func (panicHandler) Open(context.Context, Startup) (Session, error) { return panicSession{}, nil }

type panicSession struct{}

func (panicSession) Params() []Param { return nil }
func (panicSession) TxStatus() byte  { return 'I' }
func (panicSession) Close()          {}

func (panicSession) Simple(ctx context.Context, sql string, w Results) error {
	if sql == "boom" {
		panic("injected")
	}
	w.Complete("SELECT 0")
	return nil
}

// A panic that the session does not recover ends that connection only: the client gets FATAL XX000, the stack goes
// to the log, and the server serves the next connection.
func TestPanicEndsOnlyItsConnection(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	s, err := NewServer(Config{Handler: panicHandler{}, User: "postgres", Log: func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Shutdown(context.Background()) })

	bystander := connectClient(t, ln.Addr().String())
	victim := connectClient(t, ln.Addr().String())
	victim.query(t, "boom")
	e, ok := victim.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != "FATAL" || e.Code != "XX000" || e.Message != "pqlite internal error: injected" {
		t.Fatalf("got %+v, want FATAL XX000 pqlite internal error: injected", e)
	}
	if m, err := victim.fe.Receive(); err == nil {
		t.Fatalf("got %T after the FATAL, want the connection closed", m)
	}
	mu.Lock()
	if len(logs) != 1 || !strings.Contains(logs[0], "injected") || !strings.Contains(logs[0], "goroutine") {
		t.Errorf("log = %q, want the panic and its stack", logs)
	}
	mu.Unlock()
	for _, c := range []*testClient{bystander, connectClient(t, ln.Addr().String())} {
		c.query(t, "ok")
		if _, ok := c.receive(t).(*pgproto3.CommandComplete); !ok {
			t.Errorf("a connection after the panic did not get its answer")
		}
	}
}
