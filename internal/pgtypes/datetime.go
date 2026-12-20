package pgtypes

import (
	"encoding/binary"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	register(dateType())
	register(timestampType(pgoid.TIMESTAMPOID, "timestamp without time zone", "timestamp", false))
	register(timestampType(pgoid.TIMESTAMPTZOID, "timestamp with time zone", "timestamptz", true))
}

// The settings that the date and time functions read, with the defaults of a nil or empty Env.
func (e *Env) dateStyle() (style, order int) {
	if e == nil {
		return pgdt.UseISODates, pgdt.DateOrderMDY
	}
	return pgdt.DateStyleOf(e.DateStyle)
}

func (e *Env) zone() *pgdt.Zone {
	if e == nil || e.Zone == nil {
		return pgdt.UTC
	}
	return e.Zone
}

// dateTimeEnv is what DecodeDateTime reads from the session.
func (e *Env) dateTimeEnv() *pgdt.DateTimeEnv {
	_, order := e.dateStyle()
	env := &pgdt.DateTimeEnv{DateOrder: order, Zone: e.zone()}
	if e != nil {
		env.Abbrevs, env.Clock = e.Abbrevs, e.Clock
	}
	return env
}

// pgErr turns the *pgerr.Error of pgdt into an error that is nil when it is.
func pgErr(e *pgerr.Error) error {
	if e == nil {
		return nil
	}
	return e
}

// parseDateTime is the ParseDateTime and DecodeDateTime calls that date_in, timestamp_in and
// timestamptz_in share (date.c:131, timestamp.c:187, timestamp.c:439). buflen is the size of the work
// buffer that the C function has, which limits the length of the text.
func parseDateTime(str, datatype string, buflen int, e *Env) (pgdt.DateTimeFields, error) {
	var r pgdt.DateTimeFields
	var extra pgdt.DateTimeErrorExtra
	field, ftype, dterr := pgdt.ParseDateTime(str, buflen, pgdt.MaxDateFields)
	if dterr == 0 {
		r, dterr = pgdt.DecodeDateTime(field, ftype, e.dateTimeEnv(), &extra)
	}
	if dterr != 0 {
		return r, pgdt.DateTimeParseError(dterr, &extra, str, datatype)
	}
	return r, nil
}

// DateIn is date_in (date.c:114): the stored value of a date, in days since 2000-01-01.
func DateIn(str string, e *Env) (int64, error) {
	r, err := parseDateTime(str, "date", pgdt.MaxDateLen+1, e)
	if err != nil {
		return 0, err
	}
	tm := &r.Tm
	switch r.Dtype {
	case pgdt.DtkDate:
	case pgdt.DtkEpoch:
		tm.Year, tm.Mon, tm.Mday = 1970, 1, 1 // GetEpochTime
	case pgdt.DtkLate:
		return pgdt.DateInfinity, nil
	case pgdt.DtkEarly:
		return pgdt.DateMinusInfinity, nil
	default:
		return 0, pgdt.DateTimeParseError(pgdt.DtErrBadFormat, &pgdt.DateTimeErrorExtra{}, str, "date")
	}
	// Prevent overflow in Julian-day routines
	if !pgdt.IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		return 0, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range: \"%s\"", str)
	}
	date := int32(pgdt.Date2J(tm.Year, tm.Mon, tm.Mday) - pgdt.PostgresEpochJDate)
	// Now check for just-out-of-range dates
	if !pgdt.IsValidDate(date) {
		return 0, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range: \"%s\"", str)
	}
	return int64(date), nil
}

// timestampIn is timestamp_in (timestamp.c:166) and timestamptz_in (timestamp.c:418): the stored value in
// microseconds since 2000-01-01, rounded to the precision of typmod.
func timestampIn(str string, typmod int32, e *Env, tz bool) (int64, error) {
	datatype, name := "timestamp", "timestamp"
	if tz {
		datatype, name = "timestamp with time zone", "timestamptz"
	}
	r, err := parseDateTime(str, datatype, pgdt.MaxDateLen+pgdt.MaxDateFields, e)
	if err != nil {
		return 0, err
	}
	var result int64
	switch r.Dtype {
	case pgdt.DtkDate:
		var west *int
		if tz {
			west = &r.Tz
		}
		var ok bool
		if result, ok = pgdt.Tm2Timestamp(&r.Tm, r.Fsec, west); !ok {
			return 0, pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range: \"%s\"", str)
		}
	case pgdt.DtkEpoch:
		result = -(pgdt.PostgresEpochJDate - pgdt.UnixEpochJDate) * pgdt.UsecsPerDay // SetEpochTimestamp
	case pgdt.DtkLate:
		result = pgdt.TimestampInfinity
	case pgdt.DtkEarly:
		result = pgdt.TimestampMinusInfinity
	default:
		return 0, pgerr.New(pgerr.InternalError, "unexpected dtype %d while parsing %s \"%s\"", r.Dtype, name, str)
	}
	result, perr := pgdt.AdjustTimestampForTypmod(result, typmod)
	return result, pgErr(perr)
}

// dateDatum checks that d is the stored form of a date.
func dateDatum(d Datum) (int32, error) {
	v, ok := d.(int64)
	if !ok || v < math.MinInt32 || v > math.MaxInt32 {
		return 0, badDatum("date", d)
	}
	return int32(v), nil
}

// dateType stores a date as the days since 2000-01-01, which sort as SQLite compares integers.
// The infinities are the ends of the int32 range, as in PostgreSQL.
func dateType() *typ {
	return &typ{
		oid: pgoid.DATEOID, name: "date", storage: "INTEGER", cmp: Native,
		in: func(s string, _ int32, e *Env) (Datum, error) {
			d, err := DateIn(s, e)
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		// date_out (date.c:185)
		out: func(d Datum, e *Env) (string, error) {
			date, err := dateDatum(d)
			if err != nil {
				return "", err
			}
			if date == pgdt.DateInfinity || date == pgdt.DateMinusInfinity {
				return pgdt.EncodeSpecialDate(date)
			}
			var tm pgdt.Tm
			tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(int(date) + pgdt.PostgresEpochJDate)
			style, order := e.dateStyle()
			return pgdt.EncodeDateOnly(&tm, style, order), nil
		},
		// date_recv (date.c:210)
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			v, err := m.u32()
			if err != nil {
				return nil, err
			}
			date := int32(v)
			// Limit to the same range that date_in() accepts.
			if date != pgdt.DateInfinity && date != pgdt.DateMinusInfinity && !pgdt.IsValidDate(date) {
				return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range")
			}
			return int64(date), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			date, err := dateDatum(d)
			if err != nil {
				return nil, err
			}
			return binary.BigEndian.AppendUint32(nil, uint32(date)), nil
		},
	}
}

// timestampType is timestamp or timestamptz, stored as microseconds since 2000-01-01 UTC. The
// infinities are the ends of the int64 range, as in PostgreSQL.
func timestampType(oid uint32, long, name string, tz bool) *typ {
	datum := func(d Datum) (int64, error) {
		v, ok := d.(int64)
		if !ok {
			return 0, badDatum(name, d)
		}
		return v, nil
	}
	return &typ{
		oid: oid, name: long, storage: "INTEGER", cmp: Native,
		in: func(s string, typmod int32, e *Env) (Datum, error) {
			v, err := timestampIn(s, typmod, e, tz)
			if err != nil {
				return nil, err
			}
			return v, nil
		},
		// timestamp_out (timestamp.c:234) and timestamptz_out (timestamp.c:776)
		out: func(d Datum, e *Env) (string, error) {
			dt, err := datum(d)
			if err != nil {
				return "", err
			}
			if dt == pgdt.TimestampInfinity || dt == pgdt.TimestampMinusInfinity {
				return pgdt.EncodeSpecialTimestamp(dt)
			}
			var zone *pgdt.Zone
			if tz {
				zone = e.zone()
			}
			tm, fsec, ok := pgdt.Timestamp2Tm(dt, zone)
			if !ok {
				return "", pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range")
			}
			style, order := e.dateStyle()
			return pgdt.EncodeDateTime(&tm, fsec, tz, -tm.GmtOff, tm.Zone, style, order), nil
		},
		// timestamp_recv (timestamp.c:260) and timestamptz_recv (timestamp.c:804)
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			v, err := m.u64()
			if err != nil {
				return nil, err
			}
			dt := int64(v)
			// range check: see if timestamp_out would like it
			if dt != pgdt.TimestampInfinity && dt != pgdt.TimestampMinusInfinity {
				if _, _, ok := pgdt.Timestamp2Tm(dt, nil); !ok || !pgdt.IsValidTimestamp(dt) {
					return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range")
				}
			}
			dt, perr := pgdt.AdjustTimestampForTypmod(dt, typmod)
			return dt, pgErr(perr)
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			dt, err := datum(d)
			if err != nil {
				return nil, err
			}
			return binary.BigEndian.AppendUint64(nil, uint64(dt)), nil
		},
	}
}
