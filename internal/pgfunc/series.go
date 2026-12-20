package pgfunc

import (
	"database/sql/driver"
	"encoding/hex"
	"math"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// seriesRange is helper -57, the first call of generate_series (int.c:1538, int8.c:1413, numeric.c:1715,
// timestamp.c:6680 and :6764): the OID of the function, then its arguments. It checks them as the first call does and
// gives the descriptor that NewSeries reads, "<kind>,<current>,<stop>,<step>[,<zone>]" with the kind i for an int4, l for
// an int8, n for a numeric, t for a timestamp and z for a timestamptz, the step of the last two as the hex of the
// interval and the zone, the last field, as its name. A NULL argument gives NULL, which is no rows: the functions are strict.
func seriesRange(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 3 {
		return nil, badArgs(HelperSeries, "a function OID and the arguments of generate_series")
	}
	fn, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	for _, a := range args[1:] {
		if a == nil {
			return nil, nil
		}
	}
	args = args[1:]
	zeroStep := func() error { return pgerr.New(pgerr.InvalidParameterValue, "step size cannot equal zero") }
	switch int32(fn) {
	case pgoid.F_GENERATE_SERIES_INT4_INT4, pgoid.F_GENERATE_SERIES_INT4_INT4_INT4, pgoid.F_GENERATE_SERIES_INT8_INT8, pgoid.F_GENERATE_SERIES_INT8_INT8_INT8:
		kind := "l"
		if fn == pgoid.F_GENERATE_SERIES_INT4_INT4 || fn == pgoid.F_GENERATE_SERIES_INT4_INT4_INT4 {
			kind = "i"
		}
		start, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		stop, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		step := int64(1)
		if len(args) == 3 {
			if step, err = argInt(args, 2); err != nil {
				return nil, err
			}
		}
		if step == 0 {
			return nil, zeroStep()
		}
		return kind + "," + strconv.FormatInt(start, 10) + "," + strconv.FormatInt(stop, 10) + "," + strconv.FormatInt(step, 10), nil
	case pgoid.F_GENERATE_SERIES_NUMERIC_NUMERIC, pgoid.F_GENERATE_SERIES_NUMERIC_NUMERIC_NUMERIC:
		nums := make([]pgnum.Var, len(args))
		for i := range args {
			if nums[i], err = argNum(args, i); err != nil {
				return nil, err
			}
		}
		for i, what := range []string{"start value", "stop value", "step size"} {
			if i >= len(nums) {
				break
			}
			switch {
			case nums[i].IsNaN():
				return nil, pgerr.New(pgerr.InvalidParameterValue, "%s cannot be NaN", what)
			case nums[i].IsInf():
				return nil, pgerr.New(pgerr.InvalidParameterValue, "%s cannot be infinity", what)
			}
		}
		step := "1"
		if len(nums) == 3 {
			if pgnum.Cmp(nums[2], pgnum.FromInt64(0)) == 0 {
				return nil, zeroStep()
			}
			step = nums[2].String()
		}
		return "n," + nums[0].String() + "," + nums[1].String() + "," + step, nil
	case pgoid.F_GENERATE_SERIES_TIMESTAMP_TIMESTAMP_INTERVAL, pgoid.F_GENERATE_SERIES_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL,
		pgoid.F_GENERATE_SERIES_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL_TEXT:
		start, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		stop, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		span, err := argInterval(args, 2)
		if err != nil {
			return nil, err
		}
		zone := zoneOf(c)
		if len(args) == 4 {
			name, err := argString(args, 3)
			if err != nil {
				return nil, err
			}
			if zone, err = lookupTimezone(c, name); err != nil {
				return nil, err
			}
		}
		// lookup_timezone runs in the first call, before the step is looked at.
		switch {
		case intervalSign(span) == 0:
			return nil, zeroStep()
		case span.NotFinite():
			return nil, pgerr.New(pgerr.InvalidParameterValue, "step size cannot be infinite")
		}
		d := "," + strconv.FormatInt(start, 10) + "," + strconv.FormatInt(stop, 10) + "," + hex.EncodeToString(pgdt.IntervalSend(span))
		if fn == pgoid.F_GENERATE_SERIES_TIMESTAMP_TIMESTAMP_INTERVAL {
			return "t" + d, nil
		}
		return "z" + d + "," + zone.Name(), nil
	}
	return nil, badArgs(HelperSeries, "the OID of a generate_series function")
}

// A Series is the rest of one call of generate_series.
type Series interface {
	// Next gives the next value, ok false after the last.
	Next() (v driver.Value, ok bool, err error)
}

// NewSeries reads the descriptor that helper -57 gave.
func NewSeries(desc string) (Series, error) {
	f := strings.SplitN(desc, ",", 5)
	bad := func() (Series, error) {
		return nil, pgerr.New(pgerr.InternalError, "malformed generate_series descriptor %q", desc)
	}
	if len(f) < 4 {
		return bad()
	}
	switch f[0] {
	case "i", "l":
		cur, e1 := strconv.ParseInt(f[1], 10, 64)
		stop, e2 := strconv.ParseInt(f[2], 10, 64)
		step, e3 := strconv.ParseInt(f[3], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil {
			return bad()
		}
		s := &intSeries{cur: cur, stop: stop, step: step, lo: math.MinInt64, hi: math.MaxInt64}
		if f[0] == "i" {
			s.lo, s.hi = math.MinInt32, math.MaxInt32
		}
		return s, nil
	case "n":
		cur, e1 := pgnum.Parse(f[1])
		stop, e2 := pgnum.Parse(f[2])
		step, e3 := pgnum.Parse(f[3])
		if e1 != nil || e2 != nil || e3 != nil {
			return bad()
		}
		return &numSeries{cur: cur, stop: stop, step: step, up: pgnum.Cmp(step, pgnum.FromInt64(0)) > 0}, nil
	case "t", "z":
		cur, e1 := strconv.ParseInt(f[1], 10, 64)
		stop, e2 := strconv.ParseInt(f[2], 10, 64)
		b, e3 := hex.DecodeString(f[3])
		if e1 != nil || e2 != nil || e3 != nil || len(b) != 16 {
			return bad()
		}
		span, _ := pgdt.IntervalRecv(b, -1)
		s := &tsSeries{cur: cur, stop: stop, step: span, up: intervalSign(span) > 0}
		if f[0] == "z" {
			if len(f) != 5 {
				return bad()
			}
			zone, ok := pgdt.LookupZone(f[4])
			if !ok {
				return bad()
			}
			s.zone, s.tz = zone, true
		}
		return s, nil
	}
	return bad()
}

// intSeries is generate_series_step_int4 and _int8: the value after the last one that fits ends the series.
type intSeries struct {
	cur, stop, step int64
	lo, hi          int64 // the range of the type
	done            bool
}

func (s *intSeries) Next() (driver.Value, bool, error) {
	if s.done || (s.step > 0 && s.cur > s.stop) || (s.step < 0 && s.cur < s.stop) {
		return nil, false, nil
	}
	v := s.cur
	if next := v + s.step; (s.step > 0 && (next < v || next > s.hi)) || (s.step < 0 && (next > v || next < s.lo)) {
		s.done = true
	} else {
		s.cur = next
	}
	return v, true, nil
}

// numSeries is generate_series_step_numeric.
type numSeries struct {
	cur, stop, step pgnum.Var
	up              bool
}

func (s *numSeries) Next() (driver.Value, bool, error) {
	c := pgnum.Cmp(s.cur, s.stop)
	if (s.up && c > 0) || (!s.up && c < 0) {
		return nil, false, nil
	}
	v := s.cur.String()
	next, err := pgnum.Add(s.cur, s.step)
	if err != nil {
		return nil, false, err
	}
	s.cur = next
	return v, true, nil
}

// tsSeries is generate_series_timestamp and generate_series_timestamptz, which adds the interval in a zone.
type tsSeries struct {
	cur, stop int64
	step      pgdt.Interval
	up, tz    bool
	zone      *pgdt.Zone
}

func (s *tsSeries) Next() (driver.Value, bool, error) {
	if (s.up && s.cur > s.stop) || (!s.up && s.cur < s.stop) {
		return nil, false, nil
	}
	v := s.cur
	var err error
	if s.tz {
		s.cur, err = timestamptzPlIntervalInternal(v, s.step, s.zone)
	} else {
		s.cur, err = timestampPlInterval(v, s.step)
	}
	if err != nil {
		return nil, false, err
	}
	return v, true, nil
}
