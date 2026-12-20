package pgfunc

import (
	"math"
	"regexp"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// conversion is the cases of executeItemOptUnwrapTarget for the item methods that convert a value: .double(),
// .bigint(), .boolean(), .decimal(), .number(), .integer() and .string(). It returns the converted item, or nil and
// the result that the method ends with (jperError, when errors are suppressed).
func (x *jpExec) conversion(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	switch jsp.Type {
	case pgjsonpath.Double:
		return x.toDouble(jsp, jb)
	case pgjsonpath.Bigint:
		return x.toBigint(jsp, jb)
	case pgjsonpath.Boolean:
		return x.toBoolean(jsp, jb)
	case pgjsonpath.Integer:
		return x.toInteger(jsp, jb)
	case pgjsonpath.StringMethod:
		return x.toString(jsp, jb)
	}
	return x.toNumber(jsp, jb)
}

const nanInfMsg = "NaN or Infinity is not allowed for jsonpath item method .%s()"

// float8in is float8in_internal on a text: ok is false for the error that it reports softly.
func (x *jpExec) float8in(s string) (float64, bool) {
	d, ok := x.inputFunc(pgoid.FLOAT8OID, s)
	if !ok {
		return 0, false
	}
	if _, nan := d.(string); nan { // float8 stores NaN as the string "NaN"
		return math.NaN(), true
	}
	return d.(float64), true
}

// floatNumeric is float8_numeric: the value with 15 significant digits (DBL_DIG).
func floatNumeric(f float64) (pgnum.Var, error) {
	return pgnum.Parse(strconv.FormatFloat(f, 'g', 15, 64))
}

func (x *jpExec) toDouble(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	switch jb.kind {
	case jvNumeric:
		tmp := jb.numeric().String()
		f, ok := x.float8in(tmp)
		if !ok {
			return nil, x.invalidFor(jsp, tmp, "double precision")
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, x.fail(pgerr.NonNumericSqlJsonItem, nanInfMsg, opName(jsp.Type))
		}
		return jb, jperOk
	case jvString:
		f, ok := x.float8in(jb.str)
		if !ok {
			return nil, x.invalidFor(jsp, jb.str, "double precision")
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, x.fail(pgerr.NonNumericSqlJsonItem, nanInfMsg, opName(jsp.Type))
		}
		n, err := floatNumeric(f)
		if err != nil {
			x.raise(err)
		}
		return x.number(n), jperOk
	}
	return nil, x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a string or numeric value", opName(jsp.Type))
}

func (x *jpExec) toBigint(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	switch jb.kind {
	case jvNumeric:
		n, ok := jb.numeric().Int64()
		if !ok {
			return nil, x.invalidFor(jsp, jb.numeric().String(), "bigint")
		}
		return x.number(pgnum.FromInt64(n)), jperOk
	case jvString:
		d, ok := x.inputFunc(pgoid.INT8OID, jb.str)
		if !ok {
			return nil, x.invalidFor(jsp, jb.str, "bigint")
		}
		return x.number(pgnum.FromInt64(d.(int64))), jperOk
	}
	return nil, x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a string or numeric value", opName(jsp.Type))
}

func (x *jpExec) toInteger(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	switch jb.kind {
	case jvNumeric:
		n, ok := jb.numeric().Int64()
		if !ok || n < math.MinInt32 || n > math.MaxInt32 {
			return nil, x.invalidFor(jsp, jb.numeric().String(), "integer")
		}
		return x.number(pgnum.FromInt64(n)), jperOk
	case jvString:
		d, ok := x.inputFunc(pgoid.INT4OID, jb.str)
		if !ok {
			return nil, x.invalidFor(jsp, jb.str, "integer")
		}
		return x.number(pgnum.FromInt64(d.(int64))), jperOk
	}
	return nil, x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a string or numeric value", opName(jsp.Type))
}

func (x *jpExec) toBoolean(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	var b bool
	switch jb.kind {
	case jvBool:
		return jb, jperOk
	case jvNumeric:
		tmp := jb.numeric().String()
		d, ok := x.inputFunc(pgoid.INT4OID, tmp)
		if !ok {
			return nil, x.invalidFor(jsp, tmp, "boolean")
		}
		b = d.(int64) != 0
	case jvString:
		var ok bool
		if b, ok = pgtypes.ParseBool(jb.str); !ok {
			return nil, x.invalidFor(jsp, jb.str, "boolean")
		}
	default:
		return nil, x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a boolean, string, or numeric value", opName(jsp.Type))
	}
	if b {
		return jvTrueItem, jperOk
	}
	return jvFalseItem, jperOk
}

// toNumber is .decimal() and .number().
func (x *jpExec) toNumber(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	var num pgnum.Var
	numstr := ""
	switch jb.kind {
	case jvNumeric:
		num = jb.numeric()
		if num.IsSpecial() {
			return nil, x.fail(pgerr.NonNumericSqlJsonItem, nanInfMsg, opName(jsp.Type))
		}
		if jsp.Type == pgjsonpath.Decimal {
			numstr = num.String()
		}
	case jvString:
		// The string is read as a number.
		numstr = jb.str
		n, err := pgnum.Parse(numstr)
		if err != nil {
			if !softNumericErr(err) {
				x.raise(err)
			}
			return nil, x.invalidFor(jsp, numstr, "numeric")
		}
		num = n
		if num.IsSpecial() {
			return nil, x.fail(pgerr.NonNumericSqlJsonItem, nanInfMsg, opName(jsp.Type))
		}
	default:
		return nil, x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a string or numeric value", opName(jsp.Type))
	}
	// The arguments of .decimal() are the precision and the optional scale, which make a typmod that the number is
	// rounded to.
	if jsp.Type == pgjsonpath.Decimal && jsp.Left != nil {
		precision, ok := numericInt4(jsp.Left.Num)
		if !ok {
			return nil, x.fail(pgerr.NonNumericSqlJsonItem, "precision of jsonpath item method .%s() is out of range for type integer", opName(jsp.Type))
		}
		scale := int64(0)
		if jsp.Right != nil {
			if scale, ok = numericInt4(jsp.Right.Num); !ok {
				return nil, x.fail(pgerr.NonNumericSqlJsonItem, "scale of jsonpath item method .%s() is out of range for type integer", opName(jsp.Type))
			}
		}
		typmod, err := pgnum.MakeTypmod(int(precision), int(scale))
		if err != nil {
			if x.throw {
				x.raise(err)
			}
			return nil, jperError
		}
		n, err := pgnum.ParseTypmod(numstr, typmod)
		if err != nil {
			if !softNumericErr(err) {
				x.raise(err)
			}
			return nil, x.invalidFor(jsp, numstr, "numeric")
		}
		num = n
	}
	return x.number(num), jperOk
}

// softNumericErr is whether numeric_in gives the error to an error context instead of raising it.
func softNumericErr(err error) bool {
	pe, ok := err.(*pgerr.Error)
	return ok && pe.Soft()
}

// numericInt4 is numeric_int4_opt_error.
func numericInt4(n pgnum.Var) (int64, bool) {
	v, ok := n.Int64()
	return v, ok && v >= math.MinInt32 && v <= math.MaxInt32
}

// toString is .string().
func (x *jpExec) toString(jsp *pgjsonpath.Item, jb *jv) (*jv, jper) {
	switch jb.kind {
	case jvString:
		return jb, jperOk
	case jvNumeric:
		return x.text(jb.numeric().String()), jperOk
	case jvDatetime:
		return x.text(jb.str), jperOk
	case jvBool:
		if jb.b {
			return jvText("true"), jperOk
		}
		return jvText("false"), jperOk
	}
	return nil, x.fail(pgerr.NonNumericSqlJsonItem, "jsonpath item method .%s() can only be applied to a boolean, string, numeric, or datetime value", opName(jsp.Type))
}

// keyValueMethod is executeKeyValueMethod: the object {"key", "value", "id"} for each member of an object. The id
// is the number of the base object times 10^10 plus the offset of the object in the binary form of that base object,
// which pgjsonb.Layout works out.
func (x *jpExec) keyValueMethod(jsp *pgjsonpath.Item, jb *jv, found *jvList) jper {
	if jb.kind != jvObject {
		return x.fail(pgerr.SqlJsonObjectNotFound, "jsonpath item method .%s() can only be applied to an object", opName(jsp.Type))
	}
	if len(jb.c.Pairs) == 0 {
		return jperNotFound // no key-value pairs
	}
	hasNext := jsp.Next != nil
	res := jperNotFound
	var id int64
	for i, p := range jb.c.Pairs {
		res = jperOk
		if !hasNext && found == nil {
			break
		}
		if i == 0 {
			id = x.objectID(jb.c)
		}
		// The members of the object, in the order of the keys: "id", "key", "value".
		obj := &pgjsonb.Value{Kind: pgjsonb.KindObject, Pairs: []pgjsonb.Pair{
			{Key: "id", Val: &pgjsonb.Value{Kind: pgjsonb.KindNumber, Num: pgnum.FromInt64(id).String()}},
			{Key: "key", Val: &pgjsonb.Value{Kind: pgjsonb.KindString, Str: p.Key}},
			{Key: "value", Val: p.Val},
		}}
		item := &jv{kind: jvObject, c: obj}
		oldC, oldID := x.setBase(item, x.lastGeneratedObjectID)
		x.lastGeneratedObjectID++
		res = x.next(jsp, item, found)
		x.base.c, x.base.id = oldC, oldID
		x.dropLayout(obj)
		if res == jperError {
			return res
		}
		if res == jperOk && found == nil {
			break
		}
	}
	return res
}

// objectID is the id that .keyvalue() gives to the pairs of the object c: its offset in the base object plus the number
// of the base object times 10^10. The offsets of the base object are made on the first need, after they are reserved
// (12 bytes for each object) from the memory limit.
func (x *jpExec) objectID(c *pgjsonb.Value) int64 {
	off := 0
	if c != x.base.c {
		l := x.layouts[x.base.c]
		if l == nil && x.base.c != nil {
			x.reserve(pgjsonb.LayoutBytes(x.base.c))
			l = pgjsonb.NewLayout(x.base.c)
			if x.layouts == nil {
				x.layouts = map[*pgjsonb.Value]*pgjsonb.Layout{}
			}
			x.layouts[x.base.c] = l
		}
		ok := false
		if l != nil {
			off, ok = l.Offset(c)
		}
		if !ok {
			// PostgreSQL subtracts the addresses of unrelated containers; the executor never reaches one.
			x.raise(pgerr.New(pgerr.InternalError, "pgfunc: the object of .keyvalue() is not in its base object"))
		}
	}
	return int64(off) + int64(x.base.id)*10000000000
}

// dropLayout gives back the offsets of an object that .keyvalue() made, once the path is done with it as the base object.
func (x *jpExec) dropLayout(c *pgjsonb.Value) {
	if l, ok := x.layouts[c]; ok {
		delete(x.layouts, c)
		if x.c != nil && x.c.Mem != nil {
			x.c.Mem.Release(l.Bytes())
			x.held -= l.Bytes()
		}
	}
}

// regex is the compiled expression of a like_regex item.
func (x *jpExec) regex(jsp *pgjsonpath.Item) *regexp.Regexp {
	re, unsupported := compiledRegex(jsp.Str, jsp.Flags)
	if unsupported != "" {
		x.raise(pgerr.Unsupported("like_regex with %s", unsupported))
	}
	return re
}
