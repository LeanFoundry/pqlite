package pgjsonb

import "testing"

func text(v *Value) string { return string(v.Append(nil)) }

// Concat follows IteratorConcat; the cases and results are those of golden types/json/jsonb_modify.
func TestConcat(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{`{"a":1}`, `{"b":2}`, `{"a": 1, "b": 2}`},
		{`{"a":1,"b":1}`, `{"b":2,"c":3}`, `{"a": 1, "b": 2, "c": 3}`}, // the second has the last word on a key
		{`{"a":{"x":1}}`, `{"a":{"y":2}}`, `{"a": {"y": 2}}`},          // no merge below the top level
		{`{}`, `{}`, `{}`},
		{`[1,2]`, `[3]`, `[1, 2, 3]`},
		{`[1]`, `[[2]]`, `[1, [2]]`},
		{`[]`, `[]`, `[]`},
		{`[1]`, `{"a":1}`, `[1, {"a": 1}]`},
		{`{"a":1}`, `[1]`, `[{"a": 1}, 1]`},
		{`{"a":1}`, `1`, `[{"a": 1}, 1]`},
		{`1`, `{"a":1}`, `[1, {"a": 1}]`},
		{`1`, `2`, `[1, 2]`}, // a raw scalar is an array of one element
		{`"a"`, `[1]`, `["a", 1]`},
		{`[1]`, `null`, `[1, null]`},
		{`null`, `null`, `[null, null]`},
		{`{}`, `[1]`, `[{}, 1]`}, // an empty object next to an array is an element
		{`[]`, `1`, `[1]`},       // an empty array next to a scalar is still concatenated
		{`{"a":1}`, `{}`, `{"a": 1}`},
		{`{}`, `{"a":1}`, `{"a": 1}`},
	} {
		if got := text(Concat(mustParse(t, c.a), mustParse(t, c.b))); got != c.want {
			t.Errorf("%s || %s = %s, want %s", c.a, c.b, got, c.want)
		}
	}
}

func TestDeleteKeys(t *testing.T) {
	for _, c := range []struct {
		doc  string
		keys []string
		want string
	}{
		{`{"a":1,"b":2,"c":3}`, []string{"b"}, `{"a": 1, "c": 3}`},
		{`{"a":1}`, []string{"x"}, `{"a": 1}`},
		{`["a","b","a",1]`, []string{"a"}, `["b", 1]`}, // every equal string element goes
		{`{}`, []string{"a"}, `{}`},
		{`[]`, []string{"a"}, `[]`},
		{`{"a":1,"b":2,"c":3}`, []string{"a", "c"}, `{"b": 2}`},
		{`["a","b","c"]`, []string{"a", "z"}, `["b", "c"]`},
		{`{"a":1}`, nil, `{"a": 1}`},
		{`{"a":{"b":1}}`, []string{"b"}, `{"a": {"b": 1}}`}, // nothing below the top level
		{`["1",1]`, []string{"1"}, `[1]`},                   // only a string element matches a key
		{`{"a":"b"}`, []string{"b"}, `{"a": "b"}`},          // a value is not a key
	} {
		got, err := DeleteKeys(mustParse(t, c.doc), c.keys)
		if err != nil || text(got) != c.want {
			t.Errorf("%s - %q = %v, %v; want %s", c.doc, c.keys, got, err, c.want)
		}
	}
	for _, doc := range []string{`"a"`, `1`, `null`} {
		if _, err := DeleteKeys(mustParse(t, doc), []string{"a"}); err == nil || err.Error() != "cannot delete from scalar" {
			t.Errorf("%s - 'a': %v, want cannot delete from scalar", doc, err)
		}
	}
}

func TestDeleteIndex(t *testing.T) {
	for _, c := range []struct {
		doc  string
		i    int32
		want string
	}{
		{`[1,2,3]`, 0, `[2, 3]`},
		{`[1,2,3]`, 2, `[1, 2]`},
		{`[1,2,3]`, -1, `[1, 2]`},
		{`[1,2,3]`, 3, `[1, 2, 3]`},  // past the end deletes nothing
		{`[1,2,3]`, -4, `[1, 2, 3]`}, // before the start deletes nothing either
		{`[1,2,3]`, -3, `[2, 3]`},
		{`[]`, 0, `[]`},
		{`[[1],[2]]`, 1, `[[1]]`},
		{`[1]`, -2147483648, `[1]`},
	} {
		got, err := DeleteIndex(mustParse(t, c.doc), c.i)
		if err != nil || text(got) != c.want {
			t.Errorf("%s - %d = %v, %v; want %s", c.doc, c.i, got, err, c.want)
		}
	}
	for _, c := range []struct{ doc, err string }{
		{`{"a":1}`, "cannot delete from object using integer index"},
		{`"a"`, "cannot delete from scalar"},
		{`{}`, "cannot delete from object using integer index"},
	} {
		if _, err := DeleteIndex(mustParse(t, c.doc), 1); err == nil || err.Error() != c.err {
			t.Errorf("%s - 1: %v, want %s", c.doc, err, c.err)
		}
	}
}

func TestStripNulls(t *testing.T) {
	const nested = `{"a":null,"b":1,"c":{"d":null,"e":[null,1]},"f":[null,{"g":null}]}`
	for _, c := range []struct {
		doc      string
		inArrays bool
		want     string
	}{
		{nested, false, `{"b": 1, "c": {"e": [null, 1]}, "f": [null, {}]}`},
		{nested, true, `{"b": 1, "c": {"e": [1]}, "f": [{}]}`},
		{`[null,1,[null]]`, false, `[null, 1, [null]]`},
		{`[null,1,[null]]`, true, `[1, []]`},
		{`null`, true, `null`}, // a scalar is returned as it is
		{`"x"`, false, `"x"`},
		{`{"a":null}`, false, `{}`},
		{`[]`, true, `[]`},
	} {
		if got := text(StripNulls(mustParse(t, c.doc), c.inArrays)); got != c.want {
			t.Errorf("strip_nulls(%s, %v) = %s, want %s", c.doc, c.inArrays, got, c.want)
		}
	}
}

// AppendIndent follows JsonbToCStringIndent; the texts are those of golden types/json/jsonb_modify.
func TestAppendIndent(t *testing.T) {
	for _, c := range []struct{ doc, want string }{
		{`1`, `1`},
		{`"s"`, `"s"`},
		{`[]`, "[\n]"},
		{`{}`, "{\n}"},
		{`[[]]`, "[\n    [\n    ]\n]"},
		{`{"a":1,"b":[1,2,{"c":null}],"d":{"e":{"f":"g"}},"h":[],"i":{}}`,
			"{\n    \"a\": 1,\n    \"b\": [\n        1,\n        2,\n        {\n            \"c\": null\n        }\n    ],\n" +
				"    \"d\": {\n        \"e\": {\n            \"f\": \"g\"\n        }\n    },\n    \"h\": [\n    ],\n    \"i\": {\n    }\n}"},
		{`[1,[2,[3]],{"a":[{"b":1}]}]`,
			"[\n    1,\n    [\n        2,\n        [\n            3\n        ]\n    ],\n    {\n        \"a\": [\n            {\n                \"b\": 1\n            }\n        ]\n    }\n]"},
	} {
		if got := string(mustParse(t, c.doc).AppendIndent(nil)); got != c.want {
			t.Errorf("pretty(%s) = %q, want %q", c.doc, got, c.want)
		}
	}
}
