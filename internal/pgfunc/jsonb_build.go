package pgfunc

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_TO_JSONB, toJSONB)
	RegisterNonStrict(pgoid.F_JSONB_BUILD_OBJECT_ANY, jsonbBuildObject)
	RegisterNonStrict(pgoid.F_JSONB_BUILD_OBJECT_, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return "{}", nil })
	RegisterNonStrict(pgoid.F_JSONB_BUILD_ARRAY_ANY, jsonbBuildArray)
	RegisterNonStrict(pgoid.F_JSONB_BUILD_ARRAY_, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return "[]", nil })
	RegisterAgg(pgoid.F_JSONB_AGG, func() Agg { return newJSONBAgg(false) })
	RegisterAgg(pgoid.F_JSONB_AGG_STRICT, func() Agg { return newJSONBAgg(true) })
	RegisterAgg(pgoid.F_JSONB_OBJECT_AGG, func() Agg { return newJSONBObjectAgg(false, false) })
	RegisterAgg(pgoid.F_JSONB_OBJECT_AGG_STRICT, func() Agg { return newJSONBObjectAgg(true, false) })
	RegisterAgg(pgoid.F_JSONB_OBJECT_AGG_UNIQUE, func() Agg { return newJSONBObjectAgg(false, true) })
	RegisterAgg(pgoid.F_JSONB_OBJECT_AGG_UNIQUE_STRICT, func() Agg { return newJSONBObjectAgg(true, true) })
}

// treeMem runs f, which builds the tree of a document of docLen bytes and returns the text of the result, with
// 4 bytes reserved from Ctx.Mem for each byte of the document and the length of the result on top, as plan jsonb D6
// says: a big document gives 53200 instead of growing the heap unseen. The reserve is given back when f returns.
func treeMem(c *Ctx, docLen int, f func() (string, error)) (pgtypes.Datum, error) {
	n := 4 * int64(docLen)
	if err := c.Mem.Reserve(n); err != nil {
		return nil, err
	}
	defer func() { c.Mem.Release(n) }()
	s, err := f()
	if err != nil {
		return nil, err
	}
	out := int64(len(s))
	if err := c.Mem.Reserve(out); err != nil {
		return nil, err
	}
	n += out
	return s, nil
}

// jsonbCanonical is the jsonb value of the JSON text that the json builder made: jsonb_in of it, the last step of
// datum_to_jsonb_internal (jsonb.c:642). Numbers are read again by numeric_in, the keys are sorted and a repeated
// key keeps its last value.
func jsonbCanonical(c *Ctx, doc []byte) (pgtypes.Datum, error) {
	return treeMem(c, len(doc), func() (string, error) { return pgjsonb.Canonical(string(doc)) })
}

// toJSONB is to_jsonb (jsonb.c:1085). The type of the argument comes first, as for to_json.
func toJSONB(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, badArgs(pgoid.F_TO_JSONB, "the type and the value")
	}
	oid, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	jt, err := categorize(c.Env, uint32(oid))
	if err != nil {
		return nil, err
	}
	b, err := jsonDatum(c, nil, args[1], jt, false)
	if err != nil {
		return nil, err
	}
	return jsonbCanonical(c, b)
}

// jsonbBuildObject is jsonb_build_object (jsonb.c:1148) without VARIADIC.
func jsonbBuildObject(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	types, vals, err := jsonPairs(c, pgoid.F_JSONB_BUILD_OBJECT_ANY, args)
	if err != nil {
		return nil, err
	}
	if len(vals)%2 != 0 {
		e := pgerr.New(pgerr.InvalidParameterValue, "argument list must have even number of elements")
		e.Hint = "The arguments of jsonb_build_object() must consist of alternating keys and values."
		return nil, e
	}
	b := []byte{'{'}
	for i := 0; i < len(vals); i += 2 {
		if i > 0 {
			b = append(b, ',')
		}
		if vals[i] == nil {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "argument %d: key must not be null", i+1)
		}
		if b, err = jsonDatum(c, b, vals[i], types[i], true); err != nil {
			return nil, err
		}
		b = append(b, ':')
		if b, err = jsonDatum(c, b, vals[i+1], types[i+1], false); err != nil {
			return nil, err
		}
	}
	return jsonbCanonical(c, append(b, '}'))
}

// jsonbBuildArray is jsonb_build_array (jsonb.c:1253) without VARIADIC.
func jsonbBuildArray(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	types, vals, err := jsonPairs(c, pgoid.F_JSONB_BUILD_ARRAY_ANY, args)
	if err != nil {
		return nil, err
	}
	b := []byte{'['}
	for i, v := range vals {
		if i > 0 {
			b = append(b, ',')
		}
		if b, err = jsonDatum(c, b, v, types[i], false); err != nil {
			return nil, err
		}
	}
	return jsonbCanonical(c, append(b, ']'))
}

// newJSONBAgg is jsonb_agg and jsonb_agg_strict (jsonb_agg_transfn_worker, jsonb.c:1512). The arguments are the type OID and the value.
// Each element is made canonical when it comes, so the text that grows is the result and needs no last parse. An
// aggregate with no rows gives NULL, which pga does by never calling Value.
func newJSONBAgg(absentOnNull bool) Agg {
	var s jsonAggState
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 2 {
				return badArgs(pgoid.F_JSONB_AGG, "the type and one value")
			}
			if !s.started {
				oid, err := argInt(args, 0)
				if err != nil {
					return err
				}
				if s.val, err = categorize(c.Env, uint32(oid)); err != nil {
					return err
				}
				s.started, s.buf = true, []byte{'['}
			}
			if absentOnNull && args[1] == nil {
				return nil
			}
			before := len(s.buf)
			if len(s.buf) > 1 {
				s.buf = append(s.buf, ", "...)
			}
			if args[1] == nil {
				s.buf = append(s.buf, "null"...)
			} else {
				doc, err := jsonDatum(c, nil, args[1], s.val, false)
				if err != nil {
					return err
				}
				text, err := jsonbCanonical(c, doc)
				if err != nil {
					return err
				}
				s.buf = append(s.buf, text.(string)...)
			}
			return s.reserve(c, int64(len(s.buf)-before))
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) { return s.value(c, "]") },
		Final: s.final,
	}
}

// jsonbObjectAggState holds the pairs of jsonb_object_agg. The pairs are sorted and made unique when the result is
// asked for, which a window may do more than once.
type jsonbObjectAggState struct {
	key, val  jsonType
	started   bool
	pairs     []pgjsonb.Pair
	size      int64 // the length of the text of the pairs
	held      int64
	valueHeld int64
}

func (s *jsonbObjectAggState) reserve(c *Ctx, n int64) error {
	if err := c.Mem.Reserve(n); err != nil {
		return err
	}
	s.held += n
	return nil
}

// newJSONBObjectAgg is jsonb_object_agg and its strict and unique variants (jsonb_object_agg_transfn_worker,
// jsonb.c:1696). The arguments are the types of the key and the value, then the key and the value. A repeated key is
// an error of the final function for the unique variants, also when its pair is left out for being NULL.
func newJSONBObjectAgg(absentOnNull, uniqueKeys bool) Agg {
	var s jsonbObjectAggState
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 4 {
				return badArgs(pgoid.F_JSONB_OBJECT_AGG, "the types of the key and the value, then both")
			}
			if !s.started {
				koid, err := argInt(args, 0)
				if err != nil {
					return err
				}
				void, err := argInt(args, 1)
				if err != nil {
					return err
				}
				if s.key, err = categorize(c.Env, uint32(koid)); err != nil {
					return err
				}
				if s.val, err = categorize(c.Env, uint32(void)); err != nil {
					return err
				}
				s.started = true
			}
			if args[2] == nil {
				return pgerr.New(pgerr.InvalidParameterValue, "field name must not be null")
			}
			skip := absentOnNull && args[3] == nil
			if skip && !uniqueKeys {
				return nil
			}
			kdoc, err := jsonDatum(c, nil, args[2], s.key, true)
			if err != nil {
				return err
			}
			vdoc, err := jsonDatum(c, nil, args[3], s.val, false)
			if err != nil {
				return err
			}
			if err := s.reserve(c, 4*int64(len(kdoc)+len(vdoc))+64); err != nil {
				return err
			}
			k, err := pgjsonb.Parse(string(kdoc))
			if err != nil {
				return err
			}
			v, err := pgjsonb.Parse(string(vdoc))
			if err != nil {
				return err
			}
			s.pairs = append(s.pairs, pgjsonb.Pair{Key: k.Str, Val: v}) // a skipped pair is a JSON null that Value drops
			s.size += int64(len(kdoc) + len(vdoc) + 4)
			return nil
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) {
			if !s.started {
				return nil, nil
			}
			if s.size > s.valueHeld {
				if err := s.reserve(c, s.size-s.valueHeld); err != nil {
					return nil, err
				}
				s.valueHeld = s.size
			}
			obj, dup := pgjsonb.BuildObject(slices.Clone(s.pairs), absentOnNull)
			if dup && uniqueKeys {
				return nil, pgerr.New(pgerr.DuplicateJsonObjectKeyValue, "duplicate JSON object key value")
			}
			return string(obj.Append(make([]byte, 0, s.size))), nil
		},
		Final: func(c *Ctx) {
			c.Mem.Release(s.held)
			s = jsonbObjectAggState{}
		},
	}
}
