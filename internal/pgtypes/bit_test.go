package pgtypes

import (
	"encoding/hex"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func bitTypeOf(t *testing.T, oid uint32) Type {
	t.Helper()
	ty, ok := Lookup(oid)
	if !ok {
		t.Fatalf("type %d is not registered", oid)
	}
	return ty
}

// TestBitInput: bit_in and varbit_in on PostgreSQL 18.7's results: the b and x forms, the length that a typmod
// allows, and the errors.
func TestBitInput(t *testing.T) {
	bit, varbit := bitTypeOf(t, pgoid.BITOID), bitTypeOf(t, pgoid.VARBITOID)
	for _, c := range []struct {
		ty     Type
		in     string
		typmod int32
		want   string
		code   string
		msg    string
	}{
		{bit, "1010", -1, "1010", "", ""},
		{bit, "b1010", -1, "1010", "", ""},
		{bit, "B1010", -1, "1010", "", ""},
		{bit, "x1F", -1, "00011111", "", ""},
		{bit, "XaB", -1, "10101011", "", ""},
		{bit, "", -1, "", "", ""},
		{bit, "x", -1, "", "", ""},
		{bit, "101", 3, "101", "", ""},
		{bit, "101", 4, "", "22026", "bit string length 3 does not match type bit(4)"},
		{bit, "x1", 3, "", "22026", "bit string length 4 does not match type bit(3)"},
		{bit, "x1", 4, "0001", "", ""},
		{bit, "102", -1, "", "22P02", `"2" is not a valid binary digit`},
		{bit, "b12", -1, "", "22P02", `"2" is not a valid binary digit`},
		{bit, "x1G", -1, "", "22P02", `"G" is not a valid hexadecimal digit`},
		{bit, " 1", -1, "", "22P02", `" " is not a valid binary digit`},
		{varbit, "101", -1, "101", "", ""},
		{varbit, "101", 3, "101", "", ""},
		{varbit, "10", 3, "10", "", ""},
		{varbit, "1010", 3, "", "22001", "bit string too long for type bit varying(3)"},
		{varbit, "xF", 3, "", "22001", "bit string too long for type bit varying(3)"},
		{varbit, "xF", 4, "1111", "", ""},
		{varbit, "12", -1, "", "22P02", `"2" is not a valid binary digit`},
	} {
		d, err := c.ty.In(c.in, c.typmod, nil)
		if c.code != "" {
			pe, ok := err.(*pgerr.Error)
			if !ok || pe.Code != c.code || pe.Message != c.msg {
				t.Errorf("In(%q, %d) = %v, %v; want %s %s", c.in, c.typmod, d, err, c.code, c.msg)
			}
			continue
		}
		if err != nil || d != c.want {
			t.Errorf("In(%q, %d) = %v, %v; want %q", c.in, c.typmod, d, err, c.want)
			continue
		}
		if out, err := c.ty.Out(d, nil); err != nil || out != c.want {
			t.Errorf("Out(%q) = %q, %v", c.want, out, err)
		}
	}
}

// TestBitBinary: bit_send and varbit_send (the number of bits, then the bytes with a zero padding) and bit_recv and
// varbit_recv, on the bytes that PostgreSQL 18.7 gives.
func TestBitBinary(t *testing.T) {
	bit, varbit := bitTypeOf(t, pgoid.BITOID), bitTypeOf(t, pgoid.VARBITOID)
	for _, c := range []struct {
		ty   Type
		val  string
		hex  string
		bits int32
	}{
		{bit, "101", "00000003a0", -1},
		{bit, "", "00000000", -1},
		{bit, "1111111100000001", "00000010ff01", 16},
		{varbit, "1", "0000000180", 5},
	} {
		b, err := c.ty.Send(c.val, nil)
		if err != nil || hex.EncodeToString(b) != c.hex {
			t.Errorf("Send(%q) = %x, %v; want %s", c.val, b, err, c.hex)
			continue
		}
		back, err := c.ty.Recv(b, c.bits, nil)
		if err != nil || back != c.val {
			t.Errorf("Recv(%s) = %v, %v; want %q", c.hex, back, err, c.val)
		}
	}
	// The padding bits of the last byte are ignored, as VARBIT_PAD clears them.
	if d, err := bit.Recv([]byte{0, 0, 0, 3, 0xff}, -1, nil); err != nil || d != "111" {
		t.Errorf("Recv with padding bits = %v, %v; want 111", d, err)
	}
	for _, c := range []struct {
		ty     Type
		in     []byte
		typmod int32
		code   string
	}{
		{bit, []byte{0xff, 0xff, 0xff, 0xff}, -1, "22P03"},
		{bit, []byte{0, 0, 0, 3, 0xa0}, 4, "22026"},
		{varbit, []byte{0, 0, 0, 3, 0xa0}, 2, "22001"},
		{bit, []byte{0, 0, 0, 9, 0xa0}, -1, "08P01"},
	} {
		if _, err := c.ty.Recv(c.in, c.typmod, nil); err == nil || err.(*pgerr.Error).Code != c.code {
			t.Errorf("Recv(%x, %d) = %v; want %s", c.in, c.typmod, err, c.code)
		}
	}
}
