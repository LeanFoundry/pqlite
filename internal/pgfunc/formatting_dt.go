package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfmt"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// to_char of a timestamp, a timestamptz and an interval, and to_timestamp and to_date, from formatting.c of
// PostgreSQL 18.7. A text argument is a string, a timestamp, a timestamptz and a date an int64, an interval the
// 16 bytes of interval_send. The parsing and the formatting are in package pgfmt.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_TO_CHAR_TIMESTAMP_TEXT, timestampToChar},     // timestamp_to_char, formatting.c:4126
		{pgoid.F_TO_CHAR_TIMESTAMPTZ_TEXT, timestamptzToChar}, // timestamptz_to_char, formatting.c:4161
		{pgoid.F_TO_CHAR_INTERVAL_TEXT, intervalToChar},       // interval_to_char, formatting.c:4202
		{pgoid.F_TO_TIMESTAMP_TEXT_TEXT, toTimestampText},     // to_timestamp, formatting.c:4244
		{pgoid.F_TO_DATE, toDateText},                         // to_date, formatting.c:4283
	} {
		Register(r.oid, r.f)
	}
}

func timestampToChar(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return timestampToCharIn(args, nil)
}

func timestamptzToChar(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return timestampToCharIn(args, zoneOf(c))
}

// timestampToCharIn is timestamp_to_char and timestamptz_to_char: with a zone the fields are those of the
// local time and the zone patterns are filled. An empty format and an infinite timestamp give NULL.
func timestampToCharIn(args []pgtypes.Datum, zone *pgdt.Zone) (pgtypes.Datum, error) {
	dt, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	fmt, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	if len(fmt) == 0 || dt == pgdt.TimestampInfinity || dt == pgdt.TimestampMinusInfinity {
		return nil, nil
	}
	tt, fsec, ok := pgdt.Timestamp2Tm(dt, zone)
	if !ok {
		return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range")
	}
	res, err := pgfmt.TimestampToChar(tt, fsec, fmt)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func intervalToChar(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	span, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	fmt, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	if len(fmt) == 0 || span.NotFinite() {
		return nil, nil
	}
	res, err := pgfmt.IntervalToChar(span, fmt)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// doToTimestamp is do_to_timestamp (formatting.c:4557) in the session of c.
func doToTimestamp(c *Ctx, args []pgtypes.Datum) (dateTxt string, tm pgdt.Tm, fsec int64, tz pgfmt.FmtTz, fprec int, err error) {
	dateTxt, err = argStr(args, 0)
	if err != nil {
		return
	}
	fmt, err := argStr(args, 1)
	if err != nil {
		return
	}
	abbrevs := ""
	if c != nil && c.Env != nil {
		abbrevs = c.Env.Abbrevs
	}
	tm, fsec, tz, fprec, err = pgfmt.DoToTimestamp(dateTxt, fmt, zoneOf(c), abbrevs)
	return
}

func toTimestampText(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	_, tm, fsec, tz, fprec, err := doToTimestamp(c, args)
	if err != nil {
		return nil, err
	}

	// Use the specified time zone, if any.
	var west int
	if tz.HasTZ {
		west = tz.GMTOffset
	} else {
		west, _ = zoneOf(c).DetermineOffset(&tm)
	}

	result, ok := pgdt.Tm2Timestamp(&tm, fsec, &west)
	if !ok {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamp out of range")
	}

	// Use the specified fractional precision, if any.
	if fprec != 0 {
		var perr *pgerr.Error
		if result, perr = pgdt.AdjustTimestampForTypmod(result, int32(fprec)); perr != nil {
			return nil, perr
		}
	}
	return result, nil
}

func toDateText(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	dateTxt, tm, _, _, _, err := doToTimestamp(c, args)
	if err != nil {
		return nil, err
	}

	// Prevent overflow in Julian-day routines
	if !pgdt.IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, `date out of range: "%s"`, dateTxt)
	}

	result := int32(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate)

	// Now check for just-out-of-range dates
	if !pgdt.IsValidDate(result) {
		return nil, pgerr.New(pgerr.DatetimeValueOutOfRange, `date out of range: "%s"`, dateTxt)
	}
	return int64(result), nil
}
