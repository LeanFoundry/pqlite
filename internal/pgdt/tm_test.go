package pgdt

import (
	"math/rand"
	"testing"
)

func TestTimestampTm(t *testing.T) {
	// 2000-01-01 00:00:00 is 0; one microsecond before it is the last of 1999
	tm, fsec, ok := Timestamp2Tm(0, nil)
	if !ok || tm.Year != 2000 || tm.Mon != 1 || tm.Mday != 1 || tm.Hour != 0 || fsec != 0 || tm.Isdst != -1 {
		t.Errorf("timestamp 0 = %+v %d %v", tm, fsec, ok)
	}
	tm, fsec, ok = Timestamp2Tm(-1, nil)
	if !ok || tm.Year != 1999 || tm.Mon != 12 || tm.Mday != 31 || tm.Hour != 23 || tm.Min != 59 || tm.Sec != 59 || fsec != 999999 {
		t.Errorf("timestamp -1 = %+v %d %v", tm, fsec, ok)
	}
	if _, _, ok := Timestamp2Tm(MinTimestamp-UsecsPerDay*40000, nil); ok {
		t.Error("a timestamp before Julian day 0 converts")
	}
	if _, ok := Tm2Timestamp(&Tm{Year: 294277, Mon: 1, Mday: 1}, 0, nil); ok {
		t.Error("294277-01-01 is a timestamp")
	}
	if got, ok := Tm2Timestamp(&Tm{Year: 294276, Mon: 12, Mday: 31, Hour: 23, Min: 59, Sec: 59}, 999999, nil); !ok || got != EndTimestamp-1 {
		t.Errorf("last timestamp = %d %v", got, ok)
	}
	if got, ok := Tm2Timestamp(&Tm{Year: -4713, Mon: 11, Mday: 24}, 0, nil); !ok || got != MinTimestamp {
		t.Errorf("first timestamp = %d %v", got, ok)
	}
}

func TestTimestampTmRoundTrip(t *testing.T) {
	la, ok := DatabaseZone("America/Los_Angeles")
	if !ok {
		t.Fatal("no America/Los_Angeles")
	}
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 200000; i++ {
		dt := rng.Int63n(EndTimestamp)
		if rng.Intn(10) == 0 {
			dt = -rng.Int63n(-MinTimestamp)
		}
		tm, fsec, ok := Timestamp2Tm(dt, nil)
		if !ok {
			t.Fatalf("timestamp2tm(%d) fails", dt)
		}
		if got, ok := Tm2Timestamp(&tm, fsec, nil); !ok || got != dt {
			t.Fatalf("tm2timestamp(timestamp2tm(%d)) = %d %v", dt, got, ok)
		}
		// with a zone, tm2timestamp with the offset of the local time gives the instant back
		tm, fsec, ok = Timestamp2Tm(dt, la)
		west := -tm.GmtOff
		if got, ok := Tm2Timestamp(&tm, fsec, &west); !ok || got != dt {
			t.Fatalf("tm2timestamp(timestamp2tm(%d, LA)) = %d %v", dt, got, ok)
		}
	}
}
