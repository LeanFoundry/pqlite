package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_JSONB_CONCAT, jsonbConcat)
	Register(pgoid.F_JSONB_DELETE_JSONB_TEXT, jsonbDeleteKey)
	Register(pgoid.F_JSONB_DELETE_JSONB__TEXT, jsonbDeleteKeys)
	Register(pgoid.F_JSONB_DELETE_JSONB_INT4, jsonbDeleteIndex)
	Register(pgoid.F_JSONB_STRIP_NULLS, jsonbStripNulls)
	Register(pgoid.F_JSONB_PRETTY, jsonbPretty)
}

// jsonbEdit runs edit on the tree of the document in args[0] and returns the text of the value that edit gives, with
// the memory of the tree reserved (treeMem).
func jsonbEdit(c *Ctx, args []pgtypes.Datum, edit func(v *pgjsonb.Value) (*pgjsonb.Value, error)) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	return treeMem(c, len(doc), func() (string, error) {
		v, err := jsonbArg(args, 0)
		if err != nil {
			return "", err
		}
		out, err := edit(v)
		if err != nil {
			return "", err
		}
		return string(out.Append(nil)), nil
	})
}

// jsonbText is the elements of a text array argument and the number of its dimensions. A NULL element is null[i].
type jsonbText struct {
	elems []string
	null  []bool
	ndim  int
}

func jsonbTextArg(args []pgtypes.Datum, i int) (jsonbText, error) {
	blob, err := argBytes(args, i)
	if err != nil {
		return jsonbText{}, err
	}
	r, err := pgtypes.NewArrayReader(blob)
	if err != nil {
		return jsonbText{}, err
	}
	t := jsonbText{ndim: len(r.Dims)}
	for {
		d, isNull, ok := r.Next()
		if !ok {
			break
		}
		var s string
		if !isNull {
			if s, ok = d.(string); !ok {
				return jsonbText{}, pgerr.New(pgerr.InternalError, "pgfunc: an array element is %T, not text", d)
			}
		}
		t.elems, t.null = append(t.elems, s), append(t.null, isNull)
	}
	return t, r.Err()
}

// jsonbConcat is jsonb_concat, the operator ||.
func jsonbConcat(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	b, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	return treeMem(c, len(a)+len(b), func() (string, error) {
		x, err := jsonbArg(args, 0)
		if err != nil {
			return "", err
		}
		y, err := jsonbArg(args, 1)
		if err != nil {
			return "", err
		}
		return string(pgjsonb.Concat(x, y).Append(nil)), nil
	})
}

// jsonbDeleteKey is jsonb_delete (jsonb, text), the operator - with a text.
func jsonbDeleteKey(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	key, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	return jsonbEdit(c, args, func(v *pgjsonb.Value) (*pgjsonb.Value, error) { return pgjsonb.DeleteKeys(v, []string{key}) })
}

// jsonbDeleteKeys is jsonb_delete (jsonb, text[]), the operator - with an array; its NULL elements are skipped.
func jsonbDeleteKeys(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	t, err := jsonbTextArg(args, 1)
	if err != nil {
		return nil, err
	}
	if t.ndim > 1 {
		return nil, pgerr.New(pgerr.ArraySubscriptError, "wrong number of array subscripts")
	}
	var keys []string
	for i, k := range t.elems {
		if !t.null[i] {
			keys = append(keys, k)
		}
	}
	return jsonbEdit(c, args, func(v *pgjsonb.Value) (*pgjsonb.Value, error) { return pgjsonb.DeleteKeys(v, keys) })
}

// jsonbDeleteIndex is jsonb_delete_idx, the operator - with an integer.
func jsonbDeleteIndex(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	i, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return jsonbEdit(c, args, func(v *pgjsonb.Value) (*pgjsonb.Value, error) { return pgjsonb.DeleteIndex(v, int32(i)) })
}

// jsonbStripNulls is jsonb_strip_nulls (jsonb, boolean).
func jsonbStripNulls(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	inArrays, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return jsonbEdit(c, args, func(v *pgjsonb.Value) (*pgjsonb.Value, error) { return pgjsonb.StripNulls(v, inArrays != 0), nil })
}

// jsonbPretty is jsonb_pretty.
func jsonbPretty(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	return treeMem(c, len(doc), func() (string, error) {
		v, err := jsonbArg(args, 0)
		if err != nil {
			return "", err
		}
		return string(v.AppendIndent(nil)), nil
	})
}
