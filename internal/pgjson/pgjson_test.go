package pgjson

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The inputs, DETAILs and CONTEXTs are those of src/test/regress/expected/json.out of 18.7.
func TestValidateErrors(t *testing.T) {
	for _, c := range []struct{ in, detail, context string }{
		{`''`, `Token "'" is invalid.`, `JSON data, line 1: '...`},
		{`"abc`, `Token ""abc" is invalid.`, `JSON data, line 1: "abc`},
		{"\"abc\ndef\"", `Character with value 0x0a must be escaped.`, `JSON data, line 1: "abc`},
		{`"\v"`, `Escape sequence "\v" is invalid.`, `JSON data, line 1: "\v...`},
		{`01`, `Token "01" is invalid.`, `JSON data, line 1: 01`},
		{`1f2`, `Token "1f2" is invalid.`, `JSON data, line 1: 1f2`},
		{`0.x1`, `Token "0.x1" is invalid.`, `JSON data, line 1: 0.x1`},
		{`1.3ex100`, `Token "1.3ex100" is invalid.`, `JSON data, line 1: 1.3ex100`},
		{`[1,2,]`, `Expected JSON value, but found "]".`, `JSON data, line 1: [1,2,]`},
		{`[1,2`, `The input string ended unexpectedly.`, `JSON data, line 1: [1,2`},
		{`[1,[2]`, `The input string ended unexpectedly.`, `JSON data, line 1: [1,[2]`},
		{`{"abc"}`, `Expected ":", but found "}".`, `JSON data, line 1: {"abc"}`},
		{`{1:"abc"}`, `Expected string or "}", but found "1".`, `JSON data, line 1: {1...`},
		{`{"abc",1}`, `Expected ":", but found ",".`, `JSON data, line 1: {"abc",...`},
		{`{"abc"=1}`, `Token "=" is invalid.`, `JSON data, line 1: {"abc"=...`},
		{`{"abc"::1}`, `Expected JSON value, but found ":".`, `JSON data, line 1: {"abc"::...`},
		{`{"abc":1:2}`, `Expected "," or "}", but found ":".`, `JSON data, line 1: {"abc":1:...`},
		{`{"abc":1,3}`, `Expected string, but found "3".`, `JSON data, line 1: {"abc":1,3...`},
		{`true false`, `Expected end of input, but found "false".`, `JSON data, line 1: true false`},
		{`true, false`, `Expected end of input, but found ",".`, `JSON data, line 1: true,...`},
		{`truf`, `Token "truf" is invalid.`, `JSON data, line 1: truf`},
		{``, `The input string ended unexpectedly.`, `JSON data, line 1: `},
		{`    `, `The input string ended unexpectedly.`, `JSON data, line 1:     `},
		{`"\u12"`, `"\u" must be followed by four hexadecimal digits.`, `JSON data, line 1: "\u12"`},
		// A line other than the first, and the "..." that a long line gets.
		{"{\n  \"a\": x}", `Token "x" is invalid.`, `JSON data, line 2:   "a": x...`},
		{`{"abcdefghijklmnopqrstuvwxyz": "abcdefghijklmnopqrstuvwxyz", "k": ?}`, `Token "?" is invalid.`,
			`JSON data, line 1: ...qrstuvwxyz": "abcdefghijklmnopqrstuvwxyz", "k": ?...`},
	} {
		err := Validate(c.in)
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Errorf("%q: error %v, want a *pgerr.Error", c.in, err)
			continue
		}
		if pe.Code != pgerr.InvalidTextRepresentation || pe.Message != "invalid input syntax for type json" ||
			pe.Detail != c.detail || pe.Where != c.context {
			t.Errorf("%q: got %s %q DETAIL %q CONTEXT %q\nwant DETAIL %q CONTEXT %q", c.in, pe.Code, pe.Message, pe.Detail, pe.Where, c.detail, c.context)
		}
	}
}

func TestValidateAccepts(t *testing.T) {
	for _, in := range []string{`1`, ` -1.5e+3 `, `"é😀\n"`, `"\u0000"`, `"\ud800"`, `[]`, `{}`, `[1,[2,{"a":[null,true,false]}]]`, "\t\r\n 0 "} {
		if err := Validate(in); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestDepth(t *testing.T) {
	if err := Validate(strings.Repeat("[", MaxDepth) + strings.Repeat("]", MaxDepth)); err != nil {
		t.Errorf("depth %d: %v", MaxDepth, err)
	}
	err := Validate(strings.Repeat("[", MaxDepth+1) + strings.Repeat("]", MaxDepth+1))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.StatementTooComplex || pe.Hint == "" {
		t.Errorf("depth %d: %v", MaxDepth+1, err)
	}
}

func TestUnicodeEscapes(t *testing.T) {
	// The lexer that decodes strings refuses what text cannot hold; json_in's does not look.
	for _, c := range []struct{ in, msg, detail string }{
		{`"\u0000"`, "unsupported Unicode escape sequence", `\u0000 cannot be converted to text.`},
		{`"\ud800A"`, "invalid input syntax for type json", "Unicode low surrogate must follow a high surrogate."},
		{`"\udc00"`, "invalid input syntax for type json", "Unicode low surrogate must follow a high surrogate."},
		{`"\ud800\ud800"`, "invalid input syntax for type json", "Unicode high surrogate must not follow a high surrogate."},
		{`"\ud800"`, "invalid input syntax for type json", "Unicode low surrogate must follow a high surrogate."},
	} {
		_, _, err := ObjectField(`{"a":`+c.in+`}`, "a", true)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Message != c.msg || pe.Detail != c.detail {
			t.Errorf("%s: %v", c.in, err)
		}
	}
	got, ok, err := ObjectField(`{"a":"é😀\/\n"}`, "a", true)
	if err != nil || !ok || got != "é😀/\n" {
		t.Errorf("decoded %q %v %v", got, ok, err)
	}
}

func TestEscape(t *testing.T) {
	if got := string(AppendEscaped(nil, "a\"b\\c\b\f\n\r\t\x01\x1f é\x7f")); got != `"a\"b\\c\b\f\n\r\t\u0001\u001f é`+"\x7f"+`"` {
		t.Errorf("got %s", got)
	}
}

func TestGetters(t *testing.T) {
	type r struct {
		v  string
		ok bool
	}
	obj := ` {"a": 1, "b": {"c": [10, 20, {"d": "x\ty"}], "n": null}, "s": "q\"", "a": 2, "e": [], "u": "é"} `
	for _, c := range []struct {
		doc    string
		path   []string
		asText bool
		want   r
	}{
		{obj, []string{"a"}, false, r{"2", true}}, // the last of two equal keys
		{obj, []string{"b", "c", "1"}, false, r{"20", true}},
		{obj, []string{"b", "c", "-1", "d"}, true, r{"x\ty", true}},
		{obj, []string{"b", "c", "-1", "d"}, false, r{`"x\ty"`, true}},
		{obj, []string{"b", "c", "-4"}, false, r{"", false}},
		{obj, []string{"b", "c", "x"}, false, r{"", false}},
		{obj, []string{"b", "n"}, false, r{"null", true}},
		{obj, []string{"b", "n"}, true, r{"", false}},
		{obj, []string{"s"}, true, r{`q"`, true}},
		{obj, []string{"s"}, false, r{`"q\""`, true}},
		{obj, []string{"e"}, false, r{"[]", true}},
		{obj, []string{"b", "c", "0", "x"}, false, r{"", false}},
		{obj, []string{"missing"}, false, r{"", false}},
		{obj, []string{}, false, r{`{"a": 1, "b": {"c": [10, 20, {"d": "x\ty"}], "n": null}, "s": "q\"", "a": 2, "e": [], "u": "é"}`, true}},
		{`[1,2]`, []string{}, false, r{`[1,2]`, true}},
		{`  "s"  `, []string{}, false, r{`  "s"`, true}},
		{`  "s"  `, []string{}, true, r{`s`, true}},
		{`  null `, []string{}, true, r{``, false}},
		{`[1, [2, 3]]`, []string{" 1", "+0"}, false, r{"2", true}},
		{`[1, [2, 3]]`, []string{"1", "99999999999"}, false, r{"", false}},
		{`[1]`, []string{""}, false, r{"", false}},
	} {
		v, ok, err := ExtractPath(c.doc, c.path, c.asText)
		if err != nil || (r{v, ok}) != c.want {
			t.Errorf("%q %q: got %q %v %v, want %v", c.doc, c.path, v, ok, err, c.want)
		}
	}
	if v, ok, err := ObjectField(`[1]`, "a", false); v != "" || ok || err != nil {
		t.Errorf("field of an array: %q %v %v", v, ok, err)
	}
	if v, ok, err := ArrayElement(`{"a":1}`, 0, false); v != "" || ok || err != nil {
		t.Errorf("element of an object: %q %v %v", v, ok, err)
	}
	for _, c := range []struct {
		doc  string
		i    int32
		text bool
		want r
	}{
		{`[1, "a", null]`, 1, false, r{`"a"`, true}},
		{`[1, "a", null]`, 1, true, r{`a`, true}},
		{`[1, "a", null]`, 2, false, r{`null`, true}},
		{`[1, "a", null]`, 2, true, r{``, false}},
		{`[1, "a", null]`, -1, false, r{`null`, true}},
		{`[1, "a", null]`, -3, false, r{`1`, true}},
		{`[1, "a", null]`, -4, false, r{``, false}},
		{`[1, "a", null]`, 3, false, r{``, false}},
	} {
		v, ok, err := ArrayElement(c.doc, c.i, c.text)
		if err != nil || (r{v, ok}) != c.want {
			t.Errorf("%q [%d]: got %q %v %v, want %v", c.doc, c.i, v, ok, err, c.want)
		}
	}
}

func TestArrayLengthTypeOfStrip(t *testing.T) {
	if n, err := ArrayLength(`[1,[2,3],{}]`); n != 3 || err != nil {
		t.Errorf("length %d %v", n, err)
	}
	for in, msg := range map[string]string{`{}`: "cannot get array length of a non-array", `1`: "cannot get array length of a scalar"} {
		if _, err := ArrayLength(in); err == nil || err.(*pgerr.Error).Message != msg || err.(*pgerr.Error).Code != pgerr.InvalidParameterValue {
			t.Errorf("%s: %v", in, err)
		}
	}
	for in, want := range map[string]string{`{}`: "object", ` [1]`: "array", `"s"`: "string", `-1.5`: "number", `true`: "boolean", `false`: "boolean", `null`: "null"} {
		if got, err := TypeOf(in); got != want || err != nil {
			t.Errorf("typeof %s: %q %v", in, got, err)
		}
	}
	for _, c := range []struct {
		in       string
		inArrays bool
		want     string
	}{
		{`{"a":null,"b":{"c":null,"d":1},"e":[null]}`, false, `{"b":{"d":1},"e":[null]}`},
		{`{"a":null,"b":{"c":null,"d":1},"e":[null]}`, true, `{"b":{"d":1},"e":[]}`},
		{`[1, null, {"x": null, "y": "é\n"}, null]`, true, `[1,{"y":"é\n"}]`},
		{`[null, 1]`, true, `[1]`},
		{`{ "a" : [ null , null ] }`, true, `{"a":[]}`},
		{`null`, true, `null`},
		{` "s" `, false, `"s"`},
	} {
		if got, err := StripNulls(c.in, c.inArrays); got != c.want || err != nil {
			t.Errorf("strip %s %v: %q %v, want %q", c.in, c.inArrays, got, err, c.want)
		}
	}
}
