package pgdt

import (
	"math/rand"
	"testing"
	"time"
)

func TestCalendarConstants(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want int
	}{
		{"1970-01-01", Date2J(1970, 1, 1), UnixEpochJDate},
		{"2000-01-01", Date2J(2000, 1, 1), PostgresEpochJDate},
		{"first date", Date2J(-4713, 11, 24), DateTimeMinJulian},
		{"date end", Date2J(JulianMaxYear, 1, 1), DateEndJulian},
		{"timestamp end", Date2J(294277, 1, 1), TimestampEndJulian},
	} {
		if c.got != c.want {
			t.Errorf("%s: date2j = %d, want %d", c.name, c.got, c.want)
		}
	}
	if want := int64(DateTimeMinJulian-PostgresEpochJDate) * UsecsPerDay; MinTimestamp != want {
		t.Errorf("MinTimestamp = %d, want %d", int64(MinTimestamp), want)
	}
	if want := int64(TimestampEndJulian-PostgresEpochJDate) * UsecsPerDay; EndTimestamp != want {
		t.Errorf("EndTimestamp = %d, want %d", int64(EndTimestamp), want)
	}
	if y, m, d := J2Date(0); y != -4713 || m != 11 || d != 24 {
		t.Errorf("j2date(0) = %d-%d-%d", y, m, d)
	}
	if y, m, d := J2Date(DateEndJulian - 1); y != JulianMaxYear-1 || m != 12 || d != 31 {
		t.Errorf("j2date(DateEndJulian-1) = %d-%d-%d", y, m, d)
	}
}

// checkDay verifies that jd is the day after prev and that its date reads back as the same Julian day.
func checkDay(t *testing.T, jd, prevY, prevM, prevD int, first bool) (int, int, int) {
	t.Helper()
	y, m, d := J2Date(jd)
	if m < 1 || m > 12 || d < 1 || d > 31 {
		t.Fatalf("j2date(%d) = %d-%d-%d", jd, y, m, d)
	}
	if got := Date2J(y, m, d); got != jd {
		t.Fatalf("date2j(j2date(%d)) = %d (%d-%d-%d)", jd, got, y, m, d)
	}
	if !first {
		// the day after prevY-prevM-prevD: the next day of the month, or the first of the next month or year
		next := d == prevD+1 && m == prevM && y == prevY || d == 1 && (m == prevM+1 && y == prevY || m == 1 && prevM == 12 && y == prevY+1)
		if !next {
			t.Fatalf("j2date(%d) = %d-%d-%d after %d-%d-%d", jd, y, m, d, prevY, prevM, prevD)
		}
	}
	return y, m, d
}

func TestCalendarRoundTrip(t *testing.T) {
	// every day of a year, from its January 1 to its December 31
	for _, year := range []int{-4713, 0, 1, 1582, 2000, 294276} {
		var y, m, d int
		for jd := Date2J(year, 1, 1); jd < Date2J(year+1, 1, 1); jd++ {
			y, m, d = checkDay(t, jd, y, m, d, jd == Date2J(year, 1, 1))
			if y != year {
				t.Fatalf("year %d: day %d is in year %d", year, jd, y)
			}
		}
		if m != 12 || d != 31 {
			t.Errorf("year %d ends on %d-%d", year, m, d)
		}
	}
	// random days over the whole range
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 1000000; i++ {
		jd := rng.Intn(DateEndJulian)
		y, m, d := J2Date(jd)
		if got := Date2J(y, m, d); got != jd {
			t.Fatalf("date2j(j2date(%d)) = %d (%d-%d-%d)", jd, got, y, m, d)
		}
		if m < 1 || m > 12 || d < 1 || d > 31 {
			t.Fatalf("j2date(%d) = %d-%d-%d", jd, y, m, d)
		}
	}
}

// Go's calendar is the independent reference for the years it supports.
func TestCalendarAgainstGo(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	check := func(jd int) {
		y, m, d := J2Date(jd)
		tm := time.Unix(int64(jd-UnixEpochJDate)*SecsPerDay, 0).UTC()
		if y != tm.Year() || m != int(tm.Month()) || d != tm.Day() {
			t.Fatalf("j2date(%d) = %d-%d-%d, Go says %v", jd, y, m, d, tm)
		}
		if got, want := J2Day(jd), int(tm.Weekday()); got != want {
			t.Fatalf("j2day(%d) = %d, Go says %d", jd, got, want)
		}
	}
	for jd := Date2J(1900, 1, 1); jd < Date2J(2101, 1, 1); jd++ {
		check(jd)
	}
	for i := 0; i < 100000; i++ {
		check(Date2J(1, 1, 1) + rng.Intn(Date2J(9999, 12, 31)-Date2J(1, 1, 1)))
	}
}
