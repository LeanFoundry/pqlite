package pgjsonb

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// pathOf is a path from its elements, where "<null>" is a NULL.
func pathOf(elems ...string) []PathElem {
	p := make([]PathElem, len(elems))
	for i, e := range elems {
		p[i] = PathElem{Text: e, Null: e == "<null>"}
	}
	return p
}

// SetPath follows setPath; each flag has its own cases. The results of the first five operations are those of
// golden types/json/jsonb_modify, the others come from reading jsonfuncs.c:5235-5690.
func TestSetPath(t *testing.T) {
	const (
		crt  = PathCreate
		rep  = PathReplace
		del  = PathDelete
		bef  = PathInsertBefore
		aft  = PathInsertAfter
		fill = PathCreate | PathFillGaps
	)
	for _, c := range []struct {
		doc  string
		path []string
		op   PathOp
		want string
	}{
		// PathCreate: replaces what exists, makes what is missing at the last element
		{`{"a":1}`, []string{"a"}, crt, `{"a": 9}`},
		{`{"a":1}`, []string{"b"}, crt, `{"a": 1, "b": 9}`},
		{`{}`, []string{"a"}, crt, `{"a": 9}`},
		{`[1,2,3]`, []string{"0"}, crt, `[9, 2, 3]`},
		{`[1,2,3]`, []string{"-1"}, crt, `[1, 2, 9]`},
		{`[1,2,3]`, []string{"5"}, crt, `[1, 2, 3, 9]`},  // past the end appends
		{`[1,2,3]`, []string{"-5"}, crt, `[9, 1, 2, 3]`}, // before the start prepends
		{`[]`, []string{"0"}, crt, `[9]`},
		{`{"a":{"b":1}}`, []string{"a", "x"}, crt, `{"a": {"b": 1, "x": 9}}`},
		{`{"a":{"b":1}}`, []string{"x", "y"}, crt, `{"a": {"b": 1}}`}, // a missing middle element does nothing
		{`{"a":1}`, []string{"a", "b"}, crt, `{"a": 1}`},              // nor does a scalar in the way
		{`{"a":[{"b":1},{"b":2}]}`, []string{"a", "1", "b"}, crt, `{"a": [{"b": 1}, {"b": 9}]}`},
		// PathReplace: only what exists
		{`{"a":1}`, []string{"a"}, rep, `{"a": 9}`},
		{`{"a":1}`, []string{"b"}, rep, `{"a": 1}`},
		{`[1,2,3]`, []string{"1"}, rep, `[1, 9, 3]`},
		{`[1,2,3]`, []string{"5"}, rep, `[1, 2, 3]`},
		{`[1,2,3]`, []string{"-5"}, rep, `[1, 2, 3]`},
		{`[]`, []string{"0"}, rep, `[]`},
		// PathDelete
		{`{"a":1,"b":2}`, []string{"a"}, del, `{"b": 2}`},
		{`{"a":{"b":1,"c":2}}`, []string{"a", "b"}, del, `{"a": {"c": 2}}`},
		{`{"a":[1,2,3]}`, []string{"a", "-1"}, del, `{"a": [1, 2]}`},
		{`{"a":1}`, []string{"x", "y"}, del, `{"a": 1}`},
		{`[1,2]`, []string{"5"}, del, `[1, 2]`},
		{`[1,2]`, []string{"-5"}, del, `[1, 2]`},
		{`[1,[2,3],{"k":[4,5]}]`, []string{"2", "k", "-1"}, del, `[1, [2, 3], {"k": [4]}]`},
		// PathInsertBefore and PathInsertAfter
		{`{"a":[0,1,2]}`, []string{"a", "1"}, bef, `{"a": [0, 9, 1, 2]}`},
		{`{"a":[0,1,2]}`, []string{"a", "1"}, aft, `{"a": [0, 1, 9, 2]}`},
		{`{"a":[0,1,2]}`, []string{"a", "-1"}, bef, `{"a": [0, 1, 9, 2]}`},
		{`{"a":[0,1,2]}`, []string{"a", "10"}, bef, `{"a": [0, 1, 2, 9]}`},
		{`[1,2]`, []string{"-5"}, bef, `[9, 1, 2]`},
		{`[1,2]`, []string{"5"}, aft, `[1, 2, 9]`},
		{`[]`, []string{"0"}, bef, `[9]`},
		{`{"a":1}`, []string{"b"}, bef, `{"a": 1, "b": 9}`}, // in an object both make the key
		{`{"a":1}`, []string{"b"}, aft, `{"a": 1, "b": 9}`},
		// PathCreate | PathFillGaps: positions past the end, and the whole of a missing path
		{`[]`, []string{"3"}, fill, `[null, null, null, 9]`},
		{`[1]`, []string{"3"}, fill, `[1, null, null, 9]`},
		{`[1,2]`, []string{"-1"}, fill, `[1, 9]`},
		{`[1,2]`, []string{"-5"}, fill, `[9, 1, 2]`},
		{`{"a":1}`, []string{"b", "c"}, fill, `{"a": 1, "b": {"c": 9}}`},
		{`{"a":1}`, []string{"b", "2"}, fill, `{"a": 1, "b": [null, null, 9]}`},
		{`{"a":[1]}`, []string{"a", "2", "b"}, fill, `{"a": [1, null, {"b": 9}]}`},
		{`{}`, []string{"a", "b", "0", "c"}, fill, `{"a": {"b": [{"c": 9}]}}`},
		{`[1]`, []string{"1", "x"}, fill, `[1, {"x": 9}]`},
		{`{"a":{"b":1}}`, []string{"a", "b"}, fill, `{"a": {"b": 9}}`},
	} {
		got, err := SetPath(mustParse(t, c.doc), pathOf(c.path...), mustParse(t, "9"), c.op)
		if err != nil || text(got) != c.want {
			t.Errorf("SetPath(%s, %q, op %#x) = %v, %v; want %s", c.doc, c.path, c.op, got, err, c.want)
		}
	}
}

func TestSetPathErrors(t *testing.T) {
	for _, c := range []struct {
		doc  string
		path []string
		op   PathOp
		want string
	}{
		{`{"a":1}`, []string{"a"}, PathInsertBefore, `cannot replace existing key`},
		{`{"a":1}`, []string{"a"}, PathInsertAfter, `cannot replace existing key`},
		{`[1,2]`, []string{"x"}, PathCreate, `path element at position 1 is not an integer: "x"`},
		{`{"a":[1]}`, []string{"a", "1.5"}, PathDelete, `path element at position 2 is not an integer: "1.5"`},
		{`[1]`, []string{"2147483648"}, PathReplace, `path element at position 1 is not an integer: "2147483648"`},
		{`{"a":1}`, []string{"<null>"}, PathDelete, `path element at position 1 is null`},
		{`{"a":1}`, []string{"a", "<null>"}, PathCreate, `path element at position 2 is null`},
		// PathFillGaps refuses a scalar in the way, and a raw scalar
		{`{"a":1}`, []string{"a", "b"}, PathCreate | PathFillGaps, `cannot replace existing key`},
		{`{"a":[1]}`, []string{"a", "0", "b"}, PathCreate | PathFillGaps, `cannot replace existing key`},
		{`1`, []string{"a"}, PathCreate | PathFillGaps, `cannot replace existing key`},
		// PathConsistentPosition refuses a position before the start
		{`[1,2]`, []string{"-3"}, PathCreate | PathConsistentPosition, `path element at position 1 is out of range: -3`},
		{`{"a":[1,2]}`, []string{"a", "-9"}, PathCreate | PathConsistentPosition, `path element at position 2 is out of range: -9`},
	} {
		_, err := SetPath(mustParse(t, c.doc), pathOf(c.path...), mustParse(t, "9"), c.op)
		if err == nil || err.Error() != c.want {
			t.Errorf("SetPath(%s, %q, op %#x): %v, want error %q", c.doc, c.path, c.op, err, c.want)
		}
	}
	// the other positions are fine with PathConsistentPosition
	for _, c := range []struct{ doc, path, want string }{
		{`[1,2]`, "-2", `[9, 2]`},
		{`[1,2]`, "5", `[1, 2, 9]`},
	} {
		got, err := SetPath(mustParse(t, c.doc), pathOf(c.path), mustParse(t, "9"), PathCreate|PathConsistentPosition)
		if err != nil || text(got) != c.want {
			t.Errorf("SetPath(%s, %s, consistent) = %v, %v; want %s", c.doc, c.path, got, err, c.want)
		}
	}
	// the error of the scalar in the way carries a detail
	_, err := SetPath(mustParse(t, `{"a":1}`), pathOf("a", "b"), mustParse(t, "9"), PathCreate|PathFillGaps)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Detail != "The path assumes key is a composite object, but it is a scalar value." {
		t.Errorf("the error of a scalar in the way: %#v", err)
	}
	// and the error of an existing key in an insert has a hint
	_, err = SetPath(mustParse(t, `{"a":1}`), pathOf("a"), mustParse(t, "9"), PathInsertAfter)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Hint != "Try using the function jsonb_set to replace key value." {
		t.Errorf("the error of an existing key: %#v", err)
	}
}

// A raw scalar is an array of one element, and without PathFillGaps the result is an array.
func TestSetPathRawScalar(t *testing.T) {
	for _, c := range []struct {
		doc, path string
		op        PathOp
		want      string
	}{
		{`1`, "0", PathCreate, `[9]`},
		{`1`, "0", PathInsertAfter, `[1, 9]`},
		{`1`, "0", PathDelete, `[]`},
		{`"s"`, "1", PathCreate, `["s", 9]`},
	} {
		got, err := SetPath(mustParse(t, c.doc), pathOf(c.path), mustParse(t, "9"), c.op)
		if err != nil || text(got) != c.want {
			t.Errorf("SetPath(%s, %s, op %#x) = %v, %v; want %s", c.doc, c.path, c.op, got, err, c.want)
		}
	}
}
