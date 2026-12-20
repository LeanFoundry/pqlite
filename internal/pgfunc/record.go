package pgfunc

import (
	"bytes"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_RECORD_EQ, recordCompare(true, func(c int) bool { return c == 0 }))
	Register(pgoid.F_RECORD_NE, recordCompare(true, func(c int) bool { return c != 0 }))
	Register(pgoid.F_RECORD_LT, recordCompare(false, func(c int) bool { return c < 0 }))
	Register(pgoid.F_RECORD_GT, recordCompare(false, func(c int) bool { return c > 0 }))
	Register(pgoid.F_RECORD_LE, recordCompare(false, func(c int) bool { return c <= 0 }))
	Register(pgoid.F_RECORD_GE, recordCompare(false, func(c int) bool { return c >= 0 }))
}

// rowConstruct is helper -60: the record whose header is the first argument and whose fields are the others. The
// rewriter writes one for a whole-row reference, from the expanded columns.
func rowConstruct(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 1 {
		return nil, badArgs(HelperRow, "a record header and a value for each field")
	}
	header, ok := args[0].([]byte)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "helper %d: the header is %T, not bytes", HelperRow, args[0])
	}
	return pgtypes.AppendRecord(header, args[1:])
}

// recordField is helper -61: field i, counted from 0, of the record; NULL for a NULL record.
func recordField(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, badArgs(HelperField, "a record and a field position")
	}
	if args[0] == nil {
		return nil, nil
	}
	b, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	i, ok := args[1].(int64)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "helper %d: the position is %T, not an integer", HelperField, args[1])
	}
	return pgtypes.RecordFieldAt(b, int(i))
}

// recordKey is helper -62: the sort key of the record, for a test of equality if there is a second argument.
func recordKey(env *pgtypes.Env, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 && len(args) != 2 {
		return nil, badArgs(HelperRecordKey, "a record and optionally 1")
	}
	if args[0] == nil {
		return nil, nil
	}
	b, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	return recordKeyOf(env, b, len(args) == 2)
}

// recordKeyOf is pgtypes.RecordKey with the codecs of the field types that env can resolve.
func recordKeyOf(env *pgtypes.Env, blob []byte, eq bool) ([]byte, error) {
	return pgtypes.RecordKey(blob, func(oid uint32) (pgtypes.Type, error) {
		t, ok, err := pgtypes.Resolve(oid, env)
		if err == nil && !ok {
			err = pgerr.New(pgerr.InternalError, "pgfunc: field type %d is not known", oid)
		}
		return t, err
	}, eq)
}

// recordCompare is record_eq, record_ne, record_lt, record_gt, record_le and record_ge (rowtypes.c): ok tells which
// results of the order of the record keys are true. The two records are not compared for their types.
func recordCompare(eq bool, ok func(c int) bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		var k [2][]byte
		for i := range k {
			b, err := argBytes(args, i)
			if err != nil {
				return nil, err
			}
			if k[i], err = recordKeyOf(c.Env, b, eq); err != nil {
				return nil, err
			}
		}
		return boolDatum(ok(bytes.Compare(k[0], k[1]))), nil
	}
}

// noRecord is helper -64: the value that a statement stores in a column of a composite type, which only NULL can be yet.
func noRecord(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 {
		return nil, badArgs(HelperNoRecord, "a value")
	}
	if args[0] != nil {
		return nil, pgerr.Unsupported("storing a composite value in a table column")
	}
	return nil, nil
}

// rowNull is helper -63: IS NULL (mode 0) is true for a NULL record or one with only NULL fields; IS NOT NULL (mode 1)
// is false for a NULL record, else true when no field is NULL (ExecEvalRowNull and ExecEvalRowNotNull).
func rowNull(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, badArgs(HelperRowNull, "a record and a mode")
	}
	mode, ok := args[1].(int64)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "helper %d: the mode is %T, not an integer", HelperRowNull, args[1])
	}
	if args[0] == nil {
		return boolDatum(mode == 0), nil
	}
	b, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	allNull, noneNull, err := pgtypes.RecordNulls(b)
	if err != nil {
		return nil, err
	}
	if mode == 0 {
		return boolDatum(allNull), nil
	}
	return boolDatum(noneNull), nil
}
