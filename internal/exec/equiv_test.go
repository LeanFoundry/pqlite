package exec

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// equivInputs is the recorded input table of the equivalence test: for each argument type, values in
// the stored form of that type, with the edges of the type. A float NaN is the text "NaN"; a float4 is
// a float32 widened to float64; "char" is one byte as a string, "" for the byte 0; a bpchar keeps its
// padding; bytea is []byte.
var equivInputs = map[uint32][]pgtypes.Datum{
	pgoid.BOOLOID:   {nil, int64(0), int64(1)},
	pgoid.INT2OID:   {nil, int64(0), int64(1), int64(-1), int64(math.MaxInt16), int64(math.MinInt16)},
	pgoid.INT4OID:   {nil, int64(0), int64(1), int64(-1), int64(math.MaxInt32), int64(math.MinInt32)},
	pgoid.INT8OID:   {nil, int64(0), int64(1), int64(-1), int64(math.MaxInt64), int64(math.MinInt64)},
	pgoid.OIDOID:    {nil, int64(0), int64(1), int64(math.MaxInt32) + 1, int64(math.MaxUint32)},
	pgoid.FLOAT4OID: {nil, 0.0, math.Copysign(0, -1), 1.0, -1.0, "NaN", math.Inf(1), math.Inf(-1), float64(math.MaxFloat32), float64(math.SmallestNonzeroFloat32), float64(float32(0.1))},
	pgoid.FLOAT8OID: {nil, 0.0, math.Copysign(0, -1), 1.0, -1.0, "NaN", math.Inf(1), math.Inf(-1), math.MaxFloat64, math.SmallestNonzeroFloat64, 0.1},
	pgoid.TEXTOID:   {nil, "", "a", "a ", " ", "ab", "B", "é", "ÿ"},
	pgoid.NAMEOID:   {nil, "", "a", "a ", "B", "é"},
	pgoid.CHAROID:   {nil, "", "a", " ", "A", "\x80", "\xff"},
	pgoid.BPCHAROID: {nil, "", "a", "a ", "a  ", " b", "é "},
	pgoid.BYTEAOID:  {nil, []byte{}, []byte{0}, []byte{0, 0}, []byte{'a'}, []byte{0x80}, []byte{0xff}, []byte{'a', 0x80}},
	// an enum value is its enumsortorder, a float4 held as a float64.
	pgoid.ANYENUMOID: {nil, 1.0, 2.0, 1.5, 0.5, 1.0000001, 16777217.0, -3.0},
	// jsonb is its canonical text: equal values of different text, every kind, and a raw scalar against an array.
	pgoid.JSONBOID: {nil, `null`, `[]`, `{}`, `""`, `"a"`, `"B"`, `1`, `1.0`, `-1.5`, `true`, `false`, `[1]`, `[1.0]`, `[1, 2]`,
		`{"a": 1}`, `{"a": 1.0}`, `{"b": 1, "aa": 2}`, `[null]`, `[[]]`, `[{"a": 1}]`},
	// uuid is its 16 bytes, which memcmp orders.
	pgoid.UUIDOID: {nil, uu("00000000-0000-0000-0000-000000000000"), uu("00000000-0000-0000-0000-000000000001"), uu("00000000-0000-0000-0000-000000000100"),
		uu("7fffffff-ffff-ffff-ffff-ffffffffffff"), uu("80000000-0000-0000-0000-000000000000"), uu("ffffffff-ffff-ffff-ffff-ffffffffffff")},

	// numeric is the stored text: values of one number at different display scales, and the specials.
	// date is the days since 2000-01-01, timestamp and timestamptz the microseconds; the infinities are
	// the ends of the int32 and int64 range (S1).
	pgoid.DATEOID: {nil, int64(0), int64(1), int64(-1), int64(math.MaxInt32), int64(math.MinInt32), int64(2147483646), int64(-2147483647)},
	// time is the microseconds since midnight; timetz the 12 bytes of pgdt.TimeTzPack, whose order is timetz_cmp_internal.
	pgoid.TIMEOID: {nil, int64(0), int64(1), int64(pgdt.UsecsPerDay - 1), int64(pgdt.UsecsPerDay)},
	pgoid.TIMETZOID: {nil, pgdt.TimeTzPack(0, 0), pgdt.TimeTzPack(0, 3600), pgdt.TimeTzPack(0, -3600), pgdt.TimeTzPack(1, 0),
		pgdt.TimeTzPack(pgdt.UsecsPerHour, 3600), pgdt.TimeTzPack(pgdt.UsecsPerDay, -57599), pgdt.TimeTzPack(pgdt.UsecsPerDay, 57599)},
	pgoid.TIMESTAMPOID:   {nil, int64(0), int64(1), int64(-1), int64(math.MaxInt64), int64(math.MinInt64), int64(math.MaxInt64 - 1), int64(math.MinInt64 + 1)},
	pgoid.TIMESTAMPTZOID: {nil, int64(0), int64(1), int64(-1), int64(math.MaxInt64), int64(math.MinInt64), int64(math.MaxInt64 - 1), int64(math.MinInt64 + 1)},

	// interval is the 16 bytes of interval_send: values that are equal as spans, and the edges of every field.
	pgoid.INTERVALOID: {nil, iv(0, 0, 0), iv(0, 1, 0), iv(0, 0, 1), iv(0, 30, 0), iv(0, 360, 0), iv(0, 0, 12), iv(pgdt.UsecsPerDay, 0, 0), iv(1, 0, 0), iv(-1, 0, 0),
		iv(math.MaxInt64-1, math.MaxInt32, math.MaxInt32-1), iv(math.MinInt64+1, math.MinInt32, math.MinInt32+1), iv(math.MaxInt64, 0, 0),
		iv(math.MinInt64, 0, 0), iv(0, math.MaxInt32, 0), iv(0, 0, math.MinInt32), iv(math.MaxInt64, math.MaxInt32, math.MaxInt32), iv(math.MinInt64, math.MinInt32, math.MinInt32)},

	pgoid.NUMERICOID: {nil, "NaN", "Infinity", "-Infinity", "0", "0.00", "1", "1.0", "-1", "-1.0001", "1.0001", "10000", "1.00000001"},

	// anyarray is int4 arrays, for array_cmp needs one element type: the empty array, a NULL among the elements, a
	// prefix of another array, other lower bounds and dimensions.
	pgoid.ANYARRAYOID: {nil, i4a(nil, nil), i4a([]int32{1}, []int32{1}, 1), i4a([]int32{1}, []int32{1}, 2), i4a([]int32{1}, []int32{1}, nil),
		i4a([]int32{2}, []int32{1}, 1, 2), i4a([]int32{2}, []int32{1}, 1, nil), i4a([]int32{2}, []int32{1}, 1, 3), i4a([]int32{2}, []int32{0}, 1, 2),
		i4a([]int32{1}, []int32{5}, 1), i4a([]int32{2, 1}, []int32{1, 1}, 1, 2), i4a([]int32{1, 2}, []int32{1, 1}, 1, 2),
		i4a([]int32{1}, []int32{1}, math.MinInt32), i4a([]int32{1}, []int32{1}, math.MaxInt32)},

	// oidvector: the length decides before the oids, which are unsigned (btoidvectorcmp).
	pgoid.OIDVECTOROID: {nil, ov(""), ov("0"), ov("1"), ov("2"), ov("2147483648"), ov("4294967295"), ov("1 2"), ov("1 3"), ov("2 1"), ov("1 2 0"), ov("4294967295 0")},

	// record: values of one shape (int4, text) with a NULL field, a NULL field against a value, other shapes and a nested
	// record. A field type with no equality operator is left out: the native comparison refuses it before it sees that
	// the other side is NULL, where the strict function gives NULL.
	pgoid.RECORDOID: {nil, rec(), rec(int64(1)), rec(nil), rec(int64(1), "a"), rec(int64(1), "b"), rec(int64(2), "a"), rec(int64(1), nil), rec(nil, nil),
		rec(nil, "a"), rec(int64(1), "a", true), rec(int64(math.MinInt32), ""), recNested(int64(1)), recNested(nil)},
}

// rec is the stored record of the values, each an int64 (int4), a string (text), a bool (bool) or nil (int4).
func rec(vals ...pgtypes.Datum) []byte {
	names := make([]string, len(vals))
	oids := make([]uint32, len(vals))
	for i, v := range vals {
		names[i] = fmt.Sprintf("f%d", i+1)
		switch v.(type) {
		case string:
			oids[i] = pgoid.TEXTOID
		case bool:
			oids[i] = pgoid.BOOLOID
		default:
			oids[i] = pgoid.INT4OID
		}
		if b, ok := v.(bool); ok {
			vals[i] = map[bool]int64{false: 0, true: 1}[b]
		}
	}
	return mustRecord(names, oids, vals)
}

// recNested is a record of a record of one int4 field.
func recNested(v pgtypes.Datum) []byte {
	return mustRecord([]string{"f1"}, []uint32{pgoid.RECORDOID}, []pgtypes.Datum{rec(v)})
}

func mustRecord(names []string, oids []uint32, vals []pgtypes.Datum) []byte {
	b, err := pgtypes.AppendRecord(pgtypes.RecordHeader(names, oids), vals)
	if err != nil {
		panic(err)
	}
	return b
}

// uu is the stored uuid of the text s.
func uu(s string) []byte {
	ty, _ := pgtypes.Lookup(pgoid.UUIDOID)
	d, err := ty.In(s, -1, pgtypes.DefaultEnv())
	if err != nil {
		panic(err)
	}
	return d.([]byte)
}

// ov is the stored oidvector of the oids in the text s.
func ov(s string) []byte {
	ty, _ := pgtypes.Lookup(pgoid.OIDVECTOROID)
	d, err := ty.In(s, -1, pgtypes.DefaultEnv())
	if err != nil {
		panic(err)
	}
	return d.([]byte)
}

// i4a is the stored int4 array with the dimensions and lower bounds given and the elements, each an int or nil.
func i4a(dims, lbounds []int32, elems ...any) []byte {
	a := pgtypes.Array{ElemOID: pgoid.INT4OID, Class: pgtypes.ClassInteger, Dims: dims, Lbounds: lbounds}
	for _, e := range elems {
		switch v := e.(type) {
		case int:
			a.Elems = append(a.Elems, int64(v))
		case int32:
			a.Elems = append(a.Elems, int64(v))
		default:
			a.Elems = append(a.Elems, nil)
		}
	}
	b, err := pgtypes.EncodeArray(&a)
	if err != nil {
		panic(err)
	}
	return b
}

func iv(time int64, day, month int32) []byte {
	return pgdt.IntervalSend(pgdt.Interval{Time: time, Day: day, Month: month})
}

// outcome is the result of one call: the value in a form that == compares (floats by bits), or the
// SQLSTATE and message of the error.
func outcome(d driver.Value, err error) string {
	if err != nil {
		code, msg := "XX000", err.Error()
		if pe, ok := err.(*pgerr.Error); ok {
			code, msg = pe.Code, pe.Message
		}
		return "error " + code + ": " + msg
	}
	switch v := d.(type) {
	case float64:
		return fmt.Sprintf("float %#x", math.Float64bits(v))
	case []byte:
		return fmt.Sprintf("bytes %x", v)
	}
	return fmt.Sprintf("%T %v", d, d)
}

func inputText(d pgtypes.Datum) string {
	switch v := d.(type) {
	case float64:
		return fmt.Sprintf("float %v", v)
	case []byte:
		return fmt.Sprintf("bytes %x", v)
	case string:
		return fmt.Sprintf("%q", v)
	}
	return fmt.Sprintf("%v", d)
}

// TestNativeEquivalence: every entry of the native allowlist gives, on SQLite, the answer or the error
// of the pgfunc function of the same OID.
func TestNativeEquivalence(t *testing.T) {
	db, snap, _ := testdb.OpenCalls(t, Dispatch, AggDispatch)
	fn := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	w := db.Writer()
	w.Data = fn
	ctx := context.Background()

	var bad []string
	checked := 0
	for _, n := range rewrite.NativeEntries() {
		p, err := snap.Proc(ctx, n.Proc)
		if err != nil || p == nil || len(p.ArgTypes) != 2 {
			t.Fatalf("proc %d: %v %v", n.Proc, p, err)
		}
		as, bs := equivInputs[p.ArgTypes[0]], equivInputs[p.ArgTypes[1]]
		if as == nil || bs == nil {
			t.Fatalf("%s(%d, %d): no inputs for an argument type", p.Name, p.ArgTypes[0], p.ArgTypes[1])
		}
		sql := "SELECT " + n.SQL("?1", "?2")
		for _, a := range as {
			for _, b := range bs {
				var got string
				rows, err := w.Query(ctx, sql, a, b)
				if err == nil {
					dest := make([]driver.Value, 1)
					if err = rows.Next(dest); err == io.EOF {
						err = fmt.Errorf("no row")
					}
					rows.Close()
					got = outcome(dest[0], err)
				} else {
					got = outcome(nil, err)
				}
				var want string
				if d, ok, err := fn.Call(n.Proc, 0, []pgtypes.Datum{a, b}); !ok && err == nil {
					want = "not registered in pgfunc"
				} else {
					want = outcome(d, err)
				}
				checked++
				if got != want {
					bad = append(bad, fmt.Sprintf("%d %s(%s, %s): native %s, pgfunc %s", n.Proc, p.Name, inputText(a), inputText(b), got, want))
				}
			}
		}
	}
	t.Logf("%d entries, %d input pairs", len(rewrite.NativeEntries()), checked)
	if len(bad) > 0 {
		t.Errorf("%d mismatches:\n%s", len(bad), strings.Join(bad[:min(len(bad), 80)], "\n"))
	}
}
