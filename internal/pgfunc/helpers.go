package pgfunc

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The ids of the helper functions that the rewriter emits as pgi(id, ...) and pgv(id, ...) calls
// (plan WP2.5, section 5). A helper is not a pg_proc function.
const (
	HelperInt4Range = -1 // int4 range check: the value, or 22003 "integer out of range"
	HelperInt2Range = -2 // int2 range check: the value, or 22003 "smallint out of range"

	HelperTypeOf        = -3  // pg_typeof: the type OID (first argument); the value is only evaluated
	HelperIOCast        = -10 // I/O cast: source OID, target OID, value
	HelperNumericKey    = -20 // sort key of a numeric: a BLOB that SQLite compares bytewise; NULL for NULL
	HelperIntervalKey   = -21 // sort key of an interval: a BLOB that SQLite compares bytewise; NULL for NULL
	HelperArrayKey      = -22 // sort key of an array: a BLOB that SQLite compares bytewise; NULL for NULL (array_funcs.go)
	HelperOidvectorKey  = -23 // sort key of an oidvector: a BLOB that SQLite compares bytewise; NULL for NULL (array_funcs.go)
	HelperJsonbKey      = -24 // sort key of a jsonb: a BLOB that SQLite compares bytewise; NULL for NULL (jsonb.go)
	HelperSQLValue      = -11 // SQLValueFunction: the operation, numbered as analyze.SVFOp
	HelperArray         = -50 // ARRAY[...]: element type OID, elements (array.go)
	HelperArrayMD       = -51 // ARRAY[array, ...]: element type OID, sub-arrays (array.go)
	HelperArrayCoerce   = -52 // ArrayCoerceExpr: target element type OID, array, conversion steps of the elements (array.go)
	HelperArrayElem     = -53 // array[i][j]...: the array and the subscripts; NULL for a NULL, a wrong count or an out-of-range one (array.go)
	HelperArraySlice    = -54 // array[l:u][...]: which bounds are omitted, the array, then a lower and an upper bound per dimension (array.go)
	HelperSubscripts    = -55 // generate_subscripts: the array, the dimension and the reverse flag; the range "lo,hi,reverse", or NULL for no rows (array.go)
	HelperDomainFail    = -58 // a domain constraint that a value violates: 0 for NOT NULL or 1 for a CHECK, the domain OID, the constraint name; always an error (domain.go)
	HelperJsonbRows     = -56 // jsonb_each, jsonb_array_elements and the like: the function OID, the column and the jsonb; a text array of the column, or NULL for no rows (jsonb_srf.go)
	HelperSeries        = -57 // generate_series: the function OID and its arguments; the descriptor that NewSeries reads, or NULL for a NULL argument, which is no rows (series.go)
	HelperScalarArrayOp = -40 // scalar-array operator: operator function OID, useOr, left side, array, and 1 for a text comparison with no collation (noCollation)
	HelperGreatest      = -41 // GREATEST: type OID, values
	HelperLeast         = -42 // LEAST: type OID, values
	HelperConcat        = -43 // concat over text values
	HelperNumNulls      = -48 // num_nulls (1) or num_nonnulls (0) of a VARIADIC array: which, the array; NULL for a NULL array (nulls.go)
	HelperUpsertCheck   = -44 // ON CONFLICT DO UPDATE: takes the rowid of the existing row; gives 0, or 21000 if the statement has changed it
	HelperUpsertMark    = -45 // ON CONFLICT DO UPDATE: takes the rowid of the existing row and values to keep; records them, and gives 1
	HelperLimit         = -46 // LIMIT and OFFSET that are not constants: what to give (LimitCount, ...), the offset and the count; validates both (limit.go)
	HelperUpsertProbe   = -49 // ON CONFLICT DO UPDATE with triggers: takes the rowid of the existing row, checks it as -44 does, keeps it as UpsertState.Probe and gives 0, so that the clause updates nothing
	HelperWindowArg     = -47 // ntile and nth_value: what to check (WindowNtile, WindowNthValue) and the argument; the argument, or 22014 and 22016 for one below 1 (window.go)
	HelperRow           = -60 // whole-row reference and ROW(...): the record header (pgtypes.RecordHeader), then one value for each field (record.go)
	HelperField         = -61 // (record).field: the record and the 0-based position of the field; NULL for a NULL record (record.go)
	HelperRecordKey     = -62 // sort key of a record: a BLOB that SQLite compares bytewise, and optionally 1 for a test of equality; NULL for NULL (record.go)
	HelperRowNull       = -63 // ROW(...) IS [NOT] NULL: the record and the mode, 0 for IS NULL and 1 for IS NOT NULL (record.go)
	HelperNoRecord      = -64 // the value for a column of a composite type: NULL for NULL, 0A000 for any other value, which a table cannot store yet (record.go)
	HelperNoCollation   = -65 // a text comparison whose operands have conflicting collations: the two operands, and 1 for the hash of a sub-select; NULL if one is NULL (the second, for a hash), else 42P22 (misc.go)
	HelperJsonCtor      = -67 // SQL/JSON constructor: the kind, absent on null, unique keys, is jsonb, then the type OID of each argument before its value (sqljson.go)
	HelperJsonIs        = -68 // IS JSON: the item type, unique keys, the type OID and the value; true or false (sqljson.go)
	HelperJsonExpr      = -69 // JSON_EXISTS, JSON_QUERY and JSON_VALUE: the operation, wrapper, omit quotes, coercion, RETURNING type and typmod, column name, document, path, the ON ERROR and ON EMPTY behaviors (type, flags, value), then name, type OID and value of each PASSING variable (sqljson_query.go)
	HelperJsonStatus    = -70 // the status that the last helper -69 left: 0 for a value, 1 for an error, 2 for an empty result (sqljson_query.go)
	HelperJsonBehavior  = -71 // the value of a ON ERROR or ON EMPTY expression coerced to the RETURNING type as json_populate_type does: which clause, the behavior type, whether ON ERROR is ERROR, the RETURNING type and typmod, omit quotes, the jsonb (sqljson_query.go)
	HelperJsonTable     = -72 // JSON_TABLE: the document (NULL gives no rows), the number of columns of the row set, the plan as JSON (JsonTablePlan), then name, type OID and value of each PASSING variable; the row pattern items and ordinals of the rows in the form of pgtypes.RowSetWriter (jsontable.go)
	HelperUpsertMoved   = -66 // ON CONFLICT DO UPDATE of a partitioned table: no arguments; 0A000 for a row that the clause would move to another partition (misc.go)

	HelperSingleRow = -30 // aggregate, not run by Helper: the one row of a scalar sub-link (agg.go)
	HelperFirst     = -31 // aggregate, not run by Helper: the value of the first row of a group, which a GROUP BY over keys prints (agg.go)
	HelperRowSet    = -32 // aggregate, not run by Helper: every row of a LATERAL sub-select, in one BLOB for srf_rows<K> (agg.go)
)

// Helper runs the helper with the given id. args are the arguments after the id. A NULL value is
// NULL in and out for -1, -2, -10, -20, -21, -22, -23 and -24; -56 gives NULL for a NULL jsonb; -57 gives NULL for a NULL argument. The others take NULL arguments themselves: -3 returns its type
// OID whatever the value is, -11 has no NULL argument, -40 gives NULL for a NULL array but an
// answer for a NULL on the left when the array is empty or the operator is not strict, -41 and -42
// skip the NULL values, and -43 skips them and gives "" when no value is left. -44 and -45 take a rowid, and -45 more values after it. -46 takes NULL for either value. -47 gives 1 for a NULL argument. -50 keeps a NULL element, and -51 skips a NULL sub-array. -52 gives NULL for a NULL array. -60 takes NULL values. -48 gives NULL for a NULL array. -69 takes NULL arguments itself and gives NULL for a NULL document or path, -70 has no argument, -71 gives NULL for a NULL value and -72 gives NULL for a NULL document.
func Helper(c *Ctx, id int64, args []pgtypes.Datum) (pgtypes.Datum, error) {
	var env *pgtypes.Env // the plan folds a constant array with no Ctx
	if c != nil {
		env = c.Env
	}
	switch id {
	case HelperInt4Range, HelperInt2Range:
		if len(args) != 1 {
			return nil, pgerr.New(pgerr.InternalError, "helper %d takes one argument", id)
		}
		if args[0] == nil {
			return nil, nil
		}
		v, ok := args[0].(int64)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "helper %d: %T is not an integer", id, args[0])
		}
		if id == HelperInt4Range && (v < math.MinInt32 || v > math.MaxInt32) {
			return nil, errInt4Range()
		}
		if id == HelperInt2Range && (v < math.MinInt16 || v > math.MaxInt16) {
			return nil, errInt2Range()
		}
		return v, nil
	case HelperTypeOf:
		return typeOf(args)
	case HelperIOCast:
		return ioCast(c, args)
	case HelperNumericKey:
		return numericKey(args)
	case HelperIntervalKey:
		return intervalKey(args)
	case HelperArrayKey:
		return arrayKey(env, args)
	case HelperOidvectorKey:
		return oidvectorKey(args)
	case HelperJsonbKey:
		return jsonbKey(args)
	case HelperSQLValue:
		return sqlValue(c, args)
	case HelperScalarArrayOp:
		return scalarArrayOp(c, args)
	case HelperGreatest, HelperLeast:
		return minMax(id, env, args)
	case HelperConcat:
		return concat(args)
	case HelperNumNulls:
		return numNulls(args)
	case HelperUpsertCheck:
		return upsertCheck(c, args)
	case HelperUpsertMark:
		return upsertMark(c, args)
	case HelperUpsertProbe:
		return upsertProbe(c, args)
	case HelperArray:
		return arrayConstruct(env, args)
	case HelperArrayMD:
		return arrayConstructMD(env, args)
	case HelperArrayCoerce:
		return arrayCoerce(c, args)
	case HelperDomainFail:
		return domainFail(c, args)
	case HelperArrayElem:
		return arrayElem(args)
	case HelperArraySlice:
		return arraySlice(args)
	case HelperSubscripts:
		return subscriptsRange(args)
	case HelperJsonbRows:
		return jsonbRows(c, args)
	case HelperSeries:
		return seriesRange(c, args)
	case HelperRow:
		return rowConstruct(args)
	case HelperField:
		return recordField(args)
	case HelperRecordKey:
		return recordKey(env, args)
	case HelperRowNull:
		return rowNull(args)
	case HelperNoRecord:
		return noRecord(args)
	case HelperJsonCtor:
		return jsonCtor(c, args)
	case HelperJsonIs:
		return jsonIs(c, args)
	case HelperJsonExpr:
		return jsonExpr(c, args)
	case HelperJsonStatus:
		return jsonStatus(c, args)
	case HelperJsonBehavior:
		return jsonBehavior(c, args)
	case HelperJsonTable:
		return jsonTable(c, args)
	case HelperUpsertMoved:
		return nil, upsertMoved()
	case HelperNoCollation:
		return noCollation(args)
	case HelperLimit:
		return limit(args)
	case HelperWindowArg:
		return windowArg(args)
	}
	return nil, pgerr.New(pgerr.InternalError, "unknown helper %d", id)
}
