package pgfmt

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// DatetimeKind is the type of the value that ParseDatetime makes.
type DatetimeKind uint8

const (
	DatetimeDate DatetimeKind = iota + 1
	DatetimeTime
	DatetimeTimeTz
	DatetimeTimestamp
	DatetimeTimestampTz
)

// Datetime is the result of ParseDatetime. Value is the days since 2000-01-01 of a date, the microseconds since
// midnight of a time and a timetz, and the microseconds since 2000-01-01 of a timestamp and a timestamptz. Tz is
// the offset of a timetz or a timestamptz in seconds west of Greenwich, as PostgreSQL keeps it.
type Datetime struct {
	Kind  DatetimeKind
	Value int64
	Tz    int
}

// ParseDatetime is parse_datetime (formatting.c:4331) on the nodes of a format that ParseDatetimeFormat made: the
// type of the result follows the date, time and zone patterns of the format. strict is the standard mode of the
// format. Every error is one that PostgreSQL gives to an error context if there is one.
func ParseDatetime(dateTxt string, format []FormatNode, strict bool, session *pgdt.Zone, abbrevs string) (Datetime, error) {
	tm, fsec, ftz, fprec, flags, err := DoToTimestampNodes(dateTxt, format, strict, session, abbrevs)
	if err != nil {
		return Datetime{}, err
	}
	typmod := int32(-1) // fractional part precision
	if fprec != 0 {
		typmod = int32(fprec)
	}

	switch {
	case flags&DCH_DATED != 0 && flags&DCH_TIMED != 0 && flags&DCH_ZONED != 0:
		if !ftz.HasTZ {
			// Time zone is present in format string, but not in input string. Assuming do_to_timestamp()
			// triggers no error this should be possible only in non-strict case.
			return Datetime{}, pgerr.New(pgerr.InvalidDatetimeFormat, "missing time zone in input string for type timestamptz")
		}
		tz := ftz.GMTOffset
		result, ok := pgdt.Tm2Timestamp(&tm, fsec, &tz)
		if !ok {
			return Datetime{}, pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamptz out of range")
		}
		result, perr := pgdt.AdjustTimestampForTypmod(result, typmod)
		if perr != nil {
			return Datetime{}, perr
		}
		return Datetime{Kind: DatetimeTimestampTz, Value: result, Tz: tz}, nil

	case flags&DCH_DATED != 0 && flags&DCH_TIMED != 0:
		result, ok := pgdt.Tm2Timestamp(&tm, fsec, nil)
		if !ok {
			return Datetime{}, pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamp out of range")
		}
		result, perr := pgdt.AdjustTimestampForTypmod(result, typmod)
		if perr != nil {
			return Datetime{}, perr
		}
		return Datetime{Kind: DatetimeTimestamp, Value: result}, nil

	case flags&DCH_DATED != 0 && flags&DCH_ZONED != 0:
		return Datetime{}, pgerr.New(pgerr.InvalidDatetimeFormat, "datetime format is zoned but not timed")

	case flags&DCH_DATED != 0:
		// Prevent overflow in Julian-day routines
		if !pgdt.IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
			return Datetime{}, pgerr.New(pgerr.DatetimeValueOutOfRange, `date out of range: "%s"`, dateTxt)
		}
		result := int32(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate)
		// Now check for just-out-of-range dates
		if !pgdt.IsValidDate(result) {
			return Datetime{}, pgerr.New(pgerr.DatetimeValueOutOfRange, `date out of range: "%s"`, dateTxt)
		}
		return Datetime{Kind: DatetimeDate, Value: int64(result)}, nil

	case flags&DCH_TIMED != 0 && flags&DCH_ZONED != 0:
		if !ftz.HasTZ {
			return Datetime{}, pgerr.New(pgerr.InvalidDatetimeFormat, "missing time zone in input string for type timetz")
		}
		// tm2timetz
		t := pgdt.Time2T(tm.Hour, tm.Min, tm.Sec, fsec)
		return Datetime{Kind: DatetimeTimeTz, Value: pgdt.AdjustTimeForTypmod(t, typmod), Tz: ftz.GMTOffset}, nil

	case flags&DCH_TIMED != 0:
		// tm2time
		t := pgdt.Time2T(tm.Hour, tm.Min, tm.Sec, fsec)
		return Datetime{Kind: DatetimeTime, Value: pgdt.AdjustTimeForTypmod(t, typmod)}, nil
	}
	return Datetime{}, pgerr.New(pgerr.InvalidDatetimeFormat, "datetime format is not dated and not timed")
}
