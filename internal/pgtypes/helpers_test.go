package pgtypes

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// testTypes names the types the recorded files talk about, except _int4, which has no recorded
// vectors yet. The recorder (record_test.go) uses the same table.
var testTypes = []struct {
	name string
	oid  uint32
}{
	{"bool", pgoid.BOOLOID}, {"int2", pgoid.INT2OID}, {"int4", pgoid.INT4OID}, {"int8", pgoid.INT8OID},
	{"oid", pgoid.OIDOID}, {"xid", pgoid.XIDOID}, {"cid", pgoid.CIDOID},
	{"regproc", pgoid.REGPROCOID}, {"regprocedure", pgoid.REGPROCEDUREOID},
	{"regoper", pgoid.REGOPEROID}, {"regoperator", pgoid.REGOPERATOROID},
	{"regclass", pgoid.REGCLASSOID}, {"regtype", pgoid.REGTYPEOID},
	{"regnamespace", pgoid.REGNAMESPACEOID}, {"regrole", pgoid.REGROLEOID},
	{"regcollation", pgoid.REGCOLLATIONOID}, {"regconfig", pgoid.REGCONFIGOID},
	{"regdictionary", pgoid.REGDICTIONARYOID},
	{"float4", pgoid.FLOAT4OID}, {"float8", pgoid.FLOAT8OID}, {"numeric", pgoid.NUMERICOID},
	{"date", pgoid.DATEOID}, {"timestamp", pgoid.TIMESTAMPOID}, {"timestamptz", pgoid.TIMESTAMPTZOID}, {"interval", pgoid.INTERVALOID},
	{"time", pgoid.TIMEOID}, {"timetz", pgoid.TIMETZOID},
	{"text", pgoid.TEXTOID}, {"varchar", pgoid.VARCHAROID}, {"bpchar", pgoid.BPCHAROID},
	{"name", pgoid.NAMEOID}, {"char", pgoid.CHAROID}, {"bytea", pgoid.BYTEAOID}, {"uuid", pgoid.UUIDOID},
	{"oidvector", pgoid.OIDVECTOROID}, {"int2vector", pgoid.INT2VECTOROID},
	{"_text", pgoid.TEXTARRAYOID}, {"_name", pgoid.NAMEARRAYOID}, {"_oid", pgoid.OIDARRAYOID},
	{"_char", pgoid.CHARARRAYOID}, {"_int2", pgoid.INT2ARRAYOID}, {"_int4", pgoid.INT4ARRAYOID}, {"_float4", pgoid.FLOAT4ARRAYOID},
}

func oidOf(t testing.TB, name string) uint32 {
	t.Helper()
	for _, tt := range testTypes {
		if tt.name == name {
			return tt.oid
		}
	}
	t.Fatalf("unknown test type %q", name)
	return 0
}

// hasTestType reports whether name is in testTypes. The recorded files carry rows of the types
// whose codec does not exist yet (date and time types, recorded ahead of their codecs); the
// readers skip those.
func hasTestType(name string) bool {
	for _, tt := range testTypes {
		if tt.name == name {
			return true
		}
	}
	return false
}

func typeOf(t testing.TB, name string) Type {
	t.Helper()
	oid := oidOf(t, name)
	ty, ok := Lookup(oid)
	if !ok {
		t.Fatalf("type %s (OID %d) is not registered", name, oid)
	}
	return ty
}

// sameDatum compares stored values; floats by bits, so that -0 and 0 differ.
func sameDatum(a, b Datum) bool {
	fa, oka := a.(float64)
	fb, okb := b.(float64)
	if oka && okb {
		return math.Float64bits(fa) == math.Float64bits(fb)
	}
	return reflect.DeepEqual(a, b)
}

// errString renders an error as "code: message", or "" for nil.
func errString(err error) string {
	if err == nil {
		return ""
	}
	if pe, ok := err.(*pgerr.Error); ok {
		return pe.Code + ": " + pe.Message
	}
	return "non-pgerr " + fmt.Sprintf("%T", err) + ": " + err.Error()
}

// tsv reads a recorded file under testdata: lines starting with # are provenance. Fields are
// separated by tabs; unquote turns a strconv.Quote'd field back.
func tsv(t testing.TB, file string) [][]string {
	t.Helper()
	f, err := os.Open("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows [][]string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rows = append(rows, strings.Split(line, "\t"))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("testdata/%s has no records", file)
	}
	return rows
}

func unquote(t testing.TB, s string) string {
	t.Helper()
	u, err := strconv.Unquote(s)
	if err != nil {
		t.Fatalf("bad quoted field %s: %v", s, err)
	}
	return u
}

func atoi(t testing.TB, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}
