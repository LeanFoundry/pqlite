package pgfunc_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// benchDoc is a canonical jsonb document of about 100 KB, as an ORM row with a large payload: the key "id" first
// (the keys sort by length), then a long list of objects, and "zzzzzz" last.
func benchDoc(b *testing.B) string {
	var sb strings.Builder
	sb.WriteString(`{"id": 12345, "tags": [`)
	for i := 0; i < 200; i++ {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, `"tag-%d"`, i)
	}
	sb.WriteString(`], "items": [`)
	for i := 0; i < 400; i++ {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, `{"sku": "SKU-%06d", "qty": %d, "price": %d.50, "note": "a \"quoted\" note\nwith an escape", "dims": {"w": 1.5, "h": 2, "d": [1, 2, 3]}, "ok": true, "none": null}`, i, i%7, i)
	}
	sb.WriteString(`], "zzzzzz": "last"}`)
	doc, err := pgjsonb.Canonical(sb.String())
	if err != nil {
		b.Fatal(err)
	}
	return doc
}

// BenchmarkJSONBAccessors: the accessors and the existence operators on one document of about 100 KB.
func BenchmarkJSONBAccessors(b *testing.B) {
	doc := benchDoc(b)
	b.Logf("document of %d bytes", len(doc))
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	strArr := func(s ...string) []byte {
		a := &pgtypes.Array{ElemOID: pgoid.TEXTOID, Class: pgtypes.ClassText, Dims: []int32{int32(len(s))}, Lbounds: []int32{1}}
		for _, x := range s {
			a.Elems = append(a.Elems, x)
		}
		blob, err := pgtypes.EncodeArray(a)
		if err != nil {
			b.Fatal(err)
		}
		return blob
	}
	for _, c := range []struct {
		name string
		oid  int32
		args []pgtypes.Datum
	}{
		{"->>'id'", pgoid.F_JSONB_OBJECT_FIELD_TEXT, args(doc, "id")},
		{"->'id'", pgoid.F_JSONB_OBJECT_FIELD, args(doc, "id")},
		{"->>'zzzzzz'", pgoid.F_JSONB_OBJECT_FIELD_TEXT, args(doc, "zzzzzz")},
		{"->>'missing'", pgoid.F_JSONB_OBJECT_FIELD_TEXT, args(doc, "missing")},
		{"?'id'", pgoid.F_JSONB_EXISTS, args(doc, "id")},
		{"?'missing'", pgoid.F_JSONB_EXISTS, args(doc, "missing")},
		{"?|{'a','zzzzzz'}", pgoid.F_JSONB_EXISTS_ANY, args(doc, strArr("a", "zzzzzz"))},
		{"#>>{items,399,sku}", pgoid.F_JSONB_EXTRACT_PATH_TEXT, args(doc, strArr("items", "399", "sku"))},
		{"#>>{items,0,sku}", pgoid.F_JSONB_EXTRACT_PATH_TEXT, args(doc, strArr("items", "0", "sku"))},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(doc)))
			for i := 0; i < b.N; i++ {
				if _, ok, err := ctx.Call(uint32(c.oid), 0, c.args); !ok || err != nil {
					b.Fatal(ok, err)
				}
			}
		})
	}
	// -> int on an array document.
	arr := "[" + strings.TrimSuffix(strings.Repeat(doc+", ", 1), ", ") + ", 1]"
	arr, err := pgjsonb.Canonical(arr)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("->1", func(b *testing.B) {
		b.SetBytes(int64(len(arr)))
		for i := 0; i < b.N; i++ {
			if _, ok, err := ctx.Call(pgoid.F_JSONB_ARRAY_ELEMENT_TEXT, 0, args(arr, int64(1))); !ok || err != nil {
				b.Fatal(ok, err)
			}
		}
	})
}
