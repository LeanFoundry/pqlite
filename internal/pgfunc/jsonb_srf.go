package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// jsonbRows is helper -56, the first call of the set-returning functions on a jsonb (jsonfuncs.c:1488-2220): the
// function's OID, its column (0 for the first, 1 for the second of jsonb_each and jsonb_each_text) and the document.
// It gives the column as the stored form of a text array, which the table function reads one element for each row;
// the elements of jsonb_array_elements_text and the values of jsonb_each_text are NULL for a JSON null. A NULL
// document is NULL, which is no rows.
func jsonbRows(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 3 && len(args) != 6 {
		return nil, badArgs(HelperJsonbRows, "a function OID, a column and a jsonb, and for jsonb_path_query the path, the variables and silent")
	}
	for _, a := range args[2:] {
		if a == nil {
			return nil, nil
		}
	}
	fn, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	if fn == pgoid.F_JSONB_PATH_QUERY || fn == pgoid.F_JSONB_PATH_QUERY_TZ {
		if len(args) != 6 {
			return nil, badArgs(HelperJsonbRows, "the path, the variables and silent after the jsonb of jsonb_path_query")
		}
		rows, err := jsonPathQueryRows(c, fn == pgoid.F_JSONB_PATH_QUERY_TZ, args[2:])
		if err != nil {
			return nil, err
		}
		b := pgtypes.NewArrayBuilder(pgoid.TEXTOID, pgtypes.ClassText)
		for _, r := range rows {
			if err := b.Append(r); err != nil {
				return nil, err
			}
		}
		return b.Finish1D()
	}
	col, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	doc, err := argString(args, 2)
	if err != nil {
		return nil, err
	}
	if c != nil {
		n := 4 * int64(len(doc))
		if err := c.Mem.Reserve(n); err != nil {
			return nil, err
		}
		defer c.Mem.Release(n)
	}
	v := pgjsonb.Decode(doc)
	if v == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", doc)
	}
	b := pgtypes.NewArrayBuilder(pgoid.TEXTOID, pgtypes.ClassText)
	asText := fn == pgoid.F_JSONB_ARRAY_ELEMENTS_TEXT || fn == pgoid.F_JSONB_EACH_TEXT
	appendValue := func(x *pgjsonb.Value) error {
		if asText {
			if s, ok := x.Text(); ok {
				return b.Append(s)
			}
			b.AppendNull()
			return nil
		}
		return b.Append(string(x.Append(nil)))
	}
	switch fn {
	case pgoid.F_JSONB_ARRAY_ELEMENTS, pgoid.F_JSONB_ARRAY_ELEMENTS_TEXT:
		// A raw scalar is the pseudo-array of one element, which these refuse as a scalar.
		switch v.Kind {
		case pgjsonb.KindArray:
		case pgjsonb.KindObject:
			return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot extract elements from an object")
		default:
			return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot extract elements from a scalar")
		}
		for _, x := range v.Elems {
			if err := appendValue(x); err != nil {
				return nil, err
			}
		}
	case pgoid.F_JSONB_OBJECT_KEYS:
		switch v.Kind {
		case pgjsonb.KindObject:
		case pgjsonb.KindArray:
			return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot call jsonb_object_keys on an array")
		default:
			return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot call jsonb_object_keys on a scalar")
		}
		for _, p := range v.Pairs {
			if err := b.Append(p.Key); err != nil {
				return nil, err
			}
		}
	case pgoid.F_JSONB_EACH, pgoid.F_JSONB_EACH_TEXT:
		if v.Kind != pgjsonb.KindObject {
			name := "jsonb_each"
			if asText {
				name = "jsonb_each_text"
			}
			return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot call %s on a non-object", name)
		}
		for _, p := range v.Pairs {
			if col == 0 {
				err = b.Append(p.Key)
			} else {
				err = appendValue(p.Val)
			}
			if err != nil {
				return nil, err
			}
		}
	default:
		return nil, badArgs(HelperJsonbRows, "the OID of a set-returning function on a jsonb")
	}
	return b.Finish1D()
}
