package pgtypes

import (
	"bytes"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestVectorKeys: the keys of oidvector and int2vector give the order of PostgreSQL: an oidvector by its
// number of elements, then its oids as unsigned numbers (btoidvectorcmp, oid.c:317); an int2vector as an
// array of int2, element by element (int2vector has no operators of its own: array_cmp takes it).
func TestVectorKeys(t *testing.T) {
	for _, c := range []struct {
		oid  uint32
		asc  []string // in ascending order, as PostgreSQL 18.7 sorts them
		same [2]string
	}{
		{pgoid.OIDVECTOROID, []string{"", "1", "2", "4294967295", "1 3", "2 1", "1 2 0"}, [2]string{"1  2", "1 2"}},
		{pgoid.INT2VECTOROID, []string{"", "-1", "1", "1 3", "2", "2 0", "32767"}, [2]string{" 1 2", "1 2"}},
	} {
		ty, _ := Lookup(c.oid)
		var keys [][]byte
		for _, s := range c.asc {
			d, err := ty.In(s, -1, DefaultEnv())
			if err != nil {
				t.Fatalf("%s %q: %v", typeName(c.oid), s, err)
			}
			k, err := ty.Key(d)
			if err != nil {
				t.Fatalf("%s %q: %v", typeName(c.oid), s, err)
			}
			keys = append(keys, k)
		}
		for i := 1; i < len(keys); i++ {
			if bytes.Compare(keys[i-1], keys[i]) >= 0 {
				t.Errorf("%s: %q does not sort before %q", typeName(c.oid), c.asc[i-1], c.asc[i])
			}
		}
		var same [][]byte
		for _, s := range c.same {
			d, _ := ty.In(s, -1, DefaultEnv())
			k, _ := ty.Key(d)
			same = append(same, k)
		}
		if !bytes.Equal(same[0], same[1]) {
			t.Errorf("%s: %q and %q have different keys", typeName(c.oid), c.same[0], c.same[1])
		}
		if _, err := ty.Key(int64(1)); err == nil {
			t.Errorf("%s: the key of an integer succeeded", typeName(c.oid))
		}
	}
}
