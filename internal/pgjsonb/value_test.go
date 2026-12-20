package pgjsonb

import (
	"errors"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func TestParseCanonical(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"b":1,"a":2}`, `{"a": 2, "b": 1}`},
		{`  { "a" : [ 1 , 2 ,  {"x":null} ] }  `, `{"a": [1, 2, {"x": null}]}`},
		{`[ ]`, `[]`},
		{`{ }`, `{}`},
		{`null`, `null`},
		{` true `, `true`},
		{`false`, `false`},
		{`"s"`, `"s"`},
		{"\n[\t1\n]\n", `[1]`},
		{`[1,[2,[3,[4]]],{"a":{"b":{"c":[]}}}]`, `[1, [2, [3, [4]]], {"a": {"b": {"c": []}}}]`},
	} {
		got, err := Canonical(c.in)
		if err != nil || got != c.want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

// Of repeated keys the last stays, also inside a nested object that a repeated key drops.
func TestParseDuplicateKeys(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"a":1,"a":2,"a":3}`, `{"a": 3}`},
		{`{"a":{"z":1,"y":2,"y":3},"a":{"k":1}}`, `{"a": {"k": 1}}`},
		{`{"a":1,"b":2,"a":3,"b":4}`, `{"a": 3, "b": 4}`},
		{`{"x":{"p":1,"p":2},"x2":1}`, `{"x": {"p": 2}, "x2": 1}`},
	} {
		got, err := Canonical(c.in)
		if err != nil || got != c.want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

// Keys are ordered by length in bytes, then by the bytes.
func TestParseKeyOrder(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"bb":1,"a":2,"c":3,"aa":4}`, `{"a": 2, "c": 3, "aa": 4, "bb": 1}`},
		{`{"":1," ":2,"A":3,"a":4,"B":5}`, `{"": 1, " ": 2, "A": 3, "B": 5, "a": 4}`},
		{`{"é":1,"z":2,"zz":3,"aé":4}`, `{"z": 2, "zz": 3, "é": 1, "aé": 4}`},
	} {
		got, err := Canonical(c.in)
		if err != nil || got != c.want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

// A number is read and printed by numeric: the display scale stays, the exponent goes, minus zero loses its sign.
func TestParseNumbers(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`1.0`, `1.0`},
		{`1.00`, `1.00`},
		{`1e3`, `1000`},
		{`1E-2`, `0.01`},
		{`-0`, `0`},
		{`0.0`, `0.0`},
		{`1.5e+2`, `150`},
		{`12345678901234567890123456789.123456789`, `12345678901234567890123456789.123456789`},
		{`1e-10`, `0.0000000001`},
		{`1e30`, `1000000000000000000000000000000`},
		{`-1.50`, `-1.50`},
		{`[0.10, -0.0, 1E+2, 10e-1]`, `[0.10, 0.0, 100, 1.0]`},
	} {
		got, err := Canonical(c.in)
		if err != nil || got != c.want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestParseEscapes(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`"a\tb\n\"q\"\\"`, `"a\tb\n\"q\"\\"`},
		{`"\u0001\u001f"`, `"\u0001\u001f"`},
		{`"\/"`, `"/"`},
		{`"\b\f\r"`, `"\b\f\r"`},
		{`"é€"`, `"é€"`},
		{`"😀"`, `"😀"`},
		{`"é€😀"`, `"é€😀"`},
		{`{"kA":"B"}`, `{"kA": "B"}`},
	} {
		got, err := Canonical(c.in)
		if err != nil || got != c.want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	v, err := Parse(`"aé\n"`)
	if err != nil || v.Kind != KindString || v.Str != "aé\n" {
		t.Errorf("Parse of an escaped string = %+v, %v", v, err)
	}
}

func TestParseTree(t *testing.T) {
	v, err := Parse(`{"b":[1,"x",null,true],"a":false}`)
	if err != nil || v.Kind != KindObject || len(v.Pairs) != 2 {
		t.Fatalf("Parse = %+v, %v", v, err)
	}
	if a := v.Pairs[0]; a.Key != "a" || a.Val.Kind != KindBool || a.Val.Bool {
		t.Errorf("first pair = %+v", a)
	}
	b := v.Pairs[1]
	if b.Key != "b" || b.Val.Kind != KindArray || len(b.Val.Elems) != 4 {
		t.Fatalf("second pair = %+v", b)
	}
	kinds := []Kind{KindNumber, KindString, KindNull, KindBool}
	for i, e := range b.Val.Elems {
		if e.Kind != kinds[i] {
			t.Errorf("element %d is kind %d, want %d", i, e.Kind, kinds[i])
		}
	}
	if n := b.Val.Elems[0]; n.Num != "1" {
		t.Errorf("number text = %q", n.Num)
	}
}

// Decode takes the text of a stored value as it is, with no number or key work, and Append gives it back.
func TestDecodeAppend(t *testing.T) {
	for _, s := range []string{
		`{"a": [1, 2.50, {"x": null}], "b": "s\n", "cc": true}`,
		`[]`, `{}`, `null`, `"x"`, `1.00`, `[[], {}, [[]], {"": {}}]`,
	} {
		v := Decode(s)
		if v == nil {
			t.Fatalf("Decode(%q) = nil", s)
		}
		if got := string(v.Append(nil)); got != s {
			t.Errorf("Append(Decode(%q)) = %q", s, got)
		}
	}
	// Not touched: a number that numeric would print differently, and keys out of jsonb order.
	if got := string(Decode(`{"b": 1e3, "a": 2}`).Append(nil)); got != `{"b": 1e3, "a": 2}` {
		t.Errorf("Decode changed its text: %q", got)
	}
	if v := Decode(`{bad`); v != nil {
		t.Errorf("Decode of bad text = %+v", v)
	}
	if got := string(Decode(`[1]`).Append([]byte("x"))); got != "x[1]" {
		t.Errorf("Append does not extend dst: %q", got)
	}
}

func TestParseErrors(t *testing.T) {
	deep := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
	for _, c := range []struct {
		in, code, msg, detail string
	}{
		{``, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", "The input string ended unexpectedly."},
		{`{`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", "The input string ended unexpectedly."},
		{`{"a":}`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Expected JSON value, but found "}".`},
		{`[1,]`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Expected JSON value, but found "]".`},
		{`{a:1}`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Token "a" is invalid.`},
		{`01`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Token "01" is invalid.`},
		{`1 2`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Expected end of input, but found "2".`},
		{`NaN`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Token "NaN" is invalid.`},
		{`"\ud83d"`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", "Unicode low surrogate must follow a high surrogate."},
		{`"\q"`, pgerr.InvalidTextRepresentation, "invalid input syntax for type json", `Escape sequence "\q" is invalid.`},
		{`"\u0000"`, pgerr.UntranslatableCharacter, "unsupported Unicode escape sequence", `\u0000 cannot be converted to text.`},
		{`{"a\u0000":1}`, pgerr.UntranslatableCharacter, "unsupported Unicode escape sequence", `\u0000 cannot be converted to text.`},
		{`[1e1000000]`, pgerr.NumericValueOutOfRange, "value overflows numeric format", ""},
		{deep(10001), pgerr.StatementTooComplex, "stack depth limit exceeded", ""},
	} {
		_, err := Parse(c.in)
		var pe *pgerr.Error
		if !errors.As(err, &pe) {
			t.Errorf("Parse(%.20q) = %v, want a pgerr.Error", c.in, err)
			continue
		}
		if pe.Code != c.code || pe.Message != c.msg || pe.Detail != c.detail {
			t.Errorf("Parse(%.20q) = %s %q %q, want %s %q %q", c.in, pe.Code, pe.Message, pe.Detail, c.code, c.msg, c.detail)
		}
		if _, err := Canonical(c.in); err == nil {
			t.Errorf("Canonical(%.20q) succeeded", c.in)
		}
	}
	if _, err := Parse(`{"a":` + deep(1000) + `}`); err != nil {
		t.Errorf("Parse of 1001 levels: %v", err)
	}
}

// TestBuildObject: the end of an object as pushJsonbValue makes it with skip_nulls (jsonb_util.c:1956), where only
// the top level loses its nulls and a null of a repeated key that comes last goes before the other values of the key.
func TestBuildObject(t *testing.T) {
	n, one, two := &Value{Kind: KindNull}, &Value{Kind: KindNumber, Num: "1"}, &Value{Kind: KindNumber, Num: "2"}
	nested := &Value{Kind: KindObject, Pairs: []Pair{{Key: "x", Val: n}}}
	for _, c := range []struct {
		name  string
		pairs []Pair
		skip  bool
		want  string
		dup   bool
	}{
		{"keeps nulls", []Pair{{"b", one}, {"a", n}}, false, `{"a": null, "b": 1}`, false},
		{"drops nulls", []Pair{{"b", one}, {"a", n}}, true, `{"b": 1}`, false},
		{"only nulls", []Pair{{"a", n}, {"b", n}}, true, `{}`, false},
		{"top level only", []Pair{{"a", nested}}, true, `{"a": {"x": null}}`, false},
		{"the later of equal keys stays", []Pair{{"a", one}, {"a", two}}, false, `{"a": 2}`, true},
		{"the later null of equal keys goes", []Pair{{"a", one}, {"b", two}, {"b", n}}, true, `{"a": 1, "b": 2}`, true},
		{"a leading null of equal keys goes", []Pair{{"b", one}, {"b", n}}, true, `{"b": 1}`, true},
		{"a longer key sorts last", []Pair{{"bb", one}, {"c", two}}, true, `{"c": 2, "bb": 1}`, false},
	} {
		v, dup := BuildObject(c.pairs, c.skip)
		if got := string(v.Append(nil)); got != c.want || dup != c.dup {
			t.Errorf("%s: %s, dup %v; want %s, dup %v", c.name, got, dup, c.want, c.dup)
		}
	}
}
