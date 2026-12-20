package wire

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// rawMessage sends one message of type typ with the given body, which pgproto3 would not encode.
func (c *testClient) rawMessage(t *testing.T, typ byte, body string) {
	t.Helper()
	msg := []byte{typ, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(msg[1:], uint32(4+len(body)))
	if _, err := c.cli.Write(append(msg, body...)); err != nil {
		t.Fatal(err)
	}
}

func (c *testClient) wantError(t *testing.T, severity, code, message string) {
	t.Helper()
	e, ok := c.receive(t).(*pgproto3.ErrorResponse)
	if !ok || e.Severity != severity || e.Code != code || e.Message != message {
		t.Fatalf("got %+v, want %s %s %s", e, severity, code, message)
	}
}

// A message whose body is malformed is ERROR 08P01, as PostgreSQL answers it, and the session goes on: a Query or
// Sync is answered with ReadyForQuery, any other message makes the connection discard messages until Sync.
func TestMalformedBodyIsAnError(t *testing.T) {
	const noString, noData, badFormat = "invalid string in message", "insufficient data left in message", "invalid message format"
	for _, c := range []struct {
		name    string
		typ     byte
		body    string
		message string
		sync    bool // the reply to a message of the extended protocol stops at the error
	}{
		{"Query without its NUL", 'Q', "select 1", noString, false},
		{"Parse without its NUL", 'P', "abc", noString, true},
		{"Describe without its NUL", 'D', "S", noString, true},
		{"Bind that stops after the counts", 'B', "\x00\x00\x00\x00\x00\x01\x00", noData, true},
		{"Execute without its row limit", 'E', "\x00", noData, true},
		{"Flush with a body", 'H', "\x00", badFormat, true},
		{"Sync with a body", 'S', "\x00", badFormat, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &extFake{}
			cl, _ := connectExt(t, f)
			cl.rawMessage(t, c.typ, c.body)
			cl.wantError(t, "ERROR", "08P01", c.message)
			if c.sync {
				cl.send(t, &pgproto3.Query{String: "select 1"}, &pgproto3.Sync{}) // the Query is discarded
			}
			wantKinds(t, cl.readKinds(t), "ReadyForQuery")
			cl.send(t, &pgproto3.Query{String: "select 1"})
			wantKinds(t, cl.readKinds(t), "CommandComplete", "ReadyForQuery")
		})
	}
}

// PostgreSQL reads a message in the same way when it discards messages until Sync, so a malformed one is not an
// error then.
func TestMalformedBodyWhileSkippingToSync(t *testing.T) {
	f := &extFake{errs: map[string]error{"Parse": pgerr.New("XX000", "boom")}}
	cl, _ := connectExt(t, f)
	cl.send(t, &pgproto3.Parse{Name: "s", Query: "select 1"})
	cl.wantError(t, "ERROR", "XX000", "boom")
	cl.rawMessage(t, 'P', "abc")
	cl.send(t, &pgproto3.Sync{})
	wantKinds(t, cl.readKinds(t), "ReadyForQuery")
}

// A fast-path function call is refused as a feature that pqlite lacks, and the session goes on.
func TestFunctionCallIsRefused(t *testing.T) {
	f := &extFake{}
	cl, _ := connectExt(t, f)
	cl.rawMessage(t, 'F', "\x00\x00\x04\xd2\x00\x00\x00\x00\x00\x00")
	cl.wantError(t, "ERROR", "0A000", "fast-path function calls are not supported in pqlite yet")
	wantKinds(t, cl.readKinds(t), "ReadyForQuery")
	cl.send(t, &pgproto3.Query{String: "select 1"})
	wantKinds(t, cl.readKinds(t), "CommandComplete", "ReadyForQuery")
}

// A startup packet without parameters lacks the user name.
func TestStartupPacketWithoutParameters(t *testing.T) {
	addr := startServer(t, Config{})
	nc := rawDial(t, addr)
	c := &testClient{cli: nc, fe: pgproto3.NewFrontend(nc, nc)}
	if _, err := nc.Write([]byte{0, 0, 0, 9, 0, 3, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	c.wantError(t, "FATAL", "28000", "no PostgreSQL user name specified in startup packet")
}

// failSession is a session that records the errors that the connection raised itself.
type failSession struct {
	*extSession
	failed *[]string
}

func (s failSession) Fail(err error) { *s.failed = append(*s.failed, err.Error()) }

type failHandler struct {
	ext    *extFake
	failed []string
}

func (h *failHandler) Open(ctx context.Context, st Startup) (Session, error) {
	return failSession{&extSession{h.ext}, &h.failed}, nil
}

// A malformed message that is answered with an error fails the transaction block (PostgreSQL's ERROR aborts it), but
// one that is discarded while the connection waits for Sync is no error and fails nothing.
func TestMalformedBodyFailsTransaction(t *testing.T) {
	h := &failHandler{ext: &extFake{errs: map[string]error{"Parse": pgerr.New("XX000", "boom")}}}
	cl := connectClient(t, idleServer(t, h))
	cl.rawMessage(t, 'Q', "select 1")
	cl.wantError(t, "ERROR", "08P01", "invalid string in message")
	wantKinds(t, cl.readKinds(t), "ReadyForQuery")
	cl.send(t, &pgproto3.Parse{Name: "s", Query: "select 1"})
	cl.wantError(t, "ERROR", "XX000", "boom")
	cl.rawMessage(t, 'P', "abc") // discarded until Sync
	cl.send(t, &pgproto3.Sync{})
	wantKinds(t, cl.readKinds(t), "ReadyForQuery")
	if len(h.failed) != 1 || h.failed[0] != "invalid string in message" {
		t.Fatalf("the session was told of %q, want only the error of the Query", h.failed)
	}
}
