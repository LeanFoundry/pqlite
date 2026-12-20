package pgtypes

import (
	"bytes"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func uuidType(t *testing.T) Type {
	t.Helper()
	ty, ok := Lookup(pgoid.UUIDOID)
	if !ok {
		t.Fatal("uuid is not registered")
	}
	return ty
}

// TestUUIDInput: every form that string_to_uuid accepts reads as the same 16 bytes and prints in the canonical form.
func TestUUIDInput(t *testing.T) {
	ty := uuidType(t)
	want := []byte{0xa0, 0xee, 0xbc, 0x99, 0x9c, 0x0b, 0x4e, 0xf8, 0xbb, 0x6d, 0x6b, 0xb9, 0xbd, 0x38, 0x0a, 0x11}
	const canon = "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	for _, in := range []string{
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
		"A0EEBC99-9C0B-4EF8-BB6D-6BB9BD380A11",
		"a0eebc999c0b4ef8bb6d6bb9bd380a11",
		"{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}",
		"{a0eebc99-9c0b4ef8-bb6d6bb9-bd380a11}",
		"a0ee-bc99-9c0b-4ef8-bb6d-6bb9-bd38-0a11",
		"a0eebc99-9c0b4ef8bb6d6bb9bd380a11",
		"{a0eebc999c0b4ef8bb6d6bb9bd380a11}",
		"A0eeBC99-9c0b-4EF8-bb6d-6BB9bd380a11",
	} {
		d, err := ty.In(in, -1, nil)
		if err != nil {
			t.Errorf("In(%q): %v", in, err)
			continue
		}
		if !bytes.Equal(d.([]byte), want) {
			t.Errorf("In(%q) = %x, want %x", in, d, want)
		}
		if out, err := ty.Out(d, nil); err != nil || out != canon {
			t.Errorf("Out(In(%q)) = %q, %v; want %q", in, out, err, canon)
		}
	}
}

// TestUUIDInputErrors: what string_to_uuid refuses is 22P02 with the text of the input.
func TestUUIDInputErrors(t *testing.T) {
	ty := uuidType(t)
	for _, in := range []string{
		"",
		"{}",
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a1",   // 31 digits
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11x", // trailing text
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11-", // trailing hyphen
		"g0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11",
		"{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", // brace not closed
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}", // brace not opened
		"{{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11}}",
		"a0eebc9-99c0b-4ef8-bb6d-6bb9bd380a11",  // hyphen inside a group of 4
		"a0-eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", // hyphen after 2 digits
		"a0eebc99--9c0b-4ef8-bb6d-6bb9bd380a11", // two hyphens
		"-a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", // leading hyphen
		" a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", // white space is not skipped
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11 ",
		"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a1é",
		"+0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", // strtoul would take a sign, isxdigit does not
	} {
		_, err := ty.In(in, -1, nil)
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Errorf("In(%q) = %v, want an error", in, err)
			continue
		}
		if want := `invalid input syntax for type uuid: "` + in + `"`; pe.Code != pgerr.InvalidTextRepresentation || pe.Message != want {
			t.Errorf("In(%q): %s %q, want 22P02 %q", in, pe.Code, pe.Message, want)
		}
	}
}

// TestUUIDBinary: send is the 16 bytes, recv reads them back, and a message of any other length is an error.
func TestUUIDBinary(t *testing.T) {
	ty := uuidType(t)
	in := make([]byte, 16)
	for i := range in {
		in[i] = byte(i * 17)
	}
	d, err := ty.Recv(in, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	in[0] = 0xff // Recv keeps its own copy
	b, err := ty.Send(d, nil)
	if err != nil || b[0] != 0 || len(b) != 16 {
		t.Fatalf("Send(Recv) = %x, %v", b, err)
	}
	b[1] = 0xff // Send gives a copy too
	if d.([]byte)[1] != 17 {
		t.Error("Send returned the stored bytes themselves")
	}
	if out, _ := ty.Out(d, nil); out != "00112233-4455-6677-8899-aabbccddeeff" {
		t.Errorf("Out = %q", out)
	}
	if _, err := ty.Recv(in[:15], -1, nil); err == nil {
		t.Error("Recv of 15 bytes: no error")
	}
	if _, err := ty.Recv(append(in, 0), -1, nil); err == nil {
		t.Error("Recv of 17 bytes: no error")
	}
	if _, err := ty.Out("a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", nil); err == nil {
		t.Error("Out of a string: no error")
	}
}
