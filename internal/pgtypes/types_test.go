package pgtypes

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestArrayLayout pins the stored form of arrays and vectors byte for byte (package doc).
func TestArrayLayout(t *testing.T) {
	for _, c := range []struct {
		name string
		a    Array
		hex  string
	}{
		{"text[] with NULL", Array{pgoid.TEXTOID, ClassText, []int32{2}, []int32{1}, []Datum{"a", nil}},
			"0107" + "00000019" + "00000002" + "00000001" + "02" + "0161"},
		{"int2[]", Array{pgoid.INT2OID, ClassInteger, []int32{2}, []int32{1}, []Datum{int64(1), int64(2)}},
			"0102" + "00000015" + "00000002" + "00000001" + "0204"},
		{"oidvector", Array{pgoid.OIDOID, ClassInteger, []int32{2}, []int32{0}, []Datum{int64(1), int64(2)}},
			"0102" + "0000001a" + "00000002" + "00000000" + "0204"},
		{"empty text[]", Array{ElemOID: pgoid.TEXTOID, Class: ClassText}, "0006" + "00000019"},
		{"2-D text[]", Array{pgoid.TEXTOID, ClassText, []int32{2, 2}, []int32{1, 1}, []Datum{"a", "b", "c", "d"}},
			"0206" + "00000019" + "00000002" + "00000001" + "00000002" + "00000001" + "0161" + "0162" + "0163" + "0164"},
		{"lower bound", Array{pgoid.TEXTOID, ClassText, []int32{2}, []int32{-5}, []Datum{"a", "b"}},
			"0106" + "00000019" + "00000002" + "fffffffb" + "0161" + "0162"},
		{"float4[] with NaN", Array{pgoid.FLOAT4OID, ClassFloat, []int32{2}, []int32{1}, []Datum{1.5, "NaN"}},
			"0104" + "000002bc" + "00000002" + "00000001" + "3ff8000000000000" + "7ff8000000000000"},
		{"int8[] zigzag", Array{pgoid.INT8OID, ClassInteger, []int32{2}, []int32{1}, []Datum{int64(-1), int64(300)}},
			"0102" + "00000014" + "00000002" + "00000001" + "01" + "d804"},
		{"bytea[] length prefix", Array{pgoid.BYTEAOID, ClassBlob, []int32{2}, []int32{1}, []Datum{[]byte{0, 0xff}, []byte{}}},
			"0108" + "00000011" + "00000002" + "00000001" + "0200ff" + "00"},
		{"9 elements, NULL in the last", Array{pgoid.INT2OID, ClassInteger, []int32{9}, []int32{1},
			[]Datum{int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), nil}},
			"0103" + "00000015" + "00000009" + "00000001" + "0001" + "00" + "00" + "00" + "00" + "00" + "00" + "00" + "00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := EncodeArray(&c.a)
			if err != nil || hex.EncodeToString(got) != c.hex {
				t.Fatalf("EncodeArray = %x, %v; want %s", got, err, c.hex)
			}
			back, err := DecodeArray(got)
			if err != nil || !sameArray(&c.a, back) {
				t.Fatalf("DecodeArray(%x) = %+v, %v; want %+v", got, back, err, c.a)
			}
		})
	}
}

// TestArrayDecodeErrors: stored bytes that EncodeArray never writes are errors, not panics.
func TestArrayDecodeErrors(t *testing.T) {
	for _, c := range []struct{ name, hex string }{
		{"empty", ""},
		{"header cut", "0106" + "000000"},
		{"7 dimensions", "07" + "00" + "00000019"},
		{"reserved flag bit 4", "0116" + "00000019" + "00000001" + "00000001" + "0161"},
		{"reserved flag bit 7", "0186" + "00000019" + "00000001" + "00000001" + "0161"},
		{"class 0", "0100" + "00000019" + "00000001" + "00000001" + "0161"},
		{"class 5", "010a" + "00000019" + "00000001" + "00000001" + "0161"},
		{"class 7", "010e" + "00000019" + "00000001" + "00000001" + "0161"},
		{"empty array, class 0", "0000" + "00000019"},
		{"bitmap without a NULL", "0107" + "00000019" + "00000001" + "00000001" + "00" + "0161"},
		{"bitmap padding bit", "0107" + "00000019" + "00000001" + "00000001" + "03"},
		{"bitmap cut", "0107" + "00000019" + "00000009" + "00000001" + "00"},
		{"element cut", "0106" + "00000019" + "00000001" + "00000001" + "0261"},
		{"element length cut", "0106" + "00000019" + "00000001" + "00000001" + "80"},
		{"element missing", "0106" + "00000019" + "00000002" + "00000001" + "0161"},
		{"trailing bytes", "0106" + "00000019" + "00000001" + "00000001" + "0161" + "00"},
		{"empty array with bytes", "0006" + "00000019" + "00"},
		{"empty array with bitmap flag", "0007" + "00000019"},
		{"too many items", "0206" + "00000019" + "00010000" + "00000001" + "00010000" + "00000001"},
		{"size over int32", "0106" + "00000019" + "ffffffff" + "00000001"},
		{"varint cut", "0102" + "00000015" + "00000001" + "00000001" + "80"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := hex.DecodeString(c.hex)
			if err != nil {
				t.Fatal(err)
			}
			if a, err := DecodeArray(b); err == nil {
				t.Fatalf("DecodeArray(%s) = %+v, want an error", c.hex, a)
			}
		})
	}
}

// TestMatrix is the storage and compare kind of every type, from section 6 of the plan. unknown and
// void are not in the matrix; the builder chose TEXT and None.
func TestMatrix(t *testing.T) {
	type row struct {
		oid     uint32
		storage string
		cmp     CompareKind
	}
	rows := []row{
		{pgoid.BOOLOID, "INTEGER", Native},
		{pgoid.INT2OID, "INTEGER", Native}, {pgoid.INT4OID, "INTEGER", Native}, {pgoid.INT8OID, "INTEGER", Native},
		{pgoid.FLOAT4OID, "", Native}, {pgoid.FLOAT8OID, "", Native}, {pgoid.NUMERICOID, "TEXT", Key},
		{pgoid.DATEOID, "INTEGER", Native}, {pgoid.TIMESTAMPOID, "INTEGER", Native}, {pgoid.TIMESTAMPTZOID, "INTEGER", Native}, {pgoid.INTERVALOID, "BLOB", Key},
		{pgoid.TIMEOID, "INTEGER", Native}, {pgoid.TIMETZOID, "BLOB", Native},
		{pgoid.TEXTOID, "TEXT", Native}, {pgoid.VARCHAROID, "TEXT", Native}, {pgoid.NAMEOID, "TEXT", Native},
		{pgoid.CHAROID, "TEXT", Native}, {pgoid.BPCHAROID, "TEXT", NativeRTrim}, {pgoid.REFCURSOROID, "TEXT", Native},
		{pgoid.BYTEAOID, "BLOB", Native}, {pgoid.UUIDOID, "BLOB", Native},
		{pgoid.BITOID, "TEXT", Native}, {pgoid.VARBITOID, "TEXT", Native},
		{pgoid.UNKNOWNOID, "TEXT", None}, {pgoid.VOIDOID, "TEXT", None},
		{pgoid.ACLITEMOID, "TEXT", None}, {pgoid.PG_NODE_TREEOID, "TEXT", None}, {pgoid.JSONOID, "TEXT", None}, {pgoid.JSONBOID, "TEXT", Key}, {pgoid.JSONPATHOID, "TEXT", None},
		{pgoid.OIDVECTOROID, "BLOB", Key}, {pgoid.INT2VECTOROID, "BLOB", Key},
	}
	for _, name := range []string{"oid", "xid", "cid", "regproc", "regprocedure", "regoper", "regoperator", "regclass",
		"regtype", "regnamespace", "regrole", "regcollation", "regconfig", "regdictionary"} {
		rows = append(rows, row{oidOf(t, name), "INTEGER", Native})
	}
	for _, name := range []string{"_text", "_name", "_oid", "_char", "_int2", "_int4", "_float4"} {
		rows = append(rows, row{oidOf(t, name), "BLOB", Key})
	}
	// The arrays of the other scalar types, which the recorded files do not name.
	for _, oid := range []uint32{pgoid.INT8ARRAYOID, pgoid.BOOLARRAYOID, pgoid.FLOAT8ARRAYOID, pgoid.VARCHARARRAYOID,
		pgoid.BPCHARARRAYOID, pgoid.NUMERICARRAYOID, pgoid.BYTEAARRAYOID, pgoid.DATEARRAYOID, pgoid.TIMEARRAYOID,
		pgoid.TIMESTAMPARRAYOID, pgoid.TIMESTAMPTZARRAYOID, pgoid.TIMETZARRAYOID, pgoid.INTERVALARRAYOID, pgoid.UUIDARRAYOID, pgoid.JSONARRAYOID, pgoid.JSONBARRAYOID, pgoid.JSONPATHARRAYOID, pgoid.BITARRAYOID, pgoid.VARBITARRAYOID} {
		rows = append(rows, row{oid, "BLOB", Key})
	}
	for _, r := range rows {
		ty, ok := Lookup(r.oid)
		if !ok {
			t.Errorf("OID %d is not registered", r.oid)
			continue
		}
		if ty.OID() != r.oid || ty.Storage() != r.storage || ty.Compare() != r.cmp {
			t.Errorf("OID %d: OID %d, storage %q, compare %d; want %q, %d", r.oid, ty.OID(), ty.Storage(), ty.Compare(), r.storage, r.cmp)
		}
		if _, err := ty.Key(nil); err == nil && r.cmp != Key {
			t.Errorf("OID %d: Key succeeded for a type whose Compare is not Key", r.oid)
		}
	}
	if len(registry) != len(rows) {
		t.Errorf("%d types registered, want %d", len(registry), len(rows))
	}
}

func TestRegistry(t *testing.T) {
	if !slices.IsSortedFunc(registry, func(a, b Type) int { return int(int64(a.OID()) - int64(b.OID())) }) {
		t.Error("registry is not sorted by OID")
	}
	for _, oid := range []uint32{0, 1, 16 + 1000, pgoid.TEXTOID + 1, 1 << 31} {
		if ty, ok := Lookup(oid); ok && ty.OID() != oid {
			t.Errorf("Lookup(%d) returned OID %d", oid, ty.OID())
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("registering an OID twice did not panic")
		}
	}()
	register(registry[0])
}

// TestNameLookup: a reg* value that is a name needs the catalog; a number or "-" does not.
func TestNameLookup(t *testing.T) {
	for _, name := range []string{"regproc", "regprocedure", "regoper", "regoperator", "regclass", "regtype",
		"regnamespace", "regrole", "regcollation", "regconfig", "regdictionary"} {
		ty := typeOf(t, name)
		for _, s := range []string{"pg_class", " 99999 ", "-1", "public.t", `"My Table"`} {
			_, err := ty.In(s, -1, nil)
			var nl *NameLookup
			if !errors.As(err, &nl) || nl.Type != ty.OID() || nl.Text != s {
				t.Errorf("%s.In(%q) error = %v, want a NameLookup of the text", name, s, err)
			}
		}
		if d, err := ty.In("1259", -1, nil); err != nil || d != int64(1259) {
			t.Errorf("%s.In(1259) = %v, %v", name, d, err)
		}
	}
}

// TestPlainText covers the types the recordings do not: unknown, void, aclitem, pg_node_tree.
func TestPlainText(t *testing.T) {
	for _, c := range []struct {
		oid    uint32
		in     string
		binary bool
	}{
		{pgoid.UNKNOWNOID, "any text", true},
		{pgoid.ACLITEMOID, "postgres=r/postgres", false},
	} {
		ty, _ := Lookup(c.oid)
		if ty == nil {
			t.Errorf("OID %d is not registered", c.oid)
			continue
		}
		d, err := ty.In(c.in, -1, nil)
		if err != nil || d != c.in {
			t.Errorf("OID %d: In(%q) = %#v, %v", c.oid, c.in, d, err)
			continue
		}
		if s, err := ty.Out(d, nil); err != nil || s != c.in {
			t.Errorf("OID %d: Out = %q, %v", c.oid, s, err)
		}
		_, sendErr := ty.Send(d, nil)
		_, recvErr := ty.Recv([]byte(c.in), -1, nil)
		if c.binary && (sendErr != nil || recvErr != nil) {
			t.Errorf("OID %d: Send %v, Recv %v", c.oid, sendErr, recvErr)
		}
		if !c.binary {
			if got, want := errString(sendErr), "42883: no binary output function available for type aclitem"; got != want {
				t.Errorf("Send error = %q, want %q", got, want)
			}
			if got, want := errString(recvErr), "42883: no binary input function available for type aclitem"; got != want {
				t.Errorf("Recv error = %q, want %q", got, want)
			}
		}
	}
	// pg_node_tree: PostgreSQL refuses input in both forms (pseudotypes.c) and prints and sends the
	// stored text.
	node, _ := Lookup(pgoid.PG_NODE_TREEOID)
	const tree = "{QUERY :commandType 1}"
	want := "0A000: cannot accept a value of type pg_node_tree"
	if _, err := node.In(tree, -1, nil); errString(err) != want {
		t.Errorf("pg_node_tree.In error = %q, want %q", errString(err), want)
	}
	if _, err := node.Recv([]byte(tree), -1, nil); errString(err) != want {
		t.Errorf("pg_node_tree.Recv error = %q, want %q", errString(err), want)
	}
	if s, err := node.Out(tree, nil); err != nil || s != tree {
		t.Errorf("pg_node_tree.Out = %q, %v", s, err)
	}
	if b, err := node.Send(tree, nil); err != nil || string(b) != tree {
		t.Errorf("pg_node_tree.Send = %q, %v", b, err)
	}
	// void: PostgreSQL's void_in ignores its input; void_out prints nothing; no bytes on the wire.
	void, _ := Lookup(pgoid.VOIDOID)
	if void == nil {
		t.Fatal("void is not registered")
	}
	d, err := void.In("ignored", -1, nil)
	if err != nil || d != "" {
		t.Fatalf("void.In = %#v, %v; want the non-NULL value \"\"", d, err)
	}
	if s, err := void.Out(d, nil); err != nil || s != "" {
		t.Errorf("void.Out = %q, %v", s, err)
	}
	if b, err := void.Send(d, nil); err != nil || len(b) != 0 {
		t.Errorf("void.Send = %x, %v", b, err)
	}
	if d, err := void.Recv(nil, -1, nil); err != nil || d != "" {
		t.Errorf("void.Recv = %#v, %v", d, err)
	}
}

// TestWrongDatum: a Datum of another Go type is an error, never a panic.
func TestWrongDatum(t *testing.T) {
	for _, tt := range testTypes {
		ty := typeOf(t, tt.name)
		for _, d := range []Datum{struct{}{}, 1.5i} {
			if s, err := ty.Out(d, nil); err == nil {
				t.Errorf("%s.Out(%T) = %q, want an error", tt.name, d, s)
			}
			if b, err := ty.Send(d, nil); err == nil {
				t.Errorf("%s.Send(%T) = %x, want an error", tt.name, d, b)
			}
		}
	}
}

// TestEncodeZeroDimension: an array with a dimension of 0 has no elements, and PostgreSQL's array_send
// writes it as ndim 0, so the stored form is the empty array. A vector keeps its one dimension.
func TestEncodeZeroDimension(t *testing.T) {
	empty, err := EncodeArray(&Array{ElemOID: pgoid.TEXTOID, Class: ClassText})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []Array{
		{ElemOID: pgoid.TEXTOID, Class: ClassText, Dims: []int32{0}, Lbounds: []int32{1}},
		{ElemOID: pgoid.TEXTOID, Class: ClassText, Dims: []int32{2, 0}, Lbounds: []int32{1, 1}},
		{ElemOID: pgoid.TEXTOID, Class: ClassText, Dims: []int32{0, 2, 3}, Lbounds: []int32{5, 1, 1}},
	} {
		got, err := EncodeArray(&a)
		if err != nil || !bytes.Equal(got, empty) {
			t.Errorf("EncodeArray(dims %v) = %x, %v; want %x", a.Dims, got, err, empty)
		}
	}
	ty := typeOf(t, "oidvector")
	d, err := ty.In("", -1, nil)
	if want := "0102" + "0000001a" + "00000000" + "00000000"; err != nil || hex.EncodeToString(d.([]byte)) != want {
		t.Errorf("oidvector.In(\"\") = %x, %v; want %s", d, err, want)
	}
}

// TestRecvZeroDimension: ArrayGetNItems multiplies the dimensions in int32 and checks the product
// against MaxArraySize only at the end, so a 0 after an oversized dimension is an empty array, and
// an int32 overflow is an error.
func TestRecvZeroDimension(t *testing.T) {
	ty := typeOf(t, "_text")
	empty, err := EncodeArray(&Array{ElemOID: pgoid.TEXTOID, Class: ClassText})
	if err != nil {
		t.Fatal(err)
	}
	msg := func(dims ...uint32) []byte {
		b := binary.BigEndian.AppendUint32(nil, uint32(len(dims)))
		b = binary.BigEndian.AppendUint32(b, 0)
		b = binary.BigEndian.AppendUint32(b, pgoid.TEXTOID)
		for _, d := range dims {
			b = binary.BigEndian.AppendUint32(b, d)
			b = binary.BigEndian.AppendUint32(b, 1)
		}
		return b
	}
	for _, dims := range [][]uint32{{134217728, 0}, {0, 134217728}, {20000, 20000, 0}, {0}} {
		d, err := ty.Recv(msg(dims...), -1, nil)
		if err != nil || !bytes.Equal(d.([]byte), empty) {
			t.Errorf("Recv(dims %v) = %x, %v; want the empty array", dims, d, err)
		}
	}
	const big = "54000: array size exceeds the maximum allowed (134217727)"
	for _, dims := range [][]uint32{{134217728}, {65536, 65536}, {100000, 100000, 0}, {0x80000000, 0}} {
		d, err := ty.Recv(msg(dims...), -1, nil)
		if errString(err) != big {
			t.Errorf("Recv(dims %v) = %x, %v; want %s", dims, d, errString(err), big)
		}
	}
}

// TestArrayElemClass: the stored form says how its elements are stored, so that an array of a type
// the registry does not know (a catalog type, OID 16384 and up) decodes.
func TestArrayElemClass(t *testing.T) {
	const catalogOID = 16390
	for _, c := range []struct {
		class ElemClass
		elems []Datum
		hex   string // the flags byte, with the null bit set when the array has a NULL
	}{
		{ClassInteger, []Datum{int64(-7), nil, int64(1 << 40)}, "03"},
		{ClassFloat, []Datum{1.5, "NaN", nil}, "05"},
		{ClassText, []Datum{"x", nil, ""}, "07"},
		{ClassBlob, []Datum{[]byte{1}, nil, []byte{}}, "09"},
		{ClassInteger, []Datum{int64(5), int64(6), int64(7)}, "02"},
		{ClassFloat, []Datum{1.5, 2.5, 3.5}, "04"},
		{ClassText, []Datum{"x", "y", "z"}, "06"},
		{ClassBlob, []Datum{[]byte{1}, []byte{2}, []byte{3}}, "08"},
	} {
		a := &Array{ElemOID: catalogOID, Class: c.class, Dims: []int32{3}, Lbounds: []int32{1}, Elems: c.elems}
		b, err := EncodeArray(a)
		if err != nil {
			t.Errorf("class %d: EncodeArray: %v", c.class, err)
			continue
		}
		if got := hex.EncodeToString(b[1:2]); got != c.hex {
			t.Errorf("class %d: flags %s, want %s", c.class, got, c.hex)
		}
		back, err := DecodeArray(b)
		if err != nil || !sameArray(a, back) {
			t.Errorf("class %d: DecodeArray(%x) = %+v, %v; want %+v", c.class, b, back, err, a)
		}
		// An empty array keeps its class.
		e, err := EncodeArray(&Array{ElemOID: catalogOID, Class: c.class})
		if err != nil {
			t.Errorf("class %d: EncodeArray(empty): %v", c.class, err)
			continue
		}
		if back, err := DecodeArray(e); err != nil || back.Class != c.class || back.ElemOID != catalogOID || len(back.Dims) != 0 {
			t.Errorf("class %d: DecodeArray(%x) = %+v, %v", c.class, e, back, err)
		}
	}
	// Encode needs a class, and elements that fit it.
	for _, a := range []*Array{
		{ElemOID: catalogOID, Dims: []int32{1}, Lbounds: []int32{1}, Elems: []Datum{"x"}},
		{ElemOID: catalogOID, Class: 5, Dims: []int32{1}, Lbounds: []int32{1}, Elems: []Datum{"x"}},
		{ElemOID: catalogOID, Class: ClassInteger, Dims: []int32{1}, Lbounds: []int32{1}, Elems: []Datum{"x"}},
	} {
		if b, err := EncodeArray(a); err == nil {
			t.Errorf("EncodeArray(%+v) = %x, want an error", a, b)
		}
	}
	for storage, want := range map[string]ElemClass{"INTEGER": ClassInteger, "": ClassFloat, "REAL": ClassFloat, "TEXT": ClassText, "BLOB": ClassBlob} {
		if got := ElemClassOf(storage); got != want {
			t.Errorf("ElemClassOf(%q) = %d, want %d", storage, got, want)
		}
	}
}
