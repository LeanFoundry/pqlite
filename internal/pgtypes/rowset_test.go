package pgtypes

import (
	"database/sql/driver"
	"math"
	"reflect"
	"testing"
)

func readRowSet(t *testing.T, b []byte) [][]driver.Value {
	t.Helper()
	r, err := NewRowSetReader(b)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]driver.Value
	for {
		row, ok := r.Next()
		if !ok {
			break
		}
		out = append(out, row)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRowSetRoundTrip: every storage class of SQLite comes back as it went in, an empty blob stays distinct from NULL,
// and a set without columns keeps its rows.
func TestRowSetRoundTrip(t *testing.T) {
	negZero := math.Copysign(0, -1)
	rows := [][]Datum{
		{nil, int64(math.MinInt64), 1e300, "", []byte{}},
		{int64(math.MaxInt64), int64(0), negZero, "a\x00b", []byte{0, 255}},
		{nil, nil, nil, nil, nil},
	}
	w := NewRowSetWriter(5)
	for _, r := range rows {
		if err := w.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	got := readRowSet(t, w.Bytes())
	if len(got) != len(rows) {
		t.Fatalf("%d rows, want %d", len(got), len(rows))
	}
	for i, r := range rows {
		for j, want := range r {
			g := got[i][j]
			if f, ok := want.(float64); ok {
				if gf, ok := g.(float64); !ok || math.Float64bits(gf) != math.Float64bits(f) {
					t.Errorf("row %d column %d: %v, want %v", i, j, g, want)
				}
				continue
			}
			if !reflect.DeepEqual(g, driver.Value(want)) {
				t.Errorf("row %d column %d: %#v, want %#v", i, j, g, want)
			}
		}
	}

	z := NewRowSetWriter(0)
	for i := 0; i < 3; i++ {
		if err := z.Add(nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := readRowSet(t, z.Bytes()); len(got) != 3 || len(got[0]) != 0 {
		t.Errorf("zero columns: %v, want 3 empty rows", got)
	}
	if got := readRowSet(t, NewRowSetWriter(2).Bytes()); len(got) != 0 {
		t.Errorf("empty set: %v", got)
	}
}

// TestRowSetErrors: a row of the wrong width, a value of another type and every cut of the stored form are errors.
func TestRowSetErrors(t *testing.T) {
	w := NewRowSetWriter(2)
	if err := w.Add([]Datum{int64(1)}); err == nil {
		t.Error("a row of one value in two columns")
	}
	if err := w.Add([]Datum{int64(1), true}); err == nil {
		t.Error("a bool value")
	}
	w = NewRowSetWriter(2)
	for _, r := range [][]Datum{{int64(300), "text"}, {1.5, []byte("blob")}} {
		if err := w.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	b := w.Bytes()
	for n := 0; n < len(b); n++ {
		r, err := NewRowSetReader(b[:n])
		if err != nil {
			continue
		}
		for {
			if _, ok := r.Next(); !ok {
				break
			}
		}
		if r.Err() == nil {
			t.Errorf("no error for %d of %d bytes", n, len(b))
		}
	}
	r, err := NewRowSetReader(append(append([]byte{}, b...), 0))
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, ok := r.Next(); !ok {
			break
		}
	}
	if r.Err() == nil {
		t.Error("no error for a byte after the last row")
	}
}
