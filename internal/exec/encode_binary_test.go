package exec

import (
	"bufio"
	"context"
	"database/sql/driver"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// recordedTypes are the types that testdata/io.tsv of package pgtypes names.
var recordedTypes = map[string]uint32{
	"bool": pgoid.BOOLOID, "int2": pgoid.INT2OID, "int4": pgoid.INT4OID, "int8": pgoid.INT8OID,
	"oid": pgoid.OIDOID, "xid": pgoid.XIDOID, "cid": pgoid.CIDOID,
	"regproc": pgoid.REGPROCOID, "regprocedure": pgoid.REGPROCEDUREOID, "regoper": pgoid.REGOPEROID,
	"regoperator": pgoid.REGOPERATOROID, "regclass": pgoid.REGCLASSOID, "regtype": pgoid.REGTYPEOID,
	"regnamespace": pgoid.REGNAMESPACEOID, "regrole": pgoid.REGROLEOID, "regcollation": pgoid.REGCOLLATIONOID,
	"regconfig": pgoid.REGCONFIGOID, "regdictionary": pgoid.REGDICTIONARYOID,
	"float4": pgoid.FLOAT4OID, "float8": pgoid.FLOAT8OID, "numeric": pgoid.NUMERICOID,
	"date": pgoid.DATEOID, "timestamp": pgoid.TIMESTAMPOID, "timestamptz": pgoid.TIMESTAMPTZOID, "text": pgoid.TEXTOID, "varchar": pgoid.VARCHAROID,
	"bpchar": pgoid.BPCHAROID, "name": pgoid.NAMEOID, "char": pgoid.CHAROID, "bytea": pgoid.BYTEAOID,
	"oidvector": pgoid.OIDVECTOROID, "int2vector": pgoid.INT2VECTOROID, "_text": pgoid.TEXTARRAYOID,
	"_name": pgoid.NAMEARRAYOID, "_oid": pgoid.OIDARRAYOID, "_char": pgoid.CHARARRAYOID,
	"_int2": pgoid.INT2ARRAYOID, "_float4": pgoid.FLOAT4ARRAYOID,
}

// noNamer fails the test when the encoder asks it for a name: a reg* value in binary is its number.
type noNamer struct{ t *testing.T }

func (n noNamer) RegName(_ context.Context, regType, oid uint32) (string, bool, error) {
	n.t.Errorf("binary reg* value asked for the name of %d of type %d", oid, regType)
	return "", false, nil
}

// TestEncodeBinary sends every value of the recorded file testdata/io.tsv of package pgtypes through the
// encoder in binary format and compares the bytes with what PostgreSQL 18.7 sent.
func TestEncodeBinary(t *testing.T) {
	f, err := os.Open("../pgtypes/testdata/io.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	unq := func(s string) string {
		u, err := strconv.Unquote(s)
		if err != nil {
			t.Fatalf("bad quoted field %s: %v", s, err)
		}
		return u
	}
	// pqlite stores NaN as the TEXT 'NaN' (spike S4), so its binary form is the canonical 7ff8... / 7fc00000: the
	// sign and payload of the recorded NaN (PostgreSQL prints '-nan' for some) are lost; documented in Part K.
	nan := map[string]string{"float8": "7ff8000000000000", "float4": "7fc00000"}
	var encoders = map[string]*encoder{}
	checked, failed := 0, 0
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		row := strings.Split(line, "\t")
		name, in, want := row[0], unq(row[4]), row[7]
		if row[5] != "ok" || want == "-" {
			continue
		}
		typmod, _ := strconv.Atoi(row[1])
		efd, _ := strconv.Atoi(row[2])
		env := &pgtypes.Env{ExtraFloatDigits: efd, ByteaOutput: row[3]}
		oid := recordedTypes[name]
		ty, ok := pgtypes.Lookup(oid)
		if !ok {
			t.Fatalf("type %s is not registered", name)
		}
		d, err := ty.In(in, int32(typmod), env)
		if _, isName := err.(*pgtypes.NameLookup); isName {
			continue // a name that needs the catalog
		}
		if err != nil {
			t.Fatalf("%s In(%q): %v", name, in, err)
		}
		if w, ok := nan[name]; ok && unq(row[6]) == "NaN" {
			want = w
		}
		e := encoders[name]
		if e == nil {
			e, err = newEncoder(context.Background(), []rewrite.Column{col(oid)}, env, noNamer{t}, []int16{1})
			if err != nil {
				t.Fatal(err)
			}
			encoders[name] = e
		}
		e.env = env
		out, err := e.row([]driver.Value{d})
		checked++
		if err != nil || out[0] == nil || hex.EncodeToString(out[0]) != want {
			failed++
			if failed <= 20 {
				t.Errorf("%s %q: binary %x, %v; want %s", name, in, out[0], err, want)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if failed > 0 {
		t.Errorf("%d of %d values differ", failed, checked)
	}
	if checked < 1000 {
		t.Errorf("only %d values checked", checked)
	}
}

// The types that io.tsv has no record of; the bytes are what PostgreSQL's send functions write
// (unknownsend and pg_node_treesend are textsend, voidsend writes nothing, array_send as in the recordings of
// the other arrays).
func TestEncodeBinaryOtherTypes(t *testing.T) {
	for _, c := range []struct {
		oid  uint32
		in   driver.Value
		want string
	}{
		{pgoid.UNKNOWNOID, "abc", "616263"},
		{pgoid.PG_NODE_TREEOID, "{VAR}", "7b5641527d"},
		{pgoid.VOIDOID, "", ""},
		{pgoid.INT4ARRAYOID, mustIn(t, pgoid.INT4ARRAYOID, "{1,NULL}"), "000000010000000100000017000000020000000100000004" + "00000001" + "ffffffff"},
	} {
		out := encodeFormats(t, nil, []rewrite.Column{col(c.oid)}, []int16{1}, c.in)
		if out[0] == nil || hex.EncodeToString(out[0]) != c.want {
			t.Errorf("type %d: binary %x, want %s", c.oid, out[0], c.want)
		}
	}
}

func mustIn(t *testing.T, oid uint32, text string) driver.Value {
	t.Helper()
	ty, _ := pgtypes.Lookup(oid)
	d, err := ty.In(text, -1, pgtypes.DefaultEnv())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// encodeFormats runs one row through a new encoder with the given formats.
func encodeFormats(t *testing.T, names Namer, cols []rewrite.Column, formats []int16, row ...driver.Value) [][]byte {
	t.Helper()
	e, err := newEncoder(context.Background(), cols, pgtypes.DefaultEnv(), names, formats)
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.row(row)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// One format code applies to every column, or there is one per column; NULL is NULL in both, and an empty
// value is not NULL in binary.
func TestEncodeBinaryFormats(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.INT4OID), col(pgoid.TEXTOID), col(pgoid.INT4OID), col(pgoid.TEXTOID)}
	row := []driver.Value{int64(7), "", nil, "é"}
	show := func(out [][]byte) []string {
		s := make([]string, len(out))
		for i, v := range out {
			s[i] = "<NULL>"
			if v != nil {
				s[i] = hex.EncodeToString(v) + "."
			}
		}
		return s
	}
	for _, c := range []struct {
		formats []int16
		want    string
	}{
		{nil, "37. . <NULL> c3a9."},
		{[]int16{0}, "37. . <NULL> c3a9."},
		{[]int16{1}, "00000007. . <NULL> c3a9."},
		{[]int16{0, 1, 1, 0}, "37. . <NULL> c3a9."},
		{[]int16{1, 0, 1, 1}, "00000007. . <NULL> c3a9."},
	} {
		if got := strings.Join(show(encodeFormats(t, nil, cols, c.formats, row...)), " "); got != c.want {
			t.Errorf("formats %v: %s, want %s", c.formats, got, c.want)
		}
	}
	// A reg* column in binary is the number even when a Namer knows the name.
	n := &fakeNamer{names: map[[2]uint32]string{{pgoid.REGCLASSOID, 1259}: "pg_class"}}
	out := encodeFormats(t, n, []rewrite.Column{col(pgoid.REGCLASSOID), col(pgoid.REGCLASSOID)}, []int16{1, 0}, int64(1259), int64(1259))
	if hex.EncodeToString(out[0]) != "000004eb" || string(out[1]) != "pg_class" {
		t.Errorf("reg* in binary and text: %x, %q", out[0], out[1])
	}
	if len(n.asked) != 1 {
		t.Errorf("the Namer was asked %d times, want 1 (the text column)", len(n.asked))
	}
}

// A type without a binary output function fails at the first row, as printtup does when it prepares its
// attribute info (printtup.c:250): a result without rows has no error, and a text column is fine.
func TestEncodeBinaryNoSend(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.ACLITEMOID)}
	e, err := newEncoder(context.Background(), cols, nil, nil, []int16{1})
	if err != nil {
		t.Fatalf("newEncoder: %v", err)
	}
	_, err = e.row([]driver.Value{"postgres=r/postgres"})
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.UndefinedFunction || pe.Message != "no binary output function available for type aclitem" {
		t.Errorf("aclitem in binary: %v", err)
	}
	if out := encodeFormats(t, nil, cols, []int16{0}, "postgres=r/postgres"); string(out[0]) != "postgres=r/postgres" {
		t.Errorf("aclitem in text: %q", out[0])
	}
}

// printtup_prepare_info visits the columns in order and the first bad one decides: a code that is neither 0 nor 1
// is 22023, code 1 on a type without a send function is 42883 (printtup.c:268).
func TestEncodeFormatErrorOrder(t *testing.T) {
	cols := []rewrite.Column{col(pgoid.INT4OID), col(pgoid.ACLITEMOID)}
	for _, c := range []struct {
		cols      []rewrite.Column
		formats   []int16
		code, msg string
	}{
		{cols, []int16{2, 1}, pgerr.InvalidParameterValue, "unsupported format code: 2"},
		{cols, []int16{1, 2}, pgerr.InvalidParameterValue, "unsupported format code: 2"},
		{[]rewrite.Column{cols[1], cols[0]}, []int16{1, 2}, pgerr.UndefinedFunction, "no binary output function available for type aclitem"},
		{[]rewrite.Column{cols[1], cols[0]}, []int16{2, 1}, pgerr.InvalidParameterValue, "unsupported format code: 2"},
	} {
		e, err := newEncoder(context.Background(), c.cols, nil, nil, c.formats)
		if err != nil {
			t.Fatal(err)
		}
		row := []driver.Value{int64(1), "postgres=r/postgres"}
		if c.cols[0].Type == pgoid.ACLITEMOID {
			row[0], row[1] = row[1], row[0]
		}
		_, err = e.row(row)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("formats %v: %v, want %s %q", c.formats, err, c.code, c.msg)
		}
	}
}
