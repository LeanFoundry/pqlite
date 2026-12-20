package pgtypes

import (
	"runtime"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// arrayOIDs maps the element type of each of the 21 array types of this package to the array type.
var arrayOIDs = map[uint32]uint32{
	pgoid.TEXTOID: pgoid.TEXTARRAYOID, pgoid.NAMEOID: pgoid.NAMEARRAYOID, pgoid.OIDOID: pgoid.OIDARRAYOID,
	pgoid.CHAROID: pgoid.CHARARRAYOID, pgoid.INT2OID: pgoid.INT2ARRAYOID, pgoid.INT4OID: pgoid.INT4ARRAYOID,
	pgoid.FLOAT4OID: pgoid.FLOAT4ARRAYOID, pgoid.INT8OID: pgoid.INT8ARRAYOID, pgoid.BOOLOID: pgoid.BOOLARRAYOID,
	pgoid.FLOAT8OID: pgoid.FLOAT8ARRAYOID, pgoid.VARCHAROID: pgoid.VARCHARARRAYOID, pgoid.BPCHAROID: pgoid.BPCHARARRAYOID,
	pgoid.NUMERICOID: pgoid.NUMERICARRAYOID, pgoid.BYTEAOID: pgoid.BYTEAARRAYOID, pgoid.DATEOID: pgoid.DATEARRAYOID,
	pgoid.TIMEOID: pgoid.TIMEARRAYOID, pgoid.TIMESTAMPOID: pgoid.TIMESTAMPARRAYOID,
	pgoid.TIMESTAMPTZOID: pgoid.TIMESTAMPTZARRAYOID, pgoid.TIMETZOID: pgoid.TIMETZARRAYOID,
	pgoid.INTERVALOID: pgoid.INTERVALARRAYOID, pgoid.UUIDOID: pgoid.UUIDARRAYOID,
}

// TestArrayRoundTrip: every array type reads back what it printed and what it sent, in 0 to 3
// dimensions, with lower bounds and NULLs.
func TestArrayRoundTrip(t *testing.T) {
	if len(arrayOIDs) != 21 {
		t.Fatalf("%d array types, want 21", len(arrayOIDs))
	}
	for elem, arr := range arrayOIDs {
		ty, ok := Lookup(arr)
		if !ok {
			t.Errorf("array type %d is not registered", arr)
			continue
		}
		t.Run(ty.(*typ).name, func(t *testing.T) {
			r := newRand(uint64(arr))
			for i := 0; i < propRuns; i++ {
				a := genArray(r, elem)
				if elemNames[elem] == "timetz" && hasWideZone(a) {
					continue // timetz_in and timetz_recv reject a zone beyond 16 hours that timetz_out prints
				}
				d, err := EncodeArray(a)
				if err != nil {
					t.Fatal(err)
				}
				env := DefaultEnv()
				if i%2 == 1 {
					env = &Env{ExtraFloatDigits: 3, ByteaOutput: "escape"}
				}
				s, err := ty.Out(d, env)
				if err != nil {
					t.Fatalf("Out(%+v): %v", a, err)
				}
				if back, err := ty.In(s, -1, env); err != nil || !sameDatum(back, d) {
					t.Fatalf("In(Out(%+v)) = In(%q) = %#v, %v", a, s, back, err)
				}
				b, err := ty.Send(d, env)
				if err != nil {
					t.Fatalf("Send(%+v): %v", a, err)
				}
				if back, err := ty.Recv(b, -1, env); err != nil || !sameDatum(back, d) {
					t.Fatalf("Recv(Send(%+v)) = Recv(%x) = %#v, %v", a, b, back, err)
				}
			}
		})
	}
}

func hasWideZone(a *Array) bool {
	for _, d := range a.Elems {
		if d != nil && wide("timetz", d) {
			return true
		}
	}
	return false
}

// TestArrayTypmod: the element typmod of a cast applies to every element, as array_in passes it to
// the element's input function.
func TestArrayTypmod(t *testing.T) {
	ty, _ := Lookup(pgoid.VARCHARARRAYOID)
	if _, err := ty.In("{abc,abcdef}", 3+4, nil); errString(err) != "22001: value too long for type character varying(3)" {
		t.Errorf("varchar(3)[] of abcdef: %v", err)
	}
	d, err := ty.In("{abc,ab}", 3+4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := ty.Out(d, nil); s != "{abc,ab}" {
		t.Errorf("Out = %q", s)
	}
}

// TestArrayRecvErrors: array_recv's errors.
func TestArrayRecvErrors(t *testing.T) {
	ty, _ := Lookup(pgoid.INT4ARRAYOID)
	hdr := func(ndim, flags, elem uint32) []byte {
		var b []byte
		for _, v := range []uint32{ndim, flags, elem} {
			b = append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
		}
		return b
	}
	for _, c := range []struct {
		name string
		in   []byte
		want string
	}{
		{"element type", hdr(0, 0, pgoid.TEXTOID), "42804: binary data has array element type 25 (text) instead of expected 23 (integer)"},
		{"negative dimensions", hdr(0xffffffff, 0, pgoid.INT4OID), "22P03: invalid number of dimensions: -1"},
		{"too many dimensions", hdr(7, 0, pgoid.INT4OID), "54000: number of array dimensions (7) exceeds the maximum allowed (6)"},
		{"flags", hdr(0, 2, pgoid.INT4OID), "22P03: invalid array flags"},
	} {
		if _, err := ty.Recv(c.in, -1, nil); errString(err) != c.want {
			t.Errorf("%s: %q, want %q", c.name, errString(err), c.want)
		}
	}
}

// TestArrayReaderNoElements: reading an 8 MiB array of NULLs, 64 million elements, allocates no
// element list.
func TestArrayReaderNoElements(t *testing.T) {
	const n = 8 << 23
	b := NewArrayBuilder(pgoid.INT4OID, ClassInteger)
	b.nulls = make([]byte, n/8)
	for i := range b.nulls {
		b.nulls[i] = 0xff
	}
	b.n, b.nnull = n, n
	blob, err := b.Finish([]int32{n}, []int32{1})
	if err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, err := NewArrayReader(blob)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for {
		_, null, ok := r.NextRaw()
		if !ok {
			break
		}
		if !null {
			t.Fatal("an element is not NULL")
		}
		count++
	}
	runtime.ReadMemStats(&after)
	if count != n || r.Err() != nil {
		t.Fatalf("read %d elements, error %v", count, r.Err())
	}
	if d := after.TotalAlloc - before.TotalAlloc; d > 1<<16 {
		t.Errorf("reading allocated %d bytes", d)
	}
}
