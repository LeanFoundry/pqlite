package pgfunc

import (
	"errors"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// JSON_EXISTS, JSON_QUERY and JSON_VALUE as the executor runs them: ExecEvalJsonExprPath (execExprInterp.c:4913) with
// JsonPathExists, JsonPathQuery and JsonPathValue (jsonpath_exec.c:3879) and the coercion of ExecEvalJsonCoercion.

// The operations, behaviors, wrapper modes and coercions of helper -69, numbered as analyze.JsonOp*, JsonBeh* and
// JsonWrap* number them; a test of package analyze pins them.
const (
	JsonOpExists = 0
	JsonOpQuery  = 1
	JsonOpValue  = 2

	JsonBehNull        = 0
	JsonBehError       = 1
	JsonBehEmpty       = 2
	JsonBehTrue        = 3
	JsonBehFalse       = 4
	JsonBehUnknown     = 5
	JsonBehEmptyArray  = 6
	JsonBehEmptyObject = 7
	JsonBehDefault     = 8

	JsonWrapUnspec        = 0
	JsonWrapNone          = 1
	JsonWrapConditional   = 2
	JsonWrapUnconditional = 3

	// How the result becomes a value of the RETURNING type: none (JSON_VALUE as text, JSON_QUERY as jsonb), the input
	// function of the type on the text of the item (use_io_coercion), or json_populate_type on the jsonb
	// (use_json_coercion).
	JsonCoerceNone = 0
	JsonCoerceIO   = 1
	JsonCoerceJSON = 2

	// The flags of a behavior: its value is an expression that the rewriter evaluates when helper -70 asks for it, and
	// its value has to be coerced to the RETURNING type by helper -71 (JsonBehavior.coerce).
	JsonBehLazy   = 1
	JsonBehCoerce = 2
)

var jsonBehaviorNames = [...]string{"NULL", "ERROR", "EMPTY", "TRUE", "FALSE", "UNKNOWN", "EMPTY ARRAY", "EMPTY OBJECT", "DEFAULT"}

// The arguments of helper -69, before the PASSING variables, which come as a name, a type OID and a value each.
const (
	jqOp = iota
	jqWrapper
	jqOmit
	jqCoercion
	jqRet
	jqTypmod
	jqColumn
	jqDoc
	jqPath
	jqOnError // type, flags, value
	jqOnEmpty = jqOnError + 3
	jqPassing = jqOnEmpty + 3
)

// jsonBehaviorArg is the ON ERROR or ON EMPTY clause: its type (-1 if there is none), whether its value is for the
// rewriter to evaluate and whether it needs the coercion of json_populate_type, and its value if it is one of the
// arguments.
type jsonBehaviorArg struct {
	typ    int64
	lazy   bool
	coerce bool
	value  pgtypes.Datum
}

func (b jsonBehaviorArg) present() bool { return b.typ >= 0 }

func jsonBehaviorAt(args []pgtypes.Datum, i int) (jsonBehaviorArg, error) {
	typ, err := argInt(args, i)
	if err != nil {
		return jsonBehaviorArg{}, err
	}
	flags, err := argInt(args, i+1)
	if err != nil {
		return jsonBehaviorArg{}, err
	}
	if typ < -1 || typ >= int64(len(jsonBehaviorNames)) {
		return jsonBehaviorArg{}, badArgs(HelperJsonExpr, "a known behavior")
	}
	return jsonBehaviorArg{typ, flags&JsonBehLazy != 0, flags&JsonBehCoerce != 0, args[i+2]}, nil
}

// jsonExprCall is the call of helper -69 as it reads its arguments.
type jsonExprCall struct {
	c                *Ctx
	op, wrapper      int64
	omitQuotes       bool
	coercion         int64
	ret              uint32
	typmod           int32
	column           string
	hasColumn        bool
	onError, onEmpty jsonBehaviorArg
	throw            bool // ON ERROR is ERROR, so no error is suppressed
	reserved         int64
}

// jsonExpr is helper -69. A NULL document or path gives NULL and skips ON ERROR and ON EMPTY. An error that ON ERROR
// does not name, and an empty result that ON EMPTY does not name, is answered by the behavior: with its value if the
// call has it, else NULL and the status 1 or 2 for the rewriter, which evaluates the expression of the behavior as
// ExecEvalJsonExprPath jumps to it.
func jsonExpr(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if c == nil || len(args) < jqPassing || (len(args)-jqPassing)%3 != 0 {
		return nil, badArgs(HelperJsonExpr, "a context and the operation, flags, document, path and behaviors, then three values for each variable")
	}
	c.JsonStatus = 0
	q := &jsonExprCall{c: c}
	var ints [6]int64
	for i := range ints {
		var err error
		if ints[i], err = argInt(args, i); err != nil {
			return nil, err
		}
	}
	q.op, q.wrapper, q.omitQuotes, q.coercion, q.ret, q.typmod = ints[jqOp], ints[jqWrapper], ints[jqOmit] != 0, ints[jqCoercion], uint32(ints[jqRet]), int32(ints[jqTypmod])
	var err error
	if args[jqColumn] != nil {
		q.hasColumn = true
		if q.column, err = argString(args, jqColumn); err != nil {
			return nil, err
		}
	}
	if q.onError, err = jsonBehaviorAt(args, jqOnError); err != nil {
		return nil, err
	}
	if q.onEmpty, err = jsonBehaviorAt(args, jqOnEmpty); err != nil {
		return nil, err
	}
	q.throw = q.onError.typ == JsonBehError
	if args[jqDoc] == nil || args[jqPath] == nil {
		return nil, nil
	}
	docText, err := argString(args, jqDoc)
	if err != nil {
		return nil, err
	}
	pathText, err := argString(args, jqPath)
	if err != nil {
		return nil, err
	}
	defer func() { c.Mem.Release(q.reserved); q.reserved = 0 }()
	if err := q.reserve(4 * int64(len(docText))); err != nil {
		return nil, err
	}
	path, err := parsePath(pathText)
	if err != nil {
		return nil, err
	}
	doc := pgjsonb.Decode(docText)
	if doc == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", docText)
	}
	vars, bad, dts, ids, err := q.passing(args[jqPassing:])
	if err != nil {
		return nil, err
	}

	var (
		result       pgtypes.Datum
		failed, none bool // the path failed or coercing the result did; there is no item
	)
	run := func(found *jvList) (jper, error) {
		res, err := jsonPathRunVars(c, path, doc, vars, bad, dts, ids, q.throw, found, true)
		if found != nil {
			q.reserved += found.held // the items stay reserved until the call ends
		}
		return res, err
	}
	switch q.op {
	case JsonOpExists:
		res, err := run(nil)
		if err != nil {
			return nil, err
		}
		if failed = res == jperError; !failed {
			result = boolDatum(res == jperOk)
			if q.coercion == JsonCoerceJSON && q.ret != pgoid.INT4OID {
				// A JSON_TABLE column of another type than boolean: json_populate_type of the jsonb true or false;
				// an integer takes the cast of the boolean (ExecEvalJsonCoercion, execExprInterp.c:5238).
				if result, failed, err = q.coerceQuery(map[bool]string{true: "true", false: "false"}[res == jperOk]); err != nil {
					return nil, err
				}
			}
		}
	case JsonOpQuery:
		var text string
		if text, failed, none, err = q.query(run); err != nil {
			return nil, err
		}
		if !failed && !none {
			if result, failed, err = q.coerceQuery(text); err != nil {
				return nil, err
			}
		}
	case JsonOpValue:
		var item *jv
		if item, failed, none, err = q.value(run); err != nil {
			return nil, err
		}
		if item != nil && !failed && !none {
			if result, failed, err = q.coerceValue(item); err != nil {
				return nil, err
			}
		}
	default:
		return nil, badArgs(HelperJsonExpr, "a known operation")
	}

	if none {
		// ON EMPTY, or ON ERROR if the clause has no ON EMPTY.
		switch {
		case q.onEmpty.present():
			if q.onEmpty.typ == JsonBehError {
				return nil, q.noItem()
			}
			return q.behave("ON EMPTY", q.onEmpty, 2)
		case !q.throw:
			failed = true
		default:
			return nil, q.noItem()
		}
	}
	if failed {
		return q.behave("ON ERROR", q.onError, 1)
	}
	return result, nil
}

// reserve counts n bytes against the memory limit, for the call.
func (q *jsonExprCall) reserve(n int64) error {
	if err := q.c.Mem.Reserve(n); err != nil {
		return err
	}
	q.reserved += n
	return nil
}

// noItem is the error of an empty result when ON EMPTY is ERROR.
func (q *jsonExprCall) noItem() error {
	if q.hasColumn {
		return pgerr.New(pgerr.NoSqlJsonItem, "no SQL/JSON item found for specified path of column \"%s\"", q.column)
	}
	return pgerr.New(pgerr.NoSqlJsonItem, "no SQL/JSON item found for specified path")
}

// behave is what the clause gives: the value of the behavior, coerced if it needs it, or NULL and the status of a
// behavior whose expression the rewriter evaluates. The error of a value that cannot be coerced is rethrown as
// ExecEvalJsonCoercionFinish does (execExprInterp.c:5300), unless ON ERROR is ERROR, when the coercion does not catch
// errors.
func (q *jsonExprCall) behave(clause string, b jsonBehaviorArg, status int64) (pgtypes.Datum, error) {
	if b.lazy {
		q.c.JsonStatus = status
		return nil, nil
	}
	if !b.coerce {
		return b.value, nil
	}
	return coerceBehavior(q.c, clause, b.typ, !q.throw, q.ret, q.typmod, q.omitQuotes, b.value)
}

// jsonStatus is helper -70.
func jsonStatus(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if c == nil || len(args) != 0 {
		return nil, badArgs(HelperJsonStatus, "no argument")
	}
	return c.JsonStatus, nil
}

// jsonBehavior is helper -71: the clause (1 for ON ERROR and 2 for ON EMPTY), the behavior type, whether errors of the
// coercion are caught (ON ERROR is not ERROR), the RETURNING type and typmod, omit quotes, and the jsonb text of the
// value.
func jsonBehavior(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if c == nil || len(args) != 7 {
		return nil, badArgs(HelperJsonBehavior, "a context and seven arguments")
	}
	var ints [6]int64
	for i := range ints {
		if args[i] == nil {
			return nil, badArgs(HelperJsonBehavior, "a value for each of the first six arguments")
		}
		var err error
		if ints[i], err = argInt(args, i); err != nil {
			return nil, err
		}
	}
	clause := "ON ERROR"
	if ints[0] == 2 {
		clause = "ON EMPTY"
	}
	if ints[1] < 0 || ints[1] >= int64(len(jsonBehaviorNames)) {
		return nil, badArgs(HelperJsonBehavior, "a known behavior")
	}
	return coerceBehavior(c, clause, ints[1], ints[2] != 0, uint32(ints[3]), int32(ints[4]), ints[5] != 0, args[6])
}

// coerceBehavior coerces the jsonb of a behavior to the RETURNING type (ExecEvalJsonCoercion), and rethrows a soft
// error as 42804 with the message of the error as its detail, if catching errors.
func coerceBehavior(c *Ctx, clause string, typ int64, catch bool, ret uint32, typmod int32, omitQuotes bool, value pgtypes.Datum) (pgtypes.Datum, error) {
	if value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	if !ok {
		return nil, badArgs(HelperJsonBehavior, "jsonb text")
	}
	d, soft, err := populateJSON(c, text, ret, typmod, omitQuotes, catch)
	if err != nil {
		return nil, err
	}
	if soft != nil {
		e := pgerr.New(pgerr.DatatypeMismatch, "could not coerce %s expression (%s) to the RETURNING type", clause, jsonBehaviorNames[typ])
		e.Detail = soft.Message
		return nil, e
	}
	return d, nil
}

// query is JsonPathQuery: the text of the jsonb result, whether the path failed (a suppressed error) and whether there
// was no item.
func (q *jsonExprCall) query(run func(*jvList) (jper, error)) (text string, failed, none bool, err error) {
	found := &jvList{}
	res, err := run(found)
	if err != nil {
		return "", false, false, err
	}
	if res == jperError {
		return "", true, false, nil
	}
	count := len(found.items)
	if count == 0 {
		return "", false, true, nil
	}
	wrap := false
	switch q.wrapper {
	case JsonWrapUnconditional:
		wrap = true
	case JsonWrapConditional:
		wrap = count > 1
	}
	if wrap {
		// The text is built item by item, each reserved before it is added, as jsonb_path_query_array does.
		out := []byte{'['}
		for i, it := range found.items {
			t := it.value().Append(nil)
			if err := q.reserve(2 * (int64(len(t)) + 2)); err != nil {
				return "", false, false, err
			}
			if i > 0 {
				out = append(out, ',', ' ')
			}
			out = append(out, t...)
		}
		return string(append(out, ']')), false, false, nil
	}
	if count > 1 {
		if !q.throw {
			return "", true, false, nil
		}
		var e *pgerr.Error
		if q.hasColumn {
			e = pgerr.New(pgerr.MoreThanOneSqlJsonItem, "JSON path expression for column \"%s\" must return single item when no wrapper is requested", q.column)
		} else {
			e = pgerr.New(pgerr.MoreThanOneSqlJsonItem, "JSON path expression in JSON_QUERY must return single item when no wrapper is requested")
		}
		e.Hint = "Use the WITH WRAPPER clause to wrap SQL/JSON items into an array."
		return "", false, false, e
	}
	t := found.items[0].value().Append(nil)
	if err := q.reserve(int64(len(t))); err != nil {
		return "", false, false, err
	}
	return string(t), false, false, nil
}

// value is JsonPathValue: the one scalar that the path gives, nil for a JSON null.
func (q *jsonExprCall) value(run func(*jvList) (jper, error)) (item *jv, failed, none bool, err error) {
	found := &jvList{}
	res, err := run(found)
	if err != nil {
		return nil, false, false, err
	}
	if res == jperError {
		return nil, true, false, nil
	}
	count := len(found.items)
	if count == 0 {
		return nil, false, true, nil
	}
	single := func(code string) (*jv, bool, bool, error) {
		if !q.throw {
			return nil, true, false, nil
		}
		if q.hasColumn {
			return nil, false, false, pgerr.New(code, "JSON path expression for column \"%s\" must return single scalar item", q.column)
		}
		return nil, false, false, pgerr.New(code, "JSON path expression in JSON_VALUE must return single scalar item")
	}
	if count > 1 {
		return single(pgerr.MoreThanOneSqlJsonItem)
	}
	v := found.items[0].value()
	if v.Kind == pgjsonb.KindArray || v.Kind == pgjsonb.KindObject {
		return single(pgerr.SqlJsonScalarRequired)
	}
	if v.Kind == pgjsonb.KindNull {
		return nil, false, false, nil
	}
	return found.items[0], false, false, nil
}

// coerceQuery is the coercion of the result of JSON_QUERY: none for jsonb, else json_populate_type. A soft error is
// failed, unless ON ERROR is ERROR.
func (q *jsonExprCall) coerceQuery(text string) (d pgtypes.Datum, failed bool, err error) {
	if q.coercion != JsonCoerceJSON {
		return text, false, nil
	}
	d, soft, err := populateJSON(q.c, text, q.ret, q.typmod, q.omitQuotes, !q.throw)
	return d, soft != nil, err
}

// coerceValue is the coercion of the item of JSON_VALUE (ExecGetJsonValueItemString and the input function).
func (q *jsonExprCall) coerceValue(item *jv) (d pgtypes.Datum, failed bool, err error) {
	v := item.value()
	var s string
	switch {
	case q.ret == pgoid.JSONOID || q.ret == pgoid.JSONBOID:
		s = string(v.Append(nil)) // jsonb_out: a string keeps its quotes
	case item.kind == jvDatetime:
		// the output function of the type of the value, in the DateStyle and TimeZone of the session
		t, err := lookupType(item.dt.typid, q.c.Env)
		if err != nil {
			return nil, false, err
		}
		if s, err = t.Out(item.dt.value, q.c.Env); err != nil {
			return nil, false, err
		}
	case v.Kind == pgjsonb.KindString:
		s = v.Str
	case v.Kind == pgjsonb.KindNumber:
		s = v.Num
	case v.Kind == pgjsonb.KindBool:
		s = "f" // boolout
		if v.Bool {
			s = "t"
		}
	default:
		return nil, false, pgerr.New(pgerr.InternalError, "pgfunc: unexpected jsonb value of kind %d", v.Kind)
	}
	if err := q.reserve(int64(len(s))); err != nil {
		return nil, false, err
	}
	if q.coercion != JsonCoerceIO {
		return s, false, nil
	}
	d, soft, err := inputSafe(q.c, s, q.ret, q.typmod, !q.throw)
	return d, soft != nil, err
}

// populateJSON is json_populate_type (jsonfuncs.c:3665) for a scalar type of a jsonb value: the text that the input
// function of the type reads is the jsonb as it prints, or without the quotes of a string if omitQuotes; a jsonb
// target takes the value as it is. A soft error of the input function is the second result if catch, else it is the
// error.
func populateJSON(c *Ctx, text string, ret uint32, typmod int32, omitQuotes, catch bool) (pgtypes.Datum, *pgerr.Error, error) {
	if omitQuotes {
		v := pgjsonb.Decode(text)
		if v == nil {
			return nil, nil, pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", text)
		}
		// JsonbUnquote
		switch v.Kind {
		case pgjsonb.KindString:
			text = v.Str
		case pgjsonb.KindNull:
			text = "null"
		}
	}
	d, soft, err := inputSafe(c, text, ret, typmod, catch)
	// An array type takes no scalar: populate_array says "expected JSON array" (populate_array_report_expected_array,
	// jsonfuncs.c:2510) where the input function of the array reads the text "true" as a malformed literal.
	pe := soft
	if pe == nil {
		errors.As(err, &pe)
	}
	if pe != nil && strings.HasPrefix(pe.Message, "malformed array literal") {
		pe = pgerr.New(pgerr.InvalidTextRepresentation, "expected JSON array")
		if soft != nil {
			return nil, pe, nil
		}
		return nil, nil, pe
	}
	return d, soft, err
}

// inputSafe is InputFunctionCallSafe: the value of the text for the type. A soft error is the second result if catch,
// else it is the error.
func inputSafe(c *Ctx, text string, oid uint32, typmod int32, catch bool) (pgtypes.Datum, *pgerr.Error, error) {
	t, err := lookupType(oid, c.Env)
	if err != nil {
		return nil, nil, err
	}
	d, err := t.In(text, typmod, c.Env)
	if err == nil {
		return d, nil, nil
	}
	var nl *pgtypes.NameLookup
	if errors.As(err, &nl) {
		return nil, nil, pgerr.Unsupported("a result of type %d in JSON_VALUE and JSON_QUERY", oid)
	}
	var pe *pgerr.Error
	if catch && errors.As(err, &pe) && pe.Soft() {
		return nil, pe, nil
	}
	return nil, nil, err
}

// passIDs numbers the PASSING variables as base objects of .keyvalue() (GetJsonPathVar): a variable has its place in the
// list, counted from 1, as id, and the first of two variables of a name is the one that the path finds. n is the length of
// the list.
type passIDs struct {
	id map[string]int
	n  int
}

// passing is the PASSING variables as the object that the path reads, with the error of each variable that
// JsonItemFromDatum cannot convert, which the path raises only if it reads that variable, the date and time values,
// which the path reads as datetime items, and the numbers of the variables as base objects. The first of two variables of
// a name is the one that the path finds (GetJsonPathVar).
func (q *jsonExprCall) passing(args []pgtypes.Datum) (*pgjsonb.Value, map[string]error, map[string]*jvDT, *passIDs, error) {
	if len(args) == 0 {
		return nil, nil, nil, nil, nil
	}
	var bad map[string]error
	var dts map[string]*jvDT
	var obj []byte
	seen := map[string]bool{}
	ids := &passIDs{id: map[string]int{}, n: len(args) / 3}
	obj = append(obj, '{')
	for i := 0; i < len(args); i += 3 {
		name, err := argString(args, i)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		oid, err := argInt(args, i+1)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		ids.id[name] = i/3 + 1
		switch uint32(oid) {
		case pgoid.DATEOID, pgoid.TIMEOID, pgoid.TIMETZOID, pgoid.TIMESTAMPOID, pgoid.TIMESTAMPTZOID:
			if args[i+2] != nil { // a NULL is a JSON null, as for every type
				if dts == nil {
					dts = map[string]*jvDT{}
				}
				dts[name] = &jvDT{typid: uint32(oid), value: args[i+2]}
				continue
			}
		}
		text, why, err := passingValue(q.c, uint32(oid), args[i+2])
		if err != nil {
			return nil, nil, nil, nil, err
		}
		if why != nil {
			if bad == nil {
				bad = map[string]error{}
			}
			bad[name] = why
			continue
		}
		if len(obj) > 1 {
			obj = append(obj, ',')
		}
		obj = pgjson.AppendEscaped(obj, name)
		obj = append(append(obj, ':'), text...)
	}
	obj = append(obj, '}')
	if err := q.reserve(4 * int64(len(obj))); err != nil {
		return nil, nil, nil, nil, err
	}
	// Field searches the pairs by key, in the order jsonb keeps them, which the order of PASSING is not.
	canon, err := pgjsonb.Canonical(string(obj))
	if err != nil {
		return nil, nil, nil, nil, pgerr.New(pgerr.InternalError, "pgfunc: the PASSING variables %q are not JSON: %v", obj, err)
	}
	v := pgjsonb.Decode(canon)
	if v == nil {
		return nil, nil, nil, nil, pgerr.New(pgerr.InternalError, "pgfunc: the PASSING variables %q are not JSON", canon)
	}
	return v, bad, dts, ids, nil
}

// passingValue is JsonItemFromDatum (jsonpath_exec.c:3036): the JSON text of the value of a variable. A variable that
// cannot be converted gives why, which the path raises when it reads the variable; a NULL is a JSON null whatever
// the type.
func passingValue(c *Ctx, oid uint32, d pgtypes.Datum) (text string, why error, err error) {
	if d == nil {
		return "null", nil, nil
	}
	switch oid {
	case pgoid.BOOLOID:
		if v, ok := d.(int64); ok {
			if v != 0 {
				return "true", nil, nil
			}
			return "false", nil, nil
		}
	case pgoid.INT2OID, pgoid.INT4OID, pgoid.INT8OID:
		if v, ok := d.(int64); ok {
			return strconv.FormatInt(v, 10), nil, nil
		}
	case pgoid.NUMERICOID:
		if s, ok := d.(string); ok {
			return numberText(s)
		}
	case pgoid.FLOAT4OID, pgoid.FLOAT8OID:
		prec := 15
		if oid == pgoid.FLOAT4OID {
			prec = 6
		}
		n, err := floatToNumeric(prec)(c, []pgtypes.Datum{d})
		if err != nil {
			return "", nil, err
		}
		return numberText(n.(string))
	case pgoid.TEXTOID, pgoid.VARCHAROID:
		if s, ok := d.(string); ok {
			return string(pgjson.AppendEscaped(nil, s)), nil, nil
		}
	case pgoid.JSONBOID:
		if s, ok := d.(string); ok {
			return s, nil, nil
		}
	case pgoid.JSONOID:
		if s, ok := d.(string); ok {
			canon, err := pgjsonb.Canonical(s)
			if err != nil {
				return "", err, nil // jsonb_in raises it when the path reads the variable
			}
			return canon, nil, nil
		}
	default:
		name := strconv.Itoa(int(oid))
		if c.Session != nil {
			var err error
			if name, err = c.Session.FormatType(oid, -1, false); err != nil {
				return "", nil, err
			}
		}
		return "", pgerr.New(pgerr.InvalidParameterValue, "could not convert value of type %s to jsonpath", name), nil
	}
	return "", nil, pgerr.New(pgerr.InternalError, "pgfunc: %T is not a value of type %d", d, oid)
}

// numberText is the JSON text of a numeric; NaN and the infinities are not JSON, and a jsonpath variable cannot hold
// them here.
func numberText(s string) (string, error, error) {
	switch s {
	case "NaN", "Infinity", "-Infinity":
		return "", pgerr.Unsupported("the value %s in PASSING of SQL/JSON functions", s), nil
	}
	return s, nil, nil
}
