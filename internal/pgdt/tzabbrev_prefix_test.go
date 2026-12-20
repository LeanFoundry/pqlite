package pgdt

import "testing"

func TestDecodeTimezoneAbbrevPrefix(t *testing.T) {
	ny, _ := LookupZone("America/New_York")
	for _, c := range []struct {
		name    string
		session *Zone
		set     string
		str     string
		n       int
		offset  int    // seconds east of Greenwich of a fixed abbreviation
		tz      string // the zone of a dynamic abbreviation
	}{
		// the zone abbreviation table: EST and EDT are fixed, MSK is Europe/Moscow
		{"UTC", UTC, "", "EST", 3, -18000, ""},
		{"UTC", UTC, "", "est5", 3, -18000, ""},
		{"UTC", UTC, "", "EDTx", 3, -14400, ""},
		{"UTC", UTC, "", "MSK", 3, 0, "Europe/Moscow"},
		{"UTC", UTC, "", "msk+3", 3, 0, "Europe/Moscow"},
		{"UTC", UTC, "", "ZULU", 4, 0, ""},
		{"UTC", UTC, "", "ZULUx", 4, 0, ""},
		{"UTC", UTC, "", "Z", 1, 0, ""},
		{"UTC", UTC, "", "Zx", 1, 0, ""},
		{"UTC", UTC, "", "UTC", 3, 0, ""},
		{"UTC", UTC, "", "EST EDT", 3, -18000, ""}, // stops at the first character that is no letter
		{"UTC", UTC, "", "ESTEDT", 3, -18000, ""},  // the longest prefix that is an abbreviation
		{"UTC", UTC, "", "JUNK", -1, 0, ""},
		{"UTC", UTC, "", "...", -1, 0, ""},
		{"UTC", UTC, "", "5EST", -1, 0, ""},
		{"UTC", UTC, "", "", -1, 0, ""},
		{"UTC", UTC, "", "ést", -1, 0, ""},
		// a letter run longer than the 10 characters of a token is cut
		{"UTC", UTC, "", "ESTESTESTESTEST", 3, -18000, ""},
		// the abbreviation set of the session
		{"Australia", UTC, "Australia", "EST", 3, 36000, ""},
		{"Default", UTC, "Default", "EST", 3, -18000, ""},
		// the session zone is asked first: a zone abbreviation that varies is dynamic, and the zone is the session
		{"New_York", ny, "", "EST", 3, -18000, ""},
		{"New_York", ny, "", "edt", 3, -14400, ""},
		{"New_York", ny, "", "MSK", 3, 0, "Europe/Moscow"},
		{"New_York", ny, "", "JUNK", -1, 0, ""},
	} {
		n, offset, tz := DecodeTimezoneAbbrevPrefix(c.str, c.session, c.set)
		gotTz := ""
		if tz != nil {
			gotTz = tz.Name()
		}
		if n != c.n || offset != c.offset || gotTz != c.tz {
			t.Errorf("%s %q: %d, %d, %q; want %d, %d, %q", c.name, c.str, n, offset, gotTz, c.n, c.offset, c.tz)
		}
	}
}

// Isoweek2Date and IsoweekDate2Date give the Gregorian date of an ISO week date.
func TestIsoweekDates(t *testing.T) {
	for _, c := range []struct {
		year, week      int // the ISO year and week
		y, mon, mday    int // Isoweek2Date: the Monday
		wday            int // 1 is Sunday, 2 Monday, 7 Saturday
		wy, wmon, wday2 int // IsoweekDate2Date for wday
	}{
		{2024, 1, 2024, 1, 1, 2, 2024, 1, 1},
		{2024, 32, 2024, 8, 5, 2, 2024, 8, 5},
		{2024, 32, 2024, 8, 5, 1, 2024, 8, 11}, // Sunday is the last day of the ISO week
		{2024, 32, 2024, 8, 5, 7, 2024, 8, 10},
		{2024, 54, 2025, 1, 6, 2, 2025, 1, 6}, // a week past the end of the year runs into the next
		{2020, 1, 2019, 12, 30, 2, 2019, 12, 30},
		{2020, 53, 2020, 12, 28, 4, 2020, 12, 30},
		{2026, 1, 2025, 12, 29, 3, 2025, 12, 30},
		{2024, 0, 2023, 12, 25, 2, 2023, 12, 25},
	} {
		if y, mon, mday := Isoweek2Date(c.week, c.year); y != c.y || mon != c.mon || mday != c.mday {
			t.Errorf("Isoweek2Date(%d, %d) = %d-%d-%d, want %d-%d-%d", c.week, c.year, y, mon, mday, c.y, c.mon, c.mday)
		}
		if y, mon, mday := IsoweekDate2Date(c.week, c.wday, c.year); y != c.wy || mon != c.wmon || mday != c.wday2 {
			t.Errorf("IsoweekDate2Date(%d, %d, %d) = %d-%d-%d, want %d-%d-%d", c.week, c.wday, c.year, y, mon, mday, c.wy, c.wmon, c.wday2)
		}
	}
}
