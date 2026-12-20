package session

import (
	"cmp"
	"context"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"testing"
)

func bin16(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
func bin32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func bin64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

// binArr is the binary form of a one-dimensional array of type elem, with the lower bound 1; a nil element is NULL.
func binArr(elem uint32, elems ...[]byte) []byte { return binArrFrom(1, elem, elems...) }

// binArrFrom is binArr with another lower bound: an oidvector and an int2vector start at 0.
func binArrFrom(lbound uint32, elem uint32, elems ...[]byte) []byte {
	flags := uint32(0)
	for _, e := range elems {
		if e == nil {
			flags = 1
		}
	}
	b := slices.Concat(bin32(1), bin32(flags), bin32(elem), bin32(uint32(len(elems))), bin32(lbound))
	for _, e := range elems {
		if e == nil {
			b = append(b, bin32(math.MaxUint32)...)
			continue
		}
		b = slices.Concat(b, bin32(uint32(len(e))), e)
	}
	return b
}

// binVal is a value in its text output and in its binary form.
type binVal struct {
	text string
	bin  []byte
}

// textIn is the text to send for a value when it is not the output text: a reg* name other than a regclass is not
// resolved yet.
var textIn = map[string]string{"integer": "23"}

// binCases are the types with a binary form.
var binCases = []struct {
	name string
	oid  uint32
	vals []binVal
}{
	{"bool", 16, []binVal{{"t", []byte{1}}, {"f", []byte{0}}}},
	{"int2", 21, []binVal{{"0", bin16(0)}, {"-32768", bin16(0x8000)}, {"32767", bin16(0x7fff)}}},
	{"int4", 23, []binVal{{"0", bin32(0)}, {"-2147483648", bin32(0x80000000)}, {"2147483647", bin32(0x7fffffff)}}},
	{"int8", 20, []binVal{{"0", bin64(0)}, {"-9223372036854775808", bin64(1 << 63)}, {"9223372036854775807", bin64(1<<63 - 1)}}},
	{"oid", 26, []binVal{{"0", bin32(0)}, {"4294967295", bin32(math.MaxUint32)}}},
	{"xid", 28, []binVal{{"4294967295", bin32(math.MaxUint32)}}},
	{"cid", 29, []binVal{{"7", bin32(7)}}},
	{"float4", 700, []binVal{{"1.5", bin32(0x3fc00000)}, {"-2.25", bin32(0xc0100000)}, {"0.1", bin32(0x3dcccccd)}, {"NaN", bin32(0x7fc00000)}, {"-Infinity", bin32(0xff800000)}}},
	{"float8", 701, []binVal{{"1.5", bin64(0x3ff8000000000000)}, {"0.1", bin64(0x3fb999999999999a)}, {"NaN", bin64(0x7ff8000000000000)}, {"Infinity", bin64(0x7ff0000000000000)}}},
	{"text", 25, []binVal{{"", []byte{}}, {"abc", []byte("abc")}, {"héllo wörld", []byte("héllo wörld")}}},
	{"varchar", 1043, []binVal{{"", []byte{}}, {"héllo", []byte("héllo")}}},
	{"bpchar", 1042, []binVal{{"ab", []byte("ab")}, {"é", []byte("é")}}},
	{"name", 19, []binVal{{"abc", []byte("abc")}}},
	{"char", 18, []binVal{{"a", []byte("a")}, {"7", []byte("7")}}},
	{"bytea", 17, []binVal{{`\x00ff10`, []byte{0, 0xff, 0x10}}, {`\x`, []byte{}}}},
	{"bit", 1560, []binVal{{"101", append(bin32(3), 0xa0)}, {"1111111100000001", append(bin32(16), 0xff, 0x01)}, {"", bin32(0)}}},
	{"varbit", 1562, []binVal{{"1", append(bin32(1), 0x80)}, {"0000000011", append(bin32(10), 0x00, 0xc0)}}},
	{"uuid", 2950, []binVal{{"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", []byte("\xa0\xee\xbc\x99\x9c\x0b\x4e\xf8\xbb\x6d\x6b\xb9\xbd\x38\x0a\x11")}}},
	{"regclass", 2205, []binVal{{"pg_class", bin32(1259)}}},
	{"regtype", 2206, []binVal{{"integer", bin32(23)}}},
	{"oidvector", 30, []binVal{{"1 2 3", binArrFrom(0, 26, bin32(1), bin32(2), bin32(3))}}},
	{"int2vector", 22, []binVal{{"1 -1", binArrFrom(0, 21, bin16(1), bin16(0xffff))}}},
	{"int2[]", 1005, []binVal{{"{1,NULL,3}", binArr(21, bin16(1), nil, bin16(3))}}},
	{"int4[]", 1007, []binVal{{"{1,2,3}", binArr(23, bin32(1), bin32(2), bin32(3))}}},
	{"text[]", 1009, []binVal{{`{a,b,"c d",NULL}`, binArr(25, []byte("a"), []byte("b"), []byte("c d"), nil)}}},
	{"name[]", 1003, []binVal{{"{a,b}", binArr(19, []byte("a"), []byte("b"))}}},
	{"oid[]", 1028, []binVal{{"{1,4294967295}", binArr(26, bin32(1), bin32(math.MaxUint32))}}},
	{`"char"[]`, 1002, []binVal{{"{a,b}", binArr(18, []byte("a"), []byte("b"))}}},
	{"uuid[]", 2951, []binVal{{"{a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11,NULL}", binArr(2950, []byte("\xa0\xee\xbc\x99\x9c\x0b\x4e\xf8\xbb\x6d\x6b\xb9\xbd\x38\x0a\x11"), nil)}}},
	{"float4[]", 1021, []binVal{{"{1.5,NaN}", binArr(700, bin32(0x3fc00000), bin32(0x7fc00000))}}},
}

// bindPass binds one value of the unnamed statement "SELECT $1" in the formats given and returns the value Execute sends,
// "<null>" for NULL.
func bindPass(t *testing.T, s *Session, v []byte, pformat, rformat int16) string {
	t.Helper()
	params := [][]byte{v}
	if err := s.Bind(context.Background(), "", "", []int16{pformat}, params, []int16{rformat}); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	rows, tag := rowsAndTag(t, mustExec(t, s, ""))
	if len(rows) != 1 || tag != "SELECT 1" {
		t.Fatalf("rows %q, tag %q", rows, tag)
	}
	return rows[0]
}

// Every type with a binary form goes through "SELECT $1" in the four combinations of parameter and result
// format, and NULL too; the result in text is the text, and in binary is the bytes that PostgreSQL sends.
func TestBinaryRoundTrip(t *testing.T) {
	s := open(t, nil)
	for _, c := range binCases {
		t.Run(c.name, func(t *testing.T) {
			mustParse(t, s, "", "SELECT $1", c.oid)
			for _, v := range c.vals {
				for _, f := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
					in, want := []byte(cmp.Or(textIn[v.text], v.text)), v.text
					if f[0] == 1 {
						in = v.bin
					}
					if f[1] == 1 {
						want = string(v.bin)
					}
					if got := bindPass(t, s, in, f[0], f[1]); got != want {
						t.Errorf("%q with parameter format %d, result format %d: %q, want %q", v.text, f[0], f[1], got, want)
					}
				}
			}
			for _, f := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
				if got := bindPass(t, s, nil, f[0], f[1]); got != "<null>" {
					t.Errorf("NULL with parameter format %d, result format %d: %q", f[0], f[1], got)
				}
			}
		})
	}
	// A text-only type goes through in text.
	mustParse(t, s, "", "SELECT $1", 1033)
	if got := bindPass(t, s, []byte("postgres=r/postgres"), 0, 0); got != "postgres=r/postgres" {
		t.Errorf("aclitem: %q", got)
	}
}

// A binary parameter may not alias the message: pgproto3 reuses its read buffer for the next message.
func TestBinaryParameterIsCopied(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "b", "SELECT $1", 17)
	buf := []byte{1, 2, 3}
	if err := s.Bind(context.Background(), "", "b", []int16{1}, [][]byte{buf}, []int16{1}); err != nil {
		t.Fatal(err)
	}
	buf[0], buf[1], buf[2] = 9, 9, 9
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(rows, []string{"\x01\x02\x03"}) {
		t.Errorf("bytea after the buffer was overwritten: %q", rows)
	}
}

// Columns of a table in binary, a column format per column, DML with RETURNING, and values that Go produces:
// the text of SHOW is the same in both formats.
func TestBinaryResults(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustParse(t, s, "cls", "SELECT relname, relkind, oid FROM pg_class WHERE oid = $1", 26)
	for _, c := range []struct {
		formats []int16
		want    string
	}{
		{[]int16{1}, "pg_class|r|\x00\x00\x04\xeb"},
		{[]int16{0, 1, 0}, "pg_class|r|1259"},
		{[]int16{1, 0, 1}, "pg_class|r|\x00\x00\x04\xeb"},
	} {
		if err := s.Bind(ctx, "", "cls", []int16{1}, [][]byte{bin32(1259)}, c.formats); err != nil {
			t.Fatal(err)
		}
		if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != c.want {
			t.Errorf("formats %v: %q, want %q", c.formats, rows, c.want)
		}
	}

	mustRun(t, s, "CREATE TABLE bin_t (a integer PRIMARY KEY, b text)")
	mustParse(t, s, "ins", "INSERT INTO bin_t VALUES ($1, $2) RETURNING a, b", 23, 25)
	if err := s.Bind(ctx, "", "ins", []int16{1}, [][]byte{bin32(7), []byte("x")}, []int16{1}); err != nil {
		t.Fatal(err)
	}
	if rows, tag := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(rows, []string{"\x00\x00\x00\x07|x"}) || tag != "INSERT 0 1" {
		t.Errorf("INSERT RETURNING: %q, %q", rows, tag)
	}

	for _, sql := range []string{"SHOW application_name", "SHOW ALL"} {
		mustParse(t, s, "", sql)
		var got [2][]string
		for i, f := range []int16{0, 1} {
			if err := s.Bind(ctx, "", "", nil, nil, []int16{f}); err != nil {
				t.Fatal(err)
			}
			c := &capture{}
			if _, err := s.Execute(ctx, "", 0, c); err != nil {
				t.Fatalf("%s in format %d: %v", sql, f, err)
			}
			for _, r := range c.sets[0].rows {
				got[i] = append(got[i], strings.Join(r, "|"))
			}
		}
		if len(got[0]) == 0 || !slices.Equal(got[0], got[1]) {
			t.Errorf("%s: text and binary rows differ: %d and %d rows", sql, len(got[0]), len(got[1]))
		}
	}
}

func TestBinaryErrors(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustParse(t, s, "i4", "SELECT $1", 23)
	mustParse(t, s, "i8", "SELECT $1", 20)
	mustParse(t, s, "b", "SELECT $1", 16)
	mustParse(t, s, "tx", "SELECT $1", 25)
	mustParse(t, s, "two", "SELECT $1, $2", 25, 23)
	mustParse(t, s, "arr", "SELECT $1", 1007)
	mustParse(t, s, "acl", "SELECT $1", 1033)
	base := s.retain.used
	bind := func(portal, stmt string, pformats []int16, params ...[]byte) error {
		return s.Bind(ctx, portal, stmt, pformats, params, nil)
	}
	one := []int16{1}
	for _, c := range []struct {
		name      string
		err       func() error
		code, msg string
		where     string
	}{
		{"int4 of three bytes", func() error { return bind("", "i4", one, []byte{0, 0, 1}) }, "08P01", "insufficient data left in message", "unnamed portal parameter $1"},
		{"int4 of five bytes", func() error { return bind("", "i4", one, []byte{0, 0, 0, 1, 2}) }, "22P03", "incorrect binary data format in bind parameter 1", "unnamed portal parameter $1"},
		{"second parameter has leftover bytes", func() error { return bind("", "two", []int16{0, 1}, []byte("a"), []byte{0, 0, 0, 1, 2}) }, "22P03", "incorrect binary data format in bind parameter 2", "unnamed portal parameter $2"},
		{"bool of two bytes", func() error { return bind("", "b", one, []byte{1, 1}) }, "22P03", "incorrect binary data format in bind parameter 1", "unnamed portal parameter $1"},
		{"empty int8", func() error { return bind("", "i8", one, []byte{}) }, "08P01", "insufficient data left in message", "unnamed portal parameter $1"},
		{"invalid UTF-8", func() error { return bind("", "tx", one, []byte("a\xffb")) }, "22021", `invalid byte sequence for encoding "UTF8": 0xff`, "unnamed portal parameter $1"},
		{"array of the wrong element type", func() error { return bind("", "arr", one, binArr(25, []byte("a"))) }, "42804", "binary data has array element type 25 (text) instead of expected 23 (integer)", "unnamed portal parameter $1"},
		{"array with a short element", func() error { return bind("", "arr", one, binArr(23, bin16(1))) }, "08P01", "insufficient data left in message", "unnamed portal parameter $1"},
		{"named portal", func() error { return bind("pp", "i4", one, []byte{1}) }, "08P01", "insufficient data left in message", `portal "pp" parameter $1`},
		{"aclitem parameter", func() error { return bind("", "acl", one, []byte("postgres=r/postgres")) }, "42883", "no binary input function available for type aclitem", "unnamed portal parameter $1"},
		{"NULL aclitem parameter", func() error { return bind("", "acl", one, nil) }, "42883", "no binary input function available for type aclitem", "unnamed portal parameter $1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := wantErr(t, c.err(), c.code, c.msg)
			if pe.Where != c.where {
				t.Errorf("CONTEXT %q, want %q", pe.Where, c.where)
			}
			if s.TxStatus() != 'I' || s.retain.used != base || len(s.portals) != 0 || s.unnamedPortal != nil {
				t.Errorf("status %c, budget %d, %d portals after the failed Bind", s.TxStatus(), s.retain.used, len(s.portals))
			}
		})
	}

	// An aclitem has no send function: the first row fails when Execute sends it, a result without rows does not.
	if err := s.Bind(ctx, "", "acl", nil, values("postgres=r/postgres"), []int16{1}); err != nil {
		t.Fatal(err)
	}
	pe := wantErr(t, func() error { _, err := execPortal(s, ""); return err }(), "42883", "no binary output function available for type aclitem")
	if pe.Where != "" {
		t.Errorf("CONTEXT %q, want none", pe.Where)
	}
	// The first bad column in column order decides, whatever the kind of the error.
	for _, c := range []struct {
		sql       string
		formats   []int16
		code, msg string
	}{
		{"SELECT 1, $1", []int16{2, 1}, "22023", "unsupported format code: 2"},
		{"SELECT $1, 1", []int16{1, 2}, "42883", "no binary output function available for type aclitem"},
	} {
		mustParse(t, s, "", c.sql, 1033)
		if err := s.Bind(ctx, "", "", nil, values("postgres=r/postgres"), c.formats); err != nil {
			t.Fatal(err)
		}
		wantErr(t, func() error { _, err := execPortal(s, ""); return err }(), c.code, c.msg)
	}
	mustParse(t, s, "none", "SELECT $1 WHERE false", 1033)
	if err := s.Bind(ctx, "", "none", nil, values("postgres=r/postgres"), []int16{1}); err != nil {
		t.Fatal(err)
	}
	if rows, tag := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 0 || tag != "SELECT 0" {
		t.Errorf("no rows of an aclitem in binary: %q, %q", rows, tag)
	}
}
