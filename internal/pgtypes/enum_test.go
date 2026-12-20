package pgtypes

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// fakeEnums is an EnumSource with one enum type, 16000.
type fakeEnums struct{ set *EnumSet }

func (f fakeEnums) Enum(oid uint32) (*EnumSet, error) {
	if oid == f.set.Type {
		return f.set, nil
	}
	return nil, nil
}
func (f fakeEnums) Codec(oid uint32) (Type, bool, error) {
	if oid == f.set.Type {
		return EnumType(oid), true, nil
	}
	return nil, false, nil
}
func (f fakeEnums) TypeName(uint32) string { return "mood" }

func enumEnv(values ...EnumValue) *Env {
	e := DefaultEnv()
	e.Enums = fakeEnums{NewEnumSet(16000, values)}
	return e
}

// TestEnumCodec: a label reads as its enumsortorder and prints from it, unknown labels and values are errors, and
// the value of a label added later sorts where its enumsortorder says.
func TestEnumCodec(t *testing.T) {
	env := enumEnv(EnumValue{OID: 2, Label: "ok", Order: 2}, EnumValue{OID: 4, Label: "sad", Order: 1}, EnumValue{OID: 6, Label: "mid", Order: 1.5})
	ty := EnumType(16000)
	for in, want := range map[string]float64{"sad": 1, "mid": 1.5, "ok": 2} {
		d, err := ty.In(in, -1, env)
		if err != nil || d != want {
			t.Errorf("In(%q) = %v, %v; want %v", in, d, err, want)
		}
		if out, err := ty.Out(d, env); err != nil || out != in {
			t.Errorf("Out(%v) = %q, %v; want %q", d, out, err, in)
		}
	}
	if d, err := ty.Out(int64(2), env); err != nil || d != "ok" {
		t.Errorf("Out(int64 2) = %q, %v", d, err)
	}
	for _, in := range []string{"", "OK", "nope", strings.Repeat("x", 64)} {
		_, err := ty.In(in, -1, env)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.InvalidTextRepresentation || pe.Message != `invalid input value for enum mood: "`+in+`"` {
			t.Errorf("In(%q): %v", in, err)
		}
	}
	if _, err := ty.Out(3.0, env); err == nil {
		t.Error("Out of a sortorder with no label succeeded")
	}
	if _, err := ty.In("ok", -1, DefaultEnv()); err == nil {
		t.Error("In with no catalog succeeded")
	}
}

// TestEnumUnsafe: a value marked unsafe is refused on input with 55P04 and a hint.
func TestEnumUnsafe(t *testing.T) {
	env := enumEnv(EnumValue{OID: 2, Label: "old", Order: 1}, EnumValue{OID: 4, Label: "new", Order: 2, Unsafe: true})
	ty := EnumType(16000)
	if _, err := ty.In("old", -1, env); err != nil {
		t.Errorf("old: %v", err)
	}
	_, err := ty.In("new", -1, env)
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.UnsafeNewEnumValueUsage || pe.Message != `unsafe use of new value "new" of enum type mood` || pe.Hint == "" {
		t.Errorf("new: %v", err)
	}
}

// TestEnumArray: an array of an enum type round-trips through its text and keeps the sortorders.
func TestEnumArray(t *testing.T) {
	env := enumEnv(EnumValue{OID: 2, Label: "a", Order: 1}, EnumValue{OID: 4, Label: "b", Order: 2})
	ty := EnumArrayType(16001, 16000)
	d, err := ty.In("{b,a,NULL}", -1, env)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := ty.Out(d, env); err != nil || out != "{b,a,NULL}" {
		t.Errorf("Out = %q, %v", out, err)
	}
	r, err := NewArrayReader(d.([]byte))
	if err != nil {
		t.Fatal(err)
	}
	var got []Datum
	for {
		v, null, ok := r.Next()
		if !ok {
			break
		}
		if null {
			v = nil
		}
		got = append(got, v)
	}
	if len(got) != 3 || got[0] != 2.0 || got[1] != 1.0 || got[2] != nil {
		t.Errorf("elements %v", got)
	}
	if _, err := ty.In("{c}", -1, env); err == nil {
		t.Error("an unknown label in an array succeeded")
	}
}
