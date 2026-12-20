package pgjsonb

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func keyOf(t *testing.T, s string) []byte {
	t.Helper()
	v, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	k, err := Key(v)
	if err != nil {
		t.Fatalf("Key(%q): %v", s, err)
	}
	return k
}

// The 36 values of golden types/json/jsonb_cmp, by id, sort as the recorded SELECT id, j FROM jb_cmp ORDER BY j, id
// (id 28 is NULL). The ids that are equal are 5/6/30, 12/31, 20/32 and 23/24.
func TestKeyOrderGolden(t *testing.T) {
	docs := map[int]string{
		1: `null`, 2: `"a"`, 3: `"b"`, 4: `"ab"`, 5: `1`, 6: `1.0`, 7: `-5`, 8: `100`, 9: `true`, 10: `false`,
		11: `[]`, 12: `[1]`, 13: `[1,2]`, 14: `[2]`, 15: `["a"]`, 16: `[null]`, 17: `[[1]]`, 18: `[{"a":1}]`,
		19: `{}`, 20: `{"a":1}`, 21: `{"a":2}`, 22: `{"b":1}`, 23: `{"a":1,"b":2}`, 24: `{"b":2,"a":1}`,
		25: `{"aa":0}`, 26: `{"a":[1,2]}`, 27: `{"a":{"x":1}}`, 29: `"A"`, 30: `1.00`, 31: `[1.0]`, 32: `{"a":1.0}`,
		33: `""`, 34: `[true,false]`, 35: `[1,"a",null]`, 36: `12345678901234567890.5`,
	}
	want := []int{11, 1, 33, 29, 2, 4, 3, 7, 5, 6, 30, 8, 36, 10, 9, 16, 15, 12, 31, 14, 17, 18, 13, 34, 35,
		19, 20, 32, 21, 26, 27, 25, 22, 23, 24}
	keys := map[int][]byte{}
	ids := make([]int, 0, len(docs))
	for id, d := range docs {
		keys[id] = keyOf(t, d)
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int) int {
		if c := bytes.Compare(keys[a], keys[b]); c != 0 {
			return c
		}
		return a - b
	})
	if !slices.Equal(ids, want) {
		t.Errorf("order %v, want %v", ids, want)
	}
	for _, g := range [][]int{{5, 6, 30}, {12, 31}, {20, 32}, {23, 24}} {
		for _, id := range g[1:] {
			if !bytes.Equal(keys[g[0]], keys[id]) {
				t.Errorf("keys of %d and %d differ", g[0], id)
			}
		}
	}
	if len(ids) != 35 {
		t.Errorf("%d values, want 35", len(ids))
	}
}

func TestKeyEdges(t *testing.T) {
	for _, c := range []struct {
		lo, hi string
		why    string
	}{
		{`[]`, `null`, "top-level [] is below null"},
		{`[]`, `""`, "top-level [] is below every scalar"},
		{`[null]`, `[[]]`, "a nested array is above null"},
		{`1`, `[1]`, "a raw scalar is below an array of the same count"},
		{`"a"`, `[1,2]`, "a scalar is below an array of two elements"},
		{`true`, `[1]`, "a scalar is below an array"},
		{`[1,2]`, `{}`, "an array is below an object"},
		{`{"b":0}`, `{"a":1,"c":0}`, "an object of fewer pairs is first"},
		{`{"a":"x"}`, `{"a":1}`, "a string is below a number"},
		{`{"b":0,"zz":0}`, `{"c":0,"aa":0}`, "object pairs are compared in stored order, by key length: the first keys are b and c"},
		{`{"zz":1}`, `{"b":0,"a":1}`, "fewer pairs first, whatever the keys"},
		{`"B"`, `"a"`, "strings compare as bytes"},
		{`"ab"`, `"abc"`, "a string that starts another is first"},
		{`-1`, `0`, "negative below zero"},
		{`0.1`, `0.10001`, "numbers by value"},
		{`-1.0001`, `-1`, "negative numbers by value"},
		{`false`, `true`, "false below true"},
	} {
		lo, hi := keyOf(t, c.lo), keyOf(t, c.hi)
		if bytes.Compare(lo, hi) >= 0 {
			t.Errorf("%s: key of %s is not below key of %s", c.why, c.lo, c.hi)
		}
	}
}

// 1 and 1.0 and 1.00 are equal, as are objects that differ in key order or number scale only. A raw scalar is
// not an array of that element.
func TestKeyEqual(t *testing.T) {
	for _, g := range [][]string{
		{`1`, `1.0`, `1.00`, `1e0`, `10e-1`},
		{`0`, `-0`, `0.0`},
		{`{"a":1,"b":2}`, `{"b":2,"a":1}`, `{ "b" : 2.0 , "a" : 1 }`},
		{`[1,[2.0]]`, `[1.0,[2]]`},
		{`{"a":{"y":1,"x":2}}`, `{"a":{"x":2,"y":1}}`},
	} {
		first := keyOf(t, g[0])
		for _, s := range g[1:] {
			if !bytes.Equal(first, keyOf(t, s)) {
				t.Errorf("keys of %s and %s differ", g[0], s)
			}
		}
	}
	if bytes.Equal(keyOf(t, `1`), keyOf(t, `[1]`)) {
		t.Error("a raw scalar and an array of it have the same key")
	}
	if bytes.Equal(keyOf(t, `{"a":1}`), keyOf(t, `{"a":1.5}`)) {
		t.Error("different numbers have the same key")
	}
}

// A key that passes MaxKey is 54000.
func TestKeyTooLarge(t *testing.T) {
	v := &Value{Kind: KindString, Str: strings.Repeat("x", MaxKey)}
	_, err := Key(v)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.ProgramLimitExceeded {
		t.Errorf("Key of a string of MaxKey bytes: %v", err)
	}
	if _, err := Key(&Value{Kind: KindString, Str: strings.Repeat("x", MaxKey/2)}); err != nil {
		t.Error(err)
	}
}
