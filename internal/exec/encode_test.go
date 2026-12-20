package exec

import (
	"context"
	"database/sql/driver"
	"errors"
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

func col(oid uint32) rewrite.Column { return rewrite.Column{Name: "c", Type: oid, TypMod: -1} }

// encode runs one row through a new encoder and returns the text of each value, "<NULL>" for NULL.
func encode(t *testing.T, env *pgtypes.Env, names Namer, cols []rewrite.Column, row ...driver.Value) []string {
	t.Helper()
	e, err := newEncoder(context.Background(), cols, env, names, nil)
	if err != nil {
		t.Fatal(err)
	}
	vals, err := e.row(row)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(vals))
	for i, v := range vals {
		if v == nil {
			out[i] = "<NULL>"
		} else {
			out[i] = string(v)
		}
	}
	return out
}

func wantText(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("column %d is %q, want %q", i+1, got[i], want[i])
		}
	}
}

func TestEncodeValues(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.BOOLOID), col(pgoid.FLOAT8OID), col(pgoid.FLOAT8OID), col(pgoid.FLOAT8OID), col(pgoid.TEXTOID), col(pgoid.INT4OID)}
	env := pgtypes.DefaultEnv()
	// NULL in every column: nil, never an empty value.
	wantText(t, encode(t, env, nil, cols, nil, nil, nil, nil, nil, nil), "<NULL>", "<NULL>", "<NULL>", "<NULL>", "<NULL>", "<NULL>")
	// bool is t and f; the float NaN is stored as the text "NaN"; 0.1 under extra_float_digits 1 is the
	// shortest text that reads back, and -0 and Infinity keep their names; an empty string is an empty
	// value, not NULL.
	wantText(t, encode(t, env, nil, cols, int64(1), "NaN", 0.1, math.Inf(-1), "", int64(-7)), "t", "NaN", "0.1", "-Infinity", "", "-7")
	wantText(t, encode(t, env, nil, cols, int64(0), math.Copysign(0, -1), 1e21, math.Inf(1), "é", int64(2147483647)), "f", "-0", "1e+21", "Infinity", "é", "2147483647")

	// extra_float_digits 0 prints 15 digits (float8out_internal, DBL_DIG).
	zero := &pgtypes.Env{ExtraFloatDigits: 0, ByteaOutput: "hex"}
	a, b := 0.1, 0.2
	wantText(t, encode(t, zero, nil, []rewrite.Column{col(pgoid.FLOAT8OID)}, a+b), "0.3")
	wantText(t, encode(t, env, nil, []rewrite.Column{col(pgoid.FLOAT8OID)}, a+b), "0.30000000000000004")
}

func TestEncodeBytea(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.BYTEAOID)}
	b := []byte{0x00, 0x61, '\\', 0xff, '\''}
	wantText(t, encode(t, &pgtypes.Env{ByteaOutput: "hex"}, nil, cols, b), `\x00615cff27`)
	wantText(t, encode(t, &pgtypes.Env{ByteaOutput: "escape"}, nil, cols, b), `\000a\\\377'`)
	wantText(t, encode(t, pgtypes.DefaultEnv(), nil, cols, []byte{}), `\x`)
	wantText(t, encode(t, &pgtypes.Env{ByteaOutput: "escape"}, nil, cols, []byte{}), ``)
}

// fakeNamer names the oids of a map and records what it was asked.
type fakeNamer struct {
	names map[[2]uint32]string
	asked [][2]uint32
	err   error
}

func (n *fakeNamer) RegName(_ context.Context, regType, oid uint32) (string, bool, error) {
	n.asked = append(n.asked, [2]uint32{regType, oid})
	s, ok := n.names[[2]uint32{regType, oid}]
	return s, ok, n.err
}

func TestEncodeRegNames(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.REGTYPEOID), col(pgoid.REGTYPEOID), col(pgoid.REGCLASSOID), col(pgoid.OIDOID), col(pgoid.REGTYPEOID)}
	n := &fakeNamer{names: map[[2]uint32]string{{pgoid.REGTYPEOID, 23}: "integer", {pgoid.OIDOID, 23}: "wrong"}}
	got := encode(t, nil, n, cols, int64(23), int64(25), int64(1259), int64(23), nil)
	// The Namer names regtype 23; it does not know 25 or the regclass, which print as numbers; oid is
	// not a reg* type and is not asked; NULL is not asked.
	wantText(t, got, "integer", "25", "1259", "23", "<NULL>")
	if len(n.asked) != 3 {
		t.Errorf("asked %v", n.asked)
	}
	// Without a Namer the number.
	wantText(t, encode(t, nil, nil, cols[:1], int64(23)), "23")

	n.err = pgerr.New(pgerr.InternalError, "catalog gone")
	e, _ := newEncoder(context.Background(), cols[:1], nil, n, nil)
	if _, err := e.row([]driver.Value{int64(23)}); !errors.Is(err, n.err) {
		t.Errorf("Namer error: %v", err)
	}
}

func TestEncodeErrors(t *testing.T) {
	if _, err := newEncoder(context.Background(), []rewrite.Column{col(999999)}, nil, nil, nil); err == nil {
		t.Error("type without a codec: no error")
	}
	e, err := newEncoder(context.Background(), []rewrite.Column{col(pgoid.INT4OID)}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.row([]driver.Value{"not a number"}); err == nil {
		t.Error("string in an int4 column: no error")
	}
}

// R24: the encoder reads len(Result) columns of a row that may have more.
func TestEncodeFewerColumnsThanRow(t *testing.T) {
	wantText(t, encode(t, nil, nil, nil, nil))
	wantText(t, encode(t, nil, nil, []rewrite.Column{col(pgoid.INT4OID)}, int64(1), int64(2)), "1")
}

func TestRowDescription(t *testing.T) {
	cols := []rewrite.Column{
		{Name: "amname", Type: pgoid.NAMEOID, TypMod: -1, TypLen: 64, TableOID: 2601, AttNum: 2},
		{Name: "?column?", Type: pgoid.VARCHAROID, TypMod: 14, TypLen: -1},
	}
	got := RowDescription(cols)
	want := [][7]any{
		{"amname", uint32(2601), uint16(2), uint32(pgoid.NAMEOID), int16(64), int32(-1), int16(0)},
		{"?column?", uint32(0), uint16(0), uint32(pgoid.VARCHAROID), int16(-1), int32(14), int16(0)},
	}
	if len(got) != 2 {
		t.Fatalf("%d fields", len(got))
	}
	for i, g := range got {
		have := [7]any{string(g.Name), g.TableOID, g.TableAttributeNumber, g.DataTypeOID, g.DataTypeSize, g.TypeModifier, g.Format}
		if have != want[i] {
			t.Errorf("field %d is %v, want %v", i+1, have, want[i])
		}
	}
	if rd := RowDescription(nil); rd == nil || len(rd) != 0 {
		t.Errorf("empty Result gives %v", rd)
	}
}

// The encoder keeps one row of buffers: the allocations of one row do not depend on how many rows came
// before, and none is a byte buffer (Out's string is the only one per value).
func TestEncodeAllocs(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.INT4OID), col(pgoid.TEXTOID), col(pgoid.BOOLOID), col(pgoid.FLOAT8OID), col(pgoid.BYTEAOID), col(pgoid.TEXTOID)}
	e, err := newEncoder(context.Background(), cols, pgtypes.DefaultEnv(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	row := []driver.Value{int64(123456), "a longer text value than the first row", int64(1), 0.1, []byte{1, 2, 3}, nil}
	// Warm the buffers: the first row grows them.
	if _, err := e.row(row); err != nil {
		t.Fatal(err)
	}
	measure := func(n int) float64 {
		return testing.AllocsPerRun(n, func() {
			if _, err := e.row(row); err != nil {
				t.Fatal(err)
			}
		})
	}
	small, large := measure(10), measure(10000)
	if small != large {
		t.Errorf("allocations per row: %v over 10 rows, %v over 10000", small, large)
	}
	// One string per value at most: Out returns a string, and the text needs none. The row has 6 columns,
	// 5 of them not NULL.
	if large > 5 {
		t.Errorf("%v allocations per row of 5 values and a NULL", large)
	}
	t.Logf("allocations per row: %v", large)

	// A longer value than before grows the buffer once; the next row of the same size does not.
	row[1] = string(make([]byte, 5000))
	if _, err := e.row(row); err != nil {
		t.Fatal(err)
	}
	if a := measure(10); a > large {
		t.Errorf("allocations after a long value: %v, before %v", a, large)
	}
}
