package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// An interval is the []byte Datum of its 16 bytes, those of interval_send (pgtypes/interval.go).

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_INTERVAL_EQ, intervalCompare(func(c int) bool { return c == 0 })}, // interval_eq, timestamp.c:2586
		{pgoid.F_INTERVAL_NE, intervalCompare(func(c int) bool { return c != 0 })}, // interval_ne, timestamp.c:2595
		{pgoid.F_INTERVAL_LT, intervalCompare(func(c int) bool { return c < 0 })},  // interval_lt, timestamp.c:2604
		{pgoid.F_INTERVAL_LE, intervalCompare(func(c int) bool { return c <= 0 })}, // interval_le, timestamp.c:2622
		{pgoid.F_INTERVAL_GT, intervalCompare(func(c int) bool { return c > 0 })},  // interval_gt, timestamp.c:2613
		{pgoid.F_INTERVAL_GE, intervalCompare(func(c int) bool { return c >= 0 })}, // interval_ge, timestamp.c:2631
		{pgoid.F_INTERVAL_CMP, intervalCmp},                                        // interval_cmp, timestamp.c:2640
		{pgoid.F_INTERVAL_LARGER, intervalLarger(true)},                            // interval_larger, timestamp.c:3496
		{pgoid.F_INTERVAL_SMALLER, intervalLarger(false)},                          // interval_smaller, timestamp.c:3481
		{pgoid.F_INTERVAL_INTERVAL_INT4, intervalScale},                            // interval_scale, timestamp.c:1328
		{pgoid.F_ISFINITE_INTERVAL, intervalFinite},                                // interval_finite, timestamp.c:2159
	} {
		Register(r.oid, r.f)
	}
	RegisterAgg(pgoid.F_MIN_INTERVAL, func() Agg { return newIntervalMinMax(false) })
	RegisterAgg(pgoid.F_MAX_INTERVAL, func() Agg { return newIntervalMinMax(true) })
}

// argInterval returns args[i] as an interval.
func argInterval(args []pgtypes.Datum, i int) (pgdt.Interval, error) {
	b, ok := args[i].([]byte)
	if !ok || len(b) != 16 {
		return pgdt.Interval{}, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T %v, not an interval", i+1, args[i], args[i])
	}
	span, _ := pgdt.IntervalRecv(b, -1)
	return span, nil
}

func argInterval2(args []pgtypes.Datum) (a, b pgdt.Interval, err error) {
	if a, err = argInterval(args, 0); err != nil {
		return
	}
	b, err = argInterval(args, 1)
	return
}

func intervalFinite(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	span, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	return boolDatum(!span.NotFinite()), nil
}

// intervalCompare is one of the six comparisons, over interval_cmp_internal (timestamp.c:2568).
func intervalCompare(op func(c int) bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := argInterval2(args)
		if err != nil {
			return nil, err
		}
		return boolDatum(op(pgdt.IntervalCmp(a, b))), nil
	}
}

func intervalCmp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	a, b, err := argInterval2(args)
	if err != nil {
		return nil, err
	}
	return int64(pgdt.IntervalCmp(a, b)), nil
}

// intervalLarger is interval_larger, or interval_smaller when larger is false: the first argument if it is
// strictly larger (smaller), else the second.
func intervalLarger(larger bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b, err := argInterval2(args)
		if err != nil {
			return nil, err
		}
		if c := pgdt.IntervalCmp(a, b); (larger && c > 0) || (!larger && c < 0) {
			return args[0], nil
		}
		return args[1], nil
	}
}

// intervalScale is interval_scale (timestamp.c:1328): the interval adjusted for the typmod.
func intervalScale(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	span, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	typmod, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if perr := pgdt.AdjustIntervalForTypmod(&span, int32(typmod)); perr != nil {
		return nil, perr
	}
	return pgdt.IntervalSend(span), nil
}

// newIntervalMinMax is max(interval), or min(interval) when larger is false: interval_larger and
// interval_smaller from a NULL state, so the first non-NULL value starts the state, a NULL value is
// skipped, and a tie gives the later value.
func newIntervalMinMax(larger bool) Agg {
	var state pgtypes.Datum
	var stateSpan pgdt.Interval
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "min and max take one argument")
			}
			if args[0] == nil {
				return nil
			}
			span, err := argInterval(args, 0)
			if err != nil {
				return err
			}
			if state != nil {
				if c := pgdt.IntervalCmp(stateSpan, span); (larger && c > 0) || (!larger && c < 0) {
					return nil
				}
			}
			state, stateSpan = args[0], span
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) { return state, nil },
	}
}

// intervalKey is helper -21: the sort key of an interval (pgdt.IntervalKey), a BLOB, NULL for NULL.
func intervalKey(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 {
		return nil, badArgs(HelperIntervalKey, "one interval")
	}
	if args[0] == nil {
		return nil, nil
	}
	span, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	return pgdt.IntervalKey(span), nil
}
