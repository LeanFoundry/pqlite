package pgjsonb

import "testing"

func mustParse(t *testing.T, s string) *Value {
	t.Helper()
	v, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return v
}

// Contains follows JsonbDeepContains; the cases are those of golden types/json/jsonb_ops.
func TestContains(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{`{"a":1,"b":2}`, `{"a":1}`, true},
		{`{"a":1}`, `{"a":1,"b":2}`, false},
		{`{"a":1}`, `{}`, true},
		{`{}`, `{}`, true},
		{`{"a":1}`, `{"a":1.0}`, true}, // numbers are equal by value
		{`{"a":{"b":1,"c":2}}`, `{"a":{"b":1}}`, true},
		{`{"a":{"b":1}}`, `{"a":{}}`, true},
		{`{"a":{"b":1}}`, `{"b":1}`, false}, // the key is not at the top
		{`{"a":1}`, `{"a":null}`, false},
		{`{"a":null}`, `{"a":null}`, true},
		{`{"a":[]}`, `{"a":{}}`, false}, // an array does not contain an object
		{`{"a":true}`, `{"a":"true"}`, false},
		{`{"a":[1,2]}`, `{"a":[2]}`, true},
		{`{"a":[1,2]}`, `{"a":2}`, false}, // a scalar is not contained in an array as a pair value
		// arrays: elements in any order and number, a scalar and a container
		{`[1,2,3]`, `[3,1]`, true},
		{`[1,2,3]`, `[1,1,1]`, true},
		{`[1,2,3]`, `[4]`, false},
		{`[1,2,3]`, `[]`, true},
		{`[]`, `[]`, true},
		{`[1,[2]]`, `[[2]]`, true},
		{`[[1,2],[3]]`, `[[1]]`, true},
		{`[[1,2],[3]]`, `[[1,3]]`, false},
		{`[[1,2],[3]]`, `[1]`, false}, // a scalar is not found inside a nested array
		{`[[1,2]]`, `[[]]`, true},
		{`[1]`, `[[]]`, false},
		{`[{"a":1,"b":2},{"c":3}]`, `[{"a":1}]`, true},
		{`[{"a":1,"b":2},{"c":3}]`, `[{"a":1,"c":3}]`, false}, // each container is matched by one element
		{`[{"a":1}]`, `{"a":1}`, false},
		{`{"a":[1]}`, `[1]`, false},
		// a raw scalar is an array of one element
		{`[1,2,3]`, `2`, true},
		{`2`, `[2]`, false}, // a raw scalar contains no real array
		{`2`, `2`, true},
		{`"a"`, `"a"`, true},
		{`"a"`, `"b"`, false},
		{`null`, `null`, true},
		{`1`, `"1"`, false},
		{`1`, `1.00`, true},
		{`[1]`, `{"a":1}`, false},
		{`{}`, `[]`, false},
		{`[]`, `{}`, false},
		{`[1,2]`, `1`, true},
		{`[1,2]`, `{"a":1}`, false},
	} {
		if got := Contains(mustParse(t, c.a), mustParse(t, c.b)); got != c.want {
			t.Errorf("%s @> %s = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// Exists is true for a key of an object, a string element of an array and a raw scalar string, at the top level only.
func TestExists(t *testing.T) {
	for _, c := range []struct {
		doc, key string
		want     bool
	}{
		{`{"a":1,"b":null}`, "a", true},
		{`{"a":1,"b":null}`, "b", true},
		{`{"a":1}`, "c", false},
		{`{"a":{"c":1}}`, "c", false},
		{`{"1":0}`, "1", true},
		{`{"":0}`, "", true},
		{`["a","b"]`, "a", true},
		{`["a",1]`, "1", false}, // a number is not a string
		{`[["a"]]`, "a", false},
		{`[null]`, "null", false},
		{`"a"`, "a", true},
		{`"a"`, "b", false},
		{`1`, "1", false},
		{`null`, "null", false},
		{`true`, "true", false},
		{`[]`, "", false},
		{`["x","é"]`, "é", true},
	} {
		if got := Exists(mustParse(t, c.doc), c.key); got != c.want {
			t.Errorf("%s ? %q = %v, want %v", c.doc, c.key, got, c.want)
		}
	}
}

// Path and Element follow jsonb_get_element and jsonb_array_element: a raw scalar is an array of one for ->, and
// has nothing below it for a path.
func TestPath(t *testing.T) {
	doc := mustParse(t, `{"a":[1,2,{"d":"e"}],"1":"one"}`)
	for _, c := range []struct {
		path []string
		want string // "" for none
	}{
		{nil, `{"1": "one", "a": [1, 2, {"d": "e"}]}`},
		{[]string{"a", "2", "d"}, `"e"`},
		{[]string{"a", "-1", "d"}, `"e"`},
		{[]string{"a", " 1"}, `2`},
		{[]string{"a", "one"}, ``},
		{[]string{"a", "-2147483648"}, ``},
		{[]string{"a", "5"}, ``},
		{[]string{"a", "0", "x"}, ``},
		{[]string{"1"}, `"one"`},
		{[]string{"zz"}, ``},
	} {
		got := ""
		if v := doc.Path(c.path); v != nil {
			got = string(v.Append(nil))
		}
		if got != c.want {
			t.Errorf("Path(%q) = %q, want %q", c.path, got, c.want)
		}
	}
	if mustParse(t, `"x"`).Path([]string{"0"}) != nil {
		t.Error("a path below a raw scalar found a value")
	}
	for _, c := range []struct {
		doc  string
		i    int32
		want string
	}{
		{`"x"`, 0, `"x"`}, {`"x"`, -1, `"x"`}, {`"x"`, 1, ``}, {`"x"`, -2, ``}, {`{"a":1}`, 0, ``},
		{`[1,2]`, -2, `1`}, {`[1,2]`, -3, ``}, {`[1,2]`, 2, ``},
	} {
		got := ""
		if v := mustParse(t, c.doc).Element(c.i); v != nil {
			got = string(v.Append(nil))
		}
		if got != c.want {
			t.Errorf("%s -> %d = %q, want %q", c.doc, c.i, got, c.want)
		}
	}
}
