package pgfunc

import (
	"math"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// A numeric is a string Datum: numeric_out's text, display scale included (pgtypes/numeric.go). Every
// function parses its arguments with pgnum.Parse and returns pgnum.Var.String(); the arithmetic,
// special values and errors are those of pgnum, a port of numeric.c.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_NUMERIC_ADD, numBin(pgnum.Add)},             // numeric_add, numeric.c:2973
		{pgoid.F_NUMERIC_SUB, numBin(pgnum.Sub)},             // numeric_sub, numeric.c:3050
		{pgoid.F_NUMERIC_MUL, numBin(pgnum.Mul)},             // numeric_mul, numeric.c:3128
		{pgoid.F_NUMERIC_DIV, numBin(pgnum.Div)},             // numeric_div, numeric.c:3249
		{pgoid.F_NUMERIC_DIV_TRUNC, numBin(pgnum.DivTrunc)},  // numeric_div_trunc, numeric.c:3384
		{pgoid.F_DIV, numBin(pgnum.DivTrunc)},                // div(numeric, numeric) is numeric_div_trunc
		{pgoid.F_NUMERIC_MOD, numBin(pgnum.Mod)},             // numeric_mod, numeric.c:3473
		{pgoid.F_MOD_NUMERIC_NUMERIC, numBin(pgnum.Mod)},     // mod(numeric, numeric) is numeric_mod
		{pgoid.F_NUMERIC_POWER, numBin(pgnum.Power)},         // numeric_power, numeric.c:4060
		{pgoid.F_POW_NUMERIC_NUMERIC, numBin(pgnum.Power)},   // pow(numeric, numeric) is numeric_power
		{pgoid.F_POWER_NUMERIC_NUMERIC, numBin(pgnum.Power)}, // power(numeric, numeric) is numeric_power
		{pgoid.F_NUMERIC_LOG, numBin(pgnum.Log)},             // numeric_log, numeric.c:3989: the base comes first
		{pgoid.F_LOG_NUMERIC_NUMERIC, numBin(pgnum.Log)},     // log(numeric, numeric) is numeric_log
		{pgoid.F_GCD_NUMERIC_NUMERIC, numBin(pgnum.Gcd)},     // numeric_gcd, numeric.c:3646
		{pgoid.F_LCM_NUMERIC_NUMERIC, numBin(pgnum.Lcm)},     // numeric_lcm, numeric.c:3689

		{pgoid.F_NUMERIC_SQRT, numUn(pgnum.Sqrt)},                                  // numeric_sqrt, numeric.c:3801
		{pgoid.F_SQRT_NUMERIC, numUn(pgnum.Sqrt)},                                  // sqrt(numeric) is numeric_sqrt
		{pgoid.F_NUMERIC_EXP, numUn(pgnum.Exp)},                                    // numeric_exp, numeric.c:3873
		{pgoid.F_EXP_NUMERIC, numUn(pgnum.Exp)},                                    // exp(numeric) is numeric_exp
		{pgoid.F_NUMERIC_LN, numUn(pgnum.Ln)},                                      // numeric_ln, numeric.c:3940
		{pgoid.F_LN_NUMERIC, numUn(pgnum.Ln)},                                      // ln(numeric) is numeric_ln
		{pgoid.F_LOG_NUMERIC, numUn(pgnum.Log10)},                                  // log(numeric), system_functions.sql: log(10, $1)
		{pgoid.F_LOG10_NUMERIC, numUn(pgnum.Log10)},                                // log10(numeric), system_functions.sql: log(10, $1)
		{pgoid.F_CEIL_NUMERIC, numUn(pgnum.Ceil)},                                  // numeric_ceil, numeric.c:1653
		{pgoid.F_CEILING_NUMERIC, numUn(pgnum.Ceil)},                               // ceiling(numeric) is numeric_ceil
		{pgoid.F_FLOOR_NUMERIC, numUn(pgnum.Floor)},                                // numeric_floor, numeric.c:1681
		{pgoid.F_TRIM_SCALE, numUn(pgnum.TrimScale)},                               // numeric_trim_scale, numeric.c:4332
		{pgoid.F_NUMERIC_ABS, numPure(pgnum.Abs)},                                  // numeric_abs, numeric.c:1399
		{pgoid.F_ABS_NUMERIC, numPure(pgnum.Abs)},                                  // abs(numeric) is numeric_abs
		{pgoid.F_NUMERIC_UMINUS, numPure(pgnum.Neg)},                               // numeric_uminus, numeric.c:1426
		{pgoid.F_NUMERIC_UPLUS, numPure(func(v pgnum.Var) pgnum.Var { return v })}, // numeric_uplus, numeric.c:1468
		{pgoid.F_SIGN_NUMERIC, numPure(pgnum.Sign)},                                // numeric_sign, numeric.c:1516
		{pgoid.F_NUMERIC_INC, numUn(numericInc)},                                   // numeric_inc, numeric.c:3562

		{pgoid.F_ROUND_NUMERIC_INT4, numScale(pgnum.Round)},                                               // numeric_round, numeric.c:1549
		{pgoid.F_TRUNC_NUMERIC_INT4, numScale(pgnum.Trunc)},                                               // numeric_trunc, numeric.c:1603
		{pgoid.F_ROUND_NUMERIC, numUn(func(v pgnum.Var) (pgnum.Var, error) { return pgnum.Round(v, 0) })}, // round(numeric), system_functions.sql: round($1, 0)
		{pgoid.F_TRUNC_NUMERIC, numUn(func(v pgnum.Var) (pgnum.Var, error) { return pgnum.Trunc(v, 0) })}, // trunc(numeric), system_functions.sql: trunc($1, 0)

		{pgoid.F_NUMERIC_EQ, numCompare(func(c int) bool { return c == 0 })}, // numeric_eq, numeric.c:2540
		{pgoid.F_NUMERIC_NE, numCompare(func(c int) bool { return c != 0 })}, // numeric_ne, numeric.c:2555
		{pgoid.F_NUMERIC_GT, numCompare(func(c int) bool { return c > 0 })},  // numeric_gt, numeric.c:2570
		{pgoid.F_NUMERIC_GE, numCompare(func(c int) bool { return c >= 0 })}, // numeric_ge, numeric.c:2585
		{pgoid.F_NUMERIC_LT, numCompare(func(c int) bool { return c < 0 })},  // numeric_lt, numeric.c:2600
		{pgoid.F_NUMERIC_LE, numCompare(func(c int) bool { return c <= 0 })}, // numeric_le, numeric.c:2615
		{pgoid.F_NUMERIC_CMP, numericCmp},                                    // numeric_cmp, numeric.c:2524
		{pgoid.F_NUMERIC_LARGER, numLarger(true)},                            // numeric_larger, numeric.c:3617
		{pgoid.F_NUMERIC_SMALLER, numLarger(false)},                          // numeric_smaller, numeric.c:3595

		{pgoid.F_FACTORIAL, numericFac},                                  // numeric_fac, numeric.c:3749
		{pgoid.F_SCALE, numInt(pgnum.Scale)},                             // numeric_scale, numeric.c:4247
		{pgoid.F_MIN_SCALE, numInt(pgnum.MinScaleOf)},                    // numeric_min_scale, numeric.c:4312
		{pgoid.F_WIDTH_BUCKET_NUMERIC_NUMERIC_NUMERIC_INT4, widthBucket}, // width_bucket_numeric, numeric.c:1973
		{pgoid.F_NUMERIC_NUMERIC_INT4, numericTypmod},                    // numeric(numeric, int4), numeric.c:1246
		{pgoid.F_NUMERIC_SEND, send(pgoid.NUMERICOID)},                   // numeric_send, numeric.c:1163

		// The casts (D13): numeric.c:4514-4870.
		{pgoid.F_NUMERIC_INT4, intToNumeric},                               // int4_numeric, numeric.c:4514
		{pgoid.F_NUMERIC_INT2, intToNumeric},                               // int2_numeric, numeric.c:4669
		{pgoid.F_NUMERIC_INT8, intToNumeric},                               // int8_numeric, numeric.c:4602
		{pgoid.F_INT4_NUMERIC, numericToInt(32, "integer", errInt4Range)},  // numeric_int4, numeric.c:4572
		{pgoid.F_INT2_NUMERIC, numericToInt(16, "smallint", errInt2Range)}, // numeric_int2, numeric.c:4678
		{pgoid.F_INT8_NUMERIC, numericToInt(64, "bigint", errInt8Range)},   // numeric_int8, numeric.c:4660
		{pgoid.F_NUMERIC_FLOAT8, floatToNumeric(15)},                       // float8_numeric (DBL_DIG), numeric.c:4718
		{pgoid.F_NUMERIC_FLOAT4, floatToNumeric(6)},                        // float4_numeric (FLT_DIG), numeric.c:4812
		{pgoid.F_FLOAT8_NUMERIC, numericToFloat(pgoid.FLOAT8OID)},          // numeric_float8, numeric.c:4753
		{pgoid.F_FLOAT4_NUMERIC, numericToFloat(pgoid.FLOAT4OID)},          // numeric_float4, numeric.c:4847
	} {
		Register(r.oid, r.f)
	}
}

// argNum returns args[i] as a numeric.
func argNum(args []pgtypes.Datum, i int) (pgnum.Var, error) {
	s, ok := args[i].(string)
	if ok {
		if v, err := pgnum.Parse(s); err == nil {
			return v, nil
		}
	}
	return pgnum.Var{}, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T %v, not a numeric", i+1, args[i], args[i])
}

// argNum2 returns the first two arguments as numerics.
func argNum2(args []pgtypes.Datum) (a, b pgnum.Var, err error) {
	if a, err = argNum(args, 0); err != nil {
		return
	}
	b, err = argNum(args, 1)
	return
}

// numBin is a function of two numerics that gives a numeric.
func numBin(f func(a, b pgnum.Var) (pgnum.Var, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := argNum2(args)
		if err != nil {
			return nil, err
		}
		r, err := f(a, b)
		if err != nil {
			return nil, err
		}
		return r.String(), nil
	}
}

// numUn is a function of one numeric that gives a numeric or an error.
func numUn(f func(a pgnum.Var) (pgnum.Var, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argNum(args, 0)
		if err != nil {
			return nil, err
		}
		r, err := f(a)
		if err != nil {
			return nil, err
		}
		return r.String(), nil
	}
}

// numPure is numUn for a function that cannot fail.
func numPure(f func(a pgnum.Var) pgnum.Var) Func {
	return numUn(func(a pgnum.Var) (pgnum.Var, error) { return f(a), nil })
}

// numScale is numeric_round and numeric_trunc: a numeric and an int4 scale.
func numScale(f func(v pgnum.Var, scale int32) (pgnum.Var, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argNum(args, 0)
		if err != nil {
			return nil, err
		}
		s, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		r, err := f(a, int32(s))
		if err != nil {
			return nil, err
		}
		return r.String(), nil
	}
}

// numInt is numeric_scale and numeric_min_scale: an int4, NULL for NaN and the infinities.
func numInt(f func(v pgnum.Var) (int32, bool)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argNum(args, 0)
		if err != nil {
			return nil, err
		}
		if n, ok := f(a); ok {
			return int64(n), nil
		}
		return nil, nil
	}
}

// numericInc is numeric_inc: the argument plus one; NaN and the infinities are returned as they are,
// which is what adding one gives.
func numericInc(a pgnum.Var) (pgnum.Var, error) { return pgnum.Add(a, pgnum.FromInt64(1)) }

func numCompare(op func(c int) bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := argNum2(args)
		if err != nil {
			return nil, err
		}
		return boolDatum(op(pgnum.Cmp(a, b))), nil
	}
}

func numericCmp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, b, err := argNum2(args)
	if err != nil {
		return nil, err
	}
	return int64(pgnum.Cmp(a, b)), nil
}

// numLarger is numeric_larger, or numeric_smaller when larger is false: the first argument if it
// wins by cmp_numerics, else the second, so a tie gives the second (numeric.c:3617).
func numLarger(larger bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := argNum2(args)
		if err != nil {
			return nil, err
		}
		if c := pgnum.Cmp(a, b); (larger && c > 0) || (!larger && c < 0) {
			return args[0], nil
		}
		return args[1], nil
	}
}

// numericFac is numeric_fac, factorial(int8).
func numericFac(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	n, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	r, err := pgnum.Fac(n)
	if err != nil {
		return nil, err
	}
	return r.String(), nil
}

// widthBucket is width_bucket_numeric.
func widthBucket(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	var v [3]pgnum.Var
	for i := range v {
		var err error
		if v[i], err = argNum(args, i); err != nil {
			return nil, err
		}
	}
	count, err := argInt(args, 3)
	if err != nil {
		return nil, err
	}
	r, err := pgnum.WidthBucket(v[0], v[1], v[2], int32(count))
	if err != nil {
		return nil, err
	}
	return int64(r), nil
}

// numericTypmod is numeric(numeric, int4), the self-cast that applies a typmod (numeric.c:1246).
func numericTypmod(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, err := argNum(args, 0)
	if err != nil {
		return nil, err
	}
	typmod, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	r, err := pgnum.ApplyTypmod(a, int32(typmod))
	if err != nil {
		return nil, err
	}
	return r.String(), nil
}

// intToNumeric is int2_numeric, int4_numeric and int8_numeric: int64_to_numeric.
func intToNumeric(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	n, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	return pgnum.FromInt64(n).String(), nil
}

// numericToInt is numeric_int2, numeric_int4 and numeric_int8: the value rounded half away from
// zero. name is the type in the message for NaN and infinity; rangeErr is the error of a result
// outside bits bits.
func numericToInt(bits int, name string, rangeErr func() error) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argNum(args, 0)
		if err != nil {
			return nil, err
		}
		if a.IsNaN() {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "cannot convert NaN to %s", name)
		}
		if a.IsInf() {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "cannot convert infinity to %s", name)
		}
		n, ok := a.Int64()
		if !ok || (bits < 64 && (n < -1<<(bits-1) || n >= 1<<(bits-1))) {
			return nil, rangeErr()
		}
		return n, nil
	}
}

// floatToNumeric is float8_numeric and float4_numeric: the value printed with %.*g and prec
// significant digits (DBL_DIG 15, FLT_DIG 6), then read as numeric text; NaN and the infinities
// carry over.
func floatToNumeric(prec int) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argFloat(args, 0)
		if err != nil {
			return nil, err
		}
		switch {
		case math.IsNaN(a):
			return "NaN", nil
		case math.IsInf(a, 1):
			return "Infinity", nil
		case math.IsInf(a, -1):
			return "-Infinity", nil
		}
		v, err := pgnum.Parse(strconv.FormatFloat(a, 'g', prec, 64))
		if err != nil {
			return nil, err
		}
		return v.String(), nil
	}
}

// numericToFloat is numeric_float8 and numeric_float4 (numeric.c:4753, 4847): the text of the
// numeric goes through the input function of the float type, so an error quotes that text.
func numericToFloat(oid uint32) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, ok := args[0].(string)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: argument 1 is %T, not the text of a numeric", args[0])
		}
		t, err := lookupType(oid, c.Env)
		if err != nil {
			return nil, err
		}
		return t.In(s, -1, c.Env)
	}
}

// numericKey is helper -20: the sort key of a numeric (pgnum.Var.Key), a BLOB, NULL for NULL.
func numericKey(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 {
		return nil, badArgs(HelperNumericKey, "one numeric")
	}
	if args[0] == nil {
		return nil, nil
	}
	a, err := argNum(args, 0)
	if err != nil {
		return nil, err
	}
	return a.Key(), nil
}
