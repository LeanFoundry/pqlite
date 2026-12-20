package pgtypes

import (
	"encoding/binary"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	register(timeType())
	register(timetzType())
}

// timeIn is time_in (date.c:1439) and timetz_in (date.c:2338): the time of day in microseconds and, for
// timetz, the zone in seconds west of Greenwich, rounded to the precision of typmod.
func timeIn(str string, typmod int32, e *Env, tz bool) (time int64, zone int, err error) {
	datatype := "time"
	if tz {
		datatype = "time with time zone"
	}
	var r pgdt.DateTimeFields
	var extra pgdt.DateTimeErrorExtra
	field, ftype, dterr := pgdt.ParseDateTime(str, pgdt.MaxDateLen+1, pgdt.MaxDateFields)
	if dterr == 0 {
		r, dterr = pgdt.DecodeTimeOnly(field, ftype, e.dateTimeEnv(), tz, &extra)
	}
	if dterr != 0 {
		return 0, 0, pgdt.DateTimeParseError(dterr, &extra, str, datatype)
	}
	return pgdt.AdjustTimeForTypmod(pgdt.Time2T(r.Tm.Hour, r.Tm.Min, r.Tm.Sec, r.Fsec), typmod), r.Tz, nil
}

// timeDatum checks that d is the stored form of a time and reads it.
func timeDatum(d Datum) (int64, error) {
	v, ok := d.(int64)
	if !ok || v < 0 || v > pgdt.UsecsPerDay {
		return 0, badDatum("time", d)
	}
	return v, nil
}

// timetzDatum checks that d is the stored form of a timetz and reads it. The zone is not limited: AT TIME ZONE
// with an interval or a POSIX name and an input with DST modifiers store zones beyond 16 hours, which timetz_out
// prints and timetz_recv does not accept.
func timetzDatum(d Datum) (time int64, zone int32, err error) {
	b, _ := d.([]byte)
	time, zone, ok := pgdt.TimeTzUnpack(b)
	if !ok || time < 0 || time > pgdt.UsecsPerDay {
		return 0, 0, badDatum("timetz", d)
	}
	return time, zone, nil
}

// timeType stores a time as the microseconds since midnight, which sort as SQLite compares integers.
func timeType() *typ {
	return &typ{
		oid: pgoid.TIMEOID, name: "time without time zone", storage: "INTEGER", cmp: Native,
		in: func(s string, typmod int32, e *Env) (Datum, error) {
			t, _, err := timeIn(s, typmod, e, false)
			if err != nil {
				return nil, err
			}
			return t, nil
		},
		// time_out (date.c:1566)
		out: func(d Datum, e *Env) (string, error) {
			t, err := timeDatum(d)
			if err != nil {
				return "", err
			}
			var tm pgdt.Tm
			fsec := pgdt.Time2Tm(t, &tm)
			style, _ := e.dateStyle()
			return pgdt.EncodeTimeOnly(&tm, fsec, false, 0, style), nil
		},
		// time_recv (date.c:1586)
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			v, err := m.u64()
			if err != nil {
				return nil, err
			}
			if t := int64(v); t < 0 || t > pgdt.UsecsPerDay {
				return nil, pgdt.ErrTimeRange()
			}
			return pgdt.AdjustTimeForTypmod(int64(v), typmod), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			t, err := timeDatum(d)
			if err != nil {
				return nil, err
			}
			return binary.BigEndian.AppendUint64(nil, uint64(t)), nil
		},
	}
}

// timetzType stores a timetz as the 12 bytes of pgdt.TimeTzPack, which sort as timetz_cmp_internal does.
func timetzType() *typ {
	return &typ{
		oid: pgoid.TIMETZOID, name: "time with time zone", storage: "BLOB", cmp: Native,
		in: func(s string, typmod int32, e *Env) (Datum, error) {
			t, zone, err := timeIn(s, typmod, e, true)
			if err != nil {
				return nil, err
			}
			return pgdt.TimeTzPack(t, int32(zone)), nil
		},
		// timetz_out (date.c:2379)
		out: func(d Datum, e *Env) (string, error) {
			t, zone, err := timetzDatum(d)
			if err != nil {
				return "", err
			}
			var tm pgdt.Tm
			fsec := pgdt.Time2Tm(t, &tm)
			style, _ := e.dateStyle()
			return pgdt.EncodeTimeOnly(&tm, fsec, true, int(zone), style), nil
		},
		// timetz_recv (date.c:2400)
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			v, err := m.u64()
			if err != nil {
				return nil, err
			}
			if t := int64(v); t < 0 || t > pgdt.UsecsPerDay {
				return nil, pgdt.ErrTimeRange()
			}
			z, err := m.u32()
			if err != nil {
				return nil, err
			}
			// Check for sane GMT displacement; see notes in datatype/timestamp.h
			if zone := int32(z); zone <= -pgdt.TzDispLimit || zone >= pgdt.TzDispLimit {
				return nil, pgdt.ErrTimeZoneDisplacement()
			}
			return pgdt.TimeTzPack(pgdt.AdjustTimeForTypmod(int64(v), typmod), int32(z)), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			t, zone, err := timetzDatum(d)
			if err != nil {
				return nil, err
			}
			b := binary.BigEndian.AppendUint64(nil, uint64(t))
			return binary.BigEndian.AppendUint32(b, uint32(zone)), nil
		},
	}
}
