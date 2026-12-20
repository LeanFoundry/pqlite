package backup

import "time"

// Expiry is the manifest expiry of a backup captured at the given time:
// the end of the MaxDays window, or the first instant of the month after the
// last month that keeps it as a monthly backup, whichever is later. Retention
// deletes the others earlier, so the later bound only lets a monthly backup stay
// listed and restorable.
func Expiry(captured time.Time, maxDays, months int) time.Time {
	e := captured.Add(time.Duration(maxDays) * 24 * time.Hour)
	if months > 0 {
		y, m, _ := captured.UTC().Date()
		if end := time.Date(y, m+time.Month(months), 1, 0, 0, 0, 0, time.UTC); end.After(e) {
			e = end
		}
	}
	return e
}

// MonthlyKeeper elects the monthly backups: given eligible backups newest
// first, Keep reports true for the first one of each UTC calendar month within
// the last months months, counting the month of now.
type MonthlyKeeper struct {
	cutoff time.Time
	seen   map[time.Time]bool
}

// NewMonthlyKeeper elects the monthly backups of the last months UTC calendar months up to now.
func NewMonthlyKeeper(now time.Time, months int) *MonthlyKeeper {
	y, m, _ := now.UTC().Date()
	return &MonthlyKeeper{cutoff: time.Date(y, m-time.Month(months-1), 1, 0, 0, 0, 0, time.UTC), seen: map[time.Time]bool{}}
}

// Keep reports whether the backup captured at the given time is a monthly one to keep.
func (k *MonthlyKeeper) Keep(captured time.Time) bool {
	if captured.Before(k.cutoff) {
		return false
	}
	y, m, _ := captured.UTC().Date()
	month := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	if k.seen[month] {
		return false
	}
	k.seen[month] = true
	return true
}
