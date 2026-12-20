package srf

import (
	"database/sql/driver"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func intArray(t *testing.T, dims []int32, elems ...driver.Value) []byte {
	t.Helper()
	b := pgtypes.NewArrayBuilder(pgoid.INT4OID, pgtypes.ClassInteger)
	for _, e := range elems {
		if err := b.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	lb := make([]int32, len(dims))
	for i := range lb {
		lb[i] = 1
	}
	out, err := b.Finish(dims, lb)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// rows opens Unnest on the four arguments and returns its rows as text.
func rows(t *testing.T, args ...driver.Value) string {
	t.Helper()
	for len(args) < Places {
		args = append(args, int64(0))
	}
	src, err := Unnest.Open(nil, args)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for {
		row, err := src.Next()
		if err == io.EOF {
			return strings.Join(out, ";")
		}
		if err != nil {
			t.Fatal(err)
		}
		vals := make([]any, len(row))
		for i, v := range row {
			vals[i] = v
		}
		out = append(out, fmt.Sprint(vals...))
	}
}

// TestUnnest: the places run in step to the longest, the shorter ones give NULL, a place that is NULL or 0 has no
// rows, a multi-dimensional array comes in storage order, and the range gives its subscripts up or down.
func TestUnnest(t *testing.T) {
	a123 := intArray(t, []int32{3}, int64(1), int64(2), int64(3))
	ab := intArray(t, []int32{2}, int64(7), nil)
	grid := intArray(t, []int32{2, 2}, int64(1), int64(2), int64(3), int64(4))
	empty := intArray(t, nil)
	for _, c := range []struct {
		name string
		args []driver.Value
		want string
	}{
		{"one array", []driver.Value{a123}, "1 <nil> <nil> <nil> 1;2 <nil> <nil> <nil> 2;3 <nil> <nil> <nil> 3"},
		{"zipped", []driver.Value{a123, ab}, "1 7 <nil> <nil> 1;2 <nil> <nil> <nil> 2;3 <nil> <nil> <nil> 3"},
		{"longer second", []driver.Value{ab, a123}, "7 1 <nil> <nil> 1;<nil> 2 <nil> <nil> 2;<nil> 3 <nil> <nil> 3"},
		{"NULL array", []driver.Value{nil, ab}, "<nil> 7 <nil> <nil> 1;<nil> <nil> <nil> <nil> 2"},
		{"all places empty", []driver.Value{empty, nil, int64(0)}, ""},
		{"two dimensions", []driver.Value{grid}, "1 <nil> <nil> <nil> 1;2 <nil> <nil> <nil> 2;3 <nil> <nil> <nil> 3;4 <nil> <nil> <nil> 4"},
		{"subscripts", []driver.Value{"2,4,0"}, "2 <nil> <nil> <nil> 1;3 <nil> <nil> <nil> 2;4 <nil> <nil> <nil> 3"},
		{"reverse subscripts", []driver.Value{"0,2,1"}, "2 <nil> <nil> <nil> 1;1 <nil> <nil> <nil> 2;0 <nil> <nil> <nil> 3"},
		{"no subscripts", []driver.Value{"3,2,0"}, ""},
		{"subscripts and an array", []driver.Value{"1,1,0", ab}, "1 7 <nil> <nil> 1;<nil> <nil> <nil> <nil> 2"},
	} {
		if got := rows(t, c.args...); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := Unnest.Open(nil, []driver.Value{"x", nil, nil, nil}); err == nil {
		t.Error("a malformed range was accepted")
	}
	if _, err := Unnest.Open(nil, []driver.Value{[]byte("x"), nil, nil, nil}); err == nil {
		t.Error("a malformed array was accepted")
	}
	if !reflect.DeepEqual(Unnest.Columns, []string{"c1", "c2", "c3", "c4", "ord INTEGER"}) || Unnest.NArgs != Places {
		t.Errorf("shape: %v, %d arguments", Unnest.Columns, Unnest.NArgs)
	}
}

// TestRows: a row set comes back row by row with its own number of columns, anything but a BLOB has no rows, a cut BLOB
// is an error, and the name of the tier is the smallest that holds the columns.
func TestRows(t *testing.T) {
	w := pgtypes.NewRowSetWriter(2)
	for _, r := range [][]pgtypes.Datum{{int64(1), "a"}, {nil, []byte{2}}} {
		if err := w.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	read := func(arg driver.Value) (string, error) {
		src, err := TableFuncs["srf_rows4"].Open(nil, []driver.Value{arg})
		if err != nil {
			return "", err
		}
		var out []string
		for {
			row, err := src.Next()
			if err == io.EOF {
				return strings.Join(out, ";"), nil
			}
			if err != nil {
				return "", err
			}
			out = append(out, fmt.Sprint(row))
		}
	}
	for _, c := range []struct {
		arg  driver.Value
		want string
	}{{w.Bytes(), "[1 a];[<nil> [2]]"}, {nil, ""}, {int64(0), ""}} {
		if got, err := read(c.arg); err != nil || got != c.want {
			t.Errorf("rows of %v: %q, %v; want %q", c.arg, got, err, c.want)
		}
	}
	b := w.Bytes()
	if _, err := read(b[:len(b)-1]); err == nil {
		t.Error("a cut row set was accepted")
	}
	for n, want := range map[int]string{0: "srf_rows4", 4: "srf_rows4", 5: "srf_rows16", 64: "srf_rows64", 65: "srf_rows256", 257: "srf_rows384", 385: "srf_rows512", 513: "srf_rows768", 769: "srf_rows998", 998: "srf_rows998", 999: ""} {
		if got := RowsName(n); got != want {
			t.Errorf("RowsName(%d) = %q, want %q", n, got, want)
		}
	}
	if f := TableFuncs["srf_rows256"]; len(f.Columns) != 256 || f.NArgs != 1 || f.Columns[255] != "c256" {
		t.Errorf("srf_rows256 shape: %d columns, %d arguments", len(f.Columns), f.NArgs)
	}
}
