package pgjsonb

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
)

// Count is JB_ROOT_COUNT: the members of a container, 1 for a raw scalar.
func (v *Value) Count() int {
	switch v.Kind {
	case KindArray:
		return len(v.Elems)
	case KindObject:
		return len(v.Pairs)
	}
	return 1
}

// Concat is jsonb_concat, the operator || (jsonfuncs.c:4652, IteratorConcat :5107). Two objects give one object,
// where the second has the last word on a key both have. Any other pair gives an array: the elements of an array,
// and a scalar or an object as one element. An empty operand of the same kind as the other, which is not a raw scalar,
// gives the other operand itself.
func Concat(a, b *Value) *Value {
	if (a.Kind == KindObject) == (b.Kind == KindObject) {
		if a.Count() == 0 && isContainer(b) {
			return b
		}
		if b.Count() == 0 && isContainer(a) {
			return a
		}
	}
	if a.Kind == KindObject && b.Kind == KindObject {
		return Object(append(slices.Clone(a.Pairs), b.Pairs...))
	}
	elems := func(v *Value) []*Value {
		if v.Kind == KindArray {
			return v.Elems
		}
		return []*Value{v}
	}
	return &Value{Kind: KindArray, Elems: append(slices.Clone(elems(a)), elems(b)...)}
}

// DeleteKeys is jsonb_delete (jsonfuncs.c:4693, :4746): the object without the pairs whose key is one of keys, or
// the array without the elements that are strings equal to one of them. Nothing below the top level is touched. A
// scalar is an error, and v itself is the result when there is nothing to delete.
func DeleteKeys(v *Value, keys []string) (*Value, error) {
	if !isContainer(v) {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot delete from scalar")
	}
	if v.Count() == 0 || len(keys) == 0 {
		return v, nil
	}
	out := &Value{Kind: v.Kind}
	if v.Kind == KindObject {
		for _, p := range v.Pairs {
			if !slices.Contains(keys, p.Key) {
				out.Pairs = append(out.Pairs, p)
			}
		}
		return out, nil
	}
	for _, e := range v.Elems {
		if e.Kind != KindString || !slices.Contains(keys, e.Str) {
			out.Elems = append(out.Elems, e)
		}
	}
	return out, nil
}

// DeleteIndex is jsonb_delete_idx, the operator - with an integer (jsonfuncs.c:4833): the array without its i-th
// element, which a negative i counts from the end; one before the start is the first and one past the end deletes
// nothing. A scalar and an object are errors.
func DeleteIndex(v *Value, i int32) (*Value, error) {
	if !isContainer(v) {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot delete from scalar")
	}
	if v.Kind == KindObject {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot delete from object using integer index")
	}
	n := int64(len(v.Elems))
	if n == 0 {
		return v, nil
	}
	idx := int64(i)
	if idx < 0 {
		if -idx > n {
			idx = n
		} else {
			idx += n
		}
	}
	if idx >= n {
		return v, nil
	}
	return &Value{Kind: KindArray, Elems: slices.Delete(slices.Clone(v.Elems), int(idx), int(idx)+1)}, nil
}

// StripNulls is jsonb_strip_nulls (jsonfuncs.c:4569): the value without the object fields that are null, at any
// depth, and with inArrays without the null elements of arrays too. A scalar is returned as it is.
func StripNulls(v *Value, inArrays bool) *Value {
	switch v.Kind {
	case KindObject:
		out := &Value{Kind: KindObject}
		for _, p := range v.Pairs {
			if p.Val.Kind != KindNull {
				out.Pairs = append(out.Pairs, Pair{p.Key, StripNulls(p.Val, inArrays)})
			}
		}
		return out
	case KindArray:
		out := &Value{Kind: KindArray}
		for _, e := range v.Elems {
			if !inArrays || e.Kind != KindNull {
				out.Elems = append(out.Elems, StripNulls(e, inArrays))
			}
		}
		return out
	}
	return v
}

// AppendIndent is JsonbToCStringIndent (jsonb.c:484), the text of jsonb_pretty: each member of a container on a line
// of its own, indented by 4 spaces for each level, with "," between members and ": " after a key. A container with
// no member is its two brackets on two lines. A scalar is its text.
func (v *Value) AppendIndent(dst []byte) []byte {
	return v.appendIndent(dst, 0)
}

func appendLine(dst []byte, level int) []byte {
	dst = append(dst, '\n')
	for range level * 4 {
		dst = append(dst, ' ')
	}
	return dst
}

func (v *Value) appendIndent(dst []byte, level int) []byte {
	switch v.Kind {
	case KindArray:
		dst = append(dst, '[')
		for i, e := range v.Elems {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = e.appendIndent(appendLine(dst, level+1), level+1)
		}
		return append(appendLine(dst, level), ']')
	case KindObject:
		dst = append(dst, '{')
		for i, p := range v.Pairs {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = pgjson.AppendEscaped(appendLine(dst, level+1), p.Key)
			dst = p.Val.appendIndent(append(dst, ": "...), level+1)
		}
		return append(appendLine(dst, level), '}')
	}
	return v.Append(dst)
}
