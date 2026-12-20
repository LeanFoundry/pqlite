package rewrite

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// nativeKind says how SQLite evaluates a native function (plan WP2.5, section 7 D1).
type nativeKind uint8

const (
	nativeCmp         nativeKind = iota // a comparison of two stored values
	nativeCmpRTrim                      // the same, both sides COLLATE RTRIM: bpchar
	nativeCmpKey                        // the same, both sides through the sort key pgi(-20, x): numeric
	nativeCmpIvKey                      // the same, both sides through the sort key pgi(-21, x): interval
	nativeCmpArrKey                     // the same, both sides through the sort key pgi(-22, x): array
	nativeCmpOidKey                     // the same, both sides through the sort key pgi(-23, x): oidvector
	nativeCmpJsonbKey                   // the same, both sides through the sort key pgi(-24, x): jsonb
	nativeCmpRecKey                     // the same, both sides through the sort key pgi(-62, x): record
	nativeCat                           // text concatenation, ||
	nativeInt4                          // int4 arithmetic, pgi(-1, a op b): the range check of int4
	nativeInt2                          // int2 arithmetic, pgi(-2, a op b)
)

// nativeOp is a function that SQLite evaluates itself: Op is its operator in SQLite.
type nativeOp struct {
	Proc uint32
	Op   string
	Kind nativeKind
}

// natives holds the allowlist, sorted by Proc: the six comparisons of bool, int2, int4, int8, oid,
// float4, float8, text, name, "char", bytea, bpchar, numeric and interval (over their sort keys), the arrays, oidvector and jsonb (over theirs), date, time, timetz, timestamp, timestamptz, uuid and enum types, and records (over their keys); the six of int2, int4 and int8 with each
// other, of float4 with float8 and back, and of name with text and back; textcat; and the int2 and
// int4 operators +, - and *. A comparison of two stored values in SQLite gives PostgreSQL's answer
// for these types (plan, section 6); a float NaN is the string "NaN", which sorts above every number.
var natives = []nativeOp{
	{pgoid.F_BOOLLT, "<", nativeCmp},
	{pgoid.F_BOOLGT, ">", nativeCmp},
	{pgoid.F_BOOLEQ, "=", nativeCmp},
	{pgoid.F_CHAREQ, "=", nativeCmp},
	{pgoid.F_NAMEEQ, "=", nativeCmp},
	{pgoid.F_INT2EQ, "=", nativeCmp},
	{pgoid.F_INT2LT, "<", nativeCmp},
	{pgoid.F_INT4EQ, "=", nativeCmp},
	{pgoid.F_INT4LT, "<", nativeCmp},
	{pgoid.F_TEXTEQ, "=", nativeCmp},
	{pgoid.F_CHARNE, "<>", nativeCmp},
	{pgoid.F_CHARLE, "<=", nativeCmp},
	{pgoid.F_CHARGT, ">", nativeCmp},
	{pgoid.F_CHARGE, ">=", nativeCmp},
	{pgoid.F_BOOLNE, "<>", nativeCmp},
	{pgoid.F_INT4MUL, "*", nativeInt4},
	{pgoid.F_INT4NE, "<>", nativeCmp},
	{pgoid.F_INT2NE, "<>", nativeCmp},
	{pgoid.F_INT2GT, ">", nativeCmp},
	{pgoid.F_INT4GT, ">", nativeCmp},
	{pgoid.F_INT2LE, "<=", nativeCmp},
	{pgoid.F_INT4LE, "<=", nativeCmp},
	{pgoid.F_INT4GE, ">=", nativeCmp},
	{pgoid.F_INT2GE, ">=", nativeCmp},
	{pgoid.F_INT2MUL, "*", nativeInt2},
	{pgoid.F_TEXTNE, "<>", nativeCmp},
	{pgoid.F_INT24EQ, "=", nativeCmp},
	{pgoid.F_INT42EQ, "=", nativeCmp},
	{pgoid.F_INT24LT, "<", nativeCmp},
	{pgoid.F_INT42LT, "<", nativeCmp},
	{pgoid.F_INT24GT, ">", nativeCmp},
	{pgoid.F_INT42GT, ">", nativeCmp},
	{pgoid.F_INT24NE, "<>", nativeCmp},
	{pgoid.F_INT42NE, "<>", nativeCmp},
	{pgoid.F_INT24LE, "<=", nativeCmp},
	{pgoid.F_INT42LE, "<=", nativeCmp},
	{pgoid.F_INT24GE, ">=", nativeCmp},
	{pgoid.F_INT42GE, ">=", nativeCmp},
	{pgoid.F_INT2PL, "+", nativeInt2},
	{pgoid.F_INT4PL, "+", nativeInt4},
	{pgoid.F_INT2MI, "-", nativeInt2},
	{pgoid.F_INT4MI, "-", nativeInt4},
	{pgoid.F_OIDEQ, "=", nativeCmp},
	{pgoid.F_OIDNE, "<>", nativeCmp},
	{pgoid.F_NAMEEQTEXT, "=", nativeCmp},
	{pgoid.F_NAMELTTEXT, "<", nativeCmp},
	{pgoid.F_NAMELETEXT, "<=", nativeCmp},
	{pgoid.F_NAMEGETEXT, ">=", nativeCmp},
	{pgoid.F_NAMEGTTEXT, ">", nativeCmp},
	{pgoid.F_NAMENETEXT, "<>", nativeCmp},
	{pgoid.F_TEXTEQNAME, "=", nativeCmp},
	{pgoid.F_TEXTLTNAME, "<", nativeCmp},
	{pgoid.F_TEXTLENAME, "<=", nativeCmp},
	{pgoid.F_TEXTGENAME, ">=", nativeCmp},
	{pgoid.F_TEXTGTNAME, ">", nativeCmp},
	{pgoid.F_TEXTNENAME, "<>", nativeCmp},
	{pgoid.F_FLOAT4EQ, "=", nativeCmp},
	{pgoid.F_FLOAT4NE, "<>", nativeCmp},
	{pgoid.F_FLOAT4LT, "<", nativeCmp},
	{pgoid.F_FLOAT4LE, "<=", nativeCmp},
	{pgoid.F_FLOAT4GT, ">", nativeCmp},
	{pgoid.F_FLOAT4GE, ">=", nativeCmp},
	{pgoid.F_FLOAT8EQ, "=", nativeCmp},
	{pgoid.F_FLOAT8NE, "<>", nativeCmp},
	{pgoid.F_FLOAT8LT, "<", nativeCmp},
	{pgoid.F_FLOAT8LE, "<=", nativeCmp},
	{pgoid.F_FLOAT8GT, ">", nativeCmp},
	{pgoid.F_FLOAT8GE, ">=", nativeCmp},
	{pgoid.F_FLOAT48EQ, "=", nativeCmp},
	{pgoid.F_FLOAT48NE, "<>", nativeCmp},
	{pgoid.F_FLOAT48LT, "<", nativeCmp},
	{pgoid.F_FLOAT48LE, "<=", nativeCmp},
	{pgoid.F_FLOAT48GT, ">", nativeCmp},
	{pgoid.F_FLOAT48GE, ">=", nativeCmp},
	{pgoid.F_FLOAT84EQ, "=", nativeCmp},
	{pgoid.F_FLOAT84NE, "<>", nativeCmp},
	{pgoid.F_FLOAT84LT, "<", nativeCmp},
	{pgoid.F_FLOAT84LE, "<=", nativeCmp},
	{pgoid.F_FLOAT84GT, ">", nativeCmp},
	{pgoid.F_FLOAT84GE, ">=", nativeCmp},
	{pgoid.F_ARRAY_NE, "<>", nativeCmpArrKey},
	{pgoid.F_ARRAY_LT, "<", nativeCmpArrKey},
	{pgoid.F_ARRAY_GT, ">", nativeCmpArrKey},
	{pgoid.F_ARRAY_LE, "<=", nativeCmpArrKey},
	{pgoid.F_ARRAY_GE, ">=", nativeCmpArrKey},
	{pgoid.F_INT8EQ, "=", nativeCmp},
	{pgoid.F_INT8NE, "<>", nativeCmp},
	{pgoid.F_INT8LT, "<", nativeCmp},
	{pgoid.F_INT8GT, ">", nativeCmp},
	{pgoid.F_INT8LE, "<=", nativeCmp},
	{pgoid.F_INT8GE, ">=", nativeCmp},
	{pgoid.F_INT84EQ, "=", nativeCmp},
	{pgoid.F_INT84NE, "<>", nativeCmp},
	{pgoid.F_INT84LT, "<", nativeCmp},
	{pgoid.F_INT84GT, ">", nativeCmp},
	{pgoid.F_INT84LE, "<=", nativeCmp},
	{pgoid.F_INT84GE, ">=", nativeCmp},
	{pgoid.F_OIDVECTORNE, "<>", nativeCmpOidKey},
	{pgoid.F_NAMELT, "<", nativeCmp},
	{pgoid.F_NAMELE, "<=", nativeCmp},
	{pgoid.F_NAMEGT, ">", nativeCmp},
	{pgoid.F_NAMEGE, ">=", nativeCmp},
	{pgoid.F_NAMENE, "<>", nativeCmp},
	{pgoid.F_OIDVECTORLT, "<", nativeCmpOidKey},
	{pgoid.F_OIDVECTORLE, "<=", nativeCmpOidKey},
	{pgoid.F_OIDVECTOREQ, "=", nativeCmpOidKey},
	{pgoid.F_OIDVECTORGE, ">=", nativeCmpOidKey},
	{pgoid.F_OIDVECTORGT, ">", nativeCmpOidKey},
	{pgoid.F_OIDLT, "<", nativeCmp},
	{pgoid.F_OIDLE, "<=", nativeCmp},
	{pgoid.F_TEXT_LT, "<", nativeCmp},
	{pgoid.F_TEXT_LE, "<=", nativeCmp},
	{pgoid.F_TEXT_GT, ">", nativeCmp},
	{pgoid.F_TEXT_GE, ">=", nativeCmp},
	{pgoid.F_ARRAY_EQ, "=", nativeCmpArrKey},
	{pgoid.F_INT48EQ, "=", nativeCmp},
	{pgoid.F_INT48NE, "<>", nativeCmp},
	{pgoid.F_INT48LT, "<", nativeCmp},
	{pgoid.F_INT48GT, ">", nativeCmp},
	{pgoid.F_INT48LE, "<=", nativeCmp},
	{pgoid.F_INT48GE, ">=", nativeCmp},
	{pgoid.F_BPCHAREQ, "=", nativeCmpRTrim},
	{pgoid.F_BPCHARLT, "<", nativeCmpRTrim},
	{pgoid.F_BPCHARLE, "<=", nativeCmpRTrim},
	{pgoid.F_BPCHARGT, ">", nativeCmpRTrim},
	{pgoid.F_BPCHARGE, ">=", nativeCmpRTrim},
	{pgoid.F_BPCHARNE, "<>", nativeCmpRTrim},
	{pgoid.F_DATE_EQ, "=", nativeCmp},
	{pgoid.F_DATE_LT, "<", nativeCmp},
	{pgoid.F_DATE_LE, "<=", nativeCmp},
	{pgoid.F_DATE_GT, ">", nativeCmp},
	{pgoid.F_DATE_GE, ">=", nativeCmp},
	{pgoid.F_DATE_NE, "<>", nativeCmp},
	{pgoid.F_TIME_LT, "<", nativeCmp},
	{pgoid.F_TIME_LE, "<=", nativeCmp},
	{pgoid.F_TIME_GT, ">", nativeCmp},
	{pgoid.F_TIME_GE, ">=", nativeCmp},
	{pgoid.F_TIME_NE, "<>", nativeCmp},
	{pgoid.F_TIME_EQ, "=", nativeCmp},
	{pgoid.F_TIMESTAMPTZ_EQ, "=", nativeCmp},
	{pgoid.F_TIMESTAMPTZ_NE, "<>", nativeCmp},
	{pgoid.F_TIMESTAMPTZ_LT, "<", nativeCmp},
	{pgoid.F_TIMESTAMPTZ_LE, "<=", nativeCmp},
	{pgoid.F_TIMESTAMPTZ_GE, ">=", nativeCmp},
	{pgoid.F_TIMESTAMPTZ_GT, ">", nativeCmp},
	{pgoid.F_INTERVAL_EQ, "=", nativeCmpIvKey},
	{pgoid.F_INTERVAL_NE, "<>", nativeCmpIvKey},
	{pgoid.F_INTERVAL_LT, "<", nativeCmpIvKey},
	{pgoid.F_INTERVAL_LE, "<=", nativeCmpIvKey},
	{pgoid.F_INTERVAL_GE, ">=", nativeCmpIvKey},
	{pgoid.F_INTERVAL_GT, ">", nativeCmpIvKey},
	{pgoid.F_CHARLT, "<", nativeCmp},
	{pgoid.F_TEXTCAT, "||", nativeCat},
	{pgoid.F_TIMETZ_EQ, "=", nativeCmp},
	{pgoid.F_TIMETZ_NE, "<>", nativeCmp},
	{pgoid.F_TIMETZ_LT, "<", nativeCmp},
	{pgoid.F_TIMETZ_LE, "<=", nativeCmp},
	{pgoid.F_TIMETZ_GE, ">=", nativeCmp},
	{pgoid.F_TIMETZ_GT, ">", nativeCmp},
	{pgoid.F_OIDGT, ">", nativeCmp},
	{pgoid.F_OIDGE, ">=", nativeCmp},
	{pgoid.F_BOOLLE, "<=", nativeCmp},
	{pgoid.F_BOOLGE, ">=", nativeCmp},
	{pgoid.F_NUMERIC_EQ, "=", nativeCmpKey},
	{pgoid.F_NUMERIC_NE, "<>", nativeCmpKey},
	{pgoid.F_NUMERIC_GT, ">", nativeCmpKey},
	{pgoid.F_NUMERIC_GE, ">=", nativeCmpKey},
	{pgoid.F_NUMERIC_LT, "<", nativeCmpKey},
	{pgoid.F_NUMERIC_LE, "<=", nativeCmpKey},
	{pgoid.F_INT28EQ, "=", nativeCmp},
	{pgoid.F_INT28NE, "<>", nativeCmp},
	{pgoid.F_INT28LT, "<", nativeCmp},
	{pgoid.F_INT28GT, ">", nativeCmp},
	{pgoid.F_INT28LE, "<=", nativeCmp},
	{pgoid.F_INT28GE, ">=", nativeCmp},
	{pgoid.F_INT82EQ, "=", nativeCmp},
	{pgoid.F_INT82NE, "<>", nativeCmp},
	{pgoid.F_INT82LT, "<", nativeCmp},
	{pgoid.F_INT82GT, ">", nativeCmp},
	{pgoid.F_INT82LE, "<=", nativeCmp},
	{pgoid.F_INT82GE, ">=", nativeCmp},
	{pgoid.F_BYTEAEQ, "=", nativeCmp},
	{pgoid.F_BYTEALT, "<", nativeCmp},
	{pgoid.F_BYTEALE, "<=", nativeCmp},
	{pgoid.F_BYTEAGT, ">", nativeCmp},
	{pgoid.F_BYTEAGE, ">=", nativeCmp},
	{pgoid.F_BYTEANE, "<>", nativeCmp},
	{pgoid.F_TIMESTAMP_EQ, "=", nativeCmp},
	{pgoid.F_TIMESTAMP_NE, "<>", nativeCmp},
	{pgoid.F_TIMESTAMP_LT, "<", nativeCmp},
	{pgoid.F_TIMESTAMP_LE, "<=", nativeCmp},
	{pgoid.F_TIMESTAMP_GE, ">=", nativeCmp},
	{pgoid.F_TIMESTAMP_GT, ">", nativeCmp},
	{pgoid.F_UUID_LT, "<", nativeCmp},
	{pgoid.F_UUID_LE, "<=", nativeCmp},
	{pgoid.F_UUID_EQ, "=", nativeCmp},
	{pgoid.F_UUID_GE, ">=", nativeCmp},
	{pgoid.F_UUID_GT, ">", nativeCmp},
	{pgoid.F_UUID_NE, "<>", nativeCmp},
	{pgoid.F_RECORD_EQ, "=", nativeCmpRecKey},
	{pgoid.F_RECORD_NE, "<>", nativeCmpRecKey},
	{pgoid.F_RECORD_LT, "<", nativeCmpRecKey},
	{pgoid.F_RECORD_GT, ">", nativeCmpRecKey},
	{pgoid.F_RECORD_LE, "<=", nativeCmpRecKey},
	{pgoid.F_RECORD_GE, ">=", nativeCmpRecKey},
	{pgoid.F_ENUM_EQ, "=", nativeCmp},
	{pgoid.F_ENUM_NE, "<>", nativeCmp},
	{pgoid.F_ENUM_LT, "<", nativeCmp},
	{pgoid.F_ENUM_GT, ">", nativeCmp},
	{pgoid.F_ENUM_LE, "<=", nativeCmp},
	{pgoid.F_ENUM_GE, ">=", nativeCmp},
	{pgoid.F_JSONB_NE, "<>", nativeCmpJsonbKey},
	{pgoid.F_JSONB_LT, "<", nativeCmpJsonbKey},
	{pgoid.F_JSONB_GT, ">", nativeCmpJsonbKey},
	{pgoid.F_JSONB_LE, "<=", nativeCmpJsonbKey},
	{pgoid.F_JSONB_GE, ">=", nativeCmpJsonbKey},
	{pgoid.F_JSONB_EQ, "=", nativeCmpJsonbKey},
}

// native returns the allowlist entry of the function with the given pg_proc OID.
func native(proc uint32) (nativeOp, bool) {
	i, found := slices.BinarySearchFunc(natives, proc, func(n nativeOp, p uint32) int {
		switch {
		case n.Proc < p:
			return -1
		case n.Proc > p:
			return 1
		}
		return 0
	})
	if !found {
		return nativeOp{}, false
	}
	return natives[i], true
}

// operand is x as the comparison n reads it: bpchar ignores trailing blanks, and numeric, interval
// and arrays compare by their sort keys.
func (n nativeOp) operand(x string) string {
	switch n.Kind {
	case nativeCmpRTrim:
		return x + " COLLATE RTRIM"
	case nativeCmpKey:
		k, _ := KeySQL(pgoid.NUMERICOID, x)
		return k
	case nativeCmpIvKey:
		k, _ := KeySQL(pgoid.INTERVALOID, x)
		return k
	case nativeCmpArrKey:
		if n.Op == "=" || n.Op == "<>" {
			return call('i', pgfunc.HelperArrayKey, x, "1") // the message of array_eq for an element type with no equality
		}
		return call('i', pgfunc.HelperArrayKey, x)
	case nativeCmpOidKey:
		return call('i', pgfunc.HelperOidvectorKey, x)
	case nativeCmpJsonbKey:
		return call('i', pgfunc.HelperJsonbKey, x)
	case nativeCmpRecKey:
		if n.Op == "=" || n.Op == "<>" {
			return call('i', pgfunc.HelperRecordKey, x, "1") // the message of record_eq for a field type with no equality
		}
		return call('i', pgfunc.HelperRecordKey, x)
	}
	return x
}

// isKey says that n compares the sort keys of its operands.
func (n nativeOp) isKey() bool {
	return n.Kind == nativeCmpKey || n.Kind == nativeCmpIvKey || n.Kind == nativeCmpArrKey || n.Kind == nativeCmpOidKey || n.Kind == nativeCmpJsonbKey || n.Kind == nativeCmpRecKey
}

// keySQL is KeySQL that also knows the arrays of enum types, which only the catalog tells from other types.
func (e *emitter) keySQL(typ uint32, x string) (string, bool, error) {
	t, ok, err := e.r.Cat.ValueCodec(e.ctx, typ)
	if err != nil {
		return "", false, err
	}
	if ok {
		typ = pgtypes.BaseOID(t)
	}
	if k, ok := KeySQL(typ, x); ok {
		return k, true, nil
	}
	if !ok || !pgtypes.IsArrayType(t) {
		return "", false, err
	}
	return call('i', pgfunc.HelperArrayKey, x), true, nil
}

// KeySQL is the SQLite text that gives the sort key of the value x of type typ: SQLite compares
// these bytes as PostgreSQL compares the values. ok is false for a type that has no key helper.
func KeySQL(typ uint32, x string) (string, bool) {
	switch typ {
	case pgoid.NUMERICOID:
		return call('i', pgfunc.HelperNumericKey, x), true
	case pgoid.INTERVALOID:
		return call('i', pgfunc.HelperIntervalKey, x), true
	}
	switch {
	case pgtypes.IsArray(typ), typ == pgoid.INT2VECTOROID:
		return call('i', pgfunc.HelperArrayKey, x), true
	case typ == pgoid.OIDVECTOROID:
		return call('i', pgfunc.HelperOidvectorKey, x), true
	case typ == pgoid.JSONBOID:
		return call('i', pgfunc.HelperJsonbKey, x), true
	}
	return "", false
}

// sql is the SQLite text of n on the emitted operands l and r.
func (n nativeOp) sql(l, r string) string {
	switch n.Kind {
	case nativeCmpRTrim, nativeCmpKey, nativeCmpIvKey, nativeCmpArrKey, nativeCmpOidKey, nativeCmpJsonbKey, nativeCmpRecKey:
		l, r = n.operand(l), n.operand(r)
	case nativeInt4:
		return call('i', pgfunc.HelperInt4Range, l+" "+n.Op+" "+r)
	case nativeInt2:
		return call('i', pgfunc.HelperInt2Range, l+" "+n.Op+" "+r)
	}
	return "(" + l + " " + n.Op + " " + r + ")"
}

// NativeEntry is one entry of the native allowlist, for the equivalence test of package exec.
type NativeEntry struct {
	Proc uint32
	// SQL is the text that the emitter writes for the function on the operands l and r.
	SQL func(l, r string) string
}

// NativeEntries returns every entry of the native allowlist, sorted by Proc.
func NativeEntries() []NativeEntry {
	out := make([]NativeEntry, len(natives))
	for i, n := range natives {
		out[i] = NativeEntry{n.Proc, n.sql}
	}
	return out
}

// isComparison says that n compares two stored values.
func (n nativeOp) isComparison() bool {
	return n.Kind == nativeCmp || n.Kind == nativeCmpRTrim || n.isKey()
}

// collatedComparison says that the function is a comparison of text or bpchar values, which PostgreSQL does with the
// collation of the operands: texteq, textne, text_lt, text_le, text_gt, text_ge and the same of bpchar.
func collatedComparison(proc uint32) bool {
	switch proc {
	case pgoid.F_TEXTEQ, pgoid.F_TEXTNE, pgoid.F_TEXT_LT, pgoid.F_TEXT_LE, pgoid.F_TEXT_GT, pgoid.F_TEXT_GE,
		pgoid.F_BPCHAREQ, pgoid.F_BPCHARNE, pgoid.F_BPCHARLT, pgoid.F_BPCHARLE, pgoid.F_BPCHARGT, pgoid.F_BPCHARGE:
		return true
	}
	return false
}

// IsNativeComparison says that SQLite compares the two operands of op itself, as stored values, with
// a collation or, for numeric and interval, as sort keys (helpers -20 and -21, which are specific to those
// types), so that the answer depends on how the types of the operands compare and not on what they are.
func IsNativeComparison(op *analyze.OpExpr) bool {
	n, ok := native(op.OpFuncID)
	return ok && n.isComparison()
}
