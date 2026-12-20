package analyze

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestIsBinaryCoercible(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	const pgClassRowType = 83
	tests := []struct {
		name        string
		src, target uint32
		want        bool
	}{
		{"same type", pgoid.INT4OID, pgoid.INT4OID, true},
		{"varchar to text", pgoid.VARCHAROID, pgoid.TEXTOID, true},
		{"text to varchar", pgoid.TEXTOID, pgoid.VARCHAROID, true},
		{"int4 to oid", pgoid.INT4OID, pgoid.OIDOID, true},
		{"oid to int4 is assignment", pgoid.OIDOID, pgoid.INT4OID, false},
		{"int4 to text", pgoid.INT4OID, pgoid.TEXTOID, false},
		{"int4 to anyelement", pgoid.INT4OID, pgoid.ANYELEMENTOID, true},
		{"int4 to any", pgoid.INT4OID, pgoid.ANYOID, true},
		{"int4 to anycompatible", pgoid.INT4OID, pgoid.ANYCOMPATIBLEOID, true},
		{"int4[] to anyarray", 1007, pgoid.ANYARRAYOID, true},
		{"int4 to anyarray", pgoid.INT4OID, pgoid.ANYARRAYOID, false},
		{"int4[] to anycompatiblearray", 1007, pgoid.ANYCOMPATIBLEARRAYOID, true},
		{"int4 to anynonarray", pgoid.INT4OID, pgoid.ANYNONARRAYOID, true},
		{"int4[] to anynonarray", 1007, pgoid.ANYNONARRAYOID, false},
		{"int4 to anyenum", pgoid.INT4OID, pgoid.ANYENUMOID, false},
		{"int4 to anyrange", pgoid.INT4OID, pgoid.ANYRANGEOID, false},
		{"int4 to anymultirange", pgoid.INT4OID, pgoid.ANYMULTIRANGEOID, false},
		{"composite to record", pgClassRowType, pgoid.RECORDOID, true},
		{"int4 to record", pgoid.INT4OID, pgoid.RECORDOID, false},
		{"int4[] to record[]", 1007, pgoid.RECORDARRAYOID, false},
		{"composite array to record[]", 273, pgoid.RECORDARRAYOID, true},
	}
	for _, tc := range tests {
		got, err := p.isBinaryCoercible(tc.src, tc.target)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v %v, want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestGetDefaultOpClass(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	tests := []struct {
		name     string
		typ, am  uint32
		wantType uint32 // opcintype, 0 for none
	}{
		{"int4 btree", pgoid.INT4OID, pgoid.BTREE_AM_OID, pgoid.INT4OID},
		{"varchar btree takes the preferred text_ops", pgoid.VARCHAROID, pgoid.BTREE_AM_OID, pgoid.TEXTOID},
		{"varchar hash", pgoid.VARCHAROID, pgoid.HASH_AM_OID, pgoid.TEXTOID},
		{"int4[] btree is the anyarray class", 1007, pgoid.BTREE_AM_OID, pgoid.ANYARRAYOID},
		{"money has no hash class", 790, pgoid.HASH_AM_OID, 0},
		{"point has no btree class", 600, pgoid.BTREE_AM_OID, 0},
	}
	for _, tc := range tests {
		oc, err := p.getDefaultOpClass(tc.typ, tc.am)
		var got uint32
		if oc != nil {
			got = oc.InType
		}
		if err != nil || got != tc.wantType {
			t.Errorf("%s: got %d %v, want %d", tc.name, got, err, tc.wantType)
		}
	}
}

// TestSortGroupOperators holds the operators the server picks for a type (typcache.c): the
// btree "<", "=" and ">", and whether the default hash class can group it.
func TestSortGroupOperators(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	tests := []struct {
		name       string
		typ        uint32
		lt, eq, gt uint32
		hashable   bool
	}{
		{"int4", pgoid.INT4OID, 97, 96, 521, true},
		{"text", pgoid.TEXTOID, 664, 98, 666, true},
		{"varchar through text_ops", pgoid.VARCHAROID, 664, 98, 666, true},
		{"bool", pgoid.BOOLOID, 58, 91, 59, true},
		{"money has no hash class", 790, 902, 900, 903, false},
		{"tid", 27, 2799, 387, 2800, true},
		{"point has neither class", 600, 0, 0, 0, false},
		{"json has neither class", 114, 0, 0, 0, false},
		{"int4[]", 1007, 1072, 1070, 1073, true},
		{"money[] is not hashable", 791, 1072, 1070, 1073, false},
		{"aclitem has a hash class only", 1033, 0, 974, 0, true},
		{"aclitem[] has equality and hashing only", 1034, 0, 1070, 0, true},
		{"json[] has no operator", 199, 0, 0, 0, false},
	}
	for _, tc := range tests {
		got, err := p.typeSortOps(tc.typ)
		want := sortOps{tc.lt, tc.eq, tc.gt, tc.hashable}
		if err != nil || got != want {
			t.Errorf("%s: got %+v %v, want %+v", tc.name, got, err, want)
		}
	}
}
