package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The numeric aggregates (D14). sum(int2) is int2_sum (numeric.c:6665), an int8 sum as sum(int4)
// is. The others return numeric: their transition states differ in PostgreSQL (NumericAggState, an
// int128 sum, or an int64 sum and count) but all hold the exact sum, so one state serves every
// input type; the final functions are those of numeric.c. None has an Inverse: a window frame that
// moves is refused (plan WP4.2).

func init() {
	RegisterAgg(pgoid.F_SUM_INT2, newInt4Sum)
	for _, r := range []struct {
		oids  [4]int32 // for int2, int4, int8, numeric
		sumX2 bool
		final func(*pgnum.AggState) (pgnum.Var, bool, error)
	}{
		{[4]int32{pgoid.F_AVG_INT2, pgoid.F_AVG_INT4, pgoid.F_AVG_INT8, pgoid.F_AVG_NUMERIC}, false, (*pgnum.AggState).Avg}, // numeric_avg, numeric.c:6285; int8_avg, :6957
		{[4]int32{0, 0, pgoid.F_SUM_INT8, pgoid.F_SUM_NUMERIC}, false, (*pgnum.AggState).Sum},                               // numeric_sum, numeric.c:6320
		{[4]int32{pgoid.F_VAR_POP_INT2, pgoid.F_VAR_POP_INT4, pgoid.F_VAR_POP_INT8, pgoid.F_VAR_POP_NUMERIC}, true, variance(true, false)},
		{[4]int32{pgoid.F_VAR_SAMP_INT2, pgoid.F_VAR_SAMP_INT4, pgoid.F_VAR_SAMP_INT8, pgoid.F_VAR_SAMP_NUMERIC}, true, variance(true, true)},
		{[4]int32{pgoid.F_VARIANCE_INT2, pgoid.F_VARIANCE_INT4, pgoid.F_VARIANCE_INT8, pgoid.F_VARIANCE_NUMERIC}, true, variance(true, true)},
		{[4]int32{pgoid.F_STDDEV_POP_INT2, pgoid.F_STDDEV_POP_INT4, pgoid.F_STDDEV_POP_INT8, pgoid.F_STDDEV_POP_NUMERIC}, true, variance(false, false)},
		{[4]int32{pgoid.F_STDDEV_SAMP_INT2, pgoid.F_STDDEV_SAMP_INT4, pgoid.F_STDDEV_SAMP_INT8, pgoid.F_STDDEV_SAMP_NUMERIC}, true, variance(false, true)},
		{[4]int32{pgoid.F_STDDEV_INT2, pgoid.F_STDDEV_INT4, pgoid.F_STDDEV_INT8, pgoid.F_STDDEV_NUMERIC}, true, variance(false, true)},
	} {
		for i, oid := range r.oids {
			if oid != 0 {
				RegisterAgg(oid, func() Agg { return newNumAgg(r.sumX2, i == 3, r.final) })
			}
		}
	}
	RegisterAgg(pgoid.F_MIN_NUMERIC, func() Agg { return newNumMinMax(false) })
	RegisterAgg(pgoid.F_MAX_NUMERIC, func() Agg { return newNumMinMax(true) })
}

// variance is the final function of one of var_pop, var_samp, stddev_pop and stddev_samp (their
// aliases variance and stddev are the sample ones).
func variance(isVariance, sample bool) func(*pgnum.AggState) (pgnum.Var, bool, error) {
	return func(s *pgnum.AggState) (pgnum.Var, bool, error) { return s.Variance(isVariance, sample) }
}

// newNumAgg is an aggregate over a numeric (isNumeric) or an integer Datum with the transition
// function do_numeric_accum and the final function final. A NULL value is skipped, and the final
// functions give NULL when no value came.
func newNumAgg(sumX2, isNumeric bool, final func(*pgnum.AggState) (pgnum.Var, bool, error)) Agg {
	state := pgnum.NewAggState(sumX2)
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "a numeric aggregate takes one argument")
			}
			if args[0] == nil {
				return nil
			}
			var x pgnum.Var
			if isNumeric {
				v, err := argNum(args, 0)
				if err != nil {
					return err
				}
				x = v
			} else {
				n, err := argInt(args, 0)
				if err != nil {
					return err
				}
				x = pgnum.FromInt64(n)
			}
			state.Accum(x)
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) {
			v, ok, err := final(state)
			if err != nil || !ok {
				return nil, err
			}
			return v.String(), nil
		},
	}
}

// newNumMinMax is max(numeric), or min(numeric) when larger is false: numeric_larger and
// numeric_smaller from a NULL state, so the first non-NULL value starts the state, a NULL value is
// skipped, and a tie gives the later value (numeric.c:3595-3640). It keeps the text of the value,
// with its display scale.
func newNumMinMax(larger bool) Agg {
	var state pgtypes.Datum
	var stateVar pgnum.Var
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "min and max take one argument")
			}
			if args[0] == nil {
				return nil
			}
			v, err := argNum(args, 0)
			if err != nil {
				return err
			}
			if state == nil {
				state, stateVar = args[0], v
				return nil
			}
			if c := pgnum.Cmp(stateVar, v); (larger && c > 0) || (!larger && c < 0) {
				return nil
			}
			state, stateVar = args[0], v
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) { return state, nil },
	}
}
