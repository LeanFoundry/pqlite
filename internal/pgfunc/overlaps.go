package pgfunc

import (
	"bytes"
	"cmp"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// OVERLAPS (gram.y turns (a, b) OVERLAPS (c, d) into overlaps(a, b, c, d)). A timestamp, a
// timestamptz and a time are int64 Datums and a timetz is its 12 bytes, whose byte order is that of
// timetz_cmp_internal. None of the functions is strict.

func init() {
	cmpInt := func(a, b pgtypes.Datum) int { return cmp.Compare(a.(int64), b.(int64)) }
	cmpBytes := func(a, b pgtypes.Datum) int { return bytes.Compare(a.([]byte), b.([]byte)) }
	checkInt := func(args []pgtypes.Datum, i int) error { _, err := argInt(args, i); return err }
	checkTimeTz := func(args []pgtypes.Datum, i int) error { _, _, err := argTimeTz(args, i); return err }

	tsPl := func(_ *Ctx, ts int64, span pgdt.Interval) (int64, error) { return timestampPlInterval(ts, span) }
	tzPl := func(c *Ctx, ts int64, span pgdt.Interval) (int64, error) {
		return timestamptzPlIntervalInternal(ts, span, zoneOf(c))
	}

	for _, r := range []struct {
		oid   int32
		check func([]pgtypes.Datum, int) error
		cmp   func(a, b pgtypes.Datum) int
	}{
		{pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_TIMESTAMP, checkInt, cmpInt},         // overlaps_timestamp, timestamp.c:2694
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ, checkInt, cmpInt}, // overlaps_timestamp too
		{pgoid.F_OVERLAPS_TIME_TIME_TIME_TIME, checkInt, cmpInt},                             // overlaps_time, date.c:1848
		{pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, checkTimeTz, cmpBytes},                // overlaps_timetz, date.c:2760
	} {
		RegisterNonStrict(r.oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			for i, a := range args {
				if a != nil {
					if err := r.check(args, i); err != nil {
						return nil, err
					}
				}
			}
			return overlaps(args[0], args[1], args[2], args[3], r.cmp), nil
		})
	}

	// The SQL-language forms of system_functions.sql: an interval in place of an end point is
	// added to the start ($1 + $2, $3 + $4), which is NULL when either is.
	for _, r := range []struct {
		oid          int32
		plus         func(c *Ctx, v int64, span pgdt.Interval) (int64, error)
		span1, span2 bool // the second and the fourth argument are intervals
	}{
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_INTERVAL_TIMESTAMPTZ_INTERVAL, tzPl, true, true},
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL, tzPl, false, true},
		{pgoid.F_OVERLAPS_TIMESTAMPTZ_INTERVAL_TIMESTAMPTZ_TIMESTAMPTZ, tzPl, true, false},
		{pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_INTERVAL, tsPl, true, true},
		{pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_INTERVAL, tsPl, false, true},
		{pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_TIMESTAMP, tsPl, true, false},
		{pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_INTERVAL, timePlInterval, true, true},
		{pgoid.F_OVERLAPS_TIME_TIME_TIME_INTERVAL, timePlInterval, false, true},
		{pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_TIME, timePlInterval, true, false},
	} {
		RegisterNonStrict(r.oid, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			end := func(start, span int) (pgtypes.Datum, error) {
				if args[start] == nil || args[span] == nil {
					return nil, nil
				}
				v, err := argInt(args, start)
				if err != nil {
					return nil, err
				}
				iv, err := argInterval(args, span)
				if err != nil {
					return nil, err
				}
				return r.plus(c, v, iv)
			}
			te1, te2 := args[1], args[3]
			var err error
			if r.span1 {
				if te1, err = end(0, 1); err != nil {
					return nil, err
				}
			}
			if r.span2 {
				if te2, err = end(2, 3); err != nil {
					return nil, err
				}
			}
			return overlaps(args[0], te1, args[2], te2, cmpInt), nil
		})
	}
}

// overlaps is the body of overlaps_timestamp, overlaps_time and overlaps_timetz, which differ only
// in the comparison cmp. A nil Datum is NULL: the result is NULL when the end points that are known
// do not decide it.
func overlaps(ts1, te1, ts2, te2 pgtypes.Datum, cmp func(a, b pgtypes.Datum) int) pgtypes.Datum {
	// If both end points of an interval are NULL, the result is NULL. If just one is, take ts as
	// the non-NULL one. Otherwise take ts as the lesser end point.
	if ts1 == nil {
		if te1 == nil {
			return nil
		}
		ts1, te1 = te1, nil
	} else if te1 != nil && cmp(ts1, te1) > 0 {
		ts1, te1 = te1, ts1
	}
	if ts2 == nil {
		if te2 == nil {
			return nil
		}
		ts2, te2 = te2, nil
	} else if te2 != nil && cmp(ts2, te2) > 0 {
		ts2, te2 = te2, ts2
	}

	switch c := cmp(ts1, ts2); {
	case c > 0:
		// ts1 < te2 OR te1 < te2, which with NULLs is not quite redundant
		if te2 == nil {
			return nil
		}
		if cmp(ts1, te2) < 0 {
			return boolDatum(true)
		}
		if te1 == nil {
			return nil
		}
		return boolDatum(false)
	case c < 0:
		// ts2 < te1 OR te2 < te1
		if te1 == nil {
			return nil
		}
		if cmp(ts2, te1) < 0 {
			return boolDatum(true)
		}
		if te2 == nil {
			return nil
		}
		return boolDatum(false)
	}
	// ts1 = ts2: true if both ends are known, else NULL
	if te1 == nil || te2 == nil {
		return nil
	}
	return boolDatum(true)
}
