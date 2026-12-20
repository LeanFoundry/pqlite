package wire

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

func TestErrorFrameReplacesNUL(t *testing.T) {
	e := &pgerr.Error{Severity: "ERROR", Code: "22021", Message: "bad\x00byte", Detail: "x\x00"}
	frame, err := errorFrame{e}.Encode(nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := pgproto3.NewFrontend(bytes.NewReader(frame), nil).Receive()
	if err != nil {
		t.Fatalf("frame does not decode: %v", err)
	}
	got := msg.(*pgproto3.ErrorResponse)
	if got.Message != "bad�byte" || got.Detail != "x�" || got.Code != "22021" || got.Severity != "ERROR" {
		t.Fatalf("decoded %+v", got)
	}
}

// An error that is not a *pgerr.Error comes from pqlite itself, and the client is told so.
func TestAsPgErr(t *testing.T) {
	e := asPgErr(errors.New("plain go error"))
	if e.Code != "XX000" || e.Message != "pqlite internal error: plain go error" || e.Hint == "" {
		t.Errorf("a Go error became %+v", e)
	}
	if e := asPgErr(context.Canceled); e.Code != "57014" || e.Message != "canceling statement due to user request" {
		t.Errorf("a cancel became %+v", e)
	}
	own := pgerr.New("22012", "division by zero")
	if got := asPgErr(own); got != own {
		t.Errorf("a *pgerr.Error became %+v", got)
	}
}
