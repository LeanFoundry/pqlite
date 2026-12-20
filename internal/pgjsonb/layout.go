package pgjsonb

import "github.com/LeanFoundry/pqlite/internal/pgnum"

// The binary form of a jsonb value (jsonb.h, convertToJsonb in jsonb_util.c) is not kept: a value is stored as its
// text. The jsonpath method .keyvalue() gives the offset of an object inside that binary form as the "id" of its pairs,
// so the layout is worked out here without building the bytes: a container is a 4-byte header, then a 4-byte JEntry for
// each element (two for each pair of an object, keys first), then the data of the keys and the values in that order. A
// container and a numeric start at a multiple of 4 and the padding counts as the data of that element. The
// offsets are from the start of the root container, which is the first byte after the 4-byte varlena header, so the
// padding is the same as from the start of the datum.

type layout struct {
	l *Layout // nil to only measure
}

// align is INTALIGN.
func align(pos int) int { return (pos + 3) &^ 3 }

// scalar is convertJsonbScalar: the position after the data of a string, a numeric, a boolean or a null that starts at pos.
func (l *layout) scalar(v *Value, pos int) int {
	switch v.Kind {
	case KindString:
		return pos + len(v.Str)
	case KindNumber:
		// A number that numeric_in refused cannot be here; a size of the long header is the most it could be.
		size := 8
		if n, err := pgnum.Parse(v.Num); err == nil {
			size = n.StoredSize()
		}
		return align(pos) + size
	}
	return pos
}

// value is convertJsonbValue: the position after the element that starts at pos.
func (l *layout) value(v *Value, pos int) int {
	switch v.Kind {
	case KindArray, KindObject:
		return l.container(v, pos)
	}
	return l.scalar(v, pos)
}

// container is convertJsonbArray and convertJsonbObject.
func (l *layout) container(v *Value, pos int) int {
	pos = align(pos)
	if l.l != nil && v.Kind == KindObject && len(v.Pairs) > 0 {
		l.l.objs = append(l.l.objs, v)
		l.l.offs = append(l.l.offs, int32(pos))
	}
	if v.Kind == KindArray {
		pos += 4 + 4*len(v.Elems)
		for _, e := range v.Elems {
			pos = l.value(e, pos)
		}
		return pos
	}
	pos += 4 + 8*len(v.Pairs)
	for _, p := range v.Pairs {
		pos += len(p.Key)
	}
	for _, p := range v.Pairs {
		pos = l.value(p.Val, pos)
	}
	return pos
}

// Layout is the offsets of the objects of a value inside its binary form, which is the difference of the pointers
// to the containers that .keyvalue() takes (executeKeyValueMethod). Only the objects with a pair are kept, in the order
// of a walk of the document, in 12 bytes each: a pointer and an offset in two slices.
type Layout struct {
	objs []*Value
	offs []int32
	hint int // the object that the last lookup found
}

// LayoutBytes is the bytes that the Layout of v holds, which is known before it is made.
func LayoutBytes(v *Value) int64 { return 12 * countObjects(v) }

func countObjects(v *Value) (n int64) {
	switch v.Kind {
	case KindObject:
		if len(v.Pairs) > 0 {
			n++
		}
		for _, p := range v.Pairs {
			n += countObjects(p.Val)
		}
	case KindArray:
		for _, e := range v.Elems {
			n += countObjects(e)
		}
	}
	return n
}

// Bytes is what the Layout holds, as LayoutBytes gave it.
func (l *Layout) Bytes() int64 { return 12 * int64(len(l.objs)) }

// NewLayout works out the offsets of the objects of v. A scalar v has none.
func NewLayout(v *Value) *Layout {
	n := countObjects(v)
	l := &Layout{objs: make([]*Value, 0, n), offs: make([]int32, 0, n)}
	if v.Kind == KindArray || v.Kind == KindObject {
		(&layout{l: l}).container(v, 0)
	}
	return l
}

// Offset is the offset of the object c, which is in the value, inside its binary form. A lookup scans on from the object
// that the last one found, so that objects asked for in the order of the document cost a step each; any other
// order costs a scan of the objects in between.
func (l *Layout) Offset(c *Value) (int, bool) {
	n := len(l.objs)
	for i := 0; i < n; i++ {
		j := l.hint + i
		if j >= n {
			j -= n
		}
		if l.objs[j] == c {
			l.hint = j
			return int(l.offs[j]), true
		}
	}
	return 0, false
}

// BinarySize is the size in bytes of the jsonb datum of v, the varlena header included, as pg_column_size gives it
// for a value that is not compressed. A scalar document is an array of one element in the binary form.
func BinarySize(v *Value) int {
	l := &layout{}
	if v.Kind == KindArray || v.Kind == KindObject {
		return 4 + l.container(v, 0)
	}
	return 4 + l.container(&Value{Kind: KindArray, Elems: []*Value{v}}, 0)
}
