package pgdt

import (
	"encoding/binary"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// timeIn is time_in (date.c:1439) and timetz_in (date.c:2338): the send bytes of the value, or the error.
func timeIn(typ, str string, typmod int32, env *DateTimeEnv) ([]byte, *pgerr.Error) {
	datatype := "time"
	if typ == "timetz" {
		datatype = "time with time zone"
	}
	field, ftype, dterr := ParseDateTime(str, MaxDateLen+1, MaxDateFields)
	var r DateTimeFields
	var extra DateTimeErrorExtra
	if dterr == 0 {
		r, dterr = DecodeTimeOnly(field, ftype, env, typ == "timetz", &extra)
	}
	if dterr != 0 {
		return nil, DateTimeParseError(dterr, &extra, str, datatype)
	}
	t := AdjustTimeForTypmod(Time2T(r.Tm.Hour, r.Tm.Min, r.Tm.Sec, r.Fsec), typmod)
	b := binary.BigEndian.AppendUint64(nil, uint64(t))
	if typ == "timetz" {
		b = binary.BigEndian.AppendUint32(b, uint32(r.Tz))
	}
	return b, nil
}

// TestCorpusTimeOnly runs every time and timetz row of the blocks time and abbrev of the corpus through
// ParseDateTime, DecodeTimeOnly and the typmod, and compares the send bytes that the reference server
// stored, or its error code and message, exactly. A timetz without a date reads the
// clock for its date; the zones of the rows give the same offset on every date of the clock.
func TestCorpusTimeOnly(t *testing.T) {
	counts := map[string]int{}
	failed := 0
	rows := readCorpus(t, []string{"time", "abbrev"}, []string{"time", "timetz"})
	for _, r := range rows {
		typmod, err := strconv.Atoi(r.typmod)
		if err != nil {
			t.Fatalf("bad typmod %q", r.typmod)
		}
		env := &DateTimeEnv{DateOrder: DateOrderMDY, Abbrevs: r.abbrevs, Clock: &Clock{}}
		var ok bool
		if env.Zone, ok = LookupZone(r.zone); !ok {
			t.Fatalf("zone %q of the corpus is not found", r.zone)
		}
		got, gotErr := timeIn(r.typ, r.input, int32(typmod), env)
		switch {
		case r.ok && gotErr == nil && slices.Equal(got, r.send), !r.ok && gotErr != nil && gotErr.Code == r.sqlstate && gotErr.Message == r.msg:
			counts[map[bool]string{true: "ok ", false: "err "}[r.ok]+r.typ]++
		default:
			if failed++; failed <= 30 {
				t.Errorf("%s %s(%d) %q (%s, %s, %s): got %x %v, recorded %v %x %s %s", r.block, r.typ, typmod, r.input, r.datestyle, r.zone, r.abbrevs, got, gotErr, r.ok, r.send, r.sqlstate, r.msg)
			}
		}
	}
	t.Logf("%d rows %v", len(rows), counts)
	want := map[string]int{"ok time": 1040, "ok timetz": 1754, "err time": 344, "err timetz": 414}
	if !maps.Equal(counts, want) {
		t.Errorf("rows covered %v, want %v", counts, want)
	}
}

func TestTimeTzPack(t *testing.T) {
	for _, c := range []struct {
		time int64
		zone int32
	}{{0, 0}, {UsecsPerDay, 57599}, {12345, -57599}, {UsecsPerDay, -57599}} {
		b := TimeTzPack(c.time, c.zone)
		time, zone, ok := TimeTzUnpack(b)
		if !ok || time != c.time || zone != c.zone || len(b) != 12 {
			t.Errorf("TimeTzUnpack(TimeTzPack(%v)) = %d %d %v", c, time, zone, ok)
		}
	}
	if _, _, ok := TimeTzUnpack(make([]byte, 11)); ok {
		t.Error("TimeTzUnpack accepts 11 bytes")
	}
	// the bytes order as timetz_cmp_internal: by instant, then by zone
	hours := func(h int64, zone int32) []byte { return TimeTzPack(h*UsecsPerHour, zone) }
	ordered := [][]byte{hours(9, -3600), hours(9, 0), hours(10, 0), hours(9, 3600), hours(10, 3600)}
	for i := 1; i < len(ordered); i++ {
		if string(ordered[i-1]) >= string(ordered[i]) {
			t.Errorf("%x is not before %x", ordered[i-1], ordered[i])
		}
	}
}

func TestAdjustTimeForTypmod(t *testing.T) {
	for _, c := range []struct {
		t      int64
		typmod int32
		want   int64
	}{
		{1234567, 0, 1000000}, {1500000, 0, 2000000}, {1234567, 3, 1235000}, {1234567, 6, 1234567},
		{1234567, -1, 1234567}, {1234567, 7, 1234567}, {-1500000, 0, -2000000}, {86400 * 1000000, 0, 86400 * 1000000},
	} {
		if got := AdjustTimeForTypmod(c.t, c.typmod); got != c.want {
			t.Errorf("AdjustTimeForTypmod(%d, %d) = %d, want %d", c.t, c.typmod, got, c.want)
		}
	}
}
