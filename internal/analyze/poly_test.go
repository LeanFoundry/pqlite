package analyze

import (
	"context"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

const (
	oidInt4Array = 1007
	oidTextArray = 1009
)

func TestPolyCheck(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	const (
		elem  = pgoid.ANYELEMENTOID
		arr   = pgoid.ANYARRAYOID
		nonar = pgoid.ANYNONARRAYOID
		comp  = pgoid.ANYCOMPATIBLEOID
		carr  = pgoid.ANYCOMPATIBLEARRAYOID
		rng   = pgoid.ANYRANGEOID
		unk   = pgoid.UNKNOWNOID
		i4    = pgoid.INT4OID
		i8    = pgoid.INT8OID
		txt   = pgoid.TEXTOID
	)
	tests := []struct {
		name             string
		actual, declared []uint32
		want             bool
	}{
		{"same type", []uint32{i4, i4}, []uint32{elem, elem}, true},
		{"different types", []uint32{i4, txt}, []uint32{elem, elem}, false},
		{"unknown matches anything", []uint32{unk, unk}, []uint32{elem, elem}, true},
		{"unknown beside a type", []uint32{unk, i4}, []uint32{elem, elem}, true},
		{"array and its element", []uint32{oidInt4Array, i4}, []uint32{arr, elem}, true},
		{"array and a wrong element", []uint32{oidInt4Array, txt}, []uint32{arr, elem}, false},
		{"not an array", []uint32{i4}, []uint32{arr}, false},
		{"nonarray given an array", []uint32{oidInt4Array}, []uint32{nonar}, false},
		{"nonarray given int4", []uint32{i4}, []uint32{nonar}, true},
		{"anycompatible widens", []uint32{i4, i8}, []uint32{comp, comp}, true},
		{"anycompatible across categories", []uint32{i4, txt}, []uint32{comp, comp}, false},
		{"anycompatiblearray element joins the choice", []uint32{oidInt4Array, i8}, []uint32{carr, comp}, true},
		{"anycompatiblearray given a scalar", []uint32{i4, i4}, []uint32{carr, comp}, false},
		{"anyrange given a non-range", []uint32{i4}, []uint32{rng}, false},
		{"anyrange given a range", []uint32{pgoid.INT4RANGEOID}, []uint32{rng}, true},
		{"anyrange given a multirange", []uint32{pgoid.INT4MULTIRANGEOID}, []uint32{rng}, false},
		{"anymultirange given a multirange", []uint32{pgoid.INT4MULTIRANGEOID}, []uint32{pgoid.ANYMULTIRANGEOID}, true},
		{"anymultirange given a range", []uint32{pgoid.INT4RANGEOID}, []uint32{pgoid.ANYMULTIRANGEOID}, false},
		{"anycompatiblerange given a range", []uint32{pgoid.INT4RANGEOID}, []uint32{pgoid.ANYCOMPATIBLERANGEOID}, true},
		{"anycompatiblemultirange given a range", []uint32{pgoid.INT4RANGEOID}, []uint32{pgoid.ANYCOMPATIBLEMULTIRANGEOID}, false},
		{"concrete types need nothing", []uint32{i4, txt}, []uint32{i4, txt}, true},
	}
	for _, tc := range tests {
		got, err := p.checkGenericTypeConsistency(tc.actual, tc.declared)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v, want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestPolyEnforce(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	const (
		elem  = pgoid.ANYELEMENTOID
		arr   = pgoid.ANYARRAYOID
		nonar = pgoid.ANYNONARRAYOID
		comp  = pgoid.ANYCOMPATIBLEOID
		rng   = pgoid.ANYRANGEOID
		unk   = pgoid.UNKNOWNOID
		i4    = pgoid.INT4OID
		i8    = pgoid.INT8OID
		txt   = pgoid.TEXTOID
	)
	tests := []struct {
		name             string
		actual, declared []uint32
		ret              uint32
		wantRet          uint32
		wantDeclared     []uint32
	}{
		{"element from args", []uint32{i4, i4}, []uint32{elem, elem}, elem, i4, []uint32{elem, elem}},
		{"unknown takes the element type", []uint32{unk, i4}, []uint32{elem, elem}, elem, i4, []uint32{i4, elem}},
		{"element of an array", []uint32{oidInt4Array}, []uint32{arr}, elem, i4, []uint32{arr}},
		{"array of an element", []uint32{i4}, []uint32{elem}, arr, oidInt4Array, []uint32{elem}},
		{"unknown beside an array", []uint32{oidTextArray, unk}, []uint32{arr, elem}, elem, txt, []uint32{arr, txt}},
		{"anycompatible widens", []uint32{i4, i8}, []uint32{comp, comp}, comp, i8, []uint32{i8, i8}},
		{"anycompatible with an unknown", []uint32{unk, i4}, []uint32{comp, comp}, comp, i4, []uint32{i4, i4}},
		{"anycompatible all unknown is text", []uint32{unk}, []uint32{comp}, comp, txt, []uint32{txt}},
		{"no polymorphic argument", []uint32{i4}, []uint32{i4}, elem, elem, []uint32{i4}},
		{"concrete return", []uint32{i4, i4}, []uint32{elem, elem}, pgoid.BOOLOID, pgoid.BOOLOID, []uint32{elem, elem}},
	}
	for _, tc := range tests {
		declared := slices.Clone(tc.declared)
		got, err := p.enforceGenericTypeConsistency(tc.actual, declared, tc.ret)
		if err != nil || got != tc.wantRet || !slices.Equal(declared, tc.wantDeclared) {
			t.Errorf("%s: got %d %v %v, want %d %v", tc.name, got, declared, err, tc.wantRet, tc.wantDeclared)
		}
	}

	errs := []struct {
		name             string
		actual, declared []uint32
		ret              uint32
		code, msg, ddet  string
	}{
		{"not alike", []uint32{i4, txt}, []uint32{elem, elem}, elem, pgerr.DatatypeMismatch, `arguments declared "anyelement" are not all alike`, "integer versus text"},
		{"all unknown", []uint32{unk}, []uint32{elem}, elem, pgerr.DatatypeMismatch, "could not determine polymorphic type because input has type unknown", ""},
		{"not an array", []uint32{i4}, []uint32{arr}, elem, pgerr.DatatypeMismatch, "argument declared anyarray is not an array but type integer", ""},
		{"array does not match element", []uint32{oidInt4Array, txt}, []uint32{arr, elem}, elem, pgerr.DatatypeMismatch, "argument declared anyarray is not consistent with argument declared anyelement", "integer[] versus text"},
		{"nonarray given an array", []uint32{oidInt4Array}, []uint32{nonar}, nonar, pgerr.DatatypeMismatch, "type matched to anynonarray is an array type: integer[]", ""},
		{"anycompatible categories", []uint32{i4, txt}, []uint32{comp, comp}, comp, pgerr.DatatypeMismatch, "argument types integer and text cannot be matched", ""},
		{"range return with no range", []uint32{i4}, []uint32{elem}, rng, pgerr.DatatypeMismatch, "could not determine polymorphic type anyrange because input has type unknown", ""},
	}
	for _, tc := range errs {
		_, err := p.enforceGenericTypeConsistency(tc.actual, slices.Clone(tc.declared), tc.ret)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Detail != tc.ddet || pe.Position != 0 {
			t.Errorf("%s: got %#v", tc.name, err)
		}
	}

	// A range argument needs pg_range, which the catalog does not hold: 0A000.
	_, err := p.enforceGenericTypeConsistency([]uint32{i4}, []uint32{rng}, rng)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
		t.Errorf("range argument: got %#v, want 0A000", err)
	}
}

// TestPolyRangeCall: a call whose only candidates are range-polymorphic is 0A000, not a missing
// function: the argument fits them, and enforce_generic_type_consistency is not ported for ranges.
func TestPolyRangeCall(t *testing.T) {
	a := testAnalyzer(t)
	for _, sql := range []string{"SELECT lower(int4range(1,2))", "SELECT int4range(1,2) @> 1"} {
		_, err := analyzeSQL(t, a, sql)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
			t.Errorf("%s: got %v, want 0A000", sql, err)
		}
	}
}
