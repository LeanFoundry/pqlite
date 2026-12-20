package pgfunc

import (
	"bytes"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func callUUID(t *testing.T, oid int32, args ...pgtypes.Datum) pgtypes.Datum {
	t.Helper()
	d, ok, err := (&Ctx{Env: pgtypes.DefaultEnv()}).Call(uint32(oid), 0, args)
	if !ok || err != nil {
		t.Fatalf("function %d: ok %v, %v", oid, ok, err)
	}
	return d
}

func uuidOf(t *testing.T, s string) []byte {
	t.Helper()
	ty, _ := pgtypes.Lookup(pgoid.UUIDOID)
	d, err := ty.In(s, -1, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d.([]byte)
}

// TestAscendingNs: get_real_time_ns_ascending never returns less than SUBMS_MINIMAL_STEP_NS above its last result,
// even when the clock stands still or goes back, and follows a clock that runs ahead.
func TestAscendingNs(t *testing.T) {
	const base = int64(1_700_000_000_000_000_000)
	previousNs = 0
	first := ascendingNs(base)
	if first != base {
		t.Fatalf("first call: %d, want %d", first, base)
	}
	for _, now := range []int64{base, base, base - 1_000_000, base + 10, base + 2*submsMinimalStepNs} {
		got := ascendingNs(now)
		if got < first+submsMinimalStepNs {
			t.Errorf("clock %d: %d is not %d above the last result %d", now, got, submsMinimalStepNs, first)
		}
		first = got
	}
	if got := ascendingNs(base + 1_000_000_000); got != base+1_000_000_000 {
		t.Errorf("a clock far ahead: %d", got)
	}
}

// TestUUIDv7Layout: the bytes of generate_uuidv7 for a known time.
func TestUUIDv7Layout(t *testing.T) {
	d, err := generateUUIDv7(0x017f22e279b0, 500000) // half a millisecond is 2048 of 4096
	if err != nil {
		t.Fatal(err)
	}
	u := d.([]byte)
	if want := []byte{0x01, 0x7f, 0x22, 0xe2, 0x79, 0xb0, 0x78, 0x00}; !bytes.Equal(u[:8], want) {
		t.Errorf("time bytes %x, want %x", u[:8], want)
	}
	if u[8]&0xc0 != 0x80 {
		t.Errorf("variant bits of %x", u[8])
	}
	// The largest fraction is 4095 of 4096.
	d, _ = generateUUIDv7(0, 999999)
	if u = d.([]byte); u[6] != 0x7f || u[7] != 0xff {
		t.Errorf("fraction bytes %x %x, want 7f ff", u[6], u[7])
	}
}

// TestUUIDv7Monotonic: the uuidv7() values of one backend ascend, as bytes and so as uuid order, however fast they are asked for.
func TestUUIDv7Monotonic(t *testing.T) {
	var prev []byte
	for i := 0; i < 20000; i++ {
		u := callUUID(t, pgoid.F_UUIDV7_).([]byte)
		if prev != nil && bytes.Compare(prev, u) >= 0 {
			t.Fatalf("call %d: %x is not above %x", i, u, prev)
		}
		prev = u
	}
	// The value with an interval shares the counter: its fraction is the one of the clock that ascends.
	a := callUUID(t, pgoid.F_UUIDV7_INTERVAL, pgdt.IntervalSend(pgdt.Interval{})).([]byte)
	b := callUUID(t, pgoid.F_UUIDV7_INTERVAL, pgdt.IntervalSend(pgdt.Interval{})).([]byte)
	if bytes.Compare(a, b) >= 0 {
		t.Errorf("uuidv7(interval '0'): %x is not above %x", b, a)
	}
}

// TestUUIDv7Interval: the time of the value is the clock moved by the interval, with the errors of uuidv7_interval.
func TestUUIDv7Interval(t *testing.T) {
	hour := pgdt.IntervalSend(pgdt.Interval{Time: pgdt.UsecsPerHour})
	before := time.Now().Add(time.Hour).UnixMicro()
	ts := callUUID(t, pgoid.F_UUID_EXTRACT_TIMESTAMP, callUUID(t, pgoid.F_UUIDV7_INTERVAL, hour)).(int64)
	after := time.Now().Add(time.Hour).UnixMicro()
	// The value has the time in milliseconds, and the counter of TestUUIDv7Monotonic may be a few milliseconds ahead of the clock.
	if us := ts + pgUnixEpochOffsetUs; us < before-1000 || us > after+20000 {
		t.Errorf("uuidv7(interval '1 hour') has the time %d, want %d to %d", us, before-1000, after+20000)
	}
	ctx := &Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		span pgdt.Interval
		msg  string
	}{
		{pgdt.IntervalNoEnd, "interval out of range for UUID version 7"},
		{pgdt.IntervalNoBegin, "interval out of range for UUID version 7"},
		{pgdt.Interval{Month: -12 * 60}, "timestamp out of range for UUID version 7"},
		{pgdt.Interval{Month: 12 * 9000}, "timestamp out of range for UUID version 7"},
	} {
		_, _, err := ctx.Call(pgoid.F_UUIDV7_INTERVAL, 0, []pgtypes.Datum{pgdt.IntervalSend(c.span)})
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.DatetimeValueOutOfRange || pe.Message != c.msg || pe.Detail == "" {
			t.Errorf("uuidv7(%+v): %v, want 22008 %q with a detail", c.span, err, c.msg)
		}
	}
}

// TestUUIDExtract: the version and the time that uuid_extract_version and uuid_extract_timestamp read.
func TestUUIDExtract(t *testing.T) {
	const unixOffsetUs = int64(946684800) * 1000000 // 1970-01-01 to 2000-01-01
	for _, c := range []struct {
		uuid    string
		version pgtypes.Datum
		ts      pgtypes.Datum
	}{
		{"c232ab00-9414-11ec-b3c8-9f6bdeced846", int64(1), int64(1645557742)*1000000 - unixOffsetUs}, // RFC 9562 A.1
		{"017f22e2-79b0-7cc3-98c4-dc0c0c07398f", int64(7), int64(0x017f22e279b0)*1000 - unixOffsetUs},
		{"a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", int64(4), nil},
		{"00000000-0000-0000-8000-000000000000", int64(0), nil},
		{"ffffffff-ffff-ffff-bfff-ffffffffffff", int64(15), nil},
		{"c232ab00-9414-11ec-c3c8-9f6bdeced846", nil, nil},                                   // variant 110
		{"017f22e2-79b0-7cc3-48c4-dc0c0c07398f", nil, nil},                                   // variant 010
		{"00000000-0000-1000-8000-000000000000", int64(1), int64(-152384 * 86400 * 1000000)}, // the Gregorian epoch, 1582-10-15
	} {
		u := uuidOf(t, c.uuid)
		if got := callUUID(t, pgoid.F_UUID_EXTRACT_VERSION, u); got != c.version {
			t.Errorf("uuid_extract_version(%s) = %v, want %v", c.uuid, got, c.version)
		}
		if got := callUUID(t, pgoid.F_UUID_EXTRACT_TIMESTAMP, u); got != c.ts {
			t.Errorf("uuid_extract_timestamp(%s) = %v, want %v", c.uuid, got, c.ts)
		}
	}
}
