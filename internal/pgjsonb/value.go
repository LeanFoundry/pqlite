// Package pgjsonb is the jsonb type of PostgreSQL 18.7 (jsonb.c, jsonb_util.c): the value tree, jsonb_in with
// its error reports, and the canonical text that pqlite stores. A jsonb value is stored as its canonical
// output text, so the text of a sub-value of a stored value is canonical as well.
package pgjsonb

import (
	"cmp"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgjson"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// Kind is the type of a Value: jbvNull, jbvString, jbvNumeric, jbvBool, jbvArray and jbvObject (jsonb.h:229).
type Kind uint8

const (
	KindNull Kind = iota
	KindString
	KindNumber
	KindBool
	KindArray
	KindObject
)

// Value is a jsonb value as a tree. A document that is a scalar is the scalar itself: PostgreSQL's raw scalar
// pseudo-array is a matter of the sort key and of containment, not of the tree.
type Value struct {
	Kind  Kind
	Str   string   // KindString: the de-escaped text
	Num   string   // KindNumber: the text numeric_out gives (Decode keeps the text it reads)
	Bool  bool     // KindBool
	Elems []*Value // KindArray
	Pairs []Pair   // KindObject, ordered by key length, then key bytes, with each key once
}

// Pair is a key and value of an object.
type Pair struct {
	Key string
	Val *Value
}

// builder is the semantic action of the parser: it makes a Value of the events of the lexer. trusted is for the
// text of a stored value, which is in canonical form already: numbers and key order are not touched.
type builder struct {
	trusted bool
	stack   []*Value
	key     string
	root    *Value
}

func (b *builder) add(v *Value) {
	if len(b.stack) == 0 {
		b.root = v
		return
	}
	top := b.stack[len(b.stack)-1]
	if top.Kind == KindArray {
		top.Elems = append(top.Elems, v)
	} else {
		top.Pairs = append(top.Pairs, Pair{b.key, v})
	}
}

func (b *builder) push(k Kind) error {
	v := &Value{Kind: k}
	b.add(v)
	b.stack = append(b.stack, v)
	return nil
}

func (b *builder) pop() *Value {
	v := b.stack[len(b.stack)-1]
	b.stack = b.stack[:len(b.stack)-1]
	return v
}

func (b *builder) sem() *pgjson.Sem {
	return &pgjson.Sem{
		ObjectStart: func() error { return b.push(KindObject) },
		ObjectEnd: func() error {
			if v := b.pop(); !b.trusted {
				v.Pairs = uniqueify(v.Pairs)
			}
			return nil
		},
		ArrayStart:       func() error { return b.push(KindArray) },
		ArrayEnd:         func() error { b.pop(); return nil },
		ObjectFieldStart: func(fname string, _ bool) error { b.key = fname; return nil },
		Scalar: func(token string, tok pgjson.TokenType) error {
			switch tok {
			case pgjson.TokString:
				b.add(&Value{Kind: KindString, Str: token})
			case pgjson.TokNumber:
				if !b.trusted {
					// numeric_in, which rejects what numeric cannot hold, and numeric_out
					n, err := pgnum.Parse(token)
					if err != nil {
						return err
					}
					token = n.String()
				}
				b.add(&Value{Kind: KindNumber, Num: token})
			case pgjson.TokTrue:
				b.add(&Value{Kind: KindBool, Bool: true})
			case pgjson.TokFalse:
				b.add(&Value{Kind: KindBool})
			default:
				b.add(&Value{Kind: KindNull})
			}
			return nil
		},
	}
}

// comparePairKeys is lengthCompareJsonbStringValue (jsonb_util.c:2063): a shorter key is less, equal lengths
// compare as bytes.
func comparePairKeys(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// uniqueify is uniqueifyJsonbObject (jsonb_util.c:1920): the pairs sorted by key, where of equal keys the last
// one of the input stays.
func uniqueify(p []Pair) []Pair {
	if len(p) < 2 {
		return p
	}
	slices.SortStableFunc(p, func(a, b Pair) int { return comparePairKeys(a.Key, b.Key) })
	out := p[:0]
	for i, x := range p {
		if i+1 < len(p) && p[i+1].Key == x.Key {
			continue
		}
		out = append(out, x)
	}
	clear(p[len(out):])
	return out
}

// BuildObject is the end of an object that pushJsonbValue builds with unique_keys and skip_nulls (uniqueifyJsonbObject,
// jsonb_util.c:1956): the pairs sorted by key, where of equal keys the later pair comes first, and dup tells that a
// key was repeated. With skipNulls the leading pairs whose value is a JSON null go, and so does every other pair
// that has one or whose key is that of the pair before it. Only the top level is touched. It reorders p.
func BuildObject(p []Pair, skipNulls bool) (v *Value, dup bool) {
	if len(p) > 1 {
		slices.SortStableFunc(p, func(a, b Pair) int { return comparePairKeys(a.Key, b.Key) })
		for i := 0; i < len(p); {
			j := i + 1
			for j < len(p) && p[j].Key == p[i].Key {
				j++
			}
			if j-i > 1 {
				dup = true
				slices.Reverse(p[i:j])
			}
			i = j
		}
	}
	if !skipNulls {
		return &Value{Kind: KindObject, Pairs: uniqueifyFirst(p)}, dup
	}
	for len(p) > 0 && p[0].Val.Kind == KindNull {
		p = p[1:]
	}
	if len(p) > 0 {
		out := p[:1]
		for _, x := range p[1:] {
			if x.Key != out[len(out)-1].Key && x.Val.Kind != KindNull {
				out = append(out, x)
			}
		}
		p = out
	}
	return &Value{Kind: KindObject, Pairs: p}, dup
}

// uniqueifyFirst keeps the first of the pairs of equal keys of the sorted p.
func uniqueifyFirst(p []Pair) []Pair {
	out := p[:0]
	for i, x := range p {
		if i > 0 && x.Key == p[i-1].Key {
			continue
		}
		out = append(out, x)
	}
	return out
}

// Parse is jsonb_in (jsonb.c:64): the value of a JSON text, with its numbers read and printed by numeric, its
// keys in jsonb order and the last of equal keys kept. The error is the one that PostgreSQL reports.
func Parse(s string) (*Value, error) {
	b := &builder{}
	if err := pgjson.NewLex(s, true).Parse(b.sem()); err != nil {
		return nil, err
	}
	return b.root, nil
}

// Decode is the value of the text of a stored jsonb, which is canonical: it takes numbers as they are and keys
// in the order they come. A text that is not JSON gives nil.
func Decode(s string) *Value {
	b := &builder{trusted: true}
	if pgjson.NewLex(s, true).Parse(b.sem()) != nil {
		return nil
	}
	return b.root
}

// Append is JsonbToCString (jsonb.c:490) without the indent: the canonical text of v appended to dst, with ", "
// between the members of a container and ": " after a key.
func (v *Value) Append(dst []byte) []byte {
	switch v.Kind {
	case KindString:
		return pgjson.AppendEscaped(dst, v.Str)
	case KindNumber:
		return append(dst, v.Num...)
	case KindBool:
		if v.Bool {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	case KindArray:
		dst = append(dst, '[')
		for i, e := range v.Elems {
			if i > 0 {
				dst = append(dst, ", "...)
			}
			dst = e.Append(dst)
		}
		return append(dst, ']')
	case KindObject:
		dst = append(dst, '{')
		for i, p := range v.Pairs {
			if i > 0 {
				dst = append(dst, ", "...)
			}
			dst = pgjson.AppendEscaped(dst, p.Key)
			dst = append(dst, ": "...)
			dst = p.Val.Append(dst)
		}
		return append(dst, '}')
	}
	return append(dst, "null"...)
}

// Canonical is the text that jsonb_out prints for the value that jsonb_in makes of s.
func Canonical(s string) (string, error) {
	v, err := Parse(s)
	if err != nil {
		return "", err
	}
	return string(v.Append(make([]byte, 0, len(s)+len(s)/8))), nil
}

// Object is the object of pairs in any order, as jsonb_object_agg and the builders make it: sorted by key, with the
// last of equal keys kept. It reorders p.
func Object(p []Pair) *Value {
	return &Value{Kind: KindObject, Pairs: uniqueify(p)}
}
