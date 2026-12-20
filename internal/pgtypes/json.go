package pgtypes

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// A json value is stored as its text, as PostgreSQL stores it: the input text is kept as it is, with its white
// space and the order and repeats of its keys. It has no ordering and no equality operator.

func init() {
	register(&typ{
		oid: pgoid.JSONOID, name: "json", storage: "TEXT", cmp: None,
		// json_in (json.c:100)
		in: func(s string, _ int32, _ *Env) (Datum, error) {
			if err := pgjson.Validate(s); err != nil {
				return nil, err
			}
			return s, nil
		},
		// json_out (json.c:122)
		out: func(d Datum, _ *Env) (string, error) {
			s, ok := d.(string)
			if !ok {
				return "", badDatum("json", d)
			}
			return s, nil
		},
		// json_recv (json.c:155): the text of the message, checked as json_in does
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			b := m.rest()
			if err := verifyUTF8(b); err != nil {
				return nil, err
			}
			s := string(b)
			if err := pgjson.Validate(s); err != nil {
				return nil, err
			}
			return s, nil
		},
		// json_send (json.c:139)
		send: func(d Datum, _ *Env) ([]byte, error) {
			s, ok := d.(string)
			if !ok {
				return nil, badDatum("json", d)
			}
			return []byte(s), nil
		},
	})
	register(arrayType(pgoid.JSONARRAYOID, pgoid.JSONOID, "json[]"))
}

// JSONEncodeDateTime is JsonEncodeDateTime (json.c:319) for date, timestamp and timestamptz: the text as the
// output function prints it with DateStyle forced to XSD, which is ISO 8601 with a "T" between the date and the
// time and the zone as +hh:mm. d is the stored value.
func JSONEncodeDateTime(typid uint32, d Datum, e *Env) (string, error) {
	switch typid {
	case pgoid.DATEOID:
		date, err := dateDatum(d)
		if err != nil {
			return "", err
		}
		if date == pgdt.DateInfinity || date == pgdt.DateMinusInfinity {
			return pgdt.EncodeSpecialDate(date)
		}
		var tm pgdt.Tm
		tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(int(date) + pgdt.PostgresEpochJDate)
		return pgdt.EncodeDateOnly(&tm, pgdt.UseXSDDates, pgdt.DateOrderMDY), nil
	case pgoid.TIMESTAMPOID, pgoid.TIMESTAMPTZOID:
		dt, ok := d.(int64)
		if !ok {
			return "", badDatum(typeName(typid), d)
		}
		if dt == pgdt.TimestampInfinity || dt == pgdt.TimestampMinusInfinity {
			return pgdt.EncodeSpecialTimestamp(dt)
		}
		tz := typid == pgoid.TIMESTAMPTZOID
		var zone *pgdt.Zone
		if tz {
			zone = e.zone()
		}
		tm, fsec, ok := pgdt.Timestamp2Tm(dt, zone)
		if !ok {
			return "", pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range")
		}
		return pgdt.EncodeDateTime(&tm, fsec, tz, -tm.GmtOff, tm.Zone, pgdt.UseXSDDates, pgdt.DateOrderMDY), nil
	}
	return "", pgerr.New(pgerr.InternalError, "unknown jsonb value datetime type oid %d", typid)
}

// JSONEncodeDatetimeItem is JsonEncodeDateTime (json.c:319) for the datetime item of a jsonpath, which keeps a
// zone beside its value: the date, time, timetz, timestamp or timestamptz d as the text that the output function
// prints with DateStyle forced to XSD. tz is the zone of a timestamptz in seconds west of Greenwich, the zone
// that the item was made in, and not the zone of the session.
func JSONEncodeDatetimeItem(typid uint32, d Datum, tz int) (string, error) {
	switch typid {
	case pgoid.TIMEOID:
		t, ok := d.(int64)
		if !ok {
			return "", badDatum("time", d)
		}
		var tm pgdt.Tm
		fsec := pgdt.Time2Tm(t, &tm)
		return pgdt.EncodeTimeOnly(&tm, fsec, false, 0, pgdt.UseXSDDates), nil
	case pgoid.TIMETZOID:
		b, _ := d.([]byte)
		t, zone, ok := pgdt.TimeTzUnpack(b)
		if !ok {
			return "", badDatum("timetz", d)
		}
		var tm pgdt.Tm
		fsec := pgdt.Time2Tm(t, &tm)
		return pgdt.EncodeTimeOnly(&tm, fsec, true, int(zone), pgdt.UseXSDDates), nil
	case pgoid.TIMESTAMPTZOID:
		dt, ok := d.(int64)
		if !ok {
			return "", badDatum("timestamptz", d)
		}
		if dt == pgdt.TimestampInfinity || dt == pgdt.TimestampMinusInfinity {
			return pgdt.EncodeSpecialTimestamp(dt)
		}
		dt -= int64(tz) * pgdt.UsecsPerSec
		tm, fsec, ok := pgdt.Timestamp2Tm(dt, nil)
		if !ok {
			return "", pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range")
		}
		tm.Isdst = 1 // the zone is printed; timestamp2tm without a zone leaves -1
		return pgdt.EncodeDateTime(&tm, fsec, true, tz, "", pgdt.UseXSDDates, pgdt.DateOrderMDY), nil
	}
	return JSONEncodeDateTime(typid, d, nil)
}
