package backup

import (
	"testing"
	"time"
)

func utc(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, time.UTC)
}

func TestScheduleDefaultEverySixHours(t *testing.T) {
	s, err := ParseSchedule("0 */6 * * *")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ from, want time.Time }{
		{utc(2026, 10, 16, 0, 0), utc(2026, 10, 16, 6, 0)},
		{utc(2026, 10, 16, 5, 59), utc(2026, 10, 16, 6, 0)},
		{utc(2026, 10, 16, 6, 0), utc(2026, 10, 16, 12, 0)},
		{utc(2026, 10, 16, 18, 30), utc(2026, 10, 17, 0, 0)},
		{time.Date(2026, 10, 16, 5, 59, 59, 999, time.UTC), utc(2026, 10, 16, 6, 0)},
	}
	for _, c := range cases {
		if got := s.Next(c.from); !got.Equal(c.want) {
			t.Errorf("Next(%s) = %s, want %s", c.from, got, c.want)
		}
	}
}

func TestScheduleFields(t *testing.T) {
	cases := []struct {
		spec       string
		from, want time.Time
	}{
		{"* * * * *", utc(2026, 1, 1, 0, 0), utc(2026, 1, 1, 0, 1)},
		{"15,45 * * * *", utc(2026, 1, 1, 0, 20), utc(2026, 1, 1, 0, 45)},
		{"15,45 * * * *", utc(2026, 1, 1, 0, 45), utc(2026, 1, 1, 1, 15)},
		{"10-20/5 8 * * *", utc(2026, 1, 1, 8, 10), utc(2026, 1, 1, 8, 15)},
		{"10-20/5 8 * * *", utc(2026, 1, 1, 8, 20), utc(2026, 1, 2, 8, 10)},
		{"30/20 * * * *", utc(2026, 1, 1, 0, 0), utc(2026, 1, 1, 0, 30)},
		{"30/20 * * * *", utc(2026, 1, 1, 0, 30), utc(2026, 1, 1, 0, 50)},
		{"0 0 1 * *", utc(2026, 1, 15, 10, 0), utc(2026, 2, 1, 0, 0)},
		{"0 12 * * 1-5", utc(2026, 10, 16, 12, 0), utc(2026, 10, 19, 12, 0)}, // Friday to Monday
		{"0 0 * * 0", utc(2026, 10, 16, 0, 0), utc(2026, 10, 18, 0, 0)},      // next Sunday
		{"0 0 13 * 5", utc(2026, 10, 1, 0, 0), utc(2026, 10, 2, 0, 0)},       // day of month or weekday
		{"0 0 29 2 *", utc(2026, 3, 1, 0, 0), utc(2028, 2, 29, 0, 0)},        // leap day
		{"0 0 1 6,12 *", utc(2026, 6, 1, 0, 0), utc(2026, 12, 1, 0, 0)},
	}
	for _, c := range cases {
		s, err := ParseSchedule(c.spec)
		if err != nil {
			t.Fatalf("%q: %v", c.spec, err)
		}
		if got := s.Next(c.from); !got.Equal(c.want) {
			t.Errorf("%q Next(%s) = %s, want %s", c.spec, c.from, got, c.want)
		}
	}
}

func TestScheduleBoundaries(t *testing.T) {
	cases := []struct {
		spec       string
		from, want time.Time
	}{
		// month boundary
		{"0 0 * * *", utc(2026, 1, 31, 23, 59), utc(2026, 2, 1, 0, 0)},
		{"30 23 31 * *", utc(2026, 4, 30, 0, 0), utc(2026, 5, 31, 23, 30)},
		{"0 0 31 * *", utc(2026, 1, 31, 0, 0), utc(2026, 3, 31, 0, 0)}, // February has no 31st
		// year boundary
		{"0 0 * * *", utc(2026, 12, 31, 23, 59), utc(2027, 1, 1, 0, 0)},
		{"59 23 31 12 *", utc(2026, 12, 31, 23, 59), utc(2027, 12, 31, 23, 59)},
		{"0 0 1 1 *", utc(2026, 1, 1, 0, 0), utc(2027, 1, 1, 0, 0)},
		// leap year February
		{"0 0 * * *", utc(2028, 2, 28, 12, 0), utc(2028, 2, 29, 0, 0)},
		{"0 0 * * *", utc(2026, 2, 28, 12, 0), utc(2026, 3, 1, 0, 0)},
	}
	for _, c := range cases {
		s, err := ParseSchedule(c.spec)
		if err != nil {
			t.Fatalf("%q: %v", c.spec, err)
		}
		if got := s.Next(c.from); !got.Equal(c.want) {
			t.Errorf("%q Next(%s) = %s, want %s", c.spec, c.from, got, c.want)
		}
	}
}

func TestScheduleNeverMatches(t *testing.T) {
	s, err := ParseSchedule("0 0 31 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Next(utc(2026, 1, 1, 0, 0)); !got.IsZero() {
		t.Fatalf("Next = %s, want the zero time", got)
	}
}

func TestScheduleKeepsLocation(t *testing.T) {
	s, _ := ParseSchedule("0 0 * * *")
	loc := time.FixedZone("x", 2*3600)
	got := s.Next(time.Date(2026, 10, 16, 10, 0, 0, 0, loc))
	if want := time.Date(2026, 10, 17, 0, 0, 0, 0, loc); !got.Equal(want) || got.Location() != loc {
		t.Fatalf("Next = %s, want %s", got, want)
	}
}

func TestScheduleInvalid(t *testing.T) {
	for _, spec := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *",
		"* * * 0 *", "* * * 13 *", "* * * * 7", "a * * * *", "*/0 * * * *", "*/ * * * *",
		"5-1 * * * *", "1- * * * *", "-1 * * * *", "1,,2 * * * *", ",1 * * * *", "+1 * * * *",
		"1-2-3 * * * *", "*/-1 * * * *", "99999 * * * *", "@daily",
	} {
		if _, err := ParseSchedule(spec); err == nil {
			t.Errorf("ParseSchedule(%q) succeeded", spec)
		}
	}
}

func TestScheduleString(t *testing.T) {
	s, err := ParseSchedule("  0   */6 * *  * ")
	if err != nil {
		t.Fatal(err)
	}
	if s.String() != "0 */6 * * *" {
		t.Fatalf("String = %q", s.String())
	}
}
