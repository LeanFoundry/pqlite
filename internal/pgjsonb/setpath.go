package pgjsonb

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
)

// PathOp is the operation of SetPath: the bits of op_type in jsonfuncs.c:44.
type PathOp uint8

const (
	// PathCreate sets the value at the last element of the path, and makes the key or array position if it is missing.
	PathCreate PathOp = 0x01
	// PathDelete removes what the last element of the path names.
	PathDelete PathOp = 0x02
	// PathReplace sets the value at the last element of the path where there is one.
	PathReplace PathOp = 0x04
	// PathInsertBefore and PathInsertAfter put the value before or after the array element that the last element of
	// the path names; in an object they make a key and refuse an existing one.
	PathInsertBefore PathOp = 0x08
	PathInsertAfter  PathOp = 0x10
	// PathFillGaps (the subscript assignment of PostgreSQL) lets an array position be past the end, with nulls in
	// between, makes all of a missing path, and refuses a path that goes through a scalar.
	PathFillGaps PathOp = 0x20
	// PathConsistentPosition refuses a negative array position before the start, which would shift the others.
	PathConsistentPosition PathOp = 0x40

	pathCreateOrInsert = PathCreate | PathInsertBefore | PathInsertAfter
)

// PathElem is an element of the path of SetPath: a key or an array position as text, or NULL.
type PathElem struct {
	Text string
	Null bool
}

// SetPath is setPath (jsonfuncs.c:5235) with setPathObject, setPathArray and push_path: v with newval put at, or
// the part removed that, path names, as op says; newval is not used by PathDelete. Every element of the path but
// the last must name something that exists, or v is returned as it is, unless PathFillGaps makes it. A raw scalar
// v is an array of one element, and the result is an array. The path must not be empty.
func SetPath(v *Value, path []PathElem, newval *Value, op PathOp) (*Value, error) {
	p := &pathSetter{path: path, newval: newval, op: op}
	if !isContainer(v) {
		if op&PathFillGaps != 0 {
			return nil, scalarPathError()
		}
		v = &Value{Kind: KindArray, Elems: []*Value{v}}
	}
	return p.set(v, 0)
}

type pathSetter struct {
	path   []PathElem
	newval *Value
	op     PathOp
}

func scalarPathError() error {
	e := pgerr.New(pgerr.InvalidParameterValue, "cannot replace existing key")
	e.Detail = "The path assumes key is a composite object, but it is a scalar value."
	return e
}

// last is whether level is the last element of the path.
func (p *pathSetter) last(level int) bool { return level == len(p.path)-1 }

// set is setPath: the value that v becomes, for the path from level on.
func (p *pathSetter) set(v *Value, level int) (*Value, error) {
	if p.path[level].Null {
		e := pgerr.New(pgerr.NullValueNotAllowed, "path element at position %d is null", level+1)
		return nil, e
	}
	switch v.Kind {
	case KindArray:
		return p.setArray(v.Elems, level)
	case KindObject:
		return p.setObject(v.Pairs, level)
	}
	if p.op&PathFillGaps != 0 {
		return nil, scalarPathError()
	}
	return v, nil
}

// setObject is setPathObject.
func (p *pathSetter) setObject(pairs []Pair, level int) (*Value, error) {
	key := p.path[level].Text
	out := make([]Pair, 0, len(pairs)+1)
	done := false
	if len(pairs) == 0 && p.op&pathCreateOrInsert != 0 && p.last(level) {
		out = append(out, Pair{key, p.newval})
	}
	for i, pr := range pairs {
		if !done && pr.Key == key {
			done = true
			if p.last(level) {
				if p.op&(PathInsertBefore|PathInsertAfter) != 0 {
					e := pgerr.New(pgerr.InvalidParameterValue, "cannot replace existing key")
					e.Hint = "Try using the function jsonb_set to replace key value."
					return nil, e
				}
				if p.op&PathDelete == 0 {
					out = append(out, Pair{pr.Key, p.newval})
				}
				continue
			}
			nv, err := p.set(pr.Val, level+1)
			if err != nil {
				return nil, err
			}
			out = append(out, Pair{pr.Key, nv})
			continue
		}
		if p.op&pathCreateOrInsert != 0 && !done && p.last(level) && i == len(pairs)-1 {
			out = append(out, Pair{key, p.newval})
		}
		out = append(out, pr)
	}
	if !done && p.op&PathFillGaps != 0 && level < len(p.path)-1 {
		nv, err := p.chain(level)
		if err != nil {
			return nil, err
		}
		out = append(out, Pair{key, nv})
	}
	return Object(out), nil
}

// nulls is push_null_elements: n null elements, none for a negative n.
func nulls(n int) []*Value {
	var out []*Value
	for range max(n, 0) {
		out = append(out, &Value{Kind: KindNull})
	}
	return out
}

// setArray is setPathArray.
func (p *pathSetter) setArray(elems []*Value, level int) (*Value, error) {
	nelems := len(elems)
	var idx int
	if i, ok := pgjson.PathIndex(p.path[level].Text); ok {
		idx = i
	} else {
		return nil, pgerr.New(pgerr.InvalidTextRepresentation, "path element at position %d is not an integer: \"%s\"", level+1, p.path[level].Text)
	}
	if idx < 0 {
		if -idx > nelems {
			if p.op&PathConsistentPosition != 0 {
				return nil, pgerr.New(pgerr.InvalidParameterValue, "path element at position %d is out of range: %d", level+1, idx)
			}
			idx = math.MinInt32
		} else {
			idx += nelems
		}
	}
	if p.op&PathFillGaps == 0 && idx > 0 && idx > nelems {
		idx = nelems
	}
	out := make([]*Value, 0, nelems+1)
	done := false
	if (idx == math.MinInt32 || nelems == 0) && p.last(level) && p.op&pathCreateOrInsert != 0 {
		if p.op&PathFillGaps != 0 && nelems == 0 && idx > 0 {
			out = append(out, nulls(idx)...)
		}
		out = append(out, p.newval)
		done = true
	}
	for i, e := range elems {
		if i != idx {
			out = append(out, e)
			continue
		}
		done = true
		if !p.last(level) {
			nv, err := p.set(e, level+1)
			if err != nil {
				return nil, err
			}
			out = append(out, nv)
			continue
		}
		if p.op&(PathInsertBefore|PathCreate) != 0 {
			out = append(out, p.newval)
		}
		if p.op&(PathInsertAfter|PathInsertBefore) != 0 {
			out = append(out, e)
		}
		if p.op&(PathInsertAfter|PathReplace) != 0 {
			out = append(out, p.newval)
		}
	}
	if p.op&pathCreateOrInsert != 0 && !done && p.last(level) {
		if p.op&PathFillGaps != 0 && idx > nelems {
			out = append(out, nulls(idx-nelems)...)
		}
		out = append(out, p.newval)
		done = true
	}
	if !done && p.op&PathFillGaps != 0 && level < len(p.path)-1 {
		if idx > 0 {
			out = append(out, nulls(idx-nelems)...)
		}
		nv, err := p.chain(level)
		if err != nil {
			return nil, err
		}
		out = append(out, nv)
	}
	return &Value{Kind: KindArray, Elems: out}, nil
}

// chain is push_path (jsonfuncs.c:1721): the value that goes at the slot that the path names at level, when the
// containers below it do not exist yet: newval inside an object for an element of the path that is not an integer,
// and inside an array, after as many nulls as the integer says, for one that is. PostgreSQL does not define the
// result for a NULL element there, which no caller can make; it is an error here.
func (p *pathSetter) chain(level int) (*Value, error) {
	v := p.newval
	for i := len(p.path) - 1; i > level; i-- {
		if p.path[i].Null {
			return nil, pgerr.New(pgerr.NullValueNotAllowed, "path element at position %d is null", i+1)
		}
		if n, ok := pgjson.PathIndex(p.path[i].Text); ok {
			v = &Value{Kind: KindArray, Elems: append(nulls(n), v)}
		} else {
			v = &Value{Kind: KindObject, Pairs: []Pair{{p.path[i].Text, v}}}
		}
	}
	return v, nil
}
