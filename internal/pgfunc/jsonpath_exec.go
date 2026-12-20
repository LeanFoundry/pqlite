package pgfunc

import (
	"errors"
	"math"
	"regexp"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The executor of jsonpath is jsonpath_exec.c of PostgreSQL 18.7, without the JSON_TABLE part. The values it works on
// are jv, which stands for JsonbValue: a scalar, or a container (an array or an object) of a jsonb tree, which is a
// jbvBinary in PostgreSQL. A path item that PostgreSQL ends with ereport(ERROR) ends here with a panic of jpThrow,
// which jsonPathRun recovers: that is the longjmp of the C code. What the C code returns as jperError without
// throwing, in a context that does not throw, is the result jperError.

type jpKind uint8

const (
	jvNull jpKind = iota
	jvString
	jvNumeric
	jvBool
	jvArray
	jvObject
	jvDatetime // a date or time value, which the datetime methods make; its text is in str
)

// jv is a SQL/JSON item. A numeric that comes from a stored document is read when it is first used.
type jv struct {
	kind    jpKind
	str     string
	num     pgnum.Var
	numText string
	hasNum  bool
	size    int64 // what the executor made for the item (the digits or characters), which a list that holds it counts
	b       bool
	c       *pgjsonb.Value // the array or object, whose elements are read when the item is unwrapped
	dt      *jvDT          // the value of a jvDatetime
}

var (
	jvNullItem  = &jv{kind: jvNull}
	jvTrueItem  = &jv{kind: jvBool, b: true}
	jvFalseItem = &jv{kind: jvBool}
)

func jvNumber(n pgnum.Var) *jv { return &jv{kind: jvNumeric, num: n, hasNum: true} }
func jvText(s string) *jv      { return &jv{kind: jvString, str: s} }

// number and text are the items that the executor makes of a value that it computed: what they hold counts against
// the memory limit, as a number of 130,001 digits or a string of that many characters is not small. The size is checked
// when the item is made, and counted for as long as a list holds the item (jvList.append): an item that a filter
// makes and drops does not add up. The items of the document share its text, which the call reserved.
func (x *jpExec) number(n pgnum.Var) *jv {
	v := jvNumber(n)
	v.size = int64(n.Size())
	x.check(v.size)
	return v
}

func (x *jpExec) text(s string) *jv {
	v := jvText(s)
	v.size = int64(len(s))
	x.check(v.size)
	return v
}

// jvOf is the item of a jsonb value.
func jvOf(v *pgjsonb.Value) *jv {
	switch v.Kind {
	case pgjsonb.KindString:
		return jvText(v.Str)
	case pgjsonb.KindNumber:
		return &jv{kind: jvNumeric, numText: v.Num}
	case pgjsonb.KindBool:
		if v.Bool {
			return jvTrueItem
		}
		return jvFalseItem
	case pgjsonb.KindArray:
		return &jv{kind: jvArray, c: v}
	case pgjsonb.KindObject:
		return &jv{kind: jvObject, c: v}
	}
	return jvNullItem
}

// numeric is the value of a numeric item.
func (v *jv) numeric() pgnum.Var {
	if !v.hasNum {
		n, err := pgnum.Parse(v.numText)
		if err != nil {
			panic(jpThrow{pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb number %q is not a numeric", v.numText)})
		}
		v.num, v.hasNum = n, true
	}
	return v.num
}

// value is the jsonb value of an item, for the result of a function.
func (v *jv) value() *pgjsonb.Value {
	switch v.kind {
	case jvString, jvDatetime:
		return &pgjsonb.Value{Kind: pgjsonb.KindString, Str: v.str}
	case jvNumeric:
		if v.hasNum {
			return &pgjsonb.Value{Kind: pgjsonb.KindNumber, Num: v.num.String()}
		}
		return &pgjsonb.Value{Kind: pgjsonb.KindNumber, Num: v.numText}
	case jvBool:
		return &pgjsonb.Value{Kind: pgjsonb.KindBool, Bool: v.b}
	case jvArray, jvObject:
		return v.c
	}
	return &pgjsonb.Value{Kind: pgjsonb.KindNull}
}

func (v *jv) isContainer() bool { return v.kind == jvArray || v.kind == jvObject }

// typeName is JsonbTypeName.
func (v *jv) typeName() string {
	switch v.kind {
	case jvString:
		return "string"
	case jvNumeric:
		return "number"
	case jvBool:
		return "boolean"
	case jvArray:
		return "array"
	case jvObject:
		return "object"
	case jvDatetime:
		return datetimeTypeName(v.dt.typid)
	}
	return "null"
}

// jvList is a JsonValueList; a nil *jvList is the NULL list of the C code, where only the existence of a result counts.
// A list made by newList reserves memory for each item.
type jvList struct {
	items []*jv
	x     *jpExec
	held  int64
}

func (l *jvList) append(v *jv) {
	if l.x != nil {
		l.x.reserve(jvItemCost + v.size)
		l.held += jvItemCost + v.size
	}
	l.items = append(l.items, v)
}
func (l *jvList) isEmpty() bool { return len(l.items) == 0 }

// release gives back what the list reserved, when the list is not needed any more.
func (l *jvList) release() {
	if l.x != nil && l.x.c != nil && l.x.c.Mem != nil {
		l.x.c.Mem.Release(l.held)
		l.x.held -= l.held
	}
	l.held = 0
}

// jper is JsonPathExecResult.
type jper uint8

const (
	jperOk jper = iota
	jperNotFound
	jperError
)

// jpb is JsonPathBool.
type jpb uint8

const (
	jpbFalse jpb = iota
	jpbTrue
	jpbUnknown
)

// jpThrow is the panic of an error that the path raises.
type jpThrow struct{ err error }

// jpExec is JsonPathExecContext.
type jpExec struct {
	c       *Ctx
	vars    *pgjsonb.Value // the object of the variables, nil if there is none
	bad     map[string]error
	dts     map[string]*jvDT // the date and time PASSING variables of SQL/JSON, which are items of their own
	root    *jv
	current *jv
	base    struct { // the "base object" of .keyvalue()
		c  *pgjsonb.Value
		id int
	}
	ids                   *passIDs                           // the numbers of the PASSING variables of SQL/JSON as base objects, nil for the vars of jsonb_path_*
	layouts               map[*pgjsonb.Value]*pgjsonb.Layout // the offsets of the objects in the binary form of a base object, made when .keyvalue() needs one
	lastGeneratedObjectID int
	innermostArraySize    int
	lax                   bool
	ignoreStructural      bool
	throw                 bool
	useTz                 bool
	steps                 int
	depth                 int   // the calls of item, boolItem and anyItem that are open
	held                  int64 // what the lists of items reserved and have not given back
}

// jpMaxDepth is the depth of the executor's recursion that fails with 54001, as check_stack_depth does in
// executeItemOptUnwrapTarget, executeBoolItem and executeAnyItem. Go would end the whole process at 1 GB of stack,
// which this depth does not come near (about 1 KB for each call).
const jpMaxDepth = 20000

// enter counts a call of the recursion; leave is called when it ends.
func (x *jpExec) enter() {
	if x.depth++; x.depth > jpMaxDepth {
		e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
		e.Hint = pgerr.StackDepthHint
		x.raise(e)
	}
}

func (x *jpExec) leave() { x.depth-- }

// jvItemCost is what an item of a list is counted as against the memory limit: the pointer of the list and the item,
// whose containers the document holds already.
const jvItemCost = 128

// reserve takes n bytes of the memory limit of the statement for the run, which is 53200 over the limit.
func (x *jpExec) reserve(n int64) {
	if x.c == nil || x.c.Mem == nil {
		return
	}
	if err := x.c.Mem.Reserve(n); err != nil {
		x.raise(err)
	}
	x.held += n
}

// check fails with the out of memory error if n bytes are over the limit, and keeps nothing.
func (x *jpExec) check(n int64) {
	if x.c == nil || x.c.Mem == nil {
		return
	}
	if err := x.c.Mem.Reserve(n); err != nil {
		x.raise(err)
	}
	x.c.Mem.Release(n)
}

// newList is a list whose items count against the memory limit.
func (x *jpExec) newList() *jvList { return &jvList{x: x} }

// fail is RETURN_ERROR: the error is raised in a context that throws, and the result is jperError in one that does not.
func (x *jpExec) fail(code, format string, args ...any) jper {
	if x.throw {
		panic(jpThrow{pgerr.New(code, format, args...)})
	}
	return jperError
}

// raise is an ereport(ERROR) that no context suppresses.
func (x *jpExec) raise(e error) { panic(jpThrow{e}) }

// tick is CHECK_FOR_INTERRUPTS, polled every 256 steps.
func (x *jpExec) tick() {
	x.steps++
	if x.steps&255 == 0 && x.c != nil && x.c.Cancel != nil {
		if err := x.c.Cancel(); err != nil {
			panic(jpThrow{err})
		}
	}
}

// jsonPathRun is executeJsonPath: the path on the document. result is nil when only the existence of an item counts.
// An error that the path raises is the error; the result is jperError for one that was suppressed.
func jsonPathRun(c *Ctx, path *pgjsonpath.Path, doc, vars *pgjsonb.Value, throw bool, result *jvList, useTz bool) (res jper, err error) {
	return jsonPathRunVars(c, path, doc, vars, nil, nil, nil, throw, result, useTz)
}

// jsonPathRunVars is jsonPathRun with the PASSING variables of SQL/JSON that are not in vars: bad gives the error of each
// that cannot be converted, which is raised when the path reads it, dts the date and time values (JsonItemFromDatum,
// jsonpath_exec.c:3036) and ids the numbers that the variables have as base objects.
func jsonPathRunVars(c *Ctx, path *pgjsonpath.Path, doc, vars *pgjsonb.Value, bad map[string]error, dts map[string]*jvDT, ids *passIDs, throw bool, result *jvList, useTz bool) (res jper, err error) {
	x := &jpExec{c: c, vars: vars, bad: bad, dts: dts, ids: ids, lax: path.Lax, ignoreStructural: path.Lax, throw: throw, useTz: useTz, innermostArraySize: -1}
	if result != nil {
		result.x = x
	}
	defer func() {
		if r := recover(); r != nil {
			t, ok := r.(jpThrow)
			if !ok {
				panic(r)
			}
			res, err = jperError, t.err
		}
		// What the lists reserved is given back, but the items of the result: the caller holds them until it has used
		// them (jsonPathCall.done).
		keep := int64(0)
		if result != nil {
			if err == nil {
				keep = result.held
			} else {
				result.held = 0
			}
			result.x = nil
		}
		if c != nil && c.Mem != nil {
			c.Mem.Release(x.held - keep)
		}
	}()
	// countVariablesFromJsonb
	x.lastGeneratedObjectID = 1
	if vars != nil {
		if vars.Kind != pgjsonb.KindObject {
			e := pgerr.New(pgerr.InvalidParameterValue, "\"vars\" argument is not an object")
			e.Detail = "Jsonpath parameters should be encoded as key-value pairs of \"vars\" object."
			return jperError, e
		}
		x.lastGeneratedObjectID = 2
	}
	if ids != nil {
		x.lastGeneratedObjectID = 1 + ids.n // CountJsonPathVars: the length of the list
	}
	root := jvOf(doc)
	x.root, x.current = root, root
	if !path.Lax && result == nil {
		// In strict mode the complete list of values shows that there are no errors at all.
		vals := x.newList()
		res = x.execute(path.Expr, root, vals)
		if res == jperError {
			return res, nil
		}
		if vals.isEmpty() {
			return jperNotFound, nil
		}
		return jperOk, nil
	}
	return x.execute(path.Expr, root, result), nil
}

// execute is executeItem: with automatic unwrapping of the current item in lax mode.
func (x *jpExec) execute(jsp *pgjsonpath.Item, jb *jv, found *jvList) jper {
	return x.item(jsp, jb, found, x.lax)
}

// next is executeNextItem: the item that follows cur on the value v, or v goes to the list of results.
func (x *jpExec) next(cur *pgjsonpath.Item, v *jv, found *jvList) jper {
	if cur.Next != nil {
		return x.execute(cur.Next, v, found)
	}
	if found != nil {
		found.append(v)
	}
	return jperOk
}

// opName is jspOperationName.
func opName(t pgjsonpath.ItemType) string {
	switch t {
	case pgjsonpath.And:
		return "&&"
	case pgjsonpath.Or:
		return "||"
	case pgjsonpath.Equal:
		return "=="
	case pgjsonpath.NotEqual:
		return "!="
	case pgjsonpath.Less:
		return "<"
	case pgjsonpath.Greater:
		return ">"
	case pgjsonpath.LessOrEqual:
		return "<="
	case pgjsonpath.GreaterOrEqual:
		return ">="
	case pgjsonpath.Add, pgjsonpath.Plus:
		return "+"
	case pgjsonpath.Sub, pgjsonpath.Minus:
		return "-"
	case pgjsonpath.Mul:
		return "*"
	case pgjsonpath.Div:
		return "/"
	case pgjsonpath.Mod:
		return "%"
	case pgjsonpath.TypeMethod:
		return "type"
	case pgjsonpath.Size:
		return "size"
	case pgjsonpath.Abs:
		return "abs"
	case pgjsonpath.Floor:
		return "floor"
	case pgjsonpath.Ceiling:
		return "ceiling"
	case pgjsonpath.Double:
		return "double"
	case pgjsonpath.Datetime:
		return "datetime"
	case pgjsonpath.KeyValue:
		return "keyvalue"
	case pgjsonpath.StartsWith:
		return "starts with"
	case pgjsonpath.LikeRegex:
		return "like_regex"
	case pgjsonpath.Bigint:
		return "bigint"
	case pgjsonpath.Boolean:
		return "boolean"
	case pgjsonpath.Date:
		return "date"
	case pgjsonpath.Decimal:
		return "decimal"
	case pgjsonpath.Integer:
		return "integer"
	case pgjsonpath.Number:
		return "number"
	case pgjsonpath.StringMethod:
		return "string"
	case pgjsonpath.Time:
		return "time"
	case pgjsonpath.TimeTz:
		return "time_tz"
	case pgjsonpath.Timestamp:
		return "timestamp"
	case pgjsonpath.TimestampTz:
		return "timestamp_tz"
	}
	return "?"
}

// setBase is setBaseObject: it makes jbv, if it is a container, the base object, and returns the one it replaces.
func (x *jpExec) setBase(jb *jv, id int) (oldC *pgjsonb.Value, oldID int) {
	oldC, oldID = x.base.c, x.base.id
	x.base.c = nil
	if jb.isContainer() {
		x.base.c = jb.c
	}
	x.base.id = id
	return
}

// arraySize is JsonbArraySize: the size of an array, -1 for an item that is not one.
func arraySize(jb *jv) int {
	if jb.kind == jvArray {
		return len(jb.c.Elems)
	}
	return -1
}

// item is executeItemOptUnwrapTarget, the main function of the executor: it walks the structure of the path, finds
// the relevant parts of the document and evaluates the expressions over them. With unwrap, an array that is the
// current item is replaced by its members.
func (x *jpExec) item(jsp *pgjsonpath.Item, jb *jv, found *jvList, unwrap bool) jper {
	x.enter()
	defer x.leave()
	x.tick()
	res := jperNotFound
	switch jsp.Type {
	case pgjsonpath.Null, pgjsonpath.Bool, pgjsonpath.Numeric, pgjsonpath.String, pgjsonpath.Variable:
		hasNext := jsp.Next != nil
		if !hasNext && found == nil && jsp.Type != pgjsonpath.Variable {
			// The evaluation is skipped, but not for a variable, whose absence is an error.
			return jperOk
		}
		oldC, oldID := x.base.c, x.base.id
		v := x.literal(jsp)
		res = x.next(jsp, v, found)
		x.base.c, x.base.id = oldC, oldID

	case pgjsonpath.And, pgjsonpath.Or, pgjsonpath.Not, pgjsonpath.IsUnknown, pgjsonpath.Equal, pgjsonpath.NotEqual,
		pgjsonpath.Less, pgjsonpath.Greater, pgjsonpath.LessOrEqual, pgjsonpath.GreaterOrEqual, pgjsonpath.Exists,
		pgjsonpath.StartsWith, pgjsonpath.LikeRegex:
		res = x.appendBool(jsp, found, x.boolItem(jsp, jb, true))

	case pgjsonpath.Add, pgjsonpath.Sub, pgjsonpath.Mul, pgjsonpath.Div, pgjsonpath.Mod:
		return x.binaryArithm(jsp, jb, found)

	case pgjsonpath.Plus, pgjsonpath.Minus:
		return x.unaryArithm(jsp, jb, found)

	case pgjsonpath.AnyArray:
		switch {
		case jb.kind == jvArray:
			res = x.anyItem(jsp.Next, jb.c, found, 1, 1, 1, false, x.lax)
		case x.lax:
			res = x.next(jsp, jb, found)
		case !x.ignoreStructural:
			return x.fail(pgerr.SqlJsonArrayNotFound, "jsonpath wildcard array accessor can only be applied to an array")
		}

	case pgjsonpath.AnyKey:
		switch {
		case jb.kind == jvObject:
			return x.anyItem(jsp.Next, jb.c, found, 1, 1, 1, false, x.lax)
		case unwrap && jb.kind == jvArray:
			return x.unwrapArray(jsp, jb, found, false)
		case !x.ignoreStructural:
			return x.fail(pgerr.SqlJsonObjectNotFound, "jsonpath wildcard member accessor can only be applied to an object")
		}

	case pgjsonpath.IndexArray:
		if jb.kind == jvArray || x.lax {
			res = x.indexArray(jsp, jb, found)
		} else if !x.ignoreStructural {
			return x.fail(pgerr.SqlJsonArrayNotFound, "jsonpath array accessor can only be applied to an array")
		}

	case pgjsonpath.Any:
		if jsp.AnyFirst == 0 {
			// First try without any intermediate steps.
			saved := x.ignoreStructural
			x.ignoreStructural = true
			res = x.next(jsp, jb, found)
			x.ignoreStructural = saved
			if res == jperOk && found == nil {
				break
			}
		}
		if jb.isContainer() {
			res = x.anyItem(jsp.Next, jb.c, found, 1, jsp.AnyFirst, jsp.AnyLast, true, x.lax)
		}

	case pgjsonpath.Key:
		switch {
		case jb.kind == jvObject:
			if v := jb.c.Field(jsp.Str); v != nil {
				res = x.next(jsp, jvOf(v), found)
			} else if !x.ignoreStructural {
				return x.fail(pgerr.SqlJsonMemberNotFound, "JSON object does not contain key \"%s\"", jsp.Str)
			}
		case unwrap && jb.kind == jvArray:
			return x.unwrapArray(jsp, jb, found, false)
		case !x.ignoreStructural:
			return x.fail(pgerr.SqlJsonMemberNotFound, "jsonpath member accessor can only be applied to an object")
		}

	case pgjsonpath.Current:
		res = x.next(jsp, x.current, found)

	case pgjsonpath.Root:
		jb = x.root
		oldC, oldID := x.setBase(jb, 0)
		res = x.next(jsp, jb, found)
		x.base.c, x.base.id = oldC, oldID

	case pgjsonpath.Filter:
		if unwrap && jb.kind == jvArray {
			return x.unwrapArray(jsp, jb, found, false)
		}
		if x.nestedBool(jsp.Left, jb) != jpbTrue {
			res = jperNotFound
		} else {
			res = x.next(jsp, jb, found)
		}

	case pgjsonpath.TypeMethod:
		res = x.next(jsp, jvText(jb.typeName()), found)

	case pgjsonpath.Size:
		size := arraySize(jb)
		if size < 0 {
			if !x.lax {
				if !x.ignoreStructural {
					return x.fail(pgerr.SqlJsonArrayNotFound, "jsonpath item method .%s() can only be applied to an array", opName(jsp.Type))
				}
				break
			}
			size = 1
		}
		res = x.next(jsp, x.number(pgnum.FromInt64(int64(size))), found)

	case pgjsonpath.Abs:
		return x.numericMethod(jsp, jb, unwrap, found, func(n pgnum.Var) (pgnum.Var, error) { return pgnum.Abs(n), nil })
	case pgjsonpath.Floor:
		return x.numericMethod(jsp, jb, unwrap, found, pgnum.Floor)
	case pgjsonpath.Ceiling:
		return x.numericMethod(jsp, jb, unwrap, found, pgnum.Ceil)

	case pgjsonpath.Double, pgjsonpath.Bigint, pgjsonpath.Boolean, pgjsonpath.Decimal, pgjsonpath.Number,
		pgjsonpath.Integer, pgjsonpath.StringMethod:
		if unwrap && jb.kind == jvArray {
			return x.unwrapArray(jsp, jb, found, false)
		}
		v, r := x.conversion(jsp, jb)
		if v == nil {
			return r
		}
		res = x.next(jsp, v, found)

	case pgjsonpath.Datetime, pgjsonpath.Date, pgjsonpath.Time, pgjsonpath.TimeTz, pgjsonpath.Timestamp, pgjsonpath.TimestampTz:
		if unwrap && jb.kind == jvArray {
			return x.unwrapArray(jsp, jb, found, false)
		}
		return x.dateTimeMethod(jsp, jb, found)

	case pgjsonpath.KeyValue:
		if unwrap && jb.kind == jvArray {
			return x.unwrapArray(jsp, jb, found, false)
		}
		return x.keyValueMethod(jsp, jb, found)

	case pgjsonpath.Last:
		if x.innermostArraySize < 0 {
			x.raise(pgerr.New(pgerr.InternalError, "evaluating jsonpath LAST outside of array subscript"))
		}
		if jsp.Next == nil && found == nil {
			res = jperOk
			break
		}
		res = x.next(jsp, x.number(pgnum.FromInt64(int64(x.innermostArraySize-1))), found)

	default:
		x.raise(pgerr.New(pgerr.InternalError, "unrecognized jsonpath item type: %d", jsp.Type))
	}
	return res
}

// literal is getJsonPathItem: the value of a literal or of a variable.
func (x *jpExec) literal(jsp *pgjsonpath.Item) *jv {
	switch jsp.Type {
	case pgjsonpath.Null:
		return jvNullItem
	case pgjsonpath.Bool:
		if jsp.Bool {
			return jvTrueItem
		}
		return jvFalseItem
	case pgjsonpath.Numeric:
		return jvNumber(jsp.Num)
	case pgjsonpath.String:
		return jvText(jsp.Str)
	}
	// getJsonPathVariable
	if d := x.dts[jsp.Str]; d != nil {
		return x.datetimeItem(d.typid, d.value, 0)
	}
	var v *pgjsonb.Value
	if x.vars != nil {
		v = x.vars.Field(jsp.Str)
	}
	if v == nil {
		if err := x.bad[jsp.Str]; err != nil {
			x.raise(err)
		}
		x.raise(pgerr.New(pgerr.UndefinedObject, "could not find jsonpath variable \"%s\"", jsp.Str))
	}
	if x.ids != nil {
		// A PASSING variable is a base object of its own, numbered by its place in the list.
		x.base.c, x.base.id = nil, x.ids.id[jsp.Str]
		item := jvOf(v)
		if item.isContainer() {
			x.base.c = item.c
		}
		return item
	}
	// The base object of a variable is the document of the variables, with id 1.
	x.base.c, x.base.id = x.vars, 1
	return jvOf(v)
}

// unwrapArray is executeItemUnwrapTargetArray: jsp is executed for each member of the array.
func (x *jpExec) unwrapArray(jsp *pgjsonpath.Item, jb *jv, found *jvList, unwrapElements bool) jper {
	return x.anyItem(jsp, jb.c, found, 1, 1, 1, false, unwrapElements)
}

// indexArray is the case jpiIndexArray of executeItemOptUnwrapTarget: array[subscripts].
func (x *jpExec) indexArray(jsp *pgjsonpath.Item, jb *jv, found *jvList) jper {
	res := jperNotFound
	innermost := x.innermostArraySize
	size := arraySize(jb)
	singleton := size < 0
	if singleton {
		size = 1
	}
	x.innermostArraySize = size // for LAST
	for _, el := range jsp.Elems {
		var from, to int32
		var r jper
		from, r = x.arrayIndex(el.From, jb)
		if r == jperError {
			res = r
			break
		}
		if el.To != nil {
			to, r = x.arrayIndex(el.To, jb)
			if r == jperError {
				res = r
				break
			}
		} else {
			to = from
		}
		if !x.ignoreStructural && (from < 0 || from > to || int(to) >= size) {
			return x.fail(pgerr.InvalidSqlJsonSubscript, "jsonpath array subscript is out of bounds")
		}
		if from < 0 {
			from = 0
		}
		if int(to) >= size {
			to = int32(size - 1)
		}
		res = jperNotFound
		for index := from; index <= to; index++ {
			var v *jv
			if singleton {
				v = jb
			} else {
				v = jvOf(jb.c.Elems[index])
			}
			if jsp.Next == nil && found == nil {
				return jperOk
			}
			res = x.next(jsp, v, found)
			if res == jperError {
				break
			}
			if res == jperOk && found == nil {
				break
			}
		}
		if res == jperError {
			break
		}
		if res == jperOk && found == nil {
			break
		}
	}
	x.innermostArraySize = innermost
	return res
}

// arrayIndex is getArrayIndex: the subscript, a numeric item truncated to an integer.
func (x *jpExec) arrayIndex(jsp *pgjsonpath.Item, jb *jv) (int32, jper) {
	found := x.newList()
	defer found.release()
	if res := x.execute(jsp, jb, found); res == jperError {
		return 0, res
	}
	if len(found.items) != 1 || found.items[0].kind != jvNumeric {
		return 0, x.fail(pgerr.InvalidSqlJsonSubscript, "jsonpath array subscript is not a single numeric value")
	}
	t, err := pgnum.Trunc(found.items[0].numeric(), 0)
	var n int64
	ok := err == nil
	if ok {
		n, ok = t.Int64()
	}
	if !ok || n < math.MinInt32 || n > math.MaxInt32 {
		return 0, x.fail(pgerr.InvalidSqlJsonSubscript, "jsonpath array subscript is out of integer range")
	}
	return int32(n), jperOk
}

// anyItem is executeAnyItem: .**, .* and [*]. Each member of the container, and at deeper levels of what it holds,
// goes to jsp, or to the results if there is no jsp.
func (x *jpExec) anyItem(jsp *pgjsonpath.Item, c *pgjsonb.Value, found *jvList, level, first, last uint32, ignoreStructural, unwrapNext bool) jper {
	x.enter()
	defer x.leave()
	res := jperNotFound
	if level > last {
		return res
	}
	n := len(c.Elems)
	if c.Kind == pgjsonb.KindObject {
		n = len(c.Pairs)
	}
	for i := 0; i < n; i++ {
		var elem *pgjsonb.Value
		if c.Kind == pgjsonb.KindObject {
			elem = c.Pairs[i].Val
		} else {
			elem = c.Elems[i]
		}
		v := jvOf(elem)
		if level >= first || (first == pgjsonpath.AnyMax && last == pgjsonpath.AnyMax && !v.isContainer()) { // leaves only requested
			if jsp != nil {
				if ignoreStructural {
					saved := x.ignoreStructural
					x.ignoreStructural = true
					res = x.item(jsp, v, found, unwrapNext)
					x.ignoreStructural = saved
				} else {
					res = x.item(jsp, v, found, unwrapNext)
				}
				if res == jperError {
					break
				}
				if res == jperOk && found == nil {
					break
				}
			} else if found != nil {
				found.append(v)
			} else {
				return jperOk
			}
		}
		if level < last && v.isContainer() {
			res = x.anyItem(jsp, v.c, found, level+1, first, last, ignoreStructural, unwrapNext)
			if res == jperError {
				break
			}
			if res == jperOk && found == nil {
				break
			}
		}
	}
	return res
}

// unwrapResult is executeItemOptUnwrapResult: like execute, but with unwrap the arrays of the results are replaced by
// their members in lax mode.
func (x *jpExec) unwrapResult(jsp *pgjsonpath.Item, jb *jv, unwrap bool, found *jvList) jper {
	if unwrap && x.lax {
		seq := x.newList()
		defer seq.release()
		res := x.execute(jsp, jb, seq)
		if res == jperError {
			return res
		}
		for _, it := range seq.items {
			if it.kind == jvArray {
				x.unwrapArray(nil, it, found, false)
			} else {
				found.append(it)
			}
		}
		return jperOk
	}
	return x.execute(jsp, jb, found)
}

// unwrapResultNoThrow is executeItemOptUnwrapResultNoThrow: the same, with the errors that can be suppressed.
func (x *jpExec) unwrapResultNoThrow(jsp *pgjsonpath.Item, jb *jv, unwrap bool, found *jvList) jper {
	throw := x.throw
	x.throw = false
	res := x.unwrapResult(jsp, jb, unwrap, found)
	x.throw = throw
	return res
}

// boolItem is executeBoolItem: a predicate, which is true, false or unknown.
func (x *jpExec) boolItem(jsp *pgjsonpath.Item, jb *jv, canHaveNext bool) jpb {
	x.enter()
	defer x.leave()
	if !canHaveNext && jsp.Next != nil {
		x.raise(pgerr.New(pgerr.InternalError, "boolean jsonpath item cannot have next item"))
	}
	switch jsp.Type {
	case pgjsonpath.And:
		res := x.boolItem(jsp.Left, jb, false)
		if res == jpbFalse {
			return jpbFalse
		}
		// SQL/JSON says that the second argument is checked in case of an error as well.
		if res2 := x.boolItem(jsp.Right, jb, false); res2 != jpbTrue {
			return res2
		}
		return res
	case pgjsonpath.Or:
		res := x.boolItem(jsp.Left, jb, false)
		if res == jpbTrue {
			return jpbTrue
		}
		if res2 := x.boolItem(jsp.Right, jb, false); res2 != jpbFalse {
			return res2
		}
		return res
	case pgjsonpath.Not:
		switch x.boolItem(jsp.Left, jb, false) {
		case jpbUnknown:
			return jpbUnknown
		case jpbTrue:
			return jpbFalse
		}
		return jpbTrue
	case pgjsonpath.IsUnknown:
		if x.boolItem(jsp.Left, jb, false) == jpbUnknown {
			return jpbTrue
		}
		return jpbFalse
	case pgjsonpath.Equal, pgjsonpath.NotEqual, pgjsonpath.Less, pgjsonpath.Greater, pgjsonpath.LessOrEqual, pgjsonpath.GreaterOrEqual:
		return x.predicate(jsp, jsp.Left, jsp.Right, jb, true, func(l, r *jv) jpb { return x.compareItems(jsp.Type, l, r) })
	case pgjsonpath.StartsWith: // 'whole STARTS WITH initial'
		return x.predicate(jsp, jsp.Left, jsp.Right, jb, false, func(whole, initial *jv) jpb {
			if whole.kind != jvString || initial.kind != jvString {
				return jpbUnknown
			}
			if strings.HasPrefix(whole.str, initial.str) {
				return jpbTrue
			}
			return jpbFalse
		})
	case pgjsonpath.LikeRegex: // 'expr LIKE_REGEX pattern FLAGS flags'
		var re *regexp.Regexp
		return x.predicate(jsp, jsp.Left, nil, jb, false, func(str, _ *jv) jpb {
			if str.kind != jvString {
				return jpbUnknown
			}
			if re == nil {
				re = x.regex(jsp) // compiled when the first string comes, as the C code does
			}
			if re.MatchString(str.str) {
				return jpbTrue
			}
			return jpbFalse
		})
	case pgjsonpath.Exists:
		if !x.lax {
			// In strict mode the complete list of values shows that there are no errors at all.
			vals := x.newList()
			defer vals.release()
			if x.unwrapResultNoThrow(jsp.Left, jb, false, vals) == jperError {
				return jpbUnknown
			}
			if vals.isEmpty() {
				return jpbFalse
			}
			return jpbTrue
		}
		switch x.unwrapResultNoThrow(jsp.Left, jb, false, nil) {
		case jperError:
			return jpbUnknown
		case jperOk:
			return jpbTrue
		}
		return jpbFalse
	}
	x.raise(pgerr.New(pgerr.InternalError, "invalid boolean jsonpath item type: %d", jsp.Type))
	return jpbUnknown
}

// nestedBool is executeNestedBoolItem: the predicate of a filter, which has the item it filters as @.
func (x *jpExec) nestedBool(jsp *pgjsonpath.Item, jb *jv) jpb {
	prev := x.current
	x.current = jb
	res := x.boolItem(jsp, jb, false)
	x.current = prev
	return res
}

// predicate is executePredicate: a unary or binary predicate has existence semantics, because its operands are
// sequences of items. It is true if a pair of items of the two sequences satisfies it. In strict mode every pair is
// examined to check that there is no error, and one error makes the result unknown.
func (x *jpExec) predicate(pred, larg, rarg *pgjsonpath.Item, jb *jv, unwrapRightArg bool, exec func(l, r *jv) jpb) jpb {
	lseq, rseq := x.newList(), x.newList()
	defer lseq.release()
	defer rseq.release()
	// The left argument is always unwrapped.
	if x.unwrapResultNoThrow(larg, jb, true, lseq) == jperError {
		return jpbUnknown
	}
	if rarg != nil {
		// The right argument is unwrapped if the predicate says so.
		if x.unwrapResultNoThrow(rarg, jb, unwrapRightArg, rseq) == jperError {
			return jpbUnknown
		}
	}
	errored, found := false, false
	for _, l := range lseq.items {
		rs := rseq.items
		if rarg == nil {
			rs = []*jv{nil} // a single pass
		}
		for _, r := range rs {
			switch exec(l, r) {
			case jpbUnknown:
				if !x.lax {
					return jpbUnknown
				}
				errored = true
			case jpbTrue:
				if x.lax {
					return jpbTrue
				}
				found = true
			}
		}
	}
	if found { // possible only in strict mode
		return jpbTrue
	}
	if errored { // possible only in lax mode
		return jpbUnknown
	}
	return jpbFalse
}

// appendBool is appendBoolResult: a predicate is the item true, false or null, which goes on to the next item.
func (x *jpExec) appendBool(jsp *pgjsonpath.Item, found *jvList, res jpb) jper {
	if jsp.Next == nil && found == nil {
		return jperOk // a singleton boolean value was found
	}
	v := jvNullItem
	switch res {
	case jpbTrue:
		v = jvTrueItem
	case jpbFalse:
		v = jvFalseItem
	}
	return x.next(jsp, v, found)
}

// compareItems is compareItems: two scalars of one type are compared, anything else is unknown.
func (x *jpExec) compareItems(op pgjsonpath.ItemType, a, b *jv) jpb {
	// An array and an object are both a jbvBinary, which is not comparable.
	if a.kind != b.kind && !(a.isContainer() && b.isContainer()) {
		if a.kind == jvNull || b.kind == jvNull {
			// Equality and order comparison of nulls to non-nulls is always false, and inequality is true.
			if op == pgjsonpath.NotEqual {
				return jpbTrue
			}
			return jpbFalse
		}
		return jpbUnknown // non-null items of different types are not comparable
	}
	var cmp int
	switch a.kind {
	case jvNull:
		cmp = 0
	case jvBool:
		switch {
		case a.b == b.b:
			cmp = 0
		case a.b:
			cmp = 1
		default:
			cmp = -1
		}
	case jvNumeric:
		cmp = pgnum.Cmp(a.numeric(), b.numeric())
	case jvString:
		// The strings are compared as UTF-8 bytes, which orders them as their code points.
		cmp = strings.Compare(a.str, b.str)
	case jvDatetime:
		var ok bool
		if cmp, ok = x.compareDatetime(a.dt, b.dt); !ok {
			return jpbUnknown
		}
	default:
		return jpbUnknown // non-scalars are not comparable
	}
	var res bool
	switch op {
	case pgjsonpath.Equal:
		res = cmp == 0
	case pgjsonpath.NotEqual:
		res = cmp != 0
	case pgjsonpath.Less:
		res = cmp < 0
	case pgjsonpath.Greater:
		res = cmp > 0
	case pgjsonpath.LessOrEqual:
		res = cmp <= 0
	case pgjsonpath.GreaterOrEqual:
		res = cmp >= 0
	default:
		x.raise(pgerr.New(pgerr.InternalError, "unrecognized jsonpath operation: %d", op))
	}
	if res {
		return jpbTrue
	}
	return jpbFalse
}

// binaryArithm is executeBinaryArithmExpr: a binary operator on two singleton numeric operands, which are unwrapped
// in lax mode.
func (x *jpExec) binaryArithm(jsp *pgjsonpath.Item, jb *jv, found *jvList) jper {
	lseq, rseq := x.newList(), x.newList()
	defer lseq.release()
	defer rseq.release()
	// By the standard only the operands of a multiplicative expression are unwrapped; the others follow.
	if res := x.unwrapResult(jsp.Left, jb, true, lseq); res == jperError {
		return res
	}
	if res := x.unwrapResult(jsp.Right, jb, true, rseq); res == jperError {
		return res
	}
	if len(lseq.items) != 1 || lseq.items[0].kind != jvNumeric {
		return x.fail(pgerr.SingletonSqlJsonItemRequired, "left operand of jsonpath operator %s is not a single numeric value", opName(jsp.Type))
	}
	if len(rseq.items) != 1 || rseq.items[0].kind != jvNumeric {
		return x.fail(pgerr.SingletonSqlJsonItemRequired, "right operand of jsonpath operator %s is not a single numeric value", opName(jsp.Type))
	}
	l, r := lseq.items[0].numeric(), rseq.items[0].numeric()
	var out pgnum.Var
	var err error
	switch jsp.Type {
	case pgjsonpath.Add:
		out, err = pgnum.Add(l, r)
	case pgjsonpath.Sub:
		out, err = pgnum.Sub(l, r)
	case pgjsonpath.Mul:
		out, err = pgnum.Mul(l, r)
	case pgjsonpath.Div:
		out, err = pgnum.Div(l, r)
	default:
		out, err = pgnum.Mod(l, r)
	}
	if err != nil {
		if x.throw {
			x.raise(err)
		}
		return jperError
	}
	if jsp.Next == nil && found == nil {
		return jperOk
	}
	return x.next(jsp, x.number(out), found)
}

// unaryArithm is executeUnaryArithmExpr: a unary operator on each numeric item of its operand's sequence, which is
// unwrapped in lax mode.
func (x *jpExec) unaryArithm(jsp *pgjsonpath.Item, jb *jv, found *jvList) jper {
	seq := x.newList()
	defer seq.release()
	if res := x.unwrapResult(jsp.Left, jb, true, seq); res == jperError {
		return res
	}
	jper1 := jperNotFound
	hasNext := jsp.Next != nil
	for _, val := range seq.items {
		if val.kind == jvNumeric {
			if found == nil && !hasNext {
				return jperOk
			}
		} else {
			if found == nil && !hasNext {
				continue // the processing of what is not numeric is skipped
			}
			return x.fail(pgerr.SqlJsonNumberNotFound, "operand of unary jsonpath operator %s is not a numeric value", opName(jsp.Type))
		}
		if jsp.Type == pgjsonpath.Minus {
			val = x.number(pgnum.Neg(val.numeric()))
		}
		res := x.next(jsp, val, found)
		if res == jperError {
			return res
		}
		if res == jperOk {
			if found == nil {
				return jperOk
			}
			jper1 = jperOk
		}
	}
	return jper1
}

// numericMethod is executeNumericItemMethod: .abs(), .floor() and .ceiling().
func (x *jpExec) numericMethod(jsp *pgjsonpath.Item, jb *jv, unwrap bool, found *jvList, f func(pgnum.Var) (pgnum.Var, error)) jper {
	if unwrap && jb.kind == jvArray {
		return x.unwrapArray(jsp, jb, found, false)
	}
	if jb.kind != jvNumeric {
		return x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a numeric value", opName(jsp.Type))
	}
	n, err := f(jb.numeric())
	if err != nil {
		x.raise(err)
	}
	if jsp.Next == nil && found == nil {
		return jperOk
	}
	return x.next(jsp, x.number(n), found)
}

// invalidFor is the error of a conversion method of an argument that the type refuses.
func (x *jpExec) invalidFor(jsp *pgjsonpath.Item, arg, typ string) jper {
	return x.fail(pgerr.NonNumericSqlJsonItem, "argument \"%s\" of jsonpath item method .%s() is invalid for type %s", arg, opName(jsp.Type), typ)
}

// inputFunc runs the input function of a type on the text of a string item; ok is false for its error.
func (x *jpExec) inputFunc(oid uint32, s string) (pgtypes.Datum, bool) {
	var env *pgtypes.Env
	if x.c != nil {
		env = x.c.Env
	}
	t, err := lookupType(oid, env)
	if err != nil {
		x.raise(err)
	}
	d, err := t.In(s, -1, env)
	if err != nil {
		var pe *pgerr.Error
		if errors.As(err, &pe) && pe.Soft() {
			return nil, false
		}
		x.raise(err)
	}
	return d, true
}
