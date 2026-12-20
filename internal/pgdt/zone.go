package pgdt

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:generate go run genzones.go $PQLITE_ZONEINFO

// zoneData holds the compiled time zone files of the reference server, each distinct file once;
// zoneTable says where. Loading them from here and not through time.LoadLocation keeps the rules
// the same on every host. The names are also what a TimeZone setting is checked against.
//
//go:embed zonedata.bin
var zoneData []byte

type zoneEntry struct {
	name      string
	off, size uint32
}

// Offset is the meaning of a zone at an instant. West is the offset in seconds west of Greenwich,
// the sign of PostgreSQL's tz offsets (the opposite of Go's).
type Offset struct {
	West   int
	DST    bool
	Abbrev string
}

// Zone is a pg_tz: a time zone of the database, or one with a fixed offset.
type Zone struct {
	name  string
	loc   *time.Location // nil for a fixed offset
	fixed Offset
	data  []byte // the TZif file of a zone of the database

	rules *tzState // the table of a POSIX string with daylight saving rules; loc is nil then too

	tzif     *tzState // data as tzloadbody reads it, read when an abbreviation is looked up
	tzifOnce sync.Once
}

// UTC is the zone "UTC".
var UTC = &Zone{name: "UTC", fixed: Offset{Abbrev: "UTC"}}

// Name is the name that TimeZone shows: the spelling of the database, or the POSIX string of a fixed
// offset.
func (z *Zone) Name() string { return z.name }

var zones sync.Map // name -> *Zone, for the whole process: parsing a file costs more than keeping it

// DatabaseZone finds a zone by its name in the database, in any case.
func DatabaseZone(name string) (*Zone, bool) {
	key := asciiLower(name)
	i, ok := slices.BinarySearchFunc(zoneTable[:], key, func(e zoneEntry, key string) int {
		return strings.Compare(asciiLower(e.name), key)
	})
	if !ok {
		return nil, false
	}
	return loadZone(&zoneTable[i])
}

// posixrules and the files below posix/ are in the tz directory of the reference server, but only because
// the tzdata package of Debian adds them: posixrules is a link to America/New_York, and posix/ holds a
// copy of every zone. PostgreSQL's own tzdata has neither, and pg_tzset finds them only when the directory
// has them. The names right/* (zones with leap seconds, which check_timezone refuses) and localtime
// (a link to /etc/localtime of the host) are not known here.
const (
	posixrules = "posixrules"
	posixDir   = "posix/"
)

// LookupZone is pg_tzset (pgtz.c:234): it finds a zone by its name in the database, in any case, or by
// a POSIX specification such as EST5, <+03>-03 or CET-1CEST,M3.5.0,M10.5.0/3, which it reads as tzparse
// does. A name with a leading colon is looked for in the database only.
func LookupZone(name string) (*Zone, bool) {
	if len(name) > TzStrlenMax {
		return nil, false // not going to fit
	}
	file, colon := strings.CutPrefix(name, ":")
	if z, ok := DatabaseZone(file); ok {
		return z, true
	}
	if lower := asciiLower(file); lower == posixrules {
		z, ok := DatabaseZone("America/New_York")
		return alias(posixrules, z), ok
	} else if rest, ok := strings.CutPrefix(lower, posixDir); ok {
		if z, ok := DatabaseZone(rest); ok {
			return alias(posixDir+z.Name(), z), true
		}
	}
	if colon {
		return nil, false
	}
	// The name is upper-cased as pg_toupper does, in ASCII only, so that the abbreviations of a POSIX
	// specification are too.
	return tzparse(upper(name))
}

// alias is the zone z under another name.
func alias(name string, z *Zone) *Zone {
	if z == nil {
		return nil
	}
	a, _ := zones.LoadOrStore(name, &Zone{name: name, loc: z.loc, data: z.data})
	return a.(*Zone)
}

func loadZone(e *zoneEntry) (*Zone, bool) {
	if z, ok := zones.Load(e.name); ok {
		return z.(*Zone), true
	}
	loc, err := time.LoadLocationFromTZData(e.name, zoneData[e.off:e.off+e.size])
	if err != nil {
		return nil, false
	}
	z, _ := zones.LoadOrStore(e.name, &Zone{name: e.name, loc: loc, data: zoneData[e.off : e.off+e.size]})
	return z.(*Zone), true
}

// FixedZone is pg_tzset_offset (pgtz.c:320): the zone a whole number of seconds from UTC, named by the
// POSIX string that PostgreSQL gives it. west is the offset in seconds west of Greenwich.
func FixedZone(west int) *Zone {
	abs := west
	if abs < 0 {
		abs = -abs
	}
	h, m, sec := abs/3600, abs/60%60, abs%60
	hms := fmt.Sprintf("%02d", h)
	switch {
	case sec != 0:
		hms = fmt.Sprintf("%02d:%02d:%02d", h, m, sec)
	case m != 0:
		hms = fmt.Sprintf("%02d:%02d", h, m)
	}
	if west > 0 {
		return &Zone{name: "<-" + hms + ">+" + hms, fixed: Offset{West: west, Abbrev: "-" + hms}}
	}
	return &Zone{name: "<+" + hms + ">-" + hms, fixed: Offset{West: west, Abbrev: "+" + hms}}
}

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// offsetOf is the meaning of the zone of t, which is in the zone's location.
func offsetOf(t time.Time) Offset {
	abbrev, east := t.Zone()
	return Offset{West: -east, DST: t.IsDST(), Abbrev: abbrev}
}

// OffsetAt is pg_localtime reduced to what timestamp2tm reads: the offset, DST flag and abbreviation
// of the zone at the instant t, in seconds since 1970-01-01 UTC (localtime.c:1358).
func (z *Zone) OffsetAt(t int64) Offset {
	if z.rules != nil {
		return z.rules.offset(z.rules.at(t))
	}
	if z.loc == nil {
		return z.fixed
	}
	return offsetOf(time.Unix(t, 0).In(z.loc))
}

// NextBoundary is pg_next_dst_boundary (localtime.c:1624), by Go's ZoneBounds (by nextDstBoundary for a
// zone with rules): the offsets before and
// after the first change of offset or DST flag after t, and the instant of the change. found is false
// when the zone does not change after t; before is then the offset at t. After its last explicit
// transition Go reports the end of each calendar year as a boundary, and in the last day of a year a
// boundary before t; both are passed over here.
func (z *Zone) NextBoundary(t int64) (before Offset, boundary int64, after Offset, found bool) {
	if z.rules != nil {
		b, boundary, a, found := z.rules.nextDstBoundary(t)
		if !found {
			return z.rules.offset(b), 0, Offset{}, false
		}
		return z.rules.offset(b), boundary, z.rules.offset(a), true
	}
	if z.loc == nil {
		return z.fixed, 0, Offset{}, false
	}
	cur := time.Unix(t, 0).In(z.loc)
	before = offsetOf(cur)
	curOff := before
	for {
		_, end := cur.ZoneBounds()
		if end.IsZero() {
			return before, 0, Offset{}, false
		}
		if e, c := end.Unix(), cur.Unix(); e <= c {
			cur = time.Unix(max(e+SecsPerDay, c+1), 0).In(z.loc)
			curOff = offsetOf(cur)
			continue
		}
		if o := offsetOf(end); o.West != curOff.West || o.DST != curOff.DST {
			return before, end.Unix(), o, true
		}
		cur, curOff = end, offsetOf(end)
	}
}

// DetermineOffset is DetermineTimeZoneOffsetInternal (datetime.c:1626): for the local date and time in
// tm it returns the offset of the zone in seconds west of Greenwich and the instant in seconds since
// 1970-01-01 UTC, and sets tm.Isdst. In the gap of a spring-forward transition it uses the offset before
// the transition, in the overlap of a fall-back the offset after it. A date outside the Julian range
// gives UTC and instant 0. The overflow checks of the C code are left out: they cannot trigger with
// 64-bit seconds and a valid Julian date.
func (z *Zone) DetermineOffset(tm *Tm) (west int, utc int64) {
	if !IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		tm.Isdst = 0
		return 0, 0
	}
	date := Date2J(tm.Year, tm.Mon, tm.Mday) - UnixEpochJDate
	mytime := int64(date)*SecsPerDay + int64(tm.Sec+(tm.Min+tm.Hour*MinsPerHour)*SecsPerMinute)

	// Find the DST boundary just before or following the target time: zones have offsets under 24
	// hours and boundaries are not closer than 48 hours, so backing up 24 hours finds it.
	before, boundary, after, found := z.NextBoundary(mytime - SecsPerDay)
	tm.Isdst = 0
	if before.DST {
		tm.Isdst = 1
	}
	if !found {
		return before.West, mytime + int64(before.West)
	}
	beforetime := mytime + int64(before.West)
	aftertime := mytime + int64(after.West)

	// Both before or both after the boundary; the boundary itself is after the transition.
	if beforetime < boundary && aftertime < boundary {
		return before.West, beforetime
	}
	if beforetime > boundary && aftertime >= boundary {
		tm.Isdst = 0
		if after.DST {
			tm.Isdst = 1
		}
		return after.West, aftertime
	}
	// Invalid or ambiguous: prefer "before" in a spring-forward transition, "after" in a fall-back.
	if beforetime > aftertime {
		return before.West, beforetime
	}
	tm.Isdst = 0
	if after.DST {
		tm.Isdst = 1
	}
	return after.West, aftertime
}
