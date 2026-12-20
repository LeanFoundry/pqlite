package pgtypes

import (
	"bytes"
	"cmp"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// refElemCmp compares two elements that are not NULL as the comparison function of their type does.
type refElemCmp func(a, b Datum) int

// refArrayCmp is array_cmp (arrayfuncs.c:4019) written as it reads: the elements one by one up to the
// shorter array, a NULL after every value and equal to a NULL, then the number of elements, the
// dimensions, the sizes and the lower bounds.
func refArrayCmp(a, b *Array, elem refElemCmp) int {
	for i := 0; i < len(a.Elems) && i < len(b.Elems); i++ {
		x, y := a.Elems[i], b.Elems[i]
		c := 0
		switch {
		case x == nil && y == nil:
		case x == nil:
			c = 1
		case y == nil:
			c = -1
		default:
			c = elem(x, y)
		}
		if c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(a.Elems), len(b.Elems)); c != 0 {
		return c
	}
	if c := cmp.Compare(len(a.Dims), len(b.Dims)); c != 0 {
		return c
	}
	for i := range a.Dims {
		if c := cmp.Compare(a.Dims[i], b.Dims[i]); c != 0 {
			return c
		}
	}
	for i := range a.Lbounds {
		if c := cmp.Compare(a.Lbounds[i], b.Lbounds[i]); c != 0 {
			return c
		}
	}
	return 0
}

// floatRef is float8_cmp_internal (float.h:394): NaN equals NaN and is above every number, and -0 equals 0.
func floatRef(a, b Datum) int {
	x, xnum := a.(float64)
	y, ynum := b.(float64)
	switch {
	case !xnum && !ynum:
		return 0
	case !xnum:
		return 1
	case !ynum:
		return -1
	}
	return cmp.Compare(x, y)
}

// TestArrayKeyOrder: the key of an array orders random arrays of each element class as array_cmp does,
// and equal keys are the arrays that it finds equal.
func TestArrayKeyOrder(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	type kind struct {
		name  string
		oid   uint32
		class ElemClass
		gen   func() Datum
		ref   refElemCmp
	}
	texts := []string{"", "a", "a\x00", "a\x00b", "ab", "b", "é", "\x00", "\x00\x00", "a ", "a  "}
	floats := []Datum{0.0, math.Copysign(0, -1), 1.0, -1.0, 2.5, math.Inf(1), math.Inf(-1), "NaN", 1e300, 5e-324}
	for _, k := range []kind{
		{"int4", pgoid.INT4OID, ClassInteger, func() Datum { return int64(r.IntN(5) - 2) },
			func(a, b Datum) int { return cmp.Compare(a.(int64), b.(int64)) }},
		{"int8 edges", pgoid.INT8OID, ClassInteger, func() Datum {
			return []int64{math.MinInt64, -1, 0, 1, math.MaxInt64, 255, 256}[r.IntN(7)]
		}, func(a, b Datum) int { return cmp.Compare(a.(int64), b.(int64)) }},
		{"text", pgoid.TEXTOID, ClassText, func() Datum { return texts[r.IntN(len(texts))] },
			func(a, b Datum) int { return strings.Compare(a.(string), b.(string)) }},
		{"bpchar", pgoid.BPCHAROID, ClassText, func() Datum { return texts[r.IntN(len(texts))] },
			func(a, b Datum) int {
				return strings.Compare(strings.TrimRight(a.(string), " "), strings.TrimRight(b.(string), " "))
			}},
		{"float8", pgoid.FLOAT8OID, ClassFloat, func() Datum { return floats[r.IntN(len(floats))] }, floatRef},
		{"bytea", pgoid.BYTEAOID, ClassBlob, func() Datum { return []byte(texts[r.IntN(len(texts))]) },
			func(a, b Datum) int { return bytes.Compare(a.([]byte), b.([]byte)) }},
	} {
		gen := func() *Array {
			a := &Array{ElemOID: k.oid, Class: k.class}
			var dims []int32
			switch r.IntN(6) {
			case 0: // empty
			case 5:
				dims = []int32{int32(1 + r.IntN(2)), int32(1 + r.IntN(2))}
			default:
				dims = []int32{int32(1 + r.IntN(3))}
			}
			if dims == nil {
				return a
			}
			n := int32(1)
			for _, d := range dims {
				n *= d
				a.Lbounds = append(a.Lbounds, int32(r.IntN(3)))
			}
			a.Dims = dims
			for range n {
				if r.IntN(5) == 0 {
					a.Elems = append(a.Elems, nil)
				} else {
					a.Elems = append(a.Elems, k.gen())
				}
			}
			return a
		}
		var arrs []*Array
		var keys [][]byte
		for range 120 {
			a := gen()
			b, err := EncodeArray(a)
			if err != nil {
				t.Fatalf("%s: EncodeArray: %v", k.name, err)
			}
			key, err := ArrayKey(b, MaxArrayKey)
			if err != nil {
				t.Fatalf("%s: ArrayKey: %v", k.name, err)
			}
			arrs, keys = append(arrs, a), append(keys, key)
		}
		for i := range arrs {
			for j := range arrs {
				want, got := refArrayCmp(arrs[i], arrs[j], k.ref), bytes.Compare(keys[i], keys[j])
				if want != got {
					t.Fatalf("%s: %+v against %+v: array_cmp %d, key order %d", k.name, arrs[i], arrs[j], want, got)
				}
			}
		}
	}
}

// TestArrayKeyLimit: an array whose key passes the limit is 54000, and one at the limit is not.
func TestArrayKeyLimit(t *testing.T) {
	a := &Array{ElemOID: pgoid.TEXTOID, Class: ClassText, Dims: []int32{2}, Lbounds: []int32{1}, Elems: []Datum{strings.Repeat("x", 100), "y"}}
	b, err := EncodeArray(a)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ArrayKey(b, MaxArrayKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ArrayKey(b, len(key)); err != nil {
		t.Errorf("limit %d, the length of the key: %v", len(key), err)
	}
	if _, err := ArrayKey(b, 50); err == nil || err.(*pgerr.Error).Code != pgerr.ProgramLimitExceeded {
		t.Errorf("limit 50: %v, want 54000", err)
	}
}

// TestElementKeyMatchesSQLite: for each type with a comparison, the order of ElementKey, the key that a partition
// bound is compared by, is the order in which SQLite compares the stored values (a Key type as its BLOB of Key), so a
// bound and a row of a RANGE partition agree on which side of it the row is.
func TestElementKeyMatchesSQLite(t *testing.T) {
	for _, tt := range testTypes {
		ty := typeOf(t, tt.name)
		key, err := ElementKey(ty)
		if err != nil {
			continue
		}
		t.Run(tt.name, func(t *testing.T) {
			r := newRand(uint64(tt.oid) + 7)
			pool := make([]Datum, 30)
			for i := range pool {
				pool[i] = gen(t, r, tt.name)
			}
			if tt.name == "bpchar" {
				pool = append(pool, "a", "a ", "a  ", "", " ", "b")
			}
			var a, b []Datum
			for range 150 {
				a, b = append(a, pool[r.IntN(len(pool))]), append(b, pool[r.IntN(len(pool))])
			}
			for _, x := range pool {
				a, b = append(a, x), append(b, x)
			}
			lt, eq := sqliteCompare(t, ty, a, b)
			for i := range a {
				ka, err1 := key(nil, a[i])
				kb, err2 := key(nil, b[i])
				if err1 != nil || err2 != nil {
					t.Fatalf("key(%#v), key(%#v): %v, %v", a[i], b[i], err1, err2)
				}
				got := bytes.Compare(ka, kb)
				want := 0
				switch {
				case lt[i]:
					want = -1
				case !eq[i]:
					want = 1
				}
				if got != want {
					t.Errorf("%#v against %#v: SQLite %d, key %d", a[i], b[i], want, got)
				}
			}
		})
	}
}
