package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// The casts from jsonb to a number and to bool (jsonb.c:2087-2200). The number ones convert the numeric with the
	// function of the cast from numeric, so that rounding and the range errors are the same.
	Register(pgoid.F_BOOL_JSONB, jsonbBool)
	Register(pgoid.F_NUMERIC_JSONB, jsonbNumber("numeric", 0))
	Register(pgoid.F_INT2_JSONB, jsonbNumber("smallint", pgoid.F_INT2_NUMERIC))
	Register(pgoid.F_INT4_JSONB, jsonbNumber("integer", pgoid.F_INT4_NUMERIC))
	Register(pgoid.F_INT8_JSONB, jsonbNumber("bigint", pgoid.F_INT8_NUMERIC))
	Register(pgoid.F_FLOAT4_JSONB, jsonbNumber("real", pgoid.F_FLOAT4_NUMERIC))
	Register(pgoid.F_FLOAT8_JSONB, jsonbNumber("double precision", pgoid.F_FLOAT8_NUMERIC))
}

// jsonbScalarCast is the scalar of kind want in args[0]; nil, nil for a jsonb null, which casts to NULL (jsonb.c:2057);
// or the error of cannotCastJsonbValue (jsonb.c:1936): a value of another kind, an array and an object included, cannot
// be cast to the SQL type.
func jsonbScalarCast(args []pgtypes.Datum, want pgjsonb.Kind, sqltype string) (*pgjsonb.Value, error) {
	v, err := jsonbArg(args, 0)
	if err != nil {
		return nil, err
	}
	if v.Kind == want {
		return v, nil
	}
	if v.Kind == pgjsonb.KindNull {
		return nil, nil
	}
	what := ""
	switch v.Kind {
	case pgjsonb.KindString:
		what = "string"
	case pgjsonb.KindNumber:
		what = "numeric"
	case pgjsonb.KindBool:
		what = "boolean"
	case pgjsonb.KindArray:
		what = "array"
	case pgjsonb.KindObject:
		what = "object"
	}
	return nil, pgerr.New(pgerr.InvalidParameterValue, "cannot cast jsonb %s to type %s", what, sqltype)
}

// jsonbBool is jsonb_bool (jsonb.c:2087).
func jsonbBool(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := jsonbScalarCast(args, pgjsonb.KindBool, "boolean")
	if err != nil || v == nil {
		return nil, err
	}
	return boolDatum(v.Bool), nil
}

// jsonbNumber is jsonb_numeric, jsonb_int2, jsonb_int4, jsonb_int8, jsonb_float4 and jsonb_float8 (jsonb.c:2100-2190):
// a jsonb number as the numeric that it holds, or converted by the function via, the cast from numeric to the type.
func jsonbNumber(sqltype string, via int32) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		v, err := jsonbScalarCast(args, pgjsonb.KindNumber, sqltype)
		if err != nil || v == nil {
			return nil, err
		}
		if via == 0 {
			return v.Num, nil
		}
		f, _, ok := Lookup(via)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: function %d is not registered", via)
		}
		return f(c, []pgtypes.Datum{v.Num})
	}
}
