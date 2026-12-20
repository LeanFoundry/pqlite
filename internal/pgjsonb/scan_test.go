package pgjsonb

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgjson"
)

var scanKeys = []string{"", "a", "b", "ab", "id", "k1", "k2", "é", `"`, `\`, "a\nb", "\x01", "😀", `a\"`, "\u007f"}

func randString(r *rand.Rand) string {
	var b strings.Builder
	for n := r.Intn(4); n > 0; n-- {
		b.WriteString(scanKeys[r.Intn(len(scanKeys))])
	}
	return b.String()
}

// randDoc is the text of a random JSON document (not canonical) of at most the depth.
func randDoc(r *rand.Rand, depth int) string {
	k := r.Intn(9)
	if depth == 0 && k >= 7 {
		k = r.Intn(7)
	}
	switch k {
	case 0:
		return "null"
	case 1:
		return "true"
	case 2:
		return "false"
	case 3:
		return strconv.Itoa(r.Intn(2000) - 1000)
	case 4:
		return fmt.Sprintf("%d.%02de%d", r.Intn(100), r.Intn(100), r.Intn(5))
	case 5, 6:
		return string(pgjson.AppendEscaped(nil, randString(r)))
	case 7:
		els := make([]string, r.Intn(6))
		for i := range els {
			els[i] = randDoc(r, depth-1)
		}
		return "[" + strings.Join(els, ",") + "]"
	}
	ps := make([]string, r.Intn(6))
	for i := range ps {
		ps[i] = string(pgjson.AppendEscaped(nil, scanKeys[r.Intn(len(scanKeys))])) + ":" + randDoc(r, depth-1)
	}
	return "{" + strings.Join(ps, ",") + "}"
}

// respace is the text of v as another writer could print it: white space between the tokens, and some characters of
// the strings written as \u escapes.
func respace(r *rand.Rand, v *Value, b *strings.Builder) {
	ws := func() { b.WriteString([]string{"", " ", "\n ", "\t"}[r.Intn(4)]) }
	str := func(s string) {
		b.WriteByte('"')
		for _, c := range []byte(s) {
			switch {
			case c == '"' || c == '\\' || c < ' ' || c == 'a' && r.Intn(2) == 0:
				fmt.Fprintf(b, `\u%04X`, c)
			default:
				b.WriteByte(c)
			}
		}
		b.WriteByte('"')
	}
	switch v.Kind {
	case KindArray:
		b.WriteByte('[')
		for i, e := range v.Elems {
			if i > 0 {
				b.WriteByte(',')
			}
			ws()
			respace(r, e, b)
			ws()
		}
		b.WriteByte(']')
	case KindObject:
		b.WriteByte('{')
		for i, p := range v.Pairs {
			if i > 0 {
				b.WriteByte(',')
			}
			ws()
			str(p.Key)
			ws()
			b.WriteByte(':')
			ws()
			respace(r, p.Val, b)
			ws()
		}
		b.WriteByte('}')
	case KindString:
		str(v.Str)
	default:
		b.Write(v.Append(nil))
	}
}

// treeText is the result of an accessor on the tree: its text for ->, and for ->> its characters, "" and false for NULL.
func treeText(v *Value) (raw string, found bool) {
	if v == nil {
		return "", false
	}
	return string(v.Append(nil)), true
}

func randPath(r *rand.Rand, v *Value) []string {
	var path []string
	for n := r.Intn(4); n > 0; n-- {
		switch {
		case v != nil && v.Kind == KindObject && len(v.Pairs) > 0 && r.Intn(4) > 0:
			p := v.Pairs[r.Intn(len(v.Pairs))]
			path, v = append(path, p.Key), p.Val
		case v != nil && v.Kind == KindArray && len(v.Elems) > 0 && r.Intn(4) > 0:
			i := r.Intn(len(v.Elems))
			path, v = append(path, strconv.Itoa(i-r.Intn(2)*len(v.Elems))), v.Elems[i]
		default:
			path = append(path, []string{"0", "-1", "x", "99", " 1", "", scanKeys[r.Intn(len(scanKeys))], "2147483648"}[r.Intn(8)])
			v = nil
		}
	}
	return path
}

// TestScanMatchesTree: the scanners answer as the tree walk of Decode does, on random documents, for the canonical text
// of a stored value and for the same value in another layout.
func TestScanMatchesTree(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for n := 0; n < 3000; n++ {
		canon, err := Canonical(randDoc(r, 4))
		if err != nil {
			t.Fatal(err)
		}
		v := Decode(canon)
		docs := []string{canon}
		if n%3 == 0 {
			var b strings.Builder
			respace(r, v, &b)
			docs = append(docs, b.String())
		}
		for _, doc := range docs {
			checkScan(t, r, doc, canon, v)
		}
	}
}

func checkScan(t *testing.T, r *rand.Rand, doc, canon string, v *Value) {
	t.Helper()
	// canonical turns the text that a scanner returns into the canonical text of the value, as the layout of doc may differ.
	canonical := func(raw string) string {
		c, err := Canonical(raw)
		if err != nil {
			t.Fatalf("%q: the scanner returned %q: %v", doc, raw, err)
		}
		return c
	}
	cmp := func(what string, raw string, found, ok bool, want *Value) {
		t.Helper()
		if !ok {
			t.Errorf("%s of %q: not ok", what, doc)
			return
		}
		wantRaw, wantFound := treeText(want)
		if found != wantFound || found && canonical(raw) != wantRaw {
			t.Errorf("%s of %q (canonical %q): %q, %v; want %q, %v", what, doc, canon, raw, found, wantRaw, wantFound)
			return
		}
		if !found {
			return
		}
		// ->> and #>>
		// A string is read whatever its layout; the text of the other kinds is that of the canonical text.
		if raw[0] != '"' {
			raw = canonical(raw)
		}
		s, notNull := RawText(raw)
		ws, wnotNull := want.Text()
		if s != ws || notNull != wnotNull {
			t.Errorf("%s text of %q: %q, %v; want %q, %v", what, doc, s, notNull, ws, wnotNull)
		}
	}

	keys := slices.Clone(scanKeys)
	keys = append(keys, "zz", "missing")
	for _, k := range keys {
		raw, found, ok := ScanField(doc, k)
		cmp(fmt.Sprintf("field %q", k), raw, found, ok, v.Field(k))
	}
	for i := int32(-9); i <= 9; i++ {
		raw, found, ok := ScanElement(doc, i)
		cmp(fmt.Sprintf("element %d", i), raw, found, ok, v.Element(i))
	}
	for n := 0; n < 20; n++ {
		path := randPath(r, v)
		raw, found, ok := ScanPath(doc, path)
		cmp(fmt.Sprintf("path %q", path), raw, found, ok, v.Path(path))
	}
	for n := 0; n < 12; n++ {
		var ks []string
		for j := r.Intn(4); j > 0; j-- {
			ks = append(ks, keys[r.Intn(len(keys))])
		}
		if v.Kind == KindObject && len(v.Pairs) > 0 && r.Intn(2) == 0 {
			ks = append(ks, v.Pairs[r.Intn(len(v.Pairs))].Key)
		}
		for _, all := range []bool{false, true} {
			got, ok := ScanExists(doc, ks, all)
			want := all
			for _, k := range ks {
				if Exists(v, k) != all {
					want = !all
					break
				}
			}
			if !ok || got != want {
				t.Errorf("exists %q all=%v of %q: %v, %v; want %v", ks, all, doc, got, ok, want)
			}
		}
	}
}

func TestScanMalformed(t *testing.T) {
	for _, doc := range []string{``, ` `, `{`, `{"a"`, `{"a":`, `{"a":1`, `{"a":1,`, `["a"`, `[1,`, `"abc`, `{"a" 1}`, `{1:2}`, `,`} {
		if _, _, ok := ScanField(doc, "zz"); ok && strings.HasPrefix(strings.TrimSpace(doc), "{") {
			t.Errorf("ScanField(%q) is ok", doc)
		}
		if _, _, ok := ScanElement(doc, 5); ok && strings.HasPrefix(strings.TrimSpace(doc), "[") {
			t.Errorf("ScanElement(%q) is ok", doc)
		}
	}
	for _, doc := range []string{``, `{`, `["a"`, `"abc`, `[1,`, `,`} {
		if _, _, ok := ScanPath(doc, nil); ok {
			t.Errorf("ScanPath(%q) is ok", doc)
		}
	}
	if _, _, ok := ScanElement(`[1 2]`, 5); ok {
		t.Error("ScanElement of [1 2] is ok")
	}
}
