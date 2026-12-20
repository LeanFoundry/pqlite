package pgtypes

import (
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func TestRecordRoundTrip(t *testing.T) {
	names := []string{"a", "", "näme", "d", "e", "f"}
	oids := []uint32{23, 25, 701, 17, 25, 2249}
	vals := []Datum{int64(-7), nil, 1.5, []byte{0, 1, 255}, "", "x"}
	h := RecordHeader(names, oids)
	b, err := AppendRecord(h, vals)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRecordReader(b)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range r.Fields {
		if f.Name != names[i] || f.OID != oids[i] {
			t.Errorf("field %d is %+v", i, f)
		}
	}
	for i, want := range vals {
		got, ok := r.Next()
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("value %d is %#v, %v; want %#v", i, got, ok, want)
		}
	}
	if _, ok := r.Next(); ok || r.Err() != nil {
		t.Errorf("after the last value: %v", r.Err())
	}
}

func TestRecordNoFields(t *testing.T) {
	b, err := AppendRecord(RecordHeader(nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRecordReader(b)
	if err != nil || len(r.Fields) != 0 {
		t.Fatalf("%v, %v", r, err)
	}
	if _, ok := r.Next(); ok || r.Err() != nil {
		t.Errorf("a record with no fields: %v", r.Err())
	}
}

func TestRecordMalformed(t *testing.T) {
	h := RecordHeader([]string{"a", "b"}, []uint32{25, 701})
	b, err := AppendRecord(h, []Datum{"hello", 2.5})
	if err != nil {
		t.Fatal(err)
	}
	isXX := func(err error) bool {
		pe, ok := err.(*pgerr.Error)
		return ok && pe.Code == pgerr.InternalError
	}
	for n := 0; n < len(b); n++ {
		r, err := NewRecordReader(b[:n])
		if err != nil {
			if !isXX(err) {
				t.Errorf("%d bytes: %v", n, err)
			}
			continue
		}
		for {
			if _, ok := r.Next(); !ok {
				break
			}
		}
		if !isXX(r.Err()) {
			t.Errorf("%d bytes: reading ended with %v", n, r.Err())
		}
	}
	// More bytes than the fields use.
	r, _ := NewRecordReader(append(append([]byte{}, b...), 0))
	for {
		if _, ok := r.Next(); !ok {
			break
		}
	}
	if !isXX(r.Err()) {
		t.Errorf("a byte after the last value: %v", r.Err())
	}
	if _, err := AppendRecord(h, []Datum{"x"}); !isXX(err) {
		t.Errorf("one value for two fields: %v", err)
	}
	if _, err := AppendRecord(h, []Datum{"x", struct{}{}}); !isXX(err) {
		t.Errorf("a struct: %v", err)
	}
}
