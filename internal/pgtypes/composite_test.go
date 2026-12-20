package pgtypes

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

const cvOID = 16400 // a made-up composite type: (a int, b text, j jsonb, f bool)

func testCV(t testing.TB) Type {
	t.Helper()
	fields := []CompositeField{
		{Name: "a", OID: pgoid.INT4OID, TypMod: -1, AttNum: 1}, {Name: "b", OID: pgoid.TEXTOID, TypMod: -1, AttNum: 2},
		{Name: "j", OID: pgoid.JSONBOID, TypMod: -1, AttNum: 3}, {Name: "f", OID: pgoid.BOOLOID, TypMod: -1, AttNum: 4},
	}
	types := make([]Type, len(fields))
	for i, f := range fields {
		ty, ok := Lookup(f.OID)
		if !ok {
			t.Fatalf("type %d is not registered", f.OID)
		}
		types[i] = ty
	}
	return CompositeType(cvOID, fields, types)
}

func errDetail(err error) string {
	if pe, ok := err.(*pgerr.Error); ok {
		return pe.Code + ": " + pe.Message + " / " + pe.Detail
	}
	return errString(err)
}

func TestCompositeInOut(t *testing.T) {
	cv := testCV(t)
	for _, c := range []struct{ in, out string }{
		{`(1,"a,b",,t)`, `(1,"a,b",,t)`},
		{`(1,"a""b\\c",,t)`, `(1,"a""b\\c",,t)`},
		{`  (2,z,"[1]",f)  `, `(2,z,[1],f)`},
		{`(1,"",,)`, `(1,"",,)`},
		{`(,,,)`, `(,,,)`},
		{`(1,x y,"{""k"": 1}",t)`, `(1,"x y","{""k"": 1}",t)`},
		{`(1,a\,b,,f)`, `(1,"a,b",,f)`},
	} {
		d, err := cv.In(c.in, -1, nil)
		if err != nil {
			t.Errorf("In(%q): %v", c.in, err)
			continue
		}
		got, err := cv.Out(d, nil)
		if err != nil || got != c.out {
			t.Errorf("Out(In(%q)) = %q, %v; want %q", c.in, got, err, c.out)
		}
	}
	for _, c := range []struct{ in, want string }{
		{`(1,a)`, `22P02: malformed record literal: "(1,a)" / Too few columns.`},
		{`(1,a,,t,x)`, `22P02: malformed record literal: "(1,a,,t,x)" / Too many columns.`},
		{`1,a,,t)`, `22P02: malformed record literal: "1,a,,t)" / Missing left parenthesis.`},
		{``, `22P02: malformed record literal: "" / Missing left parenthesis.`},
		{`(1,a,,t) x`, `22P02: malformed record literal: "(1,a,,t) x" / Junk after right parenthesis.`},
		{`(1,"a,,t)`, `22P02: malformed record literal: "(1,"a,,t)" / Unexpected end of input.`},
		{`(1,a\`, `22P02: malformed record literal: "(1,a\" / Unexpected end of input.`},
		{`(1,a,,t`, `22P02: malformed record literal: "(1,a,,t" / Unexpected end of input.`},
		{`(`, `22P02: malformed record literal: "(" / Unexpected end of input.`},
		{`(x,a,,t)`, `22P02: invalid input syntax for type integer: "x" / `},
	} {
		_, err := cv.In(c.in, -1, nil)
		if got := errDetail(err); got != c.want {
			t.Errorf("In(%q) = %s; want %s", c.in, got, c.want)
		}
	}
	// A type with no fields.
	empty := CompositeType(cvOID+1, nil, nil)
	if d, err := empty.In("()", -1, nil); err != nil {
		t.Error(err)
	} else if s, err := empty.Out(d, nil); err != nil || s != "()" {
		t.Errorf("Out = %q, %v", s, err)
	}
	if _, err := empty.In("(1)", -1, nil); errDetail(err) != `22P02: malformed record literal: "(1)" / Too many columns.` {
		t.Errorf("(1) for no fields: %v", err)
	}
}

func TestCompositeRecvSend(t *testing.T) {
	cv := testCV(t)
	d, err := cv.In(`(7,"x y","[1, 2]",t)`, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := cv.Send(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 4 fields; each the type OID, the length and the bytes of the field.
	if n := binary.BigEndian.Uint32(wire); n != 4 {
		t.Errorf("sent %d fields", n)
	}
	back, err := cv.Recv(wire, -1, nil)
	if err != nil || !bytes.Equal(back.([]byte), d.([]byte)) {
		t.Errorf("Recv(Send(d)) = %v, %v; want %v", back, err, d)
	}
	if s, _ := cv.Out(back, nil); s != `(7,"x y","[1, 2]",t)` {
		t.Errorf("Out = %q", s)
	}
	// NULL fields are length -1.
	dn, _ := cv.In(`(,,,)`, -1, nil)
	wire, err = cv.Send(dn, nil)
	if err != nil || len(wire) != 4+4*8 || !bytes.Equal(wire[4+4:4+8], []byte{0xff, 0xff, 0xff, 0xff}) {
		t.Errorf("Send of NULL fields = %x, %v", wire, err)
	}

	put := func(vs ...uint32) []byte {
		var b []byte
		for _, v := range vs {
			b = binary.BigEndian.AppendUint32(b, v)
		}
		return b
	}
	for _, c := range []struct {
		name string
		wire []byte
		want string
	}{
		{"count", put(3), "42804: wrong number of columns: 3, expected 4"},
		{"type", put(4, pgoid.TEXTOID, 1, 'x'), "42804: binary data has type 25 (text) instead of expected 23 (integer) in record column 1"},
		{"short", put(4, pgoid.INT4OID, 100), "22P03: insufficient data left in message"},
		{"negative", put(4, pgoid.INT4OID, 0xfffffffe), "22P03: insufficient data left in message"},
		{"cut", put(4, pgoid.INT4OID), "08P01: insufficient data left in message"},
	} {
		_, err := cv.Recv(c.wire, -1, nil)
		if got := errString(err); got != c.want {
			t.Errorf("%s: Recv = %s; want %s", c.name, got, c.want)
		}
	}
	// An int4 field of 8 bytes is longer than the receive function reads.
	wire = append(put(4, pgoid.INT4OID, 8), 0, 0, 0, 1, 0, 0, 0, 2)
	if _, err := cv.Recv(wire, -1, nil); errString(err) != "22P03: improper binary format in record column 1" {
		t.Errorf("trailing bytes: %v", err)
	}
	// The OID of a field is compared whatever it is, as record_recv does: a type made by the user is no exception.
	wire = append(put(4, 20000, 4), 0, 0, 0, 1)
	wire = append(wire, put(pgoid.TEXTOID, 0xffffffff, pgoid.JSONBOID, 0xffffffff, pgoid.BOOLOID, 0xffffffff)...)
	if _, err := cv.Recv(wire, -1, nil); errString(err) != "42804: binary data has type 20000 (???) instead of expected 23 (integer) in record column 1" {
		t.Errorf("user type OID: %v", err)
	}
}

func TestRecordTypeSend(t *testing.T) {
	cv := testCV(t)
	d, _ := cv.In(`(1,a,,f)`, -1, nil)
	want, _ := cv.Send(d, nil)
	rt := RecordType(pgoid.RECORDOID)
	got, err := rt.Send(d, nil)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("record Send = %x, %v; want %x", got, err, want)
	}
	if _, err := rt.Recv(want, -1, nil); errString(err) != "0A000: input of anonymous composite types is not implemented" {
		t.Errorf("record Recv: %v", err)
	}
	if !IsComposite(rt) || !IsComposite(cv) || IsComposite(typeOf(t, "text")) {
		t.Error("IsComposite")
	}
	// A record in a record is sent by RecordSend.
	h := RecordHeader([]string{"x", "y"}, []uint32{pgoid.RECORDOID, pgoid.INT4OID})
	inner, _ := AppendRecord(RecordHeader([]string{"a"}, []uint32{pgoid.INT4OID}), []Datum{int64(5)})
	outer, _ := AppendRecord(h, []Datum{inner, nil})
	w, err := RecordSend(outer, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantW := []byte{0, 0, 0, 2, 0, 0, 0x08, 0xc9, 0, 0, 0, 16, 0, 0, 0, 1, 0, 0, 0, 23, 0, 0, 0, 4, 0, 0, 0, 5, 0, 0, 0, 23, 0xff, 0xff, 0xff, 0xff}
	if !bytes.Equal(w, wantW) {
		t.Errorf("RecordSend = %x; want %x", w, wantW)
	}
}

// pgxCommand2 builds the binary of one eventstore.command2 as pgx sends it: instance_id, aggregate_type, aggregate_id,
// command_type (text), revision (int2), payload (jsonb, version 1), creator, owner (text, NULL), enforce_owner (bool).
func pgxCommand2(owner bool) []byte {
	be := binary.BigEndian
	var b []byte
	field := func(oid uint32, p []byte) {
		b = be.AppendUint32(b, oid)
		if p == nil {
			b = be.AppendUint32(b, 0xffffffff)
			return
		}
		b = be.AppendUint32(b, uint32(len(p)))
		b = append(b, p...)
	}
	b = be.AppendUint32(nil, 9)
	field(pgoid.TEXTOID, []byte("inst-é"))
	field(pgoid.TEXTOID, []byte("user"))
	field(pgoid.TEXTOID, []byte("agg1"))
	field(pgoid.TEXTOID, []byte("user.added"))
	field(pgoid.INT2OID, []byte{0, 1})
	field(pgoid.JSONBOID, append([]byte{1}, `{"a": [1, {"b": null}]}`...))
	field(pgoid.TEXTOID, []byte("creator"))
	if owner {
		field(pgoid.TEXTOID, []byte("own"))
	} else {
		field(pgoid.TEXTOID, nil)
	}
	field(pgoid.BOOLOID, []byte{1})
	return b
}

func command2Fields() ([]CompositeField, []Type) {
	oids := []uint32{pgoid.TEXTOID, pgoid.TEXTOID, pgoid.TEXTOID, pgoid.TEXTOID, pgoid.INT2OID, pgoid.JSONBOID, pgoid.TEXTOID, pgoid.TEXTOID, pgoid.BOOLOID}
	names := []string{"instance_id", "aggregate_type", "aggregate_id", "command_type", "revision", "payload", "creator", "owner", "enforce_owner"}
	fields := make([]CompositeField, len(oids))
	types := make([]Type, len(oids))
	for i, o := range oids {
		fields[i] = CompositeField{Name: names[i], OID: o, TypMod: -1, AttNum: int16(i + 1)}
		types[i], _ = Lookup(o)
	}
	return fields, types
}

func TestCompositeArrayPgx(t *testing.T) {
	fields, types := command2Fields()
	arr := CompositeArrayType(16500, 16499, fields, types)
	be := binary.BigEndian
	b := be.AppendUint32(nil, 1)  // dimensions
	b = be.AppendUint32(b, 0)     // no NULL element
	b = be.AppendUint32(b, 16499) // element type
	b = be.AppendUint32(b, 2)     // elements
	b = be.AppendUint32(b, 1)     // lower bound
	for _, owner := range []bool{true, false} {
		e := pgxCommand2(owner)
		b = be.AppendUint32(b, uint32(len(e)))
		b = append(b, e...)
	}
	d, err := arr.Recv(b, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := arr.Out(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, `{"(inst-é,user,agg1,user.added,1,\"{\"\"a\"\": [1, {\"\"b\"\": null}]}\",creator,own,t)",`) || !strings.HasSuffix(s, `creator,,t)"}`) {
		t.Errorf("Out = %s", s)
	}
	back, err := arr.Send(d, nil)
	if err != nil || !bytes.Equal(back, b) {
		t.Errorf("Send(Recv(b)) = %x, %v; want %x", back, err, b)
	}
	// The text form reads back to the same array.
	d2, err := arr.In(s, -1, nil)
	if err != nil || !bytes.Equal(d2.([]byte), d.([]byte)) {
		t.Errorf("In(Out(d)) = %v, %v", d2, err)
	}
}

func TestRecordKeyOrder(t *testing.T) {
	cv := testCV(t)
	key := func(s string) []byte {
		d, err := cv.In(s, -1, nil)
		if err != nil {
			t.Fatal(err)
		}
		k, err := cv.Key(d)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	// f false sorts before true; NULL after every value, and a NULL field equals another one.
	want := []string{`(1,a,,f)`, `(1,a,,t)`, `(1,b,,t)`, `(2,a,,t)`, `(,a,,f)`, `(,a,,t)`, `(,a,,)`}
	for i := 1; i < len(want); i++ {
		if bytes.Compare(key(want[i-1]), key(want[i])) >= 0 {
			t.Errorf("%s does not sort before %s", want[i-1], want[i])
		}
	}
	if !bytes.Equal(key(`(1,x,,)`), key(`(1,x,,)`)) || bytes.Equal(key(`(1,x,,)`), key(`(1,x,,f)`)) {
		t.Error("NULL fields compare equal to each other and not to a value")
	}
	// Equality refuses a field type with no equality operator: json.
	h := RecordHeader([]string{"j"}, []uint32{pgoid.JSONOID})
	blob, _ := AppendRecord(h, []Datum{`{}`})
	resolve := func(oid uint32) (Type, error) { ty, _ := Lookup(oid); return ty, nil }
	if _, err := RecordKey(blob, resolve, true); errString(err) != "42883: could not identify an equality operator for type json" {
		t.Errorf("eq on json: %v", err)
	}
	if _, err := RecordKey(blob, resolve, false); err == nil || errString(err)[:5] != "42883" {
		t.Errorf("ordering on json: %v", err)
	}
	// A record in a record.
	inner, _ := AppendRecord(RecordHeader([]string{"a"}, []uint32{pgoid.INT4OID}), []Datum{int64(5)})
	ho := RecordHeader([]string{"r", "n"}, []uint32{pgoid.RECORDOID, pgoid.INT4OID})
	o1, _ := AppendRecord(ho, []Datum{inner, int64(1)})
	o2, _ := AppendRecord(ho, []Datum{inner, int64(2)})
	k1, err1 := RecordKey(o1, resolve, true)
	k2, err2 := RecordKey(o2, resolve, true)
	if err1 != nil || err2 != nil || bytes.Compare(k1, k2) >= 0 {
		t.Errorf("nested keys: %x %x %v %v", k1, k2, err1, err2)
	}
}

func TestRecordFieldAccess(t *testing.T) {
	h := RecordHeader([]string{"a", "näme", "c", "d", "e"}, []uint32{23, 25, 701, 17, 25})
	b, err := AppendRecord(h, []Datum{int64(-7), nil, 1.5, []byte{0, 1}, "xyz"})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []Datum{int64(-7), nil, 1.5, []byte{0, 1}, "xyz"} {
		got, err := RecordFieldAt(b, i)
		if err != nil || !sameDatum(got, want) {
			t.Errorf("RecordFieldAt(%d) = %#v, %v; want %#v", i, got, err, want)
		}
	}
	for _, i := range []int{-1, 5} {
		if _, err := RecordFieldAt(b, i); err == nil {
			t.Errorf("RecordFieldAt(%d) succeeded", i)
		}
	}
	if allocs := testing.AllocsPerRun(10, func() { RecordFieldAt(b, 1) }); allocs > 0 {
		t.Errorf("RecordFieldAt allocates %v times", allocs)
	}
	_, vals, err := RecordValues(b)
	if err != nil || len(vals) != 5 || vals[4] != "xyz" {
		t.Errorf("RecordValues = %#v, %v", vals, err)
	}

	for i, v := range []Datum{int64(9), "long text here", nil, 2.5, nil} {
		w, err := RecordWith(b, i, v)
		if err != nil {
			t.Fatal(err)
		}
		fs, vs, err := RecordValues(w)
		if err != nil || len(fs) != 5 || fs[1].Name != "näme" {
			t.Fatalf("RecordWith(%d): %v, %v", i, fs, err)
		}
		_, orig, _ := RecordValues(b)
		orig[i] = v
		for j := range vs {
			if !sameDatum(vs[j], orig[j]) {
				t.Errorf("RecordWith(%d): field %d is %#v, want %#v", i, j, vs[j], orig[j])
			}
		}
	}
	if _, err := RecordWith(b, 7, nil); err == nil {
		t.Error("RecordWith out of range")
	}

	for _, c := range []struct {
		vals            []Datum
		allNull, noNull bool
	}{
		{[]Datum{nil, nil, nil, nil, nil}, true, false},
		{[]Datum{int64(1), nil, nil, nil, nil}, false, false},
		{[]Datum{int64(1), "", 0.0, []byte{}, "x"}, false, true},
	} {
		blob, _ := AppendRecord(h, c.vals)
		a, n, err := RecordNulls(blob)
		if err != nil || a != c.allNull || n != c.noNull {
			t.Errorf("RecordNulls(%v) = %v, %v, %v", c.vals, a, n, err)
		}
	}
	e, _ := AppendRecord(RecordHeader(nil, nil), nil)
	if a, n, err := RecordNulls(e); !a || !n || err != nil {
		t.Errorf("RecordNulls of no fields = %v, %v, %v", a, n, err)
	}
	if _, _, err := RecordNulls(b[:len(b)-1]); err == nil {
		t.Error("RecordNulls of a cut record")
	}
}
