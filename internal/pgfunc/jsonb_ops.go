package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// The accessors -> ->> #> #>> (jsonfuncs.c:560-1040) and jsonb_typeof and jsonb_array_length, which work on the
	// tree of the stored text.
	Register(pgoid.F_JSONB_OBJECT_FIELD, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbField(a, false) })
	Register(pgoid.F_JSONB_OBJECT_FIELD_TEXT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbField(a, true) })
	Register(pgoid.F_JSONB_ARRAY_ELEMENT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbElement(a, false) })
	Register(pgoid.F_JSONB_ARRAY_ELEMENT_TEXT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbElement(a, true) })
	Register(pgoid.F_JSONB_EXTRACT_PATH, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbPath(a, false) })
	Register(pgoid.F_JSONB_EXTRACT_PATH_TEXT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbPath(a, true) })
	Register(pgoid.F_JSONB_TYPEOF, jsonbTypeOf)
	Register(pgoid.F_JSONB_ARRAY_LENGTH, jsonbArrayLength)

	// Containment and existence (jsonb_op.c:21-190).
	Register(pgoid.F_JSONB_CONTAINS, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbContains(a, false) })
	Register(pgoid.F_JSONB_CONTAINED, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbContains(a, true) })
	Register(pgoid.F_JSONB_EXISTS, jsonbExists)
	Register(pgoid.F_JSONB_EXISTS_ANY, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbExistsList(a, false) })
	Register(pgoid.F_JSONB_EXISTS_ALL, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonbExistsList(a, true) })
}

// jsonbArg is the tree of the stored jsonb text in args[i].
func jsonbArg(args []pgtypes.Datum, i int) (*pgjsonb.Value, error) {
	s, err := argString(args, i)
	if err != nil {
		return nil, err
	}
	v := pgjsonb.Decode(s)
	if v == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", s)
	}
	return v, nil
}

// jsonbResult is the value of a jsonb that an accessor found: NULL for none, and for ->> and #>> the text of it,
// where a jsonb null is NULL too.
func jsonbResult(v *pgjsonb.Value, asText bool) (pgtypes.Datum, error) {
	if v == nil {
		return nil, nil
	}
	if asText {
		if s, ok := v.Text(); ok {
			return s, nil
		}
		return nil, nil
	}
	return string(v.Append(nil)), nil
}

// scanResult is jsonbResult for the text of the value that a scanner of pgjsonb found, which is copied so that the
// result does not keep the whole document alive.
func scanResult(raw string, found, asText bool) (pgtypes.Datum, error) {
	if !found {
		return nil, nil
	}
	if asText {
		s, ok := pgjsonb.RawText(raw)
		if !ok {
			return nil, nil
		}
		return strings.Clone(s), nil
	}
	return strings.Clone(raw), nil
}

// jsonbField is jsonb_object_field and jsonb_object_field_text, the operators -> and ->> with a text.
func jsonbField(args []pgtypes.Datum, asText bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	key, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	if raw, found, ok := pgjsonb.ScanField(doc, key); ok {
		return scanResult(raw, found, asText)
	}
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	return jsonbResult(v.Field(key), asText)
}

// jsonbElement is jsonb_array_element and jsonb_array_element_text, the operators -> and ->> with an integer.
func jsonbElement(args []pgtypes.Datum, asText bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	i, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if raw, found, ok := pgjsonb.ScanElement(doc, int32(i)); ok {
		return scanResult(raw, found, asText)
	}
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	return jsonbResult(v.Element(int32(i)), asText)
}

// jsonbTextArray reads the text array in args[i]: its elements in storage order, whatever the dimensions, and whether
// one is NULL.
func jsonbTextArray(args []pgtypes.Datum, i int) (elems []string, hasNull bool, err error) {
	blob, err := argBytes(args, i)
	if err != nil {
		return nil, false, err
	}
	r, err := pgtypes.NewArrayReader(blob)
	if err != nil {
		return nil, false, err
	}
	elems = make([]string, 0, r.N)
	for {
		d, null, ok := r.Next()
		if !ok {
			break
		}
		if null {
			hasNull = true
			continue
		}
		s, ok := d.(string)
		if !ok {
			return nil, false, pgerr.New(pgerr.InternalError, "pgfunc: an array element is %T, not text", d)
		}
		elems = append(elems, s)
	}
	return elems, hasNull, r.Err()
}

// jsonbPath is jsonb_extract_path and jsonb_extract_path_text, the operators #> and #>>. A NULL element of the path
// gives NULL.
func jsonbPath(args []pgtypes.Datum, asText bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	path, hasNull, err := jsonbTextArray(args, 1)
	if err != nil || hasNull {
		return nil, err
	}
	if raw, found, ok := pgjsonb.ScanPath(doc, path); ok {
		return scanResult(raw, found, asText)
	}
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	return jsonbResult(v.Path(path), asText)
}

func jsonbTypeOf(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	switch v.Kind {
	case pgjsonb.KindObject:
		return "object", nil
	case pgjsonb.KindArray:
		return "array", nil
	case pgjsonb.KindString:
		return "string", nil
	case pgjsonb.KindNumber:
		return "number", nil
	case pgjsonb.KindBool:
		return "boolean", nil
	}
	return "null", nil
}

// jsonbArrayLength is jsonb_array_length (jsonfuncs.c:1832): the elements of an array; a raw scalar is not one.
func jsonbArrayLength(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	switch v.Kind {
	case pgjsonb.KindArray:
		return int64(len(v.Elems)), nil
	case pgjsonb.KindObject:
		return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot get array length of a non-array")
	}
	return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot get array length of a scalar")
}

// jsonbContains is jsonb_contains and, with swap, jsonb_contained: the operators @> and <@.
func jsonbContains(args []pgtypes.Datum, swap bool) (pgtypes.Datum, error) {
	a, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	b, err := jsonbArg(args, 1)
	if err != nil {
		return nil, err
	}
	if swap {
		a, b = b, a
	}
	return boolDatum(pgjsonb.Contains(a, b)), nil
}

// jsonbExists is jsonb_exists, the operator ?.
func jsonbExists(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	key, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	if res, ok := pgjsonb.ScanExists(doc, []string{key}, false); ok {
		return boolDatum(res), nil
	}
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	return boolDatum(pgjsonb.Exists(v, key)), nil
}

// jsonbExistsList is jsonb_exists_any, the operator ?|, and with all jsonb_exists_all, the operator ?&. The NULL
// elements of the array are skipped, so that ?| of none is false and ?& of none is true.
func jsonbExistsList(args []pgtypes.Datum, all bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	keys, _, err := jsonbTextArray(args, 1)
	if err != nil {
		return nil, err
	}
	if res, ok := pgjsonb.ScanExists(doc, keys, all); ok {
		return boolDatum(res), nil
	}
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if pgjsonb.Exists(v, k) != all {
			return boolDatum(!all), nil
		}
	}
	return boolDatum(all), nil
}
