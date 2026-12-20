package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_JSONB_SET, func(c *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbSet(c, a, false) })
	Register(pgoid.F_JSONB_INSERT, func(c *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbSet(c, a, true) })
	Register(pgoid.F_JSONB_DELETE_PATH, jsonbDeletePath)
}

// jsonbPathElems is the path in args[i], or an error for more than one dimension.
func jsonbPathElems(args []pgtypes.Datum, i int) ([]pgjsonb.PathElem, error) {
	t, err := jsonbTextArg(args, i)
	if err != nil {
		return nil, err
	}
	if t.ndim > 1 {
		return nil, pgerr.New(pgerr.ArraySubscriptError, "wrong number of array subscripts")
	}
	path := make([]pgjsonb.PathElem, len(t.elems))
	for i, s := range t.elems {
		path[i] = pgjsonb.PathElem{Text: s, Null: t.null[i]}
	}
	return path, nil
}

// jsonbSet is jsonb_set (jsonb, text[], jsonb, boolean) (jsonfuncs.c:4897) and, with insert, jsonb_insert (:5058),
// whose last argument is insert_after.
func jsonbSet(c *Ctx, args []pgtypes.Datum, insert bool) (pgtypes.Datum, error) {
	if len(args) != 4 {
		return nil, badArgs(pgoid.F_JSONB_SET, "the document, the path, the new value and a flag")
	}
	flag, err := argInt(args, 3)
	if err != nil {
		return nil, err
	}
	path, err := jsonbPathElems(args, 1)
	if err != nil {
		return nil, err
	}
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	newval, err := argString(args, 2)
	if err != nil {
		return nil, err
	}
	return treeMem(c, len(doc)+len(newval), func() (string, error) {
		v, err := jsonbArg(args, 0)
		if err != nil {
			return "", err
		}
		if v.Kind != pgjsonb.KindArray && v.Kind != pgjsonb.KindObject {
			return "", pgerr.New(pgerr.InvalidParameterValue, "cannot set path in scalar")
		}
		var op pgjsonb.PathOp
		switch {
		case !insert && flag != 0:
			op = pgjsonb.PathCreate
		case !insert:
			op = pgjsonb.PathReplace
		case flag != 0:
			op = pgjsonb.PathInsertAfter
		default:
			op = pgjsonb.PathInsertBefore
		}
		if len(path) == 0 || op == pgjsonb.PathReplace && v.Count() == 0 {
			return doc, nil
		}
		nv, err := jsonbArg(args, 2)
		if err != nil {
			return "", err
		}
		out, err := pgjsonb.SetPath(v, path, nv, op)
		if err != nil {
			return "", err
		}
		return string(out.Append(nil)), nil
	})
}

// jsonbDeletePath is jsonb_delete_path (jsonb, text[]), the operator #- (jsonfuncs.c:5015).
func jsonbDeletePath(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	path, err := jsonbPathElems(args, 1)
	if err != nil {
		return nil, err
	}
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	return treeMem(c, len(doc), func() (string, error) {
		v, err := jsonbArg(args, 0)
		if err != nil {
			return "", err
		}
		if v.Kind != pgjsonb.KindArray && v.Kind != pgjsonb.KindObject {
			return "", pgerr.New(pgerr.InvalidParameterValue, "cannot delete path in scalar")
		}
		if v.Count() == 0 || len(path) == 0 {
			return doc, nil
		}
		out, err := pgjsonb.SetPath(v, path, nil, pgjsonb.PathDelete)
		if err != nil {
			return "", err
		}
		return string(out.Append(nil)), nil
	})
}
