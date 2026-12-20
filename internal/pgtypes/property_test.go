package pgtypes

import (
	"bytes"
	"cmp"
	"math"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// Property tests: generated values, fixed seeds.

const propRuns = 400

func newRand(seed uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15)) }

func genFloat(r *rand.Rand, single bool) Datum {
	var f float64
	switch r.IntN(8) {
	case 0:
		f = [...]float64{0, math.Copysign(0, -1), math.Inf(1), math.Inf(-1), 1, -1, 5e-324, 1e-310, math.MaxFloat64, 3.4028234663852886e38, 1e-45}[r.IntN(11)]
	case 1:
		return "NaN"
	case 2:
		f = float64(r.IntN(2001) - 1000)
	case 3:
		f = r.NormFloat64() * math.Pow(10, float64(r.IntN(30)-15))
	default:
		f = math.Float64frombits(r.Uint64())
	}
	if single {
		f = float64(float32(f))
	}
	if math.IsNaN(f) {
		return "NaN"
	}
	return f
}

// genNumeric returns the stored text of a random numeric: NaN, an infinity, or a value with 0 to
// 45 digits before and after the point, sometimes runs of 0000 and 9999 or trailing zeros.
func genNumeric(r *rand.Rand) Datum {
	if r.IntN(12) == 0 {
		return [...]string{"NaN", "Infinity", "-Infinity"}[r.IntN(3)]
	}
	digits := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			switch r.IntN(6) {
			case 0:
				b[i] = '0'
			case 1:
				b[i] = '9'
			default:
				b[i] = byte('0' + r.IntN(10))
			}
		}
		return string(b)
	}
	s := digits(r.IntN(46))
	if s == "" {
		s = "0"
	}
	if f := r.IntN(46); f > 0 {
		s += "." + digits(f)
		if r.IntN(4) == 0 {
			s += strings.Repeat("0", r.IntN(9))
		}
	}
	if r.IntN(2) == 0 {
		s = "-" + s
	}
	v, err := pgnum.Parse(s)
	if err != nil {
		panic(err)
	}
	return v.String()
}

const textAlphabet = "abcXYZ019 \t\"\\{},'%_-eE.\n"

func genText(r *rand.Rand, maxBytes int) string {
	var sb strings.Builder
	for n := r.IntN(12); n > 0; n-- {
		var c rune
		switch r.IntN(10) {
		case 0:
			c = rune(0x80 + r.IntN(0x7000))
			if c >= 0xd800 && c < 0xe000 {
				c = 'é'
			}
		case 1:
			c = 0x1F600 + rune(r.IntN(50))
		default:
			c = rune(textAlphabet[r.IntN(len(textAlphabet))])
		}
		if sb.Len()+utf8.RuneLen(c) > maxBytes {
			break
		}
		sb.WriteRune(c)
	}
	s := sb.String()
	if r.IntN(10) == 0 {
		s = [...]string{"", "NULL", "null", " ", "{}", "\\", "\"", "a  "}[r.IntN(8)]
	}
	return s
}

func genBytes(r *rand.Rand) []byte {
	b := make([]byte, r.IntN(20))
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// genDate returns the stored form of a random date: either infinity, or a day in the range of date,
// mostly near 2000-01-01.
func genDate(r *rand.Rand) Datum {
	switch r.IntN(10) {
	case 0:
		return int64(pgdt.DateInfinity)
	case 1:
		return int64(pgdt.DateMinusInfinity)
	}
	lo, hi := int64(pgdt.DateTimeMinJulian-pgdt.PostgresEpochJDate), int64(pgdt.DateEndJulian-pgdt.PostgresEpochJDate-1)
	if r.IntN(2) == 0 {
		return lo + r.Int64N(hi-lo+1)
	}
	return int64(r.IntN(200000) - 100000)
}

// genTimestamp returns the stored form of a random timestamp or timestamptz: either infinity, or a
// microsecond count in the range of the type, mostly near 2000-01-01.
func genTimestamp(r *rand.Rand) Datum {
	switch r.IntN(10) {
	case 0:
		return int64(pgdt.TimestampInfinity)
	case 1:
		return int64(pgdt.TimestampMinusInfinity)
	}
	if r.IntN(2) == 0 {
		return pgdt.MinTimestamp + int64(r.Uint64N(uint64(pgdt.EndTimestamp)+uint64(-pgdt.MinTimestamp))) // wraps back into range
	}
	return r.Int64N(2*200*365*pgdt.UsecsPerDay) - 200*365*pgdt.UsecsPerDay
}

// genTime returns the stored form of a random time: 0 to 24 hours, with the ends and whole seconds
// over-represented.
func genTime(r *rand.Rand) Datum {
	switch r.IntN(8) {
	case 0:
		return int64(0)
	case 1:
		return int64(pgdt.UsecsPerDay)
	case 2:
		return r.Int64N(pgdt.SecsPerDay) * pgdt.UsecsPerSec
	}
	return r.Int64N(pgdt.UsecsPerDay + 1)
}

// genTimetz returns the stored form of a random timetz: a time and a zone, mostly within 16 hours and of
// whole minutes, sometimes of seconds and sometimes anywhere in the range of int32, which AT TIME ZONE can store.
func genTimetz(r *rand.Rand) Datum {
	zone := int32(r.IntN(2*pgdt.TzDispLimit-1) - (pgdt.TzDispLimit - 1))
	if r.IntN(4) == 0 {
		zone = int32(r.Uint32())
	}
	switch r.IntN(3) {
	case 0:
		zone = zone / 60 * 60
	case 1:
		zone = zone / 3600 * 3600
	}
	return pgdt.TimeTzPack(genTime(r).(int64), zone)
}

// genInterval returns the stored form of a random interval: either an infinity, or three fields that are
// small, large or at the edges of their int ranges.
func genInterval(r *rand.Rand) Datum {
	switch r.IntN(12) {
	case 0:
		return pgdt.IntervalSend(pgdt.IntervalNoEnd)
	case 1:
		return pgdt.IntervalSend(pgdt.IntervalNoBegin)
	}
	field := func(small int64, lo, hi int64) int64 {
		switch r.IntN(6) {
		case 0:
			return 0
		case 1:
			return lo
		case 2:
			return hi
		case 3:
			return lo + int64(r.Uint64N(uint64(hi-lo)+1))
		}
		return r.Int64N(2*small+1) - small
	}
	span := pgdt.Interval{
		Time:  field(100*pgdt.UsecsPerHour, math.MinInt64+1, math.MaxInt64), // -2562047788:00:54.775808 cannot be read back
		Day:   int32(field(1000, math.MinInt32, math.MaxInt32)),
		Month: int32(field(1000, math.MinInt32, math.MaxInt32)),
	}
	if span.NotFinite() {
		span.Month--
	}
	return pgdt.IntervalSend(span)
}

// genScalar returns a stored value of the named scalar type.
func genScalar(r *rand.Rand, name string) Datum {
	switch name {
	case "bool":
		return int64(r.IntN(2))
	case "int2":
		return int64(int16(r.Uint32() >> uint(r.IntN(17))))
	case "int4":
		return int64(int32(r.Uint32() >> uint(r.IntN(33))))
	case "int8":
		return int64(r.Uint64() >> uint(r.IntN(65)))
	case "oid", "xid", "cid", "regproc", "regprocedure", "regoper", "regoperator", "regclass", "regtype", "regnamespace", "regrole", "regcollation", "regconfig", "regdictionary":
		return int64(r.Uint32() >> uint(r.IntN(33)))
	case "float4":
		return genFloat(r, true)
	case "float8":
		return genFloat(r, false)
	case "numeric":
		return genNumeric(r)
	case "date":
		return genDate(r)
	case "timestamp", "timestamptz":
		return genTimestamp(r)
	case "interval":
		return genInterval(r)
	case "time":
		return genTime(r)
	case "timetz":
		return genTimetz(r)
	case "text", "varchar", "bpchar":
		return genText(r, 40)
	case "name":
		return genText(r, 63)
	case "char":
		if r.IntN(8) == 0 {
			return ""
		}
		if c := byte(r.Uint32()); c != 0 {
			return string([]byte{c})
		}
		return ""
	case "bytea":
		return genBytes(r)
	case "uuid":
		b := make([]byte, UUIDLen)
		for i := range b {
			b[i] = byte(r.Uint32())
		}
		return b
	}
	panic("no generator for " + name)
}

// elemNames maps the element OID of the supported array types to a test type name.
var elemNames = map[uint32]string{
	pgoid.TEXTOID: "text", pgoid.NAMEOID: "name", pgoid.OIDOID: "oid",
	pgoid.CHAROID: "char", pgoid.INT2OID: "int2", pgoid.INT4OID: "int4", pgoid.FLOAT4OID: "float4",
	pgoid.INT8OID: "int8", pgoid.BOOLOID: "bool", pgoid.FLOAT8OID: "float8", pgoid.VARCHAROID: "varchar",
	pgoid.BPCHAROID: "bpchar", pgoid.NUMERICOID: "numeric", pgoid.BYTEAOID: "bytea", pgoid.DATEOID: "date",
	pgoid.TIMEOID: "time", pgoid.TIMESTAMPOID: "timestamp", pgoid.TIMESTAMPTZOID: "timestamptz",
	pgoid.TIMETZOID: "timetz", pgoid.INTERVALOID: "interval", pgoid.UUIDOID: "uuid",
}

func classOfOID(oid uint32) ElemClass {
	t, _ := Lookup(oid)
	return ElemClassOf(t.Storage())
}

// genArray returns an array of 0 to 3 dimensions.
func genArray(r *rand.Rand, elemOID uint32) *Array {
	a := &Array{ElemOID: elemOID, Class: classOfOID(elemOID)}
	nd := r.IntN(4)
	n := 1
	for i := 0; i < nd; i++ {
		d := int32(1 + r.IntN(3))
		lb := int32(1)
		if r.IntN(3) == 0 {
			lb = int32(r.IntN(2001) - 1000)
		}
		a.Dims, a.Lbounds = append(a.Dims, d), append(a.Lbounds, lb)
		n *= int(d)
	}
	if nd == 0 {
		return a
	}
	nullp := r.IntN(3)
	for i := 0; i < n; i++ {
		if nullp == 0 && r.IntN(3) == 0 {
			a.Elems = append(a.Elems, nil)
			continue
		}
		a.Elems = append(a.Elems, genScalar(r, elemNames[elemOID]))
	}
	return a
}

func genVector(r *rand.Rand, elemOID uint32) *Array {
	a := &Array{ElemOID: elemOID, Class: ClassInteger, Dims: []int32{int32(r.IntN(6))}, Lbounds: []int32{0}}
	for i := int32(0); i < a.Dims[0]; i++ {
		if elemOID == pgoid.OIDOID {
			a.Elems = append(a.Elems, genScalar(r, "oid"))
		} else {
			a.Elems = append(a.Elems, genScalar(r, "int2"))
		}
	}
	return a
}

// gen returns a stored value of any registered test type.
func gen(t testing.TB, r *rand.Rand, name string) Datum {
	var a *Array
	encode := EncodeArray
	switch name {
	case "oidvector":
		a, encode = genVector(r, pgoid.OIDOID), encodeVector
	case "int2vector":
		a, encode = genVector(r, pgoid.INT2OID), encodeVector
	case "_text":
		a = genArray(r, pgoid.TEXTOID)
	case "_name":
		a = genArray(r, pgoid.NAMEOID)
	case "_oid":
		a = genArray(r, pgoid.OIDOID)
	case "_char":
		a = genArray(r, pgoid.CHAROID)
	case "_int2":
		a = genArray(r, pgoid.INT2OID)
	case "_int4":
		a = genArray(r, pgoid.INT4OID)
	case "_float4":
		a = genArray(r, pgoid.FLOAT4OID)
	default:
		return genScalar(r, name)
	}
	b, err := encode(a)
	if err != nil {
		t.Fatalf("EncodeArray(%+v): %v", a, err)
	}
	return b
}

// wide reports whether d is a timetz with a zone that neither timetz_in nor timetz_recv accepts.
func wide(name string, d Datum) bool {
	if name != "timetz" {
		return false
	}
	_, zone, _ := pgdt.TimeTzUnpack(d.([]byte))
	return zone <= -pgdt.TzDispLimit || zone >= pgdt.TzDispLimit
}

// TestPropertyRoundTrip: Recv(Send(d)) == d and In(Out(d)) == d, for every type, with the default
// settings and with extra_float_digits 3 (the shortest-digits path).
func TestPropertyRoundTrip(t *testing.T) {
	for _, tt := range testTypes {
		t.Run(tt.name, func(t *testing.T) {
			ty := typeOf(t, tt.name)
			r := newRand(uint64(tt.oid))
			for i := 0; i < propRuns; i++ {
				d := gen(t, r, tt.name)
				env := DefaultEnv()
				if i%2 == 1 {
					env = &Env{ExtraFloatDigits: 3, ByteaOutput: "escape"}
				}
				s, err := ty.Out(d, env)
				if err != nil {
					t.Fatalf("Out(%#v): %v", d, err)
				}
				if wide(tt.name, d) {
					continue // timetz_in and timetz_recv reject a zone beyond 16 hours that timetz_out prints
				}
				if back, err := ty.In(s, -1, env); err != nil {
					if nl, ok := err.(*NameLookup); ok && strings.HasPrefix(tt.name, "reg") {
						t.Fatalf("In(Out(%#v)) = %q needs a name lookup: %v", d, s, nl)
					}
					t.Fatalf("In(Out(%#v)) = In(%q): %v", d, s, err)
				} else if !sameDatum(back, d) {
					t.Fatalf("In(Out(%#v)) = In(%q) = %#v", d, s, back)
				}
				b, err := ty.Send(d, env)
				if err != nil {
					t.Fatalf("Send(%#v): %v", d, err)
				}
				if a, ok := d.([]byte); ok && strings.HasSuffix(tt.name, "vector") && len(a) == 6+8 {
					// PostgreSQL's oidvectorrecv and int2vectorrecv reject an empty vector
					// ("invalid oidvector data"), as testdata/recv.tsv records.
					continue
				}
				if back, err := ty.Recv(b, -1, env); err != nil {
					t.Fatalf("Recv(Send(%#v)) = Recv(%x): %v", d, b, err)
				} else if !sameDatum(back, d) {
					t.Fatalf("Recv(Send(%#v)) = Recv(%x) = %#v", d, b, back)
				}
			}
		})
	}
}

// TestPropertyArrayCodec: DecodeArray(EncodeArray(a)) is a, and re-encoding gives the same bytes.
func TestPropertyArrayCodec(t *testing.T) {
	r := newRand(77)
	for oid := range elemNames {
		for i := 0; i < propRuns; i++ {
			a := genArray(r, oid)
			b, err := EncodeArray(a)
			if err != nil {
				t.Fatalf("EncodeArray(%+v): %v", a, err)
			}
			back, err := DecodeArray(b)
			if err != nil {
				t.Fatalf("DecodeArray(%x) of %+v: %v", b, a, err)
			}
			if !sameArray(a, back) {
				t.Fatalf("DecodeArray(EncodeArray(%+v)) = %+v", a, back)
			}
			if b2, err := EncodeArray(back); err != nil || !bytes.Equal(b, b2) {
				t.Fatalf("re-encoding %+v: %x, %v; first %x", back, b2, err, b)
			}
		}
	}
}

func sameArray(a, b *Array) bool {
	if a.ElemOID != b.ElemOID || a.Class != b.Class || len(a.Dims) != len(b.Dims) || len(a.Lbounds) != len(b.Lbounds) || len(a.Elems) != len(b.Elems) {
		return false
	}
	for i := range a.Dims {
		if a.Dims[i] != b.Dims[i] || a.Lbounds[i] != b.Lbounds[i] {
			return false
		}
	}
	for i := range a.Elems {
		if !sameDatum(a.Elems[i], b.Elems[i]) {
			return false
		}
	}
	return true
}

// refCmp is PostgreSQL's comparison function of the type, in Go: btint4cmp and its kin, float8
// ordering with NaN largest, C-collation text order, byteacmp, bpcharcmp.
func refCmp(name string, a, b Datum) int {
	switch x := a.(type) {
	case int64:
		y := b.(int64)
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	case float64, string:
		if name == "float4" || name == "float8" {
			return cmpFloat(a, b)
		}
		if name == "bpchar" {
			return strings.Compare(strings.TrimRight(a.(string), " "), strings.TrimRight(b.(string), " "))
		}
		return strings.Compare(a.(string), b.(string))
	case []byte:
		if name == "timetz" {
			return timetzRef(x, b.([]byte))
		}
		return bytes.Compare(x, b.([]byte))
	}
	panic("refCmp")
}

// timetzRef is timetz_cmp_internal (date.c:2508): by the instant, then by the zone.
func timetzRef(a, b []byte) int {
	ta, za, _ := pgdt.TimeTzUnpack(a)
	tb, zb, _ := pgdt.TimeTzUnpack(b)
	if x, y := ta+int64(za)*pgdt.UsecsPerSec, tb+int64(zb)*pgdt.UsecsPerSec; x != y {
		return cmp.Compare(x, y)
	}
	return cmp.Compare(za, zb)
}

// cmpFloat orders float datums: NaN (the string) is largest and equal to itself, -0 equals 0.
func cmpFloat(a, b Datum) int {
	_, an := a.(string)
	_, bn := b.(string)
	switch {
	case an && bn:
		return 0
	case an:
		return 1
	case bn:
		return -1
	}
	x, y := a.(float64), b.(float64)
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// TestPropertySQLiteOrder: for every Native and NativeRTrim type, SQLite's comparison of the stored
// values is the comparison function of PostgreSQL.
func TestPropertySQLiteOrder(t *testing.T) {
	for _, tt := range testTypes {
		ty := typeOf(t, tt.name)
		if k := ty.Compare(); k != Native && k != NativeRTrim {
			continue
		}
		t.Run(tt.name, func(t *testing.T) {
			r := newRand(uint64(tt.oid) + 1)
			pool := make([]Datum, 40)
			for i := range pool {
				pool[i] = gen(t, r, tt.name)
			}
			if tt.name == "bpchar" {
				pool = append(pool, "a", "a ", "a  ", "", " ", "a\t", "b")
			}
			var a, b []Datum
			for i := 0; i < propRuns; i++ {
				a, b = append(a, pool[r.IntN(len(pool))]), append(b, pool[r.IntN(len(pool))])
			}
			for _, x := range pool {
				a, b = append(a, x), append(b, x)
			}
			lt, eq := sqliteCompare(t, ty, a, b)
			bad := 0
			for i := range a {
				want := refCmp(tt.name, a[i], b[i])
				got := 0
				switch {
				case lt[i]:
					got = -1
				case !eq[i]:
					got = 1
				}
				if got != want {
					bad++
					if bad <= 10 {
						t.Errorf("compare(%#v, %#v): SQLite %d, PostgreSQL %d", a[i], b[i], got, want)
					}
				}
			}
			if bad > 0 {
				t.Errorf("%d of %d pairs differ", bad, len(a))
			}
		})
	}
}

// intervalRef is interval_cmp_value (timestamp.c:2546) in exact integers.
func intervalRef(d Datum) *big.Int {
	b := d.([]byte)
	span, _ := pgdt.IntervalRecv(b, -1)
	days := new(big.Int).Mul(big.NewInt(int64(span.Month)), big.NewInt(30))
	days.Add(days, big.NewInt(int64(span.Day)))
	days.Mul(days, big.NewInt(pgdt.UsecsPerDay))
	return days.Add(days, big.NewInt(span.Time))
}

// TestIntervalKeyProperty: the sign of the memcmp of two keys is the order of the 128-bit spans, which
// is checked against big.Int and against pgdt.IntervalCmp; equal spans (1 mon and 30 days) give identical
// keys. The pairs are random ones, a third of them with the same span split in another way.
func TestIntervalKeyProperty(t *testing.T) {
	ty := typeOf(t, "interval")
	key := func(in string) []byte {
		d, err := ty.In(in, -1, DefaultEnv())
		if err != nil {
			t.Fatalf("In(%q): %v", in, err)
		}
		k, _ := ty.Key(d)
		return k
	}
	if !bytes.Equal(key("1 mon"), key("30 days")) || !bytes.Equal(key("1 day"), key("24:00:00")) || bytes.Equal(key("1 mon"), key("1 mon 1 us")) {
		t.Errorf("keys of 1 mon, 30 days, 1 day, 24:00:00 and 1 mon 1 us: %x %x %x %x %x", key("1 mon"), key("30 days"), key("1 day"), key("24:00:00"), key("1 mon 1 us"))
	}
	r := newRand(0x1e7a)
	for i := 0; i < 20000; i++ {
		a, b := genInterval(r), genInterval(r)
		if i%3 == 0 {
			// the same span with the months moved to days, as far as the days field allows
			span, _ := pgdt.IntervalRecv(a.([]byte), -1)
			if m := int64(span.Month); !span.NotFinite() && m > -70000000 && m < 70000000 && int64(span.Day)+30*m >= math.MinInt32 && int64(span.Day)+30*m <= math.MaxInt32 {
				b = pgdt.IntervalSend(pgdt.Interval{Time: span.Time, Day: int32(int64(span.Day) + 30*m)})
			}
		}
		ka, err := ty.Key(a)
		if err != nil {
			t.Fatalf("Key(%x): %v", a, err)
		}
		kb, err := ty.Key(b)
		if err != nil {
			t.Fatalf("Key(%x): %v", b, err)
		}
		want := intervalRef(a).Cmp(intervalRef(b))
		sa, _ := pgdt.IntervalRecv(a.([]byte), -1)
		sb, _ := pgdt.IntervalRecv(b.([]byte), -1)
		if got := pgdt.IntervalCmp(sa, sb); got != want {
			t.Fatalf("IntervalCmp(%x, %x) = %d, want %d", a, b, got, want)
		}
		if got := bytes.Compare(ka, kb); got != want {
			t.Fatalf("bytes.Compare(Key(%x), Key(%x)) = %d, want %d\n%x\n%x", a, b, got, want, ka, kb)
		}
	}
}

// numericRef is the order of two numeric texts computed without pgnum: -Infinity, then the finite
// values as exact fractions, then Infinity, then NaN.
type numericRef struct {
	rank int // 0 -Infinity, 1 finite, 2 Infinity, 3 NaN
	rat  *big.Rat
}

func newNumericRef(t testing.TB, s string) numericRef {
	switch s {
	case "-Infinity":
		return numericRef{rank: 0}
	case "Infinity":
		return numericRef{rank: 2}
	case "NaN":
		return numericRef{rank: 3}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("big.Rat cannot read %.40q", s)
	}
	return numericRef{rank: 1, rat: r}
}

func (a numericRef) cmp(b numericRef) int {
	if a.rank != b.rank {
		if a.rank < b.rank {
			return -1
		}
		return 1
	}
	if a.rank == 1 {
		return a.rat.Cmp(b.rat)
	}
	return 0
}

// TestNumericKeyProperty: the sign of the memcmp of two keys is the order of the two values, which
// is checked against exact fractions and against pgnum.Cmp; equal values of any display scale give
// identical keys. The pairs are 5,000 random ones (a quarter of them the same value at another
// scale) and every pair of a fixed list of values that share prefixes or sit at the limits.
func TestNumericKeyProperty(t *testing.T) {
	ty := typeOf(t, "numeric")
	check := func(a, b string, ra, rb numericRef) {
		t.Helper()
		ka, err := ty.Key(a)
		if err != nil {
			t.Fatalf("Key(%.40q): %v", a, err)
		}
		kb, err := ty.Key(b)
		if err != nil {
			t.Fatalf("Key(%.40q): %v", b, err)
		}
		want := ra.cmp(rb)
		va, errA := pgnum.Parse(a)
		vb, errB := pgnum.Parse(b)
		if errA != nil || errB != nil {
			t.Fatalf("Parse(%.40q), Parse(%.40q): %v, %v", a, b, errA, errB)
		}
		if got := pgnum.Cmp(va, vb); got != want {
			t.Fatalf("pgnum.Cmp(%.40q, %.40q) = %d, want %d", a, b, got, want)
		}
		if got := bytes.Compare(ka, kb); got != want {
			t.Fatalf("bytes.Compare(Key(%.40q), Key(%.40q)) = %d, want %d\n%x\n%x", a, b, got, want, ka, kb)
		}
	}

	r := newRand(0x4e55)
	for i := 0; i < 5000; i++ {
		a := genNumeric(r).(string)
		b := genNumeric(r).(string)
		switch r.IntN(4) {
		case 0: // the same value at a larger display scale
			b = a
			if !strings.ContainsAny(b, "NI") {
				if !strings.Contains(b, ".") {
					b += "."
				}
				b += strings.Repeat("0", 1+r.IntN(9))
			}
		case 1: // the same value at the same scale, or a neighbour in the last place
			b = a
		}
		check(a, b, newNumericRef(t, a), newNumericRef(t, b))
	}

	fixed := []string{"NaN", "Infinity", "-Infinity", "0", "0.00", "1", "1.0", "1.0001", "1.00000001", "10000", "9999",
		"9999.9999", "0.0001", "0.00009999", "0." + strings.Repeat("0", 16382) + "1", strings.Repeat("9", 131072)}
	for _, s := range fixed[3:] {
		if s != "0" && s != "0.00" {
			fixed = append(fixed, "-"+s)
		}
	}
	refs := make([]numericRef, len(fixed))
	for i, s := range fixed {
		refs[i] = newNumericRef(t, s)
	}
	for i := range fixed {
		for j := range fixed {
			check(fixed[i], fixed[j], refs[i], refs[j])
		}
	}
	for _, p := range [][2]string{{"1", "1.0"}, {"0", "0.00"}, {"-1", "-1.000"}, {"10000", "10000.0000"}} {
		ka, _ := ty.Key(p[0])
		kb, _ := ty.Key(p[1])
		if !bytes.Equal(ka, kb) {
			t.Errorf("Key(%s) = %x, Key(%s) = %x; equal values must give equal keys", p[0], ka, p[1], kb)
		}
	}
}
