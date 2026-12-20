package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_TO_JSON, toJSON)
	Register(pgoid.F_ROW_TO_JSON_RECORD, func(c *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return rowToJSON(c, a, false) })
	Register(pgoid.F_ROW_TO_JSON_RECORD_BOOL, func(c *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return rowToJSON(c, a, true) })
	RegisterNonStrict(pgoid.F_JSON_BUILD_OBJECT_ANY, jsonBuildObject)
	RegisterNonStrict(pgoid.F_JSON_BUILD_OBJECT_, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return "{}", nil })
	RegisterNonStrict(pgoid.F_JSON_BUILD_ARRAY_ANY, jsonBuildArray)
	RegisterNonStrict(pgoid.F_JSON_BUILD_ARRAY_, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return "[]", nil })
	Register(pgoid.F_JSON_OBJECT__TEXT, jsonObject)
	Register(pgoid.F_JSON_OBJECT__TEXT__TEXT, jsonObjectTwoArg)

	RegisterAgg(pgoid.F_JSON_AGG, func() Agg { return newJSONAgg(false) })
	RegisterAgg(pgoid.F_JSON_AGG_STRICT, func() Agg { return newJSONAgg(true) })
	RegisterAgg(pgoid.F_JSON_OBJECT_AGG, func() Agg { return newJSONObjectAgg(false, false) })
	RegisterAgg(pgoid.F_JSON_OBJECT_AGG_STRICT, func() Agg { return newJSONObjectAgg(true, false) })
	RegisterAgg(pgoid.F_JSON_OBJECT_AGG_UNIQUE, func() Agg { return newJSONObjectAgg(false, true) })
	RegisterAgg(pgoid.F_JSON_OBJECT_AGG_UNIQUE_STRICT, func() Agg { return newJSONObjectAgg(true, true) })

	Register(pgoid.F_JSON_OBJECT_FIELD, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonField(a, false) })
	Register(pgoid.F_JSON_OBJECT_FIELD_TEXT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonField(a, true) })
	Register(pgoid.F_JSON_ARRAY_ELEMENT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonElement(a, false) })
	Register(pgoid.F_JSON_ARRAY_ELEMENT_TEXT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonElement(a, true) })
	Register(pgoid.F_JSON_EXTRACT_PATH, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonPath(a, false) })
	Register(pgoid.F_JSON_EXTRACT_PATH_TEXT, func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return jsonPath(a, true) })
	Register(pgoid.F_JSON_ARRAY_LENGTH, jsonArrayLength)
	Register(pgoid.F_JSON_TYPEOF, jsonTypeOf)
	Register(pgoid.F_JSON_STRIP_NULLS, jsonStripNulls)
}

// jsonOptional is the result of a function that gives NULL where the document has no such part.
func jsonOptional(s string, ok bool, err error) (pgtypes.Datum, error) {
	if err != nil || !ok {
		return nil, err
	}
	return s, nil
}

func argString(args []pgtypes.Datum, i int) (string, error) {
	s, ok := args[i].(string)
	if !ok {
		return "", pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T, not text", i+1, args[i])
	}
	return s, nil
}

// jsonField is json_object_field and json_object_field_text, the operators -> and ->> on a text.
func jsonField(args []pgtypes.Datum, asText bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	key, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	return jsonOptional(pgjson.ObjectField(doc, key, asText))
}

// jsonElement is json_array_element and json_array_element_text, the operators -> and ->> on an integer.
func jsonElement(args []pgtypes.Datum, asText bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	i, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return jsonOptional(pgjson.ArrayElement(doc, int32(i), asText))
}

// jsonPath is json_extract_path and json_extract_path_text, the operators #> and #>> (get_path_all,
// jsonfuncs.c:1024). A NULL element of the path gives NULL.
func jsonPath(args []pgtypes.Datum, asText bool) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	blob, err := argBytes(args, 1)
	if err != nil {
		return nil, err
	}
	r, err := pgtypes.NewArrayReader(blob)
	if err != nil {
		return nil, err
	}
	if r.Nulls > 0 {
		return nil, nil
	}
	path := make([]string, 0, r.N)
	for {
		d, _, ok := r.Next()
		if !ok {
			break
		}
		s, ok := d.(string)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: a path element is %T, not text", d)
		}
		path = append(path, s)
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	return jsonOptional(pgjson.ExtractPath(doc, path, asText))
}

func jsonArrayLength(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	n, err := pgjson.ArrayLength(doc)
	if err != nil {
		return nil, err
	}
	return n, nil
}

func jsonTypeOf(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	t, err := pgjson.TypeOf(doc)
	if err != nil {
		return nil, err
	}
	return t, nil
}

func jsonStripNulls(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	doc, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	inArrays, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	s, err := pgjson.StripNulls(doc, inArrays != 0)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// jsonCategory is JsonTypeCategory (json.h:16) for the types that pqlite has: how datum_to_json_internal
// prints a value of the type.
type jsonCategory uint8

const (
	jsonNull jsonCategory = iota
	jsonBool
	jsonNumeric
	jsonDate
	jsonTimestamp
	jsonTimestampTZ
	jsonJSON
	jsonArray
	jsonComposite
	jsonOther
)

// jsonType is what json_categorize_type (jsonfuncs.c:6068) finds for a type: the category and, for the types that
// are printed by their output function, the codec.
type jsonType struct {
	oid uint32
	cat jsonCategory
	t   pgtypes.Type
}

// categorize is json_categorize_type. A cast to json that a user made is not used (PostgreSQL ignores the
// casts of the system), and a domain is not a type of pqlite. A composite is the record type or a named
// composite type, whose values carry their own field types (pgtypes.RecordHeader).
func categorize(env *pgtypes.Env, oid uint32) (jsonType, error) {
	if oid == 0 {
		return jsonType{}, pgerr.New(pgerr.InvalidParameterValue, "could not determine input data type")
	}
	if oid == pgoid.RECORDOID {
		return jsonType{oid: oid, cat: jsonComposite}, nil
	}
	t, err := lookupType(oid, env)
	if err != nil {
		return jsonType{}, err
	}
	jt := jsonType{oid: oid, cat: jsonOther, t: t}
	if pgtypes.IsComposite(t) {
		jt.cat = jsonComposite
		return jt, nil
	}
	switch oid {
	case pgoid.BOOLOID:
		jt.cat = jsonBool
	case pgoid.INT2OID, pgoid.INT4OID, pgoid.INT8OID, pgoid.FLOAT4OID, pgoid.FLOAT8OID, pgoid.NUMERICOID:
		jt.cat = jsonNumeric
	case pgoid.DATEOID:
		jt.cat = jsonDate
	case pgoid.TIMESTAMPOID:
		jt.cat = jsonTimestamp
	case pgoid.TIMESTAMPTZOID:
		jt.cat = jsonTimestampTZ
	case pgoid.JSONOID, pgoid.JSONBOID:
		jt.cat = jsonJSON
	default:
		if pgtypes.IsArrayType(t) || oid == pgoid.OIDVECTOROID || oid == pgoid.INT2VECTOROID {
			jt.cat = jsonArray
		}
	}
	return jt, nil
}

// jsonDatum is datum_to_json_internal (json.c:171): it appends the JSON text of d, a stored value of the type jt, to
// b. A key is printed as a string, and must not be an array or json.
func jsonDatum(c *Ctx, b []byte, d pgtypes.Datum, jt jsonType, key bool) ([]byte, error) {
	if d == nil {
		return append(b, "null"...), nil
	}
	if key && (jt.cat == jsonArray || jt.cat == jsonComposite || jt.cat == jsonJSON) {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "key value must be scalar, not array, composite, or json")
	}
	switch jt.cat {
	case jsonArray:
		return jsonArrayText(c, b, d)
	case jsonComposite:
		return jsonRecordText(c, b, d, false)
	case jsonBool:
		v, ok := d.(int64)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: %T is not a boolean", d)
		}
		s := "false"
		if v != 0 {
			s = "true"
		}
		if key {
			return append(append(append(b, '"'), s...), '"'), nil
		}
		return append(b, s...), nil
	case jsonNumeric:
		if v, ok := d.(int64); ok && (jt.oid == pgoid.FLOAT4OID || jt.oid == pgoid.FLOAT8OID) {
			d = float64(v) // SQLite keeps a float that has no fraction as an integer
		}
		s, err := jt.t.Out(d, c.Env)
		if err != nil {
			return nil, err
		}
		// A number is not quoted unless it is Infinity, -Infinity or NaN, or a key.
		if !key && s != "" && (s[0] >= '0' && s[0] <= '9' || s[0] == '-' && len(s) > 1 && s[1] >= '0' && s[1] <= '9') {
			return append(b, s...), nil
		}
		return append(append(append(b, '"'), s...), '"'), nil
	case jsonDate, jsonTimestamp, jsonTimestampTZ:
		s, err := pgtypes.JSONEncodeDateTime(jt.oid, d, c.Env)
		if err != nil {
			return nil, err
		}
		return append(append(append(b, '"'), s...), '"'), nil
	case jsonJSON:
		// A json or jsonb value is printed as its output function gives it.
		s, err := jt.t.Out(d, c.Env)
		if err != nil {
			return nil, err
		}
		return append(b, s...), nil
	}
	var s string
	named := false
	if oid, isInt := d.(int64); isInt && pgtypes.IsReg(jt.oid) && oid != 0 && c.Session != nil {
		// The output function of a reg* type prints the name of the object, which the session reads.
		var err error
		if s, named, err = c.Session.RegOut(jt.oid, uint32(oid)); err != nil {
			return nil, err
		}
	}
	if !named {
		var err error
		if s, err = jt.t.Out(d, c.Env); err != nil {
			return nil, err
		}
	}
	return pgjson.AppendEscaped(b, s), nil
}

// jsonRecordText is composite_to_json (json.c:430): the fields as an object, with no space after the colons. With
// lineFeeds, which only the outermost record has, a line feed and a space follow each comma.
func jsonRecordText(c *Ctx, b []byte, d pgtypes.Datum, lineFeeds bool) ([]byte, error) {
	blob, ok := d.([]byte)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: %T is not a record", d)
	}
	r, err := pgtypes.NewRecordReader(blob)
	if err != nil {
		return nil, err
	}
	b = append(b, '{')
	for i, f := range r.Fields {
		if i > 0 {
			b = append(b, ',')
			if lineFeeds {
				b = append(b, "\n "...)
			}
		}
		b = pgjson.AppendEscaped(b, f.Name)
		b = append(b, ':')
		v, ok := r.Next()
		if !ok {
			if err := r.Err(); err != nil {
				return nil, err
			}
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: a record has fewer values than fields")
		}
		ft, err := categorize(c.Env, f.OID)
		if err != nil {
			return nil, err
		}
		if b, err = jsonDatum(c, b, v, ft, false); err != nil {
			return nil, err
		}
	}
	r.Next() // finds a byte after the last value
	if err := r.Err(); err != nil {
		return nil, err
	}
	return append(b, '}'), nil
}

// rowToJSON is row_to_json (json.c:521): the record, and for the second form whether to use line feeds.
func rowToJSON(c *Ctx, args []pgtypes.Datum, withFlag bool) (pgtypes.Datum, error) {
	if len(args) != 1 && len(args) != 2 || (len(args) == 2) != withFlag {
		return nil, badArgs(pgoid.F_ROW_TO_JSON_RECORD, "a record and, for the second form, a flag")
	}
	lineFeeds := false
	if withFlag {
		v, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		lineFeeds = v != 0
	}
	b, err := jsonRecordText(c, nil, args[0], lineFeeds)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// jsonArrayText is array_to_json_internal (json.c:483) without line feeds: the dimensions are nested JSON arrays.
func jsonArrayText(c *Ctx, b []byte, d pgtypes.Datum) ([]byte, error) {
	blob, ok := d.([]byte)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: %T is not an array", d)
	}
	r, err := pgtypes.NewArrayReader(blob)
	if err != nil {
		return nil, err
	}
	if r.N <= 0 {
		return append(b, "[]"...), nil
	}
	et, err := categorize(c.Env, r.ElemOID)
	if err != nil {
		return nil, err
	}
	var dim func(b []byte, level int) ([]byte, error)
	dim = func(b []byte, level int) ([]byte, error) {
		b = append(b, '[')
		for i := int32(0); i < r.Dims[level]; i++ {
			if i > 0 {
				b = append(b, ',')
			}
			if level+1 < len(r.Dims) {
				var err error
				if b, err = dim(b, level+1); err != nil {
					return nil, err
				}
				continue
			}
			v, _, ok := r.Next()
			if !ok {
				if err := r.Err(); err != nil {
					return nil, err
				}
				return nil, pgerr.New(pgerr.InternalError, "pgfunc: an array has fewer elements than its dimensions say")
			}
			var err error
			if b, err = jsonDatum(c, b, v, et, false); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	}
	return dim(b, 0)
}

// toJSON is to_json (json.c:748). The type of the argument comes first, which the rewriter adds because a stored
// value does not carry its type.
func toJSON(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, badArgs(pgoid.F_TO_JSON, "the type and the value")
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
	return string(b), nil
}

// jsonPairs reads the arguments of json_build_object and json_build_array: each value is preceded by its type.
func jsonPairs(c *Ctx, id int64, args []pgtypes.Datum) (types []jsonType, vals []pgtypes.Datum, err error) {
	if len(args)%2 != 0 {
		return nil, nil, badArgs(id, "a type before each value")
	}
	for i := 0; i < len(args); i += 2 {
		oid, err := argInt(args, i)
		if err != nil {
			return nil, nil, err
		}
		jt, err := categorize(c.Env, uint32(oid))
		if err != nil {
			return nil, nil, err
		}
		types, vals = append(types, jt), append(vals, args[i+1])
	}
	return types, vals, nil
}

// jsonBuildObject is json_build_object (json.c:1233, :1301) without VARIADIC and without the options of the SQL/JSON
// constructors.
func jsonBuildObject(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	types, vals, err := jsonPairs(c, pgoid.F_JSON_BUILD_OBJECT_ANY, args)
	if err != nil {
		return nil, err
	}
	if len(vals)%2 != 0 {
		e := pgerr.New(pgerr.InvalidParameterValue, "argument list must have even number of elements")
		e.Hint = "The arguments of json_build_object() must consist of alternating keys and values."
		return nil, e
	}
	b := []byte{'{'}
	for i := 0; i < len(vals); i += 2 {
		if i > 0 {
			b = append(b, ", "...)
		}
		if vals[i] == nil {
			return nil, pgerr.New(pgerr.NullValueNotAllowed, "null value not allowed for object key")
		}
		if b, err = jsonDatum(c, b, vals[i], types[i], true); err != nil {
			return nil, err
		}
		b = append(b, " : "...)
		if b, err = jsonDatum(c, b, vals[i+1], types[i+1], false); err != nil {
			return nil, err
		}
	}
	return string(append(b, '}')), nil
}

// jsonBuildArray is json_build_array (json.c:1353, :1387) without VARIADIC.
func jsonBuildArray(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	types, vals, err := jsonPairs(c, pgoid.F_JSON_BUILD_ARRAY_ANY, args)
	if err != nil {
		return nil, err
	}
	b := []byte{'['}
	for i, v := range vals {
		if i > 0 {
			b = append(b, ", "...)
		}
		if b, err = jsonDatum(c, b, v, types[i], false); err != nil {
			return nil, err
		}
	}
	return string(append(b, ']')), nil
}

// textElems reads the elements of a text array: a string for each, nil for a NULL.
func textElems(blob []byte) (*pgtypes.ArrayReader, []pgtypes.Datum, error) {
	r, err := pgtypes.NewArrayReader(blob)
	if err != nil {
		return nil, nil, err
	}
	elems := make([]pgtypes.Datum, 0, r.N)
	for {
		d, _, ok := r.Next()
		if !ok {
			break
		}
		elems = append(elems, d)
	}
	return r, elems, r.Err()
}

// jsonPairText appends one key and its value, which is a string or NULL, as json_object does.
func jsonPairText(b []byte, i int, key, val pgtypes.Datum) ([]byte, error) {
	if key == nil {
		return nil, pgerr.New(pgerr.NullValueNotAllowed, "null value not allowed for object key")
	}
	if i > 0 {
		b = append(b, ", "...)
	}
	b = pgjson.AppendEscaped(b, key.(string))
	b = append(b, " : "...)
	if val == nil {
		return append(b, "null"...), nil
	}
	return pgjson.AppendEscaped(b, val.(string)), nil
}

// jsonObject is json_object(text[]) (json.c:1415): a one- or two-dimensional array of keys and values.
func jsonObject(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	blob, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	r, elems, err := textElems(blob)
	if err != nil {
		return nil, err
	}
	switch len(r.Dims) {
	case 0:
		return "{}", nil
	case 1:
		if r.Dims[0]%2 != 0 {
			return nil, pgerr.New(pgerr.ArraySubscriptError, "array must have even number of elements")
		}
	case 2:
		if r.Dims[1] != 2 {
			return nil, pgerr.New(pgerr.ArraySubscriptError, "array must have two columns")
		}
	default:
		return nil, pgerr.New(pgerr.ArraySubscriptError, "wrong number of array subscripts")
	}
	b := []byte{'{'}
	for i := 0; i < len(elems)/2; i++ {
		if b, err = jsonPairText(b, i, elems[2*i], elems[2*i+1]); err != nil {
			return nil, err
		}
	}
	return string(append(b, '}')), nil
}

// jsonObjectTwoArg is json_object(text[], text[]) (json.c:1499): the keys and the values in separate arrays.
func jsonObjectTwoArg(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	kb, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	vb, err := argBytes(args, 1)
	if err != nil {
		return nil, err
	}
	kr, keys, err := textElems(kb)
	if err != nil {
		return nil, err
	}
	vr, vals, err := textElems(vb)
	if err != nil {
		return nil, err
	}
	if len(kr.Dims) > 1 || len(kr.Dims) != len(vr.Dims) {
		return nil, pgerr.New(pgerr.ArraySubscriptError, "wrong number of array subscripts")
	}
	if len(kr.Dims) == 0 {
		return "{}", nil
	}
	if len(keys) != len(vals) {
		return nil, pgerr.New(pgerr.ArraySubscriptError, "mismatched array dimensions")
	}
	b := []byte{'{'}
	for i := range keys {
		if b, err = jsonPairText(b, i, keys[i], vals[i]); err != nil {
			return nil, err
		}
	}
	return string(append(b, '}')), nil
}

// jsonAggState holds what json_agg and json_object_agg collect, reserved from Ctx.Mem as array_agg's are: the text
// that grows by each row, the value that Value makes of it, and the keys that a unique aggregate remembers.
type jsonAggState struct {
	buf       []byte
	key, val  jsonType
	started   bool
	held      int64
	valueHeld int64
	unique    map[string]struct{}
}

func (s *jsonAggState) reserve(c *Ctx, n int64) error {
	if err := c.Mem.Reserve(n); err != nil {
		return err
	}
	s.held += n
	return nil
}

// value is the final function: the text with its terminator. The value is reserved too, as much as the largest
// that a window asked for.
func (s *jsonAggState) value(c *Ctx, tail string) (pgtypes.Datum, error) {
	if !s.started {
		return nil, nil
	}
	if n := int64(len(s.buf) + len(tail)); n > s.valueHeld {
		if err := s.reserve(c, n-s.valueHeld); err != nil {
			return nil, err
		}
		s.valueHeld = n
	}
	return string(s.buf) + tail, nil
}

func (s *jsonAggState) final(c *Ctx) {
	c.Mem.Release(s.held)
	*s = jsonAggState{}
}

// newJSONAgg is json_agg and json_agg_strict (json_agg_transfn_worker, json.c:788). The arguments are the type
// OID and the value. An aggregate with no rows gives NULL, which pga does by never calling Value.
func newJSONAgg(absentOnNull bool) Agg {
	var s jsonAggState
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 2 {
				return badArgs(pgoid.F_JSON_AGG, "the type and one value")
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
				// Add some white space for a structured value that is not the first.
				if len(s.buf) > 1 && (s.val.cat == jsonArray || s.val.cat == jsonComposite) {
					s.buf = append(s.buf, "\n "...)
				}
				var err error
				if s.buf, err = jsonDatum(c, s.buf, args[1], s.val, false); err != nil {
					return err
				}
			}
			return s.reserve(c, int64(len(s.buf)-before))
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) { return s.value(c, "]") },
		Final: s.final,
	}
}

// newJSONObjectAgg is json_object_agg and its strict and unique variants (json_object_agg_transfn_worker,
// json.c:1011). The arguments are the types of the key and the value, then the key and the value.
func newJSONObjectAgg(absentOnNull, uniqueKeys bool) Agg {
	var s jsonAggState
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 4 {
				return badArgs(pgoid.F_JSON_OBJECT_AGG, "the types of the key and the value, then both")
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
				s.started, s.buf = true, []byte("{ ")
				if uniqueKeys {
					s.unique = map[string]struct{}{}
				}
			}
			key, val := args[2], args[3]
			if key == nil {
				return pgerr.New(pgerr.NullValueNotAllowed, "null value not allowed for object key")
			}
			skip := absentOnNull && val == nil
			if skip && !uniqueKeys {
				return nil
			}
			var out []byte // a skipped key is only written to be checked
			if !skip {
				out = s.buf
				if len(out) > 2 {
					out = append(out, ", "...)
				}
			}
			keyAt := len(out)
			out, err := jsonDatum(c, out, key, s.key, true)
			if err != nil {
				return err
			}
			if uniqueKeys {
				k := string(out[keyAt:])
				if _, dup := s.unique[k]; dup {
					return pgerr.New(pgerr.DuplicateJsonObjectKeyValue, "duplicate JSON object key value: %s", k)
				}
				if err := s.reserve(c, int64(len(k))+48); err != nil {
					return err
				}
				s.unique[k] = struct{}{}
				if skip {
					return nil
				}
			}
			before := len(s.buf)
			s.buf = append(out, " : "...)
			if s.buf, err = jsonDatum(c, s.buf, val, s.val, false); err != nil {
				return err
			}
			return s.reserve(c, int64(len(s.buf)-before))
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) { return s.value(c, " }") },
		Final: s.final,
	}
}
