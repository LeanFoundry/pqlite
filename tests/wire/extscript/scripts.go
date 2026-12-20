package extscript

import (
	"encoding/binary"
	"math"
	"strings"

	"github.com/jackc/pgx/v5/pgproto3"
)

// Scripts are all conversations, in the order they are recorded and replayed.
// Every script gets its own connection and creates and drops objects named
// "ext_<script>_*" only; none prints an OID that varies or uses numeric, date
// or time types.
var Scripts = []Script{
	basic(), infer(), declared(), errors(), skip(), utf8(), textTypes(), binaryTypes(), binaryErrors(),
	suspend(), tx(), pipeline(), empty(), utility(), limitParam(), dmlErrors(), replan(),
	copyIn(), copyOut(),
}

type msg = pgproto3.FrontendMessage

func query(sql string) msg { return &pgproto3.Query{String: sql} }

// parse declares the parameter types oids; 0 leaves one to the server.
func parse(name, sql string, oids ...uint32) msg {
	return &pgproto3.Parse{Name: name, Query: sql, ParameterOIDs: oids}
}
func describeS(name string) msg           { return &pgproto3.Describe{ObjectType: 'S', Name: name} }
func describeP(name string) msg           { return &pgproto3.Describe{ObjectType: 'P', Name: name} }
func execute(portal string, n uint32) msg { return &pgproto3.Execute{Portal: portal, MaxRows: n} }
func closeS(name string) msg              { return &pgproto3.Close{ObjectType: 'S', Name: name} }
func closeP(name string) msg              { return &pgproto3.Close{ObjectType: 'P', Name: name} }
func copyData(data string) msg            { return &pgproto3.CopyData{Data: []byte(data)} }
func copyDone() msg                       { return &pgproto3.CopyDone{} }
func copyFail(message string) msg         { return &pgproto3.CopyFail{Message: message} }
func sync() msg                           { return &pgproto3.Sync{} }
func flushMsg() msg                       { return &pgproto3.Flush{} }

// value is a Bind parameter: nil data is NULL.
type value struct {
	data   []byte
	binary bool
}

var null = value{}

func text(s string) value { return value{data: append([]byte{}, s...)} }
func bin(b []byte) value  { return value{data: append([]byte{}, b...), binary: true} }

var (
	textResult = []int16(nil)
	binResult  = []int16{1}
)

// bind uses text for the results; bindR takes the result format codes.
func bind(portal, stmt string, vals ...value) msg { return bindR(portal, stmt, textResult, vals...) }

func bindR(portal, stmt string, results []int16, vals ...value) msg {
	b := &pgproto3.Bind{DestinationPortal: portal, PreparedStatement: stmt, ResultFormatCodes: results}
	anyBinary := false
	for _, v := range vals {
		b.Parameters = append(b.Parameters, v.data)
		anyBinary = anyBinary || v.binary
	}
	if anyBinary {
		for _, v := range vals {
			f := int16(0)
			if v.binary {
				f = 1
			}
			b.ParameterFormatCodes = append(b.ParameterFormatCodes, f)
		}
	}
	return b
}

// ext sends msgs and a Sync and reads up to ReadyForQuery.
func ext(name string, msgs ...msg) Step {
	return Step{Name: name, Send: append(msgs[:len(msgs):len(msgs)], &pgproto3.Sync{})}
}

// sql sends one simple Query.
func sql(name, q string) Step { return Step{Name: name, Send: []msg{query(q)}} }

// flush sends msgs and a Flush and reads exactly replies messages.
func flush(name string, replies int, msgs ...msg) Step {
	return Step{Name: name, Send: msgs, Replies: replies}
}

func be16(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func be64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }
func f32(f uint32) []byte  { return be32(f) }

// arr is the binary form of a one-dimensional array of type elem; a nil
// element is NULL.
func arr(elem uint32, lbound uint32, elems ...[]byte) []byte {
	flags := uint32(0)
	for _, e := range elems {
		if e == nil {
			flags = 1
		}
	}
	b := append(append(append(be32(1), be32(flags)...), be32(elem)...), be32(uint32(len(elems)))...)
	b = append(b, be32(lbound)...)
	for _, e := range elems {
		if e == nil {
			b = append(b, be32(math.MaxUint32)...)
			continue
		}
		b = append(append(b, be32(uint32(len(e)))...), e...)
	}
	return b
}

// emptyArr is the binary form of an array with no dimensions.
func emptyArr(elem uint32) []byte { return append(append(be32(0), be32(0)...), be32(elem)...) }

func s(x string) []byte { return []byte(x) }

func basic() Script {
	return Script{"basic", []Step{
		sql("setup", "CREATE TABLE ext_basic_t (a integer PRIMARY KEY, b text); INSERT INTO ext_basic_t VALUES (1, 'one'), (2, 'two'), (3, 'three')"),
		ext("unnamed statement and portal",
			parse("", "SELECT a, b FROM ext_basic_t WHERE a = $1"), bind("", "", text("2")), describeP(""), execute("", 0)),
		ext("describe the unnamed statement",
			parse("", "SELECT 'x' AS c, $1::integer AS n"), describeS(""), bind("", "", text("7")), execute("", 0)),
		ext("describe a named statement",
			parse("ext_basic_s", "SELECT b FROM ext_basic_t WHERE a > $1 ORDER BY a"), describeS("ext_basic_s")),
		ext("two named portals of one statement",
			bind("ext_basic_p1", "ext_basic_s", text("1")), describeP("ext_basic_p1"), execute("ext_basic_p1", 0),
			bind("ext_basic_p2", "ext_basic_s", text("2")), execute("ext_basic_p2", 0)),
		ext("the unnamed portal is replaced silently",
			bind("", "ext_basic_s", text("0")), bind("", "ext_basic_s", text("2")), execute("", 0)),
		ext("no parameters and no rows",
			parse("ext_basic_n", "SELECT 1 WHERE false"), describeS("ext_basic_n"), bind("", "ext_basic_n"), execute("", 0)),
		ext("insert",
			parse("ext_basic_i", "INSERT INTO ext_basic_t VALUES ($1, $2)"), describeS("ext_basic_i"),
			bind("", "ext_basic_i", text("4"), text("four")), describeP(""), execute("", 0)),
		ext("update and delete",
			parse("", "UPDATE ext_basic_t SET b = $2 WHERE a = $1"), bind("", "", text("4"), text("vier")), execute("", 0),
			parse("", "DELETE FROM ext_basic_t WHERE a > $1"), bind("", "", text("3")), execute("", 0)),
		ext("parse replaces the unnamed statement",
			parse("", "SELECT 1"), parse("", "SELECT 2"), bind("", ""), execute("", 0)),
		ext("close accepts missing names",
			closeS("ext_basic_s"), closeP("ext_basic_p1"), closeS("ext_basic_nope"), closeP("ext_basic_nope")),
		ext("a closed name can be parsed again",
			parse("ext_basic_s", "SELECT 3"), bind("", "ext_basic_s"), execute("", 0)),
		sql("rows after the statements", "SELECT a, b FROM ext_basic_t ORDER BY a"),
		sql("teardown", "DROP TABLE ext_basic_t"),
	}}
}

func infer() Script {
	sc := Script{Name: "infer", Steps: []Step{
		sql("setup", "CREATE TABLE ext_infer_t (a integer PRIMARY KEY, b text, c varchar(5), d name)"),
	}}
	for _, q := range []string{
		"SELECT $1",
		"SELECT $1 + 1",
		"SELECT $1::bigint",
		"SELECT relname FROM pg_class WHERE oid = $1",
		"SELECT relname FROM pg_class WHERE relname = $1",
		"INSERT INTO ext_infer_t (a, b) VALUES ($1, $2)",
		"INSERT INTO ext_infer_t (a, b, c, d) VALUES ($1, $2, $3, $4) RETURNING *",
		"UPDATE ext_infer_t SET a = $1 WHERE b = $2",
		"UPDATE ext_infer_t SET a = a + $1, c = $2",
		"SELECT * FROM ext_infer_t WHERE a = ANY($1)",
		"SELECT * FROM ext_infer_t WHERE a IN ($1, $2)",
		"SELECT ARRAY[$1, $2]",
		"SELECT COALESCE($1, a) FROM ext_infer_t",
		"SELECT * FROM ext_infer_t WHERE a BETWEEN $1 AND $2",
		"INSERT INTO ext_infer_t VALUES ($1) ON CONFLICT (a) DO UPDATE SET b = $2",
		"SELECT * FROM ext_infer_t WHERE c = $1",
		"SELECT * FROM ext_infer_t WHERE d = $1",
		"SELECT $1 || 'x'",
		"SELECT $1 = $2",
		"SELECT $1 UNION SELECT 1",
		"SELECT abs($1)",
		"SELECT a FROM ext_infer_t ORDER BY $1",
		"SELECT a FROM ext_infer_t ORDER BY a LIMIT $1 OFFSET $2",
		"SELECT b FROM ext_infer_t GROUP BY b HAVING count(*) > $1",
		"SELECT CASE WHEN a = 1 THEN $1 ELSE 'x' END FROM ext_infer_t",
		"SELECT $1::int, $1::text",
		"SELECT $1 + 1, $1 || 'x'",
		// Errors.
		"SELECT $1 IS NULL",
		"SELECT $2",
		"SELECT $0",
	} {
		sc.Steps = append(sc.Steps, ext(q, parse("", q), describeS("")))
	}
	sc.Steps = append(sc.Steps, sql("teardown", "DROP TABLE ext_infer_t"))
	return sc
}

func declared() Script {
	const t = "ext_declared_t"
	sc := Script{Name: "declared", Steps: []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer, b text)"),
	}}
	for _, c := range []struct {
		name, sql string
		oids      []uint32
	}{
		{"int4 is kept", "SELECT $1", []uint32{23}},
		{"text is kept", "SELECT $1", []uint32{25}},
		{"int8 in an expression", "SELECT $1 + 1", []uint32{20}},
		{"one declared and one inferred", "SELECT $1, $2", []uint32{0, 23}},
		{"more declared than used", "SELECT $1", []uint32{23, 25}},
		{"type 0 is inferred", "SELECT $1 + 1", []uint32{0}},
		{"declared type decides the comparison", "SELECT $1 = 'a'", []uint32{25}},
		{"declared types for an INSERT", "INSERT INTO " + t + " VALUES ($1, $2)", []uint32{23, 25}},
		// Errors.
		{"a parameter that is never used", "SELECT $1", []uint32{0, 0}},
		{"operator does not exist", "SELECT $1 + 1", []uint32{25}},
		{"declared type does not fit the column", "INSERT INTO " + t + " VALUES ($1, $2)", []uint32{25, 25}},
		{"two uses with different types", "INSERT INTO " + t + " VALUES ($1, $1)", nil},
		{"a use before a conflicting use", "SELECT $1, $1 + 1", nil},
		{"casts to two types are not a conflict", "SELECT $1::int, $1::text", nil},
	} {
		sc.Steps = append(sc.Steps, ext(c.name, parse("", c.sql, c.oids...), describeS("")))
	}
	// A utility statement has no parameter that could settle a type left at 0.
	sc.Steps = append(sc.Steps, ext("a utility statement with a type left unknown", parse("", "SET application_name = 'x'", 0)))
	sc.Steps = append(sc.Steps, sql("teardown", "DROP TABLE "+t))
	return sc
}

func errors() Script {
	const p = "ext_errors_"
	// pformats and rformats are raw so that the counts can be wrong.
	rawBind := func(stmt string, pformats []int16, params [][]byte, rformats []int16) msg {
		return &pgproto3.Bind{PreparedStatement: stmt, ParameterFormatCodes: pformats, Parameters: params, ResultFormatCodes: rformats}
	}
	two := [][]byte{s("a"), s("b")}
	return Script{"errors", []Step{
		// First: no unnamed statement exists yet in this session.
		ext("Bind to a missing unnamed statement", bind("", "")),
		ext("Describe a missing unnamed statement", describeS("")),
		ext("Bind to a missing statement", bind(p+"p", p+"nope")),
		ext("Describe a missing statement", describeS(p+"nope")),
		ext("Describe a missing portal", describeP(p+"nope")),
		ext("Execute a missing portal", execute(p+"nope", 0)),
		ext("prepare", parse(p+"s", "SELECT 1"), parse(p+"two", "SELECT $1::text, $2::text")),
		ext("Parse an existing name", parse(p+"s", "SELECT 2")),
		ext("the first statement is unchanged", bind("", p+"s"), execute("", 0)),
		ext("Bind a named portal twice", bind(p+"p", p+"s"), bind(p+"p", p+"s")),
		ext("too few parameters", bind("", p+"two", text("a"))),
		ext("too many parameters", bind("", p+"two", text("a"), text("b"), text("c"))),
		ext("too many parameter formats", rawBind(p+"two", []int16{0, 0, 0}, two, nil)),
		ext("one parameter format applies to all", rawBind(p+"two", []int16{0}, two, nil), execute("", 0)),
		ext("too many result formats", rawBind(p+"two", nil, two, []int16{0, 0, 0})),
		ext("one result format applies to all", rawBind(p+"two", nil, two, []int16{0}), execute("", 0)),
		ext("unsupported parameter format", rawBind(p+"two", []int16{2}, two, nil)),
		ext("unsupported result format fails at the first row", rawBind(p+"two", nil, two, []int16{2}), execute("", 0)),
		ext("two statements in Parse", parse("", "SELECT 1; SELECT 2")),
		ext("syntax error in Parse", parse("", "SELEC 1")),
		ext("undefined table in Parse", parse("", "SELECT * FROM ext_errors_missing")),
		ext("bad Describe subtype", &pgproto3.Describe{ObjectType: 'X', Name: ""}),
		ext("bad Close subtype", &pgproto3.Close{ObjectType: 'X', Name: ""}),
	}}
}

func skip() Script {
	const p = "ext_skip_"
	return Script{"skip", []Step{
		ext("an error skips the rest of the group",
			bind(p+"p", p+"nope"), parse(p+"s", "SELECT 1"), bind("", p+"s"), describeP(""), execute("", 0)),
		ext("the skipped Parse did not happen", bind("", p+"s")),
		ext("a Query is skipped too", bind("", p+"nope"), query("SELECT 1")),
		sql("the next Query runs", "SELECT 1"),
		ext("an error after Executes that completed",
			parse("", "SELECT 1"), bind("", ""), execute("", 0),
			parse(p+"z", "SELECT 1/0"), bind("", p+"z"), execute("", 0),
			parse("", "SELECT 2"), bind("", ""), execute("", 0)),
		flush("the error is flushed at once", 1, bind("", p+"nope")),
		ext("Sync after the flushed error"),
		ext("Sync alone"),
	}}
}

func utf8() Script {
	const p = "ext_utf8_"
	bad := "\xff"
	return Script{"utf8", []Step{
		ext("valid multibyte names and value",
			parse(p+"é", `SELECT $1 AS "ü"`, 25), describeS(p+"é"),
			bind(p+"ö", p+"é", text("héllo 日本語")), describeP(p+"ö"), execute(p+"ö", 0)),
		ext("invalid byte in the query", parse("", "SELECT '"+bad+"'")),
		ext("invalid byte in the statement name of Parse", parse(p+bad, "SELECT 1")),
		ext("invalid byte in the portal name of Bind", bind(p+bad, p+"é")),
		ext("invalid byte in the statement name of Bind", bind("", bad)),
		ext("names are checked before they are looked up", bind(p+bad, p+"nope")),
		ext("invalid byte in a text value", bind("", p+"é", text("a"+bad+"b"))),
		ext("truncated sequence in a text value", bind("", p+"é", text("\xe6\x97"))),
		ext("invalid byte in a value of a named portal", bind(p+"p", p+"é", text(bad))),
		ext("invalid byte in a Describe statement name", describeS(bad)),
		ext("invalid byte in a Describe portal name", describeP(bad)),
		ext("invalid byte in an Execute portal name", execute(bad, 0)),
		ext("invalid byte in a Close statement name", closeS(bad)),
		ext("invalid byte in a Close portal name", closeP(bad)),
	}}
}

// tv is a value of a type in text and binary form; a nil bin has no binary form.
type tv struct {
	text string
	bin  []byte
}

type typeCase struct {
	name string
	oid  uint32
	vals []tv
}

// typeCases are the types that pqlite has codecs for, with values that cover
// their edges. NULL is added for every type.
var typeCases = []typeCase{
	{"bool", 16, []tv{{"t", []byte{1}}, {"false", []byte{0}}, {"yes", []byte{1}}}},
	{"int2", 21, []tv{{"0", be16(0)}, {"-32768", be16(0x8000)}, {"32767", be16(0x7fff)}}},
	{"int4", 23, []tv{{"0", be32(0)}, {"-2147483648", be32(0x80000000)}, {"2147483647", be32(0x7fffffff)}}},
	{"int8", 20, []tv{{"0", be64(0)}, {"-9223372036854775808", be64(1 << 63)}, {"9223372036854775807", be64(1<<63 - 1)}}},
	{"oid", 26, []tv{{"0", be32(0)}, {"4294967295", be32(math.MaxUint32)}}},
	{"xid", 28, []tv{{"0", be32(0)}, {"4294967295", be32(math.MaxUint32)}}},
	{"cid", 29, []tv{{"0", be32(0)}, {"4294967295", be32(math.MaxUint32)}}},
	{"float4", 700, []tv{{"1.5", f32(0x3fc00000)}, {"-2.25", f32(0xc0100000)}, {"0.1", f32(0x3dcccccd)},
		{"NaN", f32(0x7fc00000)}, {"Infinity", f32(0x7f800000)}, {"-Infinity", f32(0xff800000)}, {"1e10", f32(0x501502f9)}}},
	{"float8", 701, []tv{{"1.5", be64(0x3ff8000000000000)}, {"-2.25", be64(0xc002000000000000)}, {"0.1", be64(0x3fb999999999999a)},
		{"NaN", be64(0x7ff8000000000000)}, {"Infinity", be64(0x7ff0000000000000)}, {"-Infinity", be64(0xfff0000000000000)}, {"1e100", be64(0x54b249ad2594c37d)}}},
	{"text", 25, []tv{{"", []byte{}}, {"abc", s("abc")}, {"héllo wörld", s("héllo wörld")}, {`a|b "c" 'd'`, s(`a|b "c" 'd'`)}}},
	{"varchar", 1043, []tv{{"", []byte{}}, {"abc", s("abc")}, {"héllo", s("héllo")}}},
	{"bpchar", 1042, []tv{{"ab", s("ab")}, {"ab  ", s("ab  ")}, {"é", s("é")}}},
	{"name", 19, []tv{{"abc", s("abc")}, {strings.Repeat("n", 63), s(strings.Repeat("n", 63))}, {strings.Repeat("n", 70), nil}}},
	{"char", 18, []tv{{"a", s("a")}, {"Z", s("Z")}, {"7", s("7")}}},
	{"bytea", 17, []tv{{`\x00ff10`, []byte{0, 0xff, 0x10}}, {`\x`, []byte{}}, {`\xdeadbeef`, []byte{0xde, 0xad, 0xbe, 0xef}}}},
	{"regclass", 2205, []tv{{"pg_class", be32(1259)}, {"pg_type", be32(1247)}}},
	{"regtype", 2206, []tv{{"integer", be32(23)}, {"text", be32(25)}}},
	{"regnamespace", 4089, []tv{{"pg_catalog", be32(11)}}},
	{"oidvector", 30, []tv{{"1 2 3", arr(26, 0, be32(1), be32(2), be32(3))}, {"4294967295", arr(26, 0, be32(math.MaxUint32))}}},
	{"int2vector", 22, []tv{{"1 2 3", arr(21, 0, be16(1), be16(2), be16(3))}, {"-1", arr(21, 0, be16(0xffff))}}},
	{"int2[]", 1005, []tv{{"{1,2,3}", arr(21, 1, be16(1), be16(2), be16(3))}, {"{}", emptyArr(21)}, {"{1,NULL,3}", arr(21, 1, be16(1), nil, be16(3))}}},
	{"int4[]", 1007, []tv{{"{1,2,3}", arr(23, 1, be32(1), be32(2), be32(3))}, {"{}", emptyArr(23)}, {"{NULL}", arr(23, 1, nil)}}},
	{"text[]", 1009, []tv{{`{a,b,"c d",NULL}`, arr(25, 1, s("a"), s("b"), s("c d"), nil)}, {"{}", emptyArr(25)}, {`{"{x}"}`, arr(25, 1, s("{x}"))}}},
	{"name[]", 1003, []tv{{"{a,b}", arr(19, 1, s("a"), s("b"))}}},
	{"oid[]", 1028, []tv{{"{1,4294967295}", arr(26, 1, be32(1), be32(math.MaxUint32))}}},
	{`"char"[]`, 1002, []tv{{"{a,b}", arr(18, 1, s("a"), s("b"))}}},
	{"float4[]", 1021, []tv{{"{1.5,NaN}", arr(700, 1, f32(0x3fc00000), f32(0x7fc00000))}}},
}

// typeStep passes each value of c through "SELECT $1" with the parameter
// declared as c's type, once per combo: {parameter binary, result binary}. A
// value without a binary form is not sent as a binary parameter. NULL goes
// through every combo.
func typeStep(c typeCase, combos [][2]bool) Step {
	msgs := []msg{parse("", "SELECT $1", c.oid), describeS("")}
	pass := func(in value, results []int16) {
		msgs = append(msgs, bindR("", "", results, in), execute("", 0))
	}
	format := func(binary bool) []int16 {
		if binary {
			return binResult
		}
		return textResult
	}
	for _, v := range c.vals {
		for _, f := range combos {
			switch {
			case !f[0]:
				pass(text(v.text), format(f[1]))
			case v.bin != nil:
				pass(bin(v.bin), format(f[1]))
			}
		}
	}
	for _, f := range combos {
		pass(value{binary: f[0]}, format(f[1]))
	}
	return ext(c.name, msgs...)
}

func textTypes() Script {
	const t = "ext_text_types_t"
	sc := Script{Name: "text_types", Steps: []Step{
		sql("setup", `CREATE TABLE `+t+` (id integer PRIMARY KEY, v varchar(5), c char(4), n name, b bytea, q "char");
INSERT INTO `+t+` VALUES (1, 'abc', 'ab', 'n1', '\x01', 'a'), (2, NULL, NULL, NULL, NULL, NULL), (3, '', '', '', '\x', 'z')`),
	}}
	for _, c := range typeCases {
		sc.Steps = append(sc.Steps, typeStep(c, [][2]bool{{false, false}}))
	}
	sc.Steps = append(sc.Steps,
		ext("columns with a type modifier",
			parse("", "SELECT id, v, c, n, b, q FROM "+t+" ORDER BY id"), describeS(""), bind("", ""), describeP(""), execute("", 0)),
		ext("a parameter compared with columns",
			parse("", "SELECT id FROM "+t+" WHERE v = $1 AND c = $2 AND n = $3"), describeS(""),
			bind("", "", text("abc"), text("ab"), text("n1")), execute("", 0)),
		ext("bad int4 text", parse("", "SELECT $1", 23), bind("", "", text("abc"))),
		ext("bad int4 text in a named portal", parse("", "SELECT $1", 23), bind("ext_text_types_p", "", text("12x"))),
		ext("empty int4 text", parse("", "SELECT $1", 23), bind("", "", text(""))),
		ext("quote in a bad bool text", parse("", "SELECT $1", 16), bind("", "", text("it's"))),
		ext("bad bytea text", parse("", "SELECT $1", 17), bind("", "", text(`\xzz`))),
		ext("int2 out of range", parse("", "SELECT $1", 21), bind("", "", text("32768"))),
		ext("second parameter is bad", parse("", "SELECT $1, $2", 25, 23), bind("", "", text("a"), text("b"))),
		ext("unknown relation name", parse("", "SELECT $1", 2205), bind("", "", text("ext_text_types_nope"))),
		sql("teardown", "DROP TABLE "+t),
	)
	return sc
}

func binaryTypes() Script {
	sc := Script{Name: "binary_types"}
	for _, c := range typeCases {
		sc.Steps = append(sc.Steps, typeStep(c, [][2]bool{{true, false}, {false, true}, {true, true}}))
	}
	sc.Steps = append(sc.Steps,
		ext("aclitem as text",
			parse("", "SELECT $1", 1033), describeS(""), bind("", "", text("postgres=r/postgres")), execute("", 0)),
		ext("aclitem as a binary parameter",
			parse("", "SELECT $1", 1033), bind("", "", bin(s("postgres=r/postgres")))),
		ext("aclitem as a binary result",
			parse("", "SELECT $1", 1033), bindR("", "", binResult, text("postgres=r/postgres")), execute("", 0)),
		ext("binary results of a table",
			parse("", "SELECT relname, relkind FROM pg_class WHERE oid = $1", 26), describeS(""),
			bindR("", "", binResult, bin(be32(1259))), describeP(""), execute("", 0)),
		ext("one text and one binary result column",
			parse("", "SELECT 'a'::text, 1::integer"), bindR("", "", []int16{0, 1}), describeP(""), execute("", 0)),
	)
	return sc
}

func binaryErrors() Script {
	return Script{"binary_errors", []Step{
		ext("int4 with three bytes", parse("", "SELECT $1", 23), bind("", "", bin([]byte{0, 0, 1}))),
		ext("int4 with five bytes", parse("", "SELECT $1", 23), bind("", "", bin([]byte{0, 0, 0, 1, 2}))),
		ext("second parameter has leftover bytes", parse("", "SELECT $1, $2", 25, 23), bind("", "", text("a"), bin([]byte{0, 0, 0, 1, 2}))),
		ext("bool with two bytes", parse("", "SELECT $1", 16), bind("", "", bin([]byte{1, 1}))),
		ext("empty int8", parse("", "SELECT $1", 20), bind("", "", bin(nil))),
		ext("invalid UTF-8 in a binary text value", parse("", "SELECT $1", 25), bind("", "", bin(s("a\xffb")))),
		ext("array of the wrong element type", parse("", "SELECT $1", 1007), bind("", "", bin(arr(25, 1, s("a"))))),
		ext("array with a short element", parse("", "SELECT $1", 1007), bind("", "", bin(arr(23, 1, be16(1))))),
		ext("binary parameter in a named portal", parse("", "SELECT $1", 23), bind("ext_binary_errors_p", "", bin([]byte{1}))),
	}}
}

func suspend() Script {
	const t, w = "ext_suspend_t", "ext_suspend_w" // w takes the INSERTs
	const q = "SELECT a FROM " + t + " ORDER BY a"
	const all = math.MaxUint32 // -1 as an int32: all rows
	return Script{"suspend", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY); INSERT INTO "+t+" VALUES (1), (2), (3), (4), (5); CREATE TABLE "+w+" (a integer PRIMARY KEY, b text)"),
		ext("prepare", parse("ext_suspend_s", q), parse("ext_suspend_r", "INSERT INTO "+w+" VALUES ($1, 'x'), ($2, 'y') RETURNING a"),
			parse("ext_suspend_i", "INSERT INTO "+w+" VALUES ($1, 'z')")),
		ext("limit below the row count",
			bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 2), execute("ext_suspend_p", 2), execute("ext_suspend_p", 2)),
		ext("limit equal to the row count",
			bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 5), execute("ext_suspend_p", 5)),
		ext("limit above the row count", bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 10)),
		ext("a negative limit means all rows", bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", all)),
		ext("Execute after completion",
			bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 0), execute("ext_suspend_p", 0), execute("ext_suspend_p", 1)),
		ext("Describe a suspended portal",
			bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 1), describeP("ext_suspend_p"), execute("ext_suspend_p", 1)),
		ext("RETURNING with a limit",
			bind("ext_suspend_p", "ext_suspend_r", text("10"), text("11")),
			execute("ext_suspend_p", 1), execute("ext_suspend_p", 1), execute("ext_suspend_p", 1)),
		sql("both rows were inserted", "SELECT a, b FROM "+w+" ORDER BY a"),
		ext("a statement without rows ignores the limit", bind("ext_suspend_p", "ext_suspend_i", text("20")), execute("ext_suspend_p", 1)),
		ext("a portal without rows cannot run again", bind("ext_suspend_p", "ext_suspend_i", text("21")), execute("ext_suspend_p", 1), execute("ext_suspend_p", 1)),
		ext("a suspended portal ends with the transaction", bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 2)),
		ext("the portal is gone after Sync", execute("ext_suspend_p", 2)),
		sql("begin", "BEGIN"),
		ext("a suspended portal in a block", bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 2)),
		ext("it survives Sync in a block", execute("ext_suspend_p", 2), execute("ext_suspend_p", 5)),
		sql("commit", "COMMIT"),
		flush("Flush after Bind and the first fetch", 4, bind("ext_suspend_p", "ext_suspend_s"), execute("ext_suspend_p", 2)),
		flush("Flush after the second fetch", 3, execute("ext_suspend_p", 2)),
		ext("the last fetch", execute("ext_suspend_p", 5)),
		sql("teardown", "DROP TABLE "+t+", "+w),
	}}
}

func tx() Script {
	const t = "ext_tx_t"
	const p = "ext_tx_"
	ins := func(a string) []msg { return []msg{bind("", p+"ins", text(a)), execute("", 0)} }
	return Script{"tx", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY); INSERT INTO "+t+" VALUES (1)"),
		ext("prepare", parse(p+"s", "SELECT a FROM "+t+" ORDER BY a"), parse(p+"ins", "INSERT INTO "+t+" VALUES ($1)")),
		sql("begin", "BEGIN"),
		ext("Bind in a block", bind(p+"p", p+"s")),
		sql("commit", "COMMIT"),
		ext("the portal is gone after COMMIT", execute(p+"p", 0)),
		ext("the statement survives COMMIT", bind("", p+"s"), execute("", 0)),

		sql("begin a block that fails", "BEGIN"),
		ext("two portals in the block", bind(p+"p", p+"s"), bind(p+"p2", p+"s")),
		sql("error in the block", "SELECT 1/0"),
		ext("Execute in a failed transaction", execute(p+"p", 0)),
		ext("Describe a portal in a failed transaction", describeP(p+"p")),
		ext("Describe a statement with rows in a failed transaction", describeS(p+"s")),
		ext("Describe a statement without rows in a failed transaction", describeS(p+"ins")),
		ext("Parse in a failed transaction", parse("", "SELECT 2")),
		ext("Bind in a failed transaction", bind("", p+"s")),
		ext("Close in a failed transaction", closeP(p+"p")),
		ext("ROLLBACK through the extended protocol", parse("", "ROLLBACK"), bind("", ""), execute("", 0)),
		ext("the other portal is gone after ROLLBACK", execute(p+"p2", 0)),

		sql("begin again", "BEGIN"),
		sql("error again", "SELECT 1/0"),
		ext("COMMIT of a failed transaction through the extended protocol", parse("", "COMMIT"), bind("", ""), execute("", 0)),

		sql("begin before COMMIT", "BEGIN"),
		ext("COMMIT through the extended protocol", parse("", "COMMIT"), bind("", ""), execute("", 0)),
		ext("BEGIN through the extended protocol", parse("", "BEGIN"), bind("", ""), execute("", 0)),
		ext("insert in the block", ins("2")...),
		ext("COMMIT ends the block", parse("", "COMMIT"), bind("", ""), execute("", 0)),
		sql("begin before ROLLBACK", "BEGIN"),
		ext("insert and error", append(ins("3"), parse("", "SELECT 1/0"), bind("", ""), execute("", 0))...),
		sql("rollback", "ROLLBACK"),
		sql("rows", "SELECT a FROM "+t+" ORDER BY a"),
		sql("teardown", "DROP TABLE "+t),
	}}
}

func pipeline() Script {
	const t = "ext_pipeline_t"
	const p = "ext_pipeline_"
	insert := func(a, b string) []msg { return []msg{bind("", p+"i", text(a), text(b)), execute("", 0)} }
	dup := []msg{bind("", p+"dup"), execute("", 0)}
	count := "SELECT a, b FROM " + t + " ORDER BY a"
	return Script{"pipeline", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY, b text NOT NULL)"),
		ext("prepare", parse(p+"i", "INSERT INTO "+t+" VALUES ($1, $2)"), parse(p+"dup", "INSERT INTO "+t+" VALUES (1, 'dup')")),
		ext("two inserts and a failing third", append(append(insert("1", "one"), insert("2", "two")...), dup...)...),
		sql("nothing was inserted", count),
		ext("two inserts commit at Sync", append(insert("1", "one"), insert("2", "two")...)...),
		sql("both rows are there", count),
		ext("BEGIN inside a pipeline", append([]msg{parse("", "BEGIN"), bind("", ""), execute("", 0)}, insert("3", "three")...)...),
		ext("a second Sync inside the block", insert("4", "four")...),
		sql("rollback", "ROLLBACK"),
		sql("only the first group was committed", count),
		{Name: "two Syncs in one step", Syncs: 2, Send: append(append(insert("5", "five"), &pgproto3.Sync{}),
			append(insert("6", "six"), &pgproto3.Sync{})...)},
		{Name: "the second group fails alone", Syncs: 2, Send: append(append(insert("7", "seven"), &pgproto3.Sync{}),
			append(dup, &pgproto3.Sync{})...)},
		sql("rows of the groups that committed", count),
		flush("Flush after the first statement", 4, parse("", "SELECT $1::text", 25), bind("", "", text("a")), execute("", 0)),
		flush("Flush after the second statement", 3, bind("", "", text("b")), execute("", 0)),
		ext("the third statement and Sync", bind("", "", text("c")), execute("", 0)),
		ext("VACUUM alone", parse("", "VACUUM "+t), bind("", ""), execute("", 0)),
		ext("VACUUM as the second statement", parse("", "SELECT 1"), bind("", ""), execute("", 0), parse("", "VACUUM "+t), bind("", ""), execute("", 0)),
		sql("teardown", "DROP TABLE "+t),
	}}
}

func empty() Script {
	const p = "ext_empty_"
	return Script{"empty", []Step{
		ext("empty string", parse("", ""), describeS(""), bind("", ""), describeP(""), execute("", 0)),
		ext("blank, comment and semicolon",
			parse(p+"blank", "  "), parse(p+"comment", "-- nothing"), parse(p+"semi", ";"),
			describeS(p+"blank"), describeS(p+"comment"), describeS(p+"semi")),
		ext("execute them", bind("", p+"blank"), execute("", 0), bind("", p+"comment"), execute("", 1), bind(p+"p", p+"semi"), execute(p+"p", 0), execute(p+"p", 0)),
	}}
}

func utility() Script {
	const t = "ext_utility_t"
	const p = "ext_utility_"
	run := func(sql string) []msg {
		return []msg{parse("", sql), describeS(""), bind("", ""), describeP(""), execute("", 0)}
	}
	return Script{"utility", []Step{
		ext("SET", run("SET application_name = 'ext_utility'")...),
		ext("SHOW", run("SHOW application_name")...),
		ext("RESET", run("RESET application_name")...),
		ext("SET LOCAL outside a block", run("SET LOCAL application_name = 'x'")...),
		ext("CREATE TABLE", run("CREATE TABLE "+t+" (a integer PRIMARY KEY, b text)")...),
		ext("INSERT", parse(p+"i", "INSERT INTO "+t+" VALUES ($1, $2)"), bind("", p+"i", text("1"), text("one")), execute("", 0)),
		ext("ALTER TABLE", run("ALTER TABLE "+t+" ADD COLUMN c text")...),
		ext("TRUNCATE", run("TRUNCATE "+t)...),
		ext("CREATE and DROP INDEX", append(run("CREATE INDEX "+p+"x ON "+t+" (b)"), run("DROP INDEX "+p+"x")...)...),
		ext("DROP TABLE", run("DROP TABLE "+t)...),
	}}
}

func limitParam() Script {
	const t = "ext_limit_param_t"
	const p = "ext_limit_param_"
	const q = "SELECT a FROM " + t + " ORDER BY a LIMIT $1 OFFSET $2"
	show := func(v value) string {
		if v.data == nil {
			return "NULL"
		}
		return string(v.data)
	}
	run := func(limit, offset value) Step {
		return ext("LIMIT "+show(limit)+" OFFSET "+show(offset), bind("", p+"s", limit, offset), execute("", 0))
	}
	return Script{"limit_param", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY); INSERT INTO "+t+" VALUES (1), (2), (3), (4), (5)"),
		ext("prepare", parse(p+"s", q), describeS(p+"s")),
		run(text("2"), text("1")),
		run(null, text("3")),
		run(text("2"), null),
		run(null, null),
		run(text("0"), text("0")),
		run(text("100"), text("0")),
		run(text("2"), text("100")),
		ext("binary int8 parameters", bind("", p+"s", bin(be64(2)), bin(be64(1))), execute("", 0)),
		run(text("-1"), text("0")),
		run(text("0"), text("-1")),
		run(text("-1"), text("-1")),
		run(text("abc"), text("0")),
		ext("LIMIT alone", parse("", "SELECT a FROM "+t+" ORDER BY a LIMIT $1"), describeS(""), bind("", "", text("3")), execute("", 0)),
		ext("FETCH FIRST", parse("", "SELECT a FROM "+t+" ORDER BY a FETCH FIRST $1 ROWS ONLY"), describeS(""), bind("", "", text("2")), execute("", 0)),
		ext("WITH TIES", parse("ext_limit_param_ties", "SELECT a / 2 AS h FROM "+t+" ORDER BY h FETCH FIRST $1 ROWS WITH TIES"),
			bind("", "ext_limit_param_ties", text("2")), execute("", 0)),
		ext("WITH TIES and a negative count", bind("", "ext_limit_param_ties", text("-1")), execute("", 0)),
		sql("teardown", "DROP TABLE "+t),
	}}
}

func dmlErrors() Script {
	const p = "ext_dml_errors_"
	const t, parent = p + "t", p + "p"
	row := func(a, b, c, d value) []msg { return []msg{bind("", p+"i", a, b, c, d), execute("", 0)} }
	upd := func(a, b, c, d value) []msg { return []msg{bind("", p+"u", a, b, c, d), execute("", 0)} }
	return Script{"dml_errors", []Step{
		sql("setup", "CREATE TABLE "+parent+" (id integer PRIMARY KEY); "+
			"CREATE TABLE "+t+" (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0), p integer REFERENCES "+parent+" (id)); "+
			"INSERT INTO "+parent+" VALUES (1), (2); INSERT INTO "+t+" VALUES (1, 'x', 1, 1)"),
		ext("prepare",
			parse(p+"i", "INSERT INTO "+t+" VALUES ($1, $2, $3, $4)"),
			parse(p+"u", "UPDATE "+t+" SET b = $2, c = $3, p = $4 WHERE a = $1"),
			parse(p+"k", "UPDATE "+t+" SET a = $2 WHERE a = $1"),
			parse(p+"d", "DELETE FROM "+parent+" WHERE id = $1"),
			parse(p+"s", "INSERT INTO "+t+" SELECT a + $1, b, c, p FROM "+t),
			parse(p+"c", "INSERT INTO "+t+" VALUES ($1, $2, $3, $4) ON CONFLICT (a) DO UPDATE SET c = $5")),
		ext("insert", row(text("2"), text("y"), text("2"), text("2"))...),
		ext("INSERT NOT NULL", row(text("3"), null, text("1"), text("1"))...),
		ext("INSERT CHECK", row(text("3"), text("z"), text("0"), text("1"))...),
		ext("INSERT UNIQUE", row(text("1"), text("z"), text("1"), text("1"))...),
		ext("INSERT FOREIGN KEY", row(text("3"), text("z"), text("1"), text("99"))...),
		ext("UPDATE NOT NULL", upd(text("1"), null, text("1"), text("1"))...),
		ext("UPDATE CHECK", upd(text("1"), text("x"), text("0"), text("1"))...),
		ext("UPDATE FOREIGN KEY", upd(text("1"), text("x"), text("1"), text("99"))...),
		ext("UPDATE UNIQUE", bind("", p+"k", text("2"), text("1")), execute("", 0)),
		ext("DELETE of a referenced row", bind("", p+"d", text("1")), execute("", 0)),
		ext("INSERT SELECT", bind("", p+"s", text("0")), execute("", 0)),
		ext("ON CONFLICT DO UPDATE CHECK", bind("", p+"c", text("1"), text("x"), text("1"), text("1"), text("0")), execute("", 0)),
		sql("rows after the errors", "SELECT a, b, c, p FROM "+t+" ORDER BY a"),
		sql("teardown", "DROP TABLE "+t+", "+parent),
	}}
}

func replan() Script {
	const t = "ext_replan_t"
	const p = "ext_replan_"
	return Script{"replan", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY, b text); INSERT INTO "+t+" VALUES (1, 'one')"),
		ext("prepare",
			parse(p+"s", "SELECT a, b FROM "+t+" WHERE a > $1"), describeS(p+"s"),
			parse(p+"star", "SELECT * FROM "+t),
			parse(p+"i", "INSERT INTO "+t+" (a, b) VALUES ($1, $2)")),
		ext("execute before the change", bind("", p+"s", text("0")), execute("", 0)),
		sql("change the type of a column", "ALTER TABLE "+t+" ALTER COLUMN b TYPE varchar(10)"),
		ext("Bind after the change", bind("", p+"s", text("0")), execute("", 0)),
		ext("Describe after the change", describeS(p+"s")),
		ext("a statement without rows still runs", bind("", p+"i", text("2"), text("two")), execute("", 0)),
		ext("parse again after Close", closeS(p+"s"), parse(p+"s", "SELECT a, b FROM "+t+" WHERE a > $1"), describeS(p+"s"),
			bind("", p+"s", text("0")), execute("", 0)),
		sql("add a column", "ALTER TABLE "+t+" ADD COLUMN c integer"),
		ext("Bind after a column was added", bind("", p+"star"), execute("", 0)),
		sql("teardown", "DROP TABLE "+t),
	}}
}

// copyIn: after a step that starts a COPY FROM STDIN and counts the
// CopyInResponse among its replies, the next step sends the CopyData, CopyDone
// or CopyFail. Steps that send a Query after a failed COPY read up to its
// ReadyForQuery.
func copyIn() Script {
	const p = "ext_copy_in_"
	const t = p + "t"
	const start = "COPY " + t + " FROM STDIN"
	// startExt binds the prepared COPY into the unnamed portal and executes it.
	startExt := func(name string) Step {
		return flush(name, 2, bind("", p+"s"), execute("", 0))
	}
	return Script{"copy_in", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY, b text, c integer)"),
		flush("COPY FROM STDIN", 1, query(start)),
		{Name: "CopyData split in the middle of lines and escapes", Send: []msg{
			copyData("1\tone\t1"), copyData("0\n2\ttw"), copyData("o\t\\N\n3\tth\\"),
			copyData("ty\t30\n"), copyData("\\.\n"), copyDone()}},
		sql("rows after COPY", "SELECT a, b, c FROM "+t+" ORDER BY a"),
		flush("COPY FROM STDIN with a column list", 1, query("COPY "+t+" (a, b) FROM STDIN")),
		{Name: "CopyData for the column list", Send: []msg{copyData("4\tfour\n"), copyDone()}},
		flush("COPY FROM STDIN before CopyFail", 1, query(start)),
		{Name: "CopyFail", Send: []msg{copyData("5\tfive\t50\n"), copyFail("client gave up")}},
		sql("rows after CopyFail", "SELECT count(*) FROM "+t),
		flush("COPY FROM STDIN before a data error", 1, query(start)),
		{Name: "data error", Send: []msg{
			copyData("5\tfive\t50\n"), copyData("x\toops\t1\n"), copyData("6\tsix\t60\n"), copyDone()}},
		{Name: "CopyData, CopyDone and CopyFail after a failed COPY", Send: []msg{
			copyData("7\tseven\t70\n"), copyDone(), copyFail("late"), query("SELECT count(*) FROM " + t)}},
		flush("COPY FROM STDIN before Sync and Flush", 1, query(start)),
		{Name: "Sync and Flush during COPY IN", Send: []msg{
			sync(), flushMsg(), copyData("8\teight\t80\n"), sync(), flushMsg(), copyDone()}},
		ext("prepare an extended COPY FROM", parse(p+"s", start), describeS(p+"s")),
		flush("extended COPY FROM", 6, parse("", start), describeS(""), bind("", ""), describeP(""), execute("", 0)),
		{Name: "extended CopyData and CopyDone", Send: []msg{copyData("9\tnine\t90\n"), copyDone(), sync()}},
		startExt("extended COPY FROM before Sync and Flush"),
		{Name: "extended Sync and Flush during COPY IN", Send: []msg{
			sync(), flushMsg(), copyData("10\tten\t100\n"), sync(), flushMsg(), copyDone(), sync()}},
		startExt("extended COPY FROM before CopyFail"),
		{Name: "extended CopyFail", Send: []msg{copyData("11\televen\t110\n"), copyFail("client gave up"), sync()}},
		startExt("extended COPY FROM before a data error"),
		{Name: "extended data error", Send: []msg{copyData("x\toops\t1\n"), copyDone(), sync()}},
		sql("rows after the extended COPYs", "SELECT a, b, c FROM "+t+" ORDER BY a"),
		sql("begin", "BEGIN"),
		sql("fail the block", "SELECT 1 / 0"),
		sql("COPY FROM STDIN in a failed block", start),
		ext("extended COPY FROM in a failed block", bind("", p+"s"), execute("", 0)),
		ext("Parse of COPY FROM in a failed block", parse("", start)),
		sql("rollback", "ROLLBACK"),
		sql("teardown", "DROP TABLE "+t),
	}}
}

func copyOut() Script {
	const p = "ext_copy_out_"
	const t = p + "t"
	const all = "COPY " + t + " TO STDOUT"
	const failing = "COPY (SELECT 10 / (a - 2) FROM " + t + " ORDER BY a) TO STDOUT"
	return Script{"copy_out", []Step{
		sql("setup", "CREATE TABLE "+t+" (a integer PRIMARY KEY, b text, c text); "+
			`INSERT INTO `+t+` VALUES (1, 'one', NULL), (2, E'tab\there', 'x'), (3, E'new\nline', E'back\\slash'), (4, 'ünï', 'four')`),
		sql("COPY TO STDOUT", all),
		sql("COPY TO STDOUT with a column list", "COPY "+t+" (c, a) TO STDOUT"),
		sql("COPY of a query", "COPY (SELECT a, b FROM "+t+" WHERE a > 1 ORDER BY a) TO STDOUT"),
		ext("extended COPY TO", parse(p+"s", all), describeS(p+"s"), bind("", p+"s"), describeP(""), execute("", 0)),
		ext("Execute of COPY TO with a row limit", bind("", p+"s"), execute("", 2)),
		ext("extended COPY of a query", parse("", "COPY (SELECT a FROM "+t+" ORDER BY a) TO STDOUT"), bind("", ""), execute("", 0)),
		sql("error in the query of a COPY", failing),
		ext("extended error in the query of a COPY", parse("", failing), bind("", ""), execute("", 0)),
		sql("teardown", "DROP TABLE "+t),
	}}
}
