package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestJSONArraysHaveNoEquality: json and jsonpath have no equality operator, so the searches and the tests of equality
// in an array of them fail as in PostgreSQL (lookup_type_cache finds no operator), and array_lt fails in array_cmp's
// words.
func TestJSONArraysHaveNoEquality(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, ty := range []struct {
		name         string
		array        uint32
		first, other string
	}{
		{"json", pgoid.JSONARRAYOID, `{1,2}`, `{2}`},
		{"jsonpath", pgoid.JSONPATHARRAYOID, `{"$.a","$.b"}`, `{"$.b"}`},
	} {
		a, b := arrayDatum(t, ty.array, ty.first), arrayDatum(t, ty.array, ty.other)
		eq := "42883 could not identify an equality operator for type " + ty.name
		elem := "2"
		if ty.name == "jsonpath" {
			elem = "$.b"
		}
		for _, c := range []struct {
			oid  int32
			args []pgtypes.Datum
			err  string
		}{
			{pgoid.F_ARRAYCONTAINS, args(a, b), eq},
			{pgoid.F_ARRAYCONTAINED, args(b, a), eq},
			{pgoid.F_ARRAYOVERLAP, args(a, b), eq},
			{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(a, elem), eq},
			{pgoid.F_ARRAY_POSITIONS, args(a, elem), eq},
			{pgoid.F_ARRAY_REMOVE, args(a, elem), eq},
			{pgoid.F_ARRAY_EQ, args(a, b), eq},
			{pgoid.F_ARRAY_NE, args(a, b), eq},
			{pgoid.F_ARRAY_LT, args(a, b), "42883 could not identify a comparison function for type " + ty.name},
		} {
			_, _, err := ctx.Call(uint32(c.oid), 0, c.args)
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
				t.Errorf("%s: function %d: %v; want error %q", ty.name, c.oid, err, c.err)
			}
		}
	}
}

// TestACLItemArrays: aclitem has an equality operator but no ordering, so the element searches and @>, <@ and && work
// on aclitem[], while = fails on the missing ordering of the element, in the words of array_cmp.
func TestACLItemArrays(t *testing.T) {
	// pqlite has no registered aclitem[] type, but ARRAY[...] builds the array.
	acl := func(items ...pgtypes.Datum) pgtypes.Datum {
		blob, err := pgtypes.EncodeArray(&pgtypes.Array{ElemOID: pgoid.ACLITEMOID, Class: pgtypes.ClassText, Dims: []int32{int32(len(items))}, Lbounds: []int32{1}, Elems: items})
		if err != nil {
			t.Fatal(err)
		}
		return blob
	}
	a, b := acl("postgres=arwdDxtm/postgres", "=r/postgres"), acl("=r/postgres")
	runCases(t, []fcase{
		{pgoid.F_ARRAYCONTAINS, args(a, b), int64(1), ""},
		{pgoid.F_ARRAYCONTAINED, args(b, a), int64(1), ""},
		{pgoid.F_ARRAYOVERLAP, args(a, b), int64(1), ""},
		{pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, args(a, "=r/postgres"), int64(2), ""},
		{pgoid.F_ARRAY_EQ, args(a, b), nil, "42883 could not identify a comparison function for type aclitem"},
	})
}
