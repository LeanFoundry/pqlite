package analyze

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestErrAt: the position is the 1-based character offset of the byte offset, 0 when unknown.
func TestErrAt(t *testing.T) {
	cases := []struct {
		src  string
		loc  int
		want int
	}{
		{"é+x", 3, 3},
		{"é+x", 2, 2},
		{"é+x", 0, 1},
		{"SELECT 1", 7, 8},
		{"SELECT 1", -1, 0},
		{"SELECT 1", 99, 9},
		{"日本語 + 1", 10, 5},
	}
	for _, tc := range cases {
		e := errAt(tc.src, pgerr.UndefinedFunction, tc.loc, "operator does not exist: %s", "x")
		if e.Position != tc.want || e.Code != "42883" || e.Message != "operator does not exist: x" || e.Severity != "ERROR" {
			t.Errorf("errAt(%q, %d) = %+v, want position %d", tc.src, tc.loc, *e, tc.want)
		}
	}
}

// TestFormatTypeExported: FormatType is format_type_be for the session, which names a regtype column.
func TestFormatTypeExported(t *testing.T) {
	a := testAnalyzer(t)
	for oid, want := range map[uint32]string{pgoid.INT4OID: "integer", pgoid.TEXTARRAYOID: "text[]", pgoid.NAMEOID: "name"} {
		if got, err := a.FormatType(context.Background(), oid); err != nil || got != want {
			t.Errorf("FormatType(%d) = %q, %v; want %q", oid, got, err, want)
		}
	}
}

// TestFormatType: format_type_be, format_type_with_typemod, and the signature strings.
func TestFormatType(t *testing.T) {
	a := testAnalyzer(t)
	ctx := context.Background()
	be := []struct {
		oid  uint32
		want string
	}{
		{pgoid.INT4OID, "integer"},
		{pgoid.INT8OID, "bigint"},
		{pgoid.INT2OID, "smallint"},
		{pgoid.BOOLOID, "boolean"},
		{pgoid.FLOAT4OID, "real"},
		{pgoid.FLOAT8OID, "double precision"},
		{pgoid.BPCHAROID, "character"},
		{pgoid.VARCHAROID, "character varying"},
		{pgoid.CHAROID, `"char"`},
		{pgoid.TEXTOID, "text"},
		{pgoid.TEXTARRAYOID, "text[]"},
		{pgoid.UNKNOWNOID, "unknown"},
		{pgoid.NUMERICOID, "numeric"},
		{pgoid.TIMESTAMPTZOID, "timestamp with time zone"},
		{pgoid.TIMETZOID, "time with time zone"},
		{pgoid.BITOID, "bit"},
		{pgoid.VARBITOID, "bit varying"},
		{pgoid.JSONOID, "json"},
		{pgoid.NAMEOID, "name"},
		{pgoid.OIDOID, "oid"},
		{pgoid.ANYOID, `"any"`},
		{pgoid.ANYELEMENTOID, "anyelement"},
		{pgoid.RECORDOID, "record"},
		{pgoid.OIDVECTOROID, "oidvector"},
		{pgoid.INT4ARRAYOID, "integer[]"},
	}
	for _, tc := range be {
		if got, err := a.formatTypeBE(ctx, tc.oid); err != nil || got != tc.want {
			t.Errorf("formatTypeBE(%d) = %q, %v; want %q", tc.oid, got, err, tc.want)
		}
	}
	for _, oid := range []uint32{0, 999999} {
		var pe *pgerr.Error
		if _, err := a.formatTypeBE(ctx, oid); !errors.As(err, &pe) || pe.Code != pgerr.InternalError || pe.Message != fmt.Sprintf("cache lookup failed for type %d", oid) {
			t.Errorf("formatTypeBE(%d) error = %v", oid, err)
		}
	}
	typmod := []struct {
		oid    uint32
		typmod int32
		want   string
	}{
		{pgoid.VARCHAROID, 14, "character varying(10)"},
		{pgoid.VARCHAROID, -1, "character varying"},
		{pgoid.BPCHAROID, 5, "character(1)"},
		{pgoid.BPCHAROID, -1, "bpchar"},
		{pgoid.NUMERICOID, (10<<16 | 2) + 4, "numeric(10,2)"},
		{pgoid.NUMERICOID, -1, "numeric"},
		{pgoid.BITOID, 3, "bit(3)"},
		{pgoid.BITOID, -1, `"bit"`},
		{pgoid.VARBITOID, 8, "bit varying(8)"},
		{pgoid.TIMESTAMPTZOID, 3, "timestamp(3) with time zone"},
		{pgoid.TIMESTAMPTZOID, -1, "timestamp with time zone"},
		{pgoid.INTERVALOID, 1<<12<<16 | 3, "interval second(3)"},
		{pgoid.INTERVALOID, 0x7fff<<16 | 0xffff, "interval"},
		{pgoid.INT4OID, 7, "integer"},
		{pgoid.TEXTOID, -1, "text"},
		{pgoid.INT4ARRAYOID, -1, "integer[]"},
		{pgoid.VARCHAROID, 4, "character varying"},
	}
	for _, tc := range typmod {
		if got, err := a.formatType(ctx, tc.oid, tc.typmod); err != nil || got != tc.want {
			t.Errorf("formatType(%d, %d) = %q, %v; want %q", tc.oid, tc.typmod, got, err, tc.want)
		}
	}
	if got, err := a.funcSignature(ctx, "foo", nil, []uint32{pgoid.INT4OID, pgoid.UNKNOWNOID}); err != nil || got != "foo(integer, unknown)" {
		t.Errorf("funcSignature = %q, %v", got, err)
	}
	if got, err := a.funcSignature(ctx, "now", nil, nil); err != nil || got != "now()" {
		t.Errorf("funcSignature = %q, %v", got, err)
	}
	if got, err := a.funcSignature(ctx, "foo", []string{"y", "z"}, []uint32{pgoid.INT4OID, pgoid.UNKNOWNOID, pgoid.TEXTOID}); err != nil || got != "foo(integer, y => unknown, z => text)" {
		t.Errorf("funcSignature with names = %q, %v", got, err)
	}
	if got, err := a.opSignature(ctx, "+", pgoid.INT4OID, pgoid.TEXTOID); err != nil || got != "integer + text" {
		t.Errorf("opSignature = %q, %v", got, err)
	}
	if got, err := a.opSignature(ctx, "-", 0, pgoid.TEXTOID); err != nil || got != "- text" {
		t.Errorf("opSignature = %q, %v", got, err)
	}
}

// TestQuoteIdentifier: quote_identifier of ruleutils.c.
func TestQuoteIdentifier(t *testing.T) {
	cases := []struct{ in, want string }{
		{"foo", "foo"},
		{"_a1", "_a1"},
		{"Foo", `"Foo"`},
		{"a b", `"a b"`},
		{`a"b`, `"a""b"`},
		{"1a", `"1a"`},
		{"select", `"select"`},
		{"bit", `"bit"`},
		{"char", `"char"`},
		{"name", "name"},
		{"text", "text"},
		{"abort", "abort"},
		{"é", `"é"`},
	}
	for _, tc := range cases {
		if got := quoteIdentifier(tc.in); got != tc.want {
			t.Errorf("quoteIdentifier(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
