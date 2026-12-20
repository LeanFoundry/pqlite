package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	RegisterAgg(pgoid.F_SUM_INTERVAL, func() Agg { return newIntervalAgg(intervalSumFinal) }) // interval_sum, timestamp.c:4278
	RegisterAgg(pgoid.F_AVG_INTERVAL, func() Agg { return newIntervalAgg(intervalAvgFinal) }) // interval_avg, timestamp.c:4238
}

// intervalAggState is IntervalAggState (timestamp.c:80): the count and sum of the finite values and
// the counts of the two infinities, which are not part of n.
type intervalAggState struct {
	n                    int64
	sumX                 pgdt.Interval
	pInfcount, nInfcount int64
}

func (s *intervalAggState) total() int64 { return s.n + s.pInfcount + s.nInfcount }

// accum is do_interval_accum (timestamp.c:4011).
func (s *intervalAggState) accum(v pgdt.Interval) error {
	switch {
	case v.IsNoBegin():
		s.nInfcount++
	case v.IsNoEnd():
		s.pInfcount++
	default:
		sum, err := intervalPl(s.sumX, v) // finite_interval_pl, timestamp.c:3510
		if err != nil {
			return err
		}
		s.sumX = sum
		s.n++
	}
	return nil
}

// discard is do_interval_discard (timestamp.c:4034).
func (s *intervalAggState) discard(v pgdt.Interval) error {
	switch {
	case v.IsNoBegin():
		s.nInfcount--
	case v.IsNoEnd():
		s.pInfcount--
	default:
		s.n--
		if s.n > 0 {
			diff, err := intervalMi(s.sumX, v) // finite_interval_mi, timestamp.c:3566
			if err != nil {
				return err
			}
			s.sumX = diff
		} else {
			s.sumX = pgdt.Interval{} // all values discarded, reset the state
		}
	}
	return nil
}

// infinite is the part of both final functions for infinities: those of one sign give that
// infinity, those of both signs an error.
func (s *intervalAggState) infinite() (r pgdt.Interval, ok bool, err error) {
	switch {
	case s.pInfcount > 0 && s.nInfcount > 0:
		return r, true, errIntervalRange()
	case s.pInfcount > 0:
		return pgdt.IntervalNoEnd, true, nil
	case s.nInfcount > 0:
		return pgdt.IntervalNoBegin, true, nil
	}
	return r, false, nil
}

// intervalSumFinal is interval_sum (timestamp.c:4278).
func intervalSumFinal(s *intervalAggState) (pgdt.Interval, error) {
	if r, ok, err := s.infinite(); ok {
		return r, err
	}
	return s.sumX, nil
}

// intervalAvgFinal is interval_avg (timestamp.c:4238): the sum divided by the count of the finite
// values.
func intervalAvgFinal(s *intervalAggState) (pgdt.Interval, error) {
	if r, ok, err := s.infinite(); ok {
		return r, err
	}
	return intervalDiv(s.sumX, float64(s.n))
}

// newIntervalAgg is sum(interval) and avg(interval): the transition function interval_avg_accum, its
// inverse interval_avg_accum_inv, which serve the moving aggregate too, and the final function
// final. A NULL value leaves the state, and no non-NULL value gives NULL.
func newIntervalAgg(final func(*intervalAggState) (pgdt.Interval, error)) Agg {
	var s intervalAggState
	step := func(f func(pgdt.Interval) error) func(*Ctx, []pgtypes.Datum) error {
		return func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "sum and avg take one argument")
			}
			if args[0] == nil {
				return nil
			}
			v, err := argInterval(args, 0)
			if err != nil {
				return err
			}
			return f(v)
		}
	}
	return Agg{
		Step:    step(s.accum),
		Inverse: step(s.discard),
		Value: func(*Ctx) (pgtypes.Datum, error) {
			if s.total() == 0 {
				return nil, nil
			}
			r, err := final(&s)
			if err != nil {
				return nil, err
			}
			return intervalDatum(r), nil
		},
	}
}
