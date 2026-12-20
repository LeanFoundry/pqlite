package pgjsonb

import (
	"slices"
	"testing"
)

// The sizes are pg_column_size of the jsonb constant and the offsets are the .id of
// jsonb_path_query_array(doc, 'strict $.** ? (@.type() == "object").keyvalue().id') on PostgreSQL 18.7, which is the
// offset of each non-empty object in the binary form, one for each object in the order of the path (the repeats of the
// pairs of an object are one entry here).
var layoutCases = []struct {
	doc  string
	size int
	ids  []int
}{
	{`{}`, 8, []int{}},
	{`[]`, 8, []int{}},
	{`{"a":1}`, 28, []int{0}},
	{`{"a":{"b":1}}`, 44, []int{0, 16}},
	{`[{"a":1},{"b":2}]`, 64, []int{12, 36}},
	{`{"a":"x","b":{"c":1}}`, 52, []int{0, 24}},
	{`["abc",{"a":1}]`, 44, []int{16}},
	{`["a",{"a":1}]`, 44, []int{16}},
	{`["ab",{"a":1}]`, 44, []int{16}},
	{`["abcd",{"a":1}]`, 44, []int{16}},
	{`["abcde",{"a":1}]`, 48, []int{20}},
	{`{"a":"x","b":{"c":"yy","d":{"e":"zzz","f":{"g":null}}}}`, 93, []int{0, 24, 48, 76}},
	{`{"a":null,"b":true,"c":false,"d":{"e":1}}`, 68, []int{0, 40}},
	{`[0,{"a":1}]`, 48, []int{20}},
	{`[1,{"a":1}]`, 48, []int{20}},
	{`[-1,{"a":1}]`, 48, []int{20}},
	{`[1.5,{"a":1}]`, 52, []int{24}},
	{`[12345,{"a":1}]`, 52, []int{24}},
	{`[123456789,{"a":1}]`, 52, []int{24}},
	{`[123456789012,{"a":1}]`, 52, []int{24}},
	{`[0.1,{"a":1}]`, 48, []int{20}},
	{`[0.00001,{"a":1}]`, 48, []int{20}},
	{`[100000000,{"a":1}]`, 48, []int{20}},
	{`[123456789012345678901234567890,{"a":1}]`, 64, []int{36}},
	{`[-123456789012345678901234567890.123456789,{"a":1}]`, 68, []int{40}},
	{`[1e100,{"a":1}]`, 48, []int{20}},
	{`[1e300,{"a":1}]`, 52, []int{24}},
	{`[1e-300,{"a":1}]`, 52, []int{24}},
	{`[1.000000000000000000000000000000000000000000000000000000000000000000000000001,{"a":1}]`, 88, []int{60}},
	{`[0.0000000000000000000000000000000000000000000000000000000000000000000000,{"a":1}]`, 48, []int{20}},
	{`[0.0000000000000000000000000000000000000000000000000000000000000000,{"a":1}]`, 48, []int{20}},
	{`[0.000000000000000000000000000000000000000000000000000000000000000,{"a":1}]`, 48, []int{20}},
	{`[1e252,{"a":1}]`, 48, []int{20}},
	{`[1e255,{"a":1}]`, 48, []int{20}},
	{`[1e256,{"a":1}]`, 52, []int{24}},
	{`[1e-256,{"a":1}]`, 52, []int{24}},
	{`[1e-260,{"a":1}]`, 52, []int{24}},
	{`[1.10,{"a":1}]`, 52, []int{24}},
	{`{"a":1,"b":2.5,"c":{"d":3,"e":[4,{"f":5}]}}`, 132, []int{0, 52, 104}},
	{`{"k":[[],[[]],[{}],[{"a":[{"b":{}}]}]]}`, 120, []int{0, 72, 96}},
	{`[[{"a":1}],[{"b":2}],{"c":3}]`, 108, []int{24, 56, 80}},
	{`{"é":"é","日本":{"語":"日本語"},"z":1}`, 80, []int{0, 52}},
	{`{"abcdefghijklmnopqrstuvwxyz":{"a":1},"b":"wxyz1"}`, 80, []int{0, 52}},
	{`{"a":"1234567","b":{"c":1},"d":[1,{"e":2}]}`, 112, []int{0, 40, 84}},
	{`[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31,32,33,34,35,{"a":1},{"b":2}]`, 484, []int{432, 456}},
	{`{"a":1,"b":2,"c":3,"d":4,"e":5,"f":6,"g":7,"h":8,"i":9,"j":10,"k":11,"l":12,"m":13,"n":14,"o":15,"p":16,"q":17,"r":18,"s":19,"t":20,"u":21,"v":22,"w":23,"x":24,"y":25,"z":26,"aa":27,"ab":28,"ac":29,"ad":30,"ae":31,"af":32,"ag":33,"ah":{"ai":1}}`, 612, []int{0, 584}},
	{`1`, 20, []int{}},
	{`"abc"`, 15, []int{}},
	{`1.5`, 22, []int{}},
	{`null`, 12, []int{}},
	{`true`, 12, []int{}},
	{`[1]`, 20, []int{}},
	{`"é"`, 14, []int{}},
	{`123456789012345678901234567890`, 34, []int{}},
}

// objectsInOrder is the non-empty objects of v in the order that $.** visits them.
func objectsInOrder(v *Value, out []*Value) []*Value {
	switch v.Kind {
	case KindObject:
		if len(v.Pairs) > 0 {
			out = append(out, v)
		}
		for _, p := range v.Pairs {
			out = objectsInOrder(p.Val, out)
		}
	case KindArray:
		for _, e := range v.Elems {
			out = objectsInOrder(e, out)
		}
	}
	return out
}

func TestBinaryLayout(t *testing.T) {
	for _, c := range layoutCases {
		canon, err := Canonical(c.doc)
		if err != nil {
			t.Fatalf("%s: %v", c.doc, err)
		}
		v := Decode(canon)
		if got := BinarySize(v); got != c.size {
			t.Errorf("BinarySize(%s) = %d, want %d", c.doc, got, c.size)
		}
		offs := NewLayout(v)
		got := []int{}
		for _, o := range objectsInOrder(v, nil) {
			off, ok := offs.Offset(o)
			if !ok {
				t.Errorf("Layout of %s has no object %v", c.doc, o)
				continue
			}
			got = append(got, off)
		}
		if !slices.Equal(got, c.ids) {
			t.Errorf("Layout of %s = %v, want %v", c.doc, got, c.ids)
		}
	}
}

// A lookup in any order finds each object, and a value that is not in the layout is not found.
func TestLayoutLookupOrder(t *testing.T) {
	v := Decode(`[{"a": 1}, {"b": {"c": 2}}, [], {}, {"d": [{"e": 3}]}]`)
	l := NewLayout(v)
	objs := objectsInOrder(v, nil)
	want := make([]int, len(objs))
	for i, o := range objs {
		want[i], _ = l.Offset(o)
	}
	for _, order := range [][]int{{3, 0, 2, 1, 4}, {4, 4, 0, 0}, {1, 3, 2}} {
		for _, i := range order {
			if got, ok := l.Offset(objs[i]); !ok || got != want[i] {
				t.Errorf("object %d: %d, %v, want %d", i, got, ok, want[i])
			}
		}
	}
	if _, ok := l.Offset(v.Elems[3]); ok {
		t.Error("an empty object is in the layout")
	}
	if got, want := LayoutBytes(v), int64(12*len(objs)); got != want {
		t.Errorf("LayoutBytes = %d, want %d", got, want)
	}
}
