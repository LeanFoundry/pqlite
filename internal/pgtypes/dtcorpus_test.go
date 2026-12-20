package pgtypes

// The corpus of internal/pgdt/testdata/dtio.tsv: the inputs, the settings they run under, and the
// grouping by settings that the recorder (dtrecord_test.go, tag pgrecord) uses. It holds no
// expected value: PostgreSQL gives every output. Go's time package only picks probe points near
// the zone transitions. The corpus has no input that reads the clock: no now, today, tomorrow or
// yesterday, and no timetz input whose offset comes from a DST session zone or a zone name
// without a date (PostgreSQL resolves those at the current date).

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// dtSettings are the session settings a row runs under.
type dtSettings struct{ datestyle, intervalstyle, timezone, abbrevs string }

func (s dtSettings) key() string {
	return s.datestyle + "|" + s.intervalstyle + "|" + s.timezone + "|" + s.abbrevs
}

// dtRow is one input: the type (typmod -1: none), the block of the plan it belongs to, and the settings.
type dtRow struct {
	block, typ string
	typmod     int32
	set        dtSettings
	input      string
}

func (r dtRow) key() string {
	return fmt.Sprintf("%s|%s|%d|%s|%q", r.block, r.typ, r.typmod, r.set.key(), r.input)
}

var dtOIDs = map[string]uint32{
	"date": pgoid.DATEOID, "time": pgoid.TIMEOID, "timetz": pgoid.TIMETZOID,
	"timestamp": pgoid.TIMESTAMPOID, "timestamptz": pgoid.TIMESTAMPTZOID, "interval": pgoid.INTERVALOID,
}

func dtSet(datestyle, zone string) dtSettings {
	return dtSettings{datestyle, "postgres", zone, "Default"}
}

// ---- typmods

// The interval typmod of PostgreSQL: (range << 16) | precision, both from timestamp.h. The range
// is a mask of the field numbers of datetime.h.
const (
	dtMonth  = 1 << 1
	dtYear   = 1 << 2
	dtDay    = 1 << 3
	dtHour   = 1 << 10
	dtMinute = 1 << 11
	dtSecond = 1 << 12

	dtFullRange = 0x7FFF
	dtFullPrec  = 0xFFFF
)

func intervalTypmod(rng, prec int) int32 { return int32(rng<<16 | prec) }

var dtIntervalRanges = []struct {
	rng int
	sql string
}{
	{dtYear, "year"}, {dtMonth, "month"}, {dtDay, "day"}, {dtHour, "hour"}, {dtMinute, "minute"}, {dtSecond, "second"},
	{dtYear | dtMonth, "year to month"}, {dtDay | dtHour, "day to hour"}, {dtDay | dtHour | dtMinute, "day to minute"},
	{dtDay | dtHour | dtMinute | dtSecond, "day to second"}, {dtHour | dtMinute, "hour to minute"},
	{dtHour | dtMinute | dtSecond, "hour to second"},
	{dtMinute | dtSecond, "minute to second"},
}

// dtTypmodSQL is the type name with the typmod for COPY's column, for the types of this corpus.
func dtTypmodSQL(typ string, typmod int32) (string, bool) {
	switch typ {
	case "time":
		return fmt.Sprintf("time(%d)", typmod), true
	case "timetz":
		return fmt.Sprintf("time(%d) with time zone", typmod), true
	case "timestamp":
		return fmt.Sprintf("timestamp(%d)", typmod), true
	case "timestamptz":
		return fmt.Sprintf("timestamp(%d) with time zone", typmod), true
	case "interval":
		rng, prec := int(typmod>>16)&dtFullRange, int(typmod&dtFullPrec)
		if rng == dtFullRange {
			return fmt.Sprintf("interval(%d)", prec), true
		}
		for _, r := range dtIntervalRanges {
			if r.rng == rng {
				if prec == dtFullPrec {
					return "interval " + r.sql, true
				}
				return fmt.Sprintf("interval %s(%d)", r.sql, prec), true
			}
		}
	}
	return "", false
}

// ---- the corpus

type dtCorpus struct {
	t    testing.TB
	rows []dtRow
	seen map[string]bool
}

func (c *dtCorpus) add(block, typ string, typmod int32, set dtSettings, inputs ...string) {
	for _, in := range inputs {
		r := dtRow{block, typ, typmod, set, in}
		if c.seen[r.key()] {
			continue
		}
		c.seen[r.key()] = true
		c.rows = append(c.rows, r)
	}
}

// dtCorpusRows returns every row, in generation order (block, type, settings, input); the same
// rows each time.
func dtCorpusRows(t testing.TB) []dtRow {
	c := &dtCorpus{t: t, seen: map[string]bool{}}
	c.core()
	c.style()
	c.zone()
	c.bound()
	c.timeBlock()
	c.abbrev()
	return c.rows
}

// dtGroups returns the row indexes grouped by settings, the groups in the order of their key and
// the rows of a group in generation order.
func dtGroups(rows []dtRow) [][]int {
	by := map[string][]int{}
	var keys []string
	for i, r := range rows {
		k := r.set.key()
		if _, ok := by[k]; !ok {
			keys = append(keys, k)
		}
		by[k] = append(by[k], i)
	}
	sort.Strings(keys)
	out := make([][]int, len(keys))
	for i, k := range keys {
		out[i] = by[k]
	}
	return out
}

var dtZonesCore = []string{"UTC", "America/Los_Angeles", "Asia/Jakarta"}

func (c *dtCorpus) core() {
	for _, zone := range dtZonesCore {
		set := dtSet("ISO, MDY", zone)
		for _, typ := range []string{"date", "timestamp", "timestamptz"} {
			c.add("core", typ, -1, set, dtDateInputs()...)
			c.add("core", typ, -1, set, dtTimeInputs...)
		}
		c.add("core", "interval", -1, set, dtIntervalInputs()...)
		for _, tm := range []int32{0, 3, 6} {
			for _, typ := range []string{"timestamp", "timestamptz"} {
				c.add("core", typ, tm, set, dtTimestampTypmodInputs...)
			}
			c.add("core", "interval", intervalTypmod(dtFullRange, int(tm)), set, dtIntervalPrecInputs...)
		}
	}
}

var dtDateStyles = func() []string {
	var v []string
	for _, s := range []string{"Postgres", "SQL", "ISO", "German"} {
		for _, o := range []string{"MDY", "DMY", "YMD"} {
			v = append(v, s+", "+o)
		}
	}
	return v
}()

var dtIntervalStyles = []string{"postgres", "postgres_verbose", "sql_standard", "iso_8601"}

func (c *dtCorpus) style() {
	for _, ds := range dtDateStyles {
		c.add("style", "date", -1, dtSet(ds, "UTC"), dtStyleInputs...)
		c.add("style", "timestamp", -1, dtSet(ds, "UTC"), dtStyleInputs...)
		for _, zone := range []string{"America/Los_Angeles", "Asia/Kolkata"} {
			c.add("style", "timestamptz", -1, dtSet(ds, zone), dtStyleInputs...)
		}
	}
	for _, is := range dtIntervalStyles {
		set := dtSettings{"ISO, MDY", is, "UTC", "Default"}
		c.add("style", "interval", -1, set, dtIntervalStyleInputs...)
		for _, r := range dtIntervalRanges {
			c.add("style", "interval", intervalTypmod(r.rng, dtFullPrec), set, dtIntervalFieldInputs...)
		}
		for _, r := range dtIntervalRanges {
			if r.rng&dtSecond != 0 {
				c.add("style", "interval", intervalTypmod(r.rng, 3), set, dtIntervalFieldInputs...)
			}
		}
		for _, p := range []int{0, 3} {
			c.add("style", "interval", intervalTypmod(dtFullRange, p), set, dtIntervalFieldInputs...)
		}
	}
}

// ---- zones

var dtZones = []string{"UTC", "America/Los_Angeles", "America/New_York", "America/Sao_Paulo", "America/St_Johns",
	"America/Caracas", "Europe/London", "Europe/Berlin", "Europe/Moscow", "Europe/Dublin", "Africa/Casablanca",
	"Asia/Jakarta", "Asia/Kolkata", "Asia/Kathmandu", "Asia/Tokyo", "Asia/Tehran", "Australia/Sydney",
	"Australia/Lord_Howe", "Pacific/Apia", "Pacific/Chatham"}

// dtFutureZones get probes at the transitions of 2030 and 2045, past the explicit data of the
// zone files, where the rule of the TZif footer applies.
var dtFutureZones = []string{"America/Los_Angeles", "Europe/London", "Australia/Sydney", "Australia/Lord_Howe"}

var dtGridYears = []int{1850, 1900, 1935, 1969, 1985, 2007, 2011, 2024, 2025, 2037, 2040, 2200}

const dtTimeLayout = "2006-01-02 15:04:05"

// dtZoneGrid is the 1st and 15th of January and July at 02:30:00 of each grid year, without and with +00.
func dtZoneGrid() []string {
	var v []string
	for _, y := range dtGridYears {
		for _, md := range []string{"01-01", "01-15", "07-01", "07-15"} {
			s := fmt.Sprintf("%04d-%s 02:30:00", y, md)
			v = append(v, s, s+"+00")
		}
	}
	return v
}

// dtTransitions returns the instants in [from, to) at which loc changes offset or abbreviation,
// oldest first.
func dtTransitions(loc *time.Location, from, to time.Time) []time.Time {
	var out []time.Time
	t := from
	for i := 0; i < 1000; i++ {
		_, end := t.In(loc).ZoneBounds()
		if end.IsZero() || !end.Before(to) {
			break
		}
		out = append(out, end)
		t = end
	}
	return out
}

// dtNewest returns at most n of the sorted instants, newest first.
func dtNewest(ts []time.Time, n int) []time.Time {
	var out []time.Time
	for i := len(ts) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, ts[i])
	}
	return out
}

// dtProbes are the inputs around the transition at: the local wall time (read with the offset
// before the transition) at -1 h, -1 s, 0, +30 min and +1 h, then the UTC instants at -1 s, 0, +1 s.
func dtProbes(loc *time.Location, at time.Time) []string {
	_, off := at.Add(-time.Second).In(loc).Zone()
	wall := at.UTC().Add(time.Duration(off) * time.Second)
	var v []string
	for _, d := range []time.Duration{-time.Hour, -time.Second, 0, 30 * time.Minute, time.Hour} {
		v = append(v, wall.Add(d).Format(dtTimeLayout))
	}
	for _, d := range []time.Duration{-time.Second, 0, time.Second} {
		v = append(v, at.UTC().Add(d).Format(dtTimeLayout)+"+00")
	}
	return v
}

func dtYearStart(y int) time.Time { return time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC) }

func (c *dtCorpus) zone() {
	for _, ds := range []string{"ISO, MDY", "Postgres, MDY"} {
		for _, zone := range dtZones {
			set := dtSet(ds, zone)
			c.add("zone", "timestamptz", -1, set, dtZoneGrid()...)
			if zone == "UTC" {
				continue
			}
			loc, err := time.LoadLocation(zone)
			if err != nil {
				c.t.Fatal(err)
			}
			// at most 6 transitions of 1915-1945 and 6 of 2010-2026, newest first
			for _, w := range [][2]int{{1915, 1946}, {2010, 2027}} {
				for _, at := range dtNewest(dtTransitions(loc, dtYearStart(w[0]), dtYearStart(w[1])), 6) {
					c.add("zone", "timestamptz", -1, set, dtProbes(loc, at)...)
				}
			}
			if !strings.Contains(strings.Join(dtFutureZones, " "), zone) {
				continue
			}
			for _, y := range []int{2030, 2045} {
				for _, at := range dtTransitions(loc, dtYearStart(y), dtYearStart(y+1)) {
					c.add("zone", "timestamptz", -1, set, dtProbes(loc, at)...)
				}
			}
		}
	}
}

// ---- bounds

func (c *dtCorpus) bound() {
	for _, zone := range []string{"UTC", "Asia/Tokyo", "America/Los_Angeles"} {
		set := dtSet("ISO, MDY", zone)
		c.add("bound", "date", -1, set, dtBoundDates...)
		c.add("bound", "timestamp", -1, set, dtBoundTimestamps...)
		c.add("bound", "timestamptz", -1, set, dtBoundTimestamps...)
		for _, off := range []string{"+00", "+09", "-08"} {
			for _, s := range dtBoundTimestamps {
				if !strings.Contains(s, ":") {
					continue
				}
				if base, bc := strings.CutSuffix(s, " BC"); bc {
					s = base + off + " BC"
				} else {
					s += off
				}
				c.add("bound", "timestamptz", -1, set, s)
			}
		}
	}
}

// ---- time and timetz

// dtNoDST are the session zones whose offset does not depend on the date.
var dtNoDST = map[string]bool{"UTC": true, "Asia/Jakarta": true, "Asia/Kolkata": true}

var dtDated = regexp.MustCompile(`^\d{4,6}-\d\d-\d\d|^\d{8}T`)

func (c *dtCorpus) timeBlock() {
	for _, ds := range []string{"ISO, MDY", "Postgres, MDY", "SQL, MDY", "German, MDY"} {
		for _, zone := range []string{"UTC", "America/Los_Angeles", "Asia/Jakarta"} {
			set := dtSet(ds, zone)
			if zone != "Asia/Jakarta" {
				// time ignores the zone it reads; the session zone cannot change its output
				c.add("time", "time", -1, set, dtTimeNoZone...)
				c.add("time", "time", -1, set, dtTimeExplicitZone...)
				c.add("time", "time", -1, set, dtTimeUndatedNames...)
				c.add("time", "time", -1, set, dtTimeDated...)
				for _, tm := range []int32{0, 3, 6} {
					c.add("time", "time", tm, set, dtTimeTypmodInputs...)
				}
			}
			// timetz: without a zone in the input the session zone applies at the current date
			// (clock), so only sessions without DST get those inputs
			c.add("time", "timetz", -1, set, dtTimeDated...)
			if dtNoDST[zone] {
				c.add("time", "timetz", -1, set, dtTimeNoZone...)
				c.add("time", "timetz", -1, set, dtTimeExplicitZone...)
				for _, tm := range []int32{0, 3, 6} {
					c.add("time", "timetz", tm, set, dtTimeTypmodInputs...)
				}
			}
		}
	}
}

// ---- abbreviations

func (c *dtCorpus) abbrev() {
	abbrevZones := []string{"UTC", "Europe/Moscow", "Asia/Kolkata", "Australia/Sydney"}
	for _, ab := range []string{"Default", "Australia", "India"} {
		list := dtAbbrevs
		if ab != "Default" {
			list = dtAbbrevsShort
		}
		for _, zone := range abbrevZones {
			set := dtSettings{"ISO, MDY", "postgres", zone, ab}
			for _, a := range list {
				// the dated forms resolve at their own date; the undated timetz of a zone with DST
				// would read the clock
				c.add("abbrev", "timestamptz", -1, set, "2000-07-01 12:00:00 "+a)
				c.add("abbrev", "timetz", -1, set, "2000-07-01 12:00:00 "+a)
				if dtNoDST[zone] {
					c.add("abbrev", "timetz", -1, set, "12:00:00 "+a)
				}
			}
			for _, a := range dtAbbrevsShort {
				c.add("abbrev", "timestamptz", -1, set, "2000-01-15 12:00:00 "+a)
			}
		}
	}
}

// ---- inputs

func dtDateInputs() []string {
	v := append([]string(nil), dtDateOnly...)
	for _, y := range []int{1896, 1900, 1999, 2000, 2004, 2100, 2400} {
		v = append(v, fmt.Sprintf("%04d-02-28", y), fmt.Sprintf("%04d-02-29", y))
	}
	last := []int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	for m, d := range last {
		v = append(v, fmt.Sprintf("2001-%02d-%02d", m+1, d), fmt.Sprintf("2001-%02d-%02d", m+1, d+1))
	}
	return v
}

var dtDateOnly = []string{
	// ISO
	"2000-01-01", "1999-12-31", "2000-12-31", "2001-01-01", "1970-01-01", "1969-12-31", "2038-01-19", "2038-01-20",
	"2024-02-29", "2023-02-29", "1582-10-04", "1582-10-05", "1582-10-15",
	"0001-01-01", "0001-12-31", "0000-01-01", "0000-12-31", "-0001-01-01", "9999-12-31", "10000-01-01", "99999-12-31", "123456-07-08",
	"2000-1-1", "2000-01-1", "2000-1-01",
	// compact, year and day of year, Julian day
	"20000101", "19991231", "000101", "991231", "700101", "691231", "490101", "500101", "2000011", "200001010", "20000230", "20001301",
	"2000.001", "2000.366", "2000.365", "2001.365", "2001.366", "2000.000", "2000.1", "2000001", "2000366", "2001366",
	"J2451545", "j2451545", "J0", "J1", "J1721060", "J1721059", "J2147483634", "J2147483635", "J2147483636", "J-1", "J", "J2451545.5", "J 2451545",
	// special values
	"epoch", "infinity", "-infinity", "+infinity", "Infinity", "INFINITY", "-INFINITY", "inf", "-inf", "infinit", "infinityx", "- infinity",
	"infinity BC", "epoch BC", "Epoch",
	// slashes and dots
	"1/2/2000", "01/02/2000", "1/2/00", "1/2/69", "1/2/70", "12/31/1999", "13/1/2000", "2/30/2000", "2000/01/02", "2000/1/2",
	"1-2-2000", "1.2.2000", "1.2.00", "12.31.1999", "31.12.1999", "99/12/31",
	// month names
	"2000 Jan 2", "Jan 2 2000", "January 2, 2000", "2 Jan 2000", "2-Jan-2000", "Jan-02-2000", "2000-Jan-02", "JAN 2 2000", "jan 2 2000",
	"Sept 2 2000", "Sep 2 2000", "2 Janu 2000", "Janua 2 2000", "Jan 2, 2000 BC", "Jan 32 2000", "Feb 29 2000", "Feb 29 2001",
	"Dec 31 1999", "1999 December 31", "31 December 1999", "December 1999", "Jan 2000", "2000 Jan", "Jan 2", "2 Jan",
	// BC, AD, two-digit years
	"2000-01-02 BC", "1-1-1 BC", "0001-01-01 BC", "0001-12-31 BC", "4714-11-24 BC", "4714-11-23 BC", "4713-01-01 BC", "4714-11-25 BC",
	"4713-11-24 BC", "0000-01-01 BC", "1 BC", "2000-01-01 AD", "2000-01-01 ad", "2000 AD", "0 AD", "2000-01-01 BC BC",
	"00-01-02", "69-01-02", "70-01-02", "99-01-02", "49-12-31", "50-01-01", "0-01-02", "1-1-1", "01-01-01", "Jan 2 00", "Jan 2 69",
	"Jan 2 70", "2 Jan 99", "Sat Jan 1 2000", "Monday 2000-01-03", "Mon Jan 3 2000",
	// invalid
	"", " ", "abc", "2000-13-01", "2000-00-01", "2000-01-00", "2000-01-32", "2000-02-30", "2000-04-31", "2000-1", "2000", "200001", "12/31", "1/1",
	"2000-01-01x", "2000-01-01 x", "'2000-01-01'", "2000-01-01-", "-2000-01-01", "+2000-01-01", "2000--01-01", "2000-01--01",
	"  2000-01-01  ", "\t2000-01-01\n", "1e3-01-01", "٣", "2000-01-01,", "2000-01-01;", "(2000-01-01)",
}

var dtTimeInputs = []string{
	// fractions and rounding
	"2000-01-02 03:04:05", "2000-01-02 03:04:05.6", "2000-01-02 03:04:05.123456", "2000-01-02 03:04:05.1234567", "2000-01-02 03:04:05.9999995",
	"2000-01-02 03:04:05.9999994", "2000-01-02 03:04:05.123456789", "2000-01-02 03:04:05.5", "2000-01-02 03:04:05.0000005",
	"2000-01-02 03:04:05.0000004", "2000-01-02 03:04:05.1234567891234", "1999-12-31 23:59:59.9999995", "1999-12-31 23:59:59.9999994",
	// separators, short forms, 24:00 and leap seconds
	"2000-01-02T03:04:05", "2000-01-02t03:04:05", "2000-01-02 03:04", "2000-01-02 03", "2000-01-02 3:4:5", "2000-01-02 03:04:60",
	"2000-01-02 03:04:61", "1999-12-31 23:59:60", "2000-01-02 24:00:00", "2000-01-02 24:00:00.0", "2000-01-02 24:00:01",
	"2000-01-02 24:00:00.000001", "2000-01-02 24:01", "2000-01-02 25:00", "2000-01-02 03:60", "2000-01-02 -1:00",
	"2000-01-02 allballs", "2000-01-02 03:04:05 allballs",
	// AM and PM
	"2000-01-02 04:05 PM", "2000-01-02 12:00 AM", "2000-01-02 12:00 PM", "2000-01-02 12:30 AM", "2000-01-02 13:00 PM", "2000-01-02 0:00 AM",
	"2000-01-02 04:05:06 am", "2000-01-02 4pm", "2000-01-02 04:05:06.789 pm", "2000-01-02 12:00:00 AM",
	// numeric offsets
	"2000-01-02 03:04:05 +07", "2000-01-02 03:04:05 +07:30", "2000-01-02 03:04:05-0800", "2000-01-02 03:04:05 -08:00", "2000-01-02 03:04:05+0530",
	"2000-01-02 03:04:05+05:30:15", "2000-01-02 03:04:05-00:00", "2000-01-02 03:04:05Z", "2000-01-02 03:04:05z", "2000-01-02T03:04:05Z",
	"2000-01-02T03:04:05+07", "2000-01-02T03:04:05+07:00", "2000-01-02T03:04:05+0700", "2000-01-02T03:04:05+07:00:00", "2000-01-02T03:04:05-07",
	"2000-01-02 03:04:05+15:59", "2000-01-02 03:04:05+16:00", "2000-01-02 03:04:05+24", "2000-01-02 03:04:05+100", "2000-01-02 03:04:05+1459",
	"2000-01-02 03:04:05-15:59:59", "2000-01-02 03:04:05+7", "2000-01-02 03:04:05+07:3", "2000-01-02 03:04:05+07:60", "2000-01-02 03:04:05.123 -08",
	"2000-01-02 03:04:05 +07 PST",
	// abbreviations and zone names
	"2000-01-02 03:04:05 UTC", "2000-01-02 03:04:05 GMT", "2000-01-02 03:04:05 utc", "2000-01-02 03:04:05 Zulu", "2000-01-02 03:04:05 UT",
	"2000-01-02 03:04:05 PST", "2000-01-02 03:04:05 PDT", "2000-01-02 03:04:05 EST", "2000-01-02 03:04:05 EDT", "2000-01-02 03:04:05 CST",
	"2000-01-02 03:04:05 MST", "2000-01-02 03:04:05 JST", "2000-01-02 03:04:05 IST", "2000-01-02 03:04:05 CET", "2000-01-02 03:04:05 EET",
	"2000-01-02 03:04:05 WET", "2000-01-02 03:04:05 BST", "2000-01-02 03:04:05 AEST", "2000-01-02 03:04:05 HST", "2000-01-02 03:04:05 AKST",
	"2000-01-02 03:04:05 America/New_York", "2000-01-02 03:04:05 Asia/Jakarta", "2000-01-02 03:04:05 Europe/London", "2000-01-02 03:04:05 US/Pacific",
	"2000-01-02 03:04:05 Etc/GMT+5", "2000-01-02 03:04:05 UTC+5", "2000-01-02 03:04:05 PST8PDT", "2000-01-02 03:04:05 EST5EDT",
	"2000-01-02 03:04:05 America/Nowhere", "2000-01-02 03:04:05 Asia/Kolkata", "2000-01-02 03:04:05 Asia/Kathmandu",
	"2000-01-02 03:04:05 Australia/Lord_Howe", "2000-01-02 03:04:05 <+07>-07", "2000-01-02 03:04:05 XYZ",
	"2000-07-02 03:04:05 America/New_York", "2000-07-02 03:04:05 Europe/London", "2000-07-02 03:04:05 PST", "2000-07-02 03:04:05 PDT",
	// other layouts
	"12/31/1999 23:59:59", "Jan 2 2000 03:04:05", "2 Jan 2000 03:04:05", "03:04:05 Jan 2 2000", "Sat Jan 2 03:04:05 2000",
	"Sat Jan 2 03:04:05 2000 PST", "Sat Jan  2 03:04:05 2000", "Sat Jan 2 03:04:05 PST 2000", "20000102T030405", "20000102 030405",
	"20000102T0304", "20000102T03", "20000102030405", "000102030405", "2000-01-02 030405", "2000.002 03:04:05", "J2451545 03:04:05",
	"2000-01-02 03:04:05 BC", "2000-01-02 03:04:05 -08 BC",
	// transitions of America/Los_Angeles and a few historic wall times
	"2024-03-10 02:30:00", "2024-03-10 01:59:59", "2024-03-10 03:00:00", "2024-11-03 01:30:00", "2024-11-03 01:30:00 PST", "2024-11-03 01:30:00 PDT",
	"2024-03-10 02:30:00 America/Los_Angeles", "2024-11-03 01:30:00 America/New_York", "1900-01-01 00:00:00", "1883-11-18 11:59:59",
	"1883-11-18 12:07:01", "1847-01-01 00:00:00+00",
	// special values and limits
	"epoch", "infinity", "-infinity", "epoch 03:04", "infinity 03:04", "2000-01-02 infinity", "1970-01-01 00:00:00+00", "1969-12-31 23:59:59.999999",
	"4714-11-24 00:00:00 BC", "4714-11-23 23:59:59.999999 BC", "294276-12-31 23:59:59.999999", "294277-01-01 00:00:00",
	// invalid
	"2000-01-02 03:04:05x", "2000-01-02 03:04:05 x", "2000-01-02 03:04:05 PM PM", "2000-01-02 03:04:05.", "2000-01-02 03:04:05.x",
	"2000-01-02 03:04:05,5", "2000-01-02  03:04:05", "03:04:05", "12:00", "2000-01-02 zulu",
}

var dtTimestampTypmodInputs = []string{
	"2000-01-02 03:04:05.123456", "2000-01-02 03:04:05.5", "2000-01-02 03:04:05.4999999", "2000-01-02 03:04:05.9995", "2000-01-02 23:59:59.9999995",
	"2000-12-31 23:59:59.9999", "2000-01-02 24:00:00", "infinity", "-infinity", "4714-11-24 00:00:00.5 BC", "294276-12-31 23:59:59.999999",
	"294276-12-31 23:59:59.9999995", "2000-01-02 03:04:05.1234567", "1999-12-31 23:59:59.999999", "2000-01-02 03:04:05+07", "2000-01-02 03:04:05.789-08",
	"2000-01-02 03:04:05.6 America/New_York", "epoch",
}

var dtBoundDates = []string{
	"4714-11-23 BC", "4714-11-24 BC", "4714-11-25 BC", "4713-01-01 BC", "0001-01-01 BC", "0001-12-31 BC", "0001-01-01", "0001-01-02",
	"5874897-12-30", "5874897-12-31", "5874898-01-01", "294276-12-31", "294277-01-01", "294277-01-02", "J0", "J-1", "J2147483493", "J2147483494",
}

var dtBoundTimestamps = []string{
	"4714-11-23 23:59:59.999999 BC", "4714-11-24 00:00:00 BC", "4714-11-24 00:00:00.000001 BC", "4714-11-24 00:00:01 BC", "4714-11-25 00:00:00 BC",
	"4713-01-01 00:00:00 BC", "0001-01-01 00:00:00 BC", "0001-12-31 23:59:59.999999 BC", "0001-01-01 00:00:00", "0001-01-01 00:00:00.000001",
	"294276-12-31 23:59:59.999998", "294276-12-31 23:59:59.999999", "294276-12-31 24:00:00", "294277-01-01 00:00:00",
	"294277-01-01 00:00:00.000001", "294277-01-02", "294276-12-31 23:59:59.9999995", "5874897-12-31", "5874897-12-31 23:59:59",
	"5874898-01-01", "4714-11-24 BC", "4714-11-23 BC", "294276-12-31", "294277-01-01",
}

var dtStyleInputs = []string{
	"1/2/2000", "01-02-2000", "2000-01-02", "2/3/04", "20000102", "Jan 2 2000", "2 Jan 2000", "12/11/10", "2000/12/11", "10-11-12", "11-12-10",
	"2000-02-03 04:05:06.789012 +07", "2000-02-03 04:05:06 -08", "2000-02-03 04:05:06+05:30", "1999-12-31 23:59:59", "0044-03-15 BC",
	"0001-01-01 BC", "4714-11-24 BC", "99999-12-31", "infinity", "-infinity", "epoch", "2000-01-02 24:00:00", "2000-06-15 12:00:00 PST",
	"2024-03-10 02:30:00", "2024-11-03 01:30:00", "2024-11-03 01:30:00 PST", "1900-01-01 00:00:00", "1883-11-18 11:59:59",
	"2000-01-02 03:04:05.5", "2000-01-02 03:04:05.123456", "2000-01-02 03:04:05.1", "2000-01-02 03:04:05.12", "1999-12-31 23:59:59.999999",
	"2038-01-19 03:14:07", "1970-01-01 00:00:00", "1999-07-04 15:30:00 EST", "2000-07-04 00:00:00 Asia/Jakarta", "2001-09-09 01:46:40+00",
	"Sat Jan 1 2000", "2000-01-02 12:00:00 AM", "2000-07-04 12:00:00 Europe/London", "2000-01-15 12:00:00 Australia/Lord_Howe",
}

func dtIntervalInputs() []string {
	return append(append([]string(nil), dtIntervalStyleInputs...), dtIntervalOnly...)
}

var dtIntervalPrecInputs = []string{
	"0.123456 seconds", "1.5 seconds", "0.4999995 seconds", "0.9999995 seconds", "04:05:06.789012", "04:05:06.5", "1 day 04:05:06.123456",
	"1 year 2 mons 3 days 04:05:06.789", "infinity", "-infinity", "2562047788:00:54.775807", "0.0000005 seconds", "-0.0000005 seconds",
	"-1.5 seconds", "1.5 days", "1.5 months", "P1Y2M3DT4H5M6.789S", "1.0000005 seconds",
}

var dtIntervalFieldInputs = []string{
	"1 year 2 months 3 days 4 hours 5 minutes 6.789012 seconds", "1-2", "3 days 04:05:06", "04:05:06.789", "100 hours 100 minutes 100 seconds",
	"1.5 years", "1 mon 40 days", "-1 year -2 months +3 days -4:05:06.5", "infinity", "5", "1.5", "0.4999995 seconds", "25 hours", "2 days 36 hours",
}

// dtIntervalStyleInputs are the inputs of block style, which core repeats.
var dtIntervalStyleInputs = []string{
	"0", "1 sec", "0.000001 sec", "-0.000001 sec", "1 day", "-1 day", "1 mon", "-1 mon", "1 year", "-1 year", "100 years", "-100 years 5 mons",
	"1 year 2 mons 3 days 04:05:06.789", "-1 year -2 mons +3 days -04:05:06", "1 year 2 mons 3 days -04:05:06", "-1 year 2 mons -3 days 04:05:06",
	"1 day -01:00:00", "-1 days +00:00:01", "1 mon -1 day", "-1 mon +1 day", "1 year -1 day", "1 day 12 hours 30 minutes 5 seconds 100 milliseconds 7 microseconds",
	"25:00:00", "-25:00:00", "1000 hours", "2562047788:00:54.775807", "-2562047788:00:54.775808", "1 day 00:00:01", "1 mon 1 day 1 us",
	"2 years 13 months", "1.5 years", "1.5 months", "1.5 days", "1 week 2 days",
	"P1Y2M3DT4H5M6S", "P0001-02-03T04:05:06", "P1Y", "PT1M", "P1W", "P-1Y-2M-3DT-4H-5M-6S", "PT0.5S", "PT-0.5S", "P1Y2M3DT4H5M6.789S",
	"1-2", "-1-2", "+1-2", "1 2:03:04", "-1-2 +3 -4:05:06", "+1-2 -3 +4:05:06", "1:02:03", "-1:02:03", "1-2 3 4:05:06",
	"1 day ago", "@ 1 hour 30 min ago", "1 year 2 months ago", "@ 1 year 2 mons 3 days 4 hours 5 mins 6 secs ago", "1 day 2 hours ago",
	"infinity", "-infinity", "178956970 years 7 months", "-178956970 years -8 months", "2147483647 days", "-2147483648 days",
	"90 days", "30 days", "360 days", "13 months", "1 year 1 mon 1 day 1 hour 1 min 1 sec", "00:00:00.5", "-00:00:00.5", "00:00:01.000001",
	"1 century", "1 millennium", "1 decade", "0.5 weeks", "10000 years", "-0.1 days", "3.5 hours", "0.0001 hours",
}

var dtIntervalOnly = []string{
	// units and abbreviations
	"1 days", "2 days 3 hours", "1 month", "2 months", "1 y", "1 yr", "1 yrs", "1 week", "2 weeks", "1 w", "2 decades", "1 mil", "1 microsecond",
	"1 millisecond", "1 ms", "1 us", "1 usec", "5 min", "5 mins", "5 minutes", "5 m", "5 s", "5 sec", "5 secs", "5 seconds", "1 d", "2 h", "1d", "2h",
	"1d2h3m4s", "1 hour 1 hour", "1 day 2 days", "1 mon 1 mon", "1 hour 30 min 20 sec", "+1 day", "1 day foo", "1 foo", "day", "1 1",
	// fractions
	"0.5 weeks", "1.5 hours", "1.5 minutes", "1.5 seconds", "1.2345678 seconds", "0.0000005 seconds", "0.0000004 s", "1.5.5 days", "1e2 days", "1.5e1 days",
	// ago and signs
	"1 ago", "ago", "-1 day ago", "+1 day ago", "1 day ago ago",
	// clock forms
	"04:05:06", "04:05", "4:5:6", "04:05:06.1234567", "-04:05:06", "+04:05:06", "24:00:00", "100:00:00", "1000000:00:00", "2562047788:00:54.775808",
	"-2562047788:00:54.775809", ":05", "04:05:60", "04:60:00", "1:2:3:4", "1 04:05:06", "04:05:06 ago", "04:05:06 1 day", "1 day 04:05:06 ago",
	// at sign
	"@ 1 day", "@ 1 day ago", "@ 1 hour 2 min", "@ 1:30", "@", "@ ",
	// limits
	"2147483648 days", "-2147483649 days", "178956970 years 8 months", "178956971 years", "-178956971 years", "9223372036854775807 microseconds",
	"9223372036854775808 microseconds", "2562047788 hours", "2562047789 hours", "2147483647 months", "2147483648 months", "2147483647 years",
	// specials
	"+infinity", "Infinity", "inf", "-inf", "infinity ago", "1 day infinity", "- infinity", "epoch", "Epoch", "allballs",
	// ISO 8601
	"P1M", "PT1H", "PT1S", "P1D", "P1Y2M3DT4H5M6.5S", "P0001-02-03", "PT04:05:06", "P1Y-2M", "-P1Y", "P1.5Y", "P1.5M", "P1.5D", "PT1.5H", "P1Y1.5M",
	"P", "PT", "P1", "P1X", "PT1", "p1y", "P1Y2M3DT4H5M6S ago", "P1Y 2M", "P2W3D", "P0000-00-00T00:00:00", "P0001-13-00T00:00:00", "P0001-02-32",
	"P99999-01-01T00:00:00", "P1W2D", "P1Y2M3D", "PT1H2M", "P1DT", "P1T1D", "PT1M1H",
	// postgres output forms and SQL standard
	"1 year 2 mons", "+1 year -2 mons", "-1 days +02:03:04", "@ 1 year 2 mons ago", "-1-2 3", "1-13", "1-2 3 4", "1-2 -3 4:05:06", "-1:02:03.456",
	// invalid
	"", " ", "abc", "1 day x", "1.2.3", "--1 day", "1 day -", "- 1 day", "1  day", "\t1 day\n", "  1 day  ", "٣ days", "1 day,", "1,5 days",
}

// dtTimeNoZone are time inputs without a zone and without a date.
var dtTimeNoZone = []string{
	"00:00:00", "12:00", "12:00:00", "23:59:59", "23:59:59.999999", "23:59:59.9999995", "23:59:59.9999994", "24:00:00", "24:00:00.000001",
	"24:00:01", "24:01", "25:00", "00:00:60", "00:00:61", "01:02:60", "1:2:3", "1:2", "01", "1", "0102", "010203", "010203.45", "01:02:03.456789",
	"01:02:03.4567891", "01:02:03.1234567891234", "T01:02:03", "t010203", "04:05 PM", "04:05 AM", "12:30 AM", "12:30 PM", "0:30 AM", "13:30 PM",
	"04:05:06.789 pm", "4pm", "4 pm", "04:05:06 AM", "allballs", "ALLBALLS", "AllBalls", "04:05:06 PM PM", "04:60", "04:05:06.", "04:05:06.x",
	"04:05:06x", "abc", "", "  ", "  04:05:06  ", "04:05:06 AD", "04:05:06:07", "-04:05:06", "+04:05:06", "04-05-06", "0:0:0", "00:00:00.0",
	"00:00:00.000000", "00:00:00.1", "12:00:00.5", "11:59:59.999999 PM", "12:00:00.000001 AM", "2 pm", "12 am", "12 pm", "02:30 PM", "17:30:15.5",
	"1:30:00 am", "04:05:06,789", "04.05.06",
}

// dtTimeExplicitZone are time inputs whose zone is an offset or a fixed abbreviation of the input.
var dtTimeExplicitZone = []string{
	"04:05:06+07", "04:05:06 +07:30", "04:05:06-08", "04:05:06 -0800", "04:05:06 -08:00", "04:05:06+05:30:15", "04:05:06Z", "04:05:06 Z", "04:05:06z",
	"04:05:06 UTC", "04:05:06 GMT", "04:05:06 PST", "04:05:06 PDT", "04:05:06 EST", "04:05:06 EDT", "04:05:06 CET", "04:05:06 JST", "04:05:06 zulu",
	"04:05:06 +16:00", "04:05:06 +15:59:59", "04:05:06 -15:59:59", "04:05:06 +24", "04:05 PM +07", "04:05 AM -08", "12:00:00 AM +00", "24:00:00+07",
	"24:00:00 PST", "24:00:01+07", "04:05:06 XYZ", "04:05:06 +07 PST", "T04:05:06+07", "04:05:06.789+07", "04:05:06.1234567+07", "04:05:06.9999995+07",
	"23:59:59.9999995-08", "allballs UTC", "allballs +07",
}

// dtTimeUndatedNames are zone names without a date: time reads them, timetz would read the clock.
var dtTimeUndatedNames = []string{
	"04:05:06 America/New_York", "04:05:06 Asia/Jakarta", "04:05:06 Europe/London", "04:05:06 America/Nowhere", "04:05:06 PST8PDT", "04:05:06 US/Pacific",
}

var dtTimeDated = []string{
	"2000-01-02 03:04:05", "2000-01-02 03:04:05 PST", "2000-07-01 03:04:05 America/New_York", "2000-01-02 03:04:05 America/New_York",
	"2024-03-10 02:30:00 America/Los_Angeles", "2024-03-10 03:30:00 America/Los_Angeles", "2024-11-03 01:30:00 America/Los_Angeles",
	"2024-11-03 01:30:00", "2024-03-10 02:30:00", "2024-07-01 12:00:00", "2024-01-01 12:00:00", "2000-07-01 12:00:00 Europe/London",
	"2000-07-01 12:00:00 Asia/Kolkata", "2000-07-01 12:00:00 Australia/Sydney", "2000-01-02 12:00:00 Etc/GMT+5",
	"2000-01-02 12:00:00 America/Nowhere", "2000-07-01 12:00:00 PST8PDT", "2000-01-02T03:04:05+07", "2000-01-02T03:04:05Z", "20000102T030405",
	"2000-01-02 24:00:00", "1900-01-01 12:00:00", "1883-11-18 12:00:00", "2000-07-01 12:00:00 PDT", "2000-07-01 12:00:00 EST",
}

var dtTimeTypmodInputs = []string{
	"01:02:03.123456", "01:02:03.5", "01:02:03.4999999", "01:02:03.9995", "23:59:59.9999995", "23:59:59.999", "24:00:00", "00:00:00.0000004",
	"04:05:06+07", "04:05:06.789-08", "12:00 AM", "04:05:06.1234567+05:30",
}

// dtAbbrevs are abbreviations of the Default set, of the Australia and India sets, of the zone
// files, and some unknown ones.
var dtAbbrevs = []string{
	"EST", "EDT", "CST", "CDT", "MST", "MDT", "PST", "PDT", "AKST", "AKDT", "HST", "AST", "ADT", "NST", "NDT", "UTC", "GMT", "Z", "ZULU", "UT", "UCT",
	"WET", "WEST", "CET", "CEST", "EET", "EEST", "MSK", "MSD", "BST", "IST", "PKT", "JST", "KST", "HKT", "ICT", "WIB", "WITA", "WIT", "AEST", "AEDT",
	"ACST", "ACDT", "AWST", "NZST", "NZDT", "LMT", "SAST", "EAT", "CAT", "WAT", "NPT", "IRST", "MET", "MEST", "EAST", "SAT", "WST", "SST", "ChST",
	"AMT", "BRT", "CLT", "ART", "+07", "-03", "XYZ", "FOO", "est", "Pst", "gmt", "IDT",
}

var dtAbbrevsShort = []string{"EST", "CST", "WST", "SAST", "SAT", "EAST", "IST", "BST", "AEST", "ACST", "AWST", "AEDT", "ACDT", "UTC", "PST", "MSK", "JST", "NZST",
	"LMT", "XYZ", "PKT", "EET", "CET", "est", "IDT"}

// ---- tests of the generator (no server)

func dtLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("no zone data: %v", err)
	}
	return loc
}

func TestDTCorpusShape(t *testing.T) {
	dtLoc(t, "America/Los_Angeles")
	rows := dtCorpusRows(t)
	again := dtCorpusRows(t)
	if len(rows) != len(again) {
		t.Fatalf("two runs: %d and %d rows", len(rows), len(again))
	}
	count := map[string]int{}
	seen := map[string]bool{}
	clock := regexp.MustCompile(`(?i)\b(now|today|tomorrow|yesterday)\b`)
	for i, r := range rows {
		if r != again[i] {
			t.Fatalf("row %d differs between runs: %v and %v", i, r, again[i])
		}
		if seen[r.key()] {
			t.Errorf("duplicate row %v", r)
		}
		seen[r.key()] = true
		count[r.block]++
		if _, ok := dtOIDs[r.typ]; !ok {
			t.Errorf("unknown type in %v", r)
		}
		if r.typmod >= 0 {
			if _, ok := dtTypmodSQL(r.typ, r.typmod); !ok {
				t.Errorf("no typmod SQL for %v", r)
			}
		}
		if clock.MatchString(r.input) {
			t.Errorf("clock input %v", r)
		}
		if r.typ == "timetz" && !dtNoDST[r.set.timezone] && !dtDated.MatchString(r.input) {
			t.Errorf("undated timetz input under a DST session zone: %v", r)
		}
		if r.typ == "timetz" && strings.Contains(r.input, "/") && !dtDated.MatchString(r.input) {
			t.Errorf("undated timetz input with a zone name: %v", r)
		}
		if r.typ == "timetz" && r.typmod >= 0 && !dtNoDST[r.set.timezone] {
			t.Errorf("timetz typmod row under a DST session zone: %v", r)
		}
	}
	for _, b := range []string{"core", "style", "zone", "bound", "time", "abbrev"} {
		if count[b] < 300 {
			t.Errorf("block %s has %d rows", b, count[b])
		}
	}
	t.Logf("%d rows: %v", len(rows), count)
}

func TestDTGroups(t *testing.T) {
	dtLoc(t, "America/Los_Angeles")
	rows := dtCorpusRows(t)
	groups := dtGroups(rows)
	got := 0
	prev := ""
	for _, g := range groups {
		key := rows[g[0]].set.key()
		if key <= prev {
			t.Errorf("group %q after %q", key, prev)
		}
		prev = key
		for j, i := range g {
			got++
			if rows[i].set.key() != key {
				t.Errorf("row %d in group %q", i, key)
			}
			if j > 0 && i <= g[j-1] {
				t.Errorf("group %q out of generation order at %d", key, i)
			}
		}
	}
	if got != len(rows) {
		t.Errorf("groups hold %d of %d rows", got, len(rows))
	}
	t.Logf("%d groups", len(groups))
}

func TestDTZoneProbes(t *testing.T) {
	la := dtLoc(t, "America/Los_Angeles")
	ts := dtTransitions(la, dtYearStart(2024), dtYearStart(2025))
	if len(ts) != 2 || ts[0].UTC().Format(dtTimeLayout) != "2024-03-10 10:00:00" || ts[1].UTC().Format(dtTimeLayout) != "2024-11-03 09:00:00" {
		t.Fatalf("transitions of 2024: %v", ts)
	}
	want := []string{"2024-03-10 01:00:00", "2024-03-10 01:59:59", "2024-03-10 02:00:00", "2024-03-10 02:30:00", "2024-03-10 03:00:00",
		"2024-03-10 09:59:59+00", "2024-03-10 10:00:00+00", "2024-03-10 10:00:01+00"}
	if got := dtProbes(la, ts[0]); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("spring probes %v, want %v", got, want)
	}
	// the wall clock reads 02:00 PDT when the fall transition happens
	want = []string{"2024-11-03 01:00:00", "2024-11-03 01:59:59", "2024-11-03 02:00:00", "2024-11-03 02:30:00", "2024-11-03 03:00:00",
		"2024-11-03 08:59:59+00", "2024-11-03 09:00:00+00", "2024-11-03 09:00:01+00"}
	if got := dtProbes(la, ts[1]); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("fall probes %v, want %v", got, want)
	}
	if n := len(dtTransitions(dtLoc(t, "UTC"), dtYearStart(1915), dtYearStart(2027))); n != 0 {
		t.Errorf("UTC has %d transitions", n)
	}
	// 2030 and 2045 lie past the explicit data of the file: the footer rule gives two per year
	for _, y := range []int{2030, 2045} {
		if n := len(dtTransitions(la, dtYearStart(y), dtYearStart(y+1))); n != 2 {
			t.Errorf("%d: %d transitions in Los Angeles", y, n)
		}
	}
	all := dtTransitions(la, dtYearStart(2010), dtYearStart(2027))
	newest := dtNewest(all, 6)
	if len(newest) != 6 || newest[0].Before(newest[5]) || newest[0] != all[len(all)-1] {
		t.Errorf("newest: %v", newest)
	}
	// Lord Howe shifts by 30 minutes
	lh := dtLoc(t, "Australia/Lord_Howe")
	if p := dtProbes(lh, dtTransitions(lh, dtYearStart(2024), dtYearStart(2025))[0]); len(p) != 8 {
		t.Errorf("Lord Howe probes %v", p)
	}
}

func TestDTTypmodSQL(t *testing.T) {
	for _, c := range []struct {
		typ    string
		typmod int32
		sql    string
	}{
		{"timestamp", 3, "timestamp(3)"}, {"timestamptz", 0, "timestamp(0) with time zone"}, {"time", 6, "time(6)"}, {"timetz", 3, "time(3) with time zone"},
		{"interval", intervalTypmod(dtFullRange, 3), "interval(3)"},
		{"interval", intervalTypmod(dtYear|dtMonth, dtFullPrec), "interval year to month"},
		{"interval", intervalTypmod(dtDay|dtHour|dtMinute|dtSecond, 3), "interval day to second(3)"},
		{"interval", intervalTypmod(dtSecond, 6), "interval second(6)"},
		{"interval", intervalTypmod(dtMinute|dtSecond, dtFullPrec), "interval minute to second"},
	} {
		if got, ok := dtTypmodSQL(c.typ, c.typmod); !ok || got != c.sql {
			t.Errorf("dtTypmodSQL(%s, %d) = %q, %v; want %q", c.typ, c.typmod, got, ok, c.sql)
		}
	}
	// INTERVAL_TYPMOD of timestamp.h
	if got := intervalTypmod(dtYear|dtMonth, dtFullPrec); got != 6<<16|0xFFFF {
		t.Errorf("year to month typmod = %d", got)
	}
}
