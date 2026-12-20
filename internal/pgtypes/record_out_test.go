package pgtypes

import (
	"strconv"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// stored is the stored form of the value that the type oid reads from text.
func stored(t *testing.T, oid uint32, text string) Datum {
	t.Helper()
	ty, ok := Lookup(oid)
	if !ok {
		t.Fatalf("no type %d", oid)
	}
	d, err := ty.In(text, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRecordOut(t *testing.T) {
	inner, err := AppendRecord(RecordHeader([]string{"a", "b"}, []uint32{23, 25}), []Datum{int64(1), "x y"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		oids []uint32
		vals []Datum
		env  *Env
		want string
	}{
		{"plain", []uint32{23, 25}, []Datum{int64(1), "abc"}, nil, `(1,abc)`},
		{"no fields", nil, nil, nil, `()`},
		{"nulls", []uint32{23, 25}, []Datum{nil, nil}, nil, `(,)`},
		{"empty text is quoted", []uint32{23, 25}, []Datum{int64(2), ""}, nil, `(2,"")`},
		{"specials", []uint32{25, 25, 25, 25, 25, 25}, []Datum{"a b", "a,b", "(x)", "tab\tx", " lead", "line\nfeed"}, nil,
			"(\"a b\",\"a,b\",\"(x)\",\"tab\tx\",\" lead\",\"line\nfeed\")"},
		{"quote and backslash are doubled", []uint32{25, 25}, []Datum{`he said "hi"`, `a\d`}, nil, `("he said ""hi""","a\\d")`},
		{"bool and float", []uint32{16, 701, 701}, []Datum{int64(1), 2.0, 0.1}, nil, `(t,2,0.1)`},
		{"extra_float_digits", []uint32{701, 701}, []Datum{1.0 / 3, 1.0 / 3}, &Env{ExtraFloatDigits: -1}, `(0.33333333333333,0.33333333333333)`},
		{"bytea hex", []uint32{17}, []Datum{[]byte{0xde, 0xad}}, nil, `("\\xdead")`},
		{"bytea escape", []uint32{17}, []Datum{[]byte{'a', 0, '\\'}}, &Env{ByteaOutput: "escape"}, `("a\\000\\\\")`},
		{"array with quotes", []uint32{1009}, []Datum{stored(t, 1009, `{"a b",c,"q\"x"}`)}, nil, `("{""a b"",c,""q\\""x""}")`},
		{"nested record", []uint32{2249, 23}, []Datum{inner, int64(3)}, nil, `("(1,""x y"")",3)`},
		{"numeric", []uint32{1700, 1700}, []Datum{stored(t, 1700, "1.50"), stored(t, 1700, "-1")}, nil, `(1.50,-1)`},
	} {
		names := make([]string, len(c.oids))
		for i := range names {
			names[i] = "f" + strconv.Itoa(i)
		}
		b, err := AppendRecord(RecordHeader(names, c.oids), c.vals)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		// the OID of a table's row type reads the same stored form
		for _, oid := range []uint32{2249, 16386} {
			if got, err := RecordType(oid).Out(b, c.env); err != nil || got != c.want {
				t.Errorf("%s (type %d): got %q, %v; want %q", c.name, oid, got, err, c.want)
			}
		}
	}
}

func TestRecordOutNames(t *testing.T) {
	b, err := AppendRecord(RecordHeader([]string{"c", "n"}, []uint32{2205, 23}), []Datum{int64(16386), int64(5)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := RecordOut(b, nil, func(typ, oid uint32) (string, bool, error) { return "my table", typ == 2205 && oid == 16386, nil })
	if err != nil || got != `("my table",5)` {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := RecordType(2249).Out(b, nil); err != nil || got != `(16386,5)` {
		t.Errorf("without names: %q, %v", got, err)
	}
}

func TestRecordTypeCodec(t *testing.T) {
	rt := RecordType(2249)
	for name, err := range map[string]error{
		"In":   func() error { _, err := rt.In("(1)", -1, nil); return err }(),
		"Recv": func() error { _, err := rt.Recv(nil, -1, nil); return err }(),
	} {
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, send := rt.Binary(); !send {
		t.Error("a record has no send function")
	}
	if _, err := rt.Send(nil, nil); err == nil {
		t.Error("Send: no error")
	}
	if _, err := rt.Out([]byte{9}, nil); err == nil {
		t.Error("Out of a bad blob: no error")
	}
	if _, ok := Lookup(2249); ok {
		t.Error("RECORD is registered")
	}
}
