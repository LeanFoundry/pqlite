package pgfunc

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The float aggregates. sum(float4) and sum(float8) are float4pl and float8pl as the transition
// function (pg_aggregate.dat:101, 103). avg and the variance family hold N, Sx and Sxx of the
// Youngs-Cramer algorithm (float.c:2883) for float4 as for float8 input, whose float4 values are
// widened first, and return float8. None has an Inverse, as in PostgreSQL, where a moving window
// frame starts the aggregate again; pqlite has no window functions yet. min and max of float4 and
// float8 are SQLite's, as for the other native types: the string "NaN" sorts after every number,
// which is where PostgreSQL puts NaN.

func init() {
	RegisterAgg(pgoid.F_SUM_FLOAT4, func() Agg { return newFloatSum(true) })
	RegisterAgg(pgoid.F_SUM_FLOAT8, func() Agg { return newFloatSum(false) })
	for _, r := range []struct {
		oids  [2]int32 // for float4 and float8
		final func(n, sx, sxx float64) (float64, bool)
	}{
		{[2]int32{pgoid.F_AVG_FLOAT4, pgoid.F_AVG_FLOAT8}, func(n, sx, _ float64) (float64, bool) { // float8_avg, float.c:3207
			return sx / n, n != 0
		}},
		{[2]int32{pgoid.F_VAR_POP_FLOAT4, pgoid.F_VAR_POP_FLOAT8}, floatVarPop},                       // float8_var_pop, float.c:3227
		{[2]int32{pgoid.F_VAR_SAMP_FLOAT4, pgoid.F_VAR_SAMP_FLOAT8}, floatVarSamp},                    // float8_var_samp, float.c:3249
		{[2]int32{pgoid.F_VARIANCE_FLOAT4, pgoid.F_VARIANCE_FLOAT8}, floatVarSamp},                    // variance is var_samp
		{[2]int32{pgoid.F_STDDEV_POP_FLOAT4, pgoid.F_STDDEV_POP_FLOAT8}, floatStddev(floatVarPop)},    // float8_stddev_pop, float.c:3271
		{[2]int32{pgoid.F_STDDEV_SAMP_FLOAT4, pgoid.F_STDDEV_SAMP_FLOAT8}, floatStddev(floatVarSamp)}, // float8_stddev_samp, float.c:3293
		{[2]int32{pgoid.F_STDDEV_FLOAT4, pgoid.F_STDDEV_FLOAT8}, floatStddev(floatVarSamp)},           // stddev is stddev_samp
	} {
		for _, oid := range r.oids {
			RegisterAgg(oid, func() Agg { return newFloatAccum(r.final) })
		}
	}
	for _, r := range []struct {
		oid    int32
		larger bool
	}{
		{pgoid.F_FLOAT4LARGER, true}, {pgoid.F_FLOAT8LARGER, true},
		{pgoid.F_FLOAT4SMALLER, false}, {pgoid.F_FLOAT8SMALLER, false},
	} {
		Register(r.oid, floatLargerSmaller(r.larger)) // float4larger, float.c:620 and the three like it
	}
}

func floatVarPop(n, _, sxx float64) (float64, bool) { return sxx / n, n != 0 }

func floatVarSamp(n, _, sxx float64) (float64, bool) { return sxx / (n - 1.0), n > 1.0 }

func floatStddev(variance func(n, sx, sxx float64) (float64, bool)) func(n, sx, sxx float64) (float64, bool) {
	return func(n, sx, sxx float64) (float64, bool) {
		v, ok := variance(n, sx, sxx)
		return math.Sqrt(v), ok
	}
}

// newFloatSum is sum(float4), or sum(float8) when single is false: float4pl or float8pl from a NULL
// state, so the first non-NULL value starts the state, a NULL value is skipped, and no non-NULL
// value gives NULL.
func newFloatSum(single bool) Agg {
	plus := floatPlus(single)
	var state pgtypes.Datum
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "sum takes one argument")
			}
			if args[0] == nil {
				return nil
			}
			if state == nil {
				state = args[0]
				return nil
			}
			var err error
			state, err = plus(c, []pgtypes.Datum{state, args[0]})
			return err
		},
		Value: func(*Ctx) (pgtypes.Datum, error) { return state, nil },
	}
}

// newFloatAccum is an aggregate over a float4 or float8 Datum with the transition function
// float8_accum (float4_accum widens its value first, which the Datum already is) and the final
// function final, which says whether the result is not NULL. A NULL value is skipped (the transition
// functions are strict, with a state that starts as {0, 0, 0}).
func newFloatAccum(final func(n, sx, sxx float64) (float64, bool)) Agg {
	var n, sx, sxx float64
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "a float aggregate takes one argument")
			}
			if args[0] == nil {
				return nil
			}
			x, err := argFloat(args, 0)
			if err != nil {
				return err
			}
			n0 := n
			n += 1.0
			oldSx := sx
			sx += x
			if n0 > 0.0 {
				tmp := float64(x*n) - sx
				sxx += tmp * tmp / (n * n0)
				// An overflow is reported only when finite inputs give an infinite result; Sxx
				// is NaN, not infinite, if an input is infinite.
				if math.IsInf(sx, 0) || math.IsInf(sxx, 0) {
					if !math.IsInf(oldSx, 0) && !math.IsInf(x, 0) {
						return errFloatOverflow()
					}
					sxx = math.NaN()
				}
			} else if math.IsNaN(x) || math.IsInf(x, 0) {
				// A first input that is Inf or NaN must not leave a variance of 0.
				sxx = math.NaN()
			}
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) {
			v, ok := final(n, sx, sxx)
			if !ok {
				return nil, nil
			}
			return floatDatum(v), nil
		},
	}
}

// floatLargerSmaller is float4larger and float8larger (float4smaller and float8smaller): the
// greater (smaller) of two values, NaN being the greatest, and the second one if they are equal.
func floatLargerSmaller(larger bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := floatArgs2(args)
		if err != nil {
			return nil, err
		}
		var first bool
		if larger {
			first = !math.IsNaN(b) && (math.IsNaN(a) || a > b) // float8_gt
		} else {
			first = !math.IsNaN(a) && (math.IsNaN(b) || a < b) // float8_lt
		}
		if first {
			return floatDatum(a), nil
		}
		return floatDatum(b), nil
	}
}
