package pgjsonb

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgjson"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// Field is getKeyJsonValueFromContainer (jsonb_util.c:400) on a value: the value of key in an object, nil for a
// missing key and for a value that is not an object. The pairs of a decoded stored value are in key order.
func (v *Value) Field(key string) *Value {
	if v.Kind != KindObject {
		return nil
	}
	i, ok := slices.BinarySearchFunc(v.Pairs, key, func(p Pair, k string) int { return comparePairKeys(p.Key, k) })
	if !ok {
		return nil
	}
	return v.Pairs[i].Val
}

// Element is getIthJsonbValueFromContainer (jsonb_util.c:468) with the negative index of jsonb_array_element
// (jsonfuncs.c:1020): a negative index counts from the end. A raw scalar is an array of one element, itself. nil
// is for an index out of range and for an object.
func (v *Value) Element(i int32) *Value {
	var n int64
	switch v.Kind {
	case KindObject:
		return nil
	case KindArray:
		n = int64(len(v.Elems))
	default:
		n = 1
	}
	idx := int64(i)
	if idx < 0 {
		idx += n
	}
	if idx < 0 || idx >= n {
		return nil
	}
	if v.Kind != KindArray {
		return v
	}
	return v.Elems[idx]
}

// Path is get_jsonb_path_all (jsonfuncs.c:1456) for a path without NULL elements: the value that the path names,
// nil for none. An element of the path is a key for an object and an integer for an array, nil for one that
// is not an integer; a scalar, raw or not, has nothing below it. An empty path names the value itself.
func (v *Value) Path(path []string) *Value {
	for _, p := range path {
		switch v.Kind {
		case KindObject:
			v = v.Field(p)
		case KindArray:
			i, ok := pgjson.PathIndex(p)
			if !ok {
				return nil
			}
			v = v.Element(int32(i))
		default:
			return nil
		}
		if v == nil {
			return nil
		}
	}
	return v
}

// Text is JsonbValueAsText (jsonfuncs.c:1904), the text of ->> and #>>: the characters of a string, the
// canonical text of the other kinds, and ok false for a jsonb null.
func (v *Value) Text() (s string, ok bool) {
	switch v.Kind {
	case KindNull:
		return "", false
	case KindString:
		return v.Str, true
	case KindNumber:
		return v.Num, true
	}
	return string(v.Append(nil)), true
}

// scalarEqual is equalsJsonbScalarValue (jsonb_util.c:274) for two scalars of the same kind; numbers are equal
// by value.
func scalarEqual(a, b *Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindString:
		return a.Str == b.Str
	case KindNumber:
		x, err1 := pgnum.Parse(a.Num)
		y, err2 := pgnum.Parse(b.Num)
		return err1 == nil && err2 == nil && pgnum.Cmp(x, y) == 0
	case KindBool:
		return a.Bool == b.Bool
	}
	return true // null
}

func isContainer(v *Value) bool { return v.Kind == KindArray || v.Kind == KindObject }

// Contains is jsonb_contains, the operator @> (jsonb_op.c:121, JsonbDeepContains, jsonb_util.c:1075): whether
// every part of b is in a. An object contains an object that has each of its keys with a contained value; an array
// contains an array of which each scalar is one of its elements and each container is contained in one of its
// container elements. A raw scalar is an array of one element, which an array contains and a raw scalar
// contains, but which contains no real array.
func Contains(a, b *Value) bool {
	if (a.Kind == KindObject) != (b.Kind == KindObject) {
		return false
	}
	return deepContains(a, b)
}

func deepContains(a, b *Value) bool {
	if a.Kind == KindObject && b.Kind == KindObject {
		if len(a.Pairs) < len(b.Pairs) {
			return false
		}
		for _, p := range b.Pairs {
			l := a.Field(p.Key)
			if l == nil || isContainer(l) != isContainer(p.Val) {
				return false
			}
			if isContainer(l) {
				if !deepContains(l, p.Val) {
					return false
				}
			} else if !scalarEqual(l, p.Val) {
				return false
			}
		}
		return true
	}
	if a.Kind == KindObject || b.Kind == KindObject {
		return false
	}
	// Two arrays, real or raw.
	aRaw, bRaw := !isContainer(a), !isContainer(b)
	if aRaw && !bRaw {
		return false
	}
	aElems, bElems := a.Elems, b.Elems
	if aRaw {
		aElems = []*Value{a}
	}
	if bRaw {
		bElems = []*Value{b}
	}
	for _, e := range bElems {
		if !isContainer(e) {
			if !slices.ContainsFunc(aElems, func(x *Value) bool { return !isContainer(x) && scalarEqual(x, e) }) {
				return false
			}
			continue
		}
		if !slices.ContainsFunc(aElems, func(x *Value) bool { return isContainer(x) && deepContains(x, e) }) {
			return false
		}
	}
	return true
}

// Exists is jsonb_exists, the operator ? (jsonb_op.c:21): whether key is a key of an object or a string element of
// an array, or the value itself when it is a string, which is the one element of a raw scalar. Nothing below the
// top level counts.
func Exists(v *Value, key string) bool {
	switch v.Kind {
	case KindObject:
		return v.Field(key) != nil
	case KindArray:
		return slices.ContainsFunc(v.Elems, func(e *Value) bool { return e.Kind == KindString && e.Str == key })
	case KindString:
		return v.Str == key
	}
	return false
}
