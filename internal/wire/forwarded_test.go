package wire

import (
	"context"
	"net"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// startupRecorder keeps the Startup of the sessions it opens.
type startupRecorder struct {
	mu sync.Mutex
	st []Startup
}

func (r *startupRecorder) Open(_ context.Context, st Startup) (Session, error) {
	r.mu.Lock()
	r.st = append(r.st, st)
	r.mu.Unlock()
	return stubSession{}, nil
}

// A trusted connection (another node's) says in pqlite.pid which session it forwards: the parameter does not reach
// Startup.Params. A client that is not trusted gets no such power: the parameter is an ordinary one.
func TestForwardedPIDParam(t *testing.T) {
	rec := &startupRecorder{}
	s, err := NewServer(Config{Handler: rec, User: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)

	connect := func(dial func() net.Conn) {
		cfg, err := pgconn.ParseConfig("host=127.0.0.1 user=postgres dbname=postgres sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		cfg.RuntimeParams[ForwardedPIDParam] = "99"
		cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return dial(), nil }
		c, err := pgconn.ConnectConfig(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		c.Close(context.Background())
	}
	connect(func() net.Conn {
		a, b := net.Pipe()
		go s.ServeTrusted(b)
		return a
	})
	connect(func() net.Conn {
		nc, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return nc
	})

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.st) != 2 {
		t.Fatalf("%d sessions opened, want 2", len(rec.st))
	}
	if st := rec.st[0]; !st.Forwarded || st.PID != 99 || len(st.Params) != 0 {
		t.Errorf("trusted: Forwarded=%v PID=%d Params=%v, want true, 99, none", st.Forwarded, st.PID, st.Params)
	}
	if st := rec.st[1]; st.Forwarded || st.PID != 0 || st.Params[ForwardedPIDParam] != "99" {
		t.Errorf("untrusted: Forwarded=%v PID=%d Params=%v, want false, 0, the parameter kept", st.Forwarded, st.PID, st.Params)
	}
}
