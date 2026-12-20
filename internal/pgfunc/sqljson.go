package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The constructors of SQL/JSON, as the executor runs them (ExecEvalJsonConstructor, execExprInterp.c:4695) and the
// IS JSON predicate (ExecEvalJsonIsPredicate, execExprInterp.c:4806). The rewriter passes the kind of the constructor
// as a number; they are those of analyze.JsonCtor*.
const (
	jsonCtorObject = 1
	jsonCtorArray  = 2
	jsonCtorParse  = 5
	jsonCtorScalar = 6
)

// The kinds of item of IS JSON, as analyze.JsonItem* numbers them.
const (
	jsonItemAny = iota
	jsonItemObject
	jsonItemArray
	jsonItemScalar
)

// jsonCtor is helper -67: the kind, absent on null (0 or 1), unique keys, is jsonb, then the type OID of each argument
// before its value. It gives json or jsonb text, and NULL for JSON() and JSON_SCALAR() of NULL.
func jsonCtor(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 4 || len(args)%2 != 0 {
		return nil, badArgs(HelperJsonCtor, "the kind, three flags, then a type before each value")
	}
	var f [4]int64
	for i := range f {
		var err error
		if f[i], err = argInt(args, i); err != nil {
			return nil, err
		}
	}
	kind, absent, unique, jsonb := f[0], f[1] != 0, f[2] != 0, f[3] != 0
	types, vals, err := jsonPairs(c, HelperJsonCtor, args[4:])
	if err != nil {
		return nil, err
	}
	switch kind {
	case jsonCtorArray:
		return jsonCtorArrayText(c, types, vals, absent, jsonb)
	case jsonCtorObject:
		if jsonb {
			return jsonbCtorObject(c, types, vals, absent, unique)
		}
		return jsonCtorObjectText(c, types, vals, absent, unique)
	case jsonCtorScalar:
		if len(vals) != 1 {
			return nil, badArgs(HelperJsonCtor, "one value for JSON_SCALAR")
		}
		if vals[0] == nil {
			return nil, nil
		}
		b, err := jsonDatum(c, nil, vals[0], types[0], false)
		if err != nil {
			return nil, err
		}
		if jsonb {
			return jsonbCanonical(c, b)
		}
		return string(b), nil
	case jsonCtorParse:
		// Only JSON() WITH UNIQUE KEYS gets here: the text is checked, and for jsonb read.
		if len(vals) != 1 {
			return nil, badArgs(HelperJsonCtor, "one value for JSON()")
		}
		s, ok := vals[0].(string)
		if vals[0] == nil {
			return nil, nil
		}
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: %T is not a text", vals[0])
		}
		if err := pgjson.ValidateUnique(s); err != nil {
			return nil, err
		}
		if jsonb {
			return treeMem(c, len(s), func() (string, error) { return pgjsonb.Canonical(s) })
		}
		return s, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "invalid JsonConstructorExpr type %d", kind)
}

// jsonCtorArrayText is json_build_array_worker (json.c:1469) and jsonb_build_array_worker (jsonb.c:1234).
func jsonCtorArrayText(c *Ctx, types []jsonType, vals []pgtypes.Datum, absent, jsonb bool) (pgtypes.Datum, error) {
	b := []byte{'['}
	first := true
	for i, v := range vals {
		if absent && v == nil {
			continue
		}
		if !first {
			b = append(b, ", "...)
		}
		first = false
		var err error
		if b, err = jsonDatum(c, b, v, types[i], false); err != nil {
			return nil, err
		}
	}
	b = append(b, ']')
	if jsonb {
		return jsonbCanonical(c, b)
	}
	return string(b), nil
}

// jsonCtorObjectText is json_build_object_worker (json.c:1371): the pairs as written, with a skipped pair's key kept
// for the check of unique keys.
func jsonCtorObjectText(c *Ctx, types []jsonType, vals []pgtypes.Datum, absent, unique bool) (pgtypes.Datum, error) {
	b := []byte{'{'}
	sep := ""
	var seen map[string]struct{}
	var held int64
	defer func() { c.Mem.Release(held) }()
	if unique {
		seen = map[string]struct{}{}
	}
	for i := 0; i < len(vals); i += 2 {
		skip := absent && vals[i+1] == nil
		if skip && !unique {
			continue
		}
		var out []byte // a skipped key is only written to be checked
		if !skip {
			out = append(b, sep...)
			sep = ", "
		}
		if vals[i] == nil {
			return nil, pgerr.New(pgerr.NullValueNotAllowed, "null value not allowed for object key")
		}
		keyAt := len(out)
		out, err := jsonDatum(c, out, vals[i], types[i], true)
		if err != nil {
			return nil, err
		}
		if unique {
			k := string(out[keyAt:])
			if _, dup := seen[k]; dup {
				return nil, pgerr.New(pgerr.DuplicateJsonObjectKeyValue, "duplicate JSON object key value: %s", k)
			}
			if err := c.Mem.Reserve(int64(len(k)) + 48); err != nil {
				return nil, err
			}
			held += int64(len(k)) + 48
			seen[k] = struct{}{}
			if skip {
				continue
			}
		}
		b = append(out, " : "...)
		if b, err = jsonDatum(c, b, vals[i+1], types[i+1], false); err != nil {
			return nil, err
		}
	}
	return string(append(b, '}')), nil
}

// jsonbCtorObject is jsonb_build_object_worker (jsonb.c:1136): the pairs sorted by key, the last of equal keys kept,
// and for ABSENT ON NULL the pairs with a NULL or a JSON null value left out (BuildObject). A repeated key, also of a
// skipped pair, is an error for UNIQUE KEYS, which comes after the check of the keys for NULL.
func jsonbCtorObject(c *Ctx, types []jsonType, vals []pgtypes.Datum, absent, unique bool) (pgtypes.Datum, error) {
	var docs int
	var pairs []pgjsonb.Pair
	for i := 0; i < len(vals); i += 2 {
		if vals[i] == nil {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "argument %d: key must not be null", i+1)
		}
		skip := absent && vals[i+1] == nil
		if skip && !unique {
			continue
		}
		kdoc, err := jsonDatum(c, nil, vals[i], types[i], true)
		if err != nil {
			return nil, err
		}
		vdoc, err := jsonDatum(c, nil, vals[i+1], types[i+1], false)
		if err != nil {
			return nil, err
		}
		docs += len(kdoc) + len(vdoc)
		k, err := pgjsonb.Parse(string(kdoc))
		if err != nil {
			return nil, err
		}
		v, err := pgjsonb.Parse(string(vdoc))
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, pgjsonb.Pair{Key: k.Str, Val: v}) // a skipped pair is a JSON null, left out below
	}
	return treeMem(c, docs, func() (string, error) {
		obj, dup := pgjsonb.BuildObject(pairs, absent)
		if dup && unique {
			return "", pgerr.New(pgerr.DuplicateJsonObjectKeyValue, "duplicate JSON object key value")
		}
		return string(obj.Append(make([]byte, 0, docs+docs/8+2))), nil
	})
}

// jsonIs is helper -68: the item type (jsonItem*), whether the keys must be unique, the type OID of the value and the
// value. A NULL gives NULL. A text is read through; a json is read only to check the keys, as it is valid already.
func jsonIs(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 4 {
		return nil, badArgs(HelperJsonIs, "the item type, unique keys, the type and the value")
	}
	item, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	uniq, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	typ, err := argInt(args, 2)
	if err != nil {
		return nil, err
	}
	if args[3] == nil {
		return nil, nil // ExecEvalJsonIsPredicate sets the value to false but leaves the result NULL
	}
	s, ok := args[3].(string)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: %T is not a text", args[3])
	}
	res := false
	switch typ {
	case pgoid.TEXTOID, pgoid.JSONOID:
		if item == jsonItemAny {
			res = true
		} else if tok, err := pgjson.FirstToken(s); err == nil {
			switch tok {
			case pgjson.TokObjectStart:
				res = item == jsonItemObject
			case pgjson.TokArrayStart:
				res = item == jsonItemArray
			case pgjson.TokString, pgjson.TokNumber, pgjson.TokTrue, pgjson.TokFalse, pgjson.TokNull:
				res = item == jsonItemScalar
			}
		}
		// A full pass only for the keys or for a text.
		if res && (uniq != 0 || typ == pgoid.TEXTOID) {
			if uniq != 0 {
				res = pgjson.ValidateUnique(s) == nil
			} else {
				res = pgjson.Validate(s) == nil
			}
		}
	case pgoid.JSONBOID:
		// The text of a jsonb is canonical, so its first character is that of its root.
		root := s
		switch {
		case item == jsonItemAny:
			res = true
		case item == jsonItemObject:
			res = strings.HasPrefix(root, "{")
		case item == jsonItemArray:
			res = strings.HasPrefix(root, "[")
		case item == jsonItemScalar:
			res = !strings.HasPrefix(root, "{") && !strings.HasPrefix(root, "[")
		}
	}
	if res {
		return int64(1), nil
	}
	return int64(0), nil
}
