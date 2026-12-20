//go:build pgrecord

package pgtypes

// The recorder writes testdata/{io,recv,order}.tsv from the reference PostgreSQL 18.7 server:
//
//	go test -tags pgrecord -run '^TestRecord$' -count=1 ./internal/pgtypes
//
// The date and time corpus is another run, TestRecordDT (dtrecord_test.go); the anchors keep the
// two apart. The recv and order cases of the date and time types are in this file.
//
// It talks to 127.0.0.1:55432 (PQLITE_REFPG_PORT overrides the port) as user postgres and never
// starts or stops the server. Text input and output, and the send function, come from a Bind
// with the type's OID as the parameter type and "SELECT $1": the parameter goes through the
// type's input (or receive) function, the result through its output (or send) function. A typmod
// goes through COPY, whose input and receive functions get the column's typmod.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type recorder struct {
	t    *testing.T
	ctx  context.Context
	conn *pgconn.PgConn
	hdr  string
}

func TestRecord(t *testing.T) {
	ctx := context.Background()
	port := os.Getenv("PQLITE_REFPG_PORT")
	if port == "" {
		port = "55432"
	}
	conn, err := pgconn.Connect(ctx, "host=127.0.0.1 port="+port+" user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	r := &recorder{t: t, ctx: ctx, conn: conn}
	ver := string(r.scalar("SELECT version()"))
	if !strings.HasPrefix(ver, "PostgreSQL 18.7 ") {
		t.Fatalf("server is %q, want PostgreSQL 18.7", ver)
	}
	r.hdr = fmt.Sprintf("# Recorded from %s\n# by `go test -tags pgrecord -run '^TestRecord$' ./internal/pgtypes` (record_test.go) on %s. Do not edit.\n",
		ver, time.Now().UTC().Format("2006-01-02"))
	// the date and time types read and print by these settings
	r.exec("SET datestyle = 'ISO, MDY'; SET intervalstyle = 'postgres'; SET timezone = 'UTC'")
	r.recordIO()
	r.recordRecv()
	r.recordOrder()
}

func (r *recorder) scalar(sql string) []byte {
	res := r.conn.ExecParams(r.ctx, sql, nil, nil, nil, nil).Read()
	if res.Err != nil {
		r.t.Fatal(res.Err)
	}
	return res.Rows[0][0]
}

func (r *recorder) exec(sql string) {
	if _, err := r.conn.Exec(r.ctx, sql).ReadAll(); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func q(s string) string { return strconv.Quote(s) }

// result is a recorded outcome: the text and the send bytes, or an error.
type result struct {
	text      string
	send      []byte
	hasSend   bool
	code, msg string
}

func (x result) fields() string {
	if x.code != "" {
		return "err\t" + x.code + "\t" + q(x.msg)
	}
	h := "-"
	if x.hasSend {
		h = hex.EncodeToString(x.send)
	}
	return "ok\t" + q(x.text) + "\t" + h
}

// bind runs SELECT $1 with one parameter of the given type, in the given format.
func (r *recorder) bind(oid uint32, paramFormat int16, val []byte) result {
	var x result
	for i, rf := range []int16{0, 1} {
		res := r.conn.ExecParams(r.ctx, "SELECT $1", [][]byte{val}, []uint32{oid}, []int16{paramFormat}, []int16{rf}).Read()
		if res.Err != nil {
			pe, ok := res.Err.(*pgconn.PgError)
			if !ok {
				r.t.Fatal(res.Err)
			}
			if i == 1 && x.code == "" {
				// no binary output function (aclitem): keep the text result
				return x
			}
			return result{code: pe.Code, msg: pe.Message}
		}
		if i == 0 {
			x.text = string(res.Rows[0][0])
		} else {
			x.send = append([]byte(nil), res.Rows[0][0]...)
			x.hasSend = true
		}
	}
	return x
}

// recOID is oidOf, and the OIDs of the date and time types, which have no codec yet.
func recOID(t testing.TB, name string) uint32 {
	if oid, ok := dtOIDs[name]; ok {
		return oid
	}
	return oidOf(t, name)
}

func copyText(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`).Replace(s)
}

func typmodSQL(name string, typmod int32) string {
	if s, ok := dtTypmodSQL(name, typmod); ok {
		return s
	}
	if name == "numeric" {
		tm := typmod - 4
		scale := tm & 0x7ff
		if scale >= 1024 {
			scale -= 2048
		}
		return fmt.Sprintf("numeric(%d,%d)", tm>>16&0xffff, scale)
	}
	return fmt.Sprintf("%s(%d)", name, typmod-4)
}

// numTypmod is the typmod of numeric(p, s): ((p << 16) | (s & 0x7ff)) + VARHDRSZ.
func numTypmod(p, s int32) int32 { return (p<<16 | s&0x7ff) + 4 }

// viaCopy loads one value into a column of type col with COPY and reads it back.
func (r *recorder) viaCopy(col string, data []byte, binaryFormat bool) result {
	r.exec("DROP TABLE IF EXISTS pg_temp.rt; CREATE TEMP TABLE rt(v " + col + ")")
	opts := ""
	if binaryFormat {
		opts = " (FORMAT binary)"
	}
	if _, err := r.conn.CopyFrom(r.ctx, bytes.NewReader(data), "COPY rt(v) FROM STDIN"+opts); err != nil {
		pe, ok := err.(*pgconn.PgError)
		if !ok {
			r.t.Fatal(err)
		}
		return result{code: pe.Code, msg: pe.Message}
	}
	var x result
	for i, rf := range []int16{0, 1} {
		res := r.conn.ExecParams(r.ctx, "SELECT v FROM rt", nil, nil, nil, []int16{rf}).Read()
		if res.Err != nil {
			r.t.Fatal(res.Err)
		}
		if i == 0 {
			x.text = string(res.Rows[0][0])
		} else {
			x.send = append([]byte(nil), res.Rows[0][0]...)
			x.hasSend = true
		}
	}
	return x
}

func copyBinary(val []byte) []byte {
	var b bytes.Buffer
	b.WriteString("PGCOPY\n\xff\r\n\x00")
	binary.Write(&b, binary.BigEndian, int32(0))
	binary.Write(&b, binary.BigEndian, int32(0))
	binary.Write(&b, binary.BigEndian, int16(1))
	binary.Write(&b, binary.BigEndian, int32(len(val)))
	b.Write(val)
	binary.Write(&b, binary.BigEndian, int16(-1))
	return b.Bytes()
}

// ---- text input and output

type ioCase struct {
	typ    string
	typmod int32
	in     []string
}

var floatEFD = []int{1, 0, -1, -5, -15, 3}

func (r *recorder) recordIO() {
	var out strings.Builder
	out.WriteString(r.hdr)
	out.WriteString("# name typmod extra_float_digits bytea_output input ok output sendhex | err sqlstate message\n")
	for _, c := range ioCases() {
		efds := []int{1}
		bos := []string{"hex"}
		switch c.typ {
		case "float4", "float8":
			efds = floatEFD
		case "bytea":
			bos = []string{"hex", "escape"}
		}
		for _, efd := range efds {
			for _, bo := range bos {
				r.exec(fmt.Sprintf("SET extra_float_digits = %d; SET bytea_output = '%s'", efd, bo))
				for _, in := range c.in {
					var x result
					if c.typmod >= 0 {
						x = r.viaCopy(typmodSQL(c.typ, c.typmod), []byte(copyText(in)+"\n"), false)
					} else {
						x = r.bind(oidOf(r.t, c.typ), 0, []byte(in))
					}
					fmt.Fprintf(&out, "%s\t%d\t%d\t%s\t%s\t%s\n", c.typ, c.typmod, efd, bo, q(in), x.fields())
				}
			}
		}
	}
	r.exec("RESET extra_float_digits; RESET bytea_output")
	r.write("io.tsv", out.String())
}

func (r *recorder) write(name, s string) {
	if err := os.WriteFile("testdata/"+name, []byte(s), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func ints(prefix string, bits int) []string {
	v := []string{"0", "1", "-1", "+5", "  7  ", "\v5\f", "\t-5\n", "1_000", "1__0", "_1", "1_", "-_1",
		"0x10", "0X1f", "0x_1", "0x1_f", "0x", "-0x10", "0o17", "0O7", "0o8", "0b101", "0B11", "0b2", "0b1_0",
		"abc", "", " ", "-", "+", "--1", "12abc", "1 2", "1.5", "1e2", "٣", "0x1.8", "00012", "-00012"}
	switch bits {
	case 16:
		v = append(v, "32767", "-32768", "32768", "-32769", "0x7FFF", "0x8000", "-0x8000", "-0x8001", "0o77777", "0o100000",
			"0b111111111111111", "0b1000000000000000", "99999", "99999x", "65535", "1_2_3")
	case 32:
		v = append(v, "2147483647", "-2147483648", "2147483648", "-2147483649", "0x7FFFFFFF", "0x80000000", "-0x80000000",
			"0x100000000", "4294967295", "99999999999", "99999999999x", "2_147_483_647")
	case 64:
		v = append(v, "9223372036854775807", "-9223372036854775808", "9223372036854775808", "-9223372036854775809",
			"0x7FFFFFFFFFFFFFFF", "0x8000000000000000", "-0x8000000000000000", "18446744073709551615",
			"99999999999999999999", "99999999999999999999x", "9_223_372_036_854_775_807")
	}
	return v
}

func ioCases() []ioCase {
	oidIn := []string{"0", "1", "4294967295", "4294967296", "-1", "-2", "-2147483648", "-2147483649", "-4294967295",
		"0x10", "0X1F", "010", "08", "  12  ", "+7", "abc", "", " ", "1x", "1 2", "0x", "-", "18446744073709551615",
		"18446744073709551616", "99999999999999999999999", "99999999999999999999999x", "1_0", "1.5"}
	regIn := []string{"-", "0", "4000000000", "99999", "4294967295", "4294967296", "99999999999", "99999999999999999999999",
		" 99999", "99999 "}
	cases := []ioCase{
		{"bool", -1, []string{"t", "f", "true", "false", "TRUE", "False", "y", "Y", "yes", "YES", "n", "no", "NO", "on", "ON", "off", "OFF",
			"of", "o", "1", "0", "  t  ", "\tTRUE\n", "\v1", "tr", "tru", "truee", "trueX", "", " ", "2", "-1", "00", "11", "yess", "nope",
			"oN", "ofF", "offf", "t f", "f.", "01", "tRuE", "fa", "fals"}},
		{"int2", -1, ints("", 16)}, {"int4", -1, ints("", 32)}, {"int8", -1, ints("", 64)},
		{"oid", -1, oidIn}, {"xid", -1, oidIn}, {"cid", -1, oidIn},
	}
	for _, n := range []string{"regproc", "regprocedure", "regoper", "regoperator", "regclass", "regtype", "regnamespace",
		"regrole", "regcollation", "regconfig", "regdictionary"} {
		cases = append(cases, ioCase{n, -1, regIn})
	}
	cases = append(cases,
		ioCase{"float8", -1, append(float8Inputs(), randomFloats[0]...)}, ioCase{"float4", -1, append(float4Inputs(), randomFloats[1]...)},
		ioCase{"text", -1, textInputs()},
		ioCase{"varchar", -1, textInputs()},
		ioCase{"varchar", 9, []string{"", "abc", "abcde", "abcdef", "abcde   ", "abcdef ", "abcd  x", "日本語日本", "日本語日本語", "日本語日本  ", "é", "  ", "a\\b", "a\tb"}},
		ioCase{"varchar", 5, []string{"a", "ab", "abc"}},
		ioCase{"bpchar", -1, []string{"", "a", "a ", " a", "  ", "abc   ", "日本"}},
		ioCase{"bpchar", 7, []string{"", "a", "ab", "abc", "abcd", "ab  ", "abc   ", "abcd  ", "ab c", "日", "日本語", "日本語日", "日本語  ", "é"}},
		ioCase{"bpchar", 5, []string{"", "a", "ab"}},
		ioCase{"name", -1, nameInputs()},
		ioCase{"numeric", -1, numericInputs()},
		ioCase{"numeric", numTypmod(10, 2), []string{"0", "1", "1.5", "1.55", "1.545", "1.555", "-1.555", "99999999.99", "99999999.995", "100000000",
			"-99999999.99", "-100000000", "0.001", "0.005", "0.004", "NaN", "Infinity", "-Infinity", "123456789012", "1e3", "0.00", "  7  ", "abc", ""}},
		ioCase{"numeric", numTypmod(5, 0), []string{"0", "1.4", "1.5", "-1.5", "2.5", "99999", "99999.4", "99999.5", "100000", "NaN", "Infinity"}},
		ioCase{"numeric", numTypmod(3, -2), []string{"0", "49", "50", "149", "150", "1234", "99949", "99950", "99999", "100000", "-50", "-49", "1e2", "12.5", "NaN", "Infinity"}},
		ioCase{"numeric", numTypmod(2, 5), []string{"0", "0.00001", "0.000005", "0.0000049", "0.00099999", "0.000999995", "0.001", "0.0099", "0.01", "0.1", "-0.00099", "1", "NaN", "Infinity"}},
		ioCase{"numeric", numTypmod(1000, 1000), []string{"0", "1", "0.5", "1e-1000", "1e-1001", "5e-1001", "4e-1001", "0.1", "NaN", "Infinity", "-1e-1000"}},
		ioCase{"char", -1, []string{"a", "abc", "", "A", " ", "\\101", "\\377", "\\200", "\\000", "\\0", "\\400", "\\777", "\\18", "\\1", "\\", "\\\\",
			"\\101x", "é", "日", "~", "\\176", "\\128", "\\1011"}},
		ioCase{"bytea", -1, byteaInputs()},
		ioCase{"oidvector", -1, []string{"", "1 2 3", "  1   2  ", "1,2", "12abc", "abc", "-1", "4294967296", "0x10 010", "1 2 x", " ", "7", "0", "-2147483648", "1\t2", "1\n2", "4294967295 0"}},
		ioCase{"int2vector", -1, []string{"", "1 2 3", "  1   2  ", "-1 32767 -32768", "32768", "-32769", "1,2", "1 2x", "1\t2", "abc", "1.5", "+3", "0x10", " ", "99999999999999999999", "1 2 ", "-", "1-"}},
	)
	arr := func(name string, in ...string) ioCase { return ioCase{name, -1, append(commonArrays(), in...)} }
	cases = append(cases,
		arr("_text", `{a,b,c}`, `{"a b","","NULL",NULL,null,"x,y","q\"z","{","}","\\"}`, `{ a b , c }`, `{a\,b}`, `{\NULL}`, `{"\\"}`, `{é,日本}`, `{"a\tb"}`, `{a	b}`, `{A,"B"}`, `{ "x" , y }`, "{\"line\nbreak\"}", `{"a""b"}`),
		arr("_name", `{a,b}`, `{aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}`, `{"a b"}`, `{éééééééééééééééééééééééééééééééééééééééééééééééééééééééééééééééééééé}`),
		arr("_oid", `{1,2,3}`, `{1,NULL}`, `{-1}`, `{4294967296}`, `{a}`, `{0x10,010}`, `{ 7 , 8 }`, `{""}`, `{"1"}`, `{1 2}`),
		arr("_char", `{a,b}`, `{"\\101"}`, `{"\\377"}`, `{é}`, `{""}`, `{abc}`, `{" "}`, `{NULL}`, `{"\\000"}`),
		arr("_int2", `{1,2,NULL}`, `{32768}`, `{-32768,32767}`, `{1.5}`, `{" 5 "}`, `{0x10}`, `{1_0}`, `{abc}`, `{""}`),
		arr("_float4", `{1.5,NaN,-Infinity,NULL}`, `{1e39}`, `{0.1,0.2}`, `{1e-46}`, `{-0}`, `{inf}`, `{x}`, `{""}`, `{3.4028235e38}`, `{1e10}`),
	)
	return cases
}

func commonArrays() []string {
	return []string{"{}", "{ }", " {} ", "{{}}", "{{},{}}", "[0:2]={1,2,3}", "[1:1]={1}", "[2:1]={1}", "[1:3]={1}", "[0]={1}", "[-1:1]={1,2,3}",
		"[x]={1}", "[1:]={1}", "[1:x]={1}", "[1", "[1]", "[1]{1}", "[1] = {1}", "[ 1:2 ]={1,2}", "[1:2] [3:4]={{1,2},{3,4}}",
		"[2147483648]={1}", "[1:2147483647]={1}", "[-2147483648:-2147483647]={1,2}", "[2147483647:2147483647]={1}",
		"{1,2", "{1,2}x", "{1,2} x", "{1,2}}", "{{1,2},{3,4}}", "{{1,2},{3}}", "{{1},{2,3}}", "{{1,2},3}", "{1,{2,3}}", "{1,2,}", "{,1}", "{1,,2}", "{1 2}",
		"{", "}", "{}}", "1", "", " ", "{1}{2}", "{{{1}}}", "{{{1},{2}}}", "{{1,2},{3,4},{5,6}}", "{{{1,2},{3,4}},{{5,6},{7,8}}}",
		"{\"1\"x}", "{x\"1\"}", "{\"1}", "{1\\}", "{NULL}", "{ NULL }", "{NuLL}", "{\"NULL\"}", "{NULL,NULL}", "{{NULL,1},{2,NULL}}",
		"{{1,2},{3,4}", "[1:2]={{1,2},{3,4}}", "[1:2][1:2]={{1,2},{3,4}}", "[1:2][1:3]={{1,2},{3,4}}", "[1:2]={1,2,3}",
	}
}

func float8Inputs() []string {
	v := []string{"0", "-0", "+0", "0.0", "1", "-1", "1.5", "0.1", "0.2", "0.3", "0.30000000000000004", "1e10", "1e14", "1e15", "1e16", "1e17", "1e22", "1e23",
		"1e-4", "1e-5", "0.0001", "0.00001", "0.00012345", "123456789012345", "1234567890123456", "12345678901234567", "123456789012345678", "123456789012345680000",
		"9007199254740991", "9007199254740992", "9007199254740993", "100", "1000000", "100000000000000", "999999999999999", "1e308", "1.7976931348623157e308",
		"1.7976931348623158e308", "1.7976931348623159e308", "1.797693134862316e308", "-1.7976931348623157e308", "1e309", "-1e309", "1e1000", "1e999999999999",
		"1e-400", "-1e-400", "4.9e-324", "4e-324", "5e-324", "2e-324", "2.4703282292062327e-324", "2.4703282292062328e-324", "1e-310", "-1e-310", "2.2250738585072014e-308", "2.2250738585072011e-308",
		"Infinity", "-Infinity", "+Infinity", "inf", "-inf", "+inf", "INF", "Inf", "infinity", "INFINITY", "infinit", "infinityx", "infin", "in", "i",
		"NaN", "nan", "nAn", "NAN", "+nan", "-nan", "nan(abc)", "nan()", "nan(a b)", "nan(", "nanx", "na", "  nan  ",
		"0x10", "0x1.8", "0x1p3", "0x1P-2", "0X.8", "0x.8p1", "0x", "0xg", "0x1p", "-0x1p3", "0x1.fffffffffffffp1023", "0x1p1024",
		"  12  ", "\t12\n", "\v1\f", "1.", ".5", "-.5", "5.", ".", "-.", "+.5e1", "1E5", "1e+05", "1e-05", "1e", "1e+", "1e-", "e5", "1e5.5", "1 e5", "1e 5",
		"", " ", "+", "-", "--1", "1.5x", "1,5", "1 2", "1_0", "1.5.5", "abc", "٣", "1e0", "00001", "0.000000000000000000000000001", "123.456e-2",
		"4.35", "4.349999999999999", "2.5", "1.0000000000000002", "5e-310", "1.1", "3.14159265358979323846", "100e-2", "123456.789e3"}
	return v
}

func float4Inputs() []string {
	return []string{"0", "-0", "1", "-1", "1.1", "0.1", "0.2", "0.3", "1e6", "1e5", "123456", "1234567", "12345678", "16777216", "16777217", "123456789",
		"1e10", "1e-4", "1e-5", "0.0001", "0.00001234", "0.30000001192092896", "3.4028235e38", "3.4028236e38", "3.4028235677973366e38", "3.4028235677973367e38",
		"3.40282347e38", "1e39", "-1e39", "1e-45", "1.4e-45", "7e-46", "7.006492321624085e-46", "7.006492321624087e-46", "1e-46", "-1e-46", "1.17549435e-38", "1.17549421e-38", "1e-40",
		"Infinity", "-Infinity", "inf", "-inf", "NaN", "nan", "-nan", "nan(x)", "  1.5  ", "1.5x", "", " ", "abc", "1e", "0x10", "0x1p-3", "1,5", "1 2", ".5", "5.", ".",
		"2.5", "8388608.5", "0.99999994", "0.99999997", "100", "1.00000012", "1.00000006", "33554432", "33554434", "123.456", "0.1e1"}
}

func textInputs() []string {
	return []string{"", "a", "abc", "  padded  ", "a b", "héllo wörld", "日本語", "😀", "a\\b", "a\tb", "a\nb", "'quote'", "\"dq\"", "{}", strings.Repeat("x", 100), strings.Repeat("é", 100),
		"NULL", "\\x41", "a ", " a"}
}

func nameInputs() []string {
	return []string{"", "a", "abc", "a b", "héllo", "日本語", strings.Repeat("x", 62), strings.Repeat("x", 63), strings.Repeat("x", 64), strings.Repeat("x", 100),
		strings.Repeat("é", 31), strings.Repeat("é", 32), strings.Repeat("é", 100), strings.Repeat("a", 62) + "é", strings.Repeat("a", 61) + "é", strings.Repeat("a", 62) + "日", strings.Repeat("a", 60) + "日", strings.Repeat("a", 61) + "😀",
		strings.Repeat("a", 60) + "😀", strings.Repeat("a", 59) + "😀", "  spaces  ", "UPPER"}
}

func numericInputs() []string {
	return []string{"0", "-0", "+0", "0.0", "0.00", "1", "-1", "1.5", "1.50", "001.500", "  12  ", "\t12\n", "\v1\f", ".5", "5.", "-.5", "+.5", "-5.", ".", "-.", "+", "-", "", " ",
		"1e3", "1E3", "1e+3", "1e-3", "1.5e3", "1.50e1", "1.5E+2", "0e5", "0.0e-5", "-0e-3", "100e-2", "123.456e-2", "1e", "1e+", "1e-", "e5", "1e5.5", "1 e5", "1e 5",
		"1e1000", "1e131072", "1e999999999", "1e2147483647", "1e2147483648", "1e-2147483648", "1e-16384",
		"NaN", "nan", "NAN", "  NaN  ", "NaNx", "Na", "+NaN", "-NaN", "Infinity", "-Infinity", "+Infinity", "inf", "-inf", "+inf", "INF", "infinity", "INFINITY", "Infinit", "infinityx", "in", "i",
		"0x10", "0X1f", "0x_1", "0x1_f", "0x", "-0x10", "+0x10", "0x1e3", "0xFFFFFFFFFFFFFFFFFFFF", "0x1.8", "0o17", "0O7", "0o8", "0o", "0o_7", "0b101", "0B11", "0b2", "0b", "0b1_0", "0b1111_1111",
		"0x7FFFFFFFFFFFFFFF", "-0x8000000000000000",
		"1_000", "1__0", "_1", "1_", "1_000.000_1", "1_0e1_0", "1._5", "1.5_", "1e_5", "1e5_",
		"12abc", "1 2", "1,5", "abc", "٣", "--1", "+-1", "1.5.5", "1.5x", "00012", "-00012", "0.000000000000000000000000001",
		"123456789012345678901234567890.123456789012345678901234567890", "99999999999999999999", strings.Repeat("9", 50), "1" + strings.Repeat("0", 40),
		"9999.9999", "10000", "10000.0001", "0.0001", "0.00009999", "0.00001", "1e-20", "-1.5e-3", "1.0e0", "12345.6789", "0.5", "-0.5", "100", "1.000", "100.00", "0.10"}
}

func byteaInputs() []string {
	return []string{`\x`, `\x00`, `\xDEADbeef`, `\xdeadBEEF`, `\X41`, `\x41`, `\x 41`, `\x4 1`, `\x41 `, "\\x41\t42\n43\r44", `\xde ad`, `\xde a d`, `\xabc`, `\xzz`, `\x0g`, `\xg0`, `\x4`, `\x é`, `\x4é`,
		`abc`, ``, `a\\b`, `\\`, `\101`, `\377`, `\400`, `\1`, `\12`, `\18`, `\`, `a\`, `\\\\`, `\\x41`, `é`, "日本", `\000`, `\0000`, `\777`, `\a`, `a b`, "a\tb", `'`, `"`, `~`, `\176`, `\177`, `\037`, `\040`,
		`\x7e7f80ff`, `\x5c27`, `\x2020`, `\x0a`, `\x5c`, `\x00ff00`}
}

// ---- binary input

func hx(v ...int) string {
	var b strings.Builder
	for _, x := range v {
		fmt.Fprintf(&b, "%08x", uint32(int32(x)))
	}
	return b.String()
}

type recvCase struct {
	typ    string
	typmod int32
	hex    []string
}

func recvCases() []recvCase {
	rep := func(s string, n int) string { return strings.Repeat(s, n) }
	arrCases := func(oid int, elem1 string) []string {
		// elem1: one valid element as hex of its send bytes
		el := func(h string) string { return hx(len(h)/2) + h }
		return []string{
			hx(0, 0, oid), hx(-1, 0, oid), hx(7, 0, oid), hx(6, 0, oid), hx(0, 2, oid), hx(0, 1, oid), hx(0, -1, oid), hx(0, 0, 23), hx(0, 0, 25), hx(0, 0, 10000), hx(0, 0, 70000),
			hx(1, 0, oid, 1, 1) + el(elem1), hx(1, 1, oid, 1, 1) + el(elem1), hx(1, 0, oid, 1, 1) + hx(-1), hx(1, 1, oid, 1, 1) + hx(-1),
			hx(1, 0, oid, 2, 0) + el(elem1) + hx(-1), hx(1, 1, oid, 2, 0) + el(elem1) + hx(-1),
			hx(1, 0, oid, 1, 1) + el(elem1) + "00", hx(1, 0, oid, 1, 1) + hx(len(elem1)/2+5) + elem1,
			hx(1, 0, oid, 1, 1) + hx(-2), hx(1, 0, oid, 1, 1), hx(1, 0, oid, 1), hx(1, 0, oid), hx(1, 0), hx(1), "",
			hx(1, 0, oid, 1, 1) + hx(len(elem1)/2+1) + elem1 + "00", hx(1, 0, oid, 1, 1) + hx(len(elem1)/2-1) + elem1[:len(elem1)-2],
			hx(1, 0, oid, -1, 1) + el(elem1), hx(1, 0, oid, 2147483647, 1), hx(1, 0, oid, 134217727, 1), hx(1, 0, oid, 134217728, 1), hx(1, 0, oid, 1, 2147483647) + el(elem1),
			hx(1, 0, oid, 1, 2147483646) + el(elem1), hx(1, 0, oid, 0, 1), hx(1, 0, oid, 0, 5), hx(1, 0, oid, 0, 2147483647), hx(2, 0, oid, 1, 1, 1, 1) + el(elem1),
			hx(2, 0, oid, 2, 1, 1, 1) + el(elem1) + el(elem1), hx(2, 0, oid, 0, 1, 3, 1), hx(2, 0, oid, 65536, 1, 65536, 1), hx(2, 0, oid, 2147483647, 1, 2, 1),
			hx(6, 0, oid, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1) + el(elem1), hx(1, 0, oid, 2, 1) + el(elem1) + el(elem1), hx(1, 1, oid, 2, 1) + el(elem1) + el(elem1),
			hx(1, 0, oid, 3, -5) + el(elem1) + el(elem1) + el(elem1), hx(1, 0, oid, 1, 0) + el(elem1),
		}
	}
	vec := func(oid int, elem1 string) []string {
		el := func(h string) string { return hx(len(h)/2) + h }
		return []string{
			hx(1, 0, oid, 0, 0), hx(1, 0, oid, 1, 0) + el(elem1), hx(1, 0, oid, 2, 0) + el(elem1) + el(elem1), hx(1, 0, oid, 1, 1) + el(elem1), hx(1, 1, oid, 1, 0) + hx(-1),
			hx(0, 0, oid), hx(2, 0, oid, 1, 0, 1, 0) + el(elem1), hx(1, 0, 23, 1, 0) + el(elem1), hx(1, 0, 25, 1, 0) + el(elem1), hx(1, 0, 10000, 1, 0) + el(elem1), hx(1, 0, oid, 1, -3) + el(elem1),
			hx(1, 0, oid, 2, 0) + el(elem1), hx(1, 0, oid, 0, 1), hx(1, 0, oid, 0, -1),
		}
	}
	return append([]recvCase{
		{"bool", -1, []string{"01", "00", "02", "ff", "", "0100", "80"}},
		{"int2", -1, []string{"0000", "0001", "ffff", "7fff", "8000", "00", "", "000000", "00010203"}},
		{"int4", -1, []string{"00000000", "0000002a", "ffffffff", "7fffffff", "80000000", "000000", "", "0000000000", "00"}},
		{"int8", -1, []string{"0000000000000000", "000000000000002a", "ffffffffffffffff", "7fffffffffffffff", "8000000000000000", "00000000000000", "", "000000000000000000"}},
		{"oid", -1, []string{"00000000", "00000001", "ffffffff", "7fffffff", "80000000", "000000", "", "0000000000"}},
		{"xid", -1, []string{"00000000", "ffffffff", "", "00"}}, {"cid", -1, []string{"00000000", "ffffffff", "", "00"}},
		{"regclass", -1, []string{"00000000", "000f4240", "ffffffff", "", "00"}}, {"regtype", -1, []string{"00000000", "ffffffff", "00"}},
		{"regproc", -1, []string{"00000000", "ffffffff", "00"}}, {"regprocedure", -1, []string{"00000000", "ffffffff", "00"}},
		{"regoper", -1, []string{"00000000", "ffffffff", "00"}}, {"regoperator", -1, []string{"00000000", "ffffffff", "00"}},
		{"regnamespace", -1, []string{"00000000", "ffffffff", "00"}}, {"regrole", -1, []string{"00000000", "ffffffff", "00"}},
		{"regcollation", -1, []string{"00000000", "ffffffff", "00"}}, {"regconfig", -1, []string{"00000000", "ffffffff", "00"}},
		{"regdictionary", -1, []string{"00000000", "ffffffff", "00"}},
		{"float8", -1, []string{"0000000000000000", "8000000000000000", "3ff0000000000000", "bff0000000000000", "7ff0000000000000", "fff0000000000000", "7ff8000000000000", "fff8000000000000", "7ff8000000000001", "7ff0000000000001",
			"0000000000000001", "800fffffffffffff", "000fffffffffffff", "0010000000000000", "7fefffffffffffff", "3fb999999999999a", "00000000", "", "000000000000000000"}},
		{"float4", -1, []string{"00000000", "80000000", "3f800000", "bf800000", "7f800000", "ff800000", "7fc00000", "ffc00000", "7fc00001", "7f800001", "00000001", "007fffff", "00800000", "7f7fffff", "3dcccccd", "000000", "", "0000000000"}},
		{"text", -1, []string{"", "61", "616263", "c3a9", "e697a5", "f09f9880", "ff", "c328", "e282", "e28228", "00", "6100", "0061", "eda080", "c080", "f4908080", "f0808080", "c2", "80", "f8888080", "e0a080", "e09f80", "ed9fbf", "f48fbfbf", "c1bf", "7f", "6180", "61c3", "61c328626364656667"}},
		{"varchar", -1, []string{"", "61", "ff", "00"}},
		{"varchar", 9, []string{"", "6162636465", "616263646566", "6162636465202020", "61626364652020202066", "e697a5e69cace8aa9ee697a5e69cac", "e697a5e69cace8aa9ee697a5e69cace8aa9e", "ff"}},
		{"bpchar", -1, []string{"", "61", "6120", "ff", "00"}},
		{"bpchar", 7, []string{"", "61", "616263", "61626364", "616220202020", "616263202020", "61626364", "e697a5", "e697a5e69cace8aa9ee697a5", "ff"}},
		{"numeric", -1, numericRecv(-1)},
		{"numeric", numTypmod(10, 2), numericRecv(10)},
		{"numeric", numTypmod(5, 0), numericRecv(5)},
		{"numeric", numTypmod(3, -2), numericRecv(3)},
		{"numeric", numTypmod(2, 5), numericRecv(2)},
		{"name", -1, []string{"", "61", rep("61", 62), rep("61", 63), rep("61", 64), rep("61", 100), rep("c3a9", 31), rep("c3a9", 32), "ff", "00"}},
		{"char", -1, []string{"41", "ff", "00", "80", "7f", "", "4142", "c3"}},
		{"bytea", -1, []string{"", "00", "00ff", "deadbeef", "5c", "7e", "7f80"}},
		{"oidvector", -1, vec(26, "00000001")},
		{"int2vector", -1, vec(21, "0001")},
		{"_text", -1, arrCases(25, "61")},
		{"_name", -1, arrCases(19, "61")},
		{"_oid", -1, arrCases(26, "00000001")},
		{"_char", -1, arrCases(18, "61")},
		{"_int2", -1, arrCases(21, "0001")},
		{"_float4", -1, arrCases(700, "3f800000")},
	}, dtRecvCases()...)
}

// h64 is a 64-bit send field in hex.
func h64(v int64) string { return fmt.Sprintf("%016x", uint64(v)) }

// dtRecvCases are binary inputs of the date and time types: the field values around the limits of
// timestamp.h, both infinities, and every wrong length. The typmod rows go through COPY (binary).
func dtRecvCases() []recvCase {
	const (
		minTS  = -211813488000000000 // MIN_TIMESTAMP, 4714-11-24 BC
		endTS  = 9223371331200000000 // END_TIMESTAMP, 294277-01-01
		day    = 86400000000
		julEnd = 2147483494 - 2451545 // DATE_END_JULIAN as days since 2000-01-01
	)
	i64 := func(vs ...int64) []string {
		var out []string
		for _, v := range vs {
			out = append(out, h64(v))
		}
		return out
	}
	ts := append(i64(0, -1, 1, day, -946684800000000, 788918400000000, minTS, minTS-1, minTS+1, endTS-1, endTS, math.MaxInt64, math.MinInt64,
		math.MaxInt64-1, math.MinInt64+1), "", "00", "00000000", "000000000000", "000000000000000000", "0000000000000000"+"00")
	tz := func(t int64, zone int) string { return h64(t) + hx(zone) }
	iv := func(t int64, d, m int) string { return h64(t) + hx(d, m) }
	return []recvCase{
		{"date", -1, []string{hx(0), hx(-1), hx(1), hx(366), hx(7305), hx(-10957), hx(-2451545), hx(-2451546), hx(julEnd - 1), hx(julEnd), hx(julEnd + 1),
			hx(math.MaxInt32), hx(math.MinInt32), hx(math.MaxInt32 - 1), hx(math.MinInt32 + 1), "", "00", "000000", "0000000000", "0000000000000000"}},
		{"time", -1, append(i64(0, 1, 43200000000, 3723456789, day-1, day, day+1, -1, math.MaxInt64, math.MinInt64), "", "00", "00000000", "0000000000000000"+"00", "00000000000000")},
		{"time", 0, i64(0, 1500000, 499999, 500000, day-500001, day-500000, day)},
		{"time", 3, i64(1234567, 1234499, 1234500, day-1, day)},
		{"time", 6, i64(1234567, day)},
		{"timetz", -1, []string{tz(0, 0), tz(1, 0), tz(day-1, 0), tz(day, 0), tz(day+1, 0), tz(-1, 0), tz(0, 3600), tz(0, -3600), tz(0, 57599),
			tz(0, -57599), tz(0, 57600), tz(0, -57600), tz(43200000000, -28800), tz(3723456789, -19800), tz(math.MaxInt64, 0), tz(math.MinInt64, 0),
			tz(0, math.MaxInt32), tz(0, math.MinInt32), "", "00", h64(0), "0000000000000000" + "000000", "0000000000000000" + "00000000" + "00"}},
		{"timetz", 0, []string{tz(1500000, 0), tz(day-500000, 3600), tz(day, -3600), tz(499999, 0)}},
		{"timetz", 3, []string{tz(1234567, 0), tz(day-1, 7200)}},
		{"timestamp", -1, ts},
		{"timestamp", 0, i64(0, 1500000, 499999, 500000, endTS-1, endTS-500000, minTS, math.MaxInt64, math.MinInt64)},
		{"timestamp", 3, i64(1234567, 1234499, 1234500, endTS-1, endTS-500, minTS)},
		{"timestamp", 6, i64(1234567, endTS-1, minTS)},
		{"timestamptz", -1, ts},
		{"timestamptz", 0, i64(0, 1500000, 499999, 500000, endTS-1, endTS-500000, minTS, math.MaxInt64, math.MinInt64)},
		{"timestamptz", 3, i64(1234567, 1234499, 1234500, endTS-1, endTS-500, minTS)},
		{"timestamptz", 6, i64(1234567, endTS-1, minTS)},
		{"interval", -1, []string{iv(0, 0, 0), iv(3600000000, 0, 0), iv(0, 1, 0), iv(0, 0, 1), iv(day, 0, 0), iv(-1, 0, 0), iv(1, -1, -1),
			iv(1234567, 10, 14), iv(-1234567, -10, -14), iv(math.MaxInt64, math.MaxInt32, math.MaxInt32), iv(math.MinInt64, math.MinInt32, math.MinInt32),
			iv(math.MaxInt64, 0, 0), iv(math.MinInt64, 0, 0), iv(math.MaxInt64, math.MaxInt32, 0), iv(0, math.MaxInt32, math.MaxInt32),
			iv(math.MinInt64, math.MinInt32, 0), iv(0, math.MinInt32, math.MinInt32), iv(math.MaxInt64, math.MaxInt32, math.MaxInt32-1),
			iv(math.MinInt64, math.MinInt32, math.MinInt32+1), iv(0, math.MaxInt32, 0), iv(0, 0, math.MinInt32),
			"", "00", h64(0), h64(0) + "00000000", "0000000000000000" + "00000000" + "000000", "0000000000000000" + "00000000" + "0000000000", "00" + iv(0, 0, 0)}},
		{"interval", intervalTypmod(dtFullRange, 0), []string{iv(1500000, 0, 0), iv(499999, 3, 4), iv(math.MaxInt64, math.MaxInt32, math.MaxInt32)}},
		{"interval", intervalTypmod(dtFullRange, 3), []string{iv(1234567, 0, 0), iv(1234500, 1, 1)}},
		{"interval", intervalTypmod(dtYear, dtFullPrec), []string{iv(1234567, 3, 14), iv(0, 0, 11), iv(0, 0, 12), iv(math.MaxInt64, math.MaxInt32, math.MaxInt32)}},
		{"interval", intervalTypmod(dtMonth, dtFullPrec), []string{iv(1234567, 3, 14), iv(0, 0, 11)}},
		{"interval", intervalTypmod(dtDay, dtFullPrec), []string{iv(90000000000, 3, 14), iv(1234567, 0, 0)}},
		{"interval", intervalTypmod(dtHour, dtFullPrec), []string{iv(5400000000, 0, 0), iv(86400000000, 1, 0)}},
		{"interval", intervalTypmod(dtMinute, dtFullPrec), []string{iv(90000000, 0, 0), iv(3600000000, 0, 0)}},
		{"interval", intervalTypmod(dtSecond, 3), []string{iv(1234567, 0, 0), iv(3723456789, 3, 14)}},
		{"interval", intervalTypmod(dtYear|dtMonth, dtFullPrec), []string{iv(1234567, 3, 14), iv(0, 0, 25)}},
		{"interval", intervalTypmod(dtDay|dtHour, dtFullPrec), []string{iv(5400000000, 3, 14), iv(86400000000, 1, 0)}},
		{"interval", intervalTypmod(dtDay|dtHour|dtMinute|dtSecond, 3), []string{iv(3723456789, 3, 14), iv(-3723456789, -3, -14)}},
		{"interval", intervalTypmod(dtHour|dtMinute, dtFullPrec), []string{iv(3723456789, 3, 14)}},
		{"interval", intervalTypmod(dtMinute|dtSecond, 0), []string{iv(3723456789, 3, 14), iv(59500000, 0, 0)}},
	}
}

// nh is numeric's send form: ndigits, weight, sign, dscale, then the base-10000 digits, all 16 bits.
func nh(weight, sign, dscale int, digits ...int) string {
	var b strings.Builder
	for _, v := range append([]int{len(digits), weight, sign, dscale}, digits...) {
		fmt.Fprintf(&b, "%04x", uint16(v))
	}
	return b.String()
}

// numericRecv covers the checks of numeric_recv: sign, scale and digit ranges, truncation to dscale
// (not an error), special values, and with a typmod (a precision) the range of the result.
func numericRecv(prec int) []string {
	const (
		pos, neg, nan, pinf, ninf = 0x0000, 0x4000, 0xc000, 0xd000, 0xf000
	)
	v := []string{
		nh(0, pos, 0), nh(0, neg, 0), nh(5, pos, 3), nh(0, pos, 0, 0), nh(0, pos, 0, 0, 0), nh(0, pos, 2, 0),
		nh(0, pos, 0, 1), nh(0, neg, 0, 1), nh(0, pos, 0, 0, 1), nh(1, pos, 0, 0, 0, 1), nh(0, pos, 0, 1, 0), nh(1, pos, 0, 1, 0, 0),
		nh(0, pos, 1, 1, 5000), nh(0, neg, 1, 1, 5000), nh(0, pos, 2, 1, 5000), nh(0, pos, 3, 1, 5000), nh(0, pos, 6, 1, 5000),
		nh(0, pos, 0, 1, 5000), // dscale below the digits: truncated, not an error
		nh(0, pos, 1, 1, 5678), // 1.5
		nh(0, neg, 3, 1, 5678), // -1.567
		nh(1, pos, 4, 1, 2345, 6789), nh(1, pos, 0, 1, 2345, 6789), nh(1, neg, 2, 1, 2345, 6789),
		nh(-1, pos, 4, 1), nh(-1, pos, 3, 1), nh(-2, pos, 8, 1), nh(-2, pos, 6, 1), nh(-3, pos, 12, 1), nh(-1, neg, 4, 1),
		nh(2, pos, 0, 1), nh(2, pos, 2, 1), nh(2, pos, 2, 1, 0, 1), nh(3, neg, 0, 9999, 9999, 9999), nh(1, pos, 0, 9999, 9999),
		nh(1, pos, 2, 9999, 9999), nh(1, pos, 4, 9999, 9999, 9999), nh(1, pos, 2, 1, 0, 0), nh(1, pos, 2, 1, 0, 5000),
		nh(10, pos, 0, 1), nh(10, pos, 4, 1, 2), nh(100, neg, 0, 1), nh(-100, pos, 400, 1), nh(1000, pos, 0, 1), nh(-1000, pos, 4000, 7),
		nh(32766, pos, 0, 1, 2), nh(-32768, pos, 0, 1), nh(-4096, pos, 16383, 1), nh(-4097, pos, 16383, 1),
		nh(0, pos, 0x3fff, 1), nh(0, pos, 0x3fff, 0), nh(-4095, pos, 16383, 7),
		// special values: the digits are ignored, dscale too
		nh(0, nan, 0), nh(0, pinf, 0), nh(0, ninf, 0), nh(0, nan, 5), nh(0, pinf, 5), nh(0, ninf, 5), nh(1, nan, 0, 1), nh(3, pinf, 7, 1, 2, 3), nh(0, ninf, 0x3fff),
		// errors
		nh(0, 0x8000, 0), nh(0, 0x1000, 0), nh(0, 0xffff, 0), nh(0, 0x0001, 0), nh(0, 0xc001, 0), nh(0, 0x4001, 0), nh(0, 0x2000, 0), nh(0, 0xe000, 0),
		nh(0, pos, 0x4000), nh(0, pos, 0x8000), nh(0, pos, 0xffff), nh(0, pos, 0x4001, 1), nh(0, nan, 0x4000), nh(0, pinf, 0xffff),
		nh(0, pos, 0, 10000), nh(0, pos, 0, 0x7fff), nh(0, pos, 0, 0x8000), nh(0, pos, 0, 0xffff), nh(0, neg, 0, 1, 10000), nh(0, pos, 0, 1, 10000, 5), nh(0, pos, 0, 9999, 10000),
		nh(0, pos, 0, 12345), nh(0, nan, 0, 10000), nh(0, pinf, 0, 0xffff),
		// framing
		"", "00", "0000", "000000", "0000000000", "00000000000000", "0000000000000000" + "00", "0001000000000000", "000100000000000000",
		"0002000000000000" + "0001", "0000000000000000" + "0001", nh(0, pos, 0, 1) + "00", nh(0, nan, 0) + "0000",
	}
	if prec < 0 {
		return v
	}
	// with a typmod: rounding, range and special values
	switch prec {
	case 10: // numeric(10,2)
		v = append(v, nh(0, pos, 0, 1), nh(0, pos, 1, 1, 5000), nh(0, pos, 4, 1, 5555), nh(0, pos, 4, 1, 5450), nh(0, neg, 4, 1, 5550),
			nh(1, pos, 2, 9999, 9999, 9900), nh(1, pos, 2, 9999, 9999, 9999), nh(1, pos, 4, 9999, 9999, 9999, 9999), nh(2, pos, 0, 1), nh(2, pos, 0, 1, 0, 0), nh(2, neg, 0, 1),
			nh(1, pos, 0, 1, 0), nh(-1, pos, 4, 5), nh(-1, pos, 4, 50), nh(-1, pos, 4, 49), nh(0, pos, 2, 1, 0))
	case 5: // numeric(5,0)
		v = append(v, nh(0, pos, 0, 1), nh(0, pos, 1, 1, 5000), nh(0, pos, 0, 2, 5000), nh(1, pos, 0, 9, 9999), nh(1, pos, 0, 10, 0), nh(1, pos, 0, 9, 9999, 5000), nh(1, neg, 0, 10, 0))
	case 3: // numeric(3,-2)
		v = append(v, nh(0, pos, 0, 49), nh(0, pos, 0, 50), nh(0, pos, 0, 149), nh(0, pos, 0, 150), nh(0, pos, 0, 1234), nh(1, pos, 0, 9, 9949), nh(1, pos, 0, 9, 9950), nh(1, pos, 0, 10, 0))
	case 2: // numeric(2,5)
		v = append(v, nh(-1, pos, 5, 1), nh(-1, pos, 5, 0), nh(-1, pos, 5, 99), nh(-1, pos, 5, 100), nh(-1, pos, 6, 9999), nh(-1, pos, 4, 99), nh(-1, pos, 4, 100), nh(0, pos, 0, 1))
	}
	v = append(v, nh(0, nan, 0), nh(0, pinf, 0), nh(0, ninf, 0))
	return v
}

func (r *recorder) recordRecv() {
	var out strings.Builder
	out.WriteString(r.hdr)
	out.WriteString("# name typmod sendbytes(hex) ok output sendhex | err sqlstate message\n")
	for _, c := range recvCases() {
		for _, h := range c.hex {
			b, err := hex.DecodeString(h)
			if err != nil {
				r.t.Fatalf("%s: %q: %v", c.typ, h, err)
			}
			var x result
			if c.typmod >= 0 {
				x = r.viaCopy(typmodSQL(c.typ, c.typmod), copyBinary(b), true)
			} else {
				x = r.bind(recOID(r.t, c.typ), 1, b)
			}
			fmt.Fprintf(&out, "%s\t%d\t%s\t%s\n", c.typ, c.typmod, h, x.fields())
		}
	}
	r.write("recv.tsv", out.String())
}

// ---- ordering

type orderCase struct {
	typ  string
	sql  string // PostgreSQL type name in a cast
	cmp  string // the btree comparison function
	vals []string
}

func orderCases() []orderCase {
	return []orderCase{
		{"bool", "bool", "btboolcmp", []string{"f", "t"}},
		{"int2", "int2", "btint2cmp", []string{"-32768", "-1", "0", "1", "2", "32767"}},
		{"int4", "int4", "btint4cmp", []string{"-2147483648", "-65536", "-1", "0", "1", "255", "256", "65536", "2147483647"}},
		{"int8", "int8", "btint8cmp", []string{"-9223372036854775808", "-4294967296", "-1", "0", "1", "4294967296", "9007199254740993", "9223372036854775807"}},
		{"oid", "oid", "btoidcmp", []string{"0", "1", "2147483647", "2147483648", "4294967295"}},
		{"xid", "xid", "", nil}, // xid has no btree opclass
		{"float8", "float8", "btfloat8cmp", []string{"-Infinity", "-1.7976931348623157e308", "-1.5", "-1", "-5e-324", "-0", "0", "5e-324", "1e-310", "1", "1.5", "1.0000000000000002", "1e15", "1.7976931348623157e308", "Infinity", "NaN"}},
		{"float4", "float4", "btfloat4cmp", []string{"-Infinity", "-3.4028235e38", "-1.5", "-1e-45", "-0", "0", "1e-45", "1", "1.5", "16777216", "3.4028235e38", "Infinity", "NaN"}},
		{"text", "text", "bttextcmp", []string{"", " ", "A", "B", "a", "a ", "a  ", "ab", "b", "é", "z", "~", "日本", "😀", "Z"}},
		{"varchar", "varchar", "bttextcmp", []string{"", "a", "a ", "ab", "b", "é"}},
		{"bpchar", "bpchar", "bpcharcmp", []string{"", " ", "  ", "a", "a ", "a  ", " a", "ab", "a b", "b", "é", "é "}},
		{"name", "name", "btnamecmp", []string{"", "a", "ab", "b", "B", "é", "日本"}},
		{"numeric", "numeric", "numeric_cmp", []string{"-Infinity", "-1e100", "-10000", "-9999", "-1.5", "-1.50", "-1.0001", "-1.00000001", "-1", "-0.0001", "-1e-20",
			"0", "0.00", "1e-20", "0.00009999", "0.0001", "1", "1.0", "1.00", "1.00000001", "1.0001", "1.5", "9999", "9999.9999", "10000", "1e100", "Infinity", "NaN"}},
		{"char", "\"char\"", "btcharcmp", []string{"a", "b", "A", "~", "\\200", "\\303", "\\377", "\\001"}},
		{"bytea", "bytea", "byteacmp", []string{`\x`, `\x00`, `\x0000`, `\x01`, `\x00ff`, `\x7f`, `\x80`, `\xff`, `\xff00`, `\xffff`, `\x0100`}},
		{"date", "date", "date_cmp", []string{"-infinity", "4714-11-24 BC", "0001-01-01 BC", "0001-01-01", "1582-10-04", "1582-10-15", "1969-12-31",
			"1970-01-01", "1999-12-31", "2000-01-01", "2000-01-02", "2000-02-29", "2024-02-29", "2038-01-19", "9999-12-31", "99999-12-31",
			"294276-12-31", "5874897-12-31", "infinity", "epoch"}},
		{"time", "time", "time_cmp", []string{"00:00:00", "00:00:00.000001", "00:00:01", "01:00:00", "12:00:00", "12:00:00.5", "12:30:00", "23:59:59",
			"23:59:59.999999", "24:00:00", "00:00", "allballs", "04:05:06", "04:05:06.789", "11:59:59.999999", "12:00:00.000001", "13:00", "17:30:15",
			"06:00", "18:00"}},
		{"timetz", "timetz", "timetz_cmp", []string{"12:00:00+00", "13:00:00+01", "11:00:00-01", "04:00:00-08", "20:00:00+08", "00:00:00+00",
			"24:00:00+00", "23:59:59+00", "00:00:00+15:59", "00:00:00-15:59", "12:00:00+05:30", "12:00:00-05:30", "06:30:00+00", "12:00:00.000001+00",
			"12:00:00+00:00:01", "12:00:00-00:00:01", "18:30:00+05:30", "01:00:00+13", "12:00:00+01", "12:00:00-01"}},
		{"timestamp", "timestamp", "timestamp_cmp", []string{"-infinity", "4714-11-24 00:00:00 BC", "0001-01-01 00:00:00 BC", "0001-01-01 00:00:00",
			"1582-10-04 12:00:00", "1969-12-31 23:59:59.999999", "1970-01-01 00:00:00", "1999-12-31 23:59:59.999999", "2000-01-01 00:00:00",
			"2000-01-01 00:00:00.000001", "2000-01-01 12:00", "2000-01-02", "2024-02-29 12:34:56.789", "2038-01-19 03:14:07",
			"9999-12-31 23:59:59.999999", "294276-12-31 23:59:59.999999", "infinity", "2000-01-01 00:00:01", "1900-01-01", "2100-06-15 06:30"}},
		{"timestamptz", "timestamptz", "timestamptz_cmp", []string{"-infinity", "4714-11-24 00:00:00+00 BC", "0001-01-01 00:00:00+00 BC",
			"0001-01-01 00:00:00+00", "1582-10-04 12:00:00+00", "1969-12-31 23:59:59.999999+00", "1970-01-01 00:00:00+00", "1999-12-31 23:59:59.999999+00",
			"2000-01-01 00:00:00+00", "2000-01-01 07:00:00+07", "1999-12-31 16:00:00-08", "2000-01-01 00:00:00.000001+00", "2000-01-01 12:00+00",
			"2024-02-29 12:34:56.789+00", "2038-01-19 03:14:07+00", "9999-12-31 23:59:59.999999+00", "294276-12-31 23:59:59.999999+00", "infinity",
			"2000-01-01 05:30:00+05:30", "2100-06-15 06:30+00"}},
		{"interval", "interval", "interval_cmp", []string{"-infinity", "-178000000 years", "-1 year", "-1 mon", "-1 day", "-00:00:00.000001",
			"0", "00:00:00.000001", "1 sec", "1 hour", "24:00:00", "1 day", "1 day 00:00:01", "30 days", "1 mon", "1 mon 1 us", "1 year",
			"360 days", "12 mons", "infinity"}},
	}
}

func (r *recorder) recordOrder() {
	var out strings.Builder
	out.WriteString(r.hdr)
	out.WriteString("# values <type> <quoted input>...   then   cmp <type> <i> <j> <sign of comparison function of value i and value j>\n")
	for _, c := range orderCases() {
		if c.cmp == "" {
			continue
		}
		out.WriteString("values\t" + c.typ)
		var rows []string
		for i, v := range c.vals {
			out.WriteString("\t" + q(v))
			lit := "'" + strings.ReplaceAll(v, "'", "''") + "'::" + c.sql
			rows = append(rows, fmt.Sprintf("(%d, %s)", i, lit))
		}
		out.WriteString("\n")
		sql := fmt.Sprintf("WITH v(i, x) AS (VALUES %s) SELECT a.i, b.i, sign(%s(a.x, b.x)) FROM v a, v b ORDER BY 1, 2", strings.Join(rows, ", "), c.cmp)
		res := r.conn.ExecParams(r.ctx, sql, nil, nil, nil, nil).Read()
		if res.Err != nil {
			r.t.Fatalf("%s: %v", c.typ, res.Err)
		}
		for _, row := range res.Rows {
			fmt.Fprintf(&out, "cmp\t%s\t%s\t%s\t%s\n", c.typ, row[0], row[1], row[2])
		}
	}
	r.write("order.tsv", out.String())
}

// ---- random floats: shortest output must agree with PostgreSQL's for any double

func init() {
	// registered through ioCases so that a plain recording covers them
	rng := rand.New(rand.NewPCG(1, 2))
	var d8, d4 []string
	for len(d8) < 200 {
		f := math.Float64frombits(rng.Uint64())
		if math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		d8 = append(d8, strconv.FormatFloat(f, 'g', -1, 64))
	}
	for len(d4) < 200 {
		f := math.Float32frombits(rng.Uint32())
		if f != f || math.IsInf(float64(f), 0) {
			continue
		}
		d4 = append(d4, strconv.FormatFloat(float64(f), 'g', 9, 32))
	}
	// moderate magnitudes too: the exponent range of everyday values
	for len(d8) < 400 {
		d8 = append(d8, strconv.FormatFloat((rng.Float64()-0.5)*math.Pow(10, float64(rng.IntN(40)-20)), 'g', -1, 64))
	}
	for len(d4) < 400 {
		d4 = append(d4, strconv.FormatFloat((rng.Float64()-0.5)*math.Pow(10, float64(rng.IntN(20)-10)), 'g', 9, 32))
	}
	randomFloats = [2][]string{d8, d4}
}

var randomFloats [2][]string
