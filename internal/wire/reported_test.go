package wire

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// paramSession's setting "a" is the number of "set" queries it has run.
type paramSession struct {
	stubSession
	a int
}

func (s *paramSession) Params() []Param { return []Param{{"a", string(rune('0' + s.a))}} }

func (s *paramSession) Simple(_ context.Context, sql string, w Results) error {
	switch sql {
	case "set":
		s.a++
		w.Complete("SET")
	case "fail":
		s.a++
		return pgerr.New("22023", "bad")
	default:
		w.Complete("SELECT 0")
	}
	return nil
}

type paramHandler struct{}

func (paramHandler) Open(context.Context, Startup) (Session, error) { return &paramSession{}, nil }

// A session whose reported parameters change during a query gets a
// ParameterStatus for each one before ReadyForQuery, after an error too, and
// none when nothing changed.
func TestParameterStatusAfterQuery(t *testing.T) {
	s, err := NewServer(Config{Handler: paramHandler{}, User: "u", Auth: AuthTrust})
	if err != nil {
		t.Fatal(err)
	}
	cli, srv := net.Pipe()
	defer cli.Close()
	go newConn(s, srv).serve()
	cli.SetDeadline(time.Now().Add(5 * time.Second))
	fe := pgproto3.NewFrontend(cli, cli)
	fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{"user": "u"}})
	if err := fe.Flush(); err != nil {
		t.Fatal(err)
	}
	// replies returns the messages of one reply, as text, up to ReadyForQuery.
	replies := func() []string {
		var out []string
		for {
			m, err := fe.Receive()
			if err != nil {
				t.Fatal(err)
			}
			switch m := m.(type) {
			case *pgproto3.ParameterStatus:
				out = append(out, "P "+m.Name+"="+m.Value)
			case *pgproto3.CommandComplete:
				out = append(out, "C "+string(m.CommandTag))
			case *pgproto3.ErrorResponse:
				out = append(out, "E "+m.Code)
			case *pgproto3.ReadyForQuery:
				return out
			}
		}
	}
	eq := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}
	eq(replies(), "P a=0")
	for _, q := range []struct {
		sql  string
		want []string
	}{
		{"set", []string{"C SET", "P a=1"}},
		{"select", []string{"C SELECT 0"}},
		{"fail", []string{"E 22023", "P a=2"}},
		{"set", []string{"C SET", "P a=3"}},
	} {
		fe.Send(&pgproto3.Query{String: q.sql})
		if err := fe.Flush(); err != nil {
			t.Fatal(err)
		}
		eq(replies(), q.want...)
	}
	fe.Send(&pgproto3.Terminate{})
	fe.Flush()
}
