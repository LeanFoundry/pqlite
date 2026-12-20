package pgtypes

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestJSONBText(t *testing.T) {
	ty, ok := Lookup(pgoid.JSONBOID)
	if !ok {
		t.Fatal("jsonb is not registered")
	}
	if ty.Storage() != "TEXT" || ty.Compare() != Key {
		t.Errorf("jsonb storage %s, compare %d", ty.Storage(), ty.Compare())
	}
	d, err := ty.In(`{"b": 1, "a": 2, "a": 3.0}`, -1, nil)
	if err != nil || d != `{"a": 3.0, "b": 1}` {
		t.Fatalf("In = %v, %v", d, err)
	}
	if out, err := ty.Out(d, nil); err != nil || out != `{"a": 3.0, "b": 1}` {
		t.Errorf("Out = %q, %v", out, err)
	}
	if _, err := ty.In(`{"a":`, -1, nil); err == nil || err.(*pgerr.Error).Code != pgerr.InvalidTextRepresentation {
		t.Errorf("In of bad text: %v", err)
	}
	if _, err := ty.Out(int64(1), nil); err == nil {
		t.Error("Out of an integer succeeded")
	}
	if _, err := ty.Send(int64(1), nil); err == nil {
		t.Error("Send of an integer succeeded")
	}
}

func TestJSONBBinary(t *testing.T) {
	ty, _ := Lookup(pgoid.JSONBOID)
	d, err := ty.Recv(append([]byte{1}, `{"b":1,"a":1,"a":2}`...), -1, nil)
	if err != nil || d != `{"a": 2, "b": 1}` {
		t.Fatalf("Recv = %v, %v", d, err)
	}
	b, err := ty.Send(d, nil)
	if err != nil || string(b) != "\x01"+`{"a": 2, "b": 1}` {
		t.Errorf("Send = %q, %v", b, err)
	}
	for _, c := range []struct {
		in                []byte
		code, msg, detail string
	}{
		{append([]byte{2}, `{}`...), pgerr.FeatureNotSupported, "unsupported jsonb version number 2", ""},
		{append([]byte{0}, `{}`...), pgerr.FeatureNotSupported, "unsupported jsonb version number 0", ""},
		{nil, pgerr.ProtocolViolation, "insufficient data left in message", ""},
		{append([]byte{1}, `{a:1}`...), pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Token "a" is invalid.`},
		{append([]byte{1}, "\"\xff\""...), pgerr.CharacterNotInRepertoire, "", ""},
	} {
		_, err := ty.Recv(c.in, -1, nil)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || (c.msg != "" && pe.Message != c.msg) || pe.Detail != c.detail {
			t.Errorf("Recv(%q) = %v, want %s %q %q", c.in, err, c.code, c.msg, c.detail)
		}
	}
	// The version byte alone is an empty document, which is not JSON.
	if _, err := ty.Recv([]byte{1}, -1, nil); err == nil || err.(*pgerr.Error).Detail != "The input string ended unexpectedly." {
		t.Errorf("Recv of the version alone: %v", err)
	}
}
