package pgfunc

import (
	"bytes"
	"crypto/rand"
	"sync"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The functions of uuid.c of PostgreSQL 18.7. A uuid is the []byte Datum of its 16 bytes.

const (
	nsPerMs = 1000000
	nsPerUs = 1000
	usPerMs = 1000

	// PG_UNIX_EPOCH_OFFSET_US: subtract it from Unix-epoch microseconds to get a timestamptz.
	pgUnixEpochOffsetUs = (pgdt.PostgresEpochJDate - pgdt.UnixEpochJDate) * pgdt.SecsPerDay * pgdt.UsecsPerSec

	// The timestamps that uuidv7 can hold in its 48-bit millisecond field, in microseconds since 2000-01-01.
	uuidv7MinTimestamp = -pgUnixEpochOffsetUs
	uuidv7MaxTimestamp = ((int64(1)<<48)-1)*usPerMs - pgUnixEpochOffsetUs

	// SUBMS_BITS and SUBMS_MINIMAL_STEP_NS for a platform with nanosecond clocks (SUBMS_MINIMAL_STEP_BITS is 12).
	submsBits          = 12
	submsMinimalStepNs = nsPerMs/(1<<submsBits) + 1

	// GREGORIAN_EPOCH_JDATE: date2j(1582, 10, 15).
	gregorianEpochJDate = 2299161
)

func init() {
	registerOrder([6]int32{pgoid.F_UUID_EQ, pgoid.F_UUID_NE, pgoid.F_UUID_LT, pgoid.F_UUID_LE, pgoid.F_UUID_GT, pgoid.F_UUID_GE}, uuidOrder)
	Register(pgoid.F_GEN_RANDOM_UUID, genRandomUUID)                               // gen_random_uuid, uuid.c:545
	Register(pgoid.F_UUIDV4, genRandomUUID)                                        // uuidv4: the same C function in pg_proc.dat (prosrc gen_random_uuid)
	Register(pgoid.F_UUIDV7_, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { // uuidv7, uuid.c:676
		ns := realTimeNsAscending()
		return generateUUIDv7(uint64(ns/nsPerMs), uint32(ns%nsPerMs))
	})
	Register(pgoid.F_UUIDV7_INTERVAL, uuidv7Interval)
	Register(pgoid.F_UUID_EXTRACT_TIMESTAMP, uuidExtractTimestamp)
	Register(pgoid.F_UUID_EXTRACT_VERSION, uuidExtractVersion)
}

func uuidOrder(args []pgtypes.Datum) (int, error) {
	a, err := argUUID(args, 0)
	if err != nil {
		return 0, err
	}
	b, err := argUUID(args, 1)
	if err != nil {
		return 0, err
	}
	return bytes.Compare(a, b), nil
}

// argUUID returns args[i] as a uuid; any other Go type is a caller's bug.
func argUUID(args []pgtypes.Datum, i int) ([]byte, error) {
	v, ok := args[i].([]byte)
	if !ok || len(v) != pgtypes.UUIDLen {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T %v, not a uuid", i+1, args[i], args[i])
	}
	return v, nil
}

// strongRandom is pg_strong_random.
func strongRandom(b []byte) error {
	if _, err := rand.Read(b); err != nil {
		return pgerr.New(pgerr.InternalError, "could not generate random values")
	}
	return nil
}

// uuidSetVersion is uuid_set_version (uuid.c:529): the version in the top four bits of byte 6 and the variant 10 in the top two of byte 8.
func uuidSetVersion(u []byte, version byte) {
	u[6] = u[6]&0x0f | version<<4
	u[8] = u[8]&0x3f | 0x80
}

// genRandomUUID is gen_random_uuid (uuid.c:545): version 4, every other bit random.
func genRandomUUID(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) {
	u := make([]byte, pgtypes.UUIDLen)
	if err := strongRandom(u); err != nil {
		return nil, err
	}
	uuidSetVersion(u, 4)
	return u, nil
}

// previousNs is the static previous_ns of get_real_time_ns_ascending. PostgreSQL keeps one per backend; here it is
// one per process, which keeps the values of every session ascending.
var (
	previousNsMu sync.Mutex
	previousNs   int64
)

// realTimeNsAscending is get_real_time_ns_ascending (uuid.c:569): the time of CLOCK_REALTIME in nanoseconds since the
// Unix epoch, at least submsMinimalStepNs above the value that it returned last.
func realTimeNsAscending() int64 {
	return ascendingNs(time.Now().UnixNano())
}

func ascendingNs(ns int64) int64 {
	previousNsMu.Lock()
	defer previousNsMu.Unlock()
	if previousNs+submsMinimalStepNs >= ns {
		ns = previousNs + submsMinimalStepNs
	}
	previousNs = ns
	return ns
}

// generateUUIDv7 is generate_uuidv7 (uuid.c:622): unixTsMs milliseconds since the Unix epoch, then subMs nanoseconds of
// the millisecond as a 12-bit fraction, then random bits.
func generateUUIDv7(unixTsMs uint64, subMs uint32) (pgtypes.Datum, error) {
	u := make([]byte, pgtypes.UUIDLen)
	u[0] = byte(unixTsMs >> 40)
	u[1] = byte(unixTsMs >> 32)
	u[2] = byte(unixTsMs >> 24)
	u[3] = byte(unixTsMs >> 16)
	u[4] = byte(unixTsMs >> 8)
	u[5] = byte(unixTsMs)
	increasedClockPrecision := uint32(uint64(subMs) * (1 << submsBits) / nsPerMs)
	u[6] = byte(increasedClockPrecision >> 8)
	u[7] = byte(increasedClockPrecision)
	if err := strongRandom(u[8:]); err != nil {
		return nil, err
	}
	uuidSetVersion(u, 7)
	return u, nil
}

// uuidv7Interval is uuidv7_interval (uuid.c:688): uuidv7 with the time moved by an interval.
func uuidv7Interval(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	shift, err := argInterval(args, 0)
	if err != nil {
		return nil, err
	}
	ns := realTimeNsAscending()
	if shift.NotFinite() {
		e := pgerr.New(pgerr.DatetimeValueOutOfRange, "interval out of range for UUID version 7")
		e.Detail = "UUID version 7 does not support infinite intervals."
		return nil, e
	}
	ts, err := timestamptzPlIntervalInternal(ns/nsPerUs-pgUnixEpochOffsetUs, shift, zoneOf(c))
	if err != nil {
		return nil, err
	}
	if ts < uuidv7MinTimestamp || ts > uuidv7MaxTimestamp {
		e := pgerr.New(pgerr.DatetimeValueOutOfRange, "timestamp out of range for UUID version 7")
		e.Detail = "UUID version 7 supports timestamps from 1970-01-01 to approximately year 10889."
		return nil, e
	}
	us := ts + pgUnixEpochOffsetUs
	return generateUUIDv7(uint64(us/usPerMs), uint32((us%usPerMs)*nsPerUs+ns%nsPerUs))
}

// uuidExtractTimestamp is uuid_extract_timestamp (uuid.c:749): the time of a version 1 or 7 uuid of the RFC 9562 variant, NULL for any other.
func uuidExtractTimestamp(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	u, err := argUUID(args, 0)
	if err != nil {
		return nil, err
	}
	if u[8]&0xc0 != 0x80 {
		return nil, nil
	}
	switch u[6] >> 4 {
	case 1:
		tms := uint64(u[0])<<24 + uint64(u[1])<<16 + uint64(u[2])<<8 + uint64(u[3]) +
			uint64(u[4])<<40 + uint64(u[5])<<32 + uint64(u[6]&0xf)<<56 + uint64(u[7])<<48
		// 100-ns intervals to microseconds, then from the Gregorian to the PostgreSQL epoch; the C code does the
		// subtraction in uint64, which wraps as int64 does.
		return int64(tms/10) - int64(pgdt.PostgresEpochJDate-gregorianEpochJDate)*pgdt.SecsPerDay*pgdt.UsecsPerSec, nil
	case 7:
		tms := uint64(u[5]) + uint64(u[4])<<8 + uint64(u[3])<<16 + uint64(u[2])<<24 + uint64(u[1])<<32 + uint64(u[0])<<40
		return int64(tms*usPerMs) - pgUnixEpochOffsetUs, nil
	}
	return nil, nil
}

// uuidExtractVersion is uuid_extract_version (uuid.c:804): the version of a uuid of the RFC 9562 variant, NULL for any other.
func uuidExtractVersion(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	u, err := argUUID(args, 0)
	if err != nil {
		return nil, err
	}
	if u[8]&0xc0 != 0x80 {
		return nil, nil
	}
	return int64(u[6] >> 4), nil
}
