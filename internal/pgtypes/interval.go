package pgtypes

import (
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() { register(intervalType()) }

func (e *Env) intervalStyle() int {
	if e == nil {
		return pgdt.IntstylePostgres
	}
	return pgdt.IntervalStyleOf(e.IntervalStyle)
}

// intervalDatum checks that d is the stored form of an interval, the 16 bytes of interval_send, and reads it.
func intervalDatum(d Datum) (pgdt.Interval, error) {
	b, ok := d.([]byte)
	if !ok || len(b) != 16 {
		return pgdt.Interval{}, badDatum("interval", d)
	}
	span, _ := pgdt.IntervalRecv(b, -1)
	return span, nil
}

// intervalType stores an interval as the 16 bytes that interval_send writes (the time, days and months of
// struct Interval, big-endian), so that send and recv copy them. SQLite cannot order those bytes as
// interval_cmp does, which compares the months and days as 30 and 1 day of 24 hours: the Key is
// the 128-bit span (S2).
func intervalType() *typ {
	return &typ{
		oid: pgoid.INTERVALOID, name: "interval", storage: "BLOB", cmp: Key,
		// interval_in (timestamp.c:891)
		in: func(s string, typmod int32, e *Env) (Datum, error) {
			span, perr := pgdt.IntervalIn(s, typmod, e.intervalStyle())
			if perr != nil {
				return nil, perr
			}
			return pgdt.IntervalSend(span), nil
		},
		// interval_out (timestamp.c:973)
		out: func(d Datum, e *Env) (string, error) {
			span, err := intervalDatum(d)
			if err != nil {
				return "", err
			}
			return pgdt.IntervalOut(span, e.intervalStyle()), nil
		},
		// interval_recv (timestamp.c:997)
		recv: func(m *msgBuf, typmod int32, _ *Env) (Datum, error) {
			b, err := m.bytes(16)
			if err != nil {
				return nil, err
			}
			span, perr := pgdt.IntervalRecv(b, typmod)
			if perr != nil {
				return nil, perr
			}
			return pgdt.IntervalSend(span), nil
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			span, err := intervalDatum(d)
			if err != nil {
				return nil, err
			}
			return pgdt.IntervalSend(span), nil
		},
		key: func(d Datum) ([]byte, error) {
			span, err := intervalDatum(d)
			if err != nil {
				return nil, err
			}
			return pgdt.IntervalKey(span), nil
		},
	}
}
