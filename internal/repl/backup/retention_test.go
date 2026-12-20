package backup

import (
	"testing"
	"time"
)

func TestExpiry(t *testing.T) {
	at := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name            string
		captured        time.Time
		maxDays, months int
		want            time.Time
	}{
		{"no months", at(2026, 3, 10, 5), 14, 0, at(2026, 3, 24, 5)},
		{"first of month", at(2026, 3, 1, 0), 14, 12, at(2027, 3, 1, 0)},
		{"end of month", at(2026, 3, 31, 23), 14, 12, at(2027, 3, 1, 0)},
		{"one month beats the window", at(2026, 3, 31, 23), 14, 1, at(2026, 4, 14, 23)},
		{"december rolls the year", at(2026, 12, 12, 0), 14, 2, at(2027, 2, 1, 0)},
		{"window longer than months", at(2026, 3, 10, 5), 100, 1, at(2026, 6, 18, 5)},
	} {
		if got := Expiry(tc.captured, tc.maxDays, tc.months); !got.Equal(tc.want) {
			t.Errorf("%s: expiry = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The monthly keeper keeps the first backup it is offered (the newest) of each of the last months UTC calendar
// months, the month of now counting as one, and none older.
func TestMonthlyKeeper(t *testing.T) {
	at := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.UTC) }
	k := NewMonthlyKeeper(at(2026, 5, 20), 3) // March, April, May
	for _, tc := range []struct {
		captured time.Time
		want     bool
	}{
		{at(2026, 5, 19), true},
		{at(2026, 5, 2), false}, // May has its backup
		{at(2026, 4, 30), true},
		{at(2026, 4, 1), false},
		{at(2026, 3, 1), true},
		{at(2026, 2, 28), false}, // before the cutoff
	} {
		if got := k.Keep(tc.captured); got != tc.want {
			t.Errorf("Keep(%s) = %v, want %v", tc.captured.Format(time.DateOnly), got, tc.want)
		}
	}
}
