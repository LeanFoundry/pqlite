package pgdt

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

//go:generate go run genabbrevs.go

// state is the state of the zone that the abbreviation lookups read: the file of a zone of the
// database as tzloadbody reads it (once, and not at all for a file that does not read), the table of a
// POSIX string with rules, or for a zone of one type the state tzparse makes for it (made once).
func (z *Zone) state() *tzState {
	if z.rules != nil {
		return z.rules
	}
	z.tzifOnce.Do(func() {
		if z.loc == nil {
			z.tzif = &tzState{ttis: []tzType{{-z.fixed.West, z.fixed.DST, 0}}, chars: append([]byte(z.fixed.Abbrev), 0)}
		} else if z.tzif = readTzif(z.data); z.tzif == nil {
			z.tzif = &tzState{} // a damaged file knows no abbreviation
		}
	})
	return z.tzif
}

// abbrevIsKnown is pg_timezone_abbrev_is_known (localtime.c:1875) of the zone.
func (z *Zone) abbrevIsKnown(abbr string) (known, fixed bool, west int, dst bool) {
	return z.state().abbrevIsKnown(abbr)
}

// DecodeTimezoneAbbrev is DecodeTimezoneAbbrev (datetime.c:3141): it interprets lowtoken, which must be
// lower case, as a time zone abbreviation of the session zone or of the abbreviation set named set. ftype
// is TZ or DTZ with offset in seconds east of Greenwich, or UnknownField if it is no abbreviation, or
// DynTZ if its offset depends on the date: valtz is then the zone it belongs to (the session zone, or the
// zone that the table names), as the tz result of C, and ResolveDynamicAbbrev finds the offset with it;
// valtz is nil otherwise. dterr is 0 or a DTERR code, with extra filled as needed.
//
// An empty set is Default. A set that is not Default, Australia or India has no table: a session cannot
// reach one, since timezone_abbreviations takes only those three.
//
// Deviation: the abbreviation of the session zone is not cached per field.
func DecodeTimezoneAbbrev(lowtoken string, session *Zone, set string, extra *DateTimeErrorExtra) (ftype, offset int, valtz *Zone, dterr int) {
	// See if the current session_timezone recognizes it. Checking this before the table allows us to
	// correctly handle abbreviations whose meaning varies across zones, such as "LMT".
	if session != nil {
		if known, fixed, west, dst := session.abbrevIsKnown(upper(lowtoken)); known {
			switch {
			case !fixed:
				return DynTZ, 0, session, 0
			case dst:
				return DTZ, -west, nil, 0
			}
			return TZ, -west, nil, 0
		}
	}
	// Nope, so look in the table.
	if set == "" {
		set = "Default"
	}
	tbl := abbrevSets[set]
	tp := datebsearch(lowtoken, tbl)
	switch {
	case tp == nil:
		return UnknownField, 0, nil, 0
	case tp.typ == DynTZ:
		z, _ := LookupZone(abbrevZones[tp.value]) // FetchDynamicTimeZone; every zone of the table exists
		return DynTZ, 0, z, 0
	}
	return tp.typ, tp.value, nil, 0
}

// upper is the string with ASCII letters in upper case, as TimeZoneAbbrevIsKnown (datetime.c:1874) makes
// it with pg_toupper.
func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

// What DecodeTimezoneName found (datetime.h:300-302).
const (
	TznameFixedOffset = 0 // fixed offset from UTC
	TznameDynTZ       = 1 // dynamic timezone abbreviation
	TznameZone        = 2 // full tzdb zone name
)

// DecodeTimezoneName is DecodeTimezoneName (datetime.c:3288): it interprets tzname as a time zone
// abbreviation or name. For TznameFixedOffset, offset is the UTC offset in seconds with the ISO sign
// (positive is east of Greenwich); for TznameDynTZ and TznameZone, tz is the zone of the dynamic
// abbreviation or of the name. An unknown name is an error.
func DecodeTimezoneName(tzname string, session *Zone, set string) (kind, offset int, tz *Zone, err *pgerr.Error) {
	var extra DateTimeErrorExtra
	// First we look in the timezone abbreviation table (to handle cases like "EST"), and if that fails,
	// we look in the timezone database (to handle cases like "America/New_York"). This matches the order
	// in which timestamp input checks the cases; it's important because the timezone database unwisely
	// uses a few zone names that are identical to offset abbreviations.
	typ, offset, valtz, dterr := DecodeTimezoneAbbrev(asciiLower(tzname), session, set, &extra)
	if dterr != 0 {
		return 0, 0, nil, DateTimeParseError(dterr, &extra, "", "")
	}
	switch typ {
	case TZ, DTZ:
		return TznameFixedOffset, offset, nil, nil
	case DynTZ:
		return TznameDynTZ, 0, valtz, nil
	}
	// try it as a full zone name
	tz, ok := LookupZone(tzname)
	if !ok {
		return 0, 0, nil, pgerr.New(pgerr.InvalidParameterValue, "time zone \"%s\" not recognized", tzname)
	}
	return TznameZone, 0, tz, nil
}

// ResolveDynamicAbbrev is what DecodeDateTime and DecodeTimeOnly do for a DynTZ abbreviation once they
// have the date (datetime.c:1570 and 2403): the offset in seconds west of Greenwich of the abbreviation
// abbr, as it was written, at the local date and time in tm, in the zone valtz that DecodeTimezoneAbbrev
// returned for it; tm.Isdst is set to the DST flag of that meaning.
func ResolveDynamicAbbrev(tm *Tm, abbr string, valtz *Zone) (west int) {
	return valtz.DetermineAbbrevOffset(tm, abbr)
}

// DetermineAbbrevOffset is DetermineTimeZoneAbbrevOffset (datetime.c:1765): the offset in seconds west
// of Greenwich that the abbreviation abbr, in any case, has in the zone z at the local date and time in
// tm, which sets tm.Isdst to its DST flag. A zone that never used the abbreviation gives the offset
// of the zone at that time, as DetermineOffset does.
func (z *Zone) DetermineAbbrevOffset(tm *Tm, abbr string) int {
	// Compute the UTC time we want to probe at.
	zoneOffset, t := z.DetermineOffset(tm)
	// Try to match the abbreviation to something in the zone definition.
	if west, dst, ok := z.state().interpretAbbrev(upper(abbr), t); ok {
		tm.Isdst = 0
		if dst {
			tm.Isdst = 1
		}
		return west
	}
	// No match, so use the answers we already got from DetermineOffset.
	return zoneOffset
}

// DetermineAbbrevOffsetTS is DetermineTimeZoneAbbrevOffsetTS (datetime.c:1803): the offset in seconds
// west of Greenwich and the DST flag that the abbreviation abbr has in the zone z at the instant ts, a
// timestamptz. ok is false when ts is out of range.
func (z *Zone) DetermineAbbrevOffsetTS(ts int64, abbr string) (west int, dst, ok bool) {
	t := ts/UsecsPerSec + (PostgresEpochJDate-UnixEpochJDate)*SecsPerDay
	// If the abbrev matches anything in the zone data, this is pretty easy.
	if west, dst, ok := z.state().interpretAbbrev(upper(abbr), t); ok {
		return west, dst, true
	}
	// Else, break down the timestamp so we can use DetermineOffset.
	tm, _, ok := Timestamp2Tm(ts, z)
	if !ok {
		return 0, false, false
	}
	west, _ = z.DetermineOffset(&tm)
	return west, tm.Isdst == 1, true
}

// DecodeTimezoneAbbrevPrefix is DecodeTimezoneAbbrevPrefix (datetime.c:3371), DecodeTimezoneAbbrev for
// formatting.c: it interprets the longest prefix of str as a time zone abbreviation and returns its length in
// bytes, or -1 if there is none. For a fixed-offset abbreviation offset is the offset in seconds east of
// Greenwich and tz is nil; for a dynamic one tz is the zone to resolve the abbreviation in (the session
// zone, or the zone that the table names) and offset is 0. Letters are those of the C locale.
func DecodeTimezoneAbbrevPrefix(str string, session *Zone, set string) (n, offset int, tz *Zone) {
	// Downcase as much of the string as we could need
	var lowtoken []byte
	for len(lowtoken) < TokMaxLen && len(lowtoken) < len(str) {
		c := str[len(lowtoken)]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			break
		}
		lowtoken = append(lowtoken, c|0x20)
	}
	if set == "" {
		set = "Default"
	}
	tbl := abbrevSets[set]

	// Search with successively truncated strings.
	for len(lowtoken) > 0 {
		// See if the current session_timezone recognizes it.
		if session != nil {
			if known, fixed, west, _ := session.abbrevIsKnown(upper(string(lowtoken))); known {
				if fixed {
					// flip sign to agree with the convention in zoneabbrevtbl
					return len(lowtoken), -west, nil
				}
				// Caller must resolve the abbrev's current meaning
				return len(lowtoken), 0, session
			}
		}

		// Known in zoneabbrevtbl?
		if tp := datebsearch(string(lowtoken), tbl); tp != nil {
			if tp.typ == DynTZ {
				if z, ok := LookupZone(abbrevZones[tp.value]); ok {
					// Caller must resolve the abbrev's current meaning
					return len(lowtoken), 0, z
				}
			} else {
				// Fixed-offset zone abbrev, so it's easy
				return len(lowtoken), tp.value, nil
			}
		}

		// Nope, try the next shorter string.
		lowtoken = lowtoken[:len(lowtoken)-1]
	}
	// Did not find a match
	return -1, 0, nil
}
