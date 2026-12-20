package pgtypes

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestJSONPathText(t *testing.T) {
	ty, ok := Lookup(pgoid.JSONPATHOID)
	if !ok {
		t.Fatal("jsonpath is not registered")
	}
	if ty.Storage() != "TEXT" || ty.Compare() != None {
		t.Errorf("jsonpath storage %s, compare %d", ty.Storage(), ty.Compare())
	}
	if _, ok := Lookup(pgoid.JSONPATHARRAYOID); !ok {
		t.Error("jsonpath[] is not registered")
	}
	d, err := ty.In(`strict $.a[1 to last]  ? (@ > 1 &&  @ < 3)`, -1, nil)
	want := `strict $."a"[1 to last]?(@ > 1 && @ < 3)`
	if err != nil || d != want {
		t.Fatalf("In = %v, %v, want %q", d, err, want)
	}
	if out, err := ty.Out(d, nil); err != nil || out != want {
		t.Errorf("Out = %q, %v", out, err)
	}
	pe, ok := func() (*pgerr.Error, bool) {
		_, err := ty.In(`$.a.`, -1, nil)
		pe, ok := err.(*pgerr.Error)
		return pe, ok
	}()
	if !ok || pe.Code != pgerr.SyntaxError || pe.Message != `syntax error at end of jsonpath input` || !pe.Soft() {
		t.Errorf("In of bad text: %v", pe)
	}
	if _, err := ty.Out(int64(1), nil); err == nil {
		t.Error("Out of an integer succeeded")
	}
	if _, err := ty.Send(int64(1), nil); err == nil {
		t.Error("Send of an integer succeeded")
	}
}

func TestJSONPathBinary(t *testing.T) {
	ty, _ := Lookup(pgoid.JSONPATHOID)
	d, err := ty.Recv(append([]byte{1}, `$.a  .b`...), -1, nil)
	if err != nil || d != `$."a"."b"` {
		t.Fatalf("Recv = %v, %v", d, err)
	}
	b, err := ty.Send(d, nil)
	if err != nil || string(b) != "\x01"+`$."a"."b"` {
		t.Errorf("Send = %q, %v", b, err)
	}
	for _, c := range []struct {
		in        []byte
		code, msg string
	}{
		{append([]byte{2}, `$`...), pgerr.InternalError, "unsupported jsonpath version number: 2"},
		{append([]byte{0}, `$`...), pgerr.InternalError, "unsupported jsonpath version number: 0"},
		{nil, pgerr.ProtocolViolation, "insufficient data left in message"},
		{[]byte{1}, pgerr.InvalidTextRepresentation, `invalid input syntax for type jsonpath: ""`},
		{append([]byte{1}, `$.`...), pgerr.SyntaxError, "syntax error at end of jsonpath input"},
		{append([]byte{1}, "\"\xff\""...), pgerr.CharacterNotInRepertoire, ""},
	} {
		_, err := ty.Recv(c.in, -1, nil)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != c.code || (c.msg != "" && pe.Message != c.msg) {
			t.Errorf("Recv(%q) = %v, want %s %q", c.in, err, c.code, c.msg)
		}
	}
}

func TestJSONPathArray(t *testing.T) {
	ty, ok := Lookup(pgoid.JSONPATHARRAYOID)
	if !ok {
		t.Fatal("jsonpath[] is not registered")
	}
	d, err := ty.In(`{"$.a","strict $"}`, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := ty.Out(d, nil); err != nil || out != `{"$.\"a\"","strict $"}` {
		t.Errorf("Out = %q, %v", out, err)
	}
}
