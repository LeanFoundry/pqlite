package pgdt

import (
	"bytes"
	"encoding/binary"
	"sort"
)

// The constants of the zone code (private.h, tzfile.h).
const (
	yearsPerRepeat = 400      // years before a Gregorian repeat
	avgSecsPerYear = 31556952 // the average length of a year in seconds, 365.2425 days
	epochYear      = 1970
	tzMaxTimes     = 2000 // transitions that a state holds
	TzStrlenMax    = 255  // TZ_STRLEN_MAX (pgtime.h:54), the longest zone name pg_tzset takes
)

// tzType is struct ttinfo (pgtz.h:28): the offset east of Greenwich, DST flag and abbreviation (an
// index into the characters of the zone) of one meaning of a zone.
type tzType struct {
	utoff  int
	dst    bool
	design int
}

// tzState is the part of struct state (pgtz.h:41) that the lookups read: the transitions, the types
// that they switch to, and the characters of the abbreviations. goback and goahead say that the table
// repeats every 400 years in the past and in the future.
type tzState struct {
	ats             []int64
	types           []uint8
	ttis            []tzType
	chars           []byte
	defaultType     int
	goback, goahead bool
}

// abbrev is the abbreviation that starts at design in the characters of the state.
func (sp *tzState) abbrev(design int) string {
	b := sp.chars[design:]
	if end := bytes.IndexByte(b, 0); end >= 0 {
		b = b[:end]
	}
	return string(b)
}

func (sp *tzState) offset(t tzType) Offset {
	return Offset{West: -t.utoff, DST: t.dst, Abbrev: sp.abbrev(t.design)}
}

// readTzif reads the 64-bit data of the TZif file b as tzloadbody does (localtime.c:222) for a file
// of version 2 or later: the transitions, the ttinfo array, the abbreviation characters and the
// default type. A file that does not read gives nil.
//
// Deviation: tzloadbody also appends the transitions and types of the POSIX string at the end of the
// file when it is not already described by the file; those are not read here, and goback and goahead
// are not set. The explicit transitions run to 2037 and the later ones repeat their meanings, which is
// all that the abbreviation lookups read.
func readTzif(b []byte) *tzState {
	if len(b) < 44 || string(b[:4]) != "TZif" {
		return nil
	}
	count := func(h []byte, i int) int { return int(int32(binary.BigEndian.Uint32(h[20+4*i:]))) }
	// the counts are isutcnt, isstdcnt, leapcnt, timecnt, typecnt, charcnt
	timeSize := 4
	if b[4] >= '2' {
		// skip the 32-bit data; the counts are signed and the file is not trusted to fit them
		skip := count(b, 3)*5 + count(b, 4)*6 + count(b, 5) + count(b, 2)*8 + count(b, 1) + count(b, 0)
		if skip < 0 || len(b) < 44+skip+44 {
			return nil
		}
		b = b[44+skip:]
		timeSize = 8
	}
	timecnt, typecnt, charcnt := count(b, 3), count(b, 4), count(b, 5)
	if timecnt < 0 || typecnt <= 0 || typecnt > 256 || charcnt < 0 {
		return nil
	}
	p := 44 + timecnt*timeSize + timecnt
	if len(b) < p+typecnt*6+charcnt {
		return nil
	}
	sp := &tzState{chars: b[p+typecnt*6 : p+typecnt*6+charcnt]}
	for i := 0; i < typecnt; i++ {
		t := b[p+6*i:]
		if int(t[5]) >= charcnt {
			return nil
		}
		sp.ttis = append(sp.ttis, tzType{int(int32(binary.BigEndian.Uint32(t))), t[4] != 0, int(t[5])})
	}
	for i := 0; i < timecnt; i++ {
		var at int64
		if timeSize == 4 {
			at = int64(int32(binary.BigEndian.Uint32(b[44+4*i:])))
		} else {
			at = int64(binary.BigEndian.Uint64(b[44+8*i:]))
		}
		typ := b[44+timecnt*timeSize+i]
		if int(typ) >= typecnt {
			return nil
		}
		// a transition at the instant of the one before replaces it
		if n := len(sp.ats); n > 0 && at <= sp.ats[n-1] {
			if at < sp.ats[n-1] {
				return nil
			}
			sp.ats, sp.types = sp.ats[:n-1], sp.types[:n-1]
		}
		sp.ats = append(sp.ats, at)
		sp.types = append(sp.types, typ)
	}
	sp.defaultType = sp.inferDefaultType()
	return sp
}

// inferDefaultType is the end of tzloadbody (localtime.c:517): the type for the era before the first
// transition. It is zero for data of recent tzdb releases; the rest is for tzdb 2018e or earlier.
func (sp *tzState) inferDefaultType() int {
	// If type 0 is unused in transitions, it's the type to use for early times.
	i := 0
	for _, typ := range sp.types {
		if typ == 0 {
			i = -1
			break
		}
	}
	// Absent the above, if there are transition times and the first transition is to a daylight time
	// find the standard type less than and closest to the type of the first transition.
	if i < 0 && len(sp.types) > 0 && sp.ttis[sp.types[0]].dst {
		i = int(sp.types[0])
		for i--; i >= 0 && sp.ttis[i].dst; i-- {
		}
	}
	// If no result yet, find the first standard type. If there is none, punt to type zero.
	if i < 0 {
		i = 0
		for sp.ttis[i].dst {
			if i++; i >= len(sp.ttis) {
				i = 0
				break
			}
		}
	}
	return i
}

// designOf finds the abbreviation abbr, which is matched as it is, in the characters of the state.
func (sp *tzState) designOf(abbr string) (int, bool) {
	for abbrind := 0; abbrind < len(sp.chars); {
		end := bytes.IndexByte(sp.chars[abbrind:], 0)
		if end < 0 {
			end = len(sp.chars) - abbrind
		}
		if string(sp.chars[abbrind:abbrind+end]) == abbr {
			return abbrind, true
		}
		abbrind += end + 1
	}
	return 0, false
}

// abbrevIsKnown is pg_timezone_abbrev_is_known (localtime.c:1875): whether the upper-case abbreviation
// abbr is used in the zone, and if it has a single meaning (fixed), its offset in seconds west of
// Greenwich and DST flag.
func (sp *tzState) abbrevIsKnown(abbr string) (known, fixed bool, west int, dst bool) {
	abbrind, ok := sp.designOf(abbr)
	if !ok {
		return false, false, 0, false
	}
	// Scan the ttinfo array to find uses of the abbreviation.
	for _, t := range sp.ttis {
		if t.design != abbrind {
			continue
		}
		if !known {
			known, fixed, west, dst = true, true, -t.utoff, t.dst
		} else if west != -t.utoff || dst != t.dst {
			return true, false, 0, false
		}
	}
	return known, fixed, west, dst
}

// interpretAbbrev is pg_interpret_timezone_abbrev (localtime.c:1757): the meaning of the upper-case
// abbreviation abbr in force at or most recently before the instant t, or if it was never used before
// t, in first use after it. west is in seconds west of Greenwich. ok is false when the zone never used
// the abbreviation.
func (sp *tzState) interpretAbbrev(abbr string, t int64) (west int, dst, ok bool) {
	abbrind, ok := sp.designOf(abbr)
	if !ok {
		return 0, false, false
	}
	// The first transition after the cutoff time.
	cutoff := sort.Search(len(sp.ats), func(i int) bool { return t < sp.ats[i] })
	// Scan backwards to find the latest interval using the given abbrev before the cutoff time.
	for i := cutoff - 1; i >= 0; i-- {
		if tt := sp.ttis[sp.types[i]]; tt.design == abbrind {
			return -tt.utoff, tt.dst, true
		}
	}
	// Not found yet; check the default type, which is notionally the era before any of the transitions.
	if tt := sp.ttis[sp.defaultType]; tt.design == abbrind {
		return -tt.utoff, tt.dst, true
	}
	// Not there, so scan forwards to find the first one after the cutoff.
	for i := cutoff; i < len(sp.ats); i++ {
		if tt := sp.ttis[sp.types[i]]; tt.design == abbrind {
			return -tt.utoff, tt.dst, true
		}
	}
	return 0, false, false
}

// extrapolate is the first step of localsub (localtime.c:1281) and pg_next_dst_boundary (localtime.c:1654)
// for a time outside the table of a state that repeats: the time moved by whole 400-year cycles into
// the table, and the shift. ok is false when the time is inside the table or the state does not repeat
// there.
func (sp *tzState) extrapolate(t int64) (newt, shift int64, ok bool) {
	last := len(sp.ats) - 1
	if !(sp.goback && t < sp.ats[0]) && !(sp.goahead && t > sp.ats[last]) {
		return 0, 0, false
	}
	var seconds int64
	if t < sp.ats[0] {
		seconds = sp.ats[0] - t
	} else {
		seconds = t - sp.ats[last]
	}
	seconds--
	shift = (seconds/yearsPerRepeat/avgSecsPerYear + 1) * yearsPerRepeat * avgSecsPerYear
	newt = t + shift
	if t > sp.ats[last] {
		newt = t - shift
	}
	if newt < sp.ats[0] || newt > sp.ats[last] {
		return 0, 0, false // "cannot happen"
	}
	return newt, shift, true
}

// at is localsub (localtime.c:1281) reduced to the type in force at the instant t.
func (sp *tzState) at(t int64) tzType {
	if len(sp.ats) > 0 {
		if newt, _, ok := sp.extrapolate(t); ok {
			return sp.at(newt)
		}
	}
	if len(sp.ats) == 0 || t < sp.ats[0] {
		return sp.ttis[sp.defaultType]
	}
	// the last transition at or before t
	return sp.ttis[sp.types[sort.Search(len(sp.ats), func(i int) bool { return t < sp.ats[i] })-1]]
}

// nextDstBoundary is pg_next_dst_boundary (localtime.c:1624): the types before and after the first
// transition after t and the instant of it. found is false when no transition follows t; before is then
// the type at t.
func (sp *tzState) nextDstBoundary(t int64) (before tzType, boundary int64, after tzType, found bool) {
	if len(sp.ats) == 0 {
		// non-DST zone, use the default type
		return sp.ttis[sp.defaultType], 0, tzType{}, false
	}
	// For values outside the transition table, extrapolate
	if newt, shift, ok := sp.extrapolate(t); ok {
		before, boundary, after, found = sp.nextDstBoundary(newt)
		if t < sp.ats[0] {
			boundary -= shift
		} else {
			boundary += shift
		}
		return
	}
	last := len(sp.ats) - 1
	if t >= sp.ats[last] {
		// No known transition > t, so use last known segment's type
		return sp.ttis[sp.types[last]], 0, tzType{}, false
	}
	if t < sp.ats[0] {
		// For "before", use the default type; for "after", use the first segment's type
		return sp.ttis[sp.defaultType], sp.ats[0], sp.ttis[sp.types[0]], true
	}
	// Else search to find the boundary following t
	lo, hi := 1, last
	for lo < hi {
		if mid := (lo + hi) >> 1; t < sp.ats[mid] {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return sp.ttis[sp.types[lo-1]], sp.ats[lo], sp.ttis[sp.types[lo]], true
}
